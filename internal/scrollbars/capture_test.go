//go:build capture

package scrollbars_test

// This is how the pictures in testdata/real were made. It runs real programs on
// a real desktop of the guest agent in a podman container, takes pictures of
// their windows with the daemon's own screen code, and writes them as PNG files.
//
//	go test -tags capture -run TestCapture -timeout 30m ./internal/scrollbars/
//
// It needs podman and an image with the programs (the one that internal/agent/host's
// tests build from testdata/browsers.Containerfile); WEI_CAPTURE_IMAGE
// names it, WEI_CAPTURE_OUT the directory for the pictures.

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/mcpscreen"
)

type podmanExec struct{}

func (podmanExec) Exec(ctx context.Context, inst string, cmd host.Command, io_ host.IO) (int, error) {
	args := []string{"exec"}
	if io_.Stdin != nil {
		args = append(args, "-i")
	}
	for k, v := range cmd.Env {
		args = append(args, "-e", k+"="+v)
	}
	if cmd.Dir != "" {
		args = append(args, "-w", cmd.Dir)
	}
	args = append(args, inst)
	args = append(args, cmd.Argv...)
	c := exec.CommandContext(ctx, "podman", args...)
	if io_.Stdin != nil {
		c.Stdin = io_.Stdin
	}
	c.Stdout, c.Stderr = io_.Stdout, io_.Stderr
	c.WaitDelay = time.Second
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

func (p podmanExec) WriteFile(ctx context.Context, inst, path string, r io.Reader, meta host.FileMeta) error {
	dir, base := filepath.Split(path)
	if code, err := p.Exec(ctx, inst, host.Command{Argv: []string{"mkdir", "-p", dir}}, host.IO{}); err != nil || code != 0 {
		return fmt.Errorf("mkdir %s: %d %v", dir, code, err)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := tw.WriteHeader(&tar.Header{Name: base, Mode: int64(meta.Mode & 0o777), Uid: meta.UID, Gid: meta.GID, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	tw.Write(data)
	tw.Close()
	c := exec.CommandContext(ctx, "podman", "cp", "-", inst+":"+dir)
	c.Stdin = &b
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("podman cp: %v: %s", err, out)
	}
	return nil
}

func (podmanExec) ReadFile(ctx context.Context, inst, path string, max int64) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "podman", "cp", inst+":"+path, "-").Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", host.ErrNotExist, err)
	}
	tr := tar.NewReader(bytes.NewReader(out))
	if _, err := tr.Next(); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(tr, max))
}

// desktopEngine is the part of the engine that the screen manager uses, over
// one agent client.
type desktopEngine struct{ cl *host.Client }

func (e desktopEngine) OpenScreen(ctx context.Context, env, machine string, req api.ScreenRequest) (engine.Screen, error) {
	return &pipeScreen{cl: e.cl, done: make(chan struct{})}, nil
}
func (desktopEngine) ScreenInfos(ctx context.Context, env, machine string) ([]api.ScreenInfo, error) {
	return nil, nil
}
func (e desktopEngine) DesktopWindows(ctx context.Context, env, machine string) (*agentapi.DesktopWindows, error) {
	return e.cl.DesktopWindows(ctx)
}
func (e desktopEngine) CaptureDesktop(ctx context.Context, env, machine string, req agentapi.DesktopCaptureRequest) (*agentapi.DesktopCapture, error) {
	return e.cl.CaptureDesktop(ctx, req)
}
func (e desktopEngine) ArrangeDesktopWindow(ctx context.Context, env, machine string, req agentapi.WindowArrange) (*agentapi.DesktopWindow, error) {
	return e.cl.ArrangeWindow(ctx, req)
}

type pipeScreen struct {
	cl   *host.Client
	done chan struct{}
}

func (*pipeScreen) Kind() api.ScreenKind    { return api.ScreenDesktop }
func (*pipeScreen) Password() string        { return "" }
func (*pipeScreen) HasWindows() bool        { return true }
func (s *pipeScreen) Done() <-chan struct{} { return s.done }
func (*pipeScreen) Reason() string          { return "" }
func (*pipeScreen) Close()                  {}
func (s *pipeScreen) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	c, err := s.cl.DialDesktop(ctx)
	if err != nil {
		rw.Close()
		return err
	}
	go func() { io.Copy(c, rw); c.Close() }()
	io.Copy(rw, c)
	rw.Close()
	c.Close()
	return nil
}

