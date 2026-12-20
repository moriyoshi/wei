package imbhstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
)

func put(t *testing.T, s *Store, k logstore.Key, n int) {
	t.Helper()
	var recs []api.LogRecord
	for i := 0; i < n; i++ {
		recs = append(recs, rec(time.Now().UTC(), fmt.Sprint("line ", i)))
	}
	if _, _, err := s.Append(ctx, k, recs, &logstore.Checkpoint{Cursor: "c" + k.Machine}); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, s *Store, k logstore.Key) int {
	t.Helper()
	p, err := s.Query(ctx, k, logstore.Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return len(p.Records)
}

// A machine whose files are damaged is set aside and reported; the others, and the store, go on. Nothing is deleted.
func TestDamagedMachineDoesNotStopTheOthers(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, logstore.Options{})
	keys := []logstore.Key{{Env: "e", Machine: "ok"}, {Env: "e", Machine: "badkey"}, {Env: "e", Machine: "badfloor"}, {Env: "e", Machine: "badstate"}}
	for _, k := range keys {
		put(t, s, k, 5)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	dirOf := func(k logstore.Key) string { return filepath.Join(dir, dirName(k)) }
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dirOf(keys[1]), "key.json"), []byte("{not json"), 0o600))
	must(os.WriteFile(filepath.Join(dirOf(keys[2]), "floor"), []byte("zzz"), 0o600))
	must(os.WriteFile(filepath.Join(dirOf(keys[3]), "state.json"), []byte("garbage"), 0o600))
	must(os.WriteFile(filepath.Join(dir, "seq"), []byte("garbage"), 0o600))
	var told []Problem
	s, err := Open(Options{Options: logstore.Options{}, Dir: dir, OnProblem: func(p Problem) { told = append(told, p) }})
	if err != nil {
		t.Fatalf("one damaged machine stops the store: %v", err)
	}
	defer s.Close()
	if count(t, s, keys[0]) != 5 {
		t.Error("the good machine lost records")
	}
	if count(t, s, keys[3]) != 5 {
		t.Error("a damaged state file must only mean counting again")
	}
	if u, _ := s.MachineUsage(ctx, keys[3]); u.Records != 5 {
		t.Errorf("recount: %+v", u)
	}
	if count(t, s, keys[1]) != 0 || count(t, s, keys[2]) != 0 {
		t.Error("a set-aside machine is served")
	}
	pr := s.Problems()
	if len(pr) != 3 || len(told) != 3 { // key, floor, seq
		t.Fatalf("problems: %+v", pr)
	}
	for _, p := range pr {
		if p.Where == "" {
			t.Errorf("no place for %+v", p)
			continue
		}
		if _, err := os.Stat(p.Where); err != nil {
			t.Errorf("the thing set aside is not there: %v", err)
		}
	}
	// ids go on above everything found even though the id file was damaged
	kept, _, err := s.Append(ctx, keys[0], []api.LogRecord{rec(time.Now(), "x")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := s.Query(ctx, keys[0], logstore.Query{Limit: 1000})
	for _, r := range p.Records[:5] {
		if r.ID >= kept[0].ID {
			t.Errorf("id %s was issued before %s", kept[0].ID, r.ID)
		}
	}
	// the damaged machine starts new, next to its set-aside records
	put(t, s, keys[1], 2)
	if count(t, s, keys[1]) != 2 {
		t.Error("a machine that was set aside does not start again")
	}
}

func TestNewerLayoutIsRefused(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, logstore.Options{})
	put(t, s, k1, 3)
	s.Close()
	if err := os.WriteFile(filepath.Join(dir, "version"), []byte("imbhstore-layout 9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(Options{Dir: dir})
	if !errors.Is(err, ErrNewerLayout) || !strings.Contains(err.Error(), "layout 9") {
		t.Fatalf("%v", err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "version"))
	if string(b) != "imbhstore-layout 9\n" {
		t.Errorf("the version file was changed: %q", b)
	}
}

// 300 machines, most of them quiet: a few databases are open, the rest are only counters on disk.
func TestManyMachines(t *testing.T) {
	dir := t.TempDir()
	o := Options{Dir: dir, MaxOpen: 8, MemoryBudgetBytes: 64 << 20}
	s, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	const n = 300
	t0 := time.Now()
	for i := 0; i < n; i++ {
		put(t, s, logstore.Key{Env: "e", Machine: fmt.Sprintf("m%03d", i)}, 20)
		if st := s.Stats(); st.Open > 8+2 { // the janitor holds databases for a moment, so a few more may be open
			t.Fatalf("%d databases open after %d machines", st.Open, i+1)
		}
	}
	t.Logf("%d machines of 20 records: %v, open %d, RSS %s", n, time.Since(t0), s.Stats().Open, rss())
	if u, _ := s.Usage(ctx); u.Records != n*20 {
		t.Errorf("%+v", u)
	}
	t1 := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("close: %v", time.Since(t1))
	t2 := time.Now()
	s, err = Open(o)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t.Logf("open of %d machines with clean counters: %v, open %d, RSS %s", n, time.Since(t2), s.Stats().Open, rss())
	if u, _ := s.Usage(ctx); u.Records != n*20 || s.Stats().Open != 0 {
		t.Errorf("%+v %+v", u, s.Stats())
	}
	if count(t, s, logstore.Key{Env: "e", Machine: "m123"}) != 20 {
		t.Error("a machine that was closed")
	}
	// the files and threads
	t.Logf("open files %d, threads %s", openFiles(), threads())
}

// A crash (the process died with the databases open): the counters are counted again, and what was acknowledged is there.
func TestCrashCountsAgain(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, logstore.Options{})
	put(t, s, k1, 50)
	// copy the directory while the database is open: what a crash leaves
	crash := t.TempDir()
	if err := copyDir(dir, crash); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s2, err := Open(Options{Dir: crash})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if u, _ := s2.MachineUsage(ctx, k1); u.Records != 50 {
		t.Errorf("after a crash: %+v", u)
	}
	if cp, ok, _ := s2.Checkpoint(ctx, k1); !ok || cp.Cursor != "c"+k1.Machine {
		t.Errorf("checkpoint after a crash: %+v %v", cp, ok)
	}
	if len(s2.Problems()) != 0 {
		t.Errorf("a crash is not a problem: %+v", s2.Problems())
	}
}

// A machine that is deleted and made again, with the same name, shows nothing of the old one.
func TestRecreatedMachineSeesNothingOld(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, logstore.Options{})
	defer s.Close()
	old := []api.LogRecord{rec(time.Now(), "secret of the old machine")}
	kept, _, _ := s.Append(ctx, k1, old, &logstore.Checkpoint{Cursor: "old-cursor", Guest: "old-guest"})
	if _, err := s.DeleteMachine(ctx, k1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, dirName(k1))); !os.IsNotExist(err) {
		t.Errorf("the directory is still there: %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "trash")); len(ents) != 0 {
		t.Errorf("trash: %v", ents)
	}
	put(t, s, k1, 1)
	p, _ := s.Query(ctx, k1, logstore.Query{Filter: logstore.Filter{Text: "secret"}})
	if len(p.Records) != 0 {
		t.Error("the old machine's records are seen")
	}
	cp, ok, _ := s.Checkpoint(ctx, k1)
	if !ok || cp.Guest == "old-guest" {
		t.Errorf("the old checkpoint: %+v", cp)
	}
	p, _ = s.Query(ctx, k1, logstore.Query{})
	if len(p.Records) != 1 || p.Records[0].ID <= kept[0].ID {
		t.Errorf("%+v", p.Records)
	}
	// and it stays so over a restart
	s.Close()
	s = open(t, dir, logstore.Options{})
	defer s.Close()
	if p, _ := s.Query(ctx, k1, logstore.Query{Filter: logstore.Filter{Text: "secret"}}); len(p.Records) != 0 {
		t.Error("the old records came back")
	}
}

