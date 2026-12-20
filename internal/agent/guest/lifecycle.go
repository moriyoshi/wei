//go:build !windows

package guest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// The lifecycle of a machine made from a box that knows its application (target "lifecycle", internal/agent/api/lifecycle.go): the hooks
// the box ships, run on the host's word, and the readiness, watched. The scripts are files of the box itself (api.HooksDir); the health
// check is the box's declaration, sent by the daemon; nothing here reads a command or a path from the guest. The credentials and the
// parameters are files of projected secret volumes, which the hooks read themselves: no secret is in a request, an argument or an
// environment variable of ours.

// The waits and places (variables, so that the tests change them).
var (
	lifecycleEvery     = api.LifecycleEverySeconds * time.Second
	lifecycleRefresh   = api.LifecycleRefreshSeconds * time.Second
	lifecycleExecEvery = 30 * time.Second
	lifecycleUnitEvery = 15 * time.Second
	// lifecycleRestartPoll is how often a restart looks whether the application answers again.
	lifecycleRestartPoll = 2 * time.Second
	// lifecycleStateDir holds the marks: first-start.done, and first-start.failed with a sentence.
	lifecycleStateDir = api.LifecycleStateDir
	// hooksDir is where the box keeps its hook scripts.
	hooksDir = api.HooksDir
	// hookKillAfter is how long a hook that was told to stop (SIGTERM) has before it is killed.
	hookKillAfter = 10 * time.Second
	// lifecycleListening says whether something listens on a TCP port (a read of the kernel's table, no connection).
	lifecycleListening = listeningOn
)

const (
	lifecycleExecTimeout = 15 * time.Second
	lifecycleMaxOutLine  = 4096
	lifecycleMaxOutBytes = 4 << 20
	maxLifecycleStreams  = 8
	// minSecretLen is the shortest value that is taken out of the output (as the daemon does): a short value would make a mess of the text.
	minSecretLen = 8
	redacted     = "***"
	maxHookFile  = 1 << 20
)

var lifecycleStreams atomic.Int32

// hookMu lets one hook run at a time: a second request waits for the first (and the first start finds its mark).
var hookMu sync.Mutex

func lifecycleFeatures() []string { return []string{api.CapLifecycle, api.CapLifecycleApply} }

func markPath(name string) string { return filepath.Join(lifecycleStateDir, name) }

func firstStartDone() bool {
	_, err := os.Stat(markPath("first-start.done"))
	return err == nil
}

