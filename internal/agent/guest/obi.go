package guest

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/obi"
)

// OpenTelemetry eBPF Instrumentation (OBI) in the machine (target "obi", internal/agent/api/obi.go and .agents/docs/design/obi.md). The host
// sends the identity of the program it holds and, when this agent has no such file, the bytes; the agent checks them against the SHA-256 the
// host stated (it fetches nothing and runs no path that came from the host), keeps the file under StateDir/obi, and runs it as root with the
// configuration of internal/obi, exporting to the agent's own receiver, for as long as the host's stream is open. OBI is a separate program:
// none of its code is linked here.

// The supervisor's timers (variables, so that the tests shorten them).
var (
	// obiBackoffMin and obiBackoffMax bound the wait before a failed OBI is started again; it doubles from the first.
	obiBackoffMin = time.Second
	obiBackoffMax = 60 * time.Second
	// obiResetAfter is how long OBI must have run for the backoff to start again from the first wait.
	obiResetAfter = 5 * time.Minute
	// obiRunningAfter is how long a process must be alive to be called "running".
	obiRunningAfter = 3 * time.Second
	// obiKillGrace is how long OBI has to end after SIGTERM before it is killed.
	obiKillGrace = 5 * time.Second
	// obiIdle is how long the host may be silent while it is expected to send (the request, the bytes of the program).
	obiIdle = 60 * time.Second
	// obiWriteWait is how long a state may wait to be written to a host that does not read.
	obiWriteWait = 10 * time.Second
)

const (
	obiLastLines    = 3   // the lines OBI wrote last, kept for the reason of a failure
	obiLineBytes    = 160 // each cut at this
	obiDefaultAddr  = "http://127.0.0.1:4318"
	obiConfigName   = "obi.yml"
	obiProgramStem  = "obi-"
	obiTempPattern  = obiProgramStem + "tmp-*"
	obiOutputLinger = 2 * time.Second // how long the output of a stopped OBI is waited for
)

// OBIOptions are what the target "obi" needs from its caller; the zero value is this machine's.
type OBIOptions struct {
	// Dir is where the program is kept (empty: api.StateDir + "/" + api.OBIDirName).
	Dir string
	// Probe tells what the machine is (nil: the system's own, from uname, /sys/kernel/btf and the effective user).
	Probe func() obi.Probe
	// Endpoint is where OBI exports (empty: the agent's receiver, http://127.0.0.1:4318).
	Endpoint string
}

func (o OBIOptions) dir() string {
	if o.Dir != "" {
		return o.Dir
	}
	return api.StateDir + "/" + api.OBIDirName
}

func (o OBIOptions) probe() obi.Probe {
	if o.Probe != nil {
		return o.Probe()
	}
	return obiSystemProbe()
}

func (o OBIOptions) endpoint() string {
	if o.Endpoint != "" {
		return o.Endpoint
	}
	return obiDefaultAddr
}

// obiStreams limits OBI to one stream at a time: one process of it traces the machine.
var obiStreams atomic.Int32

// obiReader makes the host's silence an error while it is expected to send.
type obiReader struct {
	st   *mux.Stream
	idle atomic.Bool
}

func (r *obiReader) Read(p []byte) (int, error) {
	if r.idle.Load() {
		_ = r.st.SetReadDeadline(time.Now().Add(obiIdle))
	}
	return r.st.Read(p)
}

// obiWriteError tells a failure to write the file from one to read the stream.
type obiWriteError struct{ err error }

func (e *obiWriteError) Error() string { return e.err.Error() }
func (e *obiWriteError) Unwrap() error { return e.err }

type obiFileWriter struct{ f *os.File }

func (w obiFileWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	if err != nil {
		err = &obiWriteError{err}
	}
	return n, err
}

