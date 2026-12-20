package termsession

import (
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// shellFunc is a test shell: it gets the terminal's two ends.
type shellFunc func(ctx context.Context, rw io.ReadWriter, resize <-chan api.TerminalSize) int

// runner is a Machines whose terminals run shellFuncs.
type runner struct {
	mu      sync.Mutex
	stopped map[string]bool
	leaving map[string]engine.Leaving
	shell   shellFunc
	opens   int
	sizes   []api.TerminalSize
}

func (r *runner) GetMachine(ctx context.Context, env, machine string) (api.Machine, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if machine == "gone" {
		return api.Machine{}, engine.NotFound("no such machine")
	}
	st := api.StateRunning
	if r.stopped[machine] {
		st = api.StatePoweroff
	}
	return api.Machine{Name: api.Name(machine), State: st}, nil
}

// Leaving makes the runner a engine.LeavingReporter.
func (r *runner) Leaving(env, machine string) engine.Leaving {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.leaving[machine]
}

func (r *runner) Terminal(ctx context.Context, env, machine string, size api.TerminalSize, stream io.ReadWriter, resize <-chan api.TerminalSize) (int, error) {
	r.mu.Lock()
	r.opens++
	r.sizes = append(r.sizes, size)
	sh := r.shell
	r.mu.Unlock()
	if sh == nil {
		sh = echoShell
	}
	return sh(ctx, stream, resize), nil
}

// echoShell prints a prompt, echoes each line, and exits on "exit N".
func echoShell(ctx context.Context, rw io.ReadWriter, resize <-chan api.TerminalSize) int {
	io.WriteString(rw, "ready\r\n$ ")
	buf := make([]byte, 1024)
	var line []byte
	for {
		n, err := rw.Read(buf)
		if err != nil {
			return 0
		}
		for _, c := range buf[:n] {
			switch c {
			case '\r':
				l := string(line)
				line = nil
				if strings.HasPrefix(l, "exit") {
					code, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(l, "exit")))
					io.WriteString(rw, "\r\nlogout\r\n")
					return code
				}
				io.WriteString(rw, "\r\nyou said: "+l+"\r\n$ ")
			case 0x03:
				line = nil
				io.WriteString(rw, "^C\r\n$ ")
			default:
				line = append(line, c)
				rw.Write([]byte{c})
			}
		}
	}
}

func newManager(t *testing.T, r Machines, mut ...func(*Options)) *Manager {
	t.Helper()
	o := Options{Engine: r, StartTimeout: 2 * time.Second}
	for _, f := range mut {
		f(&o)
	}
	m := New(o)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		m.Shutdown(ctx)
	})
	return m
}

