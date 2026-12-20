package winbuild

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

type fixture struct {
	d      *Drivers
	srv    *httptest.Server
	hits   atomic.Int32
	virtio []byte
	msi    []byte
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{virtio: []byte(strings.Repeat("virtio", 1000)), msi: []byte("an installer")}
	mux := http.NewServeMux()
	mux.HandleFunc("/virtio.iso", func(w http.ResponseWriter, r *http.Request) { f.hits.Add(1); w.Write(f.virtio) })
	mux.HandleFunc("/winfsp.msi", func(w http.ResponseWriter, r *http.Request) { f.hits.Add(1); w.Write(f.msi) })
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/plain", http.StatusFound)
	})
	mux.HandleFunc("/missing", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	f.d = &Drivers{Dir: filepath.Join(t.TempDir(), "drivers"), HTTP: f.srv.Client(),
		Virtio: Driver{Name: "virtio", File: "virtio-win-9.iso", URL: f.srv.URL + "/virtio.iso", SHA256: sum(f.virtio), Size: int64(len(f.virtio))},
		WinFsp: Driver{Name: "winfsp", File: "winfsp-9.msi", URL: f.srv.URL + "/winfsp.msi", SHA256: sum(f.msi), Size: int64(len(f.msi))},
		Free:   func(string) (uint64, error) { return 1 << 40, nil }}
	return f
}

func TestDriversAreNotFetchedWithoutAgreement(t *testing.T) {
	f := newFixture(t)
	_, err := f.d.Ensure(context.Background(), false, nil)
	if err == nil || !strings.Contains(err.Error(), "wasn't agreed") {
		t.Fatalf("err = %v", err)
	}
	if f.hits.Load() != 0 {
		t.Fatalf("the server was asked %d times without agreement", f.hits.Load())
	}
	if m := f.d.Missing(); len(m) != 2 {
		t.Fatalf("missing = %v", m)
	}
}

func TestDriversFetchThenCache(t *testing.T) {
	f := newFixture(t)
	var pcts []int
	p, err := f.d.Ensure(context.Background(), true, func(_ string, pct int) { pcts = append(pcts, pct) })
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p.Virtio); string(got) != string(f.virtio) {
		t.Errorf("virtio content differs")
	}
	if p.VirtioDropped || p.WinFspSHA256 != sum(f.msi) || filepath.Base(p.WinFsp) != "winfsp-9.msi" {
		t.Errorf("%+v", p)
	}
	if len(pcts) == 0 {
		t.Errorf("no progress was reported")
	}
	if m := f.d.Missing(); len(m) != 0 {
		t.Errorf("still missing %v", m)
	}
	// from the cache: no agreement and no network needed
	hits := f.hits.Load()
	if _, err := f.d.Ensure(context.Background(), false, nil); err != nil {
		t.Fatal(err)
	}
	if f.hits.Load() != hits {
		t.Errorf("fetched again")
	}
	// no temporary files stay
	ents, _ := os.ReadDir(f.d.Dir)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".part") {
			t.Errorf("left %s", e.Name())
		}
	}
}

func TestDriversWrongChecksumIsNeverUsed(t *testing.T) {
	f := newFixture(t)
	f.d.Virtio.SHA256 = strings.Repeat("0", 64)
	_, err := f.d.Ensure(context.Background(), true, nil)
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.d.Dir, "virtio-win-9.iso")); err == nil {
		t.Errorf("a file with the wrong hash was kept")
	}
	ents, _ := os.ReadDir(f.d.Dir)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".part") {
			t.Errorf("left %s", e.Name())
		}
	}
}

func TestDriversSizeLimits(t *testing.T) {
	f := newFixture(t)
	f.d.Virtio.Size = int64(len(f.virtio)) - 1 // the server sends more than the pin says
	if _, err := f.d.Ensure(context.Background(), true, nil); err == nil {
		t.Fatal("a file larger than the pinned size was taken")
	}
	f = newFixture(t)
	f.d.Virtio.Size = int64(len(f.virtio)) + 5 // and less
	if _, err := f.d.Ensure(context.Background(), true, nil); err == nil {
		t.Fatal("a file smaller than the pinned size was taken")
	}
}

func TestDriversHTTPErrorsAndRedirects(t *testing.T) {
	f := newFixture(t)
	f.d.WinFsp.URL = f.srv.URL + "/missing"
	if _, err := f.d.Ensure(context.Background(), true, nil); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("err = %v", err)
	}
	f.d.WinFsp.URL = f.srv.URL + "/moved"
	if _, err := f.d.Ensure(context.Background(), true, nil); err == nil || !strings.Contains(err.Error(), "https") {
		t.Errorf("a redirect to plain http was followed: %v", err)
	}
	f.d.WinFsp.URL = "http://example.com/x.msi"
	if _, err := f.d.Ensure(context.Background(), true, nil); err == nil || !strings.Contains(err.Error(), "https") {
		t.Errorf("a plain http address was accepted: %v", err)
	}
}

