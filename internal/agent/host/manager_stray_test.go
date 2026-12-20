package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// oldBox is a machine whose box held an older agent that is running: the file
// that `version` reads, and the process that answers `connect`, are two things
// with a hash each, as on a real machine. What `install` does is the guest's
// own business, so the test says it: it moves the new file into place and
// either replaces the running process, or leaves it (the process is a stray
// that holds the lock, started outside the service manager: the service's new
// process ends at once and the old one goes on serving).
type oldBox struct {
	mu       sync.Mutex
	file     string // hash of the installed file
	proc     string // hash of the program that answers
	jobs     int
	installs int
	// replaces says whether the next installs get the new program to serve.
	replaces func(n int) bool
	written  map[string]string // temporary name -> hash
	connect  *handlerExec
	// installStatus, when not 0, is what `install` ends with, the file and the process left as they were (a rollback in the guest).
	installStatus int
}

func hashOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func newOldBox(old string) *oldBox {
	b := &oldBox{file: old, proc: old, written: map[string]string{}}
	b.connect = &handlerExec{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(api.Info{AgentVersion: "x", APIVersion: api.APIVersion, ExeSHA256: b.proc, Init: "systemd", RunningJobs: b.jobs, Root: true})
	})}
	return b
}

func (b *oldBox) Exec(ctx context.Context, inst string, cmd Command, io IO) (int, error) {
	if len(cmd.Argv) == 0 {
		return 127, nil
	}
	if len(cmd.Argv) >= 2 && cmd.Argv[1] == "connect" {
		return b.connect.Exec(ctx, inst, cmd, io)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case len(cmd.Argv) >= 2 && cmd.Argv[1] == "version":
		out, _ := json.Marshal(api.VersionInfo{Version: "x", APIVersion: api.APIVersion, SHA256: b.file, Path: cmd.Argv[0]})
		io.Stdout.Write(out)
		return 0, nil
	case len(cmd.Argv) >= 2 && cmd.Argv[1] == "install":
		if b.installStatus != 0 {
			io.Stdout.Write([]byte("install: rolled back to the previous agent: the new agent did not answer within 25s"))
			return b.installStatus, nil
		}
		h, ok := b.written[cmd.Argv[0]]
		if !ok {
			h = b.file // an install of the file in place
		}
		b.file = h
		b.installs++
		if b.replaces != nil && b.replaces(b.installs) {
			b.proc = h
		}
		return 0, nil
	}
	return 127, nil
}

func (b *oldBox) WriteFile(_ context.Context, _ string, path string, r io.Reader, _ FileMeta) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.written[path] = hashOf(data)
	b.mu.Unlock()
	return nil
}
func (b *oldBox) ReadFile(context.Context, string, string, int64) ([]byte, error) {
	return nil, ErrNotExist
}

func strayManager(b *oldBox) *Manager {
	return NewManager(b, WithBinary(func() ([]byte, error) { return []byte("the new agent"), nil }),
		WithClientOptions(Options{CallTimeout: 2 * time.Second}))
}

func shortInstallWait(t *testing.T) {
	old := installTimeout
	installTimeout = 600 * time.Millisecond
	t.Cleanup(func() { installTimeout = old })
}

// An install that leaves the old process serving is not an install: the
// answer must not claim the new agent while the old one answers (the machine
// would be recorded with the old agent's hash, and nothing would try again).
func TestEnsureDoesNotTakeTheOldProcessForTheNewAgent(t *testing.T) {
	shortInstallWait(t)
	want := hashOf([]byte("the new agent"))
	old := hashOf([]byte("the old agent"))
	ctx := context.Background()

	b := newOldBox(old)
	b.replaces = func(int) bool { return false } // a stray holds the lock, whatever is installed
	m := strayManager(b)
	for i := 0; i < 3; i++ {
		_, res, err := m.Ensure(ctx, "m")
		if err == nil || !errors.Is(err, ErrUnreachable) {
			t.Fatalf("try %d: the old process answered and Ensure said %+v, %v", i, res, err)
		}
		if b.file != want {
			t.Fatalf("the file was not replaced: %s", b.file)
		}
	}

	// the guest's install learns to take the process over: the next try ends well, with the new hash
	b.replaces = func(int) bool { return true }
	_, res, err := m.Ensure(ctx, "m")
	if err != nil || !res.Installed || res.Info.ExeSHA256 != want {
		t.Fatalf("%v %+v", err, res)
	}
	// and the machine is then current: nothing more to do
	if _, res, err = m.Ensure(ctx, "m"); err != nil || res.Installed || res.Info.ExeSHA256 != want {
		t.Fatalf("%v %+v", err, res)
	}
}

// A running job is the one reason to leave an old agent alone, whatever else
// is true of the machine, and only for as long as it runs.
func TestEnsureWaitsForJobsAndThenUpgrades(t *testing.T) {
	shortInstallWait(t)
	want := hashOf([]byte("the new agent"))
	b := newOldBox(hashOf([]byte("the old agent")))
	b.replaces = func(int) bool { return true }
	b.jobs = 1
	m := strayManager(b)
	_, res, err := m.Ensure(context.Background(), "m")
	if err != nil || !res.Deferred || res.Installed || res.Info.ExeSHA256 == want {
		t.Fatalf("%v %+v", err, res)
	}
	b.mu.Lock()
	b.jobs = 0
	b.mu.Unlock()
	_, res, err = m.Ensure(context.Background(), "m")
	if err != nil || res.Deferred || !res.Installed || res.Info.ExeSHA256 != want {
		t.Fatalf("%v %+v", err, res)
	}
}
