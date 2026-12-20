package e2e

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/client"
)

type termOutput struct {
	mu   sync.Mutex
	buf  strings.Builder
	done bool
	err  error
	ch   chan struct{}
}

func (o *termOutput) text() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

func terminalBuiltin(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var env, machine string
	var steps *starlark.List
	cols, rows := 80, 24
	timeout := number(60)
	if err := starlark.UnpackArgs("terminal", args, kwargs, "env", &env, "machine", &machine, "steps", &steps, "cols?", &cols, "rows?", &rows, "timeout?", &timeout); err != nil {
		return nil, err
	}
	ac, err := s.cl()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Duration(float64(timeout)*float64(time.Second)))
	defer cancel()
	term, err := ac.c.OpenTerminal(ctx, env, machine, client.TerminalOptions{Cols: cols, Rows: rows})
	if err != nil {
		return nil, apiErr(err)
	}
	defer func() { _ = term.Close() }()
	res, err := playTerminal(ctx, term, steps)
	if err != nil {
		return nil, err
	}
	return res, nil
}

// playTerminal plays the steps of terminal() on an open terminal and returns
// {output, closed, exit_code}.
func playTerminal(ctx context.Context, term *client.Terminal, steps *starlark.List) (*starlark.Dict, error) {
	out := &termOutput{ch: make(chan struct{}, 1)}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := term.Read(buf)
			out.mu.Lock()
			out.buf.Write(buf[:n])
			if err != nil {
				out.done, out.err = true, err
			}
			out.mu.Unlock()
			select {
			case out.ch <- struct{}{}:
			default:
			}
			if err != nil {
				return
			}
		}
	}()
	waitFor := func(pred func(text string, done bool) bool, what string) error {
		for {
			out.mu.Lock()
			text, done := out.buf.String(), out.done
			out.mu.Unlock()
			if pred(text, done) {
				return nil
			}
			if done {
				return fmt.Errorf("the terminal ended while waiting for %s; output so far:\n%s", what, text)
			}
			select {
			case <-out.ch:
			case <-ctx.Done():
				return fmt.Errorf("timed out waiting for %s; output so far:\n%s", what, out.text())
			}
		}
	}
	from := 0
	for i := 0; i < steps.Len(); i++ {
		st, ok := steps.Index(i).(starlark.Tuple)
		if !ok || len(st) == 0 {
			return nil, fmt.Errorf("step %d is not a tuple", i)
		}
		kind, _ := starlark.AsString(st[0])
		switch kind {
		case "send":
			t, _ := starlark.AsString(st[1])
			if _, err := term.Write([]byte(t)); err != nil {
				return nil, err
			}
		case "expect":
			t, _ := starlark.AsString(st[1])
			// Only output after the previous expect counts, so that the same
			// prompt can be waited for twice.
			if err := waitFor(func(text string, _ bool) bool { return strings.Contains(text[from:], t) }, fmt.Sprintf("%q", t)); err != nil {
				return nil, err
			}
			from += strings.Index(out.text()[from:], t) + len(t)
		case "resize":
			var c, r int
			if len(st) != 3 {
				return nil, errors.New(`("resize", cols, rows)`)
			}
			if err := starlark.AsInt(st[1], &c); err != nil {
				return nil, err
			}
			if err := starlark.AsInt(st[2], &r); err != nil {
				return nil, err
			}
			if err := term.Resize(c, r); err != nil {
				return nil, err
			}
		case "eof":
			if err := waitFor(func(_ string, done bool) bool { return done }, "the shell to end"); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("step %d: unknown step %q (send, expect, resize, eof)", i, kind)
		}
	}
	out.mu.Lock()
	done, rerr := out.done, out.err
	out.mu.Unlock()
	code := starlark.Value(starlark.None)
	if done && (rerr == nil || errors.Is(rerr, io.EOF)) {
		if c, ok := term.ExitCode(); ok {
			code = starlark.MakeInt(c)
		}
	}
	return setExit(dictOf("output", out.text(), "closed", done), code), nil
}

func setExit(d *starlark.Dict, code starlark.Value) *starlark.Dict {
	_ = d.SetKey(starlark.String("exit_code"), code)
	return d
}

// webTerminalBuiltin is terminal() for the terminals the daemon keeps for the
// web UI: it attaches to one (it makes one when there is no id), plays the
// steps and leaves, so that the terminal stays.
func webTerminalBuiltin(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var env, machine, id string
	var steps *starlark.List
	cols, rows := 80, 24
	timeout := number(60)
	if err := starlark.UnpackArgs("web_terminal", args, kwargs, "env", &env, "machine", &machine, "steps", &steps, "id?", &id, "cols?", &cols, "rows?", &rows, "timeout?", &timeout); err != nil {
		return nil, err
	}
	ac, err := s.cl()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Duration(float64(timeout)*float64(time.Second)))
	defer cancel()
	if id == "" {
		wt, err := ac.c.CreateWebTerminal(ctx, env, machine, cols, rows)
		if err != nil {
			return nil, apiErr(err)
		}
		id = wt.ID
	}
	term, err := ac.c.AttachWebTerminal(ctx, env, machine, id, client.TerminalOptions{Cols: cols, Rows: rows})
	if err != nil {
		return nil, apiErr(err)
	}
	defer func() { _ = term.Close() }()
	res, err := playTerminal(ctx, term, steps)
	if err != nil {
		return nil, err
	}
	_ = res.SetKey(starlark.String("id"), starlark.String(id))
	_ = res.SetKey(starlark.String("ended"), starlark.String(term.Ended()))
	return res, nil
}

func webTerminalsBuiltin(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var env, machine string
	if err := starlark.UnpackArgs("web_terminals", args, kwargs, "env", &env, "machine", &machine); err != nil {
		return nil, err
	}
	ac, err := s.cl()
	if err != nil {
		return nil, err
	}
	list, err := ac.c.WebTerminals(s.ctx, env, machine)
	if err != nil {
		return nil, apiErr(err)
	}
	return goToStarlark(list)
}

func webTerminalEndBuiltin(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var env, machine, id string
	if err := starlark.UnpackArgs("web_terminal_end", args, kwargs, "env", &env, "machine", &machine, "id", &id); err != nil {
		return nil, err
	}
	ac, err := s.cl()
	if err != nil {
		return nil, err
	}
	if err := ac.c.EndWebTerminal(s.ctx, env, machine, id); err != nil {
		return nil, apiErr(err)
	}
	return starlark.None, nil
}
