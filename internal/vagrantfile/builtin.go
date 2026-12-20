package vagrantfile

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"github.com/moriyoshi/wei/internal/mruby"
)

// The built-in Ruby: mruby (internal/mruby) running loader.rb with a prelude
// that gives it what a Vagrantfile expects of Ruby (prelude.rb, rblib/) over
// host calls into Go (hostops.go). It needs no Ruby installation.

//go:embed prelude.rb
var preludeRB string

// heldWriter keeps the Vagrantfile's output until commit, so that a Vagrantfile
// that has to be run again by another Ruby doesn't print twice.
type heldWriter struct {
	mu        sync.Mutex
	out       io.Writer
	buf       bytes.Buffer
	committed bool
}

// maxHeld is how much output is held; more than this commits.
const maxHeld = 4 << 20

func (h *heldWriter) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.committed {
		return h.out.Write(p)
	}
	h.buf.Write(p)
	if h.buf.Len() > maxHeld {
		h.commitLocked()
	}
	return len(p), nil
}

func (h *heldWriter) commit() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.commitLocked()
}

func (h *heldWriter) commitLocked() {
	if h.committed {
		return
	}
	h.committed = true
	_, _ = h.out.Write(h.buf.Bytes())
	h.buf = bytes.Buffer{}
}

func (h *heldWriter) isCommitted() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.committed
}

// builtinRun is one evaluation by the built-in Ruby.
type builtinRun struct {
	ctx  context.Context
	o    Options
	path string
	dir  string
	cwd  string // the working directory of the Ruby (Dir.chdir tells), for what Go does for it
	env  []string
	out  *heldWriter
	// errOut is where the standard error of the Ruby program and of its commands goes; nil
	// means out (the Vagrantfile's output is one stream).
	errOut io.Writer

	mu      sync.Mutex
	result  []byte
	missing []string // what the built-in Ruby lacks that Ruby has: grounds for another Ruby
}

func (b *builtinRun) errW() io.Writer {
	if b.errOut != nil {
		return b.errOut
	}
	return b.out
}

func (b *builtinRun) commit(why string) { b.out.commit() }

// abs is a path of the Ruby program as the host sees it: relative to the working directory of the
// Ruby, which is not the one of this process.
func (b *builtinRun) abs(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	cwd := b.cwd
	if cwd == "" {
		cwd = b.dir
	}
	return filepath.Join(cwd, p)
}

func (b *builtinRun) noteMissing(what string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.missing {
		if m == what {
			return
		}
	}
	b.missing = append(b.missing, what)
}

// outcome is what the built-in Ruby did.
type outcome struct {
	flush     func() // releases the held output
	fellBack  bool
	env       *envelope
	missing   []string
	committed bool
}

// guardFS tells when the Vagrantfile changes a file, which is the point after
// which it can't be run again.
type guardFS struct {
	mruby.FS
	changed func()
}

func (g guardFS) OpenFile(name string, flag int, perm os.FileMode) (mruby.File, error) {
	if flag&(syscall.O_WRONLY|syscall.O_RDWR|syscall.O_CREAT|syscall.O_TRUNC|syscall.O_APPEND) != 0 {
		g.changed()
	}
	return g.FS.OpenFile(name, flag, perm)
}
func (g guardFS) Mkdir(name string, perm os.FileMode) error {
	g.changed()
	return g.FS.Mkdir(name, perm)
}
func (g guardFS) Chmod(name string, mode os.FileMode) error {
	g.changed()
	return g.FS.Chmod(name, mode)
}
func (g guardFS) Chown(name string, uid, gid int) error {
	g.changed()
	return g.FS.Chown(name, uid, gid)
}
func (g guardFS) Lchown(name string, uid, gid int) error {
	g.changed()
	return g.FS.Lchown(name, uid, gid)
}
func (g guardFS) Unlink(name string) error  { g.changed(); return g.FS.Unlink(name) }
func (g guardFS) Rmdir(name string) error   { g.changed(); return g.FS.Rmdir(name) }
func (g guardFS) Rename(a, b string) error  { g.changed(); return g.FS.Rename(a, b) }
func (g guardFS) Symlink(a, b string) error { g.changed(); return g.FS.Symlink(a, b) }
func (g guardFS) Link(a, b string) error    { g.changed(); return g.FS.Link(a, b) }

// guardReader commits on the first read: a Vagrantfile that reads its input
// has used it up.
type guardReader struct {
	r       io.Reader
	changed func()
	once    sync.Once
}

func (g *guardReader) Read(p []byte) (int, error) {
	g.once.Do(g.changed)
	if g.r == nil {
		return 0, io.EOF
	}
	return g.r.Read(p)
}

// memoryLimit is how much memory the built-in Ruby may use. A Vagrantfile that
// needs more than this is not a configuration file.
const memoryLimit = 512 << 20

func runBuiltin(ctx context.Context, o Options, path string) (*outcome, error) {
	if !mruby.Available {
		return nil, errBuiltinUnavailable
	}
	out := o.Out
	if out == nil {
		out = io.Discard
	}
	b := &builtinRun{ctx: ctx, o: o, path: path, dir: filepath.Dir(path), out: &heldWriter{out: out}}
	b.env = o.Env
	if b.env == nil {
		b.env = os.Environ()
	}
	fs, err := mruby.HostFS("/")
	if err != nil {
		return nil, err
	}
	commit := func() { b.commit("") }
	cfg := mruby.Config{
		Units: []mruby.Unit{
			{Name: "<internal:prelude>", Source: preludeRB},
			{Name: loaderName, Source: loaderRB},
		},
		Host:        b.hostCall,
		Args:        append([]string{path}, o.Args...),
		Env:         b.env,
		FS:          guardFS{FS: fs, changed: commit},
		Stdin:       &guardReader{r: o.Stdin, changed: commit},
		Stdout:      b.out,
		Stderr:      b.errW(),
		MemoryLimit: memoryLimit,
	}
	vm, err := mruby.New(cfg)
	if err != nil {
		return nil, err
	}
	runErr := vm.Run(ctx)
	res := &outcome{missing: b.missing, committed: b.out.isCommitted(), flush: b.out.commit}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	b.mu.Lock()
	data := b.result
	b.mu.Unlock()
	if len(bytes.TrimSpace(data)) == 0 {
		var fe *mruby.FatalError
		switch {
		case errors.Is(runErr, mruby.ErrInterrupted):
			return res, context.Canceled
		case errors.As(runErr, &fe):
			return res, fmt.Errorf("the built-in Ruby failed: %s", fe.Message)
		case runErr != nil:
			return res, fmt.Errorf("the built-in Ruby failed: %w", runErr)
		}
		return res, errors.New("the built-in Ruby ended without a result")
	}
	var env envelope
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return res, fmt.Errorf("reading the result of the Vagrantfile loader: %w", err)
	}
	res.env = &env
	return res, nil
}

// loaderName is the file name of loader.rb as the built-in Ruby knows it.
const loaderName = "<wei loader>"

var errBuiltinUnavailable = errors.New("the built-in Ruby is not part of this build")

// platform is what RUBY_PLATFORM says.
func platform() string {
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64", "386": "i386"}[runtime.GOARCH]
	if arch == "" {
		arch = runtime.GOARCH
	}
	return arch + "-" + runtime.GOOS
}

func joinNames(l []string) string { return strings.Join(l, ", ") }
