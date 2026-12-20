//go:build !windows

package guest

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

func iptr(v int) *int { return &v }

// The whole way: a request for a size reaches the application, and the answer
// is the size it really drew at. The codes tell the refusals apart.
func TestDesktopArrange(t *testing.T) {
	name := me(t)
	m, _ := deskManager(t, "")
	ctx := context.Background()
	if _, err := m.arrange(ctx, api.WindowArrange{ID: 1, Restore: true}); !errors.As(err, new(errCoded)) {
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
	cl.Decorate = true
	wa, err := cl.OpenWindow("Alpha", "a.app", 300, 200, 0xff0000)
	if err != nil {
		t.Fatal(err)
	}
	wa.Follow(func(w, h int) (int, int) { return w / 10 * 10, h / 10 * 10 }) // snaps to 10
	wf, err := cl.OpenWindow("Fixed", "f.app", 300, 200, 0x00ff00)
	if err != nil {
		t.Fatal(err)
	}
	wf.Follow(nil)
	if err := wf.SetMinMax(300, 200, 300, 200); err != nil {
		t.Fatal(err)
	}
	ws, err := m.windows(ctx)
	if err != nil || len(ws.Windows) != 2 {
		t.Fatalf("%v %+v", err, ws)
	}
	a, f := ws.Windows[0], ws.Windows[1]

	got, err := m.arrange(ctx, api.WindowArrange{ID: a.ID, Width: iptr(507), Height: iptr(401), X: iptr(10), Y: iptr(20)})
	if err != nil {
		t.Fatal(err)
	}
	// content asked for: 501x367, snapped to 500x360; the frame adds 6 and 34
	if got.Pending || got.Width != 506 || got.Height != 394 || got.X != 10 || got.Y != 20 {
		t.Fatalf("%+v", got)
	}
	ws, _ = m.windows(ctx)
	if w := ws.Windows[0]; w.ID != a.ID || w.Width != got.Width || w.Height != got.Height {
		t.Fatalf("the list says %+v, the answer %+v", w, got)
	}

	got, err = m.arrange(ctx, api.WindowArrange{ID: a.ID, Maximize: true})
	if err != nil || !got.Maximized || got.Width != 796 || got.Height != 594 { // 794x566 snapped to 790x560, plus the frame
		t.Fatalf("%+v %v", got, err)
	}
	got, err = m.arrange(ctx, api.WindowArrange{ID: a.ID, Restore: true})
	if err != nil || got.Maximized || got.Width != 506 {
		t.Fatalf("%+v %v", got, err)
	}

	var coded errCoded
	_, err = m.arrange(ctx, api.WindowArrange{ID: f.ID, Width: iptr(400)})
	if !errors.As(err, &coded) || coded.code != api.CodeFixedSize || coded.status != 409 {
		t.Fatalf("fixed: %v", err)
	}
	_, err = m.arrange(ctx, api.WindowArrange{ID: a.ID + 99, Width: iptr(400)})
	if !errors.As(err, &coded) || coded.code != api.CodeNoWindow {
		t.Fatalf("unknown: %v", err)
	}
	_, err = m.arrange(ctx, api.WindowArrange{ID: a.ID, Width: iptr(400), Maximize: true})
	if !errors.As(err, new(badInput)) || !strings.Contains(err.Error(), "maximize") {
		t.Fatalf("resize and maximize: %v", err)
	}

	// an application that never answers
	cl2, err := wltest.Dial(filepath.Join(st.RuntimeDir, st.WaylandDisplay))
	if err != nil {
		t.Fatal(err)
	}
	defer cl2.Close()
	if _, err := cl2.OpenWindow("Mute", "m.app", 300, 200, 0x0000ff); err != nil {
		t.Fatal(err)
	}
	ws, _ = m.windows(ctx)
	mute := ws.Windows[len(ws.Windows)-1]
	start := time.Now()
	got, err = m.arrange(ctx, api.WindowArrange{ID: mute.ID, Width: iptr(600), Height: iptr(500)})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < api.ArrangeWait-time.Second || d > api.ArrangeWait+3*time.Second {
		t.Fatalf("returned after %v", d)
	}
	if !got.Pending || got.Width != mute.Width || got.Height != mute.Height {
		t.Fatalf("%+v, before %+v", got, mute)
	}
}

func TestDesktopArrangeHTTP(t *testing.T) {
	s, err := NewServer(Options{StateDir: t.TempDir(), SocketPath: t.TempDir() + "/r/a.sock", SelfCmd: selfCmd})
	if err != nil {
		t.Fatal(err)
	}
	do := func(body string) int {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", api.PathDesktopArrange, strings.NewReader(body)))
		return rec.Code
	}
	if c := do(`{"id":1,"width":300}`); c != 409 {
		t.Errorf("without a desktop: %d", c)
	}
	for _, b := range []string{`{"id":1}`, `{"width":300}`, `{"id":1,"width":0}`, `{"id":1,"width":9,"maximize":true}`, `{"id":1,"maximize":true,"restore":true}`, `{"id":`} {
		if c := do(b); c != 400 {
			t.Errorf("%s: %d", b, c)
		}
	}
}
