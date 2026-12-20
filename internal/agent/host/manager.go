package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/embedded"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// Manager keeps one Client per instance and installs or upgrades the agent.
type Manager struct {
	ex     Executor
	binary func(api.GuestOS) ([]byte, error)
	// hashOf says the SHA-256 of the agent to install without reading it: set while the binaries are the embedded ones (embedded.SHA256For
	// keeps the hash of a file that never changes), nil once a test supplies its own, whose hash is taken from its bytes each time.
	hashOf func(api.GuestOS) (string, error)
	// guestOS tells what an instance runs, from what Incus knows of its image.
	// Nil means every instance runs Linux.
	guestOS func(ctx context.Context, instance string) (api.GuestOS, error)
	opts    Options

	mu      sync.Mutex
	clients map[string]*Client
	locks   map[string]*sync.Mutex
}

// ManagerOption customises a Manager.
type ManagerOption func(*Manager)

// WithBinary overrides the Linux agent binary to install. The default is the
// one embedded in the supervisor; tests and tools supply their own.
func WithBinary(f func() ([]byte, error)) ManagerOption {
	return func(m *Manager) {
		m.hashOf = nil
		m.binary = func(os api.GuestOS) ([]byte, error) {
			if os == api.OSWindows {
				return embedded.BinaryFor(os)
			}
			return f()
		}
	}
}

// WithBinaryFor overrides the agent binary of every system.
func WithBinaryFor(f func(api.GuestOS) ([]byte, error)) ManagerOption {
	return func(m *Manager) { m.hashOf, m.binary = nil, f }
}

// WithGuestOS says how the Manager learns which system an instance runs. The
// answer has to come from what the host knows (Incus's own record of the
// image), never from the guest: it decides which file is written there and
// which commands are run.
func WithGuestOS(f func(ctx context.Context, instance string) (api.GuestOS, error)) ManagerOption {
	return func(m *Manager) { m.guestOS = f }
}

// WithClientOptions sets the options of the clients the Manager creates.
func WithClientOptions(o Options) ManagerOption { return func(m *Manager) { m.opts = o } }

// NewManager returns a Manager that runs commands through ex.
func NewManager(ex Executor, opts ...ManagerOption) *Manager {
	m := &Manager{ex: ex, binary: embedded.BinaryFor, hashOf: embedded.SHA256For, clients: map[string]*Client{}, locks: map[string]*sync.Mutex{}}
	for _, o := range opts {
		o(m)
	}
	return m
}

// Binary is the agent the Manager would install for a system.
func (m *Manager) Binary(os api.GuestOS) ([]byte, error) { return m.binary(os) }

// Client returns the shared client for instance, creating it if needed. It
// does not check that the agent is installed; Ensure does.
func (m *Manager) Client(instance string) *Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.clients[instance]
	if c == nil {
		c = NewClient(m.ex, instance, m.opts)
		if m.guestOS != nil {
			c.guestOS = func(ctx context.Context) (api.GuestOS, error) { return m.guestOS(ctx, instance) }
		}
		m.clients[instance] = c
	}
	return c
}