func serveOBI(st *mux.Stream, o OBIOptions, logf func(string, ...any)) {
	defer func() { _ = st.Close() }()
	rd := &obiReader{st: st}
	br := bufio.NewReaderSize(rd, 64<<10)
	held := false
	release := func() {
		if held {
			held = false
			obiStreams.Store(0)
		}
	}
	defer release()
	// A last word is read by the host before it hears of the end: Close of a stream is a reset, which can overtake the data before it.
	end := func(state, reason string) {
		release() // the next stream may come at once; the wait below is for the host to read this one
		_ = api.WriteOBILine(st, api.OBIReply{State: state, Reason: obiClean(reason, 400)})
		_ = st.CloseWrite()
		rd.idle.Store(false)
		_ = st.SetReadDeadline(time.Now().Add(logsLinger))
		_, _ = io.Copy(io.Discard, br)
	}
	rd.idle.Store(true)
	var open api.OBIOpen
	if err := api.ReadOBILine(br, &open); err != nil {
		logf("obi: reading the open request: %v", err)
		return
	}
	if reason := obiCheckOpen(open); reason != "" {
		end(api.OBIFailing, reason)
		return
	}
	if !obiStreams.CompareAndSwap(0, 1) {
		end(api.OBIFailing, "OBI is already running in this machine")
		return
	}
	held = true
	if reason := obi.Check(o.probe(), open.Arch); reason != "" {
		end(api.OBIUnsupported, reason)
		return
	}
	dir := o.dir()
	if err := obiPrepareDir(dir); err != nil {
		logf("obi: %v", err)
		end(api.OBIFailing, "can't prepare the folder for OBI: "+err.Error())
		return
	}
	sweepOBI(dir, logf) // an OBI that an earlier agent left is stopped before this one starts
	prog := filepath.Join(dir, obiProgramStem+open.SHA256)
	if obiHave(prog, open.Size, open.SHA256) {
		_ = os.Chmod(prog, 0o700)
	} else {
		if err := api.WriteOBILine(st, api.OBIReply{State: api.OBINeed}); err != nil {
			return
		}
		if reason := obiReceive(br, dir, prog, open); reason != "" {
			end(api.OBIFailing, reason)
			return
		}
	}
	rd.idle.Store(false)
	_ = st.SetReadDeadline(time.Time{})
	obiRemoveOthers(dir, filepath.Base(prog))
	cfg := filepath.Join(dir, obiConfigName)
	if err := os.WriteFile(cfg, []byte(obi.ConfigYAML()), 0o600); err != nil {
		end(api.OBIFailing, "can't write the configuration of OBI: "+err.Error())
		return
	}
	if err := api.WriteOBILine(st, api.OBIReply{State: api.OBIReady}); err != nil {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { // the end of the host's side ends OBI
		_, _ = io.Copy(io.Discard, br)
		cancel()
	}()
	var wmu sync.Mutex
	var last api.OBIState
	var sent bool
	send := func(s api.OBIState) {
		wmu.Lock()
		defer wmu.Unlock()
		if sent && s == last {
			return
		}
		sent, last = true, s
		_ = st.SetWriteDeadline(time.Now().Add(obiWriteWait))
		if err := api.WriteOBILine(st, s); err != nil {
			cancel() // a host that does not read is gone
		}
	}
	r := &obiRun{prog: prog, pidDir: dir, cfg: cfg, dir: dir, env: obi.Env(obi.Settings{Endpoint: o.endpoint(), ConfigPath: cfg}), send: send, logf: logf}
	r.run(ctx)
}

// obiCheckOpen says what is wrong with the host's request, naming the field, or "".
func obiCheckOpen(o api.OBIOpen) string {
	switch {
	case o.V != api.OBIProto:
		return fmt.Sprintf("v: this agent speaks version %d of the OBI protocol, not %d", api.OBIProto, o.V)
	case !obi.ValidSHA256(o.SHA256):
		return "sha256: not 64 lowercase hexadecimal digits"
	case o.Size < obi.MinSize || o.Size > obi.MaxSize:
		return fmt.Sprintf("size: %d is outside %d..%d bytes", o.Size, obi.MinSize, obi.MaxSize)
	case o.Arch != "amd64" && o.Arch != "arm64":
		return "arch: " + obiClean(o.Arch, 32) + " is not amd64 or arm64"
	case !obiPlainVersion(o.Version):
		return "version: not a short plain string"
	}
	return ""
}

func obiPlainVersion(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, r := range s {
		if r > unicode.MaxASCII || !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '.' || r == '-' || r == '_' || r == '+') {
			return false
		}
	}
	return true
}

