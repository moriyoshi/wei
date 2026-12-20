//go:build podman

package host

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func intPtr(v int) *int { return &v }

// newWindow launches a program and returns the window that it opens.
func newWindow(t *testing.T, ctx context.Context, cl *Client, l api.DesktopLaunch) api.DesktopWindow {
	t.Helper()
	before := map[uint32]bool{}
	ws, err := cl.DesktopWindows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range ws.Windows {
		before[w.ID] = true
	}
	if err := cl.LaunchDesktopApp(ctx, l); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		ws, err := cl.DesktopWindows(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range ws.Windows {
			if !before[w.ID] && w.Width > 50 {
				time.Sleep(2 * time.Second) // the program settles at its first size
				return w
			}
		}
	}
	t.Fatalf("no window opened for %+v", l)
	return api.DesktopWindow{}
}

func windowByID(t *testing.T, ctx context.Context, cl *Client, id uint32) api.DesktopWindow {
	t.Helper()
	ws, err := cl.DesktopWindows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range ws.Windows {
		if w.ID == id {
			return w
		}
	}
	t.Fatalf("window %d is gone", id)
	return api.DesktopWindow{}
}

// Real programs resize when asked: foot snaps to whole cells, GTK 4 and Qt
// take the size as it is, and a program that is stopped does not answer.
func TestPodmanDesktopArrange(t *testing.T) {
	img := appsImage(t)
	buildAgents(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	name := containerPrefix + "arrange-" + rnd()
	podman(t, "run", "-d", "--init", "--name", name, "--shm-size=256m", img, "sleep", "86400")
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })
	cl, _, err := NewManager(podmanExec{}, WithClientOptions(Options{CallTimeout: 15 * time.Second}), WithBinary(func() ([]byte, error) { return binV2, nil })).Ensure(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: 1280, Height: 800}); err != nil {
		t.Fatal(err)
	}
	qt := "/usr/lib/x86_64-linux-gnu/qt6/examples/widgets/widgets/lineedits/bin/lineedits"

	// what the answer says is what the list and a picture of the window say
	consistent := func(t *testing.T, got *api.DesktopWindow) {
		t.Helper()
		if l := windowByID(t, ctx, cl, got.ID); l.X != got.X || l.Y != got.Y || l.Width != got.Width || l.Height != got.Height || l.Maximized != got.Maximized {
			t.Errorf("the list says %+v, the answer %+v", l, got)
		}
		pic, err := cl.CaptureDesktop(ctx, api.DesktopCaptureRequest{Window: got.ID})
		if err != nil {
			t.Fatal(err)
		}
		if pic.Width != got.Width || pic.Height != got.Height {
			t.Errorf("a picture of the window is %dx%d, the answer %dx%d", pic.Width, pic.Height, got.Width, got.Height)
		}
	}

	t.Run("foot snaps to cells", func(t *testing.T) {
		w := newWindow(t, ctx, cl, api.DesktopLaunch{App: "foot"})
		defer exec.Command("podman", "exec", name, "pkill", "-u", "vagrant", "-x", "foot").Run()
		got, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: w.ID, Width: intPtr(805), Height: intPtr(503), X: intPtr(120), Y: intPtr(90)})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("asked 805x503, foot has %dx%d at %d,%d (was %dx%d)", got.Width, got.Height, got.X, got.Y, w.Width, w.Height)
		if got.Pending || got.X != 120 || got.Y != 90 {
			t.Errorf("%+v", got)
		}
		// whole cells: smaller than asked by less than a cell and its padding
		if got.Width > 805 || got.Width < 805-40 || got.Height > 503 || got.Height < 503-60 || (got.Width == 805 && got.Height == 503) {
			t.Errorf("foot has %dx%d, which is not 805x503 snapped to cells", got.Width, got.Height)
		}
		consistent(t, got)
		// asking for what it already has does not need an answer
		again, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: w.ID, Width: intPtr(got.Width), Height: intPtr(got.Height)})
		if err != nil || again.Pending || again.Width != got.Width || again.Height != got.Height {
			t.Errorf("%+v %v", again, err)
		}
		// maximize and restore
		mx, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: w.ID, Maximize: true})
		if err != nil || !mx.Maximized || mx.Pending || mx.Width > 1280 || mx.Width < 1280-40 || mx.Height > 800 || mx.Height < 800-60 {
			t.Fatalf("%+v %v", mx, err)
		}
		consistent(t, mx)
		rs, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: w.ID, Restore: true})
		if err != nil || rs.Maximized || rs.Width != got.Width || rs.Height != got.Height || rs.X != 120 || rs.Y != 90 {
			t.Fatalf("restored: %+v %v, was %+v", rs, err, got)
		}
		// out of reach: moved in
		far, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: w.ID, X: intPtr(5000), Y: intPtr(-400)})
		if err != nil || far.Y != 0 || far.X >= 1280 {
			t.Errorf("%+v %v", far, err)
		}
	})

	for _, tk := range []struct {
		label  string
		launch api.DesktopLaunch
		kill   string
	}{
		{"gtk4", api.DesktopLaunch{App: "org.gtk.PrintEditor4"}, "gtk4-print-editor"},
		{"qt6", api.DesktopLaunch{Command: []string{qt}}, "lineedits"},
	} {
		tk := tk
		t.Run(tk.label, func(t *testing.T) {
			w := newWindow(t, ctx, cl, tk.launch)
			defer exec.Command("podman", "exec", name, "pkill", "-CONT", "-u", "vagrant", "-f", tk.kill).Run()
			defer exec.Command("podman", "exec", name, "pkill", "-u", "vagrant", "-f", tk.kill).Run()
			got, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: w.ID, Width: intPtr(900), Height: intPtr(600), X: intPtr(50), Y: intPtr(40)})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: was %dx%d, now %dx%d at %d,%d", tk.label, w.Width, w.Height, got.Width, got.Height, got.X, got.Y)
			if got.Pending || got.Width != 900 || got.Height != 600 || got.X != 50 || got.Y != 40 {
				t.Errorf("%+v", got)
			}
			consistent(t, got)
			// smaller than the program allows: it says what it has
			small, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: w.ID, Width: intPtr(60), Height: intPtr(40)})
			if err != nil || small.Pending {
				t.Fatalf("%+v %v", small, err)
			}
			t.Logf("%s: asked 60x40, has %dx%d", tk.label, small.Width, small.Height)
			if small.Width < 60 || small.Height < 40 || small.Width >= 900 {
				t.Errorf("%+v", small)
			}
			consistent(t, small)
			mx, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: w.ID, Maximize: true})
			if err != nil || !mx.Maximized || mx.Pending || mx.Width != 1280 || mx.Height != 800 {
				t.Fatalf("%+v %v", mx, err)
			}
			consistent(t, mx)
			// resizing a maximized window restores it first
			rs, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: w.ID, Width: intPtr(700), Height: intPtr(500)})
			if err != nil || rs.Maximized || rs.Pending || rs.Width != 700 || rs.Height != 500 {
				t.Fatalf("%+v %v", rs, err)
			}

			if tk.label != "qt6" {
				return
			}
			// a program that is stopped does not answer: the call says so
			// after a few seconds, and tells what is true then
			sh(t, name, "pkill -STOP -u vagrant -f lineedits")
			start := time.Now()
			st, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: w.ID, Width: intPtr(800), Height: intPtr(550)})
			if err != nil {
				t.Fatal(err)
			}
			if d := time.Since(start); d < api.ArrangeWait-time.Second || d > api.ArrangeWait+5*time.Second {
				t.Errorf("returned after %v", d)
			}
			if !st.Pending || st.Width != 700 || st.Height != 500 {
				t.Errorf("%+v", st)
			}
			sh(t, name, "pkill -CONT -u vagrant -f lineedits")
			for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
				if windowByID(t, ctx, cl, w.ID).Width == 800 {
					break
				}
			}
			if l := windowByID(t, ctx, cl, w.ID); l.Width != 800 || l.Height != 550 {
				t.Errorf("after the program woke up: %+v", l)
			}
		})
	}

	t.Run("refusals", func(t *testing.T) {
		if _, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: 9999, Width: intPtr(300)}); !errors.Is(err, ErrNoWindow) {
			t.Errorf("unknown window: %v", err)
		}
		if _, err := cl.ArrangeWindow(ctx, api.WindowArrange{ID: 1, Width: intPtr(300), Maximize: true}); err == nil {
			t.Error("resize with maximize was accepted")
		}
	})
}
