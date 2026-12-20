package e2e

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// collector gathers the events of an operation as the stream delivers them.
type collector struct {
	mu     sync.Mutex
	t0     time.Time
	events []starlark.Value
	output strings.Builder
	steps  []string
}

func (c *collector) add(ev api.OperationEvent) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := time.Since(c.t0).Milliseconds()
	d := dictOf("kind", string(ev.Kind), "time", ev.Time.UTC().Format(time.RFC3339Nano), "at_ms", at)
	set := func(k string, v any) { _ = d.SetKey(starlark.String(k), mustStar(v)) }
	if ev.Machine != "" {
		set("machine", string(ev.Machine))
	}
	switch ev.Kind {
	case api.EventStep:
		set("message", ev.Message)
		c.steps = append(c.steps, ev.Message)
	case api.EventProgress:
		set("message", ev.Message)
		if ev.Percent != nil {
			set("percent", *ev.Percent)
		}
	case api.EventOutput:
		set("provisioner", string(ev.Provisioner))
		set("stream", string(ev.Stream))
		set("text", string(ev.Data))
		c.output.Write(ev.Data)
	case api.EventDone:
		if ev.Operation != nil {
			set("status", string(ev.Operation.Status))
			if ev.Operation.Error != "" {
				set("error", ev.Operation.Error)
			}
		}
	}
	c.events = append(c.events, d)
	return nil
}

func mustStar(v any) starlark.Value {
	s, err := toStarlark(v)
	if err != nil {
		return starlark.String(fmt.Sprint(v))
	}
	return s
}

// opDict is the value a scenario sees for an operation.
func opDict(op api.Operation, c *collector) *starlark.Dict {
	v, _ := goToStarlark(op)
	d := v.(*starlark.Dict)
	if c == nil {
		c = &collector{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	steps := make([]starlark.Value, len(c.steps))
	for i, s := range c.steps {
		steps[i] = starlark.String(s)
	}
	_ = d.SetKey(starlark.String("events"), starlark.NewList(append([]starlark.Value(nil), c.events...)))
	_ = d.SetKey(starlark.String("output"), starlark.String(c.output.String()))
	_ = d.SetKey(starlark.String("steps"), starlark.NewList(steps))
	_ = d.SetKey(starlark.String("ok"), starlark.Bool(op.Status == api.OpSucceeded))
	_ = d.SetKey(starlark.String("elapsed_ms"), starlark.MakeInt64(time.Since(c.t0).Milliseconds()))
	return d
}

// finishOp follows an operation to its end (or returns its handle at once).
func (s *Session) finishOp(ac *apiClient, op *client.Operation, t0 time.Time, wait bool) (starlark.Value, error) {
	if !wait {
		return opDict(op.Operation, &collector{t0: t0}), nil
	}
	return s.followOp(ac, op.ID, t0, "succeeded", 0)
}

// followOp follows an operation and judges its end against want
// ("succeeded", "failed", "cancelled" or "any"). With timeout > 0 it returns
// the events so far when the time runs out, with status "running".
func (s *Session) followOp(ac *apiClient, id string, t0 time.Time, want string, timeout time.Duration) (starlark.Value, error) {
	c := &collector{t0: t0}
	ctx := s.ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	final, err := ac.c.FollowOperation(ctx, id, c.add)
	if err != nil {
		if timeout > 0 && errors.Is(err, context.DeadlineExceeded) && s.ctx.Err() == nil {
			cur, gerr := ac.c.GetOperation(s.ctx, id)
			if gerr != nil {
				return nil, apiErr(gerr)
			}
			return opDict(cur, c), nil
		}
		return nil, apiErr(err)
	}
	return judgeOp(final, c, want)
}

// judgeOp compares an operation's end with what the scenario wanted.
func judgeOp(final api.Operation, c *collector, want string) (starlark.Value, error) {
	d := opDict(final, c)
	if want == "any" || string(final.Status) == want {
		return d, nil
	}
	msg := fmt.Sprintf("operation %s %s", final.Action, final.Status)
	if want != "succeeded" {
		msg += fmt.Sprintf(", wanted %s", want)
	}
	if final.Error != "" {
		msg += ": " + final.Error
	}
	if out := strings.TrimSpace(c.outputString()); out != "" {
		msg += "\n  last output:\n    " + strings.ReplaceAll(tailLines(out, 25), "\n", "\n    ")
	}
	_ = d.SetKey(starlark.String("failed"), starlark.True)
	return nil, &failure{Msg: msg, Value: d}
}

func tailLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = append([]string{fmt.Sprintf("... (%d earlier lines)", len(lines)-n)}, lines[len(lines)-n:]...)
	}
	return strings.Join(lines, "\n")
}