// Forget drops an instance's client, for when the instance stops or is deleted.
func (m *Manager) Forget(instance string) {
	m.mu.Lock()
	c := m.clients[instance]
	delete(m.clients, instance)
	m.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

// Shutdown closes every machine's session on purpose (the daemon stops):
// reason is one of the mux.Bye constants. A machine's guest does not try to
// revive the Incus agent when the reason says nobody will be back soon.
func (m *Manager) Shutdown(reason int, text string) {
	m.mu.Lock()
	cs := make([]*Client, 0, len(m.clients))
	for _, c := range m.clients {
		cs = append(cs, c)
	}
	m.mu.Unlock()
	for _, c := range cs {
		c.Shutdown(reason, text)
	}
}

// EnsureResult says what Ensure did.
type EnsureResult struct {
	Info *api.Info
	// Installed is true when the agent was written to the machine because it
	// was missing or different.
	Installed bool
	// Deferred is true when the installed agent differs from the embedded one
	// but was left alone because it is running jobs and speaks a compatible
	// API version.
	Deferred bool
}

func (m *Manager) lock(instance string) func() {
	m.mu.Lock()
	l := m.locks[instance]
	if l == nil {
		l = &sync.Mutex{}
		m.locks[instance] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// installExitRolledBack is the status `install` ends with when it put the previous agent back.
const installExitRolledBack = 75

// installTimeout bounds the whole of Ensure's wait for a fresh agent.
var installTimeout = 45 * time.Second

// windowsInstallTimeout is the same for Windows, where a freshly written
// program may first be scanned, and the service manager is slower to start.
const windowsInstallTimeout = 150 * time.Second

// timeouts are the waits of Ensure for the system of the guest: for a running
// agent to answer when its file is current, and for a fresh one to.
func timeouts(lay api.Layout) (answer, fresh time.Duration) {
	if lay.OS == api.OSWindows {
		return 60 * time.Second, windowsInstallTimeout
	}
	return 20 * time.Second, installTimeout
}

// Ensure makes sure the machine runs the agent embedded in this supervisor and
// returns a client for it.
//
// The installed file's hash is compared with the embedded one. If they match
// and the agent answers, nothing changes. If they differ, the upgrade is
// skipped when the agent has jobs running and reports the same API version,
// because restarting it is safe but pointless to rush; otherwise the new
// binary is written under a temporary name and its `install` command moves it
// into place and restarts the service.
func (m *Manager) Ensure(ctx context.Context, instance string) (*Client, *EnsureResult, error) {
	unlock := m.lock(instance)
	defer unlock()
	c := m.Client(instance)
	// What the machine runs is asked again at every Ensure: the instance may
	// have been replaced by one made from another image under the same name.
	// Not while the session to the machine is up: it is to the process of this
	// very instance (a replacement ends it), and asking costs a call to Incus
	// for every machine each time (JOURNAL.md, 2026-12-31).
	if !c.sessionUp() {
		c.forgetLayout()
		c.setMuxUnsupported(false) // an agent may have been installed since
	}
	lay, err := c.Layout(ctx)
	if err != nil {
		return nil, nil, err
	}

	// The hash of the embedded file is known without reading it (10 MiB, copied
	// and hashed at every call it took half of what the daemon spent on an idle
	// machine); the file is read when it is to be written.
	var bin []byte
	load := func() ([]byte, error) {
		if bin != nil {
			return bin, nil
		}
		b, err := m.binary(lay.OS)
		bin = b
		return b, err
	}
	var want string
	if m.hashOf != nil {
		if want, err = m.hashOf(lay.OS); err != nil {
			return nil, nil, err
		}
	} else {
		b, err := load()
		if err != nil {
			return nil, nil, err
		}
		sum := sha256.Sum256(b)
		want = hex.EncodeToString(sum[:])
	}

	answerWait, installWait := timeouts(lay)
	installed, err := m.installedHash(ctx, instance, lay)
	if err != nil {
		return nil, nil, err
	}
	if installed == want {
		info, err := c.waitInfo(ctx, answerWait)
		if err == nil && info.ExeSHA256 == want {
			return c, &EnsureResult{Info: info}, nil
		}
		if err == nil && info.RunningJobs > 0 && info.APIVersion == api.APIVersion {
			// The file is current but the process predates it, and is busy.
			return c, &EnsureResult{Info: info, Deferred: true}, nil
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		// Right file but no agent answering, or one that runs an older file:
		// reinstall the service and start it. What answers must be the file's
		// own program, not the old process that was there (it would be
		// reported as installed, and the machine would be recorded with the
		// old agent's hash).
		if err := m.runInstall(ctx, instance, lay, lay.InstallPath); err != nil {
			return nil, nil, err
		}
		c.setLayout(lay)
		c.setMuxUnsupported(false)
		c.CloseIdle() // connections to the old process
		c.RetireSession(mux.ByeRestart, "the agent was upgraded")
		info, err = c.waitInfoHash(ctx, installWait, want)
		if err != nil {
			return nil, nil, err
		}
		return c, &EnsureResult{Info: info, Installed: true}, nil
	}

	if installed != "" {
		if info, err := c.Info(ctx); err == nil && info.RunningJobs > 0 && info.APIVersion == api.APIVersion {
			return c, &EnsureResult{Info: info, Deferred: true}, nil
		}
	}

	bin, err = load()
	if err != nil {
		return nil, nil, err
	}
	tmp := lay.TempName(randHex(4))
	if err := m.ex.WriteFile(ctx, instance, lay.FilePath(tmp), bytes.NewReader(bin), uploadMeta(lay)); err != nil {
		return nil, nil, fmt.Errorf("write agent to %s: %w", instance, err)
	}
	if err := m.runInstall(ctx, instance, lay, tmp); err != nil {
		m.cleanup(instance, lay, tmp)
		return nil, nil, err
	}
	c.setLayout(lay)
	c.setMuxUnsupported(false)
	c.CloseIdle() // connections to the old process
	c.RetireSession(mux.ByeRestart, "the agent was upgraded")
	info, err := c.waitInfoHash(ctx, installWait, want)
	if err != nil {
		return nil, nil, err
	}
	return c, &EnsureResult{Info: info, Installed: true}, nil
}

func (m *Manager) cleanup(instance string, lay api.Layout, path string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = m.ex.Exec(ctx, instance, Command{Argv: lay.RemoveCommand(path)}, IO{})
}

// installedHash returns the SHA-256 of the installed file, or "" if the agent
// is not installed. It asks the file itself, so no hashing tool is needed in
// the guest.
func (m *Manager) installedHash(ctx context.Context, instance string, lay api.Layout) (string, error) {
	if c := m.Client(instance); c.useMux(ctx) || c.sessionUp() {
		// Where the machine's Incus agent can't take many new connections
		// (Windows), start the long session first: it is the one exec this
		// needs, and asking the running agent costs no other.
		_, err := c.ensureSession(ctx)
		switch {
		case err == nil:
			info, err := c.Info(ctx)
			if err != nil {
				return "", fmt.Errorf("check for the agent in %s: %w", instance, err)
			}
			// The file at the install path, which an upgrade or a person
			// may have replaced under the running agent: not the program
			// that runs (ExeSHA256). An agent that looked at another path
			// can't tell, and its own file is all there is.
			h := info.ExeSHA256
			if info.InstallPath == lay.InstallPath {
				h = info.InstalledSHA256
			}
			if !checkHex(h, 64) {
				return "", nil
			}
			return h, nil
		case !errors.Is(err, errMuxUnsupported):
			return "", fmt.Errorf("check for the agent in %s: %w", instance, err)
		}
		// No agent there yet, or one without sessions: ask the file itself.
	}
	var out limitWriter
	out.max = 4096
	var errb limitWriter
	errb.max = 1024
	code, err := m.ex.Exec(ctx, instance, Command{Argv: []string{lay.InstallPath, "version", "--json"}}, IO{Stdout: &out, Stderr: &errb})
	if err != nil {
		return "", fmt.Errorf("check for the agent in %s: %w", instance, err)
	}
	// Not installed is the usual first answer: a missing file is exit status
	// 127 (Incus fails the operation, the executor reports it as the status),
	// a file that isn't ours or isn't executable 126.
	if code != 0 {
		return "", nil
	}
	var v api.VersionInfo
	if err := json.Unmarshal(out.buf.Bytes(), &v); err != nil || !checkHex(v.SHA256, 64) {
		return "", nil // present but not our binary; replace it
	}
	m.Client(instance).noteCapabilities(v.Capabilities)
	return v.SHA256, nil
}

func (m *Manager) runInstall(ctx context.Context, instance string, lay api.Layout, path string) error {
	var out limitWriter
	out.max = 4096
	code, err := m.ex.Exec(ctx, instance, Command{Argv: []string{path, "install"}}, IO{Stdout: &out, Stderr: &out})
	if err != nil {
		return fmt.Errorf("run agent install in %s: %w", instance, err)
	}
	if code == 126 || code == 127 {
		// The file was written a moment ago: the guest can't run it. A
		// different architecture or a filesystem mounted noexec, not a
		// guest that isn't up yet. On Windows it is a program that was
		// removed or blocked by security software, or a 32-bit system.
		why := "a different architecture, or a filesystem mounted noexec"
		if lay.OS == api.OSWindows {
			why = "removed or blocked by security software, or not a 64-bit x86 system"
		}
		return fmt.Errorf("%w: %s in %s exited with status %d (%s); this is %s", ErrCannotRun, path, instance, code, sanitize(out.buf.String(), 256), why)
	}
	if code == installExitRolledBack {
		// The guest put the previous agent back because the new one did not answer (cmd/wei-agent/rollback.go).
		return fmt.Errorf("%w in %s: %s", ErrRolledBack, instance, sanitize(out.buf.String(), 1024))
	}
	if code != 0 {
		return fmt.Errorf("agent install in %s failed with status %d: %s", instance, code, sanitize(out.buf.String(), 1024))
	}
	return nil
}

// waitInfo polls Info until the agent answers or the time is up. Each attempt
// is itself an exec session that makes the guest start the agent if needed.
func (c *Client) waitInfo(ctx context.Context, d time.Duration) (*api.Info, error) {
	return c.waitInfoHash(ctx, d, "")
}

func (c *Client) waitInfoHash(ctx context.Context, d time.Duration, hash string) (*api.Info, error) {
	deadline := time.Now().Add(d)
	wait := 100 * time.Millisecond
	var last error
	for {
		info, err := c.Info(ctx)
		if err == nil && (hash == "" || info.ExeSHA256 == hash) {
			return info, nil
		}
		switch {
		case err != nil:
			last = err
		default:
			last = errors.New("the old agent is still running")
		}
		if errors.Is(err, ErrInvalidReply) {
			return nil, err
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("%w: agent in %s did not become ready: %v", ErrUnreachable, c.instance, last)
		}
		if !sleep(ctx, wait) {
			return nil, ctx.Err()
		}
		wait = min(wait*2, time.Second)
	}
}

type limitWriter struct {
	buf bytes.Buffer
	max int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		w.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// uploadMeta is the ownership and mode of a file the supervisor writes. On
// Windows there are no ids: -1 tells the executor not to set an owner, which
// the file service of the guest would refuse.
func uploadMeta(lay api.Layout) FileMeta {
	if lay.OS == api.OSWindows {
		return FileMeta{Mode: 0o755, UID: -1, GID: -1}
	}
	return FileMeta{Mode: 0o755}
}