func open(t *testing.T, m *Manager, owner string) *Session {
	t.Helper()
	s, err := m.Open(context.Background(), OpenRequest{Owner: owner, Client: "test", Env: "shop", Machine: "web"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func waitText(t *testing.T, s *Session, from int64, pattern string) WaitResult {
	t.Helper()
	res := s.Wait(context.Background(), WaitOptions{From: from, Pattern: regexp.MustCompile(pattern), Timeout: 5 * time.Second})
	if res.Reason != WaitMatch {
		t.Fatalf("waiting for %q: %s (screen %q)", pattern, res.Reason, s.Screen().Lines)
	}
	return res
}

func TestOpenReadAndSend(t *testing.T) {
	r := &runner{}
	m := newManager(t, r)
	s := open(t, m, "o1")
	if !strings.HasPrefix(s.ID(), "term_") || len(s.ID()) != 21 {
		t.Fatalf("handle %q", s.ID())
	}
	got := s.Read(0, 1000)
	if string(got.Data) != "ready\r\n$ " || got.Lost != 0 {
		t.Fatalf("%+v", got)
	}
	// Reading with a negative position continues where the last read ended.
	must(t, s.Send(context.Background(), []byte("hi\r")))
	waitText(t, s, got.Next, `you said: hi`)
	got2 := s.Read(-1, 1000)
	if got2.From != got.Next || !strings.Contains(string(got2.Data), "you said: hi") {
		t.Fatalf("%+v", got2)
	}
	if v := s.Screen(); !v.Available || len(v.Lines) != 4 || v.Lines[0] != "ready" || v.Lines[3] != "$" {
		t.Fatalf("%+v", v)
	}
	info := s.Info()
	if info.State != api.TerminalRunning || info.Environment != "shop" || info.Machine != "web" || info.Owner != "o1" || info.Cols != 120 || info.Rows != 32 {
		t.Fatalf("%+v", info)
	}
	if r.sizes[0].Cols != 120 || r.sizes[0].Rows != 32 {
		t.Fatalf("%+v", r.sizes)
	}
}

func TestOpenRefusals(t *testing.T) {
	r := &runner{stopped: map[string]bool{"off": true}}
	m := newManager(t, r)
	for machine, want := range map[string]engine.ErrorKind{"gone": engine.KindNotFound, "off": engine.KindConflict} {
		_, err := m.Open(context.Background(), OpenRequest{Owner: "o", Env: "shop", Machine: machine})
		var ee *engine.Error
		if !errors.As(err, &ee) || ee.Kind != want {
			t.Errorf("%s: %v", machine, err)
		}
	}
	if len(m.ListAll()) != 0 {
		t.Fatal("a refused open left a session")
	}
}

func TestSizeIsClamped(t *testing.T) {
	r := &runner{}
	m := newManager(t, r)
	s, err := m.Open(context.Background(), OpenRequest{Owner: "o", Env: "shop", Machine: "web", Cols: 100000, Rows: 1})
	must(t, err)
	if i := s.Info(); i.Cols != 500 || i.Rows != MinRows {
		t.Fatalf("%+v", i)
	}
}

// Somebody else's handle and a handle that doesn't exist give one answer.
func TestOtherOwnersHandleLooksLikeNoHandle(t *testing.T) {
	m := newManager(t, &runner{})
	s := open(t, m, "alice")
	_, e1 := m.Get("mallory", s.ID())
	_, e2 := m.Get("mallory", "term_0000000000000000")
	_, e3 := m.Get("alice", "term_0000000000000000")
	if e1 != ErrNotFound || e2 != ErrNotFound || e3 != ErrNotFound || e1.Error() != e2.Error() {
		t.Fatalf("%v %v %v", e1, e2, e3)
	}
	if err := m.Close("mallory", s.ID()); err != ErrNotFound {
		t.Fatalf("%v", err)
	}
	if !s.Running() {
		t.Fatal("somebody else closed it")
	}
	if l := m.List("mallory"); len(l) != 0 {
		t.Fatalf("%+v", l)
	}
	if l := m.List("alice"); len(l) != 1 {
		t.Fatalf("%+v", l)
	}
	if _, err := m.Get("alice", s.ID()); err != nil {
		t.Fatal(err)
	}
}

func TestLimitPerOwner(t *testing.T) {
	m := newManager(t, &runner{})
	var first *Session
	for i := 0; i < DefaultMaxPerOwner; i++ {
		s := open(t, m, "a")
		if first == nil {
			first = s
		}
	}
	if _, err := m.Open(context.Background(), OpenRequest{Owner: "a", Env: "shop", Machine: "web"}); err != ErrTooMany {
		t.Fatalf("the ninth: %v", err)
	}
	open(t, m, "b") // the limit is per owner
	must(t, m.Close("a", first.ID()))
	open(t, m, "a") // an ended session no longer counts
}

func TestExitCodeStaysReadableThenGoes(t *testing.T) {
	m := newManager(t, &runner{}, func(o *Options) { o.Keep = 200 * time.Millisecond })
	s := open(t, m, "o")
	must(t, s.Send(context.Background(), []byte("exit 7\r")))
	res := s.Wait(context.Background(), WaitOptions{From: 0, Timeout: 5 * time.Second})
	if res.Reason != WaitExit {
		t.Fatal(res.Reason)
	}
	info := s.Info()
	if info.State != api.TerminalExited || info.ExitCode == nil || *info.ExitCode != 7 || info.KeptUntil == nil {
		t.Fatalf("%+v", info)
	}
	if err := s.Send(context.Background(), []byte("x")); err != ErrEnded {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(string(s.Read(0, 4096).Data), "logout") {
		t.Fatal("the output is gone with the shell")
	}
	if g, err := m.Get("o", s.ID()); err != nil || g != s {
		t.Fatal(err)
	}
	// It doesn't count against the limit, and goes after the keep time.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := m.Get("o", s.ID()); err == ErrNotFound {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("an ended session was kept for ever")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestIdleSessionsCloseAndWaitingCountsAsUse(t *testing.T) {
	m := newManager(t, &runner{}, func(o *Options) { o.Idle = 150 * time.Millisecond })
	idle := open(t, m, "o")
	waiting := open(t, m, "o")
	done := make(chan WaitResult, 1)
	go func() {
		done <- waiting.Wait(context.Background(), WaitOptions{From: -1, Pattern: regexp.MustCompile(`never appears`), Timeout: 700 * time.Millisecond})
	}()
	select {
	case <-idle.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("an idle session stayed open")
	}
	if i := idle.Info(); i.State != api.TerminalEnded || !strings.Contains(i.Reason, "idle") {
		t.Fatalf("%+v", i)
	}
	if res := <-done; res.Reason != WaitTimeout {
		t.Fatalf("%+v", res)
	}
	if !waiting.Running() {
		t.Fatal("a session that was being waited on was closed as idle")
	}
	// Once the wait is over, the idle time runs from its end.
	select {
	case <-waiting.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("it never became idle")
	}
}

func TestMachineStopEndsSessions(t *testing.T) {
	m := newManager(t, &runner{})
	a, b := open(t, m, "o"), open(t, m, "o")
	other, err := m.Open(context.Background(), OpenRequest{Owner: "o", Env: "shop", Machine: "db"})
	must(t, err)
	m.CloseMachine("shop", "web", "the machine stopped")
	for _, s := range []*Session{a, b} {
		<-s.Done()
		if i := s.Info(); i.State != api.TerminalEnded || i.Reason != "the machine stopped" {
			t.Fatalf("%+v", i)
		}
	}
	if !other.Running() {
		t.Fatal("another machine's session ended")
	}
	if n := m.CloseOwner("o", "token revoked"); n != 1 {
		t.Fatalf("%d", n)
	}
	<-other.Done()
	if other.Info().Reason != "token revoked" {
		t.Fatal(other.Info().Reason)
	}
}

func TestShutdownEndsEverythingAndLeavesNoGoroutines(t *testing.T) {
	r := &runner{}
	time.Sleep(50 * time.Millisecond) // let the goroutines of earlier tests finish
	before := runtime.NumGoroutine()
	m := New(Options{Engine: r})
	var ss []*Session
	for i := 0; i < 5; i++ {
		s, err := m.Open(context.Background(), OpenRequest{Owner: "o", Env: "shop", Machine: "web"})
		must(t, err)
		ss = append(ss, s)
	}
	w, _ := ss[0].Watch()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.Shutdown(ctx)
	for _, s := range ss {
		select {
		case <-s.Done():
		default:
			t.Fatal("a session survived the shutdown")
		}
		if s.Info().Reason != "the daemon is stopping" {
			t.Fatal(s.Info().Reason)
		}
	}
	ev, err := w.Next(context.Background())
	for err == nil && ev.Kind != EventEnd {
		ev, err = w.Next(context.Background())
	}
	if err != nil {
		t.Fatalf("the watcher wasn't told: %v", err)
	}
	if _, err := m.Open(context.Background(), OpenRequest{Owner: "o", Env: "shop", Machine: "web"}); err == nil {
		t.Fatal("opened a session after the shutdown")
	}
	m.Shutdown(ctx) // twice is fine
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		buf := make([]byte, 1<<16)
		t.Fatalf("%d goroutines before, %d after:\n%s", before, n, buf[:runtime.Stack(buf, true)])
	}
}

func TestRingReportsWhatWasLost(t *testing.T) {
	r := &runner{shell: func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		for i := 0; i < 100; i++ {
			io.WriteString(rw, strings.Repeat("x", 99)+"\n")
		}
		<-ctx.Done()
		return 0
	}}
	m := newManager(t, r, func(o *Options) { o.RingSize = 1000 })
	s := open(t, m, "o")
	deadline := time.Now().Add(5 * time.Second)
	for s.Position() < 10000 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := s.Read(0, 100000)
	if got.Lost <= 0 || got.From != got.Lost || got.Next != 10000 || int64(len(got.Data)) != got.Next-got.From {
		t.Fatalf("lost %d from %d next %d len %d", got.Lost, got.From, got.Next, len(got.Data))
	}
	if got.Lost+int64(len(got.Data)) != 10000 {
		t.Fatalf("the numbers don't add up: %d + %d", got.Lost, len(got.Data))
	}
	if len(got.Data) < 1000 || len(got.Data) > 2000 {
		t.Fatalf("kept %d bytes", len(got.Data))
	}
	// Caught up: nothing is lost.
	if again := s.Read(got.Next, 100); len(again.Data) != 0 || again.Lost != 0 {
		t.Fatalf("%+v", again)
	}
}

func TestReadStopsBetweenCharacters(t *testing.T) {
	r := &runner{shell: func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		io.WriteString(rw, "日本語\x1b[1;31mred\x1b[0m")
		<-ctx.Done()
		return 0
	}}
	m := newManager(t, r)
	s := open(t, m, "o")
	var all []byte
	pos := int64(0)
	for i := 0; i < 100; i++ {
		res := s.Read(pos, 4) // too small to hold a character with its neighbours
		if len(res.Data) == 0 {
			break
		}
		if !bytes.Equal(res.Data, bytes.ToValidUTF8(res.Data, nil)) {
			t.Fatalf("a read cut a character: %q", res.Data)
		}
		all = append(all, res.Data...)
		pos = res.Next
	}
	if string(all) != "日本語\x1b[1;31mred\x1b[0m" {
		t.Fatalf("%q", all)
	}
}

func TestWaitMatchesOnlyNewOutput(t *testing.T) {
	m := newManager(t, &runner{})
	s := open(t, m, "o")
	// "$ " is already there: a wait for it from the start matches at once...
	res := s.Wait(context.Background(), WaitOptions{From: 0, Pattern: regexp.MustCompile(`\$ $`), Timeout: time.Second})
	if res.Reason != WaitMatch {
		t.Fatalf("%+v", res)
	}
	// ...but from now, it must be a new one.
	from := s.Position()
	start := time.Now()
	res = s.Wait(context.Background(), WaitOptions{From: from, Pattern: regexp.MustCompile(`\$ $`), Timeout: 300 * time.Millisecond})
	if res.Reason != WaitTimeout || time.Since(start) < 250*time.Millisecond {
		t.Fatalf("the old prompt satisfied a wait: %+v", res)
	}
	// From -1 means now.
	res = s.Wait(context.Background(), WaitOptions{From: -1, Pattern: regexp.MustCompile(`\$ $`), Timeout: 200 * time.Millisecond})
	if res.Reason != WaitTimeout {
		t.Fatalf("%+v", res)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		s.Send(context.Background(), []byte("echo hi\r"))
	}()
	res = s.Wait(context.Background(), WaitOptions{From: from, Pattern: regexp.MustCompile(`you said: echo hi\n\$ $`), Timeout: 5 * time.Second})
	if res.Reason != WaitMatch || !strings.HasPrefix(res.Match, "you said: echo hi") {
		t.Fatalf("%+v", res)
	}
}

func TestWaitMatchesAcrossWrites(t *testing.T) {
	r := &runner{shell: func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		for _, part := range []string{"build ", "\x1b[1;32mfin", "ished\x1b[0m ok"} {
			time.Sleep(30 * time.Millisecond)
			io.WriteString(rw, part)
		}
		<-ctx.Done()
		return 0
	}}
	m := newManager(t, r)
	s := open(t, m, "o")
	res := s.Wait(context.Background(), WaitOptions{From: 0, Pattern: regexp.MustCompile(`build finished ok`), Timeout: 5 * time.Second})
	if res.Reason != WaitMatch {
		t.Fatalf("%+v", res)
	}
}

