package isoinspect

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

// The test binary is also the child.
func TestMain(m *testing.M) {
	if os.Getenv(Env) == "1" && len(os.Args) > 1 && os.Args[1] == "inspect-iso" {
		os.Exit(Main(os.Args[2:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func open(t *testing.T, path string) func() (*os.File, int64, error) {
	return func() (*os.File, int64, error) {
		f, err := os.Open(path)
		if err != nil {
			return nil, 0, err
		}
		st, _ := f.Stat()
		return f, st.Size(), nil
	}
}

func TestChildRefusesANonWindowsFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.iso")
	if err := os.WriteFile(p, []byte(strings.Repeat("not an iso ", 100000)), 0o600); err != nil {
		t.Fatal(err)
	}
	i := &Inspector{}
	_, err := i.Inspect(context.Background(), "a", open(t, p))
	var r *Refused
	if !errors.As(err, &r) || !strings.Contains(r.Message, "not a Windows installation disc") {
		t.Fatalf("got %v", err)
	}
}

func TestChildRefusesAnEmptyAndATinyFile(t *testing.T) {
	for _, n := range []int{0, 7} {
		p := filepath.Join(t.TempDir(), "x.iso")
		_ = os.WriteFile(p, make([]byte, n), 0o600)
		_, err := (&Inspector{}).Inspect(context.Background(), "a", open(t, p))
		var r *Refused
		if !errors.As(err, &r) {
			t.Fatalf("%d bytes: %v", n, err)
		}
	}
}

func TestMainRefusesToRunByHand(t *testing.T) {
	t.Setenv(Env, "")
	var out, errOut strings.Builder
	if code := Main([]string{"1"}, &out, &errOut); code != 2 {
		t.Fatalf("exit %d", code)
	}
}

func TestCacheAndFailuresAreNotCached(t *testing.T) {
	var calls atomic.Int32
	disc := &api.WindowsISO{Product: "P"}
	i := &Inspector{Run: func(ctx context.Context, f *os.File, size int64) (*api.WindowsISO, error) {
		switch calls.Add(1) {
		case 1:
			return nil, errors.New("transient")
		case 2:
			return disc, nil
		}
		return nil, errors.New("must not be asked again")
	}}
	p := filepath.Join(t.TempDir(), "x")
	_ = os.WriteFile(p, []byte("x"), 0o600)
	if _, err := i.Inspect(context.Background(), "id", open(t, p)); err == nil {
		t.Fatal("no error")
	}
	for range 3 {
		d, err := i.Inspect(context.Background(), "id", open(t, p))
		if err != nil || d.Product != "P" {
			t.Fatalf("%v %v", d, err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("%d runs", calls.Load())
	}
}

func TestRefusalIsCached(t *testing.T) {
	var calls atomic.Int32
	i := &Inspector{Run: func(ctx context.Context, f *os.File, size int64) (*api.WindowsISO, error) {
		calls.Add(1)
		return nil, &Refused{Message: "no"}
	}}
	p := filepath.Join(t.TempDir(), "x")
	_ = os.WriteFile(p, []byte("x"), 0o600)
	for range 3 {
		if _, err := i.Inspect(context.Background(), "id", open(t, p)); err == nil || err.Error() != "no" {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("%d runs", calls.Load())
	}
}

func TestRunCommandOutcomes(t *testing.T) {
	f, _ := os.Open(os.DevNull)
	defer f.Close()
	run := func(script string, timeout time.Duration) (*api.WindowsISO, error) {
		return runCommand(context.Background(), "/bin/sh", []string{"-c", script}, f, timeout)
	}
	var r *Refused
	if _, err := run("exec sleep 30", 300*time.Millisecond); !errors.As(err, &r) || !strings.Contains(r.Message, "took too long") {
		t.Fatalf("timeout: %v", err)
	}
	if _, err := run("exit 1", 5*time.Second); !errors.As(err, &r) || !strings.Contains(r.Message, "could not be read") {
		t.Fatalf("died: %v", err)
	}
	if _, err := run(`echo '{"refused":"nope"}'`, 5*time.Second); !errors.As(err, &r) || r.Message != "nope" {
		t.Fatalf("refused: %v", err)
	}
	d, err := run(`echo '{"disc":{"product":"P"}}'`, 5*time.Second)
	if err != nil || d.Product != "P" {
		t.Fatalf("ok: %v %v", d, err)
	}
	// More output than allowed is a failure, not memory.
	if _, err := run("head -c 20000000 /dev/zero | tr '\\0' a", 5*time.Second); !errors.As(err, &r) {
		t.Fatalf("flood: %v", err)
	}
}

// The child limits itself: it can't grow past its address space.
func TestChildHasAMemoryLimit(t *testing.T) {
	if os.Getenv("ISOINSPECT_PROBE") == "1" {
		return
	}
	// Re-run this test binary as a child that applies the limits and then tries to allocate 3 GiB.
	f, _ := os.Open(os.DevNull)
	defer f.Close()
	_, err := runCommand(context.Background(), os.Args[0], []string{"-test.run=TestProbeAllocates"}, f, time.Minute)
	var r *Refused
	if !errors.As(err, &r) {
		t.Fatalf("got %v", err)
	}
}

// TestProbeAllocates runs in the child of TestChildHasAMemoryLimit: it
// applies the limits and allocates until it is stopped.
func TestProbeAllocates(t *testing.T) {
	if os.Getenv(Env) != "1" {
		t.Skip("child only")
	}
	if err := confineSelf(); err != nil {
		t.Fatal(err)
	}
	var keep [][]byte
	for i := 0; i < 8; i++ {
		b := make([]byte, 1<<30)
		for j := 0; j < len(b); j += 4096 {
			b[j] = 1
		}
		keep = append(keep, b)
	}
	// Reaching this line means that the limit didn't hold.
	os.Stdout.WriteString(`{"disc":{"product":"ALLOCATED ` + strconv.Itoa(len(keep)) + `"}}`)
}

// Real disc, as in package winiso.
func TestRealISOInTheChild(t *testing.T) {
	p := os.Getenv("WEI_TEST_WINDOWS_ISO")
	if p == "" {
		t.Skip("WEI_TEST_WINDOWS_ISO is not set")
	}
	d, err := (&Inspector{}).Inspect(context.Background(), "real", open(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.Product, "Windows Server") || len(d.Editions) < 2 || len(d.Licences) == 0 {
		t.Fatalf("%+v", d)
	}
	for _, e := range d.Editions {
		l, ok := d.Licence(e.LicenceSHA256)
		if !ok || TextSHA256(l.Text) != e.LicenceSHA256 || l.Text == "" {
			t.Fatalf("edition %+v: licence %v", e, ok)
		}
	}
	if d.TermsURL != api.WindowsTermsURL {
		t.Fatal(d.TermsURL)
	}
	t.Logf("%s %s: %d editions, %d licence(s), languages %v", d.Product, d.Version, len(d.Editions), len(d.Licences), d.Languages)
}
