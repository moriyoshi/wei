package scriptspice

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// WSOptions configure the WebSocket front.
type WSOptions struct {
	// Ticket is the value `ticket` must have; "" accepts any non-empty ticket.
	Ticket string
	// MaxChannels refuses more simultaneous WebSockets (default 8, like the daemon).
	MaxChannels int
}

// Handler serves
//
//	GET /screens/{id}/channel?ticket=T         a WebSocket carrying one SPICE channel (raw bytes)
//	GET /ctl/events                            JSON array of what the client did
//	POST /ctl/{fill,paint,resize,guestcopy,cursorrect,notify,closeinputs,agent,closeall,clear,display}   scripted actions (see code)
//
// like the daemon's channel URL, plus controls for tests.
func (s *Server) Handler(o WSOptions) http.Handler {
	if o.MaxChannels == 0 {
		o.MaxChannels = 8
	}
	var mu sync.Mutex
	open := map[*websocket.Conn]struct{}{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /screens/{id}/channel", func(w http.ResponseWriter, r *http.Request) {
		t := r.URL.Query().Get("ticket")
		if t == "" || (o.Ticket != "" && t != o.Ticket) {
			http.Error(w, "bad ticket", http.StatusUnauthorized)
			return
		}
		mu.Lock()
		full := len(open) >= o.MaxChannels
		mu.Unlock()
		if full {
			http.Error(w, "too many channels", http.StatusTooManyRequests)
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		ws.SetReadLimit(16 << 20)
		mu.Lock()
		open[ws] = struct{}{}
		mu.Unlock()
		defer func() {
			mu.Lock()
			delete(open, ws)
			mu.Unlock()
		}()
		bridge(r.Context(), ws, s)
	})
	mux.HandleFunc("GET /ctl/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		ev := s.Events()
		if ev == nil {
			ev = []string{}
		}
		_ = json.NewEncoder(w).Encode(ev)
	})
	ctl := func(name string, f func(q func(string) int, r *http.Request) error) {
		mux.HandleFunc("POST /ctl/"+name, func(w http.ResponseWriter, r *http.Request) {
			q := func(k string) int { v, _ := strconv.Atoi(r.URL.Query().Get(k)); return v }
			if err := f(q, r); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	rgb := func(r *http.Request) [3]byte {
		v, _ := strconv.ParseUint(r.URL.Query().Get("color"), 16, 32)
		return [3]byte{byte(v >> 16), byte(v >> 8), byte(v)}
	}
	rect := func(q func(string) int) spice.Rect {
		return spice.Rect{Left: int32(q("x")), Top: int32(q("y")), Right: int32(q("x") + q("w")), Bottom: int32(q("y") + q("h"))}
	}
	ctl("fill", func(q func(string) int, r *http.Request) error { return s.Fill(rect(q), rgb(r)) })
	ctl("paint", func(q func(string) int, r *http.Request) error {
		return s.Paint(rect(q), rgb(r), r.URL.Query().Get("lz4") == "1")
	})
	ctl("jpeg", func(q func(string) int, r *http.Request) error {
		return s.PaintJPEG(rect(q), rgb(r), r.URL.Query().Get("bad"))
	})
	ctl("resize", func(q func(string) int, r *http.Request) error { s.Resize(q("w"), q("h")); return nil })
	ctl("display", func(q func(string) int, r *http.Request) error {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		return s.SendDisplay(uint16(q("type")), b)
	})
	// audio: start (channels, rate), tone (ms, hz; channels and rate as started), stop.
	var toneCh, toneRate = 2, 48000
	ctl("audio", func(q func(string) int, r *http.Request) error {
		switch r.URL.Query().Get("do") {
		case "start":
			toneCh, toneRate = max(q("channels"), 1), max(q("rate"), 8000)
			return s.AudioStart(toneCh, toneRate, 0)
		case "tone":
			return s.AudioData(Tone(toneCh, toneRate, q("ms"), float64(q("hz"))))
		case "stop":
			return s.AudioStop()
		}
		return errors.New("do=start|tone|stop")
	})
	ctl("clear", func(q func(string) int, r *http.Request) error { s.ClearEvents(); return nil })
	ctl("guestcopy", func(q func(string) int, r *http.Request) error {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		return s.GuestCopy(string(b))
	})
	ctl("cursorrect", func(q func(string) int, r *http.Request) error {
		return s.SetCursorRect(spice.CursorRect{Enabled: q("on") != 0, X: int32(q("x")), Y: int32(q("y")), W: int32(q("w")), H: int32(q("h"))})
	})
	ctl("notify", func(q func(string) int, r *http.Request) error {
		return s.Notify(r.URL.Query().Get("text"), q("disconnect") != 0)
	})
	ctl("agent", func(q func(string) int, r *http.Request) error { return s.SetAgent(q("on") != 0) })
	ctl("closeinputs", func(q func(string) int, r *http.Request) error { return s.CloseInputs() })
	ctl("closeall", func(q func(string) int, r *http.Request) error {
		reason := r.URL.Query().Get("reason")
		mu.Lock()
		all := make([]*websocket.Conn, 0, len(open))
		for c := range open {
			all = append(all, c)
		}
		mu.Unlock()
		for _, c := range all {
			go c.Close(websocket.StatusCode(q("code")), reason)
		}
		return nil
	})
	return mux
}

// bridge connects a WebSocket to ServeConn through a pipe: messages become
// a byte stream, and what the server writes becomes messages.
func bridge(ctx context.Context, ws *websocket.Conn, s *Server) {
	cside, sside := net.Pipe()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = s.ServeConn(sside)
		sside.Close()
	}()
	go func() { // websocket -> server
		defer cside.Close()
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			if _, err := cside.Write(b); err != nil {
				return
			}
		}
	}()
	buf := make([]byte, 64<<10) // server -> websocket
	for {
		n, err := cside.Read(buf)
		if n > 0 {
			wctx, wc := context.WithTimeout(ctx, 10*time.Second)
			werr := ws.Write(wctx, websocket.MessageBinary, buf[:n])
			wc()
			if werr != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	cside.Close()
	<-done
	_ = ws.Close(websocket.StatusNormalClosure, "the session ended")
}

// Forward serves the same channel URL as Handler, but carries each WebSocket to a real SPICE server (QEMU)
// at network/addr, byte for byte. It only checks the ticket, as the test stand-in for the daemon.
func Forward(network, addr, ticket string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /screens/{id}/channel", func(w http.ResponseWriter, r *http.Request) {
		if t := r.URL.Query().Get("ticket"); t == "" || (ticket != "" && t != ticket) {
			http.Error(w, "bad ticket", http.StatusUnauthorized)
			return
		}
		up, err := net.DialTimeout(network, addr, 5*time.Second)
		if err != nil {
			http.Error(w, "the SPICE server is not reachable", http.StatusBadGateway)
			return
		}
		defer up.Close()
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		ws.SetReadLimit(16 << 20)
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go func() {
			defer cancel()
			for {
				_, b, err := ws.Read(ctx)
				if err != nil {
					return
				}
				if _, err := up.Write(b); err != nil {
					return
				}
			}
		}()
		go func() { <-ctx.Done(); up.Close() }()
		buf := make([]byte, 64<<10)
		for {
			n, err := up.Read(buf)
			if n > 0 && ws.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
				break
			}
			if err != nil {
				break
			}
		}
		_ = ws.Close(websocket.StatusNormalClosure, "the session ended")
	})
	return mux
}
