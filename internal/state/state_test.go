package state

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/moriyoshi/wei/api"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func testSpec(upload string) api.EnvironmentSpec {
	m := api.NewMachineSpec("web", "images:debian/13/cloud")
	if upload != "" {
		m.Provisioners = []api.ProvisionerSpec{{File: &api.FileProvisioner{Name: "f", Upload: api.UploadID(upload), Destination: "/x"}}}
	}
	return api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1, GID: 1}, Machines: []api.MachineSpec{m}}
}

func TestSpecs(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.GetSpec("shop"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	rec, err := s.PutSpec("shop", testSpec(""), now)
	if err != nil || !rec.UpdatedAt.Equal(now) {
		t.Fatal(rec, err)
	}
	st, err := os.Stat(filepath.Join(s.Root(), "specs", "shop.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", st.Mode(), err)
	}
	got, err := s.GetSpec("shop")
	if err != nil || got.Spec.Machines[0].Name != "web" || !got.UpdatedAt.Equal(now) {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.PutSpec("blog", testSpec(""), now); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListSpecs()
	if err != nil || len(list) != 2 || list[0].Name != "blog" {
		t.Fatalf("%+v %v", list, err)
	}
	if err := s.DeleteSpec("shop"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSpec("shop"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	// Names that could escape the directory never touch the filesystem.
	for _, bad := range []string{"../x", "a/b", "", ".", ".."} {
		if _, err := s.PutSpec(bad, testSpec(""), now); err == nil {
			t.Errorf("PutSpec(%q) succeeded", bad)
		}
		if _, err := s.GetSpec(bad); !errors.Is(err, ErrNotFound) {
			t.Errorf("GetSpec(%q) = %v", bad, err)
		}
	}
}

func TestSpecWriteIsAtomicAndLeavesNoTemp(t *testing.T) {
	s := newStore(t)
	for i := range 20 {
		if _, err := s.PutSpec("shop", testSpec(""), time.Unix(int64(i), 0)); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(s.Root(), "specs"))
	if len(entries) != 1 {
		t.Fatalf("leftovers: %v", entries)
	}
}

func TestOpenCleansInterruptedWrites(t *testing.T) {
	root := filepath.Join(t.TempDir(), "s")
	s, _ := Open(root)
	stale := filepath.Join(s.Root(), "specs", ".tmp-123")
	os.WriteFile(stale, []byte("x"), 0o600)
	if _, err := Open(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("stale temp file survived Open")
	}
}

func TestCorruptSpecDoesNotHideOthers(t *testing.T) {
	s := newStore(t)
	s.PutSpec("good", testSpec(""), time.Now())
	os.WriteFile(filepath.Join(s.Root(), "specs", "bad.json"), []byte("{"), 0o600)
	list, err := s.ListSpecs()
	if len(list) != 1 || list[0].Name != "good" || err == nil || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("%+v %v", list, err)
	}
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestUploads(t *testing.T) {
	s := newStore(t)
	now := time.Now()
	data := bytes.Repeat([]byte("abc"), 1000)
	res, err := s.PutUpload(bytes.NewReader(data), 1<<20, now)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.ID) != sum(data) || res.Size != int64(len(data)) {
		t.Fatalf("%+v", res)
	}
	p := filepath.Join(s.Root(), "uploads", string(res.ID))
	if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
	// Identical content is stored once and gets the same ID.
	res2, err := s.PutUpload(bytes.NewReader(data), 1<<20, now)
	if err != nil || res2 != res {
		t.Fatalf("%+v %v", res2, err)
	}
	entries, _ := os.ReadDir(filepath.Join(s.Root(), "uploads"))
	if len(entries) != 2 { // the upload and .tmp
		t.Fatalf("entries = %v", entries)
	}
	if tmp, _ := os.ReadDir(filepath.Join(s.Root(), "uploads", ".tmp")); len(tmp) != 0 {
		t.Fatalf("temp files left: %v", tmp)
	}
	f, size, err := s.OpenUpload(string(res.ID))
	if err != nil || size != int64(len(data)) {
		t.Fatal(size, err)
	}
	got, _ := io.ReadAll(f)
	f.Close()
	if !bytes.Equal(got, data) {
		t.Fatal("content differs")
	}
	if !s.HasUpload(string(res.ID)) || s.HasUpload(strings.Repeat("0", 64)) || s.HasUpload("../x") {
		t.Fatal("HasUpload wrong")
	}
	if _, _, err := s.OpenUpload("../../etc/passwd"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestUploadSizeLimit(t *testing.T) {
	s := newStore(t)
	// Exactly at the limit is fine; one byte over is not.
	if _, err := s.PutUpload(bytes.NewReader(make([]byte, 100)), 100, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, err := s.PutUpload(bytes.NewReader(make([]byte, 101)), 100, time.Now())
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("got %v", err)
	}
	if tmp, _ := os.ReadDir(filepath.Join(s.Root(), "uploads", ".tmp")); len(tmp) != 0 {
		t.Fatalf("temp files left: %v", tmp)
	}
}

type failingReader struct{ n int }

func (f *failingReader) Read(p []byte) (int, error) {
	if f.n <= 0 {
		return 0, errors.New("connection reset")
	}
	f.n -= len(p)
	return len(p), nil
}

func TestUploadReadErrorLeavesNothing(t *testing.T) {
	s := newStore(t)
	if _, err := s.PutUpload(&failingReader{n: 10}, 1<<20, time.Now()); err == nil {
		t.Fatal("expected error")
	}
	entries, _ := os.ReadDir(filepath.Join(s.Root(), "uploads"))
	tmp, _ := os.ReadDir(filepath.Join(s.Root(), "uploads", ".tmp"))
	if len(entries) != 1 || len(tmp) != 0 {
		t.Fatalf("%v %v", entries, tmp)
	}
}

func TestUploadGC(t *testing.T) {
	s := newStore(t)
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	put := func(content string, at time.Time) string {
		r, err := s.PutUpload(strings.NewReader(content), 1<<10, at)
		if err != nil {
			t.Fatal(err)
		}
		return string(r.ID)
	}
	old := put("old", t0)
	referenced := put("referenced", t0)
	extra := put("extra", t0)
	fresh := put("fresh", t0.Add(23*time.Hour))
	renewed := put("renewed", t0)
	s.PutSpec("shop", testSpec(referenced), t0)

	now := t0.Add(25 * time.Hour)
	// Uploading identical content again restarts the clock.
	put("renewed", now.Add(-time.Hour))

	n, err := s.GCUploads(now, map[string]bool{extra: true})
	if err != nil || n != 1 {
		t.Fatalf("removed %d, %v", n, err)
	}
	for id, want := range map[string]bool{old: false, referenced: true, extra: true, fresh: true, renewed: true} {
		if s.HasUpload(id) != want {
			t.Errorf("upload %s: present = %v, want %v", id[:8], !want, want)
		}
	}
	// Once the spec stops referring to it, the next collection removes it.
	s.PutSpec("shop", testSpec(""), now)
	if n, _ := s.GCUploads(now.Add(25*time.Hour), nil); n != 4 {
		t.Fatalf("removed %d, want 4", n)
	}
}

func TestPutSpecProtectsItsUploadsFromGC(t *testing.T) {
	s := newStore(t)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r, _ := s.PutUpload(strings.NewReader("x"), 10, t0)
	now := t0.Add(48 * time.Hour)
	s.PutSpec("shop", testSpec(string(r.ID)), now)
	// Even without the reference, PutSpec refreshed the file's age.
	s.DeleteSpec("shop")
	if n, _ := s.GCUploads(now.Add(time.Hour), nil); n != 0 {
		t.Fatalf("removed %d", n)
	}
}

func TestGCRefusesWhenASpecIsUnreadable(t *testing.T) {
	s := newStore(t)
	r, _ := s.PutUpload(strings.NewReader("x"), 10, time.Unix(0, 0))
	os.WriteFile(filepath.Join(s.Root(), "specs", "bad.json"), []byte("{"), 0o600)
	if n, err := s.GCUploads(time.Now(), nil); err == nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	if !s.HasUpload(string(r.ID)) {
		t.Fatal("deleted an upload that the unreadable spec may refer to")
	}
}

func TestGCStaleTempFiles(t *testing.T) {
	s := newStore(t)
	p := filepath.Join(s.Root(), "uploads", ".tmp", "up-old")
	os.WriteFile(p, []byte("x"), 0o600)
	old := time.Now().Add(-25 * time.Hour)
	os.Chtimes(p, old, old)
	fresh := filepath.Join(s.Root(), "uploads", ".tmp", "up-new")
	os.WriteFile(fresh, []byte("x"), 0o600)
	s.GCUploads(time.Now(), nil)
	if _, err := os.Stat(p); err == nil {
		t.Error("stale temp survived")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("in-progress temp was deleted")
	}
}

func TestConcurrentIdenticalUploadsAndGC(t *testing.T) {
	s := newStore(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				_, err := s.PutUpload(strings.NewReader("same"), 100, time.Now().Add(-2*time.Hour))
				if err != nil {
					t.Error(err)
					return
				}
				s.GCUploads(time.Now().Add(23*time.Hour), nil)
			}
		}()
	}
	wg.Wait()
}

func newID() string { return uuid.NewString() }

func TestEventLogAppendAndRead(t *testing.T) {
	s := newStore(t)
	id := newID()
	l, err := s.OpenEventLog(id)
	if err != nil {
		t.Fatal(err)
	}
	r, err := l.NewReader()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("empty log: %v", err)
	}
	for i := range 3 {
		if err := l.Append([]byte(fmt.Sprintf(`{"n":%d}`, i))); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		rec, err := r.Next()
		if err != nil || string(rec) != fmt.Sprintf(`{"n":%d}`, i) {
			t.Fatalf("%q %v", rec, err)
		}
	}
	if _, err := r.Next(); err != io.EOF {
		t.Fatal(err)
	}
	// The same reader sees records appended after it hit EOF.
	l.Append([]byte(`{"n":3}`))
	if rec, err := r.Next(); err != nil || string(rec) != `{"n":3}` {
		t.Fatalf("%q %v", rec, err)
	}
	last, err := l.LastRecord()
	if err != nil || string(last) != `{"n":3}` {
		t.Fatalf("%q %v", last, err)
	}
	if err := l.Append([]byte("a\nb")); err == nil {
		t.Error("newline accepted")
	}
	if err := l.Append(make([]byte, MaxRecordSize)); err == nil {
		t.Error("oversize record accepted")
	}
	st, _ := os.Stat(filepath.Join(s.Root(), "operations", id+".events"))
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	l.Close()
	if err := l.Append([]byte("x")); err == nil {
		t.Error("append after close")
	}
	// A reader opened before Close keeps working.
	if _, err := r.Next(); err != io.EOF {
		t.Fatal(err)
	}
}

func TestEventLogReplayWhileWriting(t *testing.T) {
	s := newStore(t)
	l, _ := s.OpenEventLog(newID())
	const total = 1500
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range total {
			// Records of varying length so reads straddle record boundaries.
			pad := strings.Repeat("x", (i%7)*3000)
			if err := l.Append([]byte(fmt.Sprintf(`{"n":%d,"pad":"%s"}`, i, pad))); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := l.NewReader()
			if err != nil {
				t.Error(err)
				return
			}
			defer r.Close()
			for n := 0; n < total; {
				rec, err := r.Next()
				if err == io.EOF {
					time.Sleep(time.Millisecond)
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				want := fmt.Sprintf(`{"n":%d,`, n)
				if !strings.HasPrefix(string(rec), want) || !strings.HasSuffix(string(rec), `"}`) {
					t.Errorf("record %d torn or out of order: %.40q", n, rec)
					return
				}
				n++
			}
		}()
	}
	wg.Wait()
	<-done
}

func TestEventLogRecoversFromTornTail(t *testing.T) {
	s := newStore(t)
	id := newID()
	l, _ := s.OpenEventLog(id)
	l.Append([]byte(`{"n":1}`))
	l.Append([]byte(`{"n":2}`))
	l.Close()
	p := filepath.Join(s.Root(), "operations", id+".events")
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"n":3,"tor`)
	f.Close()

	ro, err := s.OpenEventLogReadOnly(id)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := ro.NewReader()
	var got []string
	for {
		rec, err := r.Next()
		if err != nil {
			break
		}
		got = append(got, string(rec))
	}
	r.Close()
	if len(got) != 2 {
		t.Fatalf("read-only reader saw %v", got)
	}
	if err := ro.Append([]byte("x")); err == nil {
		t.Error("read-only log accepted a write")
	}

	l2, err := s.OpenEventLog(id)
	if err != nil {
		t.Fatal(err)
	}
	if last, _ := l2.LastRecord(); string(last) != `{"n":2}` {
		t.Fatalf("last = %q", last)
	}
	l2.Append([]byte(`{"n":3}`))
	l2.Close()
	data, _ := os.ReadFile(p)
	if string(data) != "{\"n\":1}\n{\"n\":2}\n{\"n\":3}\n" {
		t.Fatalf("file = %q", data)
	}
}

func TestEventLogEdgeCases(t *testing.T) {
	s := newStore(t)
	if _, err := s.OpenEventLog("../x"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if _, err := s.OpenEventLogReadOnly(newID()); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	l, _ := s.OpenEventLog(newID())
	if rec, err := l.LastRecord(); rec != nil || err != nil {
		t.Errorf("%q %v", rec, err)
	}
	// A record larger than the read chunk is found backwards.
	big := strings.Repeat("y", 100<<10)
	l.Append([]byte("first"))
	l.Append([]byte(big))
	if rec, _ := l.LastRecord(); string(rec) != big {
		t.Errorf("big last record: %d bytes", len(rec))
	}
	l.Close()
}

func TestOperationRecords(t *testing.T) {
	s := newStore(t)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var ids []string
	for i := range 5 {
		id := newID()
		ids = append(ids, id)
		status := api.OpSucceeded
		if i == 0 {
			status = api.OpRunning
		}
		err := s.SaveOperation(OpRecord{
			Operation: api.Operation{ID: id, Action: api.ActionUp, Status: status, CreatedAt: t0.Add(time.Duration(i) * time.Minute)},
			Params:    []byte(`{"a":1}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		l, _ := s.OpenEventLog(id)
		l.Append([]byte("{}"))
		l.Close()
	}
	recs, err := s.LoadOperations()
	if err != nil || len(recs) != 5 || recs[0].Operation.ID != ids[0] || string(recs[0].Params) != `{"a":1}` {
		t.Fatalf("%+v %v", recs, err)
	}
	// The oldest is still running, so pruning to 2 removes 1 and 2 only.
	removed, err := s.PruneOperations(2)
	if err != nil || len(removed) != 2 {
		t.Fatalf("%v %v", removed, err)
	}
	recs, _ = s.LoadOperations()
	if len(recs) != 3 || recs[0].Operation.ID != ids[0] {
		t.Fatalf("%+v", recs)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), "operations", ids[1]+".events")); err == nil {
		t.Error("event log of a pruned operation survived")
	}
	if err := s.DeleteOperation("nope"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	// A damaged record is reported, not fatal.
	os.WriteFile(filepath.Join(s.Root(), "operations", newID()+".json"), []byte("{"), 0o600)
	recs, err = s.LoadOperations()
	if len(recs) != 3 || err == nil {
		t.Fatalf("%d %v", len(recs), err)
	}
}

func TestCreateSpecIsExclusive(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rec, err := s.CreateSpec("scratch", testSpec(""), "images:debian/13", "abc123abc123", now)
	if err != nil || rec.LaunchedFrom != "images:debian/13" {
		t.Fatal(rec, err)
	}
	if _, err := s.CreateSpec("scratch", testSpec(""), "other", "", now); !errors.Is(err, ErrExists) {
		t.Fatalf("second create: %v", err)
	}
	got, err := s.GetSpec("scratch")
	if err != nil || got.LaunchedFrom != "images:debian/13" {
		t.Fatalf("%+v %v", got, err)
	}
	st, err := os.Stat(filepath.Join(s.Root(), "specs", "scratch.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
	// An ordinary put makes it an ordinary environment.
	if _, err := s.PutSpec("scratch", testSpec(""), now); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetSpec("scratch"); got.LaunchedFrom != "" {
		t.Fatalf("launched_from survived a put: %+v", got)
	}
	// After it is forgotten the name is free again.
	if err := s.DeleteSpec("scratch"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSpec("scratch", testSpec(""), "x", "", now); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(s.Root(), "specs"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp") {
			t.Fatalf("temporary file left: %s", e.Name())
		}
	}
}

func TestCreateSpecRaceHasOneWinner(t *testing.T) {
	s := newStore(t)
	const n = 16
	var wg sync.WaitGroup
	var wins, exists atomic.Int32
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch _, err := s.CreateSpec("scratch", testSpec(""), "box", "", time.Now()); {
			case err == nil:
				wins.Add(1)
			case errors.Is(err, ErrExists):
				exists.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 || exists.Load() != n-1 {
		t.Fatalf("%d winners, %d refused", wins.Load(), exists.Load())
	}
}

func TestSpecWrittenBeforeLaunchesStillLoads(t *testing.T) {
	s := newStore(t)
	old := `{"name":"shop","updated_at":"2025-01-01T00:00:00Z","spec":{"project_path":"/p","owner":{"uid":7,"gid":8},"machines":[{"name":"web","box":"b"}]}}`
	if err := os.WriteFile(filepath.Join(s.Root(), "specs", "shop.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetSpec("shop")
	if err != nil || got.LaunchedFrom != "" || got.Spec.Owner != (api.Owner{UID: 7, GID: 8}) || got.Spec.ProjectPath != "/p" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestDeleteLaunchedSpecOnlyDeletesWhatWasRead(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	read, err := s.CreateSpec("scratch", testSpec(""), "box", "abc123abc123", now)
	if err != nil || read.LaunchedBoxID != "abc123abc123" {
		t.Fatal(read, err)
	}
	if got, _ := s.GetSpec("scratch"); got.LaunchedBoxID != "abc123abc123" {
		t.Fatalf("the box id is not stored: %+v", got)
	}

	// A put between the read and the delete: the new spec is not the launched
	// record that was read, and stays.
	if _, err := s.PutSpec("scratch", testSpec(""), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeleteLaunchedSpec(read); err != nil || ok {
		t.Fatalf("deleted a spec that was put after the read: %v %v", ok, err)
	}
	got, err := s.GetSpec("scratch")
	if err != nil || got.LaunchedFrom != "" || got.LaunchedBoxID != "" {
		t.Fatalf("%+v %v", got, err)
	}
	// An ordinary record is never deleted this way, even by one that claims to be launched.
	if ok, _ := s.DeleteLaunchedSpec(got); ok {
		t.Fatal("deleted an ordinary environment")
	}
	if ok, _ := s.DeleteLaunchedSpec(read); ok {
		t.Fatal("deleted an ordinary environment with a stale read")
	}

	// Still the one that was read: deleted.
	if err := s.DeleteSpec("scratch"); err != nil {
		t.Fatal(err)
	}
	read, err = s.CreateSpec("scratch", testSpec(""), "box", "abc123abc123", now)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeleteLaunchedSpec(read); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if _, err := s.GetSpec("scratch"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, err := s.DeleteLaunchedSpec(read); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a spec that is gone: %v", err)
	}
}
