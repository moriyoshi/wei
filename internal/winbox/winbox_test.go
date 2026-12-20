package winbox_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	. "github.com/moriyoshi/wei/internal/winbox"
	"github.com/moriyoshi/wei/internal/winbox/winboxtest"
)

type rec struct {
	mu    sync.Mutex
	steps []string
}

func (r *rec) Step(m string)              { r.mu.Lock(); r.steps = append(r.steps, m); r.mu.Unlock() }
func (r *rec) Progress(m string, pct int) {}
func (r *rec) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.steps...)
}

func disc() api.WindowsISO {
	return api.WindowsISO{Product: "Windows Server 2025", Editions: []api.WindowsEdition{
		{ID: "1", Name: "Standard Evaluation", Architecture: "x64", Evaluation: true, LicenceSHA256: strings.Repeat("a", 64)},
		{ID: "2", Name: "Standard", Architecture: "x64", LicenceSHA256: strings.Repeat("b", 64)},
		{ID: "3", Name: "ARM", Architecture: "arm64", LicenceSHA256: strings.Repeat("a", 64)},
	}}
}

func req(edition, key, sha string) api.WindowsBoxCreate {
	return api.WindowsBoxCreate{Upload: api.UploadID(strings.Repeat("c", 64)), Edition: edition, Name: "win", ProductKey: key,
		AcceptLicence: true, LicenceSHA256: sha}
}

func job(t *testing.T, key string) *Job {
	d := disc()
	p := filepath.Join(t.TempDir(), "x.iso")
	if err := os.WriteFile(p, []byte("iso"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := req("2", key, d.Editions[1].LicenceSHA256)
	return NewJob(p, d, d.Editions[1], r)
}

func TestCheck(t *testing.T) {
	d := disc()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	cases := []struct {
		name string
		r    api.WindowsBoxCreate
		ptr  string
		code string
	}{
		{"ok evaluation", req("1", "", a), "", ""},
		{"ok licensed", req("2", "AAAAA-BBBBB", b), "", ""},
		{"no such edition", req("9", "", a), "/edition", ""},
		{"licence not accepted", func() api.WindowsBoxCreate { r := req("1", "", a); r.AcceptLicence = false; return r }(), "/accept_licence", api.CodeLicenceNotAccepted},
		{"hash of another text", req("1", "", b), "/licence_sha256", api.CodeLicenceNotAccepted},
		{"no hash", req("1", "", ""), "/licence_sha256", api.CodeLicenceNotAccepted},
		{"key for an evaluation", req("1", "AAAAA", a), "/product_key", ""},
		{"no key for a licensed edition", req("2", "", b), "/product_key", ""},
		{"arm", req("3", "", a), "/edition", ""},
	}
	for _, c := range cases {
		_, ref := Check(c.r, d)
		switch {
		case c.ptr == "" && ref != nil:
			t.Errorf("%s: refused: %v", c.name, ref)
		case c.ptr != "" && (ref == nil || ref.Pointer != c.ptr || ref.Code != c.code):
			t.Errorf("%s: got %+v", c.name, ref)
		}
		if ref != nil && strings.Contains(ref.Reason, "AAAAA") {
			t.Errorf("%s: the key is in the reason", c.name)
		}
	}
}

func TestRunStagesInOrderAndClean(t *testing.T) {
	f := &winboxtest.Fake{}
	j := job(t, "KEY-1234")
	var r rec
	box, err := Run(context.Background(), f, j, &r, nil)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, s := range Stages {
		want = append(want, StepPrefix+string(s))
	}
	if fmt.Sprint(r.got()) != fmt.Sprint(want) {
		t.Fatalf("steps %v", r.got())
	}
	if box.Name != "win" || box.Type != api.MachineVM || box.EvaluationUntil != nil {
		t.Fatalf("box %+v", box)
	}
	if c := f.Cleanups(); len(c) != 1 || c[0].Err != nil || c[0].KeepFor != 0 {
		t.Fatalf("cleanups %+v", c)
	}
	runs := f.Runs()
	if len(runs) != len(Stages) || !runs[0].HadKey || runs[0].ISOBytes != 3 {
		t.Fatalf("runs %+v", runs)
	}
}

func TestEvaluationBoxHasADate(t *testing.T) {
	f := &winboxtest.Fake{Now: func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }}
	d := disc()
	j := NewJob("", d, d.Editions[0], req("1", "", d.Editions[0].LicenceSHA256))
	box, err := Run(context.Background(), f, j, &rec{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if box.EvaluationUntil == nil || box.EvaluationUntil.Format("2006-01-02") != "2027-05-30" {
		t.Fatalf("%v", box.EvaluationUntil)
	}
}

func TestFailureKeepsTheMachineAnHour(t *testing.T) {
	f := &winboxtest.Fake{FailAt: StageInstall, FailWith: errors.New("no driver")}
	var r rec
	_, err := Run(context.Background(), f, job(t, "K"), &r, nil)
	var se *StageError
	if !errors.As(err, &se) || se.Stage != StageInstall || !strings.Contains(err.Error(), "no driver") {
		t.Fatalf("%v", err)
	}
	if got := r.got(); got[len(got)-1] != StepPrefix+"install" {
		t.Fatalf("went on after the failure: %v", got)
	}
	c := f.Cleanups()
	if len(c) != 1 || c[0].KeepFor != time.Hour || c[0].Cancelled || c[0].Stage != StageInstall {
		t.Fatalf("%+v", c)
	}
}

func TestStageLimit(t *testing.T) {
	f := &winboxtest.Fake{Delay: 200 * time.Millisecond}
	_, err := Run(context.Background(), f, job(t, "K"), &rec{}, map[Stage]time.Duration{
		StagePrepare: time.Minute, StageInstall: 20 * time.Millisecond, StageFinish: time.Minute, StagePublish: time.Minute})
	if err == nil || !strings.Contains(err.Error(), "install") || !strings.Contains(err.Error(), "took longer") {
		t.Fatalf("%v", err)
	}
	if c := f.Cleanups(); len(c) != 1 || c[0].KeepFor != time.Hour {
		t.Fatalf("%+v", c)
	}
}

func TestCancelKeepsNothing(t *testing.T) {
	f := &winboxtest.Fake{Delay: time.Minute}
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel(errors.New("cancelled")) }()
	_, err := Run(ctx, f, job(t, "K"), &rec{}, nil)
	if err == nil {
		t.Fatal("no error")
	}
	c := f.Cleanups()
	if len(c) != 1 || !c[0].Cancelled || c[0].KeepFor != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestTheKeyIsNotPrinted(t *testing.T) {
	const key = "ABCDE-FGHIJ-KLMNO-PQRST-UVWXY"
	j := job(t, key)
	r := req("2", key, "x")
	for _, s := range []string{fmt.Sprint(j), fmt.Sprintf("%v %+v %#v %s", j, j, j, j), fmt.Sprintf("%v %+v %#v %s", r, r, r, r),
		fmt.Sprintf("%+v", j.Request), fmt.Sprintf("%+v", r.Redacted())} {
		if strings.Contains(s, key) {
			t.Fatalf("the key is in %q", s)
		}
	}
	if j.ProductKey() != key {
		t.Fatal("the builder doesn't get the key")
	}
}

func TestGate(t *testing.T) {
	var g Gate
	if !g.TryAcquire() || g.TryAcquire() {
		t.Fatal()
	}
	g.Release()
	if !g.TryAcquire() {
		t.Fatal()
	}
}
