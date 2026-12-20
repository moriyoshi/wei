//go:build linux

package guest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/obi"
)

var obiGoodProbe = obi.Probe{OS: "linux", Release: "6.1.0-18-amd64", Machine: "x86_64", HasBTF: true, Root: true}

// obiTimers shortens the supervisor's waits for a test and puts them back.
func obiTimers(t *testing.T, backMin, backMax, reset, running, grace time.Duration) {
	t.Helper()
	a, b, c, d, e := obiBackoffMin, obiBackoffMax, obiResetAfter, obiRunningAfter, obiKillGrace
	obiBackoffMin, obiBackoffMax, obiResetAfter, obiRunningAfter, obiKillGrace = backMin, backMax, reset, running, grace
	t.Cleanup(func() { obiBackoffMin, obiBackoffMax, obiResetAfter, obiRunningAfter, obiKillGrace = a, b, c, d, e })
}

type obiHarness struct {
	t    *testing.T
	sess *mux.Session
	dir  string // where the agent keeps the program
	rec  string // where the fake program writes what it saw
	done chan struct{}
	stop func() // the agent ends (the session closes)
}

// newOBIHarness runs the agent's mux in memory with an OBI that has its own folder and a machine that is whatever the probe says.
func newOBIHarness(t *testing.T, probe obi.Probe) *obiHarness {
	t.Helper()
	return newOBIHarnessIn(t, probe, func(root string) string { return filepath.Join(root, "state", "obi") })
}

// newOBIHarnessIn is newOBIHarness with the folder of the program chosen by the test.
func newOBIHarnessIn(t *testing.T, probe obi.Probe, folder func(root string) string) *obiHarness {
	t.Helper()
	root := t.TempDir()
	h := &obiHarness{t: t, dir: folder(root), rec: filepath.Join(root, "rec"), done: make(chan struct{})}
	if err := os.MkdirAll(h.rec, 0o755); err != nil {
		t.Fatal(err)
	}
	guestIn, hostIn := io.Pipe()
	guestOut, hostOut := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		RunMux(ctx, guestIn, nopWriteCloser{hostOut}, MuxOptions{Version: "t",
			OBI:  OBIOptions{Dir: h.dir, Probe: func() obi.Probe { return probe }},
			Dial: func() (net.Conn, error) { return nil, errors.New("no agent in this test") }})
		hostOut.Close()
		close(h.done)
	}()
	sess, err := mux.Client(guestOut, hostIn, closerOf(hostIn), mux.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if !api.HasCapability(sess.Peer.Features, api.CapOBI) {
		t.Fatalf("the agent does not offer OBI: %v", sess.Peer.Features)
	}
	h.sess = sess
	var once bool
	h.stop = func() {
		if once {
			return
		}
		once = true
		sess.Close()
		cancel()
		<-h.done
	}
	t.Cleanup(h.stop)
	return h
}

// program makes a fake OBI of a shell script, padded to the size the agent accepts, and says where it lands.
func (h *obiHarness) program(body string) (prog []byte, sum string) {
	h.t.Helper()
	b := []byte("#!/bin/sh\n" + body + "\n")
	pad := []byte("#" + strings.Repeat("x", 78) + "\n")
	for len(b) < obi.MinSize+4096 {
		b = append(b, pad...)
	}
	s := sha256.Sum256(b)
	return b, hex.EncodeToString(s[:])
}

func (h *obiHarness) open(open api.OBIOpen) *mux.Stream {
	h.t.Helper()
	st, err := h.sess.Open(context.Background(), api.MuxTargetOBI)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := api.WriteOBILine(st, open); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { st.Close() })
	return st
}

func goodOpen(prog []byte, sum string) api.OBIOpen {
	return api.OBIOpen{V: api.OBIProto, Version: "1.0.1", SHA256: sum, Size: int64(len(prog)), Arch: "amd64"}
}

func obiReply(t *testing.T, st *mux.Stream) api.OBIReply {
	t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(15 * time.Second))
	var rep api.OBIReply
	if err := api.ReadOBILine(st, &rep); err != nil {
		t.Fatalf("reading a reply: %v", err)
	}
	return rep
}

func obiState(t *testing.T, st *mux.Stream) api.OBIState {
	t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(15 * time.Second))
	var s api.OBIState
	if err := api.ReadOBILine(st, &s); err != nil {
		t.Fatalf("reading a state: %v", err)
	}
	return s
}

