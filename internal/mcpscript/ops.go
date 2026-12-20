package mcpscript

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/termsession"
)

// ops answers the script's host calls. A script is one goroutine, so the
// calls come one at a time. Each begins with term(): the owner, the token and
// the environment are checked again, and the terminal looked up again.
type ops struct {
	req    Request
	cancel context.CancelCauseFunc
	start  time.Time

	value    string
	hasValue bool
}

func newOps(req Request, cancel context.CancelCauseFunc) *ops {
	return &ops{req: req, cancel: cancel, start: time.Now()}
}

// peekMax is how much output one read of a script's takes.
const peekMax = 1 << 20

// maxSleep and maxWait bound one operation; the script's own limit bounds the
// sum.
const maxSleep = MaxTimeout

// call runs one operation. The error's text becomes a RuntimeError in the
// script and starts with a word that says what kind it is (ended, taken_over)
// when it is one the script can tell apart; it never has text from the machine.
func (o *ops) call(ctx context.Context, op string, in []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, errors.New("cancelled: the script was stopped")
	}
	switch op {
	case "clock":
		return []byte(strconv.FormatInt(time.Since(o.start).Milliseconds(), 10)), nil
	case "sleep":
		ms, err := atoi(string(in), 0, 1<<40)
		if err != nil || ms > int64(maxSleep/time.Millisecond) {
			return nil, fmt.Errorf("sleep takes at most %d seconds (the script's own time limit applies too)", int(maxSleep/time.Second))
		}
		if err := o.check(ctx); err != nil { // a sleeping script is still the terminal's or screen's
			return nil, err
		}
		select {
		case <-time.After(time.Duration(ms) * time.Millisecond):
		case <-ctx.Done():
			return nil, errors.New("cancelled: the script was stopped")
		}
		return nil, nil
	case "result":
		if len(in) > MaxOutput {
			in = in[:MaxOutput]
		}
		o.value, o.hasValue = strings.ToValidUTF8(string(in), "�"), true
		return nil, nil
	}
	if strings.HasPrefix(op, "screen.") || strings.HasPrefix(op, "shot.") {
		return o.screenOp(ctx, op, in)
	}
	if !strings.HasPrefix(op, "term.") || o.req.Terminal == nil {
		return nil, fmt.Errorf("no such operation %q", truncate(op, 40))
	}
	s, err := o.term()
	if err != nil {
		return nil, err
	}
	switch op {
	case "term.position":
		return []byte(strconv.FormatInt(s.Position(), 10)), nil
	case "term.send":
		return nil, o.send(ctx, s, s.EncodeTextBytes(string(in)))
	case "term.keys":
		names := strings.Split(string(in), "\n")
		if len(names) > 256 {
			return nil, errors.New("at most 256 keys at once")
		}
		data, err := s.EncodeKeys(names)
		if err != nil {
			return nil, err
		}
		return nil, o.send(ctx, s, data)
	case "term.peek":
		from, err := atoi(string(in), 0, 1<<62)
		if err != nil {
			return nil, err
		}
		r := s.Peek(from, peekMax)
		text := termsession.Plain(r.Data)
		return []byte(strconv.FormatInt(r.Next, 10) + "\n" + text), nil
	case "term.consume":
		// The raw position that is the end of the first n bytes of plain text
		// after from.
		a, b, ok := strings.Cut(string(in), " ")
		if !ok {
			return nil, errors.New("bad arguments")
		}
		from, err1 := atoi(a, 0, 1<<62)
		n, err2 := atoi(b, 0, peekMax)
		if err1 != nil || err2 != nil {
			return nil, errors.New("bad arguments")
		}
		return []byte(strconv.FormatInt(consume(s, from, int(n)), 10)), nil
	case "term.screen":
		v := s.Screen()
		return []byte(strings.Join(v.Lines, "\n")), nil
	case "term.wait_output":
		a, b, ok := strings.Cut(string(in), " ")
		if !ok {
			return nil, errors.New("bad arguments")
		}
		from, err1 := atoi(a, 0, 1<<62)
		ms, err2 := atoi(b, 0, int64(MaxTimeout/time.Millisecond))
		if err1 != nil || err2 != nil {
			return nil, errors.New("bad arguments")
		}
		return o.waitOutput(ctx, s, from, time.Duration(ms)*time.Millisecond), nil
	case "term.wait_silence":
		a, b, ok := strings.Cut(string(in), " ")
		if !ok {
			return nil, errors.New("bad arguments")
		}
		quiet, err1 := atoi(a, 1, int64(MaxTimeout/time.Millisecond))
		ms, err2 := atoi(b, 0, int64(MaxTimeout/time.Millisecond))
		if err1 != nil || err2 != nil {
			return nil, errors.New("bad arguments")
		}
		r := s.Wait(ctx, termsession.WaitOptions{From: -1, Silence: time.Duration(quiet) * time.Millisecond, Timeout: time.Duration(ms) * time.Millisecond})
		switch r.Reason {
		case termsession.WaitSilence:
			return []byte("silence"), nil
		case termsession.WaitTimeout:
			return []byte("timeout"), nil
		case termsession.WaitCancel:
			return nil, errors.New("cancelled: the script was stopped")
		}
		return []byte("ended"), nil
	case "term.alive":
		if s.Running() {
			return []byte("1"), nil
		}
		return []byte("0"), nil
	case "term.status":
		if s.Running() {
			return nil, nil
		}
		if i := s.Info(); i.ExitCode != nil {
			return []byte(strconv.Itoa(*i.ExitCode)), nil
		}
		return nil, nil
	}
	return nil, fmt.Errorf("no such operation %q", truncate(op, 40))
}