func TestWaitSilenceExitTimeoutAndCancel(t *testing.T) {
	m := newManager(t, &runner{})
	s := open(t, m, "o")
	start := time.Now()
	res := s.Wait(context.Background(), WaitOptions{From: -1, Silence: 150 * time.Millisecond, Timeout: 5 * time.Second})
	if res.Reason != WaitSilence || time.Since(start) < 140*time.Millisecond || time.Since(start) > 2*time.Second {
		t.Fatalf("%+v after %v", res, time.Since(start))
	}
	// Output that keeps coming postpones the silence.
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				s.Send(context.Background(), []byte("x"))
			}
		}
	}()
	res = s.Wait(context.Background(), WaitOptions{From: -1, Silence: 200 * time.Millisecond, Timeout: 500 * time.Millisecond})
	close(stop)
	if res.Reason != WaitTimeout {
		t.Fatalf("%+v", res)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if res := s.Wait(ctx, WaitOptions{From: -1, Timeout: 5 * time.Second}); res.Reason != WaitCancel {
		t.Fatalf("%+v", res)
	}
	go func() { time.Sleep(50 * time.Millisecond); s.Send(context.Background(), []byte("\rexit 3\r")) }()
	if res := s.Wait(context.Background(), WaitOptions{From: -1, Pattern: regexp.MustCompile(`never`), Timeout: 5 * time.Second}); res.Reason != WaitExit {
		t.Fatalf("%+v", res)
	}
	// A session that was closed, not exited.
	s2 := open(t, m, "o")
	go func() { time.Sleep(50 * time.Millisecond); m.Close("o", s2.ID()) }()
	if res := s2.Wait(context.Background(), WaitOptions{From: -1, Timeout: 5 * time.Second}); res.Reason != WaitEnded {
		t.Fatalf("%+v", res)
	}
}