// opID accepts an operation dict or an id.
func opID(v starlark.Value) (string, error) {
	switch x := v.(type) {
	case starlark.String:
		return string(x), nil
	case *starlark.Dict:
		if id := dictString(x, "id"); id != "" {
			return id, nil
		}
	}
	return "", fmt.Errorf("expected an operation (a dict with an id) or an id, got %s", v.Type())
}

func opBuiltins() []builtinDef {
	secs := func(f number) time.Duration { return time.Duration(float64(f) * float64(time.Second)) }
	return []builtinDef{
		{Name: "op_wait", Usage: `op_wait(op, want="succeeded", timeout=0)`, API: true, CanFail: true,
			Doc: "Follows an operation (from the first event) to its end and returns it with all its events and output. `want` is the status it must end in: succeeded, failed, cancelled or any. With a timeout, an operation still running at that time is returned with status running instead of waited for.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var op starlark.Value
				want := "succeeded"
				var timeout number
				if err := starlark.UnpackArgs("op_wait", args, kwargs, "op", &op, "want?", &want, "timeout?", &timeout); err != nil {
					return nil, err
				}
				id, err := opID(op)
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				return s.followOp(ac, id, time.Now(), want, secs(timeout))
			}},
		{Name: "op_events", Usage: "op_events(op, timeout=2)", API: true, CanFail: true,
			Doc: "What an operation has said so far, for looking at a running one: follows the stream for up to `timeout` seconds and returns the operation (status running if it has not ended) with its events and output.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var op starlark.Value
				timeout := number(2)
				if err := starlark.UnpackArgs("op_events", args, kwargs, "op", &op, "timeout?", &timeout); err != nil {
					return nil, err
				}
				id, err := opID(op)
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				return s.followOp(ac, id, time.Now(), "any", secs(timeout))
			}},
		{Name: "op_get", Usage: "op_get(id)", API: true, CanFail: true, Doc: "GET one operation, without its events.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var op starlark.Value
				if err := starlark.UnpackArgs("op_get", args, kwargs, "op", &op); err != nil {
					return nil, err
				}
				id, err := opID(op)
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.GetOperation(s.ctx, id)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "ops", Usage: `ops(env="", limit=0, machine="")`, API: true, CanFail: true,
			Doc: "Lists recent operations, newest first. With `machine` (of `env`, which is then required), only those that covered that machine; the filter applies before `limit`.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				var limit int
				if err := starlark.UnpackArgs("ops", args, kwargs, "env?", &env, "limit?", &limit, "machine?", &machine); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				v, err := ac.c.ListMachineOperations(s.ctx, env, machine, limit)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(v)
			}},
		{Name: "cancel", Usage: "cancel(op)", API: true, CanFail: true, Doc: "Asks a running operation to stop (what Ctrl-C does in the CLI). Follow it with op_wait(op, want=\"cancelled\").",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var op starlark.Value
				if err := starlark.UnpackArgs("cancel", args, kwargs, "op", &op); err != nil {
					return nil, err
				}
				id, err := opID(op)
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				return starlark.None, apiErr(ac.c.CancelOperation(s.ctx, id))
			}},
		{Name: "op_output", Usage: `op_output(op, machine="", provisioner="", stream="")`,
			Doc: "The output text of an operation (from its events), narrowed to a machine, a provisioner or a stream (stdout, stderr).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var op *starlark.Dict
				var machine, prov, stream string
				if err := starlark.UnpackArgs("op_output", args, kwargs, "op", &op, "machine?", &machine, "provisioner?", &prov, "stream?", &stream); err != nil {
					return nil, err
				}
				evs, _ := dictGet2(op, "events").(*starlark.List)
				var b strings.Builder
				if evs != nil {
					for i := 0; i < evs.Len(); i++ {
						e, ok := evs.Index(i).(*starlark.Dict)
						if !ok || dictString(e, "kind") != "output" {
							continue
						}
						if (machine != "" && dictString(e, "machine") != machine) || (prov != "" && dictString(e, "provisioner") != prov) || (stream != "" && dictString(e, "stream") != stream) {
							continue
						}
						b.WriteString(dictString(e, "text"))
					}
				}
				return starlark.String(b.String()), nil
			}},
		{Name: "events", Usage: `events(count=0, until="", timeout=5)`, API: true, CanFail: true,
			Doc: "Listens to the live state stream (GET /events) and returns what arrived, each as a dict with at_ms (milliseconds since the call). It stops after `count` events, at the first event whose kind is `until` (snapshot, environment, environment_removed, operation, boxes, server), or when `timeout` seconds have passed.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var count int
				var until string
				timeout := number(5)
				if err := starlark.UnpackArgs("events", args, kwargs, "count?", &count, "until?", &until, "timeout?", &timeout); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				ctx, cancel := context.WithTimeout(s.ctx, secs(timeout))
				defer cancel()
				w := ac.c.WatchState(ctx)
				defer w.Close()
				t0 := time.Now()
				var out []starlark.Value
				for {
					ev, err := w.Next()
					if err != nil {
						if ctx.Err() != nil && s.ctx.Err() == nil {
							break
						}
						return nil, apiErr(err)
					}
					v, err := goToStarlark(ev)
					if err != nil {
						return nil, err
					}
					d := v.(*starlark.Dict)
					_ = d.SetKey(starlark.String("at_ms"), starlark.MakeInt64(time.Since(t0).Milliseconds()))
					out = append(out, d)
					if (count > 0 && len(out) >= count) || (until != "" && string(ev.Kind) == until) {
						break
					}
				}
				return starlark.NewList(out), nil
			}},
		{Name: "terminal", Usage: `terminal(env, machine, steps, cols=80, rows=24, timeout=60)`, API: true, CanFail: true,
			Doc: "Opens the machine's terminal (WebSocket) and plays steps, a list of tuples: (\"expect\", text) waits until the output so far contains text; (\"send\", text) types it; (\"resize\", cols, rows); (\"eof\",) waits for the shell to end. Returns {output, exit_code, closed}. An expect that times out fails with the output so far.",
			Fn:  terminalBuiltin},
		{Name: "web_terminal", Usage: `web_terminal(env, machine, steps, id=None, cols=80, rows=24, timeout=60)`, API: true, CanFail: true,
			Doc: "Like terminal(), for the terminals the daemon keeps for the web UI: it attaches to the kept terminal `id` (it makes one when there is none), plays the steps and leaves, and the terminal stays, as when a page is reloaded. Output starts with the repaint of what the terminal showed. Returns {id, output, exit_code, closed, ended}; `ended` is the reason the terminal ended, when it ended other than by its shell's exit.",
			Fn:  webTerminalBuiltin},
		{Name: "web_terminals", Usage: `web_terminals(env, machine)`, API: true,
			Doc: "Lists the kept terminals of a machine (GET .../web-terminals): {id, state, exit_code, reason, cols, rows, viewers, detached_since, expires_at, kept_until, full_screen, ...}.",
			Fn:  webTerminalsBuiltin},
		{Name: "web_terminal_end", Usage: `web_terminal_end(env, machine, id)`, API: true, CanFail: true,
			Doc: "Ends a kept terminal (\"End session\"), or removes one that has ended from the list.",
			Fn:  webTerminalEndBuiltin},
	}
}

