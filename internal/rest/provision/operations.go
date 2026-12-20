package provision

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/rest/response"
)

func (h *Handler) listOperations(w http.ResponseWriter, r *http.Request, _ params) {
	q := r.URL.Query()
	env := q.Get("environment")
	if env != "" && !api.ValidName(env) {
		response.InvalidField(w, "/environment", "not a valid name")
		return
	}
	machine := q.Get("machine")
	if machine != "" {
		if !api.ValidName(machine) {
			response.InvalidField(w, "/machine", "not a valid name")
			return
		}
		if env == "" {
			response.InvalidField(w, "/environment", "needed with machine: a machine is named in an environment")
			return
		}
	}
	limit := 50
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 500 {
			response.InvalidField(w, "/limit", "must be an integer from 1 to 500")
			return
		}
		limit = n
	}
	ops := h.d.Operations.ListMachine(env, machine, limit)
	if ops == nil {
		ops = []api.Operation{}
	}
	response.Sync(w, ops)
}

func (h *Handler) getOperation(w http.ResponseWriter, r *http.Request, p params) {
	op, err := h.d.Operations.Get(p["id"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, op)
}

func (h *Handler) cancelOperation(w http.ResponseWriter, r *http.Request, p params) {
	op, err := h.d.Operations.Cancel(p["id"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Accepted(w, op)
}

// --- Server-sent events ---------------------------------------------------

// sse writes an event stream. Every write gets a deadline, so a client that
// stops reading without disconnecting can't hold the handler forever.
type sse struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

const sseWriteTimeout = 30 * time.Second

// startSSE sends the headers. It returns nil after writing an error if the
// connection can't stream.
func startSSE(w http.ResponseWriter) *sse {
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // proxies must not hold events back
	w.WriteHeader(http.StatusOK)
	s := &sse{w: w, rc: rc}
	// The opening comment gets the headers to the client at once, even if
	// the first event is a while away.
	if err := s.comment("stream open"); err != nil {
		return nil
	}
	return s
}

func (s *sse) write(text string) error {
	_ = s.rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
	if _, err := io.WriteString(s.w, text); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s *sse) comment(text string) error { return s.write(": " + text + "\n\n") }

// event writes one event. data must not contain a newline (JSON never does).
func (s *sse) event(id int64, event string, data []byte) error {
	out := make([]byte, 0, len(data)+48)
	if id > 0 {
		out = append(out, "id: "...)
		out = strconv.AppendInt(out, id, 10)
		out = append(out, '\n')
	}
	out = append(out, "event: "...)
	out = append(out, event...)
	out = append(out, "\ndata: "...)
	out = append(out, data...)
	out = append(out, '\n', '\n')
	return s.write(string(out))
}

// eventID writes one event with a text id (a log record's), which a browser
// sends back as Last-Event-ID when it reconnects. id must be printable.
func (s *sse) eventID(id, event string, data []byte) error {
	out := make([]byte, 0, len(data)+len(id)+48)
	if id != "" {
		out = append(out, "id: "...)
		out = append(out, id...)
		out = append(out, '\n')
	}
	out = append(out, "event: "...)
	out = append(out, event...)
	out = append(out, "\ndata: "...)
	out = append(out, data...)
	out = append(out, '\n', '\n')
	return s.write(string(out))
}

// pump calls next until it ends, sending a comment every heartbeat so idle
// streams stay open through proxies, and so a vanished client is noticed by
// the failing write. It returns when the client leaves (ctx ends), next
// returns io.EOF, or a write fails.
func (h *Handler) pump(ctx context.Context, s *sse, next func(ctx context.Context) (id int64, event string, data []byte, err error)) {
	for {
		nctx, cancel := context.WithTimeout(ctx, h.d.Heartbeat)
		id, event, data, err := next(nctx)
		cancel()
		switch {
		case err == nil:
			if s.event(id, event, data) != nil {
				return
			}
		case ctx.Err() != nil, errors.Is(err, io.EOF), errors.Is(err, engine.ErrStreamClosed):
			return
		case errors.Is(err, context.DeadlineExceeded):
			if s.comment("keep-alive") != nil {
				return
			}
		default:
			h.log.Error("event stream failed", "error", err)
			return
		}
	}
}

func (h *Handler) streamOperation(w http.ResponseWriter, r *http.Request, p params) {
	var after int64
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			response.InvalidField(w, "/Last-Event-ID", "must be a non-negative integer")
			return
		}
		after = n
	}
	// Open the stream before answering, so an unknown ID is a clean 404.
	stream, err := h.d.Operations.Stream(p["id"], after)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	defer func() { _ = stream.Close() }()
	s := startSSE(w)
	if s == nil {
		return
	}
	h.pump(r.Context(), s, func(ctx context.Context) (int64, string, []byte, error) {
		ev, err := stream.Next(ctx)
		return ev.ID, ev.Kind, ev.Data, err
	})
}

func (h *Handler) streamEvents(w http.ResponseWriter, r *http.Request, _ params) {
	ws, err := h.d.Engine.WatchState(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	defer ws.Close()
	s := startSSE(w)
	if s == nil {
		return
	}
	next := func(ctx context.Context) (int64, string, []byte, error) {
		ev, err := ws.Next(ctx)
		if err != nil {
			return 0, "", nil, err
		}
		data, merr := jsonMarshal(ev)
		if merr != nil {
			return 0, "", nil, merr
		}
		return 0, string(ev.Kind), data, nil
	}
	if h.d.Tailnet != nil {
		next = h.withOverviewEvents(r.Context(), next, h.d.Tailnet.Subscribe, api.StateKindTailnet, func(c context.Context) api.StateEvent {
			return api.StateEvent{Kind: api.StateKindTailnet, Tailnet: ptr(h.tailnetOverview(c))}
		})
	}
	if h.d.Egress != nil {
		next = h.withOverviewEvents(r.Context(), next, h.d.Egress.Subscribe, api.StateKindEgress, func(c context.Context) api.StateEvent {
			return api.StateEvent{Kind: api.StateKindEgress, Egress: ptr(h.egressOverview(c))}
		})
	}
	if h.d.SSHAgent != nil {
		next = h.withOverviewEvents(r.Context(), next, h.d.SSHAgent.Subscribe, api.StateKindSSHAgent, func(c context.Context) api.StateEvent {
			return api.StateEvent{Kind: api.StateKindSSHAgent, SSHAgent: ptr(h.sshAgentOverview(c))}
		})
	}
	if h.d.Introspect != nil {
		next = h.withOverviewEvents(r.Context(), next, h.d.Introspect.Subscribe, api.StateKindIntrospection, func(c context.Context) api.StateEvent {
			return api.StateEvent{Kind: api.StateKindIntrospection, Introspection: ptr(h.d.Introspect.Overview(c))}
		})
	}
	if h.d.Changes != nil {
		next = h.withOverviewEvents(r.Context(), next, h.d.Changes.Subscribe, api.StateKindChanges, func(context.Context) api.StateEvent {
			return api.StateEvent{Kind: api.StateKindChanges, Latest: h.d.Changes.Latest()}
		})
	}
	if h.d.Volumes != nil {
		next = h.withOverviewEvents(r.Context(), next, h.d.Volumes.Subscribe, api.StateKindVolumes, func(c context.Context) api.StateEvent {
			return api.StateEvent{Kind: api.StateKindVolumes, Volumes: ptr(h.d.Volumes.Overview(c))}
		})
	}
	if h.d.Plugins != nil {
		next = h.withOverviewEvents(r.Context(), next, h.d.Plugins.Subscribe, api.StateKindPlugins, func(context.Context) api.StateEvent {
			return api.StateEvent{Kind: api.StateKindPlugins, Plugins: ptr(h.d.Plugins.Overview())}
		})
	}
	h.pump(r.Context(), s, next)
}

// withOverviewEvents adds an overview event (tailnet, egress) to a stream: after the snapshot,
// and again whenever the overview differs from the one last sent. Machines
// that stop, start or go away change it without the feature saying anything,
// so it is looked at after every other event too.
func (h *Handler) withOverviewEvents(ctx context.Context, next func(context.Context) (int64, string, []byte, error), subscribe func() (<-chan struct{}, func()), kind api.StateKind, build func(context.Context) api.StateEvent) func(context.Context) (int64, string, []byte, error) {
	type item struct {
		id    int64
		event string
		data  []byte
		err   error
	}
	items := make(chan item)
	// next blocks until an event comes; it runs on its own so that the
	// tailnet's changes can be waited for at the same time.
	go func() {
		for {
			var it item
			it.id, it.event, it.data, it.err = next(ctx)
			select {
			case items <- it:
			case <-ctx.Done():
				return
			}
			if it.err != nil && !errors.Is(it.err, context.DeadlineExceeded) {
				return
			}
		}
	}()
	changes, cancel := subscribe()
	var queued []item
	var last []byte
	var pendingOverview bool
	// Nothing is said before the first event of the stream, which is the snapshot (the API promises it is first): a change
	// that is signalled between the subscription and that event is not news to a client that has not seen anything yet.
	var started bool
	context.AfterFunc(ctx, cancel)
	overview := func(c context.Context) (item, bool) {
		pendingOverview = false
		data, err := jsonMarshal(build(c))
		if err != nil || string(data) == string(last) {
			return item{}, false
		}
		last = data
		return item{event: string(kind), data: data}, true
	}
	return func(c context.Context) (int64, string, []byte, error) {
		for {
			if len(queued) > 0 {
				it := queued[0]
				queued = queued[1:]
				return it.id, it.event, it.data, it.err
			}
			if pendingOverview && started {
				if it, ok := overview(c); ok {
					return it.id, it.event, it.data, nil
				}
			}
			select {
			case it := <-items:
				if it.err != nil {
					return 0, "", nil, it.err
				}
				pendingOverview, started = true, true
				queued = append(queued, it)
			case <-changes:
				pendingOverview = true
			case <-c.Done():
				return 0, "", nil, c.Err()
			}
		}
	}
}

func ptr[T any](v T) *T { return &v }
