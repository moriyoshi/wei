//go:build podman

package host

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Keys typed in a real browser (Chromium in the Playwright image, the real viewer and its WebAssembly client)
// reach a program of a real desktop whole: the viewer's page is served by the scripted-guest server, which forwards
// the channel to this desktop (what the daemon does). WEI_KEYS_RUNS lines are typed at
// WEI_KEYS_GAP ms between a key's down and up (the scenarios' page_type: 5).
func TestPodmanKeysFromABrowser(t *testing.T) {
	root, _ := filepath.Abs("../../..")
	static := filepath.Join(root, "web", ".screen-test")
	if _, err := os.Stat(filepath.Join(static, "index.html")); err != nil {
		t.Skip("the test page is not built (test/screen/browser.sh builds it)")
	}
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	buildAgents(t)
	runs := envInt("WEI_KEYS_RUNS", 10)
	gap := envInt("WEI_KEYS_GAP", 5)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	name := containerPrefix + "keysweb-" + rnd()
	args := []string{"run", "-d", "--init", "--name", name, "--shm-size=512m"}
	if v := os.Getenv("WEI_KEYS_CPUS"); v != "" {
		args = append(args, "--cpus", v)
	}
	podman(t, append(args, img, "sleep", "86400")...)
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })
	for i := 0; i < envInt("WEI_KEYS_LOAD", 0); i++ {
		exec.Command("podman", "exec", "-d", name, "sh", "-c", "while :; do :; done").Run()
	}
	cl, _, err := NewManager(podmanExec{}, WithClientOptions(Options{CallTimeout: 15 * time.Second}), WithBinary(func() ([]byte, error) { return binV2, nil })).Ensure(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: envInt("WEI_KEYS_W", 1280), Height: envInt("WEI_KEYS_H", 800)}); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(filepath.Join(root, "build", "guest-tmp"), "kw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	// the desktop's screen, as a unix socket (the daemon's relay without the daemon)
	sock := filepath.Join(dir, "spice")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				d, err := cl.DialDesktop(ctx)
				if err != nil {
					c.Close()
					return
				}
				go func() { io.Copy(d, c); d.Close() }()
				io.Copy(c, d)
				c.Close()
			}()
		}
	}()
	serve := filepath.Join(dir, "serve")
	build := exec.Command("go", "build", "-o", serve, "./internal/screen/scriptspice/serve")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	webAddr := "127.0.0.1:" + fmt.Sprint(18400+os.Getpid()%500)
	sv := exec.CommandContext(ctx, serve, "-listen", webAddr, "-static", static, "-spice", "unix:"+sock)
	sv.Stdout, sv.Stderr = os.Stderr, os.Stderr
	if err := sv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sv.Process.Kill(); sv.Wait() })

	// what the page asks for: a new program with a text field, and what it wrote
	var win uint32
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		file := r.URL.Query().Get("file")
		if file == "" {
			file = "/tmp/out"
		}
		if r.URL.Query().Get("keep") == "" {
			sh(t, name, "pkill -x zenity; true")
		}
		sh(t, name, "rm -f "+file+"; touch "+file+"; chmod 666 "+file)
		before, _ := cl.DesktopWindows(ctx)
		if err := cl.LaunchDesktopApp(ctx, api.DesktopLaunch{Command: []string{"sh", "-c", "LANG=C.UTF-8 exec zenity --entry --text=x >" + file + " 2>/tmp/err"}}); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		win = 0
		for end := time.Now().Add(30 * time.Second); win == 0 && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			ws, err := cl.DesktopWindows(ctx)
			if err != nil {
				continue
			}
			for _, x := range ws.Windows {
				if x.Width > 50 && (before == nil || !hasWindow(before, x.ID)) {
					win = x.ID
				}
			}
		}
		if win == 0 {
			http.Error(w, "no window", 500)
			return
		}
		fmt.Fprint(w, "ok")
	})
	mux.HandleFunc("/result", func(w http.ResponseWriter, r *http.Request) {
		file := r.URL.Query().Get("file")
		if file == "" {
			file = "/tmp/out"
		}
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			ws, err := cl.DesktopWindows(ctx)
			if err == nil && !hasWindow(ws, win) {
				break
			}
		}
		out, _ := shOK(name, "cat "+file)
		fmt.Fprint(w, out)
	})
	cl2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(cl2)
	defer srv.Close()

	pw := containerPrefix + "pw-" + rnd()
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", pw).Run() })
	pwArgs := []string{"run", "--rm", "--name", pw, "--init", "--ipc=host", "--userns=keep-id", "--network", "host"}
	if v := os.Getenv("WEI_KEYS_PWCPUS"); v != "" {
		pwArgs = append(pwArgs, "--cpus", v) // a slow browser
	}
	cmd := exec.CommandContext(ctx, "podman", append(pwArgs,
		"-v", filepath.Join(root, "web", "node_modules")+":/work/node_modules:ro", "-v", filepath.Join(root, "internal", "agent", "host", "testdata", "webkeys")+":/work:ro", "-w", "/work",
		"-e", "HOME=/tmp", "-e", "BASE=http://"+webAddr, "-e", "CTL=http://"+cl2.Addr().String(), "-e", fmt.Sprintf("RUNS=%d", runs), "-e", fmt.Sprintf("GAP=%d", gap), "-e", "MODE="+os.Getenv("WEI_KEYS_MODE"),
		"-e", "SCREEN_DEBUG="+os.Getenv("SCREEN_DEBUG"),
		"mcr.microsoft.com/playwright:v1.66.0-noble", "npx", "playwright", "test", "-c", "playwright.config.ts")...)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
}