func TestWaitOnScreenNeedsNewOutput(t *testing.T) {
	m := newManager(t, &runner{})
	s := open(t, m, "o")
	// The screen shows "ready" already, but nothing new has been written.
	res := s.Wait(context.Background(), WaitOptions{From: s.Position(), Pattern: regexp.MustCompile(`ready`), OnScreen: true, Timeout: 200 * time.Millisecond})
	if res.Reason != WaitTimeout {
		t.Fatalf("%+v", res)
	}
	// The position is taken before the send starts: taken after, it could be past the answer already (the send runs in its own goroutine), and then nothing
	// new would come.
	from := s.Position()
	go s.Send(context.Background(), []byte("a\r"))
	res = s.Wait(context.Background(), WaitOptions{From: from, Pattern: regexp.MustCompile(`(?m)^you said: a$`), OnScreen: true, Timeout: 5 * time.Second})
	if res.Reason != WaitMatch {
		t.Fatalf("%+v", res)
	}
}

func TestKeysAndText(t *testing.T) {
	m := newManager(t, &runner{})
	s := open(t, m, "o")
	enc := func(names ...string) string {
		t.Helper()
		b, err := s.EncodeKeys(names)
		must(t, err)
		return string(b)
	}
	for in, want := range map[string]string{
		"enter": "\r", "Tab": "\t", "escape": "\x1b", "esc": "\x1b", "backspace": "\x7f", "space": " ",
		"ctrl-c": "\x03", "ctrl-d": "\x04", "ctrl-z": "\x1a", "ctrl-[": "\x1b", "ctrl-space": "\x00", "ctrl-\\": "\x1c",
		"alt-b": "\x1bb", "alt-enter": "\x1b\r", "shift-tab": "\x1b[Z", "up": "\x1b[A", "left": "\x1b[D", "home": "\x1b[H",
		"delete": "\x1b[3~", "pageup": "\x1b[5~", "pagedown": "\x1b[6~", "insert": "\x1b[2~",
		"f1": "\x1bOP", "f4": "\x1bOS", "f5": "\x1b[15~", "f12": "\x1b[24~",
		"ctrl-up": "\x1b[1;5A", "shift-alt-left": "\x1b[1;4D", "ctrl-delete": "\x1b[3;5~", "ctrl-f5": "\x1b[15;5~",
		"a": "a", "A": "a", "shift-a": "A", "ctrl-alt-c": "\x1b\x03", "x": "x", "5": "5", "/": "/",
	} {
		if got := enc(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"", "ctrl-", "frobnicate", "ctrl-enter-x", "f13", "ctrl-1", "ab"} {
		if _, err := s.EncodeKeys([]string{bad}); err == nil || !strings.Contains(err.Error(), "the keys are:") {
			t.Errorf("%q: %v", bad, err)
		}
	}

	// Application cursor keys change the arrows, and only when the program
	// asks for them.
	r := &runner{shell: func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		io.WriteString(rw, "\x1b[?1h\x1b[?2004h")
		<-ctx.Done()
		return 0
	}}
	m2 := newManager(t, r)
	s2 := open(t, m2, "o")
	waitScreen := func() {
		for i := 0; i < 500 && !s2.Screen().AppCursorKeys; i++ {
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitScreen()
	b, _ := s2.EncodeKeys([]string{"up", "home", "ctrl-up", "f1"})
	if string(b) != "\x1bOA\x1bOH\x1b[1;5A\x1bOP" {
		t.Fatalf("%q", b)
	}

	text := func(s *Session, in string, paste bool) (string, bool) {
		b, br := s.EncodeText(in, paste)
		return string(b), br
	}
	if got, br := text(s, "ls\nls\r\n", false); got != "ls\rls\r" || br {
		t.Fatalf("%q %v", got, br)
	}
	if got, br := text(s, "a\nb", true); got != "a\rb" || br {
		t.Fatalf("a paste into a program that didn't ask for it is typed text: %q %v", got, br)
	}
	got, br := text(s2, "a\nb\x1b[201~evil\x03", true)
	if got != "\x1b[200~a\rb[201~evil\x1b[201~" || !br {
		t.Fatalf("a paste must not be able to end itself: %q %v", got, br)
	}
	if got, _ := text(s2, "typed", false); got != "typed" {
		t.Fatalf("%q", got)
	}
}

func TestTerminalQueriesAreAnsweredAndRateLimited(t *testing.T) {
	var mu sync.Mutex
	var got []byte
	r := &runner{shell: func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		go func() {
			buf := make([]byte, 4096)
			for {
				n, err := rw.Read(buf)
				if err != nil {
					return
				}
				mu.Lock()
				got = append(got, buf[:n]...)
				mu.Unlock()
			}
		}()
		io.WriteString(rw, "\x1b[3;7H\x1b[6n")
		time.Sleep(100 * time.Millisecond)
		// A program that asks all the time.
		for i := 0; i < 2000; i++ {
			io.WriteString(rw, "\x1b[6n")
		}
		<-ctx.Done()
		return 0
	}}
	m := newManager(t, r)
	s := open(t, m, "o")
	_ = s
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		ok := strings.Contains(string(got), "\x1b[3;7R")
		mu.Unlock()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the cursor position was not answered")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	n := strings.Count(string(got), "R")
	mu.Unlock()
	if n > 40 {
		t.Fatalf("%d answers to 2000 questions: the rate limit doesn't hold", n)
	}
}

func TestWatchersSeeTheScreenThenLiveOutput(t *testing.T) {
	m := newManager(t, &runner{})
	s := open(t, m, "o")
	w, snap := s.Watch()
	defer w.Close()
	if !strings.Contains(string(snap), "ready") {
		t.Fatalf("%q", snap)
	}
	if s.Info().Watchers != 1 {
		t.Fatalf("%+v", s.Info())
	}
	must(t, s.Send(context.Background(), []byte("x\r")))
	var seen string
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(seen, "you said: x") && time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		ev, err := w.Next(ctx)
		cancel()
		must(t, err)
		if ev.Kind == EventOutput {
			seen += string(ev.Data)
		}
	}
	if !strings.Contains(seen, "you said: x") || strings.Contains(seen, "ready") {
		t.Fatalf("a watcher gets what comes after its snapshot, once: %q", seen)
	}
}

