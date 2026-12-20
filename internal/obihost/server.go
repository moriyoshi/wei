package obihost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"
)

// Backend is what the server asks of the helper: the supervisor, and what the computer can do.
type Backend struct {
	Sup *Supervisor
	// Support says why this computer can't run OBI for containers ("" when it can).
	Support func() string
	Version string
}

// Serve answers requests on ln, one JSON line each, until ctx ends. The socket is root's (the daemon is root): nothing else may ask the helper to start a process.
func Serve(ctx context.Context, ln net.Listener, b Backend) error {
	go func() { <-ctx.Done(); _ = ln.Close() }()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer conn.Close()
			serveConn(conn, b)
		}()
	}
}

func serveConn(conn net.Conn, b Backend) {
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	line, err := bufio.NewReaderSize(conn, 1<<20).ReadBytes('\n')
	if err != nil {
		return
	}
	var req Request
	resp := Response{Version: b.Version}
	if err := json.Unmarshal(line, &req); err != nil {
		resp.Error = "request: not JSON"
	} else {
		resp = handle(req, b)
	}
	out, _ := json.Marshal(resp)
	_, _ = conn.Write(append(out, '\n'))
}

func handle(req Request, b Backend) Response {
	resp := Response{Version: b.Version}
	switch req.Op {
	case OpSupport:
		resp.OK, resp.Support = true, b.Support()
	case OpStatus:
		resp.OK, resp.Status = true, b.Sup.Status()
	case OpStop:
		b.Sup.StopAll()
		resp.OK = true
	case OpSync:
		if reason := b.Support(); reason != "" && len(req.Instances) > 0 {
			resp.Support, resp.Error = reason, "this computer can't run OBI for containers: "+reason
			return resp
		}
		if err := b.Sup.Sync(req.Instances, time.Duration(req.LeaseSeconds)*time.Second); err != nil {
			resp.Error = err.Error()
			return resp
		}
		resp.OK, resp.Status = true, b.Sup.Status()
	default:
		resp.Error = "op: not one of sync, status, stop, support"
	}
	return resp
}
