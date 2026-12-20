//go:build podman

package host

import (
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/desktop"
	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/screen/spiceserver/probe"
)

// imeRig is a compositor in this process and a container whose programs draw
// on it: the compositor's own view of the text field (what the program says is
// in it) can be read, which the desktop process does not allow.
type imeRig struct {
	t    *testing.T
	c    *compositor.Compositor
	name string
	n    int

	// byTitle: the page puts what is in its field in the window title, which
	// is read instead of the surrounding text (browsers do not report the
	// text around the cursor after every change).
	byTitle bool

	mu    sync.Mutex
	trace []string
	t0    time.Time
}

// content is what the program says is in its text field.
func (r *imeRig) content() string {
	if !r.byTitle {
		s, _, _ := r.c.TextInputSurrounding()
		return s
	}
	for _, w := range r.c.Windows() {
		t := w.Title
		for _, suffix := range []string{" — Mozilla Firefox", " - Chromium"} {
			t = strings.TrimSuffix(t, suffix)
		}
		switch t {
		case "t", "Mozilla Firefox", "Chromium", "page.html", "file:///tmp/page.html":
			return ""
		}
		return t
	}
	return ""
}

const (
	keyLeftCtrl  = 29
	keyA         = 30
	keyBackspace = 14
	keyEnter     = 28
)

func newIMERig(t *testing.T, img string) *imeRig {
	t.Helper()
	if os.Getenv("WEI_IME_PACING") == "off" {
		// what the compositor did before it waited for the program: every step at once
		compositor.SetTextInputPacing(0, 0)
		t.Cleanup(func() { compositor.SetTextInputPacing(80*time.Millisecond, 4*time.Millisecond) })
	}
	dir, err := os.MkdirTemp("", "ime")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	os.Chmod(dir, 0o777)
	c := compositor.New(compositor.Config{Width: 1280, Height: 800, Fonts: []string{}, Logf: func(string, ...any) {}}, nil)
	sock := filepath.Join(dir, "wayland-0")
	if err := c.Listen(sock); err != nil {
		t.Fatal(err)
	}
	os.Chmod(sock, 0o666)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	name := containerPrefix + "ime-" + rnd()
	args := []string{"run", "-d", "--init", "--name", name, "--shm-size=512m", "-v", dir + ":/run/wl"}
	if v := os.Getenv("WEI_IME_CPUS"); v != "" {
		args = append(args, "--cpus", v) // a slow machine: the program answers late
	}
	podman(t, append(args, img, "sleep", "86400")...)
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })
	sh(t, name, "mkdir -m 700 /tmp/xdg")
	for i := 0; i < envInt("WEI_IME_LOAD", 0); i++ {
		exec.Command("podman", "exec", "-d", name, "sh", "-c", "while :; do :; done").Run()
	}
	r := &imeRig{t: t, c: c, name: name, t0: time.Now()}
	c.TraceTextInput(func(s string) {
		r.mu.Lock()
		r.trace = append(r.trace, fmt.Sprintf("%7.1f ms  %s", float64(time.Since(r.t0).Microseconds())/1000, s))
		r.mu.Unlock()
	})
	return r
}

// start runs a program on the compositor, in the background.
func (r *imeRig) start(script string) {
	r.t.Helper()
	args := []string{"exec", "-d", "-e", "XDG_RUNTIME_DIR=/tmp/xdg", "-e", "HOME=/root", "-e", "LANG=C.UTF-8"}
	for _, kv := range desktop.ShellEnv("/run/wl/wayland-0", "") {
		args = append(args, "-e", kv[0]+"="+kv[1])
	}
	args = append(args, r.name, "sh", "-c", script)
	if out, err := exec.Command("podman", args...).CombinedOutput(); err != nil {
		r.t.Fatalf("%v\n%s", err, out)
	}
}

func (r *imeRig) stop(pattern string) {
	exec.Command("podman", "exec", r.name, "pkill", "-f", pattern).Run()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if len(r.c.Windows()) == 0 {
			return
		}
	}
}

// shot saves what is on the desktop, for reading a failure.
func (r *imeRig) shot(label string) string {
	w, h, pix := r.c.Screenshot()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i, p := range pix {
		img.Pix[i*4], img.Pix[i*4+1], img.Pix[i*4+2], img.Pix[i*4+3] = byte(p>>16), byte(p>>8), byte(p), 255
	}
	dir := filepath.Join(scratch(r.t), "..")
	path := filepath.Join(dir, "ime-"+label+".png")
	f, err := os.Create(path)
	if err == nil {
		png.Encode(f, img)
		f.Close()
	}
	return path
}