// The daemon gives a machine an id when it creates it (Checkpoint.Guest). The same id after a snapshot restore keeps
// the records; a machine made anew under the same name (another id) starts empty; nothing the guest says can do it.
func TestMachineIdentity(t *testing.T) {
	k2 := logstore.Key{Env: "e", Machine: "m2"}
	dir := t.TempDir()
	s := open(t, dir, logstore.Options{})
	add := func(msg string, cp *logstore.Checkpoint) {
		t.Helper()
		if _, _, err := s.Append(ctx, k1, []api.LogRecord{rec(time.Now(), msg)}, cp); err != nil {
			t.Fatal(err)
		}
	}
	add("one", &logstore.Checkpoint{Cursor: "a", Guest: "id-1"})
	add("two", &logstore.Checkpoint{Cursor: "b", Guest: "id-1"})

	// a snapshot restore: the same machine, its journal goes back (an older cursor, a new boot), the id is the same
	add("after the restore", &logstore.Checkpoint{Cursor: "a", Boot: "other-boot", Guest: "id-1"})
	if n := count(t, s, k1); n != 3 {
		t.Fatalf("a restore of the same machine must keep its records: %d", n)
	}
	// no id (an older daemon, or a checkpoint without one): nothing is removed
	add("no id", &logstore.Checkpoint{Cursor: "c"})
	add("no checkpoint", nil)
	if n := count(t, s, k1); n != 5 {
		t.Fatalf("%d", n)
	}
	// it survives a restart of the store
	s.Close()
	s = open(t, dir, logstore.Options{})
	defer func() { s.Close() }()
	add("same id after a restart", &logstore.Checkpoint{Cursor: "d", Guest: "id-1"})
	if n := count(t, s, k1); n != 6 {
		t.Fatalf("%d", n)
	}
	if len(s.Problems()) != 0 {
		t.Fatalf("%+v", s.Problems())
	}
	// made anew under the same name: another id
	add("the new machine", &logstore.Checkpoint{Cursor: "x", Guest: "id-2"})
	p, _ := s.Query(ctx, k1, logstore.Query{})
	if len(p.Records) != 1 || p.Records[0].Message != "the new machine" {
		t.Errorf("%+v", p.Records)
	}
	if len(s.Problems()) != 1 || !strings.Contains(s.Problems()[0].What, "created anew") {
		t.Errorf("%+v", s.Problems())
	}
	// and one machine does not touch another
	add2 := func(k logstore.Key, msg, id string) {
		if _, _, err := s.Append(ctx, k, []api.LogRecord{rec(time.Now(), msg)}, &logstore.Checkpoint{Cursor: "q", Guest: id}); err != nil {
			t.Fatal(err)
		}
	}
	add2(k2, "other machine", "id-2")
	add2(k1, "again", "id-2")
	if count(t, s, k2) != 1 || count(t, s, k1) != 2 {
		t.Error("another machine was touched")
	}
}

