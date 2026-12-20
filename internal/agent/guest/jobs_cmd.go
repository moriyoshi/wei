package guest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// `wei-agent job`: the machine's side of the environment's job queue, the `jobs` plugin (docs/plugins.md, "jobs"; .agents/docs/design/jobs-plugin.md).
//
//	wei-agent job run [--slot heavy|light] [--memory SIZE] [--cpus N] [--wait DURATION] [--name TEXT] [--require] -- COMMAND [ARG...]
//	wei-agent job list [--json]
//
// `run` asks the plugin for a slot, waits its turn (asking again every couple of seconds: that is how the queue knows the job is still wanted), runs the
// command as the caller under the memory and processor cap in the machine's own cgroup, beats the heart of its lease while it runs, and gives the slot back
// when the command ends, however it ends. The command's exit code is `run`'s own. It is cooperative: a command that is started without `job run` is not
// held back, and the plugin has no hand in the machine; Incus's limits stay what enforces.

// jobsSupported: the plugin's socket is made by Unix guests, and a cap is a cgroup.
const jobsSupported = runtime.GOOS != "windows"

// JobOptions are what the command depends on (tests change them).
type JobOptions struct {
	// Socket is the plugin's socket ("" is the machine's own, /run/wei-agent-jobs/jobs.sock).
	Socket string
	// SystemdRun is the program that makes a scope ("" looks for systemd-run when systemd is this machine's init). CgroupRoot is the cgroup v2 mount
	// ("" is /sys/fs/cgroup) and SelfCgroup the file that names this process's cgroup ("" is /proc/self/cgroup).
	SystemdRun, CgroupRoot, SelfCgroup string
	// NoVerify skips the check that a systemd scope really got the limit (a test's fake scope has no cgroup). CgroupSetup, when set, is called with the folder of
	// a cgroup the agent made, to put the limit files in it (a test's folder is not a cgroup), and NoAttach starts the command where it is instead of in that folder.
	NoVerify bool
	// NoSystemd does not try a systemd scope (a test of the cgroup of the agent's own, on a machine that has systemd).
	NoSystemd   bool
	CgroupSetup func(dir string)
	NoAttach    bool
	// Euid is the user's id (-1 or 0 when unset: os.Geteuid; a test sets it); Env is the command's environment (nil: this process's).
	Euid int
	Env  []string
	// Stdin, Stdout and Stderr are the command's standard streams (nil: this process's).
	Stdin          io.Reader
	CmdOut, CmdErr io.Writer
	// Poll is how often a waiting job asks where it stands, and Beat how often a running one heartbeats (zero: what the plugin says; the queued poll is 2 s).
	Poll, Beat time.Duration
	// Grace is how long a command gets between SIGTERM and SIGKILL when the job is cancelled (default 10 s).
	Grace time.Duration
	// Signals is where the command's own signals come from (nil: SIGINT, SIGTERM, SIGHUP of this process).
	Signals <-chan os.Signal
}

func (o JobOptions) socket() string {
	if o.Socket != "" {
		return o.Socket
	}
	return agentapi.RelaySocket(agentapi.RelayDir(api.JobsPlugin), api.JobsPlugin)
}

// JobMain is the command. args follow `job`.
func JobMain(args []string, stdout, stderr io.Writer, o JobOptions) int {
	usage := func() {
		fmt.Fprintln(stderr, `usage: wei-agent job run [--slot heavy|light] [--memory SIZE] [--cpus N] [--wait DURATION] [--name TEXT] [--require] -- COMMAND [ARG...]
       wei-agent job list [--json]

run waits for a turn in the environment's job queue, runs COMMAND under the memory and processor cap in this machine's own cgroup, and gives the turn back
when it ends. Its exit code is the command's; 75 means --wait ran out, 76 that a person cancelled the job, 78 that the queue is out of reach and --require was given.`)
	}
	if len(args) == 0 {
		usage()
		return api.JobExitUsage
	}
	if !jobsSupported {
		fmt.Fprintln(stderr, "wei-agent job: the job queue is not available in Windows machines yet (the plugin's socket is a Unix socket, and the cap a cgroup)")
		return 1
	}
	switch args[0] {
	case "run":
		return jobRun(args[1:], stderr, o, usage)
	case "list":
		return jobList(args[1:], stdout, stderr, o)
	}
	fmt.Fprintf(stderr, "wei-agent job: %q is not a command: run or list\n", args[0])
	usage()
	return api.JobExitUsage
}

