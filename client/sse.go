package client

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// maxEventSize bounds one event's data, so a broken or hostile server can't
// make the client buffer without limit.
const maxEventSize = 8 << 20

type sseEvent struct {
	ID    string
	Event string
	Data  string
}

// sseReader parses a text/event-stream.
type sseReader struct{ r *bufio.Reader }

func newSSEReader(r io.Reader) *sseReader { return &sseReader{r: bufio.NewReaderSize(r, 64<<10)} }

func (s *sseReader) line() (string, error) {
	var sb strings.Builder
	for {
		part, isPrefix, err := s.r.ReadLine()
		if err != nil {
			return "", err
		}
		sb.Write(part)
		if sb.Len() > maxEventSize {
			return "", errors.New("event is too large")
		}
		if !isPrefix {
			return sb.String(), nil
		}
	}
}

// next returns the next event, skipping comments (heartbeats).
func (s *sseReader) next() (sseEvent, error) {
	var ev sseEvent
	var data []string
	have := false
	for {
		line, err := s.line()
		if err != nil {
			return sseEvent{}, err
		}
		switch {
		case line == "":
			if have {
				ev.Data = strings.Join(data, "\n")
				return ev, nil
			}
		case strings.HasPrefix(line, ":"):
		default:
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "id":
				ev.ID, have = value, true
			case "event":
				ev.Event, have = value, true
			case "data":
				data, have = append(data, value), true
			}
		}
	}
}

// RetryPolicy controls reconnecting of event streams.
type RetryPolicy struct {
	// MaxAttempts is how many connection attempts in a row may fail before
	// giving up (default 30, about two minutes with the default delays). A
	// daemon being restarted refuses connections from the moment it stops
	// listening, which can be the 30 seconds it gives running operations to
	// finish, until it is back up. An attempt that delivers an event resets
	// the count.
	MaxAttempts  int
	InitialDelay time.Duration // default 200 ms
	MaxDelay     time.Duration // default 5 s
}

func (p RetryPolicy) withDefaults() RetryPolicy {
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = 30
	}
	if p.InitialDelay <= 0 {
		p.InitialDelay = 200 * time.Millisecond
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = 5 * time.Second
	}
	return p
}

func (p RetryPolicy) delay(failures int) time.Duration {
	d := p.InitialDelay
	for i := 1; i < failures && d < p.MaxDelay; i++ {
		d *= 2
	}
	return min(d, p.MaxDelay)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// openStream starts a GET for an event stream.
func (c *Client) openStream(ctx context.Context, path, lastID string) (*http.Response, error) {
	req, err := c.newRequest(ctx, "GET", path, nil, "")
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, errorFromResponse(resp, data)
	}
	return resp, nil
}

// retryable reports whether a failed attempt is worth repeating: network
// errors and server-side trouble are, a definite answer from the server
// (404, 401, 400...) isn't.
func retryable(err error) bool {
	var e *Error
	if errors.As(err, &e) {
		return e.StatusCode >= 500
	}
	return true
}

var errStreamEnded = fmt.Errorf("event stream ended")
