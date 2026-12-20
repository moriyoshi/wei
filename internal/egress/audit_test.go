package egress

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readAuditFile(t *testing.T, path string) []Entry {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("%s: a line that is not JSON: %q", path, sc.Text())
		}
		out = append(out, e)
	}
	return out
}

func TestAuditFileIsRotatedAtItsSizeAndKeepsOnlyTheLastFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "egress-audit.jsonl")
	a := NewAudit(path, nil, nil)
	a.maxSize, a.files = 2000, 3
	for i := range 100 {
		a.Note(Entry{Kind: LogDeny, Env: "e", Machine: "web", Destination: fmt.Sprintf("host-%03d.example.org", i), Port: 443, Detail: "a rule said no"})
	}
	a.Close()
	// The file and two older ones, nothing else.
	ents, _ := os.ReadDir(dir)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	want := []string{"egress-audit.jsonl", "egress-audit.jsonl.1", "egress-audit.jsonl.2"}
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Fatalf("files %v, want %v", names, want)
	}
	var all []Entry
	for _, n := range []string{path + ".2", path + ".1", path} {
		st, err := os.Stat(n)
		if err != nil {
			t.Fatal(err)
		}
		if st.Size() > 2000 {
			t.Errorf("%s is %d bytes, over the limit of 2000", n, st.Size())
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v: the log holds what machines asked for", n, st.Mode().Perm())
		}
		all = append(all, readAuditFile(t, n)...)
	}
	// What is kept is the end of the log, in order, with no gap and no repeat; the oldest is what was dropped.
	if len(all) < 20 || len(all) >= 100 {
		t.Fatalf("%d entries kept of 100", len(all))
	}
	for i, e := range all {
		if want := fmt.Sprintf("host-%03d.example.org", 100-len(all)+i); e.Destination != want {
			t.Fatalf("entry %d is %s, want %s", i, e.Destination, want)
		}
	}
}

func TestAuditFileKeepsRotatingAfterTheDaemonRestarts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "egress-audit.jsonl")
	note := func(a *Audit, from, to int) {
		for i := from; i < to; i++ {
			a.Note(Entry{Kind: LogPrompt, Env: "e", Destination: fmt.Sprintf("n-%03d", i), Port: 80})
		}
	}
	a := NewAudit(path, nil, nil)
	a.maxSize, a.files = 3000, 2
	note(a, 0, 10)
	a.Close()
	before, _ := os.Stat(path)
	if before == nil || before.Size() == 0 {
		t.Fatal("nothing was written")
	}
	// A new daemon appends to the file that is there (its size counts toward the limit) and rotates it when it is full.
	b := NewAudit(path, nil, nil)
	b.maxSize, b.files = 3000, 2
	note(b, 10, 60)
	b.Close()
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("no rotation after a restart: %v", err)
	}
	if _, err := os.Stat(path + ".2"); err == nil {
		t.Error("a third file with files=2")
	}
	if st, _ := os.Stat(path); st.Size() > 3000 {
		t.Errorf("the file is %d bytes", st.Size())
	}
	newest := readAuditFile(t, path)
	if last := newest[len(newest)-1]; last.Destination != "n-059" {
		t.Errorf("the last entry is %s", last.Destination)
	}
}

func TestAuditEntryLargerThanTheLimitIsStillWrittenAndDoesNotLoopTheRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jsonl")
	a := NewAudit(path, nil, nil)
	a.maxSize, a.files = 100, 3
	a.Note(Entry{Kind: LogDeny, Env: "e", Detail: strings.Repeat("x", 500)})
	a.Note(Entry{Kind: LogDeny, Env: "e", Detail: strings.Repeat("y", 500)})
	a.Close()
	if got := readAuditFile(t, path); len(got) != 1 || !strings.HasPrefix(got[0].Detail, "y") {
		t.Errorf("%+v", got)
	}
	if got := readAuditFile(t, path+".1"); len(got) != 1 || !strings.HasPrefix(got[0].Detail, "x") {
		t.Errorf("%+v", got)
	}
}

func TestAuditTextFromAGuestIsEscapedInTheFileAndTheMemory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jsonl")
	a := NewAudit(path, nil, nil)
	a.Note(Entry{Kind: LogDeny, Env: "e", Machine: "web", Destination: "evil\n{\"kind\":\"decide\"}\x1b[31m.example", Port: 1})
	a.Close()
	raw, _ := os.ReadFile(path)
	if n := strings.Count(string(raw), "\n"); n != 1 {
		t.Fatalf("a destination with a newline made %d lines: %q", n, raw)
	}
	if strings.ContainsRune(string(raw), 0x1b) {
		t.Errorf("an escape byte reached the file: %q", raw)
	}
	if got := a.Recent("e", a.now().Add(-1<<40), 0); len(got) != 1 || strings.ContainsAny(got[0].Destination, "\n\x1b") {
		t.Errorf("%+v", got)
	}
}