func TestTakeOverBlocksTheClientUntilReleased(t *testing.T) {
	m := newManager(t, &runner{})
	s := open(t, m, "o")
	w, _ := s.Watch()
	w2, _ := s.Watch()
	defer w2.Close()
	if err := w.Write(context.Background(), []byte("x")); err != ErrNotController {
		t.Fatalf("a watcher types only after taking over: %v", err)
	}
	must(t, w.TakeOver())
	if err := s.Send(context.Background(), []byte("x")); err != ErrTakenOver {
		t.Fatalf("%v", err)
	}
	if s.Info().Controller != api.ControllerPerson {
		t.Fatal(s.Info().Controller)
	}
	// The other watcher is told.
	ev, err := w2.Next(context.Background())
	must(t, err)
	if ev.Kind != EventController || ev.Controller != api.ControllerPerson {
		t.Fatalf("%+v", ev)
	}
	if err := w2.Write(context.Background(), []byte("x")); err != ErrNotController {
		t.Fatalf("%v", err)
	}
	pos := s.Position()
	must(t, w.Write(context.Background(), []byte("hello\r")))
	waitText(t, s, pos, `you said: hello`)
	must(t, w.Resize(90, 20))
	if i := s.Info(); i.Cols != 90 || i.Rows != 20 {
		t.Fatalf("%+v", i)
	}
	if err := w2.Resize(50, 10); err != ErrNotController {
		t.Fatalf("%v", err)
	}
	// A watcher that goes away gives the keyboard back.
	w.Close()
	if s.Info().Controller != api.ControllerClient {
		t.Fatal("the keyboard was not given back")
	}
	must(t, s.Send(context.Background(), []byte("y")))
	// A second take-over steals from the first.
	must(t, w2.TakeOver())
	w3, _ := s.Watch()
	must(t, w3.TakeOver())
	if err := w2.Write(context.Background(), []byte("x")); err != ErrNotController {
		t.Fatalf("%v", err)
	}
	w3.Release()
	w3.Close()
	if s.Info().Controller != api.ControllerClient {
		t.Fatal("not released")
	}
	// The end of the session gives it back too.
	must(t, w2.TakeOver())
	m.Close("o", s.ID())
	<-s.Done()
	if s.Info().Controller != api.ControllerClient {
		t.Fatal("an ended session is still taken over")
	}
}