// ended reads until the agent ends the stream.
func ended(t *testing.T, st *mux.Stream) {
	t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(15 * time.Second))
	if b, err := io.ReadAll(st); err != nil || len(b) != 0 {
		t.Fatalf("the stream should have ended: %q %v", b, err)
	}
}

// recordBody is a fake OBI: it writes its arguments, environment and pid under rec, then does tail.
func (h *obiHarness) recordBody(tail string) string {
	envBin, err := exec.LookPath("env")
	if err != nil {
		h.t.Skip("no env")
	}
	if _, err := exec.LookPath("sleep"); err != nil {
		h.t.Skip("no sleep")
	}
	return "printf '%s\\n' \"$0\" \"$@\" > " + h.rec + "/args\n" +
		envBin + " > " + h.rec + "/env\n" +
		"echo $$ >> " + h.rec + "/pids\n" + tail
}

func sleepBin(t *testing.T) string {
	p, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	return p
}

func (h *obiHarness) read(name string) string {
	b, _ := os.ReadFile(filepath.Join(h.rec, name))
	return string(b)
}

func (h *obiHarness) waitFile(name string) string {
	h.t.Helper()
	var s string
	waitUntil(h.t, func() bool { s = h.read(name); return strings.HasSuffix(s, "\n") }, "the fake program to write "+name)
	return s
}

func (h *obiHarness) pids() []int {
	var out []int
	for _, f := range strings.Fields(h.waitFile("pids")) {
		if n, err := strconv.Atoi(f); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// gone says whether a process no longer runs (a zombie that nobody reaped yet is not running either).
func gone(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	return i >= 0 && i+2 < len(s) && s[i+2] == 'Z'
}

func waitGone(t *testing.T, what string, pid int) {
	t.Helper()
	waitUntil(t, func() bool { return gone(pid) }, what+" to be gone")
}

func (h *obiHarness) entries() []string {
	ents, _ := os.ReadDir(h.dir)
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func TestOBIUnsupportedMachinesAreToldWhy(t *testing.T) {
	prog := make([]byte, obi.MinSize)
	sum := sha256.Sum256(prog)
	for name, c := range map[string]struct {
		probe obi.Probe
		arch  string
		want  string
	}{
		"old kernel":    {obi.Probe{OS: "linux", Release: "5.4.0-100-generic", Machine: "x86_64", HasBTF: true, Root: true}, "amd64", "5.4; OBI needs 5.8 or newer"},
		"no BTF":        {obi.Probe{OS: "linux", Release: "6.1.0", Machine: "x86_64", HasBTF: false, Root: true}, "amd64", "no BTF"},
		"wrong arch":    {obi.Probe{OS: "linux", Release: "6.1.0", Machine: "aarch64", HasBTF: true, Root: true}, "amd64", "aarch64 and this install's OBI is for amd64"},
		"not root":      {obi.Probe{OS: "linux", Release: "6.1.0", Machine: "x86_64", HasBTF: true, Root: false}, "amd64", "as root"},
		"a Windows one": {obi.Probe{OS: "windows", Release: "10.0", Machine: "x86_64", HasBTF: false, Root: true}, "amd64", "Linux only"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newOBIHarness(t, c.probe)
			st := h.open(api.OBIOpen{V: api.OBIProto, Version: "1.0.1", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(prog)), Arch: c.arch})
			rep := obiReply(t, st)
			if rep.State != api.OBIUnsupported || !strings.Contains(rep.Reason, c.want) {
				t.Fatalf("%+v, want unsupported with %q", rep, c.want)
			}
			ended(t, st)
			if _, err := os.Stat(h.dir); err == nil {
				t.Errorf("an unsupported machine got a folder for OBI: %v", h.entries())
			}
		})
	}
}

func TestOBIRefusesABadRequestNamingTheField(t *testing.T) {
	good := api.OBIOpen{V: api.OBIProto, Version: "1.0.1", SHA256: strings.Repeat("a", 64), Size: obi.MinSize, Arch: "amd64"}
	for name, c := range map[string]struct {
		mod  func(*api.OBIOpen)
		want string
	}{
		"a short sha":          {func(o *api.OBIOpen) { o.SHA256 = "abc" }, "sha256"},
		"an upper case sha":    {func(o *api.OBIOpen) { o.SHA256 = strings.Repeat("A", 64) }, "sha256"},
		"a sha that is a path": {func(o *api.OBIOpen) { o.SHA256 = "../../" + strings.Repeat("a", 58) }, "sha256"},
		"too big":              {func(o *api.OBIOpen) { o.Size = obi.MaxSize + 1 }, "size"},
		"too small":            {func(o *api.OBIOpen) { o.Size = 10 }, "size"},
		"a negative size":      {func(o *api.OBIOpen) { o.Size = -5 }, "size"},
		"another protocol":     {func(o *api.OBIOpen) { o.V = 2 }, "v:"},
		"no protocol":          {func(o *api.OBIOpen) { o.V = 0 }, "v:"},
		"an arch of nobody":    {func(o *api.OBIOpen) { o.Arch = "x86" }, "arch"},
		"a long version":       {func(o *api.OBIOpen) { o.Version = strings.Repeat("1", 40) }, "version"},
		"a version with a tab": {func(o *api.OBIOpen) { o.Version = "1.0\t1" }, "version"},
		"no version":           {func(o *api.OBIOpen) { o.Version = "" }, "version"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newOBIHarness(t, obiGoodProbe)
			o := good
			c.mod(&o)
			st := h.open(o)
			rep := obiReply(t, st)
			if rep.State != api.OBIFailing || !strings.Contains(rep.Reason, c.want) {
				t.Fatalf("%+v, want failing naming %q", rep, c.want)
			}
			ended(t, st)
			if _, err := os.Stat(h.dir); err == nil {
				t.Errorf("a bad request made a folder: %v", h.entries())
			}
		})
	}
}

