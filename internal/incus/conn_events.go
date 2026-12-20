package incus

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	client "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

// Events implements API.
func (c *Conn) Events(ctx context.Context) (EventStream, error) {
	srv, err := c.eventServer()
	if err != nil {
		return nil, err
	}
	// Asking a client for events turns its event handling on for good, after
	// which operation waits reuse that socket. It is filtered to lifecycle
	// events and never sees the operation events a wait needs, so those waits
	// would hang; hence each stream gets a connection of its own and the shared
	// one keeps waiting by polling.
	l, err := srv.GetEventsByType([]string{api.EventTypeLifecycle})
	if err != nil {
		if isConnErr(err) {
			srv.Disconnect()
			return nil, c.unavailable(err)
		}
		srv.Disconnect()
		return nil, err
	}
	s := &eventStream{l: l, ch: make(chan Event, 512), done: make(chan struct{})}
	_, err = l.AddHandler(nil, func(ev api.Event) {
		if e, ok := lifecycle(ev); ok {
			select {
			case s.ch <- e:
			default:
				// A burst we can't hold: report it as a lost connection so the
				// caller resynchronises instead of missing a change.
				s.fail(errors.New("event queue overflow"))
			}
		}
	})
	if err != nil {
		l.Disconnect()
		srv.Disconnect()
		return nil, err
	}
	s.srv = srv
	go func() { s.fail(l.Wait()); srv.Disconnect() }()
	return s, nil
}

type eventStream struct {
	srv  client.InstanceServer
	l    *client.EventListener
	ch   chan Event
	once sync.Once
	done chan struct{}
	err  error
}

func (s *eventStream) fail(err error) {
	s.once.Do(func() {
		if err == nil {
			err = errors.New("event stream closed")
		}
		s.err = err
		close(s.done)
	})
}

func (s *eventStream) Next(ctx context.Context) (Event, error) {
	select {
	case e := <-s.ch:
		return e, nil
	case <-s.done:
		select {
		case e := <-s.ch:
			return e, nil
		default:
		}
		return Event{}, s.err
	case <-ctx.Done():
		return Event{}, ctx.Err()
	}
}

func (s *eventStream) Close() {
	s.fail(errors.New("closed"))
	s.l.Disconnect()
	s.srv.Disconnect()
}

// lifecycle extracts the instance an event is about.
func lifecycle(ev api.Event) (Event, bool) {
	if ev.Type != api.EventTypeLifecycle {
		return Event{}, false
	}
	var lc api.EventLifecycle
	if json.Unmarshal(ev.Metadata, &lc) != nil {
		return Event{}, false
	}
	return Event{Instance: InstanceFromSource(lc.Source), Action: lc.Action}, true
}

// InstanceFromSource returns the instance in an event source such as
// "/1.0/instances/web" or "/1.0/instances/web/snapshots/s1", or "" for sources
// that are about something else.
func InstanceFromSource(src string) string {
	rest, ok := strings.CutPrefix(src, "/1.0/instances/")
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, "/")
	// A project query may follow.
	name, _, _ = strings.Cut(name, "?")
	return name
}
