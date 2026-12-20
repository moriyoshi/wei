package changelog

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func clock() func() time.Time {
	t := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return func() time.Time { t = t.Add(time.Second); return t }
}

func open(t *testing.T, dir string, size int64, files int) *Log {
	t.Helper()
	l, err := Open(Options{Dir: dir, FileSize: size, Files: files, Now: clock()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

func ids(es []api.ChangeEntry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.ID)
	}
	return out
}

func TestEntriesComeNewestFirstAndSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, 0, 0)
	for i := 0; i < 5; i++ {
		l.Add(api.ChangeEntry{Environment: "a", Kind: api.ChangeVolume, Action: "create", Subject: fmt.Sprint("v", i), By: "person", Outcome: api.OutcomeOK})
	}
	l.Close()
	l = open(t, dir, 0, 0)
	got, err := l.List(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids(got.Entries), ",") != "5,4,3,2,1" {
		t.Fatalf("ids = %v", ids(got.Entries))
	}
	// The numbers go on where they were.
	l.Add(api.ChangeEntry{Environment: "a", Kind: api.ChangeVolume, Action: "delete", By: "person", Outcome: api.OutcomeOK})
	got, _ = l.List(Query{Limit: 1})
	if got.Entries[0].ID != "6" || got.Entries[0].Action != "delete" {
		t.Fatalf("after the restart: %+v", got.Entries)
	}
	if l.Latest() != "6" {
		t.Fatalf("latest = %q", l.Latest())
	}
}

func TestFiltersAndTheCursor(t *testing.T) {
	l := open(t, t.TempDir(), 0, 0)
	add := func(env, kind, by string) {
		l.Add(api.ChangeEntry{Environment: env, Kind: kind, Action: "x", By: by, Outcome: api.OutcomeOK})
	}
	add("a", api.ChangeVolume, "person")          // 1
	add("b", api.ChangeVolume, "vagrantfile")     // 2
	add("a", api.ChangeEgressRule, "web")         // 3
	add("a", api.ChangeOperation, "person")       // 4
	add("a", api.ChangeVolume, "machine:web")     // 5
	add("a", api.ChangeVolume, "daemon")          // 6
	add("b", api.ChangeEgressRule, "vagrantfile") // 7
	cases := []struct {
		name string
		q    Query
		want string
	}{
		{"env", Query{Environment: "b"}, "7,2"},
		{"kind", Query{Kinds: []string{api.ChangeVolume}}, "6,5,2,1"},
		{"kinds", Query{Kinds: []string{api.ChangeVolume, api.ChangeOperation}}, "6,5,4,2,1"},
		{"person", Query{ByClass: api.ByPerson}, "4,3,1"},
		{"vagrantfile", Query{ByClass: api.ByVagrantfile}, "7,2"},
		{"machine", Query{ByClass: api.ByMachine}, "5"},
		{"daemon", Query{ByClass: api.ByDaemon}, "6"},
		{"env and kind", Query{Environment: "a", Kinds: []string{api.ChangeVolume}, ByClass: api.ByPerson}, "1"},
	}
	for _, c := range cases {
		got, err := l.List(c.q)
		if err != nil {
			t.Fatal(err)
		}
		if g := strings.Join(ids(got.Entries), ","); g != c.want {
			t.Errorf("%s: %s, want %s", c.name, g, c.want)
		}
	}
	// Pages.
	p1, _ := l.List(Query{Limit: 3})
	if strings.Join(ids(p1.Entries), ",") != "7,6,5" || p1.NextCursor != "5" {
		t.Fatalf("page 1: %v next %q", ids(p1.Entries), p1.NextCursor)
	}
	p2, _ := l.List(Query{Limit: 3, Cursor: p1.NextCursor})
	if strings.Join(ids(p2.Entries), ",") != "4,3,2" || p2.NextCursor != "2" {
		t.Fatalf("page 2: %v next %q", ids(p2.Entries), p2.NextCursor)
	}
	p3, _ := l.List(Query{Limit: 3, Cursor: p2.NextCursor})
	if strings.Join(ids(p3.Entries), ",") != "1" || p3.NextCursor != "" {
		t.Fatalf("page 3: %v next %q", ids(p3.Entries), p3.NextCursor)
	}
	if _, err := l.List(Query{Cursor: "x"}); err != ErrBadCursor {
		t.Fatalf("a bad cursor: %v", err)
	}
	// Time: the clock steps a second at an entry, the first at 10:00:01.
	got, _ := l.List(Query{Since: time.Date(2026, 12, 1, 10, 0, 5, 0, time.UTC)})
	if g := strings.Join(ids(got.Entries), ","); g != "7,6,5" {
		t.Errorf("since: %s", g)
	}
	got, _ = l.List(Query{Until: time.Date(2026, 12, 1, 10, 0, 3, 0, time.UTC)})
	if g := strings.Join(ids(got.Entries), ","); g != "2,1" {
		t.Errorf("until: %s", g)
	}
}