// firstStartFailure is the sentence the last failed first start left, "" when there is none.
func firstStartFailure() string {
	b, err := os.ReadFile(markPath("first-start.failed"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func serveLifecycle(st *mux.Stream, logf func(string, ...any)) {
	defer func() { _ = st.Close() }()
	br := bufio.NewReaderSize(st, 64<<10)
	say := func(ev api.LifecycleEvent) error {
		b, _ := json.Marshal(ev)
		_, err := st.Write(append(b, '\n'))
		return err
	}
	line, err := readLimitedLine(br, api.MaxLifecycleOpen)
	if err != nil {
		logf("lifecycle: reading the open request: %v", err)
		return
	}
	var open api.LifecycleOpen
	if err := json.Unmarshal(line, &open); err != nil || open.V != api.LifecycleProto {
		_ = say(api.LifecycleEvent{Unsupported: "this agent does not speak that version of the lifecycle protocol"})
		lingerLogs(st, br)
		return
	}
	if lifecycleStreams.Add(1) > maxLifecycleStreams {
		lifecycleStreams.Add(-1)
		_ = say(api.LifecycleEvent{Unsupported: "too many lifecycle streams are open on this machine"})
		lingerLogs(st, br)
		return
	}
	defer lifecycleStreams.Add(-1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // the end of the host's side ends the work
		defer wg.Done()
		defer cancel()
		_, _ = io.Copy(io.Discard, br)
	}()
	switch {
	case open.Mode == api.LifecycleModeHook && open.Hook != nil:
		runHook(ctx, open.Hook, say, logf)
	case open.Mode == api.LifecycleModeWatch && open.Ready != nil:
		p := newLifecycleProbe(open.Ready)
		if open.Ready.Unit != "" && len(open.Ready.Restart) > 0 {
			spec := pendingSpec{Unit: open.Ready.Unit, Names: open.Ready.Restart, Params: open.Ready.ParametersDir}
			if err := spec.valid(); err != nil {
				_ = say(api.LifecycleEvent{Unsupported: "the watch's request is not valid: " + err.Error()})
				break
			}
			p.pending = func(ctx context.Context) []string { return currentPending(ctx, spec) }
		}
		if err := watchLifecycle(ctx, p, lifecycleEvery, lifecycleRefresh, func(r api.LifecycleReport) error {
			return say(api.LifecycleEvent{State: &r})
		}); err != nil && ctx.Err() == nil {
			logf("lifecycle: %v", err)
		}
	case open.Mode == api.LifecycleModeRestart && open.Restart != nil:
		runRestart(ctx, open.Restart, say, logf)
	case open.Mode == api.LifecycleModeState && open.Restart != nil:
		runState(ctx, open.Restart, say)
	default:
		_ = say(api.LifecycleEvent{Unsupported: "the lifecycle request has no hook or ready, or a mode this agent does not know"})
	}
	cancel()
	_ = st.CloseWrite()
	wg.Wait()
}

// readLimitedLine reads one line of at most max bytes.
func readLimitedLine(br *bufio.Reader, max int) ([]byte, error) {
	var out []byte
	for {
		chunk, err := br.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > max {
			return nil, errors.New("a line over the limit")
		}
		if err == nil {
			return out, nil
		}
		if err != bufio.ErrBufferFull {
			return nil, err
		}
	}
}

// --- The hooks --------------------------------------------------------------------------------------------------------------------

// lineSender turns what a hook writes into lines of the stream. A line is cut at lifecycleMaxOutLine; the whole output is limited; clean
// takes the secrets of the machine out of every line first. It is safe for the two streams of a process (standard output and error).
type lineSender struct {
	mu    sync.Mutex
	say   func(api.LifecycleEvent) error
	clean func(string) string
	buf   []byte
	total int
	cut   bool
	err   error
}

func (l *lineSender) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(p)
	l.total += n
	if l.total > lifecycleMaxOutBytes {
		if !l.cut {
			l.cut = true
			l.err = l.say(api.LifecycleEvent{Out: "[the output is over the limit and is cut here]"})
		}
		return n, nil
	}
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			if len(l.buf) > lifecycleMaxOutLine {
				l.send(string(l.buf[:lifecycleMaxOutLine]))
				l.buf = l.buf[lifecycleMaxOutLine:]
				continue
			}
			return n, nil
		}
		l.send(string(l.buf[:i]))
		l.buf = l.buf[i+1:]
	}
}

func (l *lineSender) send(s string) {
	s = strings.TrimRight(s, "\r")
	if l.clean != nil {
		s = l.clean(s)
	}
	if len(s) > lifecycleMaxOutLine {
		s = s[:lifecycleMaxOutLine]
	}
	if l.err == nil {
		l.err = l.say(api.LifecycleEvent{Out: s})
	}
}

func (l *lineSender) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buf) > 0 {
		l.send(string(l.buf))
		l.buf = nil
	}
}

// firstStderrLine keeps the first line that is written to it (up to 300 bytes) and passes everything on: the reason of a refusal.
type firstStderrLine struct {
	next io.Writer
	mu   sync.Mutex
	got  []byte
	done bool
}

func (f *firstStderrLine) Write(p []byte) (int, error) {
	f.mu.Lock()
	if !f.done {
		for _, b := range p {
			if b == '\n' {
				if len(bytes.TrimSpace(f.got)) > 0 {
					f.done = true
					break
				}
				f.got = f.got[:0]
				continue
			}
			if len(f.got) < 300 {
				f.got = append(f.got, b)
			}
		}
	}
	f.mu.Unlock()
	return f.next.Write(p)
}

func (f *firstStderrLine) text() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.TrimSpace(string(f.got))
}