// obiClean makes text from a program or a kernel a short plain line: valid, with control characters made into "?", at most n bytes.
func obiClean(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, s)
	if len(s) > n {
		s = s[:n]
		for len(s) > 0 && !utf8.ValidString(s[max(0, len(s)-utf8.UTFMax):]) {
			s = s[:len(s)-1]
		}
	}
	return s
}

func obiPrepareDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	return os.Chmod(dir, 0o700)
}

// The SHA-256 of the kept program is computed once for each size and time of modification.
var obiHashes struct {
	sync.Mutex
	m map[string]obiHashed
}

type obiHashed struct {
	size  int64
	mtime time.Time
	sum   string
}

// obiHave says whether path is a regular file of that size whose content has that SHA-256.
func obiHave(path string, size int64, sum string) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != size {
		return false
	}
	obiHashes.Lock()
	defer obiHashes.Unlock()
	if h, ok := obiHashes.m[path]; ok && h.size == fi.Size() && h.mtime.Equal(fi.ModTime()) {
		return h.sum == sum
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	got := hex.EncodeToString(h.Sum(nil))
	if obiHashes.m == nil {
		obiHashes.m = map[string]obiHashed{}
	}
	obiHashes.m[path] = obiHashed{size: fi.Size(), mtime: fi.ModTime(), sum: got}
	return got == sum
}

// obiReceive reads exactly open.Size bytes of the program into a file of its own and puts it at prog when its SHA-256 is the one the host
// stated. It returns the reason when it could not (and then nothing is left of the file).
func obiReceive(r io.Reader, dir, prog string, open api.OBIOpen) string {
	tmp, err := os.CreateTemp(dir, obiTempPattern)
	if err != nil {
		return "can't store the program: " + err.Error()
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0o700); err != nil {
		return "can't store the program: " + err.Error()
	}
	h := sha256.New()
	n, err := io.CopyN(io.MultiWriter(obiFileWriter{tmp}, h), r, open.Size)
	var we *obiWriteError
	switch {
	case errors.As(err, &we):
		return "can't store the program: " + we.err.Error()
	case err != nil:
		return fmt.Sprintf("the stream ended before the whole program arrived (%d of %d bytes): %s", n, open.Size, obiClean(err.Error(), 120))
	}
	if hex.EncodeToString(h.Sum(nil)) != open.SHA256 {
		return "the program does not match the checksum the daemon stated"
	}
	if err := tmp.Sync(); err != nil {
		return "can't store the program: " + err.Error()
	}
	if err := tmp.Close(); err != nil {
		return "can't store the program: " + err.Error()
	}
	if err := os.Chmod(name, 0o700); err != nil {
		return "can't store the program: " + err.Error()
	}
	if err := os.Rename(name, prog); err != nil {
		return "can't store the program: " + err.Error()
	}
	ok = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	if fi, err := os.Lstat(prog); err == nil {
		obiHashes.Lock()
		if obiHashes.m == nil {
			obiHashes.m = map[string]obiHashed{}
		}
		obiHashes.m[prog] = obiHashed{size: fi.Size(), mtime: fi.ModTime(), sum: open.SHA256}
		obiHashes.Unlock()
	}
	return ""
}

// obiRemoveOthers deletes the older programs (and the temporary files that a crash left) of the folder: one OBI is kept.
func obiRemoveOthers(dir, keep string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if n := e.Name(); n != keep && strings.HasPrefix(n, obiProgramStem) {
			_ = os.Remove(filepath.Join(dir, n))
			obiHashes.Lock()
			delete(obiHashes.m, filepath.Join(dir, n))
			obiHashes.Unlock()
		}
	}
}

// obiRun keeps OBI running: it starts it, says its state, and starts it again with a backoff when it ends.
type obiRun struct {
	prog, cfg, dir string
	pidDir         string // where the record of the process is kept (empty: none)
	env            []string
	send           func(api.OBIState)
	logf           func(string, ...any)
}

// run returns when ctx ends and the process (with the others of its group) is gone.
func (r *obiRun) run(ctx context.Context) {
	backoff := obiBackoffMin
	restarts := 0
	for ctx.Err() == nil {
		r.send(api.OBIState{State: api.OBIStarting, Restarts: restarts})
		alive, reason := r.once(ctx, restarts)
		if ctx.Err() != nil {
			return
		}
		r.send(api.OBIState{State: api.OBIFailing, Reason: reason, Restarts: restarts})
		if alive >= obiResetAfter {
			backoff = obiBackoffMin
		}
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		backoff = min(backoff*2, obiBackoffMax)
		restarts++
	}
}