func TestSlowWatcherIsToldWhatItMissed(t *testing.T) {
	r := &runner{shell: func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		for i := 0; i < 200; i++ {
			io.WriteString(rw, strings.Repeat("y", 99)+"\n")
		}
		io.WriteString(rw, "END\n")
		<-ctx.Done()
		return 0
	}}
	m := newManager(t, r, func(o *Options) { o.RingSize = 1000 })
	s, err := m.Open(context.Background(), OpenRequest{Owner: "o", Env: "shop", Machine: "web"})
	must(t, err)
	deadline := time.Now().Add(5 * time.Second)
	for s.Position() < 20004 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	w, _ := s.Watch() // joins at the end: the next bytes are what it sees
	_ = w
	// Make a watcher that was behind: it needs a position in the past.
	w2, _ := s.Watch()
	w2.pos = 0
	ev, err := w2.Next(context.Background())
	must(t, err)
	if ev.Kind != EventOutput || ev.Lost < 18000 || len(ev.Data) < 1000 {
		t.Fatalf("lost %d, %d bytes", ev.Lost, len(ev.Data))
	}
}

func TestWatcherLearnsHowTheSessionEnded(t *testing.T) {
	m := newManager(t, &runner{})
	s := open(t, m, "o")
	w, _ := s.Watch()
	must(t, s.Send(context.Background(), []byte("exit 4\r")))
	for {
		ev, err := w.Next(context.Background())
		must(t, err)
		if ev.Kind == EventEnd {
			if ev.ExitCode == nil || *ev.ExitCode != 4 {
				t.Fatalf("%+v", ev)
			}
			break
		}
	}
	if _, err := w.Next(context.Background()); err != io.EOF {
		t.Fatalf("%v", err)
	}
	// Watching an ended session replays its last screen and then ends.
	w2, snap := s.Watch()
	if !strings.Contains(string(snap), "logout") {
		t.Fatalf("%q", snap)
	}
	for {
		ev, err := w2.Next(context.Background())
		must(t, err)
		if ev.Kind == EventEnd {
			break
		}
	}
}