var (
	changedNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	hookNameRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// xtraceRe finds a request for a shell trace in a "#!" line: it would print the values of what the hook reads.
	xtraceRe = regexp.MustCompile(`(^|\s)-[A-Za-z]*x[A-Za-z]*(\s|$)|xtrace`)
)

// runHook runs a hook of the box and says how it ended.
func runHook(ctx context.Context, h *api.LifecycleHook, say func(api.LifecycleEvent) error, logf func(string, ...any)) {
	done := func(d api.LifecycleDone) { _ = say(api.LifecycleEvent{Done: &d}) }
	hookMu.Lock()
	defer hookMu.Unlock()
	switch h.Name {
	case api.HookFirstStart, api.HookConfigure:
	case api.HookBackup, api.HookRestore, api.HookUpgrade:
		done(api.LifecycleDone{Error: fmt.Sprintf("this agent does not run the hook %s yet", h.Name)})
		return
	default:
		done(api.LifecycleDone{Error: fmt.Sprintf("%q is not a hook", svcClip(h.Name, 40))})
		return
	}
	first := h.Name == api.HookFirstStart
	if first && firstStartDone() {
		// What the first start published is kept (root only), and said again: the daemon may have stopped before it took the files.
		files, _ := collectPublished(h.Publish)
		done(api.LifecycleDone{OK: true, Skipped: true, Files: files})
		return
	}
	timeout := time.Duration(api.HookTimeout(h.Name, h.TimeoutSeconds)) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	clean := func(s string) string { return s }
	fail := func(msg string) {
		msg = clean(msg)
		if first {
			_ = os.MkdirAll(lifecycleStateDir, 0o700)
			_ = os.WriteFile(markPath("first-start.failed"), []byte(svcClip(msg, 300)+"\n"), 0o600)
		}
		done(api.LifecycleDone{Error: msg})
	}
	if !hookNameRe.MatchString(h.Script) {
		fail(fmt.Sprintf("%q is not the name of a script in %s", svcClip(h.Script, 64), hooksDir))
		return
	}
	dir := filepath.Clean(h.CredentialsDir)
	if !filepath.IsAbs(dir) || dir == "/" {
		fail("the credentials directory is not an absolute path")
		return
	}
	if err := waitForCredentials(ctx, dir, h.Keys, time.Duration(h.WaitSeconds)*time.Second); err != nil {
		fail(err.Error())
		return
	}
	paramsDir := ""
	if h.ParametersDir != "" {
		paramsDir = filepath.Clean(h.ParametersDir)
		if !filepath.IsAbs(paramsDir) || paramsDir == "/" || paramsDir == dir {
			fail("the parameters directory is not an absolute path of its own")
			return
		}
		if err := waitForVolume(ctx, "parameters", paramsDir, h.ParameterKeys, time.Duration(h.WaitSeconds)*time.Second); err != nil {
			fail(err.Error())
			return
		}
	}
	clean = secretCleaner(dir, h.SecretKeys, paramsDir, h.ParameterSecretKeys)
	if len(h.Changed) > 17 {
		fail("a hook is told of at most 17 changed parameters")
		return
	}
	for _, c := range h.Changed {
		if !changedNameRe.MatchString(c) {
			fail(fmt.Sprintf("%q is not a parameter name", svcClip(c, 40)))
			return
		}
	}
	if err := os.MkdirAll(lifecycleStateDir, 0o700); err != nil {
		fail("can't make " + lifecycleStateDir + ": " + err.Error())
		return
	}
	publishDir := ""
	if len(h.Publish) > 0 {
		if len(h.Publish) > api.MaxPublishedFiles {
			fail("the hook publishes too many files")
			return
		}
		for _, k := range h.Publish {
			if k == "" || strings.ContainsAny(k, "/\x00") || k == "." || k == ".." {
				fail(fmt.Sprintf("%q is not a file name to publish", svcClip(k, 64)))
				return
			}
		}
		publishDir = lifecyclePublishDir()
		_ = os.RemoveAll(publishDir) // what an earlier try that failed left
		if err := os.MkdirAll(publishDir, 0o700); err != nil {
			fail("can't make " + publishDir + ": " + err.Error())
			return
		}
	}
	script, err := readHookScript(h.Script)
	if err != nil {
		fail(err.Error())
		return
	}
	spec := pendingSpec{Unit: h.Unit, Names: h.Restart, Params: paramsDir}
	if h.Unit != "" || len(h.Restart) > 0 {
		if err := spec.valid(); err != nil {
			fail("the hook's request is not valid: " + err.Error())
			return
		}
	}
	running := h.Running
	if h.Unit != "" && unitNameRe.MatchString(h.Unit) {
		running = unitIsActive(ctx, h.Unit)
		settleBefore(ctx, spec) // a launch that nobody noted is not what this hook configures
	}
	out := &lineSender{say: say, clean: clean}
	_ = say(api.LifecycleEvent{Out: fmt.Sprintf("Hook %s (%s)", h.Name, svcClip(h.Script, 80))})
	if xtraceRe.MatchString(shebang(script)) {
		_, _ = out.Write([]byte("warning: the #! line of the hook asks for a shell trace (-x), which would print the secrets it reads; the agent ignores the line and runs the script with sh\n"))
	}
	stderr := &firstStderrLine{next: out}
	env := hookEnv(h, dir, paramsDir, publishDir, running)
	code, runErr := runScript(ctx, filepath.Join(lifecycleStateDir, "hook-"+h.Name+".sh"), script, env, out, stderr)
	out.flush()
	switch {
	case runErr == nil:
	case ctx.Err() != nil:
		if errors.Is(context.Cause(ctx), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			fail(fmt.Sprintf("the hook %s did not end in %s and was stopped", h.Name, timeout))
		} else {
			fail(fmt.Sprintf("the hook %s was stopped: %v", h.Name, context.Cause(ctx)))
		}
		return
	case code == api.HookRefused:
		// Looked first, said no, changed nothing: not a failure, and the first start is not marked.
		reason := clean(svcClip(stderr.text(), 300))
		if reason == "" {
			reason = "the hook refused and gave no reason"
		}
		c := code
		done(api.LifecycleDone{Refused: true, Exit: &c, Error: reason})
		return
	case code > 0:
		c := code
		_ = os.MkdirAll(lifecycleStateDir, 0o700)
		msg := clean(fmt.Sprintf("the hook %s failed (exit status %d)", h.Name, code))
		if first {
			_ = os.WriteFile(markPath("first-start.failed"), []byte(svcClip(msg, 300)+"\n"), 0o600)
		}
		done(api.LifecycleDone{Error: msg, Exit: &c})
		return
	default:
		fail(fmt.Sprintf("the hook %s failed: %v", h.Name, runErr))
		return
	}
	files, err := collectPublished(h.Publish)
	if err != nil {
		fail(err.Error())
		return
	}
	zero := 0
	if first {
		if err := os.WriteFile(markPath("first-start.done"), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
			fail("can't write the mark that the first start is done: " + err.Error())
			return
		}
		_ = os.Remove(markPath("first-start.failed"))
	}
	var pending []string
	if h.Name == api.HookFirstStart || h.Name == api.HookConfigure {
		// What the application is launched with next (and, after the first start, with now) is what the parameter files say.
		pending = recordConfigured(ctx, spec, first)
	}
	done(api.LifecycleDone{OK: true, Exit: &zero, Files: files, Pending: pending})
}

