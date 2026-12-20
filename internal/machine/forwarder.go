package machine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"
)

// Forward is one TCP listener that relays to a guest port. Incus proxy
// devices can't do this for VMs (their non-NAT mode needs a container), so the
// daemon does it.
type Forward struct {
	ListenIP   string
	ListenPort int
	GuestPort  int
}

// DialFunc connects to a port in a guest. It is called for every accepted
// connection, because a VM's address can change between boots.
type DialFunc func(ctx context.Context, guestPort int) (net.Conn, error)

// maxConnsPerForward bounds how many relays one listener runs at once.
const maxConnsPerForward = 256

// Forwarder runs the daemon's TCP forwards, grouped by owner (an instance).
type Forwarder struct {
	log *slog.Logger

	mu     sync.Mutex
	owners map[string]map[Forward]*listener
}

type listener struct {
	ln     net.Listener
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewForwarder returns an empty forwarder.
func NewForwarder(log *slog.Logger) *Forwarder {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Forwarder{log: log, owners: map[string]map[Forward]*listener{}}
}

// Set makes the owner's forwards exactly want. Forwards already running are
// left alone, so connections survive repeated calls with the same set (they
// happen on every Incus event). The returned errors say which forwards could
// not listen; the others still run.
func (f *Forwarder) Set(owner string, want []Forward, dial DialFunc) []error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur := f.owners[owner]
	if cur == nil {
		cur = map[Forward]*listener{}
		f.owners[owner] = cur
	}
	wanted := map[Forward]bool{}
	for _, w := range want {
		wanted[w] = true
	}
	for fw, l := range cur {
		if !wanted[fw] {
			l.close()
			delete(cur, fw)
		}
	}
	var errs []error
	for _, w := range want {
		if cur[w] != nil {
			continue
		}
		ln, err := net.Listen("tcp", ListenAddr(w.ListenIP, w.ListenPort))
		if err != nil {
			errs = append(errs, fmt.Errorf("forward %s to guest port %d: %w", ListenAddr(w.ListenIP, w.ListenPort), w.GuestPort, err))
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		l := &listener{ln: ln, cancel: cancel}
		cur[w] = l
		l.wg.Add(1)
		go f.accept(ctx, l, w, dial)
	}
	if len(cur) == 0 {
		delete(f.owners, owner)
	}
	return errs
}

// Remove stops every forward of an owner.
func (f *Forwarder) Remove(owner string) { f.Set(owner, nil, nil) }

// Owners lists owners with at least one forward.
func (f *Forwarder) Owners() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for o := range f.owners {
		out = append(out, o)
	}
	return out
}

// Active returns the forwards running for an owner.
func (f *Forwarder) Active(owner string) []Forward {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Forward
	for fw := range f.owners[owner] {
		out = append(out, fw)
	}
	return out
}

// Close stops everything and waits for the relays to end.
func (f *Forwarder) Close() {
	f.mu.Lock()
	var all []*listener
	for _, m := range f.owners {
		for _, l := range m {
			all = append(all, l)
		}
	}
	f.owners = map[string]map[Forward]*listener{}
	f.mu.Unlock()
	for _, l := range all {
		l.close()
	}
}

func (l *listener) close() {
	l.cancel()
	_ = l.ln.Close()
	l.wg.Wait()
}

func (f *Forwarder) accept(ctx context.Context, l *listener, fw Forward, dial DialFunc) {
	defer l.wg.Done()
	sem := make(chan struct{}, maxConnsPerForward)
	for {
		c, err := l.ln.Accept()
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				f.log.Warn("forward stopped", "listen", ListenAddr(fw.ListenIP, fw.ListenPort), "error", err)
			}
			return
		}
		select {
		case sem <- struct{}{}:
		default:
			_ = c.Close() // over the limit: refuse rather than queue without bound
			continue
		}
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			defer func() { <-sem }()
			relay(ctx, c, fw, dial)
		}()
	}
}

func relay(ctx context.Context, c net.Conn, fw Forward, dial DialFunc) {
	defer c.Close()
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	g, err := dial(dctx, fw.GuestPort)
	cancel()
	if err != nil {
		return
	}
	defer g.Close()
	// Closing both ends when the machine goes away unblocks the copies.
	stop := context.AfterFunc(ctx, func() { _ = c.Close(); _ = g.Close() })
	defer stop()

	done := make(chan struct{}, 2)
	half := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go half(g, c)
	go half(c, g)
	<-done
	<-done
}
