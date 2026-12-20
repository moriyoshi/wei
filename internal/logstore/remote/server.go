package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/moriyoshi/wei/internal/logstore"
)

// Server answers the requests of the protocol from a logstore.Store. It has no socket and no connection: the plugin that holds the store hands it
// the body of one `POST /v1/store` at a time (Handle), and the tests hand it a request directly.
type Server struct {
	Store logstore.Store
	// Problems says what the store found damaged (nil: none).
	Problems func() []Problem
	// RequestTimeout bounds one request (0: 60 s).
	RequestTimeout time.Duration
}

// Handle answers one request. It never returns an error: a failure is the answer's Err.
func (s *Server) Handle(ctx context.Context, req Request) Response {
	timeout := s.RequestTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := s.handle(ctx, req)
	if err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		err = errCancelled
	}
	resp := Response{ID: req.ID, Err: toWire(err)}
	if err == nil && result != nil {
		b, merr := json.Marshal(result)
		switch {
		case merr != nil:
			resp.Err = toWire(merr)
		case len(b) > MaxFrame:
			resp.Err = &WireError{Code: CodeTooLarge, Msg: fmt.Sprintf("%d bytes is more than the %d of an answer", len(b), MaxFrame)}
		default:
			resp.Result = b
		}
	}
	return resp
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
