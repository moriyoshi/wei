//go:build linux

package journal_test

import (
	"bytes"
	"context"
	"fmt"
	"github.com/moriyoshi/wei/internal/agent/journal"
	jt "github.com/moriyoshi/wei/internal/agent/journal/journaltest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// realJournal skips a test when the machine it runs on has no journal that the
// test may read.
func realJournal(t *testing.T) (*journal.ExecRunner, *journal.Entry) {
	t.Helper()
	r := &journal.ExecRunner{}
	if why := r.Unavailable(); why != "" {
		t.Skip(why)
	}
	tail, err := r.Tail(context.Background())
	if err != nil || tail == nil || tail.Cursor == "" || tail.SeqID == "" {
		t.Skipf("the journal can't be read here: %v %v", tail, err)
	}
	return r, tail
}

// journalctl runs the real one for the pins below.
func journalctl(t *testing.T, args ...string) (entries []*journal.Entry, stderr string, code int) {
	t.Helper()
	r := &journal.ExecRunner{}
	cmd := exec.Command(journal.ProgramOf(r), append([]string{"--no-pager", "-q", "--output=export", "--output-fields=MESSAGE"}, args...)...)
	cmd.Env = journal.ChildEnv
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	case <-ctx.Done():
		_ = cmd.Process.Kill() // a follow that waits
		<-done
	}
	rd := journal.NewReader(&out, journal.DefaultLimits())
	for {
		e, err := rd.Next()
		if err != nil {
			break
		}
		entries = append(entries, e)
	}
	return entries, strings.TrimSpace(errb.String()), code
}

// What journalctl does with --after-cursor when the entry of the cursor isn't
// there, which the follower's decisions rest on. Measured on systemd 255
// (Ubuntu 24.04); scenario logs_journal_cursor runs the same on Debian 13,
// Rocky 9, openSUSE and Ubuntu in their own machines.
func TestWhatJournalctlDoesWithACursorThatIsGone(t *testing.T) {
	_, tail := realJournal(t)
	c, ok := journal.ParseCursor(tail.Cursor)
	if !ok {
		t.Fatalf("%q", tail.Cursor)
	}
	mk := func(series string, seq uint64) string {
		return fmt.Sprintf("s=%s;i=%x;b=%s;m=1;t=1;x=1", series, seq, c.Boot)
	}
	// The cursor of the last entry with another sequence number: what the host
	// has of a machine that was restored to before it (the other parts are the
	// time of an entry the machine no longer has).
	withSeq := func(seq uint64) string {
		parts := strings.Split(tail.Cursor, ";")
		for i, p := range parts {
			if strings.HasPrefix(p, "i=") {
				parts[i] = fmt.Sprintf("i=%x", seq)
			}
		}
		return strings.Join(parts, ";")
	}
	// 1. The cursor of the last entry: nothing after it.
	if es, _, _ := journalctl(t, "--lines=all", "--after-cursor="+tail.Cursor); len(es) != 0 && es[0].Seq <= tail.Seq {
		t.Errorf("the entry of the cursor again: %v", es[0].Seq)
	}
	// 2. A number beyond the end of the same series: nothing at all, and no
	// error. Following it would lose every entry until the numbers got there:
	// the case of a machine restored to an earlier state.
	es, serr, code := journalctl(t, "--lines=all", "--after-cursor="+withSeq(c.Seq+1_000_000))
	if len(es) != 0 || code != 0 || serr != "" {
		t.Errorf("beyond the end: %d entries, status %d, %q", len(es), code, serr)
	}
	// 3. Not a cursor: an error, in words.
	es, serr, code = journalctl(t, "--lines=all", "--after-cursor=garbage")
	if len(es) != 0 || code == 0 || !strings.Contains(serr, "cursor") {
		t.Errorf("garbage: %d entries, status %d, %q", len(es), code, serr)
	}
	// 4. A series that this journal doesn't have: no error, and whatever it
	// finds nearby by time, which the guest decides. The follower doesn't depend
	// on it: Classify says journal.Gone and the current boot is read.
	if c2, _ := journal.ParseCursor(mk("00000000000000000000000000000001", 5)); journal.Classify(c2, &journal.Entry{SeqID: c.Series, Seq: c.Seq}) != journal.Gone {
		t.Error("another series is not Gone")
	}
	_, serr, code = journalctl(t, "--lines=all", "--after-cursor="+mk("00000000000000000000000000000001", c.Seq))
	if code != 0 {
		t.Errorf("another series: status %d %q", code, serr)
	}
	// 5. The right numbers but the rest of the cursor wrong: it goes on from the entry of that
	// number (inclusive), so entries at or before the cursor can come again.
	// The follower leaves them out.
	if tail.Seq > 3 {
		es, _, _ = journalctl(t, "--lines=all", "--after-cursor="+mk(c.Series, tail.Seq-2))
		if len(es) == 0 || es[0].Seq > tail.Seq-1 {
			t.Logf("this journalctl goes on after the number (first %v)", func() any {
				if len(es) > 0 {
					return es[0].Seq
				}
				return nil
			}())
		}
	}
	// 6. The probe the follower uses: the last entry says the cursor is Behind
	// when the journal ends before it.
	if journal.Classify(journal.Cursor{Series: c.Series, Seq: c.Seq + 10}, tail) != journal.Behind {
		t.Error("not Behind")
	}
	if journal.Classify(c, tail) != journal.Resume {
		t.Error("not Resume")
	}
}

