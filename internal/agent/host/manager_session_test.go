package host

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"

	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// sessionBox is a Linux machine whose current agent can have the long session: the session's `mux` exec leads to a handler that answers the
// API, and every other exec is counted (the file's `version`, one `connect` for each connection).
type sessionBox struct {
	hash    string
	execs   atomic.Int32 // every exec, the session's too
	muxes   atomic.Int32
	infos   atomic.Int32 // calls of /info that reached the agent
	connect *handlerExec
}

func newSessionBox(hash string) *sessionBox {
	b := &sessionBox{hash: hash}
	b.connect = &handlerExec{h: b.handler()}
	return b
}

func (b *sessionBox) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.infos.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(api.Info{AgentVersion: "x", APIVersion: api.APIVersion, ExeSHA256: b.hash, InstalledSHA256: b.hash, InstallPath: api.LayoutFor(api.OSLinux).InstallPath,
			Init: "systemd", Root: true, Capabilities: []string{api.CapMux}})
	})
}

func (b *sessionBox) Exec(ctx context.Context, inst string, cmd Command, io_ IO) (int, error) {
	b.execs.Add(1)
	last := ""
	if len(cmd.Argv) > 0 {
		last = cmd.Argv[len(cmd.Argv)-1]
	}
	switch last {
	case "mux":
		b.muxes.Add(1)
		return guest.RunMux(ctx, io_.Stdin, nopCloser{io_.Stdout}, guest.MuxOptions{Version: "test",
			Session: mux.Config{PingEvery: time.Second, PingTimeout: 5 * time.Second},
			Dial: func() (net.Conn, error) {
				near, far := net.Pipe()
				srv := &http.Server{Handler: b.handler()}
				go func() { _ = srv.Serve(&oneConnListener{c: far, done: make(chan struct{})}) }()
				return near, nil
			}}), nil
	case "connect":
		return b.connect.Exec(ctx, inst, cmd, io_)
	case "--json":
		out, _ := json.Marshal(api.VersionInfo{Version: "x", APIVersion: api.APIVersion, SHA256: b.hash, Path: cmd.Argv[0], Capabilities: []string{api.CapMux}})
		_, _ = io_.Stdout.Write(out)
		return 0, nil
	}
	return 127, nil
}

func (b *sessionBox) WriteFile(context.Context, string, string, io.Reader, FileMeta) error {
	return nil
}
func (b *sessionBox) ReadFile(context.Context, string, string, int64) ([]byte, error) {
	return nil, ErrNotExist
}

// countingManager is a Manager over the box whose agent file is "the agent"; osAsked counts how often the system of the machine was looked
// up (a call to Incus for each).
func countingManager(b *sessionBox) (*Manager, *atomic.Int32) {
	var osAsked atomic.Int32
	m := NewManager(b, WithBinary(func() ([]byte, error) { return []byte("the agent"), nil }),
		WithGuestOS(func(context.Context, string) (api.GuestOS, error) { osAsked.Add(1); return api.OSLinux, nil }),
		WithClientOptions(Options{CallTimeout: 5 * time.Second, MuxLossDelay: 30 * time.Millisecond}))
	return m, &osAsked
}