func (r *imeRig) waitField(timeout time.Duration) bool {
	for end := time.Now().Add(timeout); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if r.c.IMEActive() {
			return true
		}
	}
	return false
}

func (r *imeRig) tap(code uint32) {
	r.c.Key(code, true)
	r.c.Key(code, false)
}

// clear empties the field and waits until the program says it is empty.
func (r *imeRig) clear() bool {
	r.c.Key(keyLeftCtrl, true)
	r.tap(keyA)
	r.c.Key(keyLeftCtrl, false)
	r.tap(keyBackspace)
	time.Sleep(150 * time.Millisecond) // the program takes keys later than the input method's text
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if r.content() == "" {
			return true
		}
	}
	return false
}

// burst is what an input method does while somebody types fast: composing and
// committing, with next to no time between the steps.
func (r *imeRig) burst(gap time.Duration) {
	step := func() {
		if gap > 0 {
			time.Sleep(gap)
		} else if gap < 0 {
			time.Sleep(time.Duration(rand.Int63n(int64(-gap))))
		}
	}
	r.c.IMEPreedit("にほん", 0, 9)
	step()
	r.c.IMECommit("日本")
	step()
	r.c.IMEPreedit("ご", 0, 3)
	step()
	r.c.IMECommit("語")
}

// settled reads the field after the program has had time to answer.
func (r *imeRig) settled() string {
	var last string
	stable := 0
	need := 8
	if r.byTitle {
		need = 30 // a browser puts the new title on the window after a while
	}
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end) && stable < need; time.Sleep(25 * time.Millisecond) {
		s := r.content()
		if s == last {
			stable++
		} else {
			last, stable = s, 0
		}
	}
	return last
}

// imeToolkit is a program with a text field.
type imeToolkit struct {
	label, cmd, kill string
	title            bool // the page puts what is in the field in the window title
}

const imePage = `<title>t</title><input autofocus style="font-size:30px" oninput="document.title=this.value">`

// imeSetup writes what the browsers need: a page, and a profile that does not
// show a welcome page.
func imeSetup(t *testing.T, r *imeRig) {
	sh(t, r.name, "printf '%s' '"+imePage+"' > /tmp/page.html; mkdir -p /tmp/ffp && printf '%s\n' "+
		"'user_pref(\"browser.aboutwelcome.enabled\", false);' "+
		"'user_pref(\"browser.startup.homepage_override.mstone\", \"ignore\");' "+
		"'user_pref(\"toolkit.telemetry.reportingpolicy.firstRun\", false);' "+
		"'user_pref(\"datareporting.policy.dataSubmissionPolicyBypassNotification\", true);' "+
		"'user_pref(\"browser.shell.checkDefaultBrowser\", false);' > /tmp/ffp/user.js")
}