// A machine's entries are found before the limit applies: an old one is found under any number of newer ones of other machines.
func TestTheMachineFilterComesBeforeTheLimit(t *testing.T) {
	l := open(t, t.TempDir(), 0, 0)
	l.Add(api.ChangeEntry{Environment: "a", Kind: api.ChangeOperation, Action: "up", Machines: []string{"web"}, By: "person", Outcome: api.OutcomeOK}) // 1
	l.Add(api.ChangeEntry{Environment: "b", Kind: api.ChangeOperation, Action: "up", Machines: []string{"web"}, By: "person", Outcome: api.OutcomeOK}) // 2
	for range 20 {
		l.Add(api.ChangeEntry{Environment: "a", Kind: api.ChangeOperation, Action: "halt", Machines: []string{"db"}, By: "person", Outcome: api.OutcomeOK})
	}
	l.Add(api.ChangeEntry{Environment: "a", Kind: api.ChangeVolume, Action: "create", By: "person", Outcome: api.OutcomeOK}) // no machine
	got, err := l.List(Query{Environment: "a", Machine: "web", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if g := strings.Join(ids(got.Entries), ","); g != "1" || got.NextCursor != "" {
		t.Errorf("web of a: %s next %q", g, got.NextCursor)
	}
	got, _ = l.List(Query{Environment: "a", Machine: "db", Limit: 5})
	if len(got.Entries) != 5 || got.NextCursor == "" {
		t.Errorf("db of a: %v next %q", ids(got.Entries), got.NextCursor)
	}
	got, _ = l.List(Query{Environment: "a", Machine: "nobody"})
	if len(got.Entries) != 0 {
		t.Errorf("nobody: %v", ids(got.Entries))
	}
}

func TestRotationBoundsTheFilesAndKeepsTheNewest(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, 2000, 3)
	for i := 1; i <= 200; i++ {
		l.Add(api.ChangeEntry{Environment: "a", Kind: api.ChangeVolume, Action: "create", Subject: fmt.Sprintf("volume-%03d", i), By: "person", Outcome: api.OutcomeOK, Detail: "some detail"})
	}
	ents, _ := os.ReadDir(dir)
	var total int64
	names := map[string]bool{}
	for _, e := range ents {
		names[e.Name()] = true
		st, _ := e.Info()
		total += st.Size()
		if st.Size() > 2000+400 { // a file is rotated before it passes the size, by one entry at most
			t.Errorf("%s has %d bytes", e.Name(), st.Size())
		}
	}
	if len(names) != 3 || !names["changes.jsonl"] || !names["changes.jsonl.1"] || !names["changes.jsonl.2"] {
		t.Fatalf("files: %v", names)
	}
	if total > 3*2400 {
		t.Fatalf("the files take %d bytes", total)
	}
	got, err := l.List(Query{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	n := len(got.Entries)
	if n == 0 || n >= 200 || got.Entries[0].ID != "200" {
		t.Fatalf("%d entries, newest %q", n, got.Entries[0].ID)
	}
	// What is listed is exactly what the files hold, in order, with no gap.
	for i, e := range got.Entries {
		if want := fmt.Sprint(200 - i); e.ID != want {
			t.Fatalf("entry %d is %s, want %s", i, e.ID, want)
		}
	}
	// A new daemon sees the same.
	l.Close()
	l2 := open(t, dir, 2000, 3)
	got2, _ := l2.List(Query{Limit: 500})
	if len(got2.Entries) != n {
		t.Fatalf("after the restart %d entries, before %d", len(got2.Entries), n)
	}
}

func TestAPageThatIsOlderThanTheMemoryComesFromTheFiles(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, 1<<30, 2)
	n := ringSize*2 + 50
	for i := 1; i <= n; i++ {
		env := "a"
		if i%100 == 0 {
			env = "rare"
		}
		l.Add(api.ChangeEntry{Environment: env, Kind: api.ChangeVolume, Action: "x", By: "person", Outcome: api.OutcomeOK})
	}
	got, _ := l.List(Query{Environment: "rare", Limit: 500})
	if len(got.Entries) != n/100 || got.Entries[len(got.Entries)-1].ID != "100" {
		t.Fatalf("%d entries, last %q", len(got.Entries), got.Entries[len(got.Entries)-1].ID)
	}
	// After a restart the memory is the newest, the rest is in the file.
	l.Close()
	l = open(t, dir, 1<<30, 2)
	got, _ = l.List(Query{Environment: "rare", Limit: 500})
	if len(got.Entries) != n/100 {
		t.Fatalf("after the restart: %d entries", len(got.Entries))
	}
	all := 0
	cur := ""
	for {
		p, err := l.List(Query{Limit: 500, Cursor: cur})
		if err != nil {
			t.Fatal(err)
		}
		all += len(p.Entries)
		if p.NextCursor == "" {
			break
		}
		cur = p.NextCursor
	}
	if all != n {
		t.Fatalf("paging got %d of %d", all, n)
	}
}

func TestTextFromAGuestIsCleanedAndShort(t *testing.T) {
	l := open(t, t.TempDir(), 0, 0)
	evil := "line\nbreak\x1b[31m red\x00" + strings.Repeat("é", 2000) + "\xff\xfe"
	l.Add(api.ChangeEntry{Environment: "a", Kind: api.ChangeVolume, Action: "request", Subject: evil, Machines: []string{"m\n1", ""}, By: "machine:" + evil, Outcome: "ok", Detail: evil})
	got, _ := l.List(Query{})
	e := got.Entries[0]
	for _, s := range []string{e.Subject, e.Detail, e.By, e.Machines[0]} {
		if strings.ContainsAny(s, "\n\x00\x1b") {
			t.Errorf("control characters in %q", s)
		}
	}
	if len(e.Detail) > maxDetail || len(e.Subject) > maxSubject || len(e.By) > maxBy {
		t.Errorf("not short: %d %d %d", len(e.Detail), len(e.Subject), len(e.By))
	}
	if e.ByClass != api.ByMachine {
		t.Errorf("class %q", e.ByClass)
	}
}

func TestOneLineOnDiskForEachEntryAndADamagedLineIsSkipped(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, 0, 0)
	l.Add(api.ChangeEntry{Environment: "a", Kind: api.ChangeVolume, Action: "x", Detail: "a\nb", By: "person", Outcome: "ok"})
	l.Close()
	p := filepath.Join(dir, FileName)
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString("{\"id\":\"2\",\"time\":") // a write that was cut off
	_ = f.Close()
	l = open(t, dir, 0, 0)
	l.Add(api.ChangeEntry{Environment: "a", Kind: api.ChangeVolume, Action: "y", By: "person", Outcome: "ok"})
	got, _ := l.List(Query{})
	if g := strings.Join(ids(got.Entries), ","); g != "2,1" {
		t.Fatalf("ids %s", g)
	}
	b, _ := os.ReadFile(p)
	if n := strings.Count(string(b), "\n"); n != 3 {
		t.Fatalf("%d lines in\n%s", n, b)
	}
}

func TestANilLogAndAMemoryLogWork(t *testing.T) {
	var l *Log
	l.Add(api.ChangeEntry{Kind: "x"})
	if got, err := l.List(Query{}); err != nil || len(got.Entries) != 0 {
		t.Fatal(got, err)
	}
	m, err := Open(Options{})
	if err != nil {
		t.Fatal(err)
	}
	m.Add(api.ChangeEntry{Kind: "x", By: "daemon", Outcome: "ok"})
	if got, _ := m.List(Query{}); len(got.Entries) != 1 {
		t.Fatal(got)
	}
}

func TestSubscribersAreToldOfNewEntries(t *testing.T) {
	l := open(t, t.TempDir(), 0, 0)
	ch, cancel := l.Subscribe()
	defer cancel()
	l.Add(api.ChangeEntry{Kind: "x", By: "daemon", Outcome: "ok"})
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("not told")
	}
}

func TestAFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, 0, 0)
	l.Add(api.ChangeEntry{Kind: "x", By: "daemon", Outcome: "ok"})
	st, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st, err)
	}
}

func TestAnEntryLongerThanTheChunkIsRead(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, FileName)
	var b strings.Builder
	for i := 1; i <= 3; i++ {
		fmt.Fprintf(&b, `{"id":"%d","time":"2026-12-01T10:00:00Z","kind":"x","action":"y","by":"person","by_class":"person","outcome":"ok","detail":"%s"}`+"\n", i, strings.Repeat("z", 100000*(i%2+1)))
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	l := open(t, dir, 1<<30, 2)
	got, _ := l.List(Query{})
	if g := strings.Join(ids(got.Entries), ","); g != "3,2,1" {
		t.Fatalf("ids %s", g)
	}
}
