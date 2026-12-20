package termsession

import (
	"context"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/termsession/vt"
)

// clock is a time that the test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newShared(t *testing.T, r Machines, mut ...func(*Options)) (*Manager, *clock) {
	t.Helper()
	clk := &clock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	return newManager(t, r, append([]func(*Options){func(o *Options) {
		o.Shared, o.IDPrefix, o.Now = true, "wterm", clk.now
		o.Detach = 10 * time.Minute
		o.Idle = 40 * time.Millisecond // not used by a shared session, but it sets how often the housekeeping looks
	}}, mut...)...), clk
}

func openWeb(t *testing.T, m *Manager, machine string) *Session {
	t.Helper()
	s, err := m.Open(context.Background(), OpenRequest{Owner: "web", Client: "web UI", Env: "shop", Machine: machine, Cols: 80, Rows: 24})
	must(t, err)
	return s
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("timed out: " + what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// drain reads what a viewer is sent until it has seen want in the output.
func drain(t *testing.T, w *Watcher, want string) string {
	t.Helper()
	var seen strings.Builder
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(seen.String(), want) {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		ev, err := w.Next(ctx)
		cancel()
		if err != nil {
			t.Fatalf("waiting for %q: %v (saw %q)", want, err, seen.String())
		}
		if ev.Kind == EventOutput {
			seen.Write(ev.Data)
		}
	}
	return seen.String()
}

func TestASharedSessionIsKeptForTheDetachTimeAfterTheLastViewerLeft(t *testing.T) {
	m, clk := newShared(t, &runner{})
	s := openWeb(t, m, "web")
	if !strings.HasPrefix(s.ID(), "wterm_") {
		t.Fatal(s.ID())
	}
	// Created and not yet attached: the countdown runs from the start, so a
	// page that never comes back doesn't leave a shell for ever.
	if i := s.WebInfo(); i.DetachedSince == nil || i.ExpiresAt == nil || !i.ExpiresAt.Equal(i.DetachedSince.Add(10*time.Minute)) {
		t.Fatalf("%+v", i)
	}

	w, _ := s.Attach(80, 24)
	if i := s.WebInfo(); i.Viewers != 1 || i.DetachedSince != nil || i.ExpiresAt != nil {
		t.Fatalf("a viewed session has no countdown: %+v", i)
	}
	// However long somebody looks, it is not idle.
	clk.advance(3 * time.Hour)
	time.Sleep(150 * time.Millisecond)
	if !s.Running() {
		t.Fatalf("a session that is looked at ended: %+v", s.WebInfo())
	}

	w.Close()
	i := s.WebInfo()
	if i.Viewers != 0 || i.DetachedSince == nil || !i.DetachedSince.Equal(clk.now()) {
		t.Fatalf("%+v", i)
	}

	// Back in time: the countdown stops.
	clk.advance(9 * time.Minute)
	w, _ = s.Attach(80, 24)
	time.Sleep(150 * time.Millisecond)
	if !s.Running() {
		t.Fatal("ended although a viewer came back in time")
	}
	w.Close()

	// Not back in time: it ends, says why, and stays readable for the keep time.
	clk.advance(10*time.Minute + time.Second)
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("it did not end: %+v", s.WebInfo())
	}
	i = s.WebInfo()
	if i.State != api.TerminalEnded || i.Reason != "nobody came back in 10 minutes" || i.KeptUntil == nil {
		t.Fatalf("%+v", i)
	}
	if _, err := m.GetOn("web", "shop", "web", s.ID()); err != nil {
		t.Fatal("an ended session is still there to read")
	}
	clk.advance(DefaultKeep + time.Second)
	eventually(t, "the ended session is forgotten", func() bool { _, err := m.Get("web", s.ID()); return err != nil })
}

func TestAReturningViewerGetsTheScreenAsItWas(t *testing.T) {
	m, clk := newShared(t, &runner{})
	s := openWeb(t, m, "web")
	w, _ := s.Attach(80, 24)
	must(t, w.Write(context.Background(), []byte("make all\r")))
	drain(t, w, "you said: make all")
	w.Close() // the page was reloaded

	// The shell goes on while nobody looks.
	clk.advance(2 * time.Minute)
	w2, snap := s.Attach(100, 30)
	defer w2.Close()
	if !strings.Contains(string(snap), "you said: make all") {
		t.Fatalf("the snapshot lost what was on the screen: %q", snap)
	}
	if got := s.WebInfo(); got.Cols != 100 || got.Rows != 30 {
		t.Fatalf("the terminal takes the size of the viewer that attached: %+v", got)
	}
	// And the new viewer types as before.
	must(t, w2.Write(context.Background(), []byte("again\r")))
	drain(t, w2, "you said: again")
}

func TestEveryViewerTypesAndTheSizeIsTheLastTypersOrResizers(t *testing.T) {
	m, _ := newShared(t, &runner{})
	s := openWeb(t, m, "web")
	a, _ := s.Attach(80, 24)
	defer a.Close()
	b, _ := s.Attach(120, 40)
	defer b.Close()
	if s.WebInfo().Viewers != 2 {
		t.Fatalf("%+v", s.WebInfo())
	}
	// A told that its size is not the terminal's, and how many look.
	var sawSize, sawTwo bool
	for i := 0; i < 8 && !(sawSize && sawTwo); i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		ev, err := a.Next(ctx)
		cancel()
		must(t, err)
		switch ev.Kind {
		case EventSize:
			sawSize = sawSize || (ev.Cols == 120 && ev.Rows == 40)
		case EventViewers:
			sawTwo = sawTwo || ev.Viewers == 2
		}
	}
	if !sawSize || !sawTwo {
		t.Fatalf("A was told of B's size = %v and of two viewers = %v", sawSize, sawTwo)
	}

	// Both type; the one that typed last sets the size.
	must(t, a.Write(context.Background(), []byte("from a\r")))
	if got := s.WebInfo(); got.Cols != 80 || got.Rows != 24 {
		t.Fatalf("A typed: %+v", got)
	}
	must(t, b.Write(context.Background(), []byte("from b\r")))
	if got := s.WebInfo(); got.Cols != 120 || got.Rows != 40 {
		t.Fatalf("B typed: %+v", got)
	}
	drain(t, a, "you said: from b")
	// A resize is the viewer's own window: it applies at once.
	must(t, a.Resize(90, 30))
	if got := s.WebInfo(); got.Cols != 90 || got.Rows != 30 {
		t.Fatalf("A resized: %+v", got)
	}
	// One leaving doesn't start the countdown; the last does.
	a.Close()
	if s.WebInfo().DetachedSince != nil {
		t.Fatal("a viewer is still there")
	}
	b.Close()
	if s.WebInfo().DetachedSince == nil {
		t.Fatal("nobody is there")
	}
}

