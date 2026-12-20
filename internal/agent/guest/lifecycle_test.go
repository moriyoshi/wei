//go:build !windows

package guest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// hookDirs points the agent's marks and the box's hooks directory at temporary directories for a test, and makes a directory for the credentials.
func hookDirs(t *testing.T) (state, creds string) {
	t.Helper()
	oldState, oldHooks, oldKill := lifecycleStateDir, hooksDir, hookKillAfter
	state = filepath.Join(t.TempDir(), "lifecycle")
	lifecycleStateDir = state
	hooksDir = t.TempDir()
	hookKillAfter = 300 * time.Millisecond
	t.Cleanup(func() { lifecycleStateDir, hooksDir, hookKillAfter = oldState, oldHooks, oldKill })
	creds = t.TempDir()
	return state, creds
}

// writeHook puts a script in the box's hooks directory, as the build does (0700).
func writeHook(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(hooksDir, name), []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
}

func lifecycleSession(t *testing.T) *mux.Session {
	t.Helper()
	guestIn, hostIn := io.Pipe()
	guestOut, hostOut := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunMux(ctx, guestIn, nopWriteCloser{hostOut}, MuxOptions{Version: "t",
			Dial: func() (net.Conn, error) { return nil, errors.New("no agent in this test") }})
		hostOut.Close()
		close(done)
	}()
	sess, err := mux.Client(guestOut, hostIn, closerOf(hostIn), mux.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if !api.HasCapability(sess.Peer.Features, api.CapLifecycle) {
		t.Fatalf("the program does not offer the lifecycle capability: %v", sess.Peer.Features)
	}
	t.Cleanup(func() { sess.Close(); cancel(); <-done })
	return sess
}