// A hostile guest controls everything in its records and in what the daemon reads from its journal (cursor, boot id,
// the fields, the text), but not the machine's id. Nothing it can say may remove its records.
func TestGuestCannotWipeItsLogs(t *testing.T) {
	s := open(t, t.TempDir(), logstore.Options{})
	defer s.Close()
	if _, _, err := s.Append(ctx, k1, []api.LogRecord{rec(time.Now(), "evidence")}, &logstore.Checkpoint{Cursor: "a", Guest: "id-1"}); err != nil {
		t.Fatal(err)
	}
	for i, evil := range []string{"id-2", "{\"guest\":\"id-2\"}", "' OR 1=1 --", "../../etc", strings.Repeat("x", 4000)} {
		r := rec(time.Now(), "guest id: "+evil)
		r.Fields = map[string]string{"guest": evil, "GUEST": evil, "_MACHINE_ID": evil, "id": evil, "row": "c"}
		r.Unit, r.Identifier, r.Boot = evil, evil, evil
		cp := &logstore.Checkpoint{Cursor: evil, Boot: evil, Time: time.Now().Add(time.Duration(i) * time.Hour)}
		cp.Guest = "id-1" // what the daemon sends: its own id, whatever the guest says
		if _, _, err := s.Append(ctx, k1, []api.LogRecord{r}, cp); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, s, k1); n != 6 {
		t.Fatalf("a guest changed what the store holds: %d records", n)
	}
	if p, _ := s.Query(ctx, k1, logstore.Query{Filter: logstore.Filter{Text: "evidence"}}); len(p.Records) != 1 {
		t.Error("the first record is gone")
	}
	if len(s.Problems()) != 0 {
		t.Errorf("%+v", s.Problems())
	}
}

func bufferBytes(t *testing.T, s *Store, k logstore.Key) int64 {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	out, err := s.m[k].eng.call(ctx, opStats, nil)
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		B int64 `json:"buffer_bytes"`
	}
	if err := json.Unmarshal(out, &st); err != nil {
		t.Fatal(err)
	}
	return st.B
}

