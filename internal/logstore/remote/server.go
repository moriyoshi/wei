package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/logstore"
)

// Server serves a logstore.Store on a Unix socket.
type Server struct {
	Store logstore.Store
	// Info is what the hello says about the store (the engine and its version).
	Info string
	// AllowUID is the user ids that may connect: the peer's credentials are checked (SO_PEERCRED), and
	// nobody else gets in, not even root, unless listed. An empty list lets nobody in.
	AllowUID []uint32
	// Problems says what the store found damaged (nil: none).
	Problems func() []Problem
	// RequestTimeout bounds one request (0: 60 s).
	RequestTimeout time.Duration
	// Logf receives what happens (nil: nothing).
	Logf func(format string, args ...any)

	mu    sync.Mutex
	ln    net.Listener
	conns map[net.Conn]struct{}
	wg    sync.WaitGroup
}

func (s *Server) logf(f string, a ...any) {
	if s.Logf != nil {
		s.Logf(f, a...)
	}
}

// Listen makes the socket (mode 0660; the directory must be the server's own) and serves until Close.
func (s *Server) Listen(path string) error {
	_ = os.Remove(path)
	old := syscall.Umask(0o117)
	ln, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		return err
	}
	return s.Serve(ln)
}

// Serve serves on ln until Close.
func (s *Server) Serve(ln net.Listener) error {
	s.mu.Lock()
	s.ln = ln
	s.conns = map[net.Conn]struct{}{}
	s.mu.Unlock()
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		s.mu.Lock()
		if len(s.conns) >= MaxConns {
			s.mu.Unlock()
			s.logf("connection refused: %d connections", MaxConns)
			_ = c.Close()
			continue
		}
		s.conns[c] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serveConn(c)
			s.mu.Lock()
			delete(s.conns, c)
			s.mu.Unlock()
		}()
	}
}

// Close stops listening, cancels the requests and waits for the connections.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.ln != nil {
		_ = s.ln.Close()
	}
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
	return nil
}

func (s *Server) allowed(c net.Conn) bool {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return true // a test with another kind of connection
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return false
	}
	var cred *syscall.Ucred
	var cerr error
	_ = raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if cerr != nil || cred == nil {
		return false
	}
	for _, u := range s.AllowUID {
		if cred.Uid == u {
			return true
		}
	}
	return false
}

func (s *Server) serveConn(c net.Conn) {
	defer c.Close()
	if !s.allowed(c) {
		s.logf("connection refused: the peer's user is not allowed")
		return
	}
	// hello first, within a few seconds
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var req Request
	if err := readFrame(c, &req); err != nil {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	var wmu sync.Mutex
	send := func(r Response) {
		wmu.Lock()
		defer wmu.Unlock()
		if err := writeFrame(c, r); err != nil {
			var we *WireError
			if errors.As(err, &we) { // the answer was too large to send: say so
				_ = writeFrame(c, Response{ID: r.ID, Err: we})
			}
		}
	}
	var h Hello
	if req.Op != OpHello || json.Unmarshal(req.Params, &h) != nil {
		send(Response{ID: req.ID, Err: &WireError{Code: CodeBadReq, Msg: "the first request is hello"}})
		return
	}
	if h.Proto != ProtocolVersion {
		send(Response{ID: req.ID, Err: &WireError{Code: CodeBadReq, Msg: fmt.Sprintf("protocol %d is not supported (this is %d)", h.Proto, ProtocolVersion)}})
		return
	}
	res, _ := json.Marshal(Hello{Proto: ProtocolVersion, Server: "wei-logd", Store: s.Info, MaxFrame: MaxFrame})
	send(Response{ID: req.ID, Result: res})

	ctx, stop := context.WithCancel(context.Background())
	var mu sync.Mutex
	inflight := map[uint64]context.CancelFunc{}
	var wg sync.WaitGroup
	// when the connection ends, its requests are cancelled (the work of a client that is gone stops), then waited for
	defer func() { stop(); wg.Wait() }()
	timeout := s.RequestTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	for {
		var req Request
		if err := readFrame(c, &req); err != nil {
			var we *WireError
			if errors.As(err, &we) {
				send(Response{Err: we})
			} else if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				s.logf("connection: %v", err)
			}
			return
		}
		if req.Op == OpCancel {
			var p cancelParams
			_ = json.Unmarshal(req.Params, &p)
			mu.Lock()
			if cancel := inflight[p.ID]; cancel != nil {
				cancel()
			}
			mu.Unlock()
			continue // no answer to a cancel
		}
		mu.Lock()
		if len(inflight) >= MaxInFlight {
			mu.Unlock()
			send(Response{ID: req.ID, Err: &WireError{Code: CodeBusy, Msg: fmt.Sprintf("%d requests are running", MaxInFlight)}})
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, timeout)
		inflight[req.ID] = cancel
		mu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				cancel()
				mu.Lock()
				delete(inflight, req.ID)
				mu.Unlock()
			}()
			result, err := s.handle(rctx, req)
			if err != nil && errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				err = errCancelled
			}
			resp := Response{ID: req.ID, Err: toWire(err)}
			if err == nil && result != nil {
				resp.Result, _ = json.Marshal(result)
			}
			send(resp)
		}()
	}
}

func (s *Server) handle(ctx context.Context, req Request) (any, error) {
	bad := func(err error) error { return &WireError{Code: CodeBadReq, Msg: err.Error()} }
	if res, ok, err := s.handleTelemetry(ctx, req); ok {
		return res, err
	}
	switch req.Op {
	case OpPing:
		return struct{}{}, nil
	case OpAppend:
		var p appendParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, bad(err)
		}
		kept, not, err := s.Store.Append(ctx, p.Key, p.Records, p.CP)
		return appendResult{Kept: kept, NotKept: not}, err
	case OpCheckpoint:
		var p keyParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, bad(err)
		}
		cp, ok, err := s.Store.Checkpoint(ctx, p.Key)
		return checkpointResult{CP: cp, OK: ok}, err
	case OpQuery:
		var p queryParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, bad(err)
		}
		pg, err := s.Store.Query(ctx, p.Key, p.Query)
		if err != nil {
			return nil, err
		}
		// A page of more than MaxPageBytes is asked again with fewer records, so that its Next is the store's own.
		if n := fitting(pg); n < len(pg.Records) {
			p.Query.Limit = n
			return s.Store.Query(ctx, p.Key, p.Query)
		}
		return pg, nil
	case OpDelete:
		var p keyParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, bad(err)
		}
		return s.Store.DeleteMachine(ctx, p.Key)
	case OpMachineUse:
		var p keyParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, bad(err)
		}
		return s.Store.MachineUsage(ctx, p.Key)
	case OpUsage:
		return s.Store.Usage(ctx)
	case OpProblems:
		if s.Problems == nil {
			return []Problem{}, nil
		}
		return s.Problems(), nil
	}
	return nil, bad(fmt.Errorf("unknown operation %q", req.Op))
}

// fitting is how many leading records of a page fit in MaxPageBytes (at least 1, or all of them).
func fitting(p logstore.Page) int {
	size := 0
	for i, r := range p.Records {
		b, _ := json.Marshal(r)
		size += len(b) + 1
		if size > MaxPageBytes && i > 0 {
			return i
		}
	}
	return len(p.Records)
}