func TestInputToAShellThatDoesNotReadIsRefused(t *testing.T) {
	r := &runner{shell: func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		io.WriteString(rw, "deaf\n")
		<-ctx.Done() // never reads
		return 0
	}}
	m := newManager(t, r, func(o *Options) { o.InputTimeout = 100 * time.Millisecond })
	s := open(t, m, "o")
	big := bytes.Repeat([]byte("a"), 4096*300)
	start := time.Now()
	if err := s.Send(context.Background(), big); err != ErrBusy {
		t.Fatalf("%v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("it blocked")
	}
	// A cancelled request stops waiting.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Send(ctx, big); err == nil {
		t.Fatal("a cancelled send went on")
	}
}

func TestFailureToStartIsAnError(t *testing.T) {
	m := newManager(t, &failing{})
	_, err := m.Open(context.Background(), OpenRequest{Owner: "o", Env: "shop", Machine: "web"})
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindUnavailable || !strings.Contains(ee.Message, "no shell") {
		t.Fatalf("%v", err)
	}
	if len(m.ListAll()) != 0 {
		t.Fatal("a failed open left a session")
	}
}

type failing struct{ runner }

func (f *failing) Terminal(ctx context.Context, env, machine string, size api.TerminalSize, stream io.ReadWriter, resize <-chan api.TerminalSize) (int, error) {
	return 0, errors.New("no shell here")
}