// ---- the plugin ----

var errJobUnreachable = errors.New("the job queue can't be reached")

// jobAsk makes one request to the plugin through its socket (the daemon says which machine it is: the answer is for this one).
func (o JobOptions) ask(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	c, err := d.DialContext(ctx, "unix", o.socket())
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %v (is the plugin jobs turned on for this environment?)", errJobUnreachable, trimNetError(err))
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() }) // a call that is no longer wanted does not hold the command's end
	defer stop()
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	req, err := http.NewRequest(method, "http://plugin"+path, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	req.ContentLength = int64(len(b))
	if len(b) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Connection", "close")
	if err := req.Write(c); err != nil {
		return 0, nil, fmt.Errorf("%w: %v", errJobUnreachable, err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: no answer: %v", errJobUnreachable, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusForbidden, http.StatusBadGateway, http.StatusServiceUnavailable:
		if why := resp.Header.Get("Wei-Refused"); why != "" || resp.StatusCode != http.StatusForbidden {
			return resp.StatusCode, out, fmt.Errorf("%w: %s", errJobUnreachable, refusalText(out, resp))
		}
	}
	return resp.StatusCode, out, nil
}

func trimNetError(err error) string {
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Err != nil {
		return oe.Err.Error()
	}
	return err.Error()
}

func refusalText(b []byte, resp *http.Response) string {
	var e struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(b, &e)
	msg := cleanReply(e.Error)
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	if why := resp.Header.Get("Wei-Refused"); why != "" {
		msg += " (" + cleanReply(why) + ")"
	}
	return msg
}

// refusal is the plugin's own "no" (a status of 400 to 499, not a daemon's) as an error the command shows: the field it names becomes the option's name.
type jobRefusal struct {
	status int
	field  string
	msg    string
}

func (r *jobRefusal) Error() string {
	opt := map[string]string{"/slot": "--slot", "/memory_mib": "--memory", "/cpus": "--cpus", "/name": "--name", "/id": "the job's id"}[r.field]
	if opt != "" {
		return opt + ": " + r.msg
	}
	return r.msg
}

func decodeRefusal(status int, b []byte) *jobRefusal {
	var e struct {
		Error string `json:"error"`
		Field string `json:"field"`
	}
	_ = json.Unmarshal(b, &e)
	msg := cleanReply(e.Error)
	if msg == "" {
		msg = fmt.Sprintf("the queue answered HTTP %d", status)
	}
	return &jobRefusal{status: status, field: cleanReply(e.Field), msg: msg}
}

func (o JobOptions) ticket(ctx context.Context, path string, body any) (api.JobTicket, *jobRefusal, error) {
	st, b, err := o.ask(ctx, "POST", path, body)
	if err != nil {
		return api.JobTicket{}, nil, err
	}
	var tk api.JobTicket
	if st == http.StatusOK {
		if err := json.Unmarshal(b, &tk); err != nil || tk.ID == "" {
			return tk, nil, fmt.Errorf("%w: the plugin's answer can't be read", errJobUnreachable)
		}
		return tk, nil, nil
	}
	if st == http.StatusNotFound {
		_ = json.Unmarshal(b, &tk)
		if tk.State == api.JobUnknown {
			return tk, nil, nil
		}
	}
	return tk, decodeRefusal(st, b), nil
}

// ---- run ----

// jobRunOptions are the flags of `job run`.
type jobRunOptions struct {
	slot    string
	memMiB  int64
	cpus    int
	wait    time.Duration
	name    string
	require bool
	cmd     []string
}

// ParseJobSize reads `8G`, `512M`, `1.5GiB`: a number and a unit of K, M, G or T (the units are powers of 1024, with an optional `i` and `B`). It returns the
// size in MiB, rounded up. A bare number is refused: it could be bytes or megabytes.
func ParseJobSize(s string) (int64, error) {
	t := strings.TrimSpace(s)
	i := strings.IndexFunc(t, func(r rune) bool { return !(unicode.IsDigit(r) || r == '.') })
	if i <= 0 {
		return 0, fmt.Errorf("%q is not a size: give a number and a unit, such as 512M or 8G", s)
	}
	n, err := strconv.ParseFloat(t[:i], 64)
	if err != nil || n <= 0 || math.IsInf(n, 0) {
		return 0, fmt.Errorf("%q is not a size: give a number and a unit, such as 512M or 8G", s)
	}
	unit := strings.ToUpper(strings.TrimSuffix(strings.TrimSuffix(strings.ToUpper(t[i:]), "B"), "I"))
	var mult float64
	switch unit {
	case "K":
		mult = 1.0 / 1024
	case "M":
		mult = 1
	case "G":
		mult = 1024
	case "T":
		mult = 1024 * 1024
	default:
		return 0, fmt.Errorf("%q has the unit %q: use K, M, G or T", s, t[i:])
	}
	mib := int64(math.Ceil(n * mult))
	if mib < 1 {
		mib = 1
	}
	if mib > api.MaxJobMemoryMiB {
		return 0, fmt.Errorf("%q is more than %d MiB, the most a job may ask for", s, api.MaxJobMemoryMiB)
	}
	return mib, nil
}

func parseJobRun(args []string, stderr io.Writer, usage func()) (jobRunOptions, int) {
	fs := flag.NewFlagSet("job run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	slot := fs.String("slot", api.JobKindHeavy, "the kind of slot: heavy or light")
	mem := fs.String("memory", "", "the memory the command may hold, such as 8G or 512M: the cap, and what the queue counts against its budget")
	cpus := fs.Int("cpus", 0, "the processors the command may use (a cap of N processors' time)")
	wait := fs.Duration("wait", 2*time.Hour, "how long to wait for a turn before giving up (exit 75); 0 does not wait")
	name := fs.String("name", "", "what the work is, for the people who read the queue (default: the command's name)")
	require := fs.Bool("require", false, "fail (exit 78) when the queue can't be reached, instead of running the command without it")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage()
			return jobRunOptions{}, 0
		}
		return jobRunOptions{}, api.JobExitUsage
	}
	o := jobRunOptions{slot: *slot, cpus: *cpus, wait: *wait, name: *name, require: *require, cmd: fs.Args()}
	if len(o.cmd) == 0 {
		fmt.Fprintln(stderr, "wei-agent job run: no command: give it after --, as in `wei-agent job run --memory 8G -- make test`")
		return o, api.JobExitUsage
	}
	if o.slot != api.JobKindHeavy && o.slot != api.JobKindLight {
		fmt.Fprintf(stderr, "wei-agent job run: --slot: %q is not a kind of slot: heavy or light\n", o.slot)
		return o, api.JobExitUsage
	}
	if *mem != "" {
		m, err := ParseJobSize(*mem)
		if err != nil {
			fmt.Fprintf(stderr, "wei-agent job run: --memory: %v\n", err)
			return o, api.JobExitUsage
		}
		o.memMiB = m
	}
	if o.cpus < 0 || o.cpus > api.MaxJobCPUs {
		fmt.Fprintf(stderr, "wei-agent job run: --cpus: %d is not from 0 to %d\n", o.cpus, api.MaxJobCPUs)
		return o, api.JobExitUsage
	}
	if o.wait < 0 {
		fmt.Fprintln(stderr, "wei-agent job run: --wait: a duration of zero or more, such as 30m")
		return o, api.JobExitUsage
	}
	if o.name == "" {
		o.name = filepath.Base(o.cmd[0])
	}
	if len(o.name) > api.MaxJobName || strings.ContainsFunc(o.name, unicode.IsControl) {
		fmt.Fprintf(stderr, "wei-agent job run: --name: one line of at most %d characters\n", api.MaxJobName)
		return o, api.JobExitUsage
	}
	return o, -1
}

