//go:build race

package mruby

import "context"

// The engine is not compiled under the race detector: its translated code is
// 25 MB of Go, and instrumenting it takes minutes and several GB of memory
// without testing anything (the translated code has no goroutines of its own).
// Tests that need it check Available and skip. `go test ./internal/mruby/...`
// without -race runs them.

// Available is whether the engine is in this build.
const Available = false

// VM is not available in this build.
type VM struct{}

// New always fails with ErrUnavailable.
func New(Config) (*VM, error) { return nil, ErrUnavailable }

// Interrupt does nothing.
func (*VM) Interrupt() {}

// Steps is 0.
func (*VM) Steps() uint64 { return 0 }

// Run fails with ErrUnavailable.
func (*VM) Run(context.Context) error { return ErrUnavailable }
