//go:build !windows

package guest

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

// The whole way, through the running desktop: a program's copy is read, what
// is set is replaced and cleared, and the guard answers; the agent says it can
// (a capability), so the daemon can tell an older agent.
func TestDesktopClipboard(t *testing.T) {
	name := me(t)
	m, _ := deskManager(t, "")
	ctx := context.Background()
	read := api.ClipboardRequest{Action: api.ClipRead}
	if _, err := m.clipboard(ctx, read); !errors.As(err, new(errCoded)) {
		t.Fatalf("without a desktop: %v", err)
	}
	st, err := m.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	cl, err := wltest.Dial(filepath.Join(st.RuntimeDir, st.WaylandDisplay))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if _, err := cl.OpenWindow("Alpha", "a.app", 300, 200, 0xff0000); err != nil {
		t.Fatal(err)
	}
	rep, err := m.clipboard(ctx, read)
	if err != nil || rep.Outcome != api.ClipEmpty {
		t.Fatalf("%v %+v", err, rep)
	}
	if _, err := cl.OwnSelection(false, []string{"text/plain;charset=utf-8"}, wltest.ServeText("héllo from a program")); err != nil {
		t.Fatal(err)
	}
	rep, err = m.clipboard(ctx, api.ClipboardRequest{Action: api.ClipRead, Max: 3})
	if err != nil || rep.Outcome != api.ClipText || rep.Text != "hé" || !rep.Cut || rep.Size != 21 {
		t.Fatalf("%v %+v", err, rep)
	}
	text := "set by the daemon"
	if rep, err = m.clipboard(ctx, api.ClipboardRequest{Action: api.ClipSet, Text: &text}); err != nil || rep.Outcome != api.ClipDone {
		t.Fatalf("%v %+v", err, rep)
	}
	if rep, err = m.clipboard(ctx, read); err != nil || rep.Text != text {
		t.Fatalf("%v %+v", err, rep)
	}
	if rep, err = m.clipboard(ctx, api.ClipboardRequest{Action: api.ClipGuard, Bar: true, LeaseS: 60}); err != nil || rep.Outcome != api.ClipDone || rep.Cleared {
		t.Fatalf("a guard with no person's text: %v %+v", err, rep)
	}
	if rep, err = m.clipboard(ctx, read); err != nil || rep.Text != text {
		t.Fatalf("the guard took what is not a person's: %v %+v", err, rep)
	}
	if rep, err = m.clipboard(ctx, api.ClipboardRequest{Action: api.ClipGuard}); err != nil || rep.Outcome != api.ClipDone {
		t.Fatalf("%v %+v", err, rep)
	}
	if rep, err = m.clipboard(ctx, api.ClipboardRequest{Action: api.ClipClear}); err != nil || rep.Outcome != api.ClipDone {
		t.Fatalf("%v %+v", err, rep)
	}
	if rep, err = m.clipboard(ctx, read); err != nil || rep.Outcome != api.ClipEmpty {
		t.Fatalf("%v %+v", err, rep)
	}
}

func TestDesktopClipboardHTTP(t *testing.T) {
	s, err := NewServer(Options{StateDir: t.TempDir(), SocketPath: t.TempDir() + "/r/a.sock", SelfCmd: selfCmd})
	if err != nil {
		t.Fatal(err)
	}
	do := func(body string) int {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", api.PathDesktopClipboard, strings.NewReader(body)))
		return rec.Code
	}
	if c := do(`{"action":"read"}`); c != 409 {
		t.Errorf("without a desktop: %d", c)
	}
	for _, b := range []string{`{}`, `{"action":"paste"}`, `{"action":"set"}`, `{"action":"read","selection":"x"}`, `{"action":"read","max":99999999}`, `{"action":`} {
		if c := do(b); c != 400 {
			t.Errorf("%s: %d", b, c)
		}
	}
	// the agent says it can
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", api.PathInfo, nil))
	if !strings.Contains(rec.Body.String(), api.CapClipboard) {
		t.Errorf("the agent does not list %s: %s", api.CapClipboard, rec.Body.String())
	}
}
