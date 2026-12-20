package narrow

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"

	"github.com/moriyoshi/wei/internal/engine"
)

func (h *Handler) connect(w http.ResponseWriter, r *http.Request, env, machine, portS string) {
	rule, ok := h.rule(w, r, env, machine)
	if !ok {
		return
	}
	port, ok := portOf(portS)
	if !ok {
		refuse(w, http.StatusBadRequest, "port", "%q is not a port number", portS)
		return
	}
	if !slices.Contains(rule.Ports, port) {
		refuse(w, http.StatusForbidden, "port", "port %d of %s is not enabled", port, Node(env, machine))
		return
	}
	h.serveTCP(w, r, env, machine, port, env+"/"+machine, h.o.MaxConnsPerMachine)
}

// serveTCP answers an Upgrade: tcp request with a connection to a port of the machine's loopback, as long as fewer than max connections
// are open under key. The port was judged by the caller.
func (h *Handler) serveTCP(w http.ResponseWriter, r *http.Request, env, machine string, port int, key string, max int) {
	if r.Header.Get("Upgrade") != "tcp" {
		refuse(w, http.StatusBadRequest, "Upgrade", "this request needs the header Upgrade: tcp")
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		refuse(w, http.StatusInternalServerError, "", "the connection can't be taken over")
		return
	}
	release, ok := h.take(h.conns, key, max)
	if !ok {
		refuse(w, http.StatusTooManyRequests, "", "too many connections are open to %s (at most %d)", Node(env, machine), max)
		return
	}
	defer release()
	// Connect before answering, so that a closed port or a stopped machine is
	// an HTTP answer with a reason, not a connection that ends at once.
	g, err := h.o.Engine.DialPort(r.Context(), env, machine, port)
	switch {
	case errors.Is(err, engine.ErrPortRefused):
		refuse(w, http.StatusBadGateway, "port", "connection refused: nothing listens on port %d in %s", port, Node(env, machine))
		return
	case err != nil:
		refuse(w, engineStatus(err), "machine", "%v", err)
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		g.Close()
		return
	}
	_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n"))
	var local io.Reader = conn
	if brw != nil && brw.Reader.Buffered() > 0 {
		local = io.MultiReader(io.LimitReader(brw.Reader, int64(brw.Reader.Buffered())), conn)
	}
	Join(r.Context(), local, conn, g)
}

type closeWriter interface{ CloseWrite() error }

// Join copies between a connection to the program (read from in, written to
// out) and one to the machine until both directions are done, passing each
// direction's end on as a half-close, and closes both. A cancelled ctx (the
// daemon stopping) closes them at once.
func Join(ctx context.Context, in io.Reader, out net.Conn, g net.Conn) {
	stop := context.AfterFunc(ctx, func() { out.Close(); g.Close() })
	defer stop()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // program to machine
		defer wg.Done()
		_, err := io.Copy(g, in)
		if cw, ok := g.(closeWriter); ok && err == nil {
			_ = cw.CloseWrite()
		} else {
			_ = g.Close()
		}
	}()
	go func() { // machine to program
		defer wg.Done()
		_, err := io.Copy(out, g)
		if cw, ok := out.(closeWriter); ok && err == nil {
			_ = cw.CloseWrite()
		} else {
			_ = out.Close()
		}
	}()
	wg.Wait()
	_ = out.Close()
	_ = g.Close()
}