func imeToolkits() []imeToolkit {
	qt := "/usr/lib/x86_64-linux-gnu/qt6/examples/widgets/widgets/lineedits/bin/lineedits"
	return []imeToolkit{
		{"gtk4", "zenity --entry --text=x >/tmp/out 2>>/tmp/err", "zenity", false},
		{"gtk3", "yad --entry >/tmp/out 2>>/tmp/err", "yad", false},
		{"qt6", qt + " 2>>/tmp/err", "lineedits", false},
		{"firefox", "firefox-esr --no-remote --profile /tmp/ffp file:///tmp/page.html >/tmp/out 2>>/tmp/err", "firefox", true},
		{"chromium", "chromium --no-sandbox --disable-gpu --user-data-dir=/tmp/chr --no-first-run --enable-wayland-ime --ozone-platform=wayland file:///tmp/page.html >/tmp/out 2>>/tmp/err", "chromium", true},
	}
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

// Bursts of composing and committing reach every toolkit's text field whole
// and in order, however little time there is between the steps.
// WEI_IME_RUNS sets how many bursts per toolkit and gap.
func TestPodmanIMEBursts(t *testing.T) {
	img := os.Getenv("WEI_IME_IMAGE") // an image with zenity and yad only: no browsers to build
	if img == "" {
		base := appsImage(t)
		browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
		img = ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	}
	runs := envInt("WEI_IME_RUNS", 40)
	only := os.Getenv("WEI_IME_ONLY")
	for _, tk := range imeToolkits() {
		tk := tk
		if only != "" && !strings.Contains(only, tk.label) {
			continue
		}
		t.Run(tk.label, func(t *testing.T) {
			r := newIMERig(t, img)
			r.byTitle = tk.title
			imeSetup(t, r)
			debug := os.Getenv("WEI_IME_DEBUG") != ""
			if debug {
				tk.cmd = "WAYLAND_DEBUG=1 " + tk.cmd
			}
			r.start(tk.cmd)
			defer r.stop(tk.kill)
			if !r.waitField(60 * time.Second) {
				// Qt shows its first line edit without the focus until it is clicked
				for _, w := range r.c.Windows() {
					r.c.PointerMotion(w.Rect.Min.X+125, w.Rect.Min.Y+110)
					r.c.PointerButton(0x110, true)
					r.c.PointerButton(0x110, false)
				}
				if !r.waitField(10 * time.Second) {
					t.Fatalf("no text field: windows %+v\n%s", r.c.Windows(), sh(t, r.name, "tail -c 600 /tmp/err"))
				}
			}
			time.Sleep(time.Second)
			gaps := []time.Duration{0, 3 * time.Millisecond, 10 * time.Millisecond, -15 * time.Millisecond}
			if v := os.Getenv("WEI_IME_GAPS"); v != "" { // e.g. "0,20ms,400ms"; negative: random up to
				gaps = nil
				for _, f := range strings.Split(v, ",") {
					d, err := time.ParseDuration(f)
					if f == "0" {
						d, err = 0, nil
					}
					if err != nil {
						t.Fatal(err)
					}
					gaps = append(gaps, d)
				}
			}
			for _, gap := range gaps {
				got := map[string]int{}
				for i := 0; i < runs; i++ {
					if !r.clear() {
						t.Fatalf("run %d: the field was not emptied: %q", i, r.content())
					}
					r.mu.Lock()
					r.trace, r.t0 = nil, time.Now()
					r.mu.Unlock()
					r.burst(gap)
					s := r.settled()
					if s != "日本語" && i < 200 {
						r.mu.Lock()
						var titles []string
						for _, w := range r.c.Windows() {
							titles = append(titles, w.Title)
						}
						t.Logf("run %d gave %q (window titles %q, surrounding %q):\n%s", i, s, titles, func() string { x, _, _ := r.c.TextInputSurrounding(); return x }(), strings.Join(r.trace, "\n"))
						r.mu.Unlock()
					}
					if tk.title {
						// the page says what is in the field, too
						for _, w := range r.c.Windows() {
							if !strings.HasPrefix(w.Title, s) {
								s += fmt.Sprintf(" [title %q]", w.Title)
							}
						}
					}
					got[s]++
				}
				var keys []string
				for k := range got {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				var sum []string
				for _, k := range keys {
					sum = append(sum, fmt.Sprintf("%q x%d", k, got[k]))
				}
				t.Logf("%s, %v between steps (negative: random up to): %s", tk.label, gap, strings.Join(sum, ", "))
				if len(got) != 1 || got["日本語"] != runs {
					t.Errorf("%s, %v between steps: not always 日本語: %s", tk.label, gap, strings.Join(sum, ", "))
				}
			}
		})
	}
}

// A new text field gets the burst the moment it appears, as the first thing
// typed after a program starts, and Enter follows at once: what the program
// prints is what was typed.
func TestPodmanIMEFresh(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	runs := envInt("WEI_IME_RUNS", 20)
	gaps := []time.Duration{0, 4 * time.Millisecond, -15 * time.Millisecond, 8 * time.Millisecond}
	for _, tk := range []struct{ label, cmd, kill string }{
		{"gtk4", "zenity --entry --text=x", "zenity"},
		{"gtk3", "yad --entry", "yad"},
	} {
		tk := tk
		if only := os.Getenv("WEI_IME_ONLY"); only != "" && !strings.Contains(only, tk.label) {
			continue
		}
		t.Run(tk.label, func(t *testing.T) {
			r := newIMERig(t, img)
			got := map[string]int{}
			for i := 0; i < runs; i++ {
				sh(t, r.name, "rm -f /tmp/out")
				r.start(tk.cmd + " >/tmp/out 2>/tmp/err")
				if !r.waitField(30 * time.Second) {
					t.Fatalf("no text field")
				}
				time.Sleep(time.Duration(i%4) * 150 * time.Millisecond) // 0, 150, 300, 450 ms after it appeared
				r.mu.Lock()
				r.trace, r.t0 = nil, time.Now()
				r.mu.Unlock()
				if i/4%2 == 1 {
					// something typed and deleted just before: the program has
					// answers on their way
					r.tap(keyA)
					r.tap(keyBackspace)
				}
				r.burst(gaps[i%len(gaps)])
				r.tap(keyEnter)
				for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && len(r.c.Windows()) > 0; time.Sleep(50 * time.Millisecond) {
				}
				out, _ := shOK(r.name, "cat /tmp/out")
				got[out]++
				if out != "日本語" {
					r.mu.Lock()
					t.Logf("run %d (after %d ms) printed %q:\n%s", i, i%4*150, out, strings.Join(r.trace, "\n"))
					r.mu.Unlock()
				}
				r.stop(tk.kill)
			}
			t.Logf("%s: %v", tk.label, got)
			if len(got) != 1 || got["日本語"] != runs {
				t.Errorf("%s: not always 日本語: %v", tk.label, got)
			}
		})
	}
}

// The program says something to the compositor (it commits) at the moment the
// input method's text is on its way: a key makes it report the new text. The
// text must still arrive. d is the time between the key and the text.
func TestPodmanIMECrossing(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	runs := envInt("WEI_IME_RUNS", 8)
	burstGap := time.Duration(envInt("WEI_IME_GAP_US", 0)) * time.Microsecond
	for _, tk := range imeToolkits() {
		tk := tk
		if only := os.Getenv("WEI_IME_ONLY"); only != "" && !strings.Contains(only, tk.label) {
			continue
		}
		t.Run(tk.label, func(t *testing.T) {
			r := newIMERig(t, img)
			r.byTitle = tk.title
			imeSetup(t, r)
			r.start(tk.cmd)
			defer r.stop(tk.kill)
			if !r.waitField(60 * time.Second) {
				for _, w := range r.c.Windows() {
					r.c.PointerMotion(w.Rect.Min.X+125, w.Rect.Min.Y+110)
					r.c.PointerButton(0x110, true)
					r.c.PointerButton(0x110, false)
				}
				if !r.waitField(10 * time.Second) {
					t.Fatalf("no text field: windows %+v, picture %s\n%s", r.c.Windows(), r.shot(tk.label), sh(t, r.name, "tail -c 800 /tmp/err"))
				}
			}
			time.Sleep(time.Second)
			bad := map[time.Duration][]string{}
			total := 0
			for d := time.Duration(0); d <= 2500*time.Microsecond; d += 100 * time.Microsecond {
				for i := 0; i < runs; i++ {
					if !r.clear() {
						t.Fatalf("not emptied")
					}
					r.mu.Lock()
					r.trace, r.t0 = nil, time.Now()
					r.mu.Unlock()
					r.tap(keyA)
					time.Sleep(d)
					r.burst(burstGap)
					s := r.settled()
					total++
					if i == 0 && d%(500*time.Microsecond) == 0 {
						r.mu.Lock()
						t.Logf("d=%v gave %q:\n%s", d, s, strings.Join(r.trace, "\n"))
						r.mu.Unlock()
					}
					if !strings.Contains(s, "a") || strings.ReplaceAll(s, "a", "") != "日本語" {
						bad[d] = append(bad[d], s)
						if len(bad) < 3 {
							r.mu.Lock()
							t.Logf("d=%v gave %q:\n%s", d, s, strings.Join(r.trace, "\n"))
							r.mu.Unlock()
						}
					}
				}
			}
			var ds []string
			n := 0
			for d, v := range bad {
				ds = append(ds, fmt.Sprintf("%v:%d", d, len(v)))
				n += len(v)
			}
			sort.Strings(ds)
			t.Logf("%s: %d of %d lost text (by delay: %v)", tk.label, n, total, ds)
			if n > 0 {
				t.Errorf("%s: %d of %d bursts lost text", tk.label, n, total)
			}
		})
	}
}

// The same through the whole chain a person's browser uses: the agent's
// desktop, a SPICE viewer that sends the composition and the keys over its
// channels, a program that the desktop starts as the user.
func TestPodmanIMEViaDesktop(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	buildAgents(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	name := containerPrefix + "imedesk-" + rnd()
	podman(t, "run", "-d", "--init", "--name", name, "--shm-size=512m", img, "sleep", "86400")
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
	viewer := &probe.Client{Dial: func() (net.Conn, error) { return cl.DialDesktop(ctx) },
		AgentCaps: []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapTextInput}, AgentIn: make(chan probe.AgentMsg, 4096), Notices: make(chan string, 4)}
	if err := viewer.Connect(); err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	viewer.StartAgent()
	go func() {
		for range viewer.AgentIn {
		}
	}()
	preedit := func(s string) {
		b := make([]byte, 8)
		binary.LittleEndian.PutUint32(b[4:], uint32(len(s)))
		viewer.SendAgent(spice.AgentMsgTextPreedit, append(b, s...))
	}
	commit := func(s string) { viewer.SendAgent(spice.AgentMsgTextCommit, []byte(s)) }
	runs := envInt("WEI_IME_RUNS", 20)
	gaps := []time.Duration{0, 3 * time.Millisecond, 8 * time.Millisecond, -15 * time.Millisecond, 400 * time.Millisecond}
	got := map[string]int{}
	for i := 0; i < runs; i++ {
		gap := gaps[i%len(gaps)]
		sh(t, name, "rm -f /tmp/out; touch /tmp/out; chmod 666 /tmp/out")
		before, _ := cl.DesktopWindows(ctx)
		if err := cl.LaunchDesktopApp(ctx, api.DesktopLaunch{Command: []string{"sh", "-c", "LANG=C.UTF-8 exec zenity --entry --text=x >/tmp/out 2>/tmp/err"}}); err != nil {
			t.Fatal(err)
		}
		var win uint32
		for end := time.Now().Add(30 * time.Second); win == 0 && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			ws, err := cl.DesktopWindows(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range ws.Windows {
				if w.Width > 50 && (before == nil || !hasWindow(before, w.ID)) {
					win = w.ID
				}
			}
		}
		if win == 0 {
			t.Fatalf("run %d: no window", i)
		}
		time.Sleep(800 * time.Millisecond) // the window has the keyboard and has drawn
		step := func() {
			if gap > 0 {
				time.Sleep(gap)
			} else if gap < 0 {
				time.Sleep(time.Duration(rand.Int63n(int64(-gap))))
			}
		}
		preedit("にほん")
		step()
		commit("日本")
		step()
		preedit("ご")
		step()
		commit("語")
		viewer.Key("Enter", true)
		viewer.Key("Enter", false)
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			ws, err := cl.DesktopWindows(ctx)
			if err == nil && !hasWindow(ws, win) {
				break
			}
		}
		out, _ := shOK(name, "cat /tmp/out")
		got[fmt.Sprintf("%q after %v", out, gap)]++
		if out != "日本語" {
			t.Errorf("run %d (%v between steps): the entry printed %q", i, gap, out)
		}
	}
	t.Logf("%v", got)
}

// A fresh GTK entry gets two commits, one right after the other, the moment its
// text input is enabled (what a viewer does when it sends the commits of a fast
// conversion as soon as the guest's text cursor appears): both arrive, in
// order. WEI_IME_RUNS sets the number of entries, WEI_IME_GAPS the time between
// the commits (like TestPodmanIMEBursts), WEI_IME_PACING=off turns the
// compositor's waiting off.
func TestPodmanIMECommitBurst(t *testing.T) {
	img := os.Getenv("WEI_IME_IMAGE")
	if img == "" {
		base := appsImage(t)
		browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
		img = ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	}
	runs := envInt("WEI_IME_RUNS", 40)
	gaps := []time.Duration{0, 2 * time.Millisecond, 10 * time.Millisecond}
	r := newIMERig(t, img)
	got := map[string]int{}
	for i := 0; i < runs; i++ {
		sh(t, r.name, "rm -f /tmp/out")
		r.mu.Lock()
		r.trace, r.t0 = nil, time.Now()
		r.mu.Unlock()
		r.start("zenity --entry --text=x >/tmp/out 2>/tmp/err")
		if !r.waitField(30 * time.Second) {
			t.Fatalf("no text field")
		}
		r.c.IMECommit("日本")
		if g := gaps[i%len(gaps)]; g > 0 {
			time.Sleep(g)
		}
		r.c.IMECommit("語")
		time.Sleep(500 * time.Millisecond)
		r.tap(keyEnter)
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && len(r.c.Windows()) > 0; time.Sleep(50 * time.Millisecond) {
		}
		out, _ := shOK(r.name, "cat /tmp/out")
		got[out]++
		if out != "日本語" {
			r.mu.Lock()
			t.Logf("run %d printed %q:\n%s", i, out, strings.Join(r.trace, "\n"))
			r.mu.Unlock()
		}
		r.stop("zenity")
	}
	t.Logf("%v", got)
	if len(got) != 1 || got["日本語"] != runs {
		t.Errorf("not always 日本語: %v", got)
	}
}
