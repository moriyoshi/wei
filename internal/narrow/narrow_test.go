package narrow_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/narrow"
)

type fakeEngine struct {
	id       string // the machine's identity; "i1" when empty
	idErr    error  // MachineID fails with this
	idOnce   bool   // MachineID answers once and then fails with idErr (a machine that goes away between two reads)
	idReads  int
	state    api.MachineState
	listens  map[int]bool
	lastLink *agentapi.LinkConfig
	unlinked int
}

func (f *fakeEngine) GetMachine(_ context.Context, env, m string) (api.Machine, error) {
	if m != "web" {
		return api.Machine{}, engine.NotFound("no machine %q", m)
	}
	return api.Machine{Name: api.Name(m), State: f.state}, nil
}
func (f *fakeEngine) MachineID(context.Context, string, string) (string, error) {
	f.idReads++
	if f.idErr != nil && !(f.idOnce && f.idReads == 1) {
		return "", f.idErr
	}
	if f.id == "" {
		return "i1", nil
	}
	return f.id, nil
}
func (f *fakeEngine) GuestUser(context.Context, string, string) (string, error) { return "dev", nil }
func (f *fakeEngine) Terminal(ctx context.Context, _, _ string, _ api.TerminalSize, s io.ReadWriter, _ <-chan api.TerminalSize) (int, error) {
	io.WriteString(s, "prompt$ ")
	buf := make([]byte, 16)
	n, _ := s.Read(buf)
	io.WriteString(s, strings.ToUpper(string(buf[:n])))
	return 7, nil
}
func (f *fakeEngine) Exec(_ context.Context, _, _ string, r engine.ExecRequest, s engine.ExecStreams) (int, error) {
	io.WriteString(s.Stdout, "out:"+r.Command)
	io.WriteString(s.Stderr, "err")
	b, _ := io.ReadAll(s.Stdin)
	io.WriteString(s.Stdout, " in:"+string(b))
	return 3, nil
}
func (f *fakeEngine) DialPort(_ context.Context, _, _ string, port int) (net.Conn, error) {
	if !f.listens[port] {
		return nil, engine.ErrPortRefused
	}
	// A real loopback connection, which can be half-closed as a machine's can (a pipe cannot,
	// and the echo of a half-closed pipe was lost now and then under the race detector).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	go func() {
		defer ln.Close()
		c, err := ln.Accept()
		if err != nil {
			return
		}
		io.Copy(c, c)
		c.Close()
	}()
	return net.Dial("tcp", ln.Addr().String())
}

func (f *fakeEngine) OpenLink(_ context.Context, _, _ string, cfg agentapi.LinkConfig) (net.Conn, error) {
	f.lastLink = &cfg
	a, b := net.Pipe()
	go func() { io.Copy(b, b); b.Close() }()
	return a, nil
}
func (f *fakeEngine) RemoveLink(context.Context, string, string) error { f.unlinked++; return nil }

