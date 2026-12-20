//go:build !race

package mruby

import (
	"context"
	"errors"
	"fmt"
	"sync"

	wasm "github.com/moriyoshi/wei/internal/mruby/wasm"
	base "github.com/moriyoshi/wei/internal/mruby/wasm/base"
)

// Available is whether the engine is in this build.
const Available = true

// VM is one mruby instance. It runs once.
type VM struct {
	cfg  Config
	m    *base.Module
	h    *host
	once sync.Once
}

// New makes a VM. Nothing runs until Run.
func New(cfg Config) (*VM, error) {
	limit := cfg.MemoryLimit
	if limit == 0 {
		limit = DefaultMemoryLimit
	}
	if limit < 32<<20 {
		limit = 32 << 20
	}
	h := &host{cfg: cfg}
	args := append([]string{"mruby"}, cfg.Args...)
	wasi := base.NewWASI(base.WASIConfig{
		Args: args, Env: cfg.Env, Stdin: cfg.Stdin, Stdout: cfg.Stdout, Stderr: cfg.Stderr, FS: cfg.FS,
	})
	m := wasm.NewWithWASIReserve(wasi, h, int(limit))
	m.MaxMem = limit
	if cfg.StepLimit > 0 {
		m.SetStepLimit(cfg.StepLimit)
	}
	return &VM{cfg: cfg, m: m, h: h}, nil
}

// Interrupt stops Run soon, from any goroutine: Run returns ErrInterrupted.
func (v *VM) Interrupt() { v.m.Interrupt() }

// Steps is how many steps the program has taken.
func (v *VM) Steps() uint64 { return v.m.Steps() }

// Run runs the units. When ctx ends, the program is interrupted and Run returns
// ErrInterrupted (not ctx's error: the caller knows why).
func (v *VM) Run(ctx context.Context) (err error) {
	ran := false
	v.once.Do(func() { ran = true })
	if !ran {
		return errors.New("mruby: a VM runs once")
	}
	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-ctx.Done():
			v.m.Interrupt()
		case <-stop:
		}
	}()
	defer func() {
		close(stop)
		<-finished
		if r := recover(); r != nil {
			err = v.recovered(r)
		}
		var x *ExitError
		if v.h.fatal != "" && (err == nil || errors.As(err, &x)) {
			err = &FatalError{Message: v.h.fatal}
		}
	}()
	wasm.Start(v.m)
	return nil
}

func (v *VM) recovered(r any) error {
	if e, ok := r.(error); ok {
		var x *base.WasiExitError
		switch {
		case errors.As(e, &x):
			if x.Code == 0 {
				return nil
			}
			return &ExitError{Code: int(x.Code)}
		case errors.Is(e, base.ErrInterrupted), errors.Is(e, base.ErrStepLimit):
			return e
		}
		return fmt.Errorf("mruby: the engine failed: %w", e)
	}
	return fmt.Errorf("mruby: the engine failed: %v", r)
}

// host implements the one import of the module, "host.call".
type host struct {
	cfg   Config
	next  int    // the next unit
	last  []byte // the last answer, for a re-read
	fatal string
}

// Call is host.call(op, oplen, in, inlen, out, outcap): the answer's length, and
// the answer in out when it fits. An empty op reads the last answer again. A
// failed call returns -1-len, and the text of the error is the answer.
func (h *host) Call(m *base.Module, opPtr, opLen, inPtr, inLen, outPtr, outCap int32) int32 {
	mem := m.Memory
	if opLen == 0 {
		return h.reply(mem, h.last, outPtr, outCap)
	}
	op := string(mem[opPtr : opPtr+opLen])
	var in []byte
	if inLen > 0 {
		in = append(in, mem[inPtr:inPtr+inLen]...)
	}
	var ans []byte
	var err error
	switch op {
	case "unit":
		if h.next < len(h.cfg.Units) {
			u := h.cfg.Units[h.next]
			h.next++
			ans = append(append([]byte(u.Name), 0), u.Source...)
		}
	case "fatal":
		h.fatal = string(in)
	default:
		if h.cfg.Host == nil {
			err = fmt.Errorf("no host call %q here", op)
		} else {
			ans, err = h.call(op, in)
		}
	}
	if err != nil {
		h.last = []byte(err.Error())
		return -1 - int32(len(h.last))
	}
	return h.reply(mem, ans, outPtr, outCap)
}

// call runs the caller's function; a panic in it is an error of the call.
func (h *host) call(op string, in []byte) (ans []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(error); ok && (errors.Is(e, base.ErrInterrupted) || errors.Is(e, base.ErrStepLimit)) {
				panic(r)
			}
			err = fmt.Errorf("host call %s panicked: %v", op, r)
		}
	}()
	return h.cfg.Host(op, in)
}

func (h *host) reply(mem []byte, ans []byte, outPtr, outCap int32) int32 {
	h.last = ans
	if int32(len(ans)) <= outCap && len(ans) > 0 {
		copy(mem[outPtr:], ans)
	}
	return int32(len(ans))
}
