package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
)

// LogsQuery is a search of a machine's logs. Zero fields take the daemon's
// defaults: newest first, 200 records, no filter.
type LogsQuery struct {
	Since, Until time.Time
	// Text is a plain string the message contains, not case sensitive.
	Text string
	// Severity is this severity and the more severe ones.
	Severity api.LogSeverity
	Unit     string
	Boot     string
	// Trace is a trace id: the records an application wrote inside it.
	Trace string
	// Source is "journal" or "otlp"; empty for both.
	Source api.LogRecordSource
	// Asc gives the oldest first.
	Asc   bool
	Limit int
	// Page is the Next of the answer before.
	Page string
}

func (q LogsQuery) values() url.Values {
	v := url.Values{}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.UTC().Format(time.RFC3339Nano))
	}
	if !q.Until.IsZero() {
		v.Set("until", q.Until.UTC().Format(time.RFC3339Nano))
	}
	if q.Text != "" {
		v.Set("q", q.Text)
	}
	if q.Severity != "" {
		v.Set("severity", string(q.Severity))
	}
	if q.Unit != "" {
		v.Set("unit", q.Unit)
	}
	if q.Boot != "" {
		v.Set("boot", q.Boot)
	}
	if q.Trace != "" {
		v.Set("trace", q.Trace)
	}
	if q.Source != "" {
		v.Set("source", string(q.Source))
	}
	if q.Asc {
		v.Set("order", "asc")
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Page != "" {
		v.Set("page", q.Page)
	}
	return v
}

// QueryLogs searches the logs kept for a machine. The text of a record is what
// the machine wrote, control characters included: show it with package
// logtext (or the equivalent), never raw.
func (c *Client) QueryLogs(ctx context.Context, env, machine string, q LogsQuery) (api.LogPage, error) {
	path := machinePath(env, machine) + "/logs"
	if v := q.values(); len(v) > 0 {
		path += "?" + v.Encode()
	}
	var out api.LogPage
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}

// MachineLogStatus says whether logs are kept for a machine and how it goes.
func (c *Client) MachineLogStatus(ctx context.Context, env, machine string) (api.LogStatus, error) {
	var out api.LogStatus
	err := c.do(ctx, "GET", machinePath(env, machine)+"/logs/status", nil, &out)
	return out, err
}

// EnvironmentLogStatus is the log status of the machines of an environment (only
// the named ones if there are some) and what the store holds.
func (c *Client) EnvironmentLogStatus(ctx context.Context, env string, machines ...string) (api.EnvironmentLogStatus, error) {
	path := envPath(env) + "/logs/status"
	if len(machines) > 0 {
		path += "?machines=" + url.QueryEscape(strings.Join(machines, ","))
	}
	var out api.EnvironmentLogStatus
	err := c.do(ctx, "GET", path, nil, &out)
	return out, err
}

// SetMachineLogs records a person's choice for a machine's logs: Enabled true or
// false, or nil to forget the choice.
func (c *Client) SetMachineLogs(ctx context.Context, env, machine string, s api.LogSettings) (api.LogStatus, error) {
	var out api.LogStatus
	err := c.do(ctx, "PUT", machinePath(env, machine)+"/logs/settings", s, &out)
	return out, err
}

// DeleteMachineLogs removes everything kept for a machine.
func (c *Client) DeleteMachineLogs(ctx context.Context, env, machine string) (api.LogsDeleted, error) {
	var out api.LogsDeleted
	err := c.do(ctx, "DELETE", machinePath(env, machine)+"/logs", nil, &out)
	return out, err
}

// LogEvent is one event of FollowLogs: a record, or the status.
type LogEvent struct {
	Record *api.LogRecord
	Status *api.LogStatus
}

// FollowLogs delivers the records of a machine as they are kept to fn, with
// the status when it changes, until ctx ends, fn returns an error, or the daemon
// answers with a definite refusal. After is the id of the last record the caller
// has (empty: from now on). A connection that drops, or a reader the daemon cut
// off for being slow, is resumed from the last record delivered, so fn sees each
// record once and in order. The filters of q (Text, Severity, Unit) apply.
func (c *Client) FollowLogs(ctx context.Context, env, machine string, q LogsQuery, after string, fn func(LogEvent) error) error {
	v := url.Values{}
	if q.Text != "" {
		v.Set("q", q.Text)
	}
	if q.Severity != "" {
		v.Set("severity", string(q.Severity))
	}
	if q.Unit != "" {
		v.Set("unit", q.Unit)
	}
	failures := 0
	for {
		path := machinePath(env, machine) + "/logs/follow"
		vv := url.Values{}
		for k, x := range v {
			vv[k] = x
		}
		if after != "" {
			vv.Set("after", after)
		}
		if len(vv) > 0 {
			path += "?" + vv.Encode()
		}
		delivered, err := c.followLogsOnce(ctx, path, &after, fn)
		var cb *callbackError
		if errors.As(err, &cb) {
			return cb.err
		}
		if err != nil && (ctx.Err() != nil || !retryable(err)) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if delivered {
			failures = 0
		}
		failures++
		if failures > c.retry.MaxAttempts {
			if err == nil {
				err = errStreamEnded
			}
			return err
		}
		if err := sleep(ctx, c.retry.delay(failures)); err != nil {
			return err
		}
	}
}

func (c *Client) followLogsOnce(ctx context.Context, path string, after *string, fn func(LogEvent) error) (delivered bool, err error) {
	resp, err := c.openStream(ctx, path, "")
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	rd := newSSEReader(resp.Body)
	for {
		ev, err := rd.next()
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				err = nil
			}
			return delivered, err
		}
		var le LogEvent
		switch ev.Event {
		case api.LogEventRecord:
			var r api.LogRecord
			if err := json.Unmarshal([]byte(ev.Data), &r); err != nil {
				return delivered, err
			}
			le.Record = &r
			*after = r.ID
		case api.LogEventStatus:
			var s api.LogStatus
			if err := json.Unmarshal([]byte(ev.Data), &s); err != nil {
				return delivered, err
			}
			le.Status = &s
		case api.LogEventLagged:
			return delivered, nil // too slow: reconnect from the last record
		default:
			continue
		}
		delivered = true
		if err := fn(le); err != nil {
			return delivered, &callbackError{err}
		}
	}
}