func dictGet2(d *starlark.Dict, key string) starlark.Value {
	v, ok, _ := d.Get(starlark.String(key))
	if !ok {
		return nil
	}
	return v
}

func (c *collector) outputString() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.output.String()
}

// follower follows an operation in the background, so that a scenario can do
// something else (restart the daemon, cancel the operation) while it listens.
type follower struct {
	c      *collector
	id     string
	cancel context.CancelFunc
	done   chan struct{}
	final  api.Operation
	err    error
}

func (s *Session) startFollower(ac *apiClient, id string) string {
	ctx, cancel := context.WithCancel(s.ctx)
	f := &follower{c: &collector{t0: time.Now()}, id: id, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(f.done)
		f.final, f.err = ac.c.FollowOperation(ctx, id, f.c.add)
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.followers == nil {
		s.followers = map[string]*follower{}
	}
	h := fmt.Sprintf("follow-%d", len(s.followers)+1)
	s.followers[h] = f
	return h
}

func (s *Session) stopFollowers() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.followers {
		f.cancel()
	}
}

func (s *Session) follower(h string) (*follower, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.followers[h]
	if f == nil {
		return nil, fmt.Errorf("no follower %q (op_follow returns one)", h)
	}
	return f, nil
}

func followerBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "op_follow", Usage: "op_follow(op)", API: true, CanFail: true,
			Doc: "Starts following an operation in the background (with the client's own reconnecting, as the CLI does) and returns a handle for follow_events and follow_wait. Use it to do something to the daemon or the operation while it is being watched.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var op starlark.Value
				if err := starlark.UnpackArgs("op_follow", args, kwargs, "op", &op); err != nil {
					return nil, err
				}
				id, err := opID(op)
				if err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				return starlark.String(s.startFollower(ac, id)), nil
			}},
		{Name: "follow_events", Usage: "follow_events(handle)", CanFail: true,
			Doc: "What a background follower has received so far, as an operation dict (status running until it ends). Does not wait.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var h string
				if err := starlark.UnpackArgs("follow_events", args, kwargs, "handle", &h); err != nil {
					return nil, err
				}
				f, err := s.follower(h)
				if err != nil {
					return nil, err
				}
				op := api.Operation{ID: f.id, Status: api.OpRunning}
				select {
				case <-f.done:
					if f.err != nil {
						return nil, fmt.Errorf("the follower ended with an error: %w", f.err)
					}
					op = f.final
				default:
				}
				return opDict(op, f.c), nil
			}},
		{Name: "follow_wait", Usage: `follow_wait(handle, want="succeeded", timeout=600)`, CanFail: true,
			Doc: "Waits for a background follower to see the operation end, and returns it judged like op_wait.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var h string
				want := "succeeded"
				timeout := number(600)
				if err := starlark.UnpackArgs("follow_wait", args, kwargs, "handle", &h, "want?", &want, "timeout?", &timeout); err != nil {
					return nil, err
				}
				f, err := s.follower(h)
				if err != nil {
					return nil, err
				}
				select {
				case <-f.done:
				case <-time.After(time.Duration(float64(timeout) * float64(time.Second))):
					return nil, fmt.Errorf("the operation had not ended after %vs", float64(timeout))
				case <-s.ctx.Done():
					return nil, s.ctx.Err()
				}
				if f.err != nil {
					return nil, fmt.Errorf("the follower ended with an error: %w", f.err)
				}
				return judgeOp(f.final, f.c, want)
			}},
	}
}