func TestASharedSessionsViewersEndWithWhyItEnded(t *testing.T) {
	m, _ := newShared(t, &runner{})
	for _, tc := range []struct {
		name   string
		end    func(m *Manager, s *Session)
		reason string
		exit   *int
	}{
		{"a person ends it", func(m *Manager, s *Session) { must(t, m.End("web", s.ID())) }, "ended by a person", nil},
		{"the machine stops", func(m *Manager, s *Session) { m.CloseMachine("shop", "web", "the machine stopped") }, "the machine stopped", nil},
		{"the shell exits", func(m *Manager, s *Session) { must(t, s.sendInput(context.Background(), []byte("exit 3\r"))) }, "", ptr(3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openWeb(t, m, "web")
			w, _ := s.Attach(80, 24)
			defer w.Close()
			tc.end(m, s)
			var ev Event
			for {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				var err error
				ev, err = w.Next(ctx)
				cancel()
				must(t, err)
				if ev.Kind == EventEnd {
					break
				}
			}
			if ev.Reason != tc.reason || (tc.exit == nil) != (ev.ExitCode == nil) || (tc.exit != nil && *ev.ExitCode != *tc.exit) {
				t.Fatalf("%+v", ev)
			}
		})
	}
}

func ptr(n int) *int { return &n }

func TestEndingASessionRemovesItFromTheListAndEndedOnesStayUntilEnded(t *testing.T) {
	m, _ := newShared(t, &runner{})
	a, b := openWeb(t, m, "web"), openWeb(t, m, "web")
	other := openWeb(t, m, "db")
	if n := len(m.ListMachine("shop", "web")); n != 2 {
		t.Fatalf("%d", n)
	}
	must(t, m.End("web", a.ID()))
	<-a.Done()
	list := m.ListMachine("shop", "web")
	if len(list) != 1 || list[0].ID != b.ID() {
		t.Fatalf("%+v", list)
	}
	if _, err := m.GetOn("web", "shop", "web", other.ID()); err == nil {
		t.Fatal("a session of another machine is found under this one")
	}
	// A shell that exits stays listed, with its status, to be read.
	must(t, b.sendInput(context.Background(), []byte("exit 2\r")))
	<-b.Done()
	list = m.ListMachine("shop", "web")
	if len(list) != 1 || list[0].State != api.TerminalExited || list[0].ExitCode == nil || *list[0].ExitCode != 2 {
		t.Fatalf("%+v", list)
	}
	// Ending it again removes it.
	must(t, m.End("web", b.ID()))
	if n := len(m.ListMachine("shop", "web")); n != 0 {
		t.Fatalf("%d", n)
	}
}