// While the session to a machine is up (the SSH watch, the logs and the rest hold it) a look at the machine's agent costs no exec and no call to
// Incus: Ensure asks the agent over the session, and the layout it found the first time stands (the session is to the process of this very machine).
// The idle daemon asked every machine this each minute for the resolver, and an exec of Incus is what most of the idle cost of Incus was.
func TestEnsureOverTheHeldSessionStartsNoExec(t *testing.T) {
	b := newSessionBox(hashOf([]byte("the agent")))
	m, osAsked := countingManager(b)
	ctx := context.Background()

	// Without a session: the exec of `version`, and one `connect` that the next calls reuse; the system is asked at each call.
	if _, _, err := m.Ensure(ctx, "m"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Ensure(ctx, "m"); err != nil {
		t.Fatal(err)
	}
	if osAsked.Load() != 2 {
		t.Fatalf("without a session the system of the machine was asked %d times in 2 calls, not 2", osAsked.Load())
	}
	if b.muxes.Load() != 0 {
		t.Fatalf("a session was started by Ensure: %d", b.muxes.Load())
	}

	// Another feature holds the session.
	c := m.Client("m")
	if _, err := c.ensureSession(ctx); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	execs, asked, infos := b.execs.Load(), osAsked.Load(), b.infos.Load()
	for i := 0; i < 5; i++ {
		_, res, err := m.Ensure(ctx, "m")
		if err != nil || res.Installed || res.Info.ExeSHA256 != b.hash {
			t.Fatalf("call %d: %v %+v", i, err, res)
		}
	}
	if got := b.execs.Load() - execs; got != 0 {
		t.Errorf("5 calls over a held session started %d execs", got)
	}
	if got := osAsked.Load() - asked; got != 0 {
		t.Errorf("5 calls over a held session asked Incus for the system %d times", got)
	}
	if b.infos.Load() == infos {
		t.Error("the agent was not asked at all: the answer was kept from earlier")
	}
	if b.muxes.Load() != 1 {
		t.Errorf("sessions started: %d", b.muxes.Load())
	}
}

// A call that is not Ensure takes the session too: the agent's API is reached through it, not by an exec of `connect`.
func TestApiCallsGoOverTheHeldSessionOnLinux(t *testing.T) {
	b := newSessionBox(hashOf([]byte("the agent")))
	m, _ := countingManager(b)
	ctx := context.Background()
	c := m.Client("m")
	defer c.Close()
	if _, err := c.ensureSession(ctx); err != nil {
		t.Fatal(err)
	}
	execs := b.execs.Load()
	for i := 0; i < 3; i++ {
		if _, err := c.Info(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := b.execs.Load() - execs; got != 0 {
		t.Fatalf("3 calls started %d execs", got)
	}
	// With the mode off nothing goes over a session, whatever is there.
	off := NewClient(b, "m", Options{Mux: MuxOff})
	defer off.Close()
	if off.sessionUp() {
		t.Fatal("a session in the mode that has none")
	}
}

// The hash of the embedded file is not made again at each Ensure, and the file is not read (10 MiB copied and hashed 20 times a minute with 20
// machines was a third of what the idle daemon spent); it is read when it is to be written.
func TestEnsureDoesNotReadTheEmbeddedFileToCompareIt(t *testing.T) {
	b := newSessionBox(hashOf([]byte("the agent")))
	var reads, hashes atomic.Int32
	m := NewManager(b, WithClientOptions(Options{CallTimeout: 5 * time.Second}))
	m.binary = func(api.GuestOS) ([]byte, error) { reads.Add(1); return []byte("the agent"), nil }
	m.hashOf = func(api.GuestOS) (string, error) { hashes.Add(1); return b.hash, nil }
	for i := 0; i < 3; i++ {
		if _, res, err := m.Ensure(context.Background(), "m"); err != nil || res.Installed {
			t.Fatalf("%v %+v", err, res)
		}
	}
	if reads.Load() != 0 {
		t.Fatalf("the file was read %d times to compare it", reads.Load())
	}
	// A machine with another agent gets the file: it is read, once.
	b.hash = hashOf([]byte("an old agent"))
	wrote := &writeCounter{sessionBox: b}
	m2 := NewManager(wrote, WithClientOptions(Options{CallTimeout: 5 * time.Second}))
	m2.binary = m.binary
	m2.hashOf = func(api.GuestOS) (string, error) { return hashOf([]byte("the agent")), nil }
	_, _, _ = m2.Ensure(context.Background(), "m") // the box doesn't install: the error is not the point
	if reads.Load() != 1 || wrote.n.Load() != 1 {
		t.Fatalf("reads %d, writes %d", reads.Load(), wrote.n.Load())
	}
}

type writeCounter struct {
	*sessionBox
	n atomic.Int32
}

func (w *writeCounter) WriteFile(ctx context.Context, i, p string, r io.Reader, m FileMeta) error {
	w.n.Add(1)
	return w.sessionBox.WriteFile(ctx, i, p, r, m)
}

// The embedded agents come with a hash that is not taken again; an agent a test supplies has none (its bytes may change).
func TestOnlyTheEmbeddedAgentsHaveAKnownHash(t *testing.T) {
	if NewManager(newSessionBox("x")).hashOf == nil {
		t.Error("the embedded agent's hash is taken at each Ensure")
	}
	f := func() ([]byte, error) { return nil, nil }
	if NewManager(newSessionBox("x"), WithBinary(f)).hashOf != nil {
		t.Error("a supplied agent has the hash of the embedded one")
	}
	if NewManager(newSessionBox("x"), WithBinaryFor(func(api.GuestOS) ([]byte, error) { return nil, nil })).hashOf != nil {
		t.Error("a supplied agent has the hash of the embedded one")
	}
}

// The session to a Linux machine is asked after 10 s of silence, to a Windows machine after the 5 s that its watchdog was fitted to; a value
// that a test or a caller set is left alone.
func TestSessionPingValueByGuestSystem(t *testing.T) {
	for _, tc := range []struct {
		os   api.GuestOS
		cfg  time.Duration
		want time.Duration
	}{
		{api.OSLinux, 0, mux.PingHost},
		{api.OSWindows, 0, 5 * time.Second},
		{api.OSLinux, 300 * time.Millisecond, 300 * time.Millisecond},
	} {
		g := newRealGuest(t)
		c := NewClient(g, "i", Options{Mux: MuxOn, MuxConfig: mux.Config{PingEvery: tc.cfg}})
		c.guestOS = func(context.Context) (api.GuestOS, error) { return tc.os, nil }
		s, err := c.ensureSession(bg())
		if err != nil {
			c.Close()
			t.Fatalf("%v: %v", tc.os, err)
		}
		if got := s.s.PingEvery(); got != tc.want {
			t.Errorf("%v with %v: pings after %v, want %v", tc.os, tc.cfg, got, tc.want)
		}
		c.Close()
	}
}