func TestPanickingTerminalEndsOnlyItsSession(t *testing.T) {
	r := &runner{shell: func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		io.WriteString(rw, "x")
		panic("boom")
	}}
	m := newManager(t, r)
	s := open(t, m, "o")
	<-s.Done()
	if i := s.Info(); i.State != api.TerminalEnded || !strings.Contains(i.Reason, "failed") {
		t.Fatalf("%+v", i)
	}
}

func TestHostileOutputKeepsTheSessionAlive(t *testing.T) {
	r := &runner{shell: func(ctx context.Context, rw io.ReadWriter, _ <-chan api.TerminalSize) int {
		junk := bytes.Repeat([]byte("\x1b[999999999;999999999H\x1b[99999L\x1b]0;"+strings.Repeat("t", 2000)+"\x07\xff\xfe日\x1b[?1049h\x1b[2J\x1bPx"), 2000)
		rw.Write(junk)
		io.WriteString(rw, "\x18ok\r\n")
		<-ctx.Done()
		return 0
	}}
	m := newManager(t, r)
	s := open(t, m, "o")
	waitText(t, s, 0, `ok`)
	if v := s.Screen(); !v.Available || len(v.Title) > 256 {
		t.Fatalf("%+v", v)
	}
	if !s.Running() {
		t.Fatal("the session ended")
	}
}

func TestListIsOrderedAndComplete(t *testing.T) {
	m := newManager(t, &runner{})
	a := open(t, m, "o")
	b := open(t, m, "o")
	l := m.List("o")
	if len(l) != 2 || l[0].ID != a.ID() || l[1].ID != b.ID() {
		t.Fatalf("%+v", l)
	}
	if m.Count() != 2 || len(m.ListAll()) != 2 {
		t.Fatal("count")
	}
	if _, err := m.GetAny(b.ID()); err != nil {
		t.Fatal(err)
	}
	must(t, m.CloseAny(b.ID()))
	<-b.Done()
	if m.Count() != 1 || b.Info().Reason != "closed by a person" {
		t.Fatalf("%d %+v", m.Count(), b.Info())
	}
}

// hooked runs f when Open looks the machine up, which is after the caller was
// authenticated and before the session is registered.
type hooked struct {
	runner
	f func()
}

func (h *hooked) GetMachine(ctx context.Context, env, machine string) (api.Machine, error) {
	h.f()
	return h.runner.GetMachine(ctx, env, machine)
}

func TestARevokeDuringOpenLeavesNoSession(t *testing.T) {
	var revoked atomic.Bool
	var m *Manager
	r := &hooked{f: func() {
		// The revoke, as the daemon does it: the owner is gone, then its
		// sessions are closed. There are none yet, so this finds nothing.
		revoked.Store(true)
		m.CloseOwner("token:a", "its token was revoked")
	}}
	m = newManager(t, r, func(o *Options) { o.OwnerValid = func(owner string) bool { return !revoked.Load() } })
	_, err := m.Open(context.Background(), OpenRequest{Owner: "token:a", Client: "test", Env: "shop", Machine: "web"})
	if !errors.Is(err, ErrOwnerGone) {
		t.Fatalf("%v", err)
	}
	if n := m.Count(); n != 0 {
		t.Fatalf("%d sessions after a revoke", n)
	}
	if got := m.List("token:a"); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestAnOwnerWhoseTokenExpiresLosesItsSessions(t *testing.T) {
	var expired atomic.Bool
	m := newManager(t, &runner{}, func(o *Options) {
		o.OwnerValid = func(owner string) bool { return owner != "token:a" || !expired.Load() }
	})
	a, b := open(t, m, "token:a"), open(t, m, "token:b")
	expired.Store(true)
	select {
	case <-a.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("a session outlived its token")
	}
	if i := a.Info(); i.State != api.TerminalEnded || !strings.Contains(i.Reason, "expired") {
		t.Fatalf("%+v", i)
	}
	if !b.Running() {
		t.Fatal("somebody else's session ended")
	}
}