func TestSharedSessionLimits(t *testing.T) {
	m, _ := newShared(t, &runner{}, func(o *Options) { o.MaxPerOwner, o.MaxPerMachine = 5, 2 })
	openWeb(t, m, "web")
	openWeb(t, m, "web")
	if _, err := m.Open(context.Background(), OpenRequest{Owner: "web", Env: "shop", Machine: "web"}); err != ErrTooManyOnMachine {
		t.Fatalf("a third on one machine: %v", err)
	}
	openWeb(t, m, "db")
	openWeb(t, m, "db")
	openWeb(t, m, "cache")
	if _, err := m.Open(context.Background(), OpenRequest{Owner: "web", Env: "shop", Machine: "cache"}); err != ErrTooMany {
		t.Fatalf("a sixth in all: %v", err)
	}
	// A session that ended gives its place back.
	s := m.ListMachine("shop", "web")[0]
	must(t, m.End("web", s.ID))
	openWeb(t, m, "web")
}

func TestASharedSessionDoesNotAnswerTheTerminalsQueriesWhileSomebodyLooks(t *testing.T) {
	// A browser's terminal answers a query itself, and two answers would be
	// typed into the shell. With nobody looking the daemon answers, so that
	// the program doesn't wait for nobody.
	var mu sync.Mutex
	var typed []string
	r := &runner{shell: func(ctx context.Context, rw io.ReadWriter, resize <-chan api.TerminalSize) int {
		go func() {
			buf := make([]byte, 256)
			for {
				n, err := rw.Read(buf)
				if err != nil {
					return
				}
				mu.Lock()
				typed = append(typed, string(buf[:n]))
				mu.Unlock()
			}
		}()
		rw.Write([]byte("\x1b[c"))
		<-ctx.Done()
		return 0
	}}
	m, _ := newShared(t, r)
	s := openWeb(t, m, "web")
	eventually(t, "the daemon answers a query nobody sees", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(typed) > 0
	})
	mu.Lock()
	typed = nil
	mu.Unlock()
	w, _ := s.Attach(80, 24)
	defer w.Close()
	s.output([]byte("\x1b[c"))
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(typed) != 0 {
		t.Fatalf("the daemon typed %q while a viewer was there", typed)
	}
}

func TestAnMCPManagerCannotReachASharedManagersSessions(t *testing.T) {
	// The two managers share nothing: a handle of one is no handle of the
	// other, whatever its owner is called.
	people, _ := newShared(t, &runner{})
	clients := newManager(t, &runner{})
	s := openWeb(t, people, "web")
	for _, owner := range []string{"web", "token:aaaa", "uid:1000"} {
		if _, err := clients.Get(owner, s.ID()); err == nil {
			t.Fatalf("owner %q reached a person's session through the MCP manager", owner)
		}
	}
	if _, err := clients.GetAny(s.ID()); err == nil {
		t.Fatal("GetAny of the MCP manager found a person's session")
	}
	if len(clients.ListAll()) != 0 || clients.Count() != 0 {
		t.Fatal("the MCP manager counts a person's session")
	}
	// And revoking a token (CloseOwner) never touches the people's manager.
	t2 := open(t, clients, "token:aaaa")
	clients.CloseOwner("token:aaaa", "its token was revoked")
	<-t2.Done()
	if !s.Running() {
		t.Fatal("a revoked token ended a person's shell")
	}
}