// hookOn opens a hook stream and returns the output lines and how it ended.
func hookOn(t *testing.T, sess *mux.Session, h api.LifecycleHook) (out []string, done *api.LifecycleDone) {
	t.Helper()
	st, err := sess.Open(context.Background(), api.MuxTargetLifecycle)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	b, _ := json.Marshal(api.LifecycleOpen{V: api.LifecycleProto, Mode: api.LifecycleModeHook, Hook: &h})
	if _, err := st.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReaderSize(st, 1<<20)
	for {
		_ = st.SetReadDeadline(time.Now().Add(30 * time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatalf("reading: %v (output so far %q)", err, out)
		}
		var ev api.LifecycleEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Unsupported != "" {
			t.Fatalf("unsupported: %s", ev.Unsupported)
		}
		if ev.Out != "" {
			out = append(out, ev.Out)
		}
		if ev.Done != nil {
			return out, ev.Done
		}
	}
}

// start is a first_start request for the script, with the credentials in creds.
func start(creds, script string) api.LifecycleHook {
	return api.LifecycleHook{Name: api.HookFirstStart, Script: script, CredentialsDir: creds, Keys: []string{"password"}, WaitSeconds: 5, TimeoutSeconds: 30}
}

func withPassword(t *testing.T, creds string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(creds, "password"), []byte("S3CRETvalue99"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTheFirstStartRunsTheBoxsScriptOnceReadsTheCredentialsAndStreamsItsOutput(t *testing.T) {
	state, creds := hookDirs(t)
	withPassword(t, creds)
	target := filepath.Join(t.TempDir(), "role")
	writeHook(t, "first-start.sh", "echo one says hi\necho \"role is $(cat \"$WEI_CREDENTIALS_DIR/password\")\" > "+target+"\necho \"hook=$WEI_HOOK version=$WEI_VERSION changed=[$WEI_CHANGED] running=[$WEI_RUNNING]\"\necho oops >&2\n")
	sess := lifecycleSession(t)
	h := start(creds, "first-start.sh")
	h.Version, h.Changed = "17", []string{"database", "user"}
	out, done := hookOn(t, sess, h)
	if !done.OK || done.Skipped || done.Exit == nil || *done.Exit != 0 {
		t.Fatalf("done: %+v", done)
	}
	text := strings.Join(out, "\n")
	for _, want := range []string{"Hook first_start (first-start.sh)", "one says hi", "hook=first_start version=17 changed=[database,user] running=[]", "oops"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in the output %q", want, text)
		}
	}
	if b, _ := os.ReadFile(target); strings.TrimSpace(string(b)) != "role is S3CRETvalue99" {
		t.Errorf("the script did not read the credentials: %q", b)
	}
	if _, err := os.Stat(filepath.Join(state, "first-start.done")); err != nil {
		t.Errorf("no mark: %v", err)
	}
	if es, _ := os.ReadDir(state); len(es) != 1 {
		t.Errorf("the state directory holds more than the mark (the script's copy is removed): %v", es)
	}
	// A second request finds the mark and runs nothing.
	os.Remove(target)
	out, done = hookOn(t, sess, h)
	if !done.OK || !done.Skipped || len(out) != 0 {
		t.Fatalf("again: %+v %q", done, out)
	}
	if _, err := os.Stat(target); err == nil {
		t.Error("the script ran a second time")
	}
}

func TestAHookEndingWithAnotherStatusFailsAndSaysItsExitCode(t *testing.T) {
	state, creds := hookDirs(t)
	withPassword(t, creds)
	writeHook(t, "first-start.sh", "echo before\nexit 7\n")
	sess := lifecycleSession(t)
	_, done := hookOn(t, sess, start(creds, "first-start.sh"))
	if done.OK || done.Refused || done.Exit == nil || *done.Exit != 7 || !strings.Contains(done.Error, "first_start") || !strings.Contains(done.Error, "exit status 7") {
		t.Fatalf("done: %+v", done)
	}
	if _, err := os.Stat(filepath.Join(state, "first-start.done")); err == nil {
		t.Error("a failed first start left the done mark")
	}
	if b, _ := os.ReadFile(filepath.Join(state, "first-start.failed")); !strings.Contains(string(b), "exit status 7") {
		t.Errorf("failure mark: %q", b)
	}
	// It is run again by the next request, and a success clears the failure.
	writeHook(t, "first-start.sh", "true\n")
	if _, done = hookOn(t, sess, start(creds, "first-start.sh")); !done.OK {
		t.Fatalf("%+v", done)
	}
	if _, err := os.Stat(filepath.Join(state, "first-start.failed")); err == nil {
		t.Error("the failure mark stayed after a success")
	}
}

// Exit status 3 is a refusal: the hook looked first and says no, so nothing was changed. It is not a failure (no failed mark, the application
// is not shown failing), the first line of standard error is the reason, and the next request runs the hook again.
func TestAHookThatExitsWithThreeRefusesAndChangesNothing(t *testing.T) {
	state, creds := hookDirs(t)
	withPassword(t, creds)
	writeHook(t, "first-start.sh", "echo looking\necho \"the group vagrant does not exist\" >&2\necho \"and more\" >&2\nexit 3\n")
	sess := lifecycleSession(t)
	out, done := hookOn(t, sess, start(creds, "first-start.sh"))
	if done.OK || !done.Refused || done.Exit == nil || *done.Exit != 3 || done.Error != "the group vagrant does not exist" {
		t.Fatalf("done: %+v", done)
	}
	if !strings.Contains(strings.Join(out, "\n"), "looking") {
		t.Errorf("the output is still streamed: %q", out)
	}
	for _, m := range []string{"first-start.done", "first-start.failed"} {
		if _, err := os.Stat(filepath.Join(state, m)); err == nil {
			t.Errorf("a refusal left the mark %s", m)
		}
	}
	// A reason with a secret is cleaned like any line.
	writeHook(t, "first-start.sh", "echo \"no: $(cat \"$WEI_CREDENTIALS_DIR/password\") is taken\" >&2\nexit 3\n")
	h := start(creds, "first-start.sh")
	h.SecretKeys = []string{"password"}
	if _, done = hookOn(t, sess, h); !done.Refused || strings.Contains(done.Error, "S3CRET") || !strings.Contains(done.Error, "no: *** is taken") {
		t.Errorf("%+v", done)
	}
	// And a hook that refuses with no word says so.
	writeHook(t, "first-start.sh", "exit 3\n")
	if _, done = hookOn(t, sess, start(creds, "first-start.sh")); !done.Refused || !strings.Contains(done.Error, "no reason") {
		t.Errorf("%+v", done)
	}
}

func TestAConfigureHookRunsEveryTimeLeavesNoMarkAndIsToldWhatChanged(t *testing.T) {
	state, creds := hookDirs(t)
	withPassword(t, creds)
	log := filepath.Join(t.TempDir(), "log")
	writeHook(t, "configure.sh", "echo \"$WEI_HOOK $WEI_CHANGED $WEI_RUNNING\" >> "+log+"\n")
	sess := lifecycleSession(t)
	h := start(creds, "configure.sh")
	h.Name, h.Changed, h.Running = api.HookConfigure, []string{"kubeconfig_mode"}, true
	for i := 0; i < 2; i++ {
		if _, done := hookOn(t, sess, h); !done.OK || done.Skipped {
			t.Fatalf("%d: %+v", i, done)
		}
	}
	if b, _ := os.ReadFile(log); string(b) != "configure kubeconfig_mode 1\nconfigure kubeconfig_mode 1\n" {
		t.Errorf("%q", b)
	}
	if es, _ := os.ReadDir(state); len(es) != 0 {
		t.Errorf("a configure hook left marks: %v", es)
	}
	// A name that is not a parameter is refused before anything runs.
	h.Changed = []string{"../etc"}
	if _, done := hookOn(t, sess, h); done.OK || !strings.Contains(done.Error, "not a parameter name") {
		t.Errorf("%+v", done)
	}
}

func TestTheHooksThatNothingRunsYetAreRefusedByName(t *testing.T) {
	_, creds := hookDirs(t)
	withPassword(t, creds)
	writeHook(t, "b.sh", "touch /nonexistent/never\n")
	sess := lifecycleSession(t)
	for _, name := range []string{api.HookBackup, api.HookRestore, api.HookUpgrade, "reboot", ""} {
		h := start(creds, "b.sh")
		h.Name = name
		if _, done := hookOn(t, sess, h); done.OK || done.Exit != nil || !strings.Contains(done.Error, name) && name != "" {
			t.Errorf("%q: %+v", name, done)
		}
	}
}

// The timeout is the hook's, clamped: the process group gets SIGTERM, and SIGKILL when it does not leave.
func TestAHookThatRunsPastItsTimeoutIsStoppedAndThenKilled(t *testing.T) {
	state, creds := hookDirs(t)
	withPassword(t, creds)
	pidFile := filepath.Join(t.TempDir(), "pid")
	// It ignores SIGTERM, as does the sleep it starts: only SIGKILL stops the group.
	writeHook(t, "first-start.sh", "trap '' TERM\necho $$ > "+pidFile+"\nsleep 60\n")
	h := start(creds, "first-start.sh")
	h.TimeoutSeconds = 1
	began := time.Now()
	_, done := hookOn(t, lifecycleSession(t), h)
	if done.OK || done.Exit != nil || !strings.Contains(done.Error, "did not end in 1s") {
		t.Fatalf("%+v", done)
	}
	if took := time.Since(began); took < time.Second || took > 15*time.Second {
		t.Errorf("it took %s", took)
	}
	if b, _ := os.ReadFile(filepath.Join(state, "first-start.failed")); !strings.Contains(string(b), "did not end") {
		t.Errorf("failure mark: %q", b)
	}
	raw, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	if pid <= 1 {
		t.Fatalf("pid %q", raw)
	}
	for i := 0; ; i++ {
		if err := syscall.Kill(pid, 0); err != nil {
			break
		}
		if i > 200 {
			t.Fatalf("the hook (pid %d) still runs", pid)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestTheTimeoutIsClampedByTheHook(t *testing.T) {
	for _, c := range []struct {
		hook     string
		declared int
		want     int
	}{
		{api.HookFirstStart, 0, 900}, {api.HookFirstStart, 60, 60}, {api.HookFirstStart, 99999, 3600},
		{api.HookConfigure, 0, 120}, {api.HookConfigure, 600, 600}, {api.HookConfigure, 601, 600},
		{api.HookBackup, 0, 1800}, {api.HookRestore, 7201, 7200}, {api.HookUpgrade, -5, 1800},
	} {
		if got := api.HookTimeout(c.hook, c.declared); got != c.want {
			t.Errorf("%s %d: %d, want %d", c.hook, c.declared, got, c.want)
		}
	}
}

// The script is the box's own file, opened through the hooks directory as a root: a name that is a path, a link out of the directory, a
// directory and a missing file are refused, and a link that stays inside is fine.
func TestTheScriptIsOnlyAFileOfTheBoxsHooksDirectory(t *testing.T) {
	_, creds := hookDirs(t)
	withPassword(t, creds)
	outside := filepath.Join(t.TempDir(), "evil.sh")
	if err := os.WriteFile(outside, []byte("touch "+outside+".ran\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(hooksDir, "out.sh")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(hooksDir, "abs.sh")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(hooksDir, "dir.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeHook(t, "real.sh", "echo real\n")
	if err := os.Symlink("real.sh", filepath.Join(hooksDir, "link.sh")); err != nil {
		t.Fatal(err)
	}
	sess := lifecycleSession(t)
	for _, name := range []string{"../evil.sh", "a/b.sh", "/etc/passwd", ".hidden", "", "out.sh", "abs.sh", "dir.sh", "missing.sh", strings.Repeat("a", 65)} {
		if _, done := hookOn(t, sess, start(creds, name)); done.OK {
			t.Errorf("%q was run: %+v", name, done)
		}
	}
	if _, err := os.Stat(outside + ".ran"); err == nil {
		t.Error("a script outside the hooks directory ran")
	}
	if out, done := hookOn(t, sess, start(creds, "link.sh")); !done.OK || !strings.Contains(strings.Join(out, "\n"), "real") {
		t.Errorf("a link that stays inside: %+v %q", done, out)
	}
}

// What runs is what was read: a script that is replaced after the agent opened it is not the one that runs (the agent runs its own copy).
func TestTheAgentRunsACopyOfWhatItRead(t *testing.T) {
	_, creds := hookDirs(t)
	withPassword(t, creds)
	writeHook(t, "first-start.sh", "echo the first text\n")
	script, err := readHookScript("first-start.sh")
	if err != nil {
		t.Fatal(err)
	}
	writeHook(t, "first-start.sh", "echo the second text\n")
	if err := os.MkdirAll(lifecycleStateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	code, err := runScript(context.Background(), filepath.Join(lifecycleStateDir, "copy.sh"), script, os.Environ(), &out, &out)
	if err != nil || code != 0 || strings.TrimSpace(out.String()) != "the first text" {
		t.Fatalf("%d %v %q", code, err, out.String())
	}
}

// A "#!" line is the author's choice of interpreter: the agent runs it as the file; but one that asks for a shell trace would print what
// the hook reads, so the agent says so and runs the script with sh instead.
func TestAShebangIsHonouredUnlessItAsksForATrace(t *testing.T) {
	_, creds := hookDirs(t)
	withPassword(t, creds)
	sess := lifecycleSession(t)
	writeHook(t, "first-start.sh", "#!/bin/sh -e\nfalse\necho after\n")
	out, done := hookOn(t, sess, start(creds, "first-start.sh"))
	if done.OK || strings.Contains(strings.Join(out, "\n"), "after") {
		t.Errorf("the interpreter line (-e) was not honoured: %+v %q", done, out)
	}
	for _, line := range []string{"#!/bin/sh -x", "#!/bin/sh -ex", "#!/bin/sh -o xtrace"} {
		writeHook(t, "first-start.sh", line+"\necho \"secret=$(cat \"$WEI_CREDENTIALS_DIR/password\")\"\n")
		h := start(creds, "first-start.sh")
		h.SecretKeys = []string{"password"}
		out, done = hookOn(t, sess, h)
		text := strings.Join(out, "\n")
		if !done.OK || !strings.Contains(text, "warning: the #! line") || strings.Contains(text, "+ echo") || strings.Contains(text, "S3CRET") || !strings.Contains(text, "secret=***") {
			t.Errorf("%s: %+v %q", line, done, text)
		}
		os.Remove(filepath.Join(lifecycleStateDir, "first-start.done"))
	}
}

// The output is cleaned of the machine's secrets, by the agent, before a line leaves it. It is a mask of exact values: a secret printed in
// another encoding is not caught, and this test says so.
func TestTheOutputIsCleanedOfTheMachinesSecrets(t *testing.T) {
	_, creds := hookDirs(t)
	params := t.TempDir()
	withPassword(t, creds)
	if err := os.WriteFile(filepath.Join(creds, "host"), []byte("db-1.incus-host"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(params, "licence"), []byte("LICENCE-KEY-0001"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(params, "short"), []byte("abc"), 0o400); err != nil {
		t.Fatal(err)
	}
	writeHook(t, "first-start.sh", `p=$(cat "$WEI_CREDENTIALS_DIR/password"); l=$(cat "$WEI_PARAMETERS_DIR/licence")
echo "password=$p licence=$l host=$(cat "$WEI_CREDENTIALS_DIR/host") short=$(cat "$WEI_PARAMETERS_DIR/short")"
echo "twice: $p$p" >&2
echo "b64: $(printf %s "$p" | base64)"
echo "upper: $(printf %s "$p" | tr a-z A-Z)"
`)
	h := start(creds, "first-start.sh")
	h.ParametersDir, h.ParameterKeys = params, []string{"licence", "short"}
	h.SecretKeys, h.ParameterSecretKeys = []string{"password"}, []string{"licence", "short"}
	out, done := hookOn(t, lifecycleSession(t), h)
	text := strings.Join(out, "\n")
	if !done.OK {
		t.Fatalf("%+v", done)
	}
	for _, want := range []string{"password=*** licence=*** host=db-1.incus-host short=abc", "twice: ******"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in %q", want, text)
		}
	}
	for _, leaked := range []string{"S3CRETvalue99", "LICENCE-KEY-0001"} {
		if strings.Contains(text, leaked) {
			t.Errorf("the output has %s: %q", leaked, text)
		}
	}
	// Documented gap: another encoding of the secret goes through (the author's guide says: never echo a secret).
	if !strings.Contains(text, "b64: UzNDUkVU") || !strings.Contains(text, "upper: S3CRETVALUE99") {
		t.Errorf("the encodings the mask does not catch changed: %q", text)
	}
}

func TestAHookRunsOneAtATime(t *testing.T) {
	_, creds := hookDirs(t)
	withPassword(t, creds)
	log := filepath.Join(t.TempDir(), "log")
	writeHook(t, "a.sh", "echo a-start >> "+log+"\nsleep 0.5\necho a-end >> "+log+"\n")
	writeHook(t, "b.sh", "echo b-start >> "+log+"\necho b-end >> "+log+"\n")
	sess := lifecycleSession(t)
	var wg sync.WaitGroup
	run := func(script string) {
		defer wg.Done()
		h := start(creds, script)
		h.Name = api.HookConfigure
		if _, done := hookOn(t, sess, h); !done.OK {
			t.Errorf("%s: %+v", script, done)
		}
	}
	wg.Add(1)
	go run("a.sh")
	for i := 0; i < 200; i++ { // a has begun
		if b, _ := os.ReadFile(log); len(b) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	wg.Add(1)
	go run("b.sh")
	wg.Wait()
	if b, _ := os.ReadFile(log); string(b) != "a-start\na-end\nb-start\nb-end\n" {
		t.Errorf("the hooks ran together: %q", b)
	}
}

func TestTheOutputOfAHookIsBounded(t *testing.T) {
	_, creds := hookDirs(t)
	withPassword(t, creds)
	writeHook(t, "first-start.sh", "head -c 6000 /dev/zero | tr '\\0' 'x'; echo\nhead -c 5000000 /dev/zero | tr '\\0' 'y' | fold -w 100\necho end\n")
	out, done := hookOn(t, lifecycleSession(t), start(creds, "first-start.sh"))
	if !done.OK {
		t.Fatalf("%+v", done)
	}
	long, total := 0, 0
	cut := false
	for _, l := range out {
		total += len(l) + 1
		long = max(long, len(l))
		if strings.Contains(l, "over the limit") {
			cut = true
		}
	}
	if long > 4096 || !cut || total > 5<<20 {
		t.Errorf("longest line %d, cut %v, total %d", long, cut, total)
	}
}

func TestTheFirstStartWaitsForTheCredentialsAndGivesUp(t *testing.T) {
	_, creds := hookDirs(t)
	writeHook(t, "first-start.sh", "true\n")
	sess := lifecycleSession(t)
	go func() {
		time.Sleep(400 * time.Millisecond)
		os.WriteFile(filepath.Join(creds, "password"), []byte("late"), 0o600)
	}()
	h := start(creds, "first-start.sh")
	h.WaitSeconds = 10
	if _, done := hookOn(t, sess, h); !done.OK {
		t.Fatalf("it did not wait: %+v", done)
	}
	// With the mark removed, a volume that never comes is a failure that says so.
	os.Remove(filepath.Join(lifecycleStateDir, "first-start.done"))
	h = start(filepath.Join(creds, "nowhere"), "first-start.sh")
	h.WaitSeconds = 1
	if _, done := hookOn(t, sess, h); done.OK || !strings.Contains(done.Error, "not in the machine") {
		t.Fatalf("%+v", done)
	}
}

func TestTheHookRefusesWhatIsNotAPath(t *testing.T) {
	_, creds := hookDirs(t)
	writeHook(t, "first-start.sh", "true\n")
	sess := lifecycleSession(t)
	for _, c := range []api.LifecycleHook{
		{Name: api.HookFirstStart, Script: "first-start.sh", CredentialsDir: "relative"},
		{Name: api.HookFirstStart, Script: "first-start.sh", CredentialsDir: "/"},
		{Name: api.HookFirstStart, Script: "first-start.sh", CredentialsDir: creds, Keys: []string{"../x"}, WaitSeconds: 1},
		{Name: api.HookFirstStart, CredentialsDir: creds},
		{Name: api.HookFirstStart, Script: "first-start.sh", CredentialsDir: creds, ParametersDir: "/", WaitSeconds: 1},
	} {
		if _, done := hookOn(t, sess, c); done.OK {
			t.Errorf("%+v was run", c)
		}
	}
}

func TestACancelledHookKillsItsScript(t *testing.T) {
	_, creds := hookDirs(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	writeHook(t, "first-start.sh", "echo $$ > "+pidFile+"\nsleep 60\n")
	sess := lifecycleSession(t)
	st, err := sess.Open(context.Background(), api.MuxTargetLifecycle)
	if err != nil {
		t.Fatal(err)
	}
	h := api.LifecycleHook{Name: api.HookFirstStart, Script: "first-start.sh", CredentialsDir: creds, WaitSeconds: 1, TimeoutSeconds: 60}
	b, _ := json.Marshal(api.LifecycleOpen{V: api.LifecycleProto, Mode: api.LifecycleModeHook, Hook: &h})
	st.Write(append(b, '\n'))
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(pidFile); err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	st.Close()
	for i := 0; i < 500 && lifecycleStreams.Load() != 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if n := lifecycleStreams.Load(); n != 0 {
		t.Fatalf("%d lifecycle streams still run after the host closed the stream", n)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	if pid <= 1 {
		t.Fatalf("pid %q", raw)
	}
	for i := 0; i < 200; i++ {
		if err := syscall.Kill(pid, 0); err != nil {
			return // gone
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Errorf("the script (pid %d) still runs after the host closed the stream", pid)
}

func TestAHookPublishesTheFilesTheBoxListsAndNothingElse(t *testing.T) {
	state, creds := hookDirs(t)
	withPassword(t, creds)
	writeHook(t, "first-start.sh", "echo \"made in $WEI_PUBLISH_DIR\"\nprintf 'server: https://k.incus:6443\\n' > \"$WEI_PUBLISH_DIR/kubeconfig\"\nprintf 'x' > \"$WEI_PUBLISH_DIR/other\"\n")
	sess := lifecycleSession(t)
	h := start(creds, "first-start.sh")
	h.Publish = []string{"kubeconfig"}
	out, done := hookOn(t, sess, h)
	if !done.OK || done.Skipped {
		t.Fatalf("done: %+v", done)
	}
	if len(done.Files) != 1 || done.Files["kubeconfig"] != "server: https://k.incus:6443\n" {
		t.Errorf("files: %v", done.Files)
	}
	if !strings.Contains(strings.Join(out, "\n"), "made in "+filepath.Join(state, "publish")) {
		t.Errorf("the script is not told where to publish: %q", out)
	}
	if st, err := os.Stat(filepath.Join(state, "publish")); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("the publish folder is for root only: %v %v", st, err)
	}
	// Said again with the mark: the daemon may have stopped before it took the files.
	_, done = hookOn(t, sess, h)
	if !done.OK || !done.Skipped || done.Files["kubeconfig"] == "" {
		t.Errorf("again: %+v", done)
	}
	// A name that is a path is refused before anything runs.
	hookDirs(t)
	writeHook(t, "first-start.sh", "true\n")
	h.Publish = []string{"../x"}
	if _, done = hookOn(t, lifecycleSession(t), h); done.OK || !strings.Contains(done.Error, "not a file name") {
		t.Errorf("a path: %+v", done)
	}
}

func TestAHookThatDoesNotLeaveAListedFileFails(t *testing.T) {
	_, creds := hookDirs(t)
	withPassword(t, creds)
	writeHook(t, "first-start.sh", "true\n")
	h := start(creds, "first-start.sh")
	h.Publish = []string{"kubeconfig"}
	if _, done := hookOn(t, lifecycleSession(t), h); done.OK || !strings.Contains(done.Error, "kubeconfig") {
		t.Errorf("%+v", done)
	}
}

// A box with parameters: the hook waits for the parameters volume as for the credentials, reads its files from $WEI_PARAMETERS_DIR, and a
// directory that is missing or is the credentials' own fails it.
func TestTheHookGetsTheParametersDirectory(t *testing.T) {
	state, creds := hookDirs(t)
	params := t.TempDir()
	withPassword(t, creds)
	if err := os.WriteFile(filepath.Join(params, "database"), []byte("shop"), 0o400); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "got")
	writeHook(t, "first-start.sh", "printf '%s' \"$(cat \"$WEI_PARAMETERS_DIR/database\")\" > "+target+"\n")
	h := start(creds, "first-start.sh")
	h.ParametersDir, h.ParameterKeys = params, []string{"database"}
	if _, done := hookOn(t, lifecycleSession(t), h); !done.OK {
		t.Fatalf("%+v", done)
	}
	if b, _ := os.ReadFile(target); string(b) != "shop" {
		t.Errorf("the script read %q from its parameters directory", b)
	}
	if _, err := os.Stat(filepath.Join(state, "first-start.done")); err != nil {
		t.Error(err)
	}
	// The files are waited for; a directory without them fails the hook, naming the parameters volume.
	command := func(dir string, keys []string) *api.LifecycleDone {
		os.Remove(filepath.Join(lifecycleStateDir, "first-start.done"))
		h := start(creds, "first-start.sh")
		h.ParametersDir, h.ParameterKeys, h.WaitSeconds = dir, keys, 1
		_, done := hookOn(t, lifecycleSession(t), h)
		return done
	}
	if done := command(filepath.Join(t.TempDir(), "nowhere"), []string{"database"}); done.OK || !strings.Contains(done.Error, "parameters volume is not in the machine") {
		t.Errorf("%+v", done)
	}
	if done := command(creds, nil); done.OK || !strings.Contains(done.Error, "parameters directory") {
		t.Errorf("the credentials directory is not the parameters directory: %+v", done)
	}
	if done := command("relative", nil); done.OK {
		t.Errorf("a relative path is taken: %+v", done)
	}
}

// --- the watch ---------------------------------------------------------------------------------------------------------------

type fakeApp struct {
	mu        sync.Mutex
	listening bool
	execErr   error
	runs      int
	booted    bool
	failure   string
	unitBad   bool
	unitCalls int
	clock     time.Time
}

func (f *fakeApp) set(fn func(*fakeApp)) { f.mu.Lock(); fn(f); f.mu.Unlock() }

func (f *fakeApp) probe(r api.LifecycleReady) *lifecycleProbe {
	f.clock = time.Unix(1_000_000, 0)
	return &lifecycleProbe{ready: r,
		listening: func(int) (bool, error) { f.mu.Lock(); defer f.mu.Unlock(); return f.listening, nil },
		run: func(context.Context, []string, string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.runs++
			return f.execErr
		},
		unitFail: func(context.Context, string) bool { f.mu.Lock(); defer f.mu.Unlock(); f.unitCalls++; return f.unitBad },
		booted:   func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.booted },
		failure:  func() string { f.mu.Lock(); defer f.mu.Unlock(); return f.failure },
		now:      func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.clock },
	}
}

func (f *fakeApp) advance(d time.Duration) {
	f.set(func(f *fakeApp) { f.clock = f.clock.Add(d) })
}

func TestAServiceIsStartingUntilTheFirstStartIsDoneAndFailedWhenItFailed(t *testing.T) {
	f := &fakeApp{}
	p := f.probe(api.LifecycleReady{TCP: 5432})
	if st := p.state(context.Background()); st.State != api.LifecycleStateStarting || !strings.Contains(st.Detail, "first start") {
		t.Fatalf("%+v", st)
	}
	f.set(func(f *fakeApp) { f.failure = "the hook first_start failed" })
	if st := p.state(context.Background()); st.State != api.LifecycleStateFailed || !strings.Contains(st.Detail, "first_start") {
		t.Fatalf("%+v", st)
	}
	f.set(func(f *fakeApp) { f.failure, f.booted = "", true })
	if st := p.state(context.Background()); st.State != api.LifecycleStateStarting || !strings.Contains(st.Detail, "5432") {
		t.Fatalf("%+v", st)
	}
	f.set(func(f *fakeApp) { f.listening = true })
	if st := p.state(context.Background()); st.State != api.LifecycleStateReady {
		t.Fatalf("%+v", st)
	}
}

func TestTheHealthCommandRunsOnlyWhileTheServiceListensAndHasNotAnswered(t *testing.T) {
	f := &fakeApp{booted: true}
	p := f.probe(api.LifecycleReady{TCP: 5432, Exec: []string{"pg_isready", "-q"}})
	ctx := context.Background()
	for i := 0; i < 20; i++ { // nothing listens: the command is not run at all
		f.advance(time.Second)
		if st := p.state(ctx); st.State != api.LifecycleStateStarting {
			t.Fatalf("%+v", st)
		}
	}
	if f.runs != 0 {
		t.Fatalf("the command ran %d times while nothing listened", f.runs)
	}
	f.set(func(f *fakeApp) { f.listening, f.execErr = true, errors.New("no response") })
	for i := 0; i < 60; i++ { // listening but not answering: asked at a slowing pace, not every look
		f.advance(time.Second)
		if st := p.state(ctx); st.State != api.LifecycleStateStarting || !strings.Contains(st.Detail, "health check") {
			t.Fatalf("%+v", st)
		}
	}
	if f.runs < 3 || f.runs > 12 {
		t.Fatalf("the command ran %d times in 60 seconds of an unready service", f.runs)
	}
	f.set(func(f *fakeApp) { f.execErr = nil })
	f.advance(time.Minute)
	if st := p.state(ctx); st.State != api.LifecycleStateReady {
		t.Fatalf("%+v", st)
	}
	runs := f.runs
	for i := 0; i < 200; i++ { // ready: only the socket table is read
		f.advance(5 * time.Second)
		if st := p.state(ctx); st.State != api.LifecycleStateReady {
			t.Fatalf("%+v", st)
		}
	}
	if f.runs != runs {
		t.Fatalf("the command ran %d more times while the service was ready", f.runs-runs)
	}
	// It stops listening: starting again, and the command is asked again when it listens again.
	f.set(func(f *fakeApp) { f.listening = false })
	if st := p.state(ctx); st.State != api.LifecycleStateStarting {
		t.Fatalf("%+v", st)
	}
	f.set(func(f *fakeApp) { f.listening = true })
	if st := p.state(ctx); st.State != api.LifecycleStateReady || f.runs != runs+1 {
		t.Fatalf("%+v runs %d", st, f.runs)
	}
}

func TestAFailedUnitIsFailedAndIsAskedRarely(t *testing.T) {
	f := &fakeApp{booted: true, unitBad: true}
	p := f.probe(api.LifecycleReady{TCP: 6379, Unit: "valkey.service"})
	for i := 0; i < 30; i++ {
		f.advance(5 * time.Second)
		if st := p.state(context.Background()); st.State != api.LifecycleStateFailed || !strings.Contains(st.Detail, "valkey.service") {
			t.Fatalf("%+v", st)
		}
	}
	if f.unitCalls > 12 {
		t.Fatalf("the unit was asked %d times in 150 seconds", f.unitCalls)
	}
}

func TestACommandOnlyServiceIsAskedSlowly(t *testing.T) {
	f := &fakeApp{booted: true}
	p := f.probe(api.LifecycleReady{Exec: []string{"check"}})
	for i := 0; i < 24; i++ {
		f.advance(5 * time.Second)
		if st := p.state(context.Background()); st.State != api.LifecycleStateReady {
			t.Fatalf("%+v", st)
		}
	}
	if f.runs < 3 || f.runs > 6 {
		t.Fatalf("the command ran %d times in two minutes", f.runs)
	}
}

func TestWatchLifecycleSaysTheStateAtOnceThenOnlyChanges(t *testing.T) {
	f := &fakeApp{}
	p := f.probe(api.LifecycleReady{TCP: 80})
	var mu sync.Mutex
	var got []api.LifecycleReport
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchLifecycle(ctx, p, 3*time.Millisecond, time.Hour, func(r api.LifecycleReport) error {
		mu.Lock()
		got = append(got, r)
		mu.Unlock()
		return nil
	})
	wait := func(n int) {
		t.Helper()
		for i := 0; i < 500; i++ {
			mu.Lock()
			l := len(got)
			mu.Unlock()
			if l >= n {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("waiting for %d reports, got %v", n, got)
	}
	wait(1)
	time.Sleep(60 * time.Millisecond) // many looks, no change
	mu.Lock()
	if len(got) != 1 {
		t.Fatalf("the same state was said again: %v", got)
	}
	mu.Unlock()
	f.set(func(f *fakeApp) { f.booted, f.listening = true, true })
	wait(2)
	mu.Lock()
	defer mu.Unlock()
	if got[1].State != api.LifecycleStateReady {
		t.Fatalf("%v", got)
	}
}

func TestTheLifecycleStreamWatchesAndEndsWithTheHost(t *testing.T) {
	f := &fakeApp{booted: true, listening: true}
	oldNew, oldEvery := lifecycleListening, lifecycleEvery
	lifecycleListening = func(int) (bool, error) { f.mu.Lock(); defer f.mu.Unlock(); return f.listening, nil }
	lifecycleEvery = 5 * time.Millisecond
	hookDirs(t)
	os.MkdirAll(lifecycleStateDir, 0o700)
	os.WriteFile(markPath("first-start.done"), []byte("x"), 0o600)
	defer func() { lifecycleListening, lifecycleEvery = oldNew, oldEvery }()
	sess := lifecycleSession(t)
	st, err := sess.Open(context.Background(), api.MuxTargetLifecycle)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(api.LifecycleOpen{V: api.LifecycleProto, Mode: api.LifecycleModeWatch, Ready: &api.LifecycleReady{TCP: 5432}})
	st.Write(append(b, '\n'))
	br := bufio.NewReader(st)
	read := func() api.LifecycleEvent {
		t.Helper()
		st.SetReadDeadline(time.Now().Add(10 * time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var ev api.LifecycleEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}
	if ev := read(); ev.State == nil || ev.State.State != api.LifecycleStateReady {
		t.Fatalf("%+v", ev)
	}
	f.set(func(f *fakeApp) { f.listening = false })
	if ev := read(); ev.State == nil || ev.State.State != api.LifecycleStateStarting {
		t.Fatalf("%+v", ev)
	}
	st.Close()
	for i := 0; i < 400 && lifecycleStreams.Load() != 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := lifecycleStreams.Load(); n != 0 {
		t.Errorf("%d loops still run after the host closed the stream", n)
	}
}

func TestTheLifecycleStreamRefusesAnotherVersionAndAnEmptyRequest(t *testing.T) {
	sess := lifecycleSession(t)
	for _, body := range []string{`{"v":99}`, `{"v":1,"mode":"watch"}`, `{"v":1,"mode":"nothing"}`} {
		st, err := sess.Open(context.Background(), api.MuxTargetLifecycle)
		if err != nil {
			t.Fatal(err)
		}
		st.Write([]byte(body + "\n"))
		st.SetReadDeadline(time.Now().Add(10 * time.Second))
		line, err := bufio.NewReader(st).ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var ev api.LifecycleEvent
		if json.Unmarshal(line, &ev) != nil || ev.Unsupported == "" {
			t.Fatalf("%s: %s", body, line)
		}
	}
}

func TestTheHooksDirectoryOfTheBoxIsWhereTheBuildPutsIt(t *testing.T) {
	if hooksDir != "/usr/lib/wei/hooks" || api.HooksDir != "/usr/lib/wei/hooks" {
		t.Errorf("%s %s", hooksDir, api.HooksDir)
	}
}