func TestOBIAcceptsTheProgramAndRunsItWithOnlyOurEnvironment(t *testing.T) {
	obiTimers(t, 50*time.Millisecond, time.Second, time.Minute, 100*time.Millisecond, time.Second)
	t.Setenv("WEI_OBI_TEST_SENTINEL", "inherited")
	h := newOBIHarness(t, obiGoodProbe)
	prog, sum := h.program(h.recordBody("exec " + sleepBin(t) + " 300"))
	// an older program and a leftover from a crash are removed when the new one is in place
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"obi-" + strings.Repeat("0", 64), "obi-tmp-123456"} {
		if err := os.WriteFile(filepath.Join(h.dir, n), []byte("old"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	st := h.open(goodOpen(prog, sum))
	if rep := obiReply(t, st); rep.State != api.OBINeed {
		t.Fatalf("%+v", rep)
	}
	if _, err := st.Write(prog); err != nil {
		t.Fatal(err)
	}
	if rep := obiReply(t, st); rep.State != api.OBIReady {
		t.Fatalf("%+v", rep)
	}
	if s := obiState(t, st); s.State != api.OBIStarting || s.Restarts != 0 {
		t.Fatalf("%+v", s)
	}
	if s := obiState(t, st); s.State != api.OBIRunning || s.Restarts != 0 || s.Reason != "" {
		t.Fatalf("%+v", s)
	}
	path := filepath.Join(h.dir, "obi-"+sum)
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o700 || fi.Size() != int64(len(prog)) {
		t.Fatalf("the program: %v %v", fi, err)
	}
	if got := h.entries(); !slices.Equal(got, []string{"obi-" + sum, "obi.pid", "obi.yml"}) { // obi.pid: the record of the process that runs
		t.Errorf("the folder holds %v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(h.dir, "obi.yml")); string(b) != obi.ConfigYAML() {
		t.Errorf("the configuration: %q", b)
	}
	if fi, _ := os.Stat(h.dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("the folder is %v", fi.Mode())
	}

	args := strings.Fields(h.waitFile("args"))
	cfg := filepath.Join(h.dir, "obi.yml")
	if !slices.Equal(args, []string{path, "-config", cfg}) {
		t.Errorf("arguments: %q", args)
	}
	env := strings.Split(strings.TrimSpace(h.waitFile("env")), "\n")
	want := obi.Env(obi.Settings{Endpoint: "http://127.0.0.1:4318", ConfigPath: cfg})
	for _, w := range want {
		if !slices.Contains(env, w) {
			t.Errorf("the environment lacks %q", w)
		}
	}
	for _, e := range env {
		k, _, _ := strings.Cut(e, "=")
		if !slices.Contains(want, e) && !slices.Contains([]string{"PWD", "OLDPWD", "SHLVL", "_"}, k) {
			t.Errorf("the environment has %q, which obi.Env does not give", e)
		}
	}
	// and then the host closes the stream: the process is gone
	pids := h.pids()
	if len(pids) != 1 {
		t.Fatalf("pids %v", pids)
	}
	st.Close()
	waitGone(t, "OBI", pids[0])
}

func TestOBIKeepsTheProgramAndAsksForNothingTheSecondTime(t *testing.T) {
	obiTimers(t, 50*time.Millisecond, time.Second, time.Minute, 50*time.Millisecond, time.Second)
	h := newOBIHarness(t, obiGoodProbe)
	prog, sum := h.program(h.recordBody("exec " + sleepBin(t) + " 300"))
	open := goodOpen(prog, sum)
	st := h.open(open)
	if rep := obiReply(t, st); rep.State != api.OBINeed {
		t.Fatalf("%+v", rep)
	}
	st.Write(prog)
	if rep := obiReply(t, st); rep.State != api.OBIReady {
		t.Fatalf("%+v", rep)
	}
	obiState(t, st) // starting
	st.Close()
	waitUntil(t, func() bool { return obiStreams.Load() == 0 }, "OBI to stop")

	st = h.open(open)
	if rep := obiReply(t, st); rep.State != api.OBIReady {
		t.Fatalf("the second time the agent should have the program: %+v", rep)
	}
	if s := obiState(t, st); s.State != api.OBIStarting {
		t.Fatalf("%+v", s)
	}
	st.Close()
	waitUntil(t, func() bool { return obiStreams.Load() == 0 }, "OBI to stop")

	// a file of the right name and size and other content is not the program: it is asked for again
	if err := os.WriteFile(filepath.Join(h.dir, "obi-"+sum), bytes.Repeat([]byte("z"), len(prog)), 0o700); err != nil {
		t.Fatal(err)
	}
	st = h.open(open)
	if rep := obiReply(t, st); rep.State != api.OBINeed {
		t.Fatalf("a file with other content must not be reused: %+v", rep)
	}
	st.Write(prog)
	if rep := obiReply(t, st); rep.State != api.OBIReady {
		t.Fatalf("%+v", rep)
	}
	if b, _ := os.ReadFile(filepath.Join(h.dir, "obi-"+sum)); !bytes.Equal(b, prog) {
		t.Error("the file was not replaced by the program")
	}
}

func TestOBIRefusesBytesThatAreNotTheChecksumTheHostStated(t *testing.T) {
	h := newOBIHarness(t, obiGoodProbe)
	prog, sum := h.program(h.recordBody("exec " + sleepBin(t) + " 300"))
	bad := bytes.Clone(prog)
	bad[len(bad)/2] ^= 1
	st := h.open(goodOpen(prog, sum))
	if rep := obiReply(t, st); rep.State != api.OBINeed {
		t.Fatalf("%+v", rep)
	}
	st.Write(bad)
	rep := obiReply(t, st)
	if rep.State != api.OBIFailing || !strings.Contains(rep.Reason, "does not match the checksum the daemon stated") {
		t.Fatalf("%+v", rep)
	}
	ended(t, st)
	if got := h.entries(); len(got) != 0 {
		t.Errorf("the refused file is still there: %v", got)
	}
	if h.read("pids") != "" {
		t.Error("a program that did not match was run")
	}
	waitUntil(t, func() bool { return obiStreams.Load() == 0 }, "the stream to stop counting")
}

func TestOBIDeletesWhatArrivedIfTheStreamEndsEarly(t *testing.T) {
	h := newOBIHarness(t, obiGoodProbe)
	prog, sum := h.program(h.recordBody("exec " + sleepBin(t) + " 300"))
	st := h.open(goodOpen(prog, sum))
	if rep := obiReply(t, st); rep.State != api.OBINeed {
		t.Fatalf("%+v", rep)
	}
	st.Write(prog[:len(prog)-1])
	if err := st.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	rep := obiReply(t, st)
	if rep.State != api.OBIFailing || !strings.Contains(rep.Reason, "before the whole program arrived") {
		t.Fatalf("%+v", rep)
	}
	waitUntil(t, func() bool { return obiStreams.Load() == 0 }, "the stream to end")
	if got := h.entries(); len(got) != 0 {
		t.Errorf("a partial file is left: %v", got)
	}
	if h.read("pids") != "" {
		t.Error("a partial program was run")
	}
}

func TestOBIRunsOneStreamAtATime(t *testing.T) {
	obiTimers(t, 50*time.Millisecond, time.Second, time.Minute, 50*time.Millisecond, time.Second)
	h := newOBIHarness(t, obiGoodProbe)
	prog, sum := h.program(h.recordBody("exec " + sleepBin(t) + " 300"))
	st := h.open(goodOpen(prog, sum))
	obiReply(t, st) // need
	st.Write(prog)
	if rep := obiReply(t, st); rep.State != api.OBIReady {
		t.Fatalf("%+v", rep)
	}
	second := h.open(goodOpen(prog, sum))
	rep := obiReply(t, second)
	if rep.State != api.OBIFailing || rep.Reason != "OBI is already running in this machine" {
		t.Fatalf("%+v", rep)
	}
	ended(t, second)
	// the first goes on, and when it ends another is accepted
	if s := obiState(t, st); s.State != api.OBIStarting {
		t.Fatalf("%+v", s)
	}
	st.Close()
	waitUntil(t, func() bool { return obiStreams.Load() == 0 }, "the first to end")
	third := h.open(goodOpen(prog, sum))
	if rep := obiReply(t, third); rep.State != api.OBIReady {
		t.Fatalf("%+v", rep)
	}
}

func TestOBIIsStartedAgainWithABackoffAndSaysWhy(t *testing.T) {
	obiTimers(t, 60*time.Millisecond, 200*time.Millisecond, time.Hour, time.Second, time.Second)
	h := newOBIHarness(t, obiGoodProbe)
	prog, sum := h.program("echo 'first words'\necho 'it broke: \x1b[31mred' >&2\nexit 3")
	st := h.open(goodOpen(prog, sum))
	obiReply(t, st) // need
	st.Write(prog)
	if rep := obiReply(t, st); rep.State != api.OBIReady {
		t.Fatalf("%+v", rep)
	}
	type at struct {
		s api.OBIState
		t time.Time
	}
	var seq []at
	for len(seq) < 9 {
		s := obiState(t, st)
		seq = append(seq, at{s, time.Now()})
	}
	// starting 0, failing 0, starting 1, failing 1, starting 2, failing 2, starting 3 ...
	for i, a := range seq {
		wantState := api.OBIStarting
		if i%2 == 1 {
			wantState = api.OBIFailing
		}
		if a.s.State != wantState || a.s.Restarts != i/2 {
			t.Fatalf("state %d is %+v, want %s with %d restarts", i, a.s, wantState, i/2)
		}
		if wantState == api.OBIFailing {
			r := a.s.Reason
			if !strings.Contains(r, "exit status 3") || !strings.Contains(r, "first words") || !strings.Contains(r, "it broke: ?[31mred") || strings.ContainsRune(r, 0x1b) {
				t.Errorf("the reason %q", r)
			}
		} else if a.s.Reason != "" {
			t.Errorf("a start with a reason: %+v", a.s)
		}
	}
	// the waits between a failure and the next start: 60 ms, 120 ms, then 200 ms (the cap) and not more often
	for i, wait := range []time.Duration{60, 120, 200, 200} {
		gap := seq[2*i+2].t.Sub(seq[2*i+1].t)
		if gap < wait*time.Millisecond*9/10 {
			t.Errorf("restart %d came %v after the failure, wanted at least %v", i+1, gap, wait*time.Millisecond)
		}
	}
}

func TestOBIBackoffStartsAgainAfterItRanLongEnough(t *testing.T) {
	// it lives 250 ms, which is more than the reset of 150 ms: each wait is the first one, not a doubled one
	obiTimers(t, 50*time.Millisecond, 2*time.Second, 150*time.Millisecond, time.Hour, time.Second)
	h := newOBIHarness(t, obiGoodProbe)
	prog, sum := h.program(h.recordBody(sleepBin(t) + " 0.25\nexit 1"))
	st := h.open(goodOpen(prog, sum))
	obiReply(t, st)
	st.Write(prog)
	obiReply(t, st)
	var failed, started []time.Time
	for len(started) < 4 {
		s := obiState(t, st)
		switch s.State {
		case api.OBIFailing:
			failed = append(failed, time.Now())
		case api.OBIStarting:
			started = append(started, time.Now())
		}
	}
	for i := 1; i < len(started); i++ {
		gap := started[i].Sub(failed[i-1])
		if gap > 140*time.Millisecond {
			t.Errorf("restart %d waited %v: the backoff was not reset (the first wait is 50 ms)", i, gap)
		}
	}
}

func TestOBIClosingTheStreamKillsItAndWhatItStarted(t *testing.T) {
	obiTimers(t, 50*time.Millisecond, time.Second, time.Minute, 50*time.Millisecond, time.Second)
	h := newOBIHarness(t, obiGoodProbe)
	// a program that has a child and waits for it, as a launcher would
	prog, sum := h.program(h.recordBody(sleepBin(t) + " 300 &\necho $! > " + h.rec + "/child\nwait"))
	st := h.open(goodOpen(prog, sum))
	obiReply(t, st)
	st.Write(prog)
	obiReply(t, st)
	obiState(t, st)
	child, _ := strconv.Atoi(strings.TrimSpace(h.waitFile("child")))
	pids := h.pids()
	if len(pids) != 1 || child == 0 || gone(pids[0]) || gone(child) {
		t.Fatalf("pids %v child %d", pids, child)
	}
	st.Close()
	waitGone(t, "OBI", pids[0])
	waitGone(t, "the child of OBI", child)
}

func TestOBIIsKilledWhenItIgnoresTheRequestToStop(t *testing.T) {
	obiTimers(t, 50*time.Millisecond, time.Second, time.Minute, 50*time.Millisecond, 300*time.Millisecond)
	h := newOBIHarness(t, obiGoodProbe)
	prog, sum := h.program(h.recordBody("trap '' TERM\n" + sleepBin(t) + " 300 &\necho $! > " + h.rec + "/child\nwhile :; do " + sleepBin(t) + " 1; done"))
	st := h.open(goodOpen(prog, sum))
	obiReply(t, st)
	st.Write(prog)
	obiReply(t, st)
	obiState(t, st)
	child, _ := strconv.Atoi(strings.TrimSpace(h.waitFile("child")))
	pids := h.pids()
	if len(pids) != 1 {
		t.Fatalf("pids %v", pids)
	}
	began := time.Now()
	st.Close()
	waitGone(t, "OBI", pids[0])
	waitGone(t, "the child of OBI", child)
	if d := time.Since(began); d < 250*time.Millisecond {
		t.Errorf("it was killed after %v, before the grace of 300 ms", d)
	}
}

func TestOBIEndsWithTheAgent(t *testing.T) {
	obiTimers(t, 50*time.Millisecond, time.Second, time.Minute, 50*time.Millisecond, time.Second)
	h := newOBIHarness(t, obiGoodProbe)
	prog, sum := h.program(h.recordBody("exec " + sleepBin(t) + " 300"))
	st := h.open(goodOpen(prog, sum))
	obiReply(t, st)
	st.Write(prog)
	obiReply(t, st)
	obiState(t, st)
	pids := h.pids()
	if len(pids) != 1 {
		t.Fatalf("pids %v", pids)
	}
	h.stop() // the session ends and RunMux returns: only then
	if !gone(pids[0]) {
		t.Error("OBI still runs after the agent returned")
	}
}

func TestOBIFailsToPrepareItsFolderWithTheReason(t *testing.T) {
	// the folder's parent is a file, as a full or read-only disk would also stop it
	h := newOBIHarnessIn(t, obiGoodProbe, func(root string) string {
		blocker := filepath.Join(root, "blocker")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(blocker, "obi")
	})
	prog, sum := h.program("exit 0")
	st := h.open(goodOpen(prog, sum))
	rep := obiReply(t, st)
	if rep.State != api.OBIFailing || !strings.Contains(rep.Reason, "can't prepare the folder for OBI") {
		t.Fatalf("%+v", rep)
	}
	ended(t, st)
	waitUntil(t, func() bool { return obiStreams.Load() == 0 }, "the stream to end")
}

func TestCapabilitiesIncludeOBI(t *testing.T) {
	if !slices.Contains(Capabilities(), api.CapOBI) {
		t.Errorf("%v", Capabilities())
	}
}
