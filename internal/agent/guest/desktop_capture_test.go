//go:build !windows

package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

func pixelAt(t *testing.T, c *api.DesktopCapture, x, y int) [3]uint32 {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(c.PNG))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != c.Width || b.Dy() != c.Height {
		t.Fatalf("PNG is %v, the answer says %dx%d", b, c.Width, c.Height)
	}
	r, g, b, _ := img.At(x-c.X, y-c.Y).RGBA()
	return [3]uint32{r >> 8, g >> 8, b >> 8}
}

// The windows of a running desktop are listed with stable ids, and pictures of
// one window do not show the others, even where they cover it, but do show its
// popups.
func TestDesktopWindowsAndCaptures(t *testing.T) {
	name := me(t)
	m, _ := deskManager(t, "")
	ctx := context.Background()
	if _, err := m.windows(ctx); !errors.As(err, new(errCoded)) {
		t.Fatalf("without a desktop: %v", err)
	}
	if _, err := m.capture(ctx, api.DesktopCaptureRequest{}); !errors.As(err, new(errCoded)) {
		t.Fatalf("without a desktop: %v", err)
	}
	st, err := m.start(ctx, api.DesktopRequest{User: name, Width: 800, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	if ws, err := m.windows(ctx); err != nil || len(ws.Windows) != 0 || ws.Width != 800 || ws.Height != 600 {
		t.Fatalf("%v %+v", err, ws)
	}
	cl, err := wltest.Dial(filepath.Join(st.RuntimeDir, st.WaylandDisplay))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	wa, err := cl.OpenWindow("Alpha \x1b[31m", "a.app", 200, 150, 0xff0000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wa.OpenPopup(150, 100, 120, 100, 0x00ff00); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.OpenWindow("Bravo", "b.app", 500, 400, 0x0000ff); err != nil {
		t.Fatal(err)
	}
	ws, err := m.windows(ctx)
	if err != nil || len(ws.Windows) != 2 {
		t.Fatalf("%v %+v", err, ws)
	}
	a, b := ws.Windows[0], ws.Windows[1]
	if a.ID == 0 || b.ID == 0 || a.ID == b.ID || !strings.HasPrefix(a.Title, "Alpha") || strings.ContainsRune(a.Title, 0x1b) || a.AppID != "a.app" || b.Title != "Bravo" {
		t.Fatalf("%+v", ws)
	}
	if a.Width != 200 || a.Height != 150 || b.Width != 500 || b.Height != 400 {
		t.Fatalf("sizes: %+v", ws)
	}
	if a.Focused == b.Focused || !b.Focused {
		t.Fatalf("exactly the newest window has the focus: %+v", ws)
	}
	// where B covers A
	ox, oy := b.X+5, b.Y+5
	if ox < a.X || oy < a.Y || ox >= a.X+a.Width || oy >= a.Y+a.Height {
		t.Skipf("the windows do not overlap there: %+v", ws)
	}

	whole, err := m.capture(ctx, api.DesktopCaptureRequest{})
	if err != nil || whole.Width != 800 || whole.Height != 600 || whole.X != 0 {
		t.Fatalf("%v %+v", err, whole)
	}
	if got := pixelAt(t, whole, ox, oy); got != [3]uint32{0, 0, 255} {
		t.Fatalf("the desktop shows %v where B covers A", got)
	}

	pa, err := m.capture(ctx, api.DesktopCaptureRequest{Window: a.ID})
	if err != nil {
		t.Fatal(err)
	}
	if pa.Window != a.ID || pa.X != a.X || pa.Y != a.Y || pa.Width != 270 || pa.Height != 200 {
		t.Fatalf("A: %d,%d %dx%d", pa.X, pa.Y, pa.Width, pa.Height)
	}
	if got := pixelAt(t, pa, ox, oy); got != [3]uint32{255, 0, 0} {
		t.Fatalf("A's picture shows %v where B covers it", got)
	}
	if got := pixelAt(t, pa, a.X+160, a.Y+110); got != [3]uint32{0, 255, 0} {
		t.Fatalf("A's popup: %v", got)
	}
	pb, err := m.capture(ctx, api.DesktopCaptureRequest{Window: b.ID})
	if err != nil || pb.Width != 500 || pb.Height != 400 {
		t.Fatalf("%v %+v", err, pb)
	}
	if got := pixelAt(t, pb, ox, oy); got != [3]uint32{0, 0, 255} {
		t.Fatalf("B's picture: %v", got)
	}

	// regions
	reg, err := m.capture(ctx, api.DesktopCaptureRequest{Window: a.ID, Region: &api.DesktopRect{X: 10, Y: 10, Width: 30, Height: 20}})
	if err != nil || reg.Width != 30 || reg.Height != 20 || reg.X != a.X+10 || reg.Y != a.Y+10 {
		t.Fatalf("%v %+v", err, reg)
	}
	reg, err = m.capture(ctx, api.DesktopCaptureRequest{Region: &api.DesktopRect{X: 100, Y: 50, Width: 64, Height: 32}})
	if err != nil || reg.Width != 64 || reg.Height != 32 || reg.X != 100 || reg.Y != 50 {
		t.Fatalf("%v %+v", err, reg)
	}

	// refusals say what is wrong
	for name, req := range map[string]api.DesktopCaptureRequest{
		"outside":        {Region: &api.DesktopRect{X: 790, Y: 0, Width: 20, Height: 20}},
		"window outside": {Window: a.ID, Region: &api.DesktopRect{X: 0, Y: 0, Width: 271, Height: 10}},
		"empty":          {Region: &api.DesktopRect{X: 0, Y: 0, Width: 0, Height: 10}},
		"negative":       {Region: &api.DesktopRect{X: -1, Y: 0, Width: 10, Height: 10}},
		"huge":           {Region: &api.DesktopRect{X: 0, Y: 0, Width: 99999, Height: 99999}},
	} {
		if _, err := m.capture(ctx, req); err == nil || !errors.As(err, new(badInput)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err = m.capture(ctx, api.DesktopCaptureRequest{Window: b.ID + 50})
	var coded errCoded
	if !errors.As(err, &coded) || coded.code != api.CodeNoWindow || coded.status != http.StatusConflict {
		t.Fatalf("unknown window: %v", err)
	}

	// closing a window removes it, and its id is not given to another
	cl.Close()
	cl2, err := wltest.Dial(filepath.Join(st.RuntimeDir, st.WaylandDisplay))
	if err != nil {
		t.Fatal(err)
	}
	defer cl2.Close()
	if _, err := cl2.OpenWindow("Charlie", "c.app", 100, 100, 0xffffff); err != nil {
		t.Fatal(err)
	}
	// The desktop notices a closed connection by itself, a moment later on a busy computer.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		ws, err = m.windows(ctx)
		if err != nil || len(ws.Windows) == 1 || time.Now().After(deadline) {
			break
		}
	}
	if err != nil || len(ws.Windows) != 1 || ws.Windows[0].ID <= b.ID {
		t.Fatalf("%v %+v", err, ws)
	}
	if _, err := m.capture(ctx, api.DesktopCaptureRequest{Window: a.ID}); !errors.As(err, &coded) || coded.code != api.CodeNoWindow {
		t.Fatalf("a window that is gone: %v", err)
	}
}

// The HTTP side: the codes that tell a caller what happened.
func TestDesktopCaptureHTTP(t *testing.T) {
	s, err := NewServer(Options{StateDir: t.TempDir(), SocketPath: t.TempDir() + "/r/a.sock", SelfCmd: selfCmd})
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) (int, api.Error) {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		var e api.Error
		json.Unmarshal(rec.Body.Bytes(), &e)
		return rec.Code, e
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", api.PathDesktopWindows, ""},
		{"POST", api.PathDesktopCapture, `{}`},
	} {
		if code, e := do(c.method, c.path, c.body); code != 409 || e.Code != api.CodeNoDesktop {
			t.Errorf("%s %s without a desktop: %d %+v", c.method, c.path, code, e)
		}
	}
	if code, e := do("POST", api.PathDesktopCapture, `{"region":{"x":0,"y":0,"width":0,"height":5}}`); code != 400 {
		t.Errorf("bad region: %d %+v", code, e)
	}
	if code, _ := do("POST", api.PathDesktopCapture, `{"window":`); code != 400 {
		t.Errorf("bad JSON: %d", code)
	}
}