// readHookScript reads the script of a hook from the box's hooks directory. The directory is opened as a root: a name that is a link
// out of it, or anything that is not a regular file, is refused. What is read is what runs (a copy), so that a file changed after
// the check is not run instead.
func readHookScript(name string) ([]byte, error) {
	root, err := os.OpenRoot(hooksDir)
	if err != nil {
		return nil, fmt.Errorf("the box has no hooks directory %s (%v): the hook is shipped in the box", hooksDir, errors.Unwrap(err))
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("the box has no hook script %s/%s that the agent may open", hooksDir, name)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s/%s is not a regular file", hooksDir, name)
	}
	if st.Size() > maxHookFile {
		return nil, fmt.Errorf("%s/%s is %d bytes; the most is %d", hooksDir, name, st.Size(), maxHookFile)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxHookFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxHookFile {
		return nil, fmt.Errorf("%s/%s is over %d bytes", hooksDir, name, maxHookFile)
	}
	return b, nil
}

// shebang is the first line of a script when it begins with "#!", else "".
func shebang(script []byte) string {
	if !bytes.HasPrefix(script, []byte("#!")) {
		return ""
	}
	line, _, _ := bytes.Cut(script, []byte("\n"))
	return string(line)
}

// hookEnv is the environment of a hook: the agent's tool environment and what the box and the host name. Only paths and names: no value.
func hookEnv(h *api.LifecycleHook, credDir, paramsDir, publishDir string, running bool) []string {
	env := append(toolEnv(), "DEBIAN_FRONTEND=noninteractive", "WEI_HOOK="+h.Name, "WEI_CREDENTIALS_DIR="+credDir)
	if paramsDir != "" {
		env = append(env, "WEI_PARAMETERS_DIR="+paramsDir)
	}
	if publishDir != "" {
		env = append(env, "WEI_PUBLISH_DIR="+publishDir)
	}
	if h.Name == api.HookFirstStart || h.Name == api.HookConfigure {
		env = append(env, "WEI_CHANGED="+strings.Join(h.Changed, ","))
	}
	if h.Name == api.HookConfigure {
		if running {
			env = append(env, "WEI_RUNNING=1")
		} else {
			env = append(env, "WEI_RUNNING=0")
		}
	}
	if h.Version != "" {
		env = append(env, "WEI_VERSION="+svcClip(h.Version, 64))
	}
	return env
}

// secretCleaner returns a function that takes the values of the machine's secret files (the ones the request names, in the credentials and
// the parameters volume) out of a line. It is a mask of exact values: a secret printed in another encoding is not caught.
func secretCleaner(credDir string, credKeys []string, paramsDir string, paramKeys []string) func(string) string {
	var values []string
	read := func(dir string, keys []string) {
		for _, k := range keys {
			if k == "" || strings.ContainsAny(k, "/\x00") || k == "." || k == ".." || dir == "" {
				continue
			}
			f, err := os.Open(filepath.Join(dir, k))
			if err != nil {
				continue
			}
			b, _ := io.ReadAll(io.LimitReader(f, 64<<10))
			_ = f.Close()
			if v := string(b); len(v) >= minSecretLen {
				values = append(values, v)
			}
		}
	}
	read(credDir, credKeys)
	read(paramsDir, paramKeys)
	return func(s string) string {
		for _, v := range values {
			s = strings.ReplaceAll(s, v, redacted)
		}
		return s
	}
}

// collectPublished reads the files that the hook left in the publish directory, by the names the box listed. A file that is missing or
// too large is an error that names it.
func collectPublished(names []string) (map[string]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	total := 0
	for _, k := range names {
		if k == "" || strings.ContainsAny(k, "/\x00") || k == "." || k == ".." {
			return nil, fmt.Errorf("%q is not a file name to publish", svcClip(k, 64))
		}
		p := filepath.Join(lifecyclePublishDir(), k)
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("the hook did not leave the file %s in $WEI_PUBLISH_DIR (%s)", k, lifecyclePublishDir())
		}
		if st.Size() == 0 || st.Size() > api.MaxPublishedFile {
			return nil, fmt.Errorf("the published file %s has %d bytes; a file is 1 to %d", k, st.Size(), api.MaxPublishedFile)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		total += len(b)
		if total > api.MaxPublishedTotal {
			return nil, errors.New("the published files are over the limit")
		}
		out[k] = string(b)
	}
	return out, nil
}

// lifecyclePublishDir is where a hook leaves what it publishes: a folder of the state directory (api.LifecyclePublishDir by default).
func lifecyclePublishDir() string { return filepath.Join(lifecycleStateDir, "publish") }

func svcClip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// waitForCredentials waits until every key is a file in dir: the volume is projected by the agent when the daemon pushes it.
func waitForCredentials(ctx context.Context, dir string, keys []string, wait time.Duration) error {
	return waitForVolume(ctx, "credentials", dir, keys, wait)
}

// waitForVolume waits for the files of a volume (what is "credentials" or "parameters") to be in the machine.
func waitForVolume(ctx context.Context, what, dir string, keys []string, wait time.Duration) error {
	if wait <= 0 {
		wait = time.Minute
	}
	deadline := time.Now().Add(wait)
	for {
		missing := ""
		for _, k := range keys {
			if k == "" || strings.ContainsAny(k, "/\x00") || k == ".." || k == "." {
				return fmt.Errorf("%q is not a file name of the %s volume", k, what)
			}
			if st, err := os.Stat(filepath.Join(dir, k)); err != nil || !st.Mode().IsRegular() {
				missing = k
				break
			}
		}
		if missing == "" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the %s volume is not in the machine (%s has no file %s) after %s: the volume must be projected before the hook", what, dir, missing, wait)
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// runScript writes the script (the copy the agent read) to a file in the state directory (root only) and runs it, with sh, or as the
// file itself when it has a "#!" line without a request for a trace. It returns the exit status when the process ended by itself, and -1
// when it did not (a signal, a failure to start). When ctx ends the process group gets SIGTERM, and SIGKILL hookKillAfter later.
func runScript(ctx context.Context, file string, script []byte, env []string, stdout, stderr io.Writer) (int, error) {
	if err := os.WriteFile(file, script, 0o700); err != nil {
		return -1, err
	}
	defer func() { _ = os.Remove(file) }()
	var cmd *exec.Cmd
	if sb := shebang(script); sb != "" && !xtraceRe.MatchString(sb) {
		cmd = exec.CommandContext(ctx, file)
	} else {
		sh, err := lookTool("sh")
		if err != nil {
			return -1, err
		}
		cmd = exec.CommandContext(ctx, sh, file)
	}
	cmd.Env = env
	cmd.Dir = "/"
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		pid := cmd.Process.Pid
		time.AfterFunc(hookKillAfter, func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
		return syscall.Kill(-pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = hookKillAfter + 5*time.Second
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), err
	}
	return -1, err
}

// --- The watch ------------------------------------------------------------------------------------------------------------------

// lifecycleProbe reads where an application stands. Its fields are the checks, which the tests replace.
type lifecycleProbe struct {
	ready     api.LifecycleReady
	listening func(port int) (bool, error)
	run       func(ctx context.Context, argv []string, credDir string) error
	unitFail  func(ctx context.Context, unit string) bool
	booted    func() bool
	failure   func() string
	now       func() time.Time
	// pending says which parameters wait for a restart; nil when the box has none that need one.
	pending func(ctx context.Context) []string

	// The state that the checks keep between looks.
	execOK     bool
	execAt     time.Time
	execTries  int
	unitAt     time.Time
	unitFailed bool
}

func newLifecycleProbe(r *api.LifecycleReady) *lifecycleProbe {
	return &lifecycleProbe{ready: *r, listening: lifecycleListening, run: runReadyCommand, unitFail: systemdUnitFailed,
		booted: firstStartDone, failure: firstStartFailure, now: time.Now}
}

// runReadyCommand runs the entry's health command (as root, bounded; its output is not kept beyond a few bytes for the message).
func runReadyCommand(ctx context.Context, argv []string, credDir string) error {
	if len(argv) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, lifecycleExecTimeout)
	defer cancel()
	path, err := lookTool(argv[0])
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, path, argv[1:]...)
	cmd.Env = append(toolEnv(), "WEI_CREDENTIALS_DIR="+credDir)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &limited{w: &buf, n: 512}, &limited{w: &buf, n: 512}
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if s := strings.TrimSpace(buf.String()); s != "" {
			return fmt.Errorf("%v: %s", err, svcClip(s, 200))
		}
		return err
	}
	return nil
}