// jobRunner is one `job run`.
type jobRunner struct {
	o      JobOptions
	opts   jobRunOptions
	stderr io.Writer
	ticket api.JobTicket // (the heartbeats change it while the command runs: tk and setTicket)
	mu     sync.Mutex
	// cancelled is set when a person cancelled the job: the command is stopped and the exit code is 76.
	cancelled bool
	lost      bool
}

func (r *jobRunner) tk() api.JobTicket {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ticket
}

func (r *jobRunner) setTicket(t api.JobTicket) {
	r.mu.Lock()
	r.ticket = t
	r.mu.Unlock()
}

func (r *jobRunner) say(format string, a ...any) {
	fmt.Fprintf(r.stderr, "wei-agent job: "+format+"\n", a...)
}

func (r *jobRunner) request() api.JobAcquireRequest {
	return api.JobAcquireRequest{Name: r.opts.name, Slot: r.opts.slot, MemoryMiB: r.opts.memMiB, CPUs: r.opts.cpus}
}

func jobRun(args []string, stderr io.Writer, o JobOptions, usage func()) int {
	opts, code := parseJobRun(args, stderr, usage)
	if code >= 0 {
		return code
	}
	r := &jobRunner{o: o, opts: opts, stderr: stderr}
	sigs := o.Signals
	if sigs == nil {
		ch := make(chan os.Signal, 4)
		signal.Notify(ch, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer signal.Stop(ch)
		sigs = ch
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tk, ref, err := o.ticket(ctx, "/v1/acquire", r.request())
	switch {
	case err != nil:
		if opts.require {
			r.say("%v", err)
			return api.JobExitUnavailable
		}
		r.say("%v: running the command without the queue (the machines are not taking turns; --require makes this an error)", err)
		return r.runCommand(ctx, sigs, false)
	case ref != nil:
		r.say("%v", ref)
		return api.JobExitUsage
	}
	r.setTicket(tk)
	if tk.State != api.JobRunning {
		if code, ok := r.waitForTurn(ctx, sigs); !ok {
			return code
		}
	}
	r.say("%s has a %s slot%s", r.tk().ID, opts.slot, r.capWords())
	return r.runCommand(ctx, sigs, true)
}

func (r *jobRunner) capWords() string {
	var parts []string
	if r.opts.memMiB > 0 {
		parts = append(parts, fmt.Sprintf("%d MiB of memory", r.opts.memMiB))
	}
	if r.opts.cpus > 0 {
		parts = append(parts, fmt.Sprintf("%d processor(s)", r.opts.cpus))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

func (r *jobRunner) poll() time.Duration {
	if r.o.Poll > 0 {
		return r.o.Poll
	}
	return api.JobQueuedPollSeconds * time.Second
}

func (r *jobRunner) beat() time.Duration {
	if r.o.Beat > 0 {
		return r.o.Beat
	}
	if n := r.tk().HeartbeatSeconds; n > 0 {
		return time.Duration(n) * time.Second
	}
	return api.JobHeartbeatSeconds * time.Second
}

// release gives the slot back (or leaves the queue), once, within a few seconds; what can't be reached is left to expire by itself.
func (r *jobRunner) release() {
	t := r.tk()
	if t.ID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, _, _ = r.o.ask(ctx, "POST", "/v1/release", api.JobIDRequest{ID: t.ID})
	r.setTicket(api.JobTicket{})
}

// waitForTurn asks where the job stands until it runs. ok is false when the command must not run, with the exit code.
func (r *jobRunner) waitForTurn(ctx context.Context, sigs <-chan os.Signal) (code int, ok bool) {
	deadline := time.Now().Add(r.opts.wait)
	last := -1
	say := func() {
		if r.tk().Position != last {
			last = r.tk().Position
			r.say("%s is queued for a %s slot: position %d (wei-agent job list shows the queue; giving up after %v)", r.tk().ID, r.opts.slot, r.tk().Position, r.opts.wait)
		}
	}
	giveUp := func() (int, bool) {
		pos := r.tk().Position
		r.release()
		r.say("gave up waiting: no %s slot after %v (the job was at position %d); nothing was run", r.opts.slot, r.opts.wait, pos)
		return api.JobExitWaitExceeded, false
	}
	say()
	if r.opts.wait == 0 {
		return giveUp()
	}
	timer := time.NewTimer(r.poll())
	defer timer.Stop()
	for {
		select {
		case s := <-sigs:
			r.release()
			r.say("stopped by %v while waiting; nothing was run", s)
			return 128 + signalNumber(s), false
		case <-timer.C:
		}
		if !time.Now().Before(deadline) {
			return giveUp()
		}
		tk, ref, err := r.o.ticket(ctx, "/v1/heartbeat", api.JobIDRequest{ID: r.tk().ID})
		switch {
		case err != nil:
			// the queue is out of reach for now: the job is kept for a lease's time, and asked about again
		case ref != nil:
			r.say("%v", ref)
			return api.JobExitUsage, false
		case tk.State == api.JobCancelled:
			r.say("%s was cancelled by a person; nothing was run", r.tk().ID)
			r.setTicket(api.JobTicket{})
			return api.JobExitCancelled, false
		case tk.State == api.JobUnknown:
			// it expired while we could not be heard (or the plugin was reset): ask again, and go to the back
			ntk, nref, nerr := r.o.ticket(ctx, "/v1/acquire", r.request())
			if nerr == nil && nref == nil {
				r.say("the queue had forgotten the job: asked again (%s)", ntk.ID)
				r.setTicket(ntk)
			}
		default:
			r.setTicket(tk)
			if tk.State == api.JobRunning {
				return 0, true
			}
			say()
		}
		timer.Reset(r.poll())
	}
}

func signalNumber(s os.Signal) int {
	if n, ok := s.(syscall.Signal); ok {
		return int(n)
	}
	return 2
}

// runCommand starts the command (under its cap), keeps the lease alive while it runs, stops it when a person cancels the job, and gives the slot back.
func (r *jobRunner) runCommand(ctx context.Context, sigs <-chan os.Signal, leased bool) int {
	cmd, cleanup, notes := r.command(ctx)
	defer cleanup()
	for _, n := range notes {
		r.say("%s", n)
	}
	if err := cmd.Start(); err != nil {
		r.release()
		r.say("can't run %s: %v", r.opts.cmd[0], err)
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return 127
		}
		return 126
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	hbCtx, stopBeat := context.WithCancel(ctx)
	defer stopBeat()
	stopped := make(chan struct{})
	beatDone := make(chan struct{})
	if leased {
		go func() { defer close(beatDone); r.heartbeats(hbCtx, cmd, stopped) }()
	} else {
		close(beatDone)
	}
	grace := r.o.Grace
	if grace <= 0 {
		grace = 10 * time.Second
	}
	var waitErr error
	signalled := false
loop:
	for {
		select {
		case waitErr = <-done:
			break loop
		case s := <-sigs:
			if signalled {
				_ = cmd.Process.Kill() // a second signal is a harder one
			} else {
				signalled = true
				_ = cmd.Process.Signal(s)
			}
		case <-stopped:
			// a person cancelled the job: the command is told to end, and killed if it does not
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case waitErr = <-done:
				break loop
			case <-time.After(grace):
				_ = cmd.Process.Kill()
				waitErr = <-done
				break loop
			}
		}
	}
	stopBeat()
	<-beatDone // (a beat that was on its way is over before the slot is given back)
	r.release()
	r.mu.Lock()
	cancelled := r.cancelled
	r.mu.Unlock()
	if cancelled {
		r.say("the job was cancelled by a person: the command was stopped")
		return api.JobExitCancelled
	}
	return exitCodeOf(waitErr, cmd)
}

// heartbeats beats the heart of the lease while the command runs. When the queue says a person cancelled the job, it closes stopped.
func (r *jobRunner) heartbeats(ctx context.Context, cmd *exec.Cmd, stopped chan struct{}) {
	t := time.NewTimer(r.beat())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		tk, ref, err := r.o.ticket(ctx, "/v1/heartbeat", api.JobIDRequest{ID: r.tk().ID})
		switch {
		case err != nil || ref != nil:
			// out of reach: the lease lasts three beats, and the next one may be heard
		case tk.State == api.JobCancelled:
			r.mu.Lock()
			r.cancelled = true
			r.mu.Unlock()
			close(stopped)
			return
		case tk.State == api.JobUnknown:
			if !r.lost {
				r.lost = true
				r.say("the queue no longer knows the job (the lease ran out while the machine was not heard): the command goes on; asking for the slot again")
			}
			if ntk, nref, nerr := r.o.ticket(ctx, "/v1/acquire", r.request()); nerr == nil && nref == nil {
				r.setTicket(ntk)
			}
		default:
			r.setTicket(tk)
		}
		t.Reset(r.beat())
	}
}

func exitCodeOf(err error, cmd *exec.Cmd) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		if c := ee.ExitCode(); c >= 0 {
			return c
		}
	}
	return 1
}

// ---- list ----

func jobList(args []string, stdout, stderr io.Writer, o JobOptions) int {
	fs := flag.NewFlagSet("job list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the queue as JSON")
	if err := fs.Parse(args); err != nil {
		return api.JobExitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: wei-agent job list [--json]")
		return api.JobExitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, b, err := o.ask(ctx, "GET", "/v1/jobs", nil)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent job: %v\n", err)
		return 1
	}
	if st != http.StatusOK {
		fmt.Fprintf(stderr, "wei-agent job: %v\n", decodeRefusal(st, b))
		return 1
	}
	if *asJSON {
		_, _ = stdout.Write(b)
		fmt.Fprintln(stdout)
		return 0
	}
	var js api.JobsStatus
	if err := json.Unmarshal(b, &js); err != nil {
		fmt.Fprintln(stderr, "wei-agent job: the queue's answer can't be read")
		return 1
	}
	api.PrintJobs(stdout, js)
	return 0
}