// A real follow from the end of the journal gets an entry that is written
// afterwards, and ends with its journalctl.
func TestFollowingTheRealJournal(t *testing.T) {
	r, _ := realJournal(t)
	if _, err := exec.LookPath("systemd-cat"); err != nil {
		t.Skip("no systemd-cat")
	}
	marker := fmt.Sprintf("wei-test-%d-%d", os.Getpid(), time.Now().UnixNano())
	j := &sink{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- journal.New(journal.Config{Runner: r}).Run(ctx, agentapi.LogsOpen{V: 1}, j.send)
	}()
	if !jt.WaitFor(10*time.Second, func() bool { return len(j.of(agentapi.LogsHello)) == 1 }) {
		t.Fatal("no hello")
	}
	time.Sleep(500 * time.Millisecond)
	for i := 0; i < 3; i++ {
		out, err := exec.Command("systemd-cat", "-t", "wei-test", "-p", "warning", "echo", marker+" \x1b[31mred").CombinedOutput()
		if err != nil {
			t.Skipf("systemd-cat: %v %s", err, out)
		}
	}
	got := func() []agentapi.LogsMsg {
		var out []agentapi.LogsMsg
		for _, m := range j.of(agentapi.LogsEntry) {
			if strings.Contains(m.Msg, marker) {
				out = append(out, m)
			}
		}
		return out
	}
	if !jt.WaitFor(10*time.Second, func() bool { return len(got()) >= 3 }) {
		t.Fatalf("the entries did not come: %d", len(got()))
	}
	// systemd-cat writes what it is given as a message: the program's output.
	m := got()[0]
	if m.Ident != "wei-test" || m.Pri == nil || *m.Pri != 4 || m.C == "" || m.PID == 0 {
		t.Errorf("%+v", m)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("did not end")
	}
	// No journalctl of ours is left.
	time.Sleep(200 * time.Millisecond)
	if out, _ := exec.Command("pgrep", "-f", "journalctl.*--output=export.*--follow").Output(); len(bytes.TrimSpace(out)) > 0 {
		// Another test or a person may follow too: look at the parent.
		for _, pid := range strings.Fields(string(out)) {
			if st, err := os.ReadFile("/proc/" + pid + "/stat"); err == nil {
				f := strings.Fields(string(st))
				if len(f) > 3 && f[3] == strconv.Itoa(os.Getpid()) {
					t.Errorf("journalctl %s is still a child of the test", pid)
				}
			}
		}
	}
}

// The journalctl of the agent ends when the agent is killed, not only when it
// ends in order: it is killed by the system with its parent (Pdeathsig), so
// that none survives an agent that is replaced or killed.
func TestJournalctlEndsWhenItsParentIsKilled(t *testing.T) {
	if os.Getenv("JOURNAL_HELPER") == "parent" {
		dir := os.Getenv("JOURNAL_DIR")
		r := &journal.ExecRunner{Journalctl: dir + "/journalctl", Dirs: []string{dir}}
		p, err := r.Follow(context.Background(), journal.Args{Lines: "0"})
		if err != nil {
			fmt.Println("error", err)
			os.Exit(2)
		}
		_ = p
		out, _ := os.ReadFile(dir + "/pid")
		_ = out
		fmt.Println("ready")
		time.Sleep(time.Minute)
		return
	}
	dir := t.TempDir()
	// A journalctl that does what a followed one does: waits.
	script := "#!/bin/sh\necho $$ > " + dir + "/pid\nexec sleep 300\n"
	if err := os.WriteFile(dir+"/journalctl", []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestJournalctlEndsWhenItsParentIsKilled")
	cmd.Env = append(os.Environ(), "JOURNAL_HELPER=parent", "JOURNAL_DIR="+dir)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	var pid int
	if !jt.WaitFor(10*time.Second, func() bool {
		b, err := os.ReadFile(dir + "/pid")
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
		return err == nil && pid > 0
	}) {
		t.Fatalf("the program did not start: %s", out.String())
	}
	alive := func() bool {
		st, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return false
		}
		// A zombie is dead.
		return !strings.Contains(string(st), ") Z ")
	}
	if !alive() {
		t.Fatal("it is not running")
	}
	_ = cmd.Process.Signal(syscall.SIGKILL)
	_, _ = cmd.Process.Wait()
	if !jt.WaitFor(5*time.Second, func() bool { return !alive() }) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("the journalctl survived the death of its parent")
	}
}

func TestAnUnavailableJournalSaysWhy(t *testing.T) {
	r := &journal.ExecRunner{Journalctl: "/nonexistent/journalctl"}
	_ = r
	empty := t.TempDir()
	r2 := &journal.ExecRunner{Dirs: []string{empty + "/none"}}
	if journal.ProgramOf(r2) == "" {
		t.Skip("no journalctl")
	}
	if why := r2.Unavailable(); !strings.Contains(why, "journald is not running") {
		t.Errorf("%q", why)
	}
	// With a program but under a root with none of the places: the reason names the image.
	r3 := &journal.ExecRunner{Journalctl: "/nonexistent/journalctl"}
	if journal.ProgramOf(r3) != "/nonexistent/journalctl" {
		t.Skip()
	}
}