type limited struct {
	w io.Writer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if l.n > 0 {
		q := p
		if len(q) > l.n {
			q = q[:l.n]
		}
		_, _ = l.w.Write(q)
		l.n -= len(q)
	}
	return len(p), nil
}

func systemdUnitFailed(ctx context.Context, unit string) bool {
	_, err := runCmd(ctx, 5*time.Second, "systemctl", "is-failed", "--quiet", unit)
	return err == nil // is-failed exits 0 when the unit is failed
}

// state works out where the application stands now.
func (p *lifecycleProbe) state(ctx context.Context) api.LifecycleReport {
	starting := func(format string, a ...any) api.LifecycleReport {
		return api.LifecycleReport{State: api.LifecycleStateStarting, Detail: fmt.Sprintf(format, a...)}
	}
	if !p.booted() {
		if f := p.failure(); f != "" {
			return api.LifecycleReport{State: api.LifecycleStateFailed, Detail: f}
		}
		return starting("the first start has not finished")
	}
	now := p.now()
	listening := true
	if p.ready.TCP != 0 {
		ok, err := p.listening(p.ready.TCP)
		if err != nil {
			return starting("the agent can't read the table of listening sockets: %v", err)
		}
		listening = ok
	}
	if !listening {
		p.execOK, p.execTries = false, 0
		if p.ready.Unit != "" && now.Sub(p.unitAt) >= lifecycleUnitEvery {
			p.unitAt = now
			p.unitFailed = p.unitFail(ctx, p.ready.Unit)
		}
		if p.ready.Unit != "" && p.unitFailed {
			return api.LifecycleReport{State: api.LifecycleStateFailed, Detail: fmt.Sprintf("the unit %s has failed and nothing listens on port %d", p.ready.Unit, p.ready.TCP)}
		}
		return starting("nothing listens on port %d yet", p.ready.TCP)
	}
	p.unitFailed = false
	if len(p.ready.Exec) == 0 {
		return api.LifecycleReport{State: api.LifecycleStateReady, Detail: fmt.Sprintf("listening on port %d", p.ready.TCP)}
	}
	if p.ready.TCP == 0 {
		// Nothing to read quietly: the command is the check, run at a slow pace, and remembered in between.
		if p.execAt.IsZero() || now.Sub(p.execAt) >= lifecycleExecEvery {
			p.execAt = now
			p.execOK = p.run(ctx, p.ready.Exec, p.ready.CredentialsDir) == nil
		}
	} else if !p.execOK {
		// Listening, and the command has not succeeded since: asked at a growing pace, so that a service that logs every
		// connection is asked a few times while it starts, and then not at all.
		wait := min(time.Duration(1<<min(p.execTries, 3))*time.Second, lifecycleExecEvery)
		if p.execAt.IsZero() || now.Sub(p.execAt) >= wait {
			p.execAt = now
			err := p.run(ctx, p.ready.Exec, p.ready.CredentialsDir)
			p.execTries++
			if err == nil {
				p.execOK, p.execTries = true, 0
			} else {
				return starting("listening on port %d; the health check has not succeeded yet: %v", p.ready.TCP, svcClip(err.Error(), 200))
			}
		} else {
			return starting("listening on port %d; the health check has not succeeded yet", p.ready.TCP)
		}
	}
	if !p.execOK {
		return starting("the health check has not succeeded yet")
	}
	return api.LifecycleReport{State: api.LifecycleStateReady, Detail: "answers its health check"}
}

// watchLifecycle calls send with the state at once, then whenever it changed, and with the same state again when refresh has passed
// since the last time. It returns when ctx ends or send fails.
func watchLifecycle(ctx context.Context, p *lifecycleProbe, every, refresh time.Duration, send func(api.LifecycleReport) error) error {
	var prev api.LifecycleReport
	var sentAt time.Time
	first := true
	tick := time.NewTimer(0)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		st := p.state(ctx)
		if p.pending != nil {
			st.Pending = p.pending(ctx)
		}
		if first || !st.Same(prev) || time.Since(sentAt) >= refresh || p.pending != nil && !slices.Equal(st.Pending, toldPending()) {
			if err := send(st); err != nil {
				return err
			}
			noteTold(st.Pending)
			prev, sentAt, first = st, time.Now(), false
		}
		tick.Reset(every)
	}
}