func TestAViewerThatComesBackCanScrollBackToWhatScrolledAway(t *testing.T) {
	m, _ := newShared(t, &runner{})
	s := openWeb(t, m, "web")
	w, _ := s.Attach(80, 10)
	for i := 1; i <= 40; i++ {
		must(t, w.Write(context.Background(), []byte("n"+strconv.Itoa(i)+"\r")))
	}
	drain(t, w, "you said: n40")
	w.Close()

	back, snap := s.Attach(80, 10)
	defer back.Close()
	// What the new viewer's terminal holds after the snapshot: the lines that
	// scrolled away are in its scrollback, in order, and the screen is the
	// shell's.
	term := vt.New(80, 10)
	term.Write(snap)
	if term.HistoryLen() < 30 {
		t.Fatalf("only %d lines to scroll back to", term.HistoryLen())
	}
	if got := strings.Join(term.Lines(), "\n"); !strings.Contains(got, "you said: n40") {
		t.Fatalf("the screen:\n%s", got)
	}
	if !strings.HasPrefix(string(snap), "ready") {
		t.Fatalf("history starts at the first line: %q", snap[:40])
	}
	// A watcher of an MCP session gets no history: its snapshot is the screen.
	clients := newManager(t, &runner{})
	c := open(t, clients, "o")
	for i := 1; i <= 40; i++ {
		must(t, c.Send(context.Background(), []byte("n"+strconv.Itoa(i)+"\r")))
	}
	waitText(t, c, 0, "you said: n40")
	cw, csnap := c.Watch()
	defer cw.Close()
	if strings.Contains(string(csnap), "you said: n3\r") || !strings.HasPrefix(string(csnap), "\x1b[0m\x1b[?1049l") {
		t.Fatalf("%q", csnap[:60])
	}
}

// On a real Incus the shell's connection ends with 137 (or an error) a little
// before the engine says that the machine has stopped. The person is told the
// reason, not the number.
func TestAShellThatDiesWithItsMachineSaysSo(t *testing.T) {
	r := &runner{stopped: map[string]bool{}}
	r.shell = func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		io.WriteString(rw, "$ ")
		if ctx.Err() == nil {
			buf := make([]byte, 16)
			rw.Read(buf) // one key kills it
		}
		return 137
	}
	m, _ := newShared(t, r, func(o *Options) { o.StopGrace = 500 * time.Millisecond })

	// The machine is found stopped a moment after the shell died.
	s := openWeb(t, m, "web")
	go func() {
		time.Sleep(100 * time.Millisecond)
		r.mu.Lock()
		r.stopped["web"] = true
		r.mu.Unlock()
	}()
	must(t, s.sendInput(context.Background(), []byte("x")))
	<-s.Done()
	if i := s.WebInfo(); i.State != api.TerminalEnded || i.Reason != "the machine stopped" || i.ExitCode != nil {
		t.Fatalf("%+v", i)
	}

	// The machine keeps running: it was the shell's own status.
	s2 := openWeb(t, m, "db")
	must(t, s2.sendInput(context.Background(), []byte("x")))
	<-s2.Done()
	if i := s2.WebInfo(); i.State != api.TerminalExited || i.ExitCode == nil || *i.ExitCode != 137 {
		t.Fatalf("%+v", i)
	}
}

func TestDetachMinutesRoundsUpAndNeverSaysZero(t *testing.T) {
	for d, want := range map[time.Duration]int{0: 10, 30 * time.Second: 1, time.Minute: 1, 61 * time.Second: 2, 25 * time.Minute: 25} {
		m := New(Options{Shared: true, Detach: d})
		if got := m.DetachMinutes(); got != want {
			t.Errorf("%v: %d, want %d", d, got, want)
		}
	}
}

// A guest that is slow to shut down: the shell's connection ends, and the
// machine still reads as running for longer than the grace, but a stop was
// asked for. The person is told that the machine stopped, when it did, not
// "exit 137". Without the engine's word the shell was reported as exited
// after the grace.
func TestAShellOfAMachineThatIsSlowToStopSaysThatItStopped(t *testing.T) {
	r := &runner{stopped: map[string]bool{}, leaving: map[string]engine.Leaving{"web": engine.Stopping}}
	r.shell = func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		io.WriteString(rw, "$ ")
		if ctx.Err() == nil {
			buf := make([]byte, 16)
			rw.Read(buf)
		}
		return 137
	}
	m, _ := newShared(t, r, func(o *Options) { o.StopGrace = 200 * time.Millisecond })
	s := openWeb(t, m, "web")
	go func() {
		time.Sleep(1200 * time.Millisecond) // six times the grace
		r.mu.Lock()
		r.stopped["web"] = true
		r.mu.Unlock()
	}()
	must(t, s.sendInput(context.Background(), []byte("x")))
	<-s.Done()
	if i := s.WebInfo(); i.State != api.TerminalEnded || i.Reason != "the machine stopped" || i.ExitCode != nil {
		t.Fatalf("%+v", i)
	}
}