func sh(t *testing.T, name, script string) string {
	t.Helper()
	out, err := exec.Command("podman", "exec", name, "sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("%q: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestCapture(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("no podman")
	}
	img := os.Getenv("WEI_CAPTURE_IMAGE")
	if img == "" {
		img = "localhost/wei-agent-test-browsers-9bcba0c1"
	}
	out := os.Getenv("WEI_CAPTURE_OUT")
	if out == "" {
		out = filepath.Join(os.TempDir(), "scrollbar-pictures")
	}
	os.MkdirAll(out, 0o755)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()

	bin := filepath.Join(t.TempDir(), "agent")
	cmd := exec.Command("go", "build", "-trimpath", "-o", bin, "../../cmd/wei-agent")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	agent, _ := os.ReadFile(bin)

	b := make([]byte, 4)
	rand.Read(b)
	name := "wei-test-daemon-scrollbars-" + hex.EncodeToString(b)
	if o, err := exec.Command("podman", "run", "-d", "--init", "--name", name, "--shm-size=512m", img, "sleep", "86400").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, o)
	}
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })

	mgr := host.NewManager(podmanExec{}, host.WithClientOptions(host.Options{CallTimeout: 30 * time.Second}), host.WithBinary(func() ([]byte, error) { return agent, nil }))
	cl, _, err := mgr.Ensure(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.SetUser(ctx, agentapi.UserRequest{Name: "vagrant"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.StartDesktop(ctx, agentapi.DesktopRequest{User: "vagrant", Width: 1280, Height: 800}); err != nil {
		t.Fatal(err)
	}
	sh(t, name, "seq 1 600 | sed 's/^/line number /' > /tmp/long.txt; chmod 644 /tmp/long.txt")

	scr := mcpscreen.New(mcpscreen.Options{Engine: desktopEngine{cl}})
	defer scr.Shutdown(ctx)
	sess, err := scr.Open(ctx, mcpscreen.OpenRequest{Owner: "capture", Client: "capture", Env: "e", Machine: "m", Kind: api.ScreenDesktop})
	if err != nil {
		t.Fatal(err)
	}

	type prog struct {
		name string
		argv []string
		kill string
		wait time.Duration
		// px, py say where the pointer goes to scroll, as a share of the window.
		px, py float64
	}
	qt := "/usr/lib/x86_64-linux-gnu/qt6/examples/widgets/"
	classic := func(env ...string) []string { return append([]string{"env", "GTK_OVERLAY_SCROLLING=0"}, env...) }
	progs := []prog{
		{"gtk3-light", []string{"gtk3-demo"}, "gtk3-demo", 5 * time.Second, .12, .5},
		{"gtk3-light-classic", classic("gtk3-demo"), "gtk3-demo", 5 * time.Second, .12, .5},
		{"gtk3-dark-classic", classic("GTK_THEME=Adwaita:dark", "gtk3-demo"), "gtk3-demo", 5 * time.Second, .12, .5},
		{"gtk4-light-classic", classic("gtk4-demo"), "gtk4-demo", 5 * time.Second, .12, .5},
		{"gtk4-dark-classic", classic("GTK_THEME=Adwaita:dark", "gtk4-demo"), "gtk4-demo", 5 * time.Second, .12, .5},
		{"qt6-fetchmore", []string{"env", "QT_QPA_PLATFORM=wayland", qt + "itemviews/fetchmore/bin/fetchmore"}, "bin/fetchmore", 4 * time.Second, .5, .3},
		{"gtk3-dark", []string{"env", "GTK_THEME=Adwaita:dark", "gtk3-demo"}, "gtk3-demo", 5 * time.Second, .12, .5},
		{"gtk4-light", []string{"gtk4-demo"}, "gtk4-demo", 5 * time.Second, .12, .5},
		{"gtk4-dark", []string{"env", "GTK_THEME=Adwaita:dark", "gtk4-demo"}, "gtk4-demo", 5 * time.Second, .12, .5},
		{"gtk3-widgets", []string{"gtk3-widget-factory"}, "gtk3-widget-factory", 5 * time.Second, .5, .5},
		{"gtk4-widgets", []string{"gtk4-widget-factory"}, "gtk4-widget-factory", 5 * time.Second, .5, .5},
		{"qt6-spreadsheet", []string{"env", "QT_QPA_PLATFORM=wayland", qt + "itemviews/spreadsheet/bin/spreadsheet"}, "bin/spreadsheet", 4 * time.Second, .5, .5},
		{"qt6-sliders", []string{"env", "QT_QPA_PLATFORM=wayland", qt + "widgets/sliders/bin/sliders"}, "bin/sliders", 4 * time.Second, .5, .5},
		{"qt6-addressbook", []string{"env", "QT_QPA_PLATFORM=wayland", qt + "itemviews/addressbook/bin/addressbook"}, "bin/addressbook", 4 * time.Second, .5, .5},
		{"firefox", []string{"firefox-esr", "--new-instance", "--profile", "/tmp/ffprofile", "file:///tmp/long.txt"}, "firefox", 20 * time.Second, .5, .5},
		{"chromium", []string{"chromium", "--ozone-platform=wayland", "--no-sandbox", "--user-data-dir=/tmp/chr", "--no-first-run", "file:///tmp/long.txt"}, "chromium", 12 * time.Second, .5, .5},
		{"chromium-dark", []string{"chromium", "--ozone-platform=wayland", "--no-sandbox", "--user-data-dir=/tmp/chr2", "--no-first-run", "--force-dark-mode", "--enable-features=WebContentsForceDark", "file:///tmp/long.txt"}, "chromium", 12 * time.Second, .5, .5},
	}
	sh(t, name, "mkdir -p /tmp/ffprofile && chown vagrant /tmp/ffprofile")
	known := map[uint32]bool{}
	for _, p := range progs {
		t.Run(p.name, func(t *testing.T) {
			ws, _ := sess.Windows(ctx)
			for _, w := range ws.Windows {
				known[w.ID] = true
			}
			if err := cl.LaunchDesktopApp(ctx, agentapi.DesktopLaunch{Command: p.argv}); err != nil {
				t.Skipf("launch: %v", err)
			}
			var win agentapi.DesktopWindow
			deadline := time.Now().Add(90 * time.Second)
			for win.ID == 0 && time.Now().Before(deadline) {
				time.Sleep(500 * time.Millisecond)
				ws, err := sess.Windows(ctx)
				if err != nil {
					continue
				}
				for _, w := range ws.Windows {
					if !known[w.ID] && w.ParentID == 0 {
						win = w
					}
				}
			}
			if win.ID == 0 {
				t.Skip("no window appeared")
			}
			defer func() {
				exec.Command("podman", "exec", name, "pkill", "-f", p.kill).Run()
				time.Sleep(2 * time.Second)
			}()
			// Make it big: more to scroll.
			w, h := 1000, 700
			cl.ArrangeWindow(ctx, agentapi.WindowArrange{ID: win.ID, X: ip(0), Y: ip(0), Width: &w, Height: &h})
			time.Sleep(p.wait)
			save := func(suffix string) {
				c, err := sess.Capture(ctx, mcpscreen.CaptureSpec{Window: win.ID})
				if err != nil {
					t.Errorf("capture: %v", err)
					return
				}
				png, err := mcpscreen.EncodePNG(c.Image)
				if err != nil {
					t.Fatal(err)
				}
				f := filepath.Join(out, p.name+suffix+".png")
				if err := os.WriteFile(f, png, 0o644); err != nil {
					t.Fatal(err)
				}
				t.Logf("%s: %dx%d", f, c.Shot.SrcW, c.Shot.SrcH)
			}
			save("")
			// The pointer over the middle and a turn of the wheel: overlay
			// scrollbars show themselves.
			cx, cy := win.X+int(float64(w)*p.px), win.Y+int(float64(h)*p.py)
			if _, err := sess.Run(ctx, "", []mcpscreen.Action{{Action: "move", X: &cx, Y: &cy}, {Action: "wheel", X: &cx, Y: &cy, Amount: 3, PauseMS: ip(200)}}); err != nil {
				t.Errorf("wheel: %v", err)
			}
			save("-wheel")
		})
	}
}

func ip(v int) *int { return &v }