// check looks the script's terminal or screen up again.
func (o *ops) check(ctx context.Context) error {
	if o.req.Terminal != nil {
		_, err := o.term()
		return err
	}
	_, err := o.screenOp(ctx, "check", nil)
	return err
}

// screenOp passes an operation to the screen, and ends the script when the
// screen can't be used.
func (o *ops) screenOp(ctx context.Context, op string, in []byte) ([]byte, error) {
	if o.req.Screen == nil {
		return nil, fmt.Errorf("no such operation %q", truncate(op, 40))
	}
	out, err := o.req.Screen(ctx, op, in)
	switch {
	case err == nil:
		return out, nil
	case o.req.OwnerGone != nil && errors.Is(err, o.req.OwnerGone):
		o.cancel(errors.New("the client's token was revoked or has expired"))
		return nil, errors.New("cancelled: the client's token was revoked or has expired")
	case errors.Is(err, ErrGone):
		o.cancel(errGone)
		return nil, errors.New("ended: the screen is gone")
	case ctx.Err() != nil:
		return nil, errors.New("cancelled: the script was stopped")
	}
	return nil, err
}

// term finds the terminal again, and ends the script when it can't be used.
func (o *ops) term() (*termsession.Session, error) {
	s, err := o.req.Terminal()
	if err != nil {
		if o.req.OwnerGone != nil && errors.Is(err, o.req.OwnerGone) {
			o.cancel(errors.New("the client's token was revoked or has expired"))
			return nil, errors.New("cancelled: the client's token was revoked or has expired")
		}
		o.cancel(errGone)
		return nil, errors.New("ended: the terminal is gone")
	}
	return s, nil
}

// send types into the terminal. A person who took the keyboard ends the
// script: its input is over, and a script that goes on without it would only
// wait for answers that can't come.
func (o *ops) send(ctx context.Context, s *termsession.Session, data []byte) error {
	if len(data) > 1<<20 {
		return errors.New("at most 1 MiB at once")
	}
	err := s.Send(ctx, data)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, termsession.ErrTakenOver):
		o.cancel(errTakenOver)
		return errors.New("taken_over: a person took over the terminal's keyboard")
	case errors.Is(err, termsession.ErrEnded):
		return errors.New("ended: the terminal session has ended")
	case ctx.Err() != nil:
		return errors.New("cancelled: the script was stopped")
	}
	return err
}

var anyText = regexp.MustCompile(`[\s\S]`)

// waitOutput waits until there is visible output after from, the terminal
// ends, or d is up.
func (o *ops) waitOutput(ctx context.Context, s *termsession.Session, from int64, d time.Duration) []byte {
	if d <= 0 {
		return []byte("timeout")
	}
	r := s.Wait(ctx, termsession.WaitOptions{From: from, Pattern: anyText, Timeout: d})
	switch r.Reason {
	case termsession.WaitMatch:
		return []byte("output")
	case termsession.WaitTimeout, termsession.WaitCancel:
		return []byte("timeout")
	}
	return []byte("ended")
}

// consume turns "n bytes of plain text after from" into the raw position that
// ends them, so that a wait that matched in the middle of what was read
// leaves the rest for the next. The plain text of a prefix of the output is a
// prefix of the plain text in the usual case; where it is not (a carriage
// return rewrote a line) the position is the nearest that is.
func consume(s *termsession.Session, from int64, n int) int64 {
	r := s.Peek(from, peekMax)
	data := r.Data
	lo, hi := 0, len(data)
	for lo < hi {
		mid := (lo + hi) / 2
		if len(termsession.Plain(data[:mid])) >= n {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	for lo < len(data) && !utf8.RuneStart(data[lo]) {
		lo++
	}
	return r.From + int64(lo)
}

func atoi(s string, min, max int64) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < min || n > max {
		return 0, errors.New("bad arguments")
	}
	return n, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "") + "..."
	}
	return strings.ToValidUTF8(s, "?")
}

var _ = api.TerminalRunning