// Small appends are not sealed one by one (a segment each), but are before they hold the memory of hundreds of
// batches: SealBatches counts them.
func TestSealsByNumberOfBatches(t *testing.T) {
	s, err := Open(Options{Dir: t.TempDir(), SealBatches: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := 0; i < 9; i++ {
		put(t, s, k1, 1)
	}
	if bufferBytes(t, s, k1) == 0 {
		t.Fatal("sealed at once: every append would be a segment")
	}
	put(t, s, k1, 1) // the tenth
	deadline := time.Now().Add(10 * time.Second)
	for bufferBytes(t, s, k1) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("10 batches were not sealed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if n := count(t, s, k1); n != 10 {
		t.Errorf("%d records after the seal", n)
	}
}

// IMBH 0.9 opened a database with a damaged MANIFEST as an empty one; 0.10 refuses it. Either way the store sets it aside.
func TestEmptyLookingDatabaseIsSetAside(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, logstore.Options{})
	put(t, s, k1, 30)
	k2 := logstore.Key{Env: "e", Machine: "m2"}
	put(t, s, k2, 30)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	mf, _ := filepath.Glob(filepath.Join(dir, dirName(k1), "db", "MANIFEST-*"))
	if len(mf) != 1 {
		t.Fatalf("manifest files: %v", mf)
	}
	if err := os.WriteFile(mf[0], []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir, logstore.Options{})
	defer s.Close()
	if _, err := s.Query(ctx, k1, logstore.Query{}); err == nil {
		t.Fatal("a damaged database was served as an empty one")
	}
	pr := s.Problems()
	if len(pr) != 1 || !strings.Contains(pr[0].What, "damaged") {
		t.Fatalf("problems: %+v", pr)
	}
	if _, err := os.Stat(pr[0].Where); err != nil {
		t.Errorf("set aside, not deleted: %v", err)
	}
	// IMBH 0.9 deleted the segment files a damaged MANIFEST does not name when it opened the database (0.10 refuses first): the copies
	// made before the open (hard links) are what the set-aside directory holds
	if kept, _ := filepath.Glob(filepath.Join(pr[0].Where, "keep", "*.parquet")); len(kept) == 0 {
		t.Errorf("the segment files of the damaged database are not in the set-aside directory")
	}
	if count(t, s, k2) != 30 {
		t.Error("the other machine lost records")
	}
	put(t, s, k1, 3) // the machine starts again
	if count(t, s, k1) != 3 {
		t.Error("a new database for the machine")
	}
	if u, _ := s.Usage(ctx); u.Records != 33 {
		t.Errorf("usage: %+v", u)
	}
}

// One truncated segment file makes every query of the machine fail for good (IMBH opens the database without a
// word): the machine's directory is set aside, the problem is reported and the machine records on, empty. Nothing
// is deleted and the other machines do not notice.
func TestDamagedSegmentIsSetAside(t *testing.T) {
	t.Run("found when the database is opened", func(t *testing.T) { damagedSegment(t, true) })
	t.Run("found by a query while it is open", func(t *testing.T) { damagedSegment(t, false) })
}

func damagedSegment(t *testing.T, closeFirst bool) {
	dir := t.TempDir()
	s := open(t, dir, logstore.Options{})
	defer s.Close()
	bad, good := logstore.Key{Env: "e", Machine: "bad"}, logstore.Key{Env: "e", Machine: "good"}
	put(t, s, bad, 50)
	put(t, s, good, 50)
	if err := s.Maintain(ctx); err != nil { // seals the buffered batches into segment files
		t.Fatal(err)
	}
	var victim string
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && strings.HasSuffix(p, ".parquet") && strings.Contains(p, dirName(bad)) {
			victim = p
		}
		return nil
	})
	if victim == "" {
		t.Fatal("no segment file was made")
	}
	fi, _ := os.Stat(victim)
	if err := os.Truncate(victim, fi.Size()/2); err != nil {
		t.Fatal(err)
	}
	// the damage shows when a query reads the file; it may need the database to be opened again
	if closeFirst {
		s.mu.Lock()
		if m := s.m[bad]; m.eng != nil {
			_ = m.eng.close()
			m.eng = nil
			s.open--
		}
		s.mu.Unlock()
	}
	_, err := s.Query(ctx, bad, logstore.Query{})
	if err == nil {
		t.Fatal("a query of a damaged machine worked")
	}
	if p, err := s.Query(ctx, bad, logstore.Query{}); err != nil || len(p.Records) != 0 {
		t.Fatalf("after the set-aside the machine should be empty and healthy: %v %+v", err, p)
	}
	if got := s.Problems(); len(got) != 1 || !(strings.Contains(got[0].What, "damaged") || strings.Contains(got[0].What, "cannot be read")) {
		t.Fatalf("%+v", s.Problems())
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "quarantine")); len(ents) != 1 {
		t.Fatalf("the damaged directory must be kept aside: %v", ents)
	}
	put(t, s, bad, 3)
	if n := count(t, s, bad); n != 3 {
		t.Fatalf("the machine does not record on: %d", n)
	}
	if n := count(t, s, good); n != 50 {
		t.Fatalf("another machine was hurt: %d", n)
	}
}