func TestDriversCachedFileIsCheckedEveryTime(t *testing.T) {
	f := newFixture(t)
	if _, err := f.d.Ensure(context.Background(), true, nil); err != nil {
		t.Fatal(err)
	}
	// same size, other content
	bad := []byte(strings.Repeat("evil!!", 1000))
	if err := os.WriteFile(filepath.Join(f.d.Dir, "virtio-win-9.iso"), bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.Ensure(context.Background(), true, nil); err == nil || !strings.Contains(err.Error(), "expected checksum") {
		t.Fatalf("a changed cached file was used: %v", err)
	}
}

func TestDriversDroppedVirtioDisc(t *testing.T) {
	f := newFixture(t)
	if err := os.MkdirAll(f.d.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.d.Dir, DroppedVirtio), []byte("the person's own"), 0o644); err != nil {
		t.Fatal(err)
	}
	if v, w := f.d.Have(); !v || w {
		t.Fatalf("have = %v %v", v, w)
	}
	// only WinFsp is fetched
	p, err := f.d.Ensure(context.Background(), true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !p.VirtioDropped || filepath.Base(p.Virtio) != DroppedVirtio {
		t.Errorf("%+v", p)
	}
	if f.hits.Load() != 1 {
		t.Errorf("the server was asked %d times, want 1 (WinFsp only)", f.hits.Load())
	}
}

func TestDriversStalePartsAreRemoved(t *testing.T) {
	f := newFixture(t)
	os.MkdirAll(f.d.Dir, 0o755)
	part := filepath.Join(f.d.Dir, "virtio-win-9.iso.part-123")
	os.WriteFile(part, []byte("x"), 0o644)
	if _, err := f.d.Ensure(context.Background(), true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(part); err == nil {
		t.Errorf("a leftover download was kept")
	}
}

func TestDriversNotEnoughSpace(t *testing.T) {
	f := newFixture(t)
	f.d.Free = func(string) (uint64, error) { return 10, nil }
	if _, err := f.d.Ensure(context.Background(), true, nil); err == nil || !strings.Contains(err.Error(), "free disk space") {
		t.Fatalf("err = %v", err)
	}
}

func TestDriversCancel(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.d.Ensure(ctx, true, nil); err == nil {
		t.Fatal("no error after cancel")
	}
}

func TestPinnedDriversAreWellFormed(t *testing.T) {
	for _, d := range []Driver{VirtioWin, WinFsp} {
		if !strings.HasPrefix(d.URL, "https://") || len(d.SHA256) != 64 || d.Size <= 0 || d.File == "" || d.Maker == "" {
			t.Errorf("%+v", d)
		}
	}
	if !msiRe.MatchString(WinFsp.File) {
		t.Errorf("the pinned WinFsp name %q doesn't pass the name check of the answer file", WinFsp.File)
	}
}

func TestPrecheck(t *testing.T) {
	f := newFixture(t)
	b := New(Options{Drivers: f.d})
	ref := b.Precheck(api.WindowsBoxCreate{})
	if ref == nil || ref.Pointer != "/fetch_drivers" || !strings.Contains(ref.Reason, f.d.Dir) {
		t.Fatalf("%+v", ref)
	}
	if b.Precheck(api.WindowsBoxCreate{FetchDrivers: true}) != nil {
		t.Errorf("refused although the person agreed")
	}
	if _, err := f.d.Ensure(context.Background(), true, nil); err != nil {
		t.Fatal(err)
	}
	if b.Precheck(api.WindowsBoxCreate{}) != nil {
		t.Errorf("refused although the drivers are here")
	}
}

func TestHangDetector(t *testing.T) {
	t0 := time.Unix(0, 0)
	h := hangDetector{window: 3 * time.Minute}
	step := func(min float64, disk int64, hash string, watched bool) bool {
		_, hung := h.Observe(t0.Add(time.Duration(min*float64(time.Minute))), disk, hash, watched)
		return hung
	}
	if step(0, 100<<20, "a", false) {
		t.Fatal("hung at once")
	}
	if step(2, 100<<20, "a", false) {
		t.Fatal("hung after 2 minutes")
	}
	if step(2.5, 150<<20, "a", false) { // the disk grew: working
		t.Fatal("hung although the disk grew")
	}
	if step(5, 150<<20, "a", false) {
		t.Fatal("hung 2.5 minutes after the last growth")
	}
	if !step(5.6, 150<<20, "a", false) {
		t.Fatal("not hung after 3 minutes flat")
	}
	// a changed picture counts
	h = hangDetector{window: 3 * time.Minute}
	step(0, 0, "a", false)
	step(2, 0, "b", false)
	if step(4, 0, "b", false) {
		t.Fatal("hung 2 minutes after the picture changed")
	}
	if !step(5.1, 0, "b", false) {
		t.Fatal("not hung")
	}
	// someone watching counts; a disk that shrinks and regrows doesn't
	h = hangDetector{window: 3 * time.Minute}
	step(0, 500<<20, "a", false)
	if step(10, 500<<20, "", true) {
		t.Fatal("hung while somebody was watching")
	}
	h = hangDetector{window: 3 * time.Minute}
	step(0, 500<<20, "a", false)
	step(1, 400<<20, "a", false)
	if !step(3.5, 500<<20, "a", false) {
		t.Fatal("regrowing to where it was counted as growth")
	}
	// no figures at all and no picture: nothing is learnt, so after the window it says stuck
	h = hangDetector{window: time.Minute}
	step(0, 0, "", false)
	if !step(2, 0, "", false) {
		t.Fatal("not hung with nothing to see")
	}
}

func TestLimitedWriter(t *testing.T) {
	var b strings.Builder
	w := &limitedWriter{w: &b, n: 5}
	w.Write([]byte("abc"))
	if n, err := w.Write([]byte("defgh")); n != 5 || err != nil {
		t.Fatal(n, err)
	}
	if b.String() != "abcde" {
		t.Fatal(b.String())
	}
}