func setup(t *testing.T, rules ...narrow.Rule) (*narrow.Client, *fakeEngine) {
	t.Helper()
	fe := &fakeEngine{state: api.StateRunning, listens: map[int]bool{8080: true}}
	h := narrow.New(narrow.Options{Engine: fe, Policy: func() (narrow.Policy, error) { return narrow.Policy{Machines: rules}, nil }})
	sock := filepath.Join(t.TempDir(), "n.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return narrow.NewClient(sock), fe
}

func setupWithOptions(t *testing.T, o narrow.Options, rules ...narrow.Rule) (*narrow.Client, *fakeEngine) {
	t.Helper()
	fe := &fakeEngine{state: api.StateRunning, listens: map[int]bool{8080: true}}
	o.Engine = fe
	o.Policy = func() (narrow.Policy, error) { return narrow.Policy{Machines: rules}, nil }
	h := narrow.New(o)
	sock := filepath.Join(t.TempDir(), "n.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return narrow.NewClient(sock), fe
}

var web = narrow.Rule{Env: "shop", Machine: "web", Instance: "i1", Ports: []int{8080, 9999}, SSH: true}

func refusedWith(t *testing.T, err error, status int, field string) {
	t.Helper()
	var re *narrow.RefusedError
	if !errors.As(err, &re) || re.Status != status || re.Field != field {
		t.Fatalf("err = %#v, want status %d field %q", err, status, field)
	}
}

func TestListShowsOnlyEnabledMachines(t *testing.T) {
	c, _ := setup(t, web)
	l, err := c.List(context.Background())
	if err != nil || len(l) != 1 || l[0].Node != "web-shop" || l[0].User != "dev" || l[0].State != "running" {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestSessionRefusalsNameTheField(t *testing.T) {
	c, _ := setup(t, web)
	ctx := context.Background()
	_, err := c.OpenSession(ctx, "shop", "db", narrow.SessionRequest{Cmd: "id"})
	refusedWith(t, err, http.StatusForbidden, "machine") // not enabled: same answer as a machine that doesn't exist
	_, err = c.OpenSession(ctx, "shop", "web", narrow.SessionRequest{User: "root", Cmd: "id"})
	refusedWith(t, err, http.StatusForbidden, "user")
	_, err = c.OpenSession(ctx, "shop", "web", narrow.SessionRequest{PTY: true, Cmd: "id"})
	refusedWith(t, err, http.StatusBadRequest, "cmd")
}

func TestPolicyUserNotYetSupportedIsRefusedNotIgnored(t *testing.T) {
	r := web
	r.Users = []string{"dev", "root"}
	c, _ := setup(t, r)
	_, err := c.OpenSession(context.Background(), "shop", "web", narrow.SessionRequest{User: "root", Cmd: "id"})
	refusedWith(t, err, http.StatusNotImplemented, "users")
}

func TestCommandSessionKeepsStreamsApart(t *testing.T) {
	c, _ := setup(t, web)
	s, err := c.OpenSession(context.Background(), "shop", "web", narrow.SessionRequest{User: "dev", Cmd: "ls"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Stdin([]byte("hello"))
	s.CloseStdin()
	var out, errb strings.Builder
	code := -1
	for {
		typ, p, err := s.Recv()
		if err != nil {
			break
		}
		switch typ {
		case narrow.FrameStdout:
			out.Write(p)
		case narrow.FrameStderr:
			errb.Write(p)
		case narrow.FrameExit:
			code = narrow.ExitCode(p)
		}
	}
	if out.String() != "out:ls in:hello" || errb.String() != "err" || code != 3 {
		t.Fatalf("out=%q err=%q code=%d", out.String(), errb.String(), code)
	}
}

func TestTerminalSession(t *testing.T) {
	c, _ := setup(t, web)
	s, err := c.OpenSession(context.Background(), "shop", "web", narrow.SessionRequest{User: "dev", PTY: true, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Stdin([]byte("abc"))
	var out strings.Builder
	code := -1
	for {
		typ, p, err := s.Recv()
		if err != nil {
			break
		}
		if typ == narrow.FrameStdout {
			out.Write(p)
		}
		if typ == narrow.FrameExit {
			code = narrow.ExitCode(p)
		}
	}
	if out.String() != "prompt$ ABC" || code != 7 {
		t.Fatalf("out=%q code=%d", out.String(), code)
	}
}

func TestConnectRefusals(t *testing.T) {
	c, _ := setup(t, web)
	ctx := context.Background()
	_, err := c.Connect(ctx, "shop", "web", 22) // not enabled
	refusedWith(t, err, http.StatusForbidden, "port")
	_, err = c.Connect(ctx, "shop", "web", 9999) // enabled, nothing listens
	refusedWith(t, err, http.StatusBadGateway, "port")
	_, err = c.Connect(ctx, "shop", "db", 8080) // machine not enabled
	refusedWith(t, err, http.StatusForbidden, "machine")
}

func TestConnectCarriesBytesAndHalfClose(t *testing.T) {
	c, _ := setup(t, web)
	conn, err := c.Connect(context.Background(), "shop", "web", 8080)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte("ping"))
	conn.(interface{ CloseWrite() error }).CloseWrite()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(conn)
	if err != nil || string(b) != "ping" {
		t.Fatalf("%q %v", b, err)
	}
}

func TestStoppedMachineIsAMessage(t *testing.T) {
	c, fe := setup(t, web)
	fe.state = api.StatePoweroff
	l, _ := c.List(context.Background())
	if l[0].State != string(api.StatePoweroff) || l[0].User != "" {
		t.Fatalf("%+v", l)
	}
}

var linked = narrow.Rule{Env: "shop", Machine: "web", Instance: "i1", Link: &narrow.LinkRule{DNS: true}}

func TestLinkNeedsARuleAndTheNetworksAddresses(t *testing.T) {
	c, _ := setup(t, web, linked)
	ctx := context.Background()
	// A machine whose rule has no link is refused, naming the field.
	_, err := c.OpenLink(ctx, "shop", "web", narrow.LinkRequest{Addrs: []string{"100.64.0.5"}})
	if err != nil { // web and linked are the same machine: the later rule wins nothing; the first has no link
		refusedWith(t, err, http.StatusForbidden, "link")
	}
	c, fe := setup(t, linked)
	for _, bad := range []string{"10.0.0.5", "127.0.0.1", "169.254.1.1", "not an address", "100.100.100.100"[:0]} {
		_, err = c.OpenLink(ctx, "shop", "web", narrow.LinkRequest{Addrs: []string{bad}})
		refusedWith(t, err, http.StatusBadRequest, "addrs")
	}
	if fe.lastLink != nil {
		t.Fatalf("the daemon passed on a bad configuration: %+v", fe.lastLink)
	}
	conn, err := c.OpenLink(ctx, "shop", "web", narrow.LinkRequest{Addrs: []string{"100.64.0.5", "fd7a:115c:a1e0::5"}, DNSDomains: []string{"~tail.ts.net"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if fe.lastLink == nil || len(fe.lastLink.Addrs) != 2 || fe.lastLink.DNS == nil || fe.lastLink.DNS.Server != "100.100.100.100" {
		t.Fatalf("config = %+v", fe.lastLink)
	}
	// The bytes of the stream go both ways.
	conn.Write([]byte("ping"))
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("%q %v", buf, err)
	}
}

func TestLinkNamesAreOnlyPassedWhenTheRuleAllowsThem(t *testing.T) {
	c, fe := setup(t, narrow.Rule{Env: "shop", Machine: "web", Instance: "i1", Link: &narrow.LinkRule{}})
	conn, err := c.OpenLink(context.Background(), "shop", "web", narrow.LinkRequest{Addrs: []string{"100.64.0.5"}, DNSDomains: []string{"~tail.ts.net"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if fe.lastLink.DNS != nil {
		t.Fatalf("names were passed on although the rule has none: %+v", fe.lastLink.DNS)
	}
}

func TestUnlinkWorksForAnyMachineAndSaysNothingAboutIt(t *testing.T) {
	c, fe := setup(t)
	if err := c.RemoveLink(context.Background(), "shop", "nothing-like-it"); err != nil {
		t.Fatal(err)
	}
	if fe.unlinked != 1 {
		t.Fatal("not removed")
	}
}

// A rule enables the machine that the person enabled, not whatever has the name
// later: a machine made again under the same name (from another box, by another
// project) is not enabled until a person enables it, and nothing of it is told.
func TestAMachineMadeAgainIsNotEnabled(t *testing.T) {
	c, fe := setup(t, web, narrow.Rule{Env: "shop", Machine: "db", Ports: []int{5432}})
	ctx := context.Background()
	fe.id = "i2" // destroyed, made again: another identity
	l, err := c.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range l {
		if m.Machine == "web" && (m.State != "replaced" || len(m.Ports) != 0 || m.Link != nil) {
			t.Fatalf("a replaced machine is listed with its rule: %+v", m)
		}
	}
	_, err = c.Connect(ctx, "shop", "web", 8080)
	refusedWith(t, err, http.StatusForbidden, "machine")
	_, err = c.OpenLink(ctx, "shop", "web", narrow.LinkRequest{Addrs: []string{"100.64.0.5"}})
	refusedWith(t, err, http.StatusForbidden, "machine")
	// The person enables it again: the rule names the new identity.
	again := web
	again.Instance = "i2"
	c, _ = setupWith(t, "i2", again)
	if _, err := c.Connect(ctx, "shop", "web", 8080); err != nil {
		t.Fatalf("the machine enabled again is refused: %v", err)
	}
}

func TestARuleWithoutAnInstanceEnablesNothing(t *testing.T) {
	r := web
	r.Instance = ""
	c, _ := setup(t, r)
	l, _ := c.List(context.Background())
	if len(l) != 1 || l[0].State != "unbound" || len(l[0].Ports) != 0 {
		t.Fatalf("%+v", l)
	}
	_, err := c.Connect(context.Background(), "shop", "web", 8080)
	refusedWith(t, err, http.StatusForbidden, "machine")
}

func TestFollowRecreateIsTheWeakerRuleThePersonAskedFor(t *testing.T) {
	r := web
	r.Instance, r.FollowRecreate = "", true
	c, _ := setupWith(t, "whatever", r)
	if _, err := c.Connect(context.Background(), "shop", "web", 8080); err != nil {
		t.Fatalf("a rule that follows a re-creation refuses the machine: %v", err)
	}
}

func setupWith(t *testing.T, id string, rules ...narrow.Rule) (*narrow.Client, *fakeEngine) {
	t.Helper()
	c, fe := setup(t, rules...)
	fe.id = id
	return c, fe
}

// A machine whose identity can't be told (it is not there, or being made again)
// is not enabled: it fails closed, never open.
func TestAMachineThatCantBeIdentifiedIsNotEnabled(t *testing.T) {
	c, fe := setup(t, web)
	fe.idErr = errors.New("not there yet")
	l, _ := c.List(context.Background())
	if len(l) != 1 || l[0].State != "unidentified" || len(l[0].Ports) != 0 {
		t.Fatalf("%+v", l)
	}
	_, err := c.Connect(context.Background(), "shop", "web", 8080)
	refusedWith(t, err, http.StatusForbidden, "machine")
}

// A daemon that can't tell yet (it has just started, or Incus is away) must not say "no such machine": the
// program would take every device away and log it out. The whole list is refused with 503, and the program
// keeps what it has.
func TestAListThatCantBeToldYetIsUnavailableNotEmpty(t *testing.T) {
	for _, rule := range []narrow.Rule{web, {Env: "shop", Machine: "web", FollowRecreate: true}} {
		c, fe := setup(t, rule)
		fe.idErr = engine.Unavailable("Incus is not available: not connected yet")
		_, err := c.List(context.Background())
		refusedWith(t, err, http.StatusServiceUnavailable, "")
	}
}

// The list reads a machine's identity once: a machine that goes away between two reads (a snapshot restore on a real Incus)
// is judged by the one read, and is not listed as gone because the second read failed.
func TestTheListReadsAnIdentityOnce(t *testing.T) {
	c, fe := setup(t, web)
	fe.idErr, fe.idOnce = engine.NotFound("no machine named web"), true
	ms, err := c.List(context.Background())
	if err != nil || len(ms) != 1 {
		t.Fatalf("%v %+v", err, ms)
	}
	if ms[0].State == "unidentified" || ms[0].State == "replaced" {
		t.Fatalf("listed as %q because of a read the list did not need: %+v (reads %d)", ms[0].State, ms[0], fe.idReads)
	}
}

// Reading a machine afresh can find its instance gone for a moment while an operation changes it (a snapshot restore on a real Incus): the
// machine is "not created" by that read, though its identity was told a moment before. The list is then refused with 503, not listed
// as gone, or the program would log the device out and make another with another address.
func TestAMachineThatIsGoneForAMomentUnderAnOperationIsNotListedAsGone(t *testing.T) {
	c, fe := setup(t, web)
	fe.state = api.StateNotCreated
	fe.idErr, fe.idOnce = engine.Unavailable("machine %q is being changed by operation x", "web"), true
	_, err := c.List(context.Background())
	refusedWith(t, err, http.StatusServiceUnavailable, "")
}
