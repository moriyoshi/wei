// Package mruby runs Ruby programs in mruby, a small Ruby, translated from
// WebAssembly to Go (see wasm/ and scripts/ruby/): no Ruby installation, no cgo,
// no files on disk. It knows nothing about what the programs are for.
//
// The program talks to its caller through one host call: Host.call(name, bytes)
// in Ruby, Config.Host in Go. Files, environment and standard streams are what
// the caller gives in Config; by default the program has none of them.
//
// What mruby is not: it is not CRuby. Its core library is smaller and differs
// in places; see docs/cli.md for the differences that matter to Vagrantfiles.
// The caller's own Ruby code (the Units) is where those differences are covered.
package mruby

import (
	"errors"
	"fmt"
	"io"

	base "github.com/moriyoshi/wei/internal/mruby/wasm/base"
)

// FS is what the program may see of the file system. HostFS and NewMemFS make one.
type FS = base.FS

// File is an open file of an FS.
type File = base.File

// HostFS is the host's directory root and everything below it, or "/" for all of it.
func HostFS(root string) (FS, error) { return base.HostFS(root) }

// NewMemFS is an empty file system in memory.
func NewMemFS() *base.MemFS { return base.NewMemFS() }

// Unit is Ruby source that runs at the top level, as a file of this name (which
// is what __FILE__ and backtraces say).
type Unit struct {
	Name   string
	Source string
}

// HostFunc answers a host call. The name and the bytes are the program's. An
// error becomes a RuntimeError in the program, with the error's text.
type HostFunc func(op string, in []byte) ([]byte, error)

// Config says what a VM may do and be. The zero value is a VM with nothing: no
// files, no environment, no input, discarded output, no host calls.
type Config struct {
	// Units run in order, each at the top level, before the program ends.
	Units []Unit
	// Host answers Host.call; nil fails every call.
	Host HostFunc
	// Args are ARGV-like arguments of the program (WASI args, after the name).
	Args []string
	// Env is the environment of the program, "KEY=value"; ENV reads it.
	Env []string
	// FS is what File and Dir see, with "/" as the root; nil: nothing.
	FS FS
	// Stdin, Stdout and Stderr are the standard streams; nil: empty and discarded.
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// MemoryLimit caps the program's memory in bytes, 0 for the default (256 MiB).
	// A program that wants more gets a NoMemoryError.
	MemoryLimit uint64
	// StepLimit stops the program after this many steps (a step is a pass through
	// a loop or a call of the translated code, which are many per Ruby
	// instruction), 0 for no limit. The error is ErrStepLimit.
	StepLimit uint64
}

// DefaultMemoryLimit is the memory limit when Config.MemoryLimit is 0.
const DefaultMemoryLimit = 256 << 20

var (
	// ErrInterrupted is what Run returns after Interrupt.
	ErrInterrupted = base.ErrInterrupted
	// ErrStepLimit is what Run returns when Config.StepLimit is used up.
	ErrStepLimit = base.ErrStepLimit
	// ErrUnavailable is what New returns when the engine is not in this build
	// (tests under the race detector, to keep their build small).
	ErrUnavailable = errors.New("mruby: not built into this binary")
)

// ExitError is a program that ended by calling exit with a status other than 0.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("mruby: exit status %d", e.Code) }

// FatalError is a unit whose source raised an exception that nothing rescued,
// or that mruby could not start.
type FatalError struct{ Message string }

func (e *FatalError) Error() string { return "mruby: " + e.Message }