// once runs OBI until it ends or ctx does. It says "running" when the process has lived obiRunningAfter. It returns how long the process lived
// and why it ended.
func (r *obiRun) once(ctx context.Context, restarts int) (time.Duration, string) {
	// Pdeathsig counts the thread that started the process: this goroutine stays on it until OBI is gone.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pr, pw, err := os.Pipe()
	if err != nil {
		return 0, "can't start OBI: " + obiClean(err.Error(), 200)
	}
	defer pr.Close()
	cmd := &exec.Cmd{Path: r.prog, Args: []string{r.prog, "-config", r.cfg}, Env: r.env, Dir: r.dir, Stdout: pw, Stderr: pw, SysProcAttr: obiProcAttr()}
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		return 0, "can't start OBI: " + obiClean(err.Error(), 200)
	}
	_ = pw.Close()
	if r.pidDir != "" {
		if err := obiRecord(r.pidDir, cmd.Process.Pid); err != nil {
			r.logf("obi: can't record the process: %v", err)
		}
		defer obiForget(r.pidDir)
	}
	began := time.Now()
	var tail obiTail
	outDone := make(chan struct{})
	go func() { defer close(outDone); tail.collect(pr) }()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	running := time.NewTimer(obiRunningAfter)
	defer running.Stop()
	var werr error
loop:
	for {
		select {
		case <-running.C:
			r.send(api.OBIState{State: api.OBIRunning, Restarts: restarts})
		case werr = <-exited:
			break loop
		case <-ctx.Done():
			_ = obiStop(cmd, exited)
			waitOutput(pr, outDone)
			return time.Since(began), ""
		}
	}
	alive := time.Since(began)
	obiKillGroup(cmd) // whatever it left behind
	waitOutput(pr, outDone)
	var status string
	var ee *exec.ExitError
	switch {
	case errors.As(werr, &ee):
		status = "exited (" + obiClean(ee.ProcessState.String(), 80) + ")"
	case werr != nil:
		status = "failed (" + obiClean(werr.Error(), 80) + ")"
	default:
		status = "exited (exit status 0)"
	}
	reason := "OBI " + status
	if ls := tail.lines(); len(ls) > 0 {
		reason += ": " + strings.Join(ls, " | ")
	}
	r.logf("obi: %s", reason)
	return alive, reason
}

// waitOutput waits for the collector to read the last of OBI's output; something it started in a group of its own may hold the pipe open, so
// the wait is bounded and the pipe is then closed.
func waitOutput(pr *os.File, done <-chan struct{}) {
	select {
	case <-done:
	case <-time.After(obiOutputLinger):
		_ = pr.Close()
		<-done
	}
}

// obiStop ends the process: SIGTERM to its group, SIGKILL after obiKillGrace, and waits for it. It returns how the process ended.
func obiStop(cmd *exec.Cmd, exited <-chan error) error {
	obiSignalGroup(cmd, false)
	var err error
	select {
	case err = <-exited:
	case <-time.After(obiKillGrace):
		obiSignalGroup(cmd, true)
		err = <-exited
	}
	obiKillGroup(cmd)
	return err
}

func obiKillGroup(cmd *exec.Cmd) { obiSignalGroup(cmd, true) }

// obiTail keeps the last lines OBI wrote, each cut and made harmless: they are the guest's word.
type obiTail struct {
	mu sync.Mutex
	ls []string
}

func (t *obiTail) collect(r io.Reader) {
	br := bufio.NewReaderSize(r, 4<<10)
	for {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) { // a long line: its beginning is kept, the rest is dropped
			for err == bufio.ErrBufferFull {
				_, err = br.ReadSlice('\n')
			}
		}
		if s := strings.TrimSpace(obiClean(string(line), obiLineBytes)); s != "" {
			t.mu.Lock()
			t.ls = append(t.ls, s)
			if len(t.ls) > obiLastLines {
				t.ls = t.ls[len(t.ls)-obiLastLines:]
			}
			t.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (t *obiTail) lines() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.ls...)
}
