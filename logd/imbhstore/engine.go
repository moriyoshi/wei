package imbhstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	native "imbhnative"
)

// Operations of the library (the Rust side is packaging/imbh/shim, see its src/lib.rs).
const (
	opIngestLogs = 1
	opSQL        = 10
	opFlush      = 14
	opMaintain   = 15
	opStats      = 17
)

// EngineOptions open one IMBH database (one directory).
type EngineOptions struct {
	Path              string `json:"path"`
	RetentionDays     uint64 `json:"retention_days,omitempty"`
	MaxDiskBytes      uint64 `json:"max_disk_bytes,omitempty"`
	MemoryBudgetBytes uint64 `json:"memory_budget_bytes,omitempty"`
	Flush             string `json:"flush,omitempty"`
	WorkerThreads     int    `json:"worker_threads,omitempty"`
	Wal               string `json:"wal,omitempty"`
	MaintenanceSecs   uint64 `json:"maintenance_secs,omitempty"`
}

// RustError is what the library said. Panic is true for a Rust panic that was caught (the library and the
// database go on).
type RustError struct {
	Msg   string
	Panic bool
}

func (e *RustError) Error() string {
	if e.Panic {
		return "imbh: rust panic: " + e.Msg
	}
	return "imbh: " + e.Msg
}

// ErrCancelled is what a call gives when its context ended and the library stopped the work.
var ErrCancelled = errors.New("imbh: cancelled")

// engine is one open database.
type engine struct {
	h      uint64
	reqs   atomic.Uint64
	mu     sync.RWMutex // closing waits for the calls in flight
	closed bool
}

func take(rc int32, p, n uintptr) ([]byte, error) {
	var out []byte
	if p != 0 {
		out = append([]byte(nil), unsafe.Slice((*byte)(unsafe.Pointer(p)), n)...)
		native.Free(unsafe.Pointer(p), n)
	}
	switch rc {
	case 0:
		return out, nil
	case 1:
		if string(out) == "cancelled" {
			return nil, ErrCancelled
		}
		return nil, &RustError{Msg: string(out)}
	default:
		return nil, &RustError{Msg: string(out), Panic: true}
	}
}

func ptr(b []byte) unsafe.Pointer {
	if len(b) == 0 {
		return nil
	}
	return unsafe.Pointer(&b[0])
}

func openEngine(o EngineOptions) (*engine, error) {
	req, _ := json.Marshal(o)
	var h uint64
	var p, n uintptr
	rc := native.Open(ptr(req), uintptr(len(req)), unsafe.Pointer(&h), unsafe.Pointer(&p), unsafe.Pointer(&n))
	if _, err := take(rc, p, n); err != nil {
		return nil, err
	}
	return &engine{h: h}, nil
}

// call runs one operation. When ctx ends first, the library is told to stop the query (repeatedly, until the
// call returns, because a cancel that comes before the query is registered is lost) and the call returns
// ErrCancelled, or the result if it was done anyway.
func (e *engine) call(ctx context.Context, op uint32, req []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.closed {
		return nil, errors.New("imbh: closed")
	}
	id := e.reqs.Add(1)
	done := make(chan struct{})
	if ctx.Done() != nil {
		go func() {
			select {
			case <-done:
				return
			case <-ctx.Done():
			}
			for {
				native.Cancel(e.h, id)
				select {
				case <-done:
					return
				case <-time.After(5 * time.Millisecond):
				}
			}
		}()
	}
	var p, n uintptr
	rc := native.Call(e.h, op, id, ptr(req), uintptr(len(req)), unsafe.Pointer(&p), unsafe.Pointer(&n))
	close(done)
	out, err := take(rc, p, n)
	if errors.Is(err, ErrCancelled) && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}

// close seals and closes the database; it waits for the calls in flight.
func (e *engine) close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	var p, n uintptr
	rc := native.Close(e.h, unsafe.Pointer(&p), unsafe.Pointer(&n))
	_, err := take(rc, p, n)
	return err
}

// rows runs a SQL query and returns the rows (each a map of column to JSON value). The library cuts at
// maxRows rows (and 8 MiB), and says so in truncated.
func (e *engine) rows(ctx context.Context, sql string, maxRows int) (rows []map[string]json.RawMessage, truncated bool, err error) {
	req, _ := json.Marshal(struct {
		SQL     string `json:"sql"`
		MaxRows int    `json:"max_rows,omitempty"`
	}{sql, maxRows})
	out, err := e.call(ctx, opSQL, req)
	if err != nil {
		return nil, false, err
	}
	var env struct {
		Truncated bool                         `json:"truncated"`
		Rows      []map[string]json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		return nil, false, fmt.Errorf("imbh: answer: %w", err)
	}
	return env.Rows, env.Truncated, nil
}

// EngineVersion is what the native library says of itself: "imbh <version> <commit> (shim <n>)".
func EngineVersion() string {
	var p unsafe.Pointer
	var n uintptr
	native.Version(unsafe.Pointer(&p), unsafe.Pointer(&n))
	v := string(unsafe.Slice((*byte)(p), n))
	native.Free(p, n)
	return v
}
