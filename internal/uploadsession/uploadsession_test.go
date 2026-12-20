package uploadsession

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/state"
)

func newMgr(t *testing.T, o Options) (*Manager, *state.Store) {
	t.Helper()
	st, err := state.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	o.Store = st
	if o.FreeSpace == nil {
		o.FreeSpace = func(string) (uint64, error) { return 1 << 40, nil }
	}
	return New(o), st
}

func kindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return 0
}

func TestPiecesInOrderAndFinish(t *testing.T) {
	m, st := newMgr(t, Options{})
	data := bytes.Repeat([]byte("windows"), 1000)
	s, err := m.Create("c", int64(len(data)), "x.iso")
	if err != nil {
		t.Fatal(err)
	}
	for off := 0; off < len(data); off += 3000 {
		end := min(off+3000, len(data))
		s, err = m.Piece("c", s.ID, int64(off), bytes.NewReader(data[off:end]))
		if err != nil {
			t.Fatal(err)
		}
	}
	if s.Received != int64(len(data)) {
		t.Fatalf("received %d", s.Received)
	}
	res, err := m.Finish("c", s.ID)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if string(res.ID) != hex.EncodeToString(sum[:]) || res.Size != int64(len(data)) {
		t.Fatalf("result %+v", res)
	}
	got, _ := os.ReadFile(filepath.Join(st.Root(), "uploads", string(res.ID)))
	if !bytes.Equal(got, data) {
		t.Fatal("stored content differs")
	}
	if m.Count() != 0 {
		t.Fatal("session kept")
	}
	if left, _ := os.ReadDir(st.UploadTempDir()); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestResendOutOfOrderAndDiffering(t *testing.T) {
	m, _ := newMgr(t, Options{})
	s, _ := m.Create("c", 10, "")
	if _, err := m.Piece("c", s.ID, 0, strings.NewReader("abcd")); err != nil {
		t.Fatal(err)
	}
	// The same piece again: fine, nothing changes.
	got, err := m.Piece("c", s.ID, 0, strings.NewReader("abcd"))
	if err != nil || got.Received != 4 {
		t.Fatalf("resend: %v %+v", err, got)
	}
	// Inside, with the same bytes.
	if _, err := m.Piece("c", s.ID, 1, strings.NewReader("bc")); err != nil {
		t.Fatal(err)
	}
	// Other bytes.
	if err := func() error { _, err := m.Piece("c", s.ID, 0, strings.NewReader("abXd")); return err }(); kindOf(err) != KindDiffers {
		t.Fatalf("differing resend: %v", err)
	}
	// A gap, and a piece that straddles.
	for _, off := range []int64{6, 2} {
		_, err := m.Piece("c", s.ID, off, strings.NewReader("efgh"))
		var e *Error
		if !errors.As(err, &e) || e.Kind != KindOffset || e.Received != 4 {
			t.Fatalf("offset %d: %v", off, err)
		}
	}
	// Past the size, empty.
	if _, err := m.Piece("c", s.ID, 4, strings.NewReader("efghijkl")); kindOf(err) != KindInvalid {
		t.Fatalf("past the size: %v", err)
	}
	if _, err := m.Piece("c", s.ID, 4, strings.NewReader("")); kindOf(err) != KindInvalid {
		t.Fatalf("empty: %v", err)
	}
	// Not finished yet.
	if _, err := m.Finish("c", s.ID); kindOf(err) != KindIncomplete {
		t.Fatalf("finish early: %v", err)
	}
}

func TestPieceTooLarge(t *testing.T) {
	m, _ := newMgr(t, Options{})
	s, _ := m.Create("c", 100<<20, "")
	_, err := m.Piece("c", s.ID, 0, bytes.NewReader(make([]byte, api.UploadPieceMax+1)))
	if kindOf(err) != KindTooLarge {
		t.Fatalf("%v", err)
	}
	if _, err := m.Piece("c", s.ID, 0, bytes.NewReader(make([]byte, api.UploadPieceMax))); err != nil {
		t.Fatal(err)
	}
}

func TestLimitsAndOwnership(t *testing.T) {
	m, _ := newMgr(t, Options{MaxSessions: 2, MaxBytes: 100})
	a, err := m.Create("a", 40, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create("a", 70, ""); kindOf(err) != KindLimit {
		t.Fatalf("bytes: %v", err)
	}
	if _, err := m.Create("a", 10, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create("a", 10, ""); kindOf(err) != KindLimit {
		t.Fatalf("sessions: %v", err)
	}
	if _, err := m.Create("b", 40, ""); err != nil {
		t.Fatalf("another caller has its own bounds: %v", err)
	}
	// Another caller's session doesn't exist.
	if _, err := m.Get("b", a.ID); kindOf(err) != KindNotFound {
		t.Fatalf("get: %v", err)
	}
	if _, err := m.Piece("b", a.ID, 0, strings.NewReader("x")); kindOf(err) != KindNotFound {
		t.Fatalf("piece: %v", err)
	}
	if err := m.Delete("b", a.ID); kindOf(err) != KindNotFound {
		t.Fatalf("delete: %v", err)
	}
	if _, err := m.Create("a", 0, ""); kindOf(err) != KindInvalid {
		t.Fatalf("zero: %v", err)
	}
	if _, err := New(Options{Store: m.o.Store, MaxSize: 50}).Create("a", 51, ""); kindOf(err) != KindTooLarge {
		t.Fatalf("too large: %v", err)
	}
}

func TestFreeSpaceCountsOtherSessions(t *testing.T) {
	free := uint64(1000)
	m, _ := newMgr(t, Options{Margin: 100, FreeSpace: func(string) (uint64, error) { return free, nil }})
	if _, err := m.Create("a", 901, ""); kindOf(err) != KindNoSpace {
		t.Fatalf("too big for the disk: %v", err)
	}
	if _, err := m.Create("a", 600, ""); err != nil {
		t.Fatal(err)
	}
	// 600 are still to come: with the margin, 301 more do not fit.
	if _, err := m.Create("b", 301, ""); kindOf(err) != KindNoSpace {
		t.Fatalf("second session: %v", err)
	}
	if _, err := m.Create("b", 200, ""); err != nil {
		t.Fatal(err)
	}
}

func TestExpireAndDelete(t *testing.T) {
	now := time.Now()
	m, st := newMgr(t, Options{Now: func() time.Time { return now }})
	s, _ := m.Create("c", 10, "")
	_, _ = m.Piece("c", s.ID, 0, strings.NewReader("abc"))
	now = now.Add(23 * time.Hour)
	if n := m.Expire(now); n != 0 {
		t.Fatalf("expired early: %d", n)
	}
	// A piece restarts the clock.
	_, _ = m.Piece("c", s.ID, 3, strings.NewReader("def"))
	now = now.Add(23 * time.Hour)
	if n := m.Expire(now); n != 0 {
		t.Fatalf("clock was not restarted: %d", n)
	}
	now = now.Add(2 * time.Hour)
	if n := m.Expire(now); n != 1 {
		t.Fatalf("not expired: %d", n)
	}
	if left, _ := os.ReadDir(st.UploadTempDir()); len(left) != 0 {
		t.Fatalf("file kept: %v", left)
	}
	if _, err := m.Get("c", s.ID); kindOf(err) != KindNotFound {
		t.Fatal(err)
	}
	s2, _ := m.Create("c", 10, "")
	if err := m.Delete("c", s2.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(st.UploadTempDir()); len(left) != 0 {
		t.Fatalf("file kept: %v", left)
	}
}

func TestRestartRemovesSessionFiles(t *testing.T) {
	m, st := newMgr(t, Options{})
	s, _ := m.Create("c", 10, "")
	_, _ = m.Piece("c", s.ID, 0, strings.NewReader("abc"))
	root := st.Root()
	if left, _ := os.ReadDir(st.UploadTempDir()); len(left) != 1 {
		t.Fatalf("no session file: %v", left)
	}
	st2, err := state.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(st2.UploadTempDir()); len(left) != 0 {
		t.Fatalf("left after a restart: %v", left)
	}
}

func TestFinishSameContentTwice(t *testing.T) {
	m, _ := newMgr(t, Options{})
	var ids []api.UploadID
	for range 2 {
		s, _ := m.Create("c", 4, "")
		_, _ = m.Piece("c", s.ID, 0, strings.NewReader("same"))
		r, err := m.Finish("c", s.ID)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	if ids[0] != ids[1] {
		t.Fatal("different IDs for the same content")
	}
}
