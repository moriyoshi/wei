//go:build podman

package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/screen/spiceserver/probe"
)

// The desktop tests need an image with graphical programs: foot, the GTK 3 and
// 4 demos, a Qt 6 example, wl-clipboard and fonts for Japanese. It is built
// from testdata/apps.Containerfile the first time it is missing, like the
// systemd image. WEI_APPS_IMAGE names another image that has the
// same programs.
func appsImage(t *testing.T) string {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman not available")
	}
	img := os.Getenv("WEI_APPS_IMAGE")
	if img != "" {
		if err := exec.Command("podman", "image", "exists", img).Run(); err != nil {
			t.Fatalf("WEI_APPS_IMAGE=%s does not exist", img)
		}
		return img
	}
	return ensureImage(t, "localhost/wei-agent-test-apps", "testdata/apps.Containerfile")
}

// ensureImage builds the image of a Containerfile the first time, under a name
// that has the file's hash in it: a changed file is a new image.
func ensureImage(t *testing.T, base, file string, buildArgs ...string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	img := base + "-" + hex.EncodeToString(sum[:4])
	if err := exec.Command("podman", "image", "exists", img).Run(); err != nil {
		args := []string{"build", "-q", "-t", img, "-f", file}
		for _, a := range buildArgs {
			args = append(args, "--build-arg", a)
		}
		if out, err := exec.Command("podman", append(args, "testdata")...).CombinedOutput(); err != nil {
			t.Fatalf("building the test image %s: %v\n%s", img, err, out)
		}
	}
	return img
}

func scratch(t *testing.T) string {
	dir := os.Getenv("WEI_SCRATCH")
	if dir == "" {
		dir = "/tmp"
	}
	d := filepath.Join(dir, "shots")
	os.MkdirAll(d, 0o755)
	return d
}

// inkIn counts pixels in r that differ from the empty desktop's background.
func inkIn(img *image.RGBA, r image.Rectangle) int {
	n := 0
	r = r.Intersect(img.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			o := img.PixOffset(x, y)
			if img.Pix[o] != 0x30 || img.Pix[o+1] != 0x3a || img.Pix[o+2] != 0x46 {
				n++
			}
		}
	}
	return n
}

// inkOf counts the pixels in r that are not the colour of the bottom right corner.
func hasWindow(ws *api.DesktopWindows, id uint32) bool {
	for _, w := range ws.Windows {
		if w.ID == id {
			return true
		}
	}
	return false
}

func inkOf(img image.Image, r image.Rectangle) int {
	b := img.Bounds()
	bg := img.At(b.Max.X-3, b.Max.Y-3)
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if img.At(x, y) != bg {
				n++
			}
		}
	}
	return n
}

// darkIn counts dark pixels in r: the text in a white text field.
func darkIn(img *image.RGBA, r image.Rectangle) int {
	n := 0
	r = r.Intersect(img.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			o := img.PixOffset(x, y)
			if int(img.Pix[o])+int(img.Pix[o+1])+int(img.Pix[o+2]) < 3*110 {
				n++
			}
		}
	}
	return n
}

func waitInk(t *testing.T, c *probe.Client, r image.Rectangle, atLeast int, within time.Duration, what string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if inkIn(c.Image(), r) >= atLeast {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s: only %d pixels of %d wanted in %v", what, inkIn(c.Image(), r), atLeast, r)
}

func typeKeys(c *probe.Client, s string) {
	for _, r := range s {
		code := ""
		switch {
		case r >= 'a' && r <= 'z':
			code = "Key" + strings.ToUpper(string(r))
		case r >= '0' && r <= '9':
			code = "Digit" + string(r)
		case r == ' ':
			code = "Space"
		case r == '/':
			code = "Slash"
		case r == '-':
			code = "Minus"
		case r == '.':
			code = "Period"
		case r == '\n':
			code = "Enter"
		}
		if code == "" {
			continue
		}
		c.Key(code, true)
		c.Key(code, false)
		time.Sleep(15 * time.Millisecond)
	}
}

// asUser runs a shell command in the container as the desktop user, with the
// desktop's environment.
func asUser(t *testing.T, name, user, rd, script string) string {
	t.Helper()
	out, err := exec.Command("podman", "exec", "-u", user, "-e", "XDG_RUNTIME_DIR="+rd, "-e", "WAYLAND_DISPLAY=wayland-0", "-e", "HOME=/home/"+user, name, "sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("as %s: %q: %v\n%s", user, script, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestPodmanDesktop(t *testing.T) {
	img := appsImage(t)
	buildAgents(t)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	name := containerPrefix + "desktop-" + rnd()
	// --init: killed programs must be reaped, or pgrep still finds their zombies
	podman(t, "run", "-d", "--init", "--name", name, img, "sleep", "86400")
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })

	pe := podmanExec{}
	copts := WithClientOptions(Options{CallTimeout: 15 * time.Second})
	mgr1 := NewManager(pe, copts, WithBinary(func() ([]byte, error) { return binV1, nil }))
	mgr2 := NewManager(pe, copts, WithBinary(func() ([]byte, error) { return binV2, nil }))
	cl, _, err := mgr1.Ensure(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant"}); err != nil {
		t.Fatal(err)
	}
	shots := scratch(t)

	// nothing runs yet; the agent says so, and a connection is refused clearly
	if st, err := cl.Desktop(ctx); err != nil || st.Running {
		t.Fatalf("%v %+v", err, st)
	}
	if _, err := cl.DialDesktop(ctx); err == nil || !strings.Contains(err.Error(), "no desktop") {
		t.Fatalf("dial without a desktop: %v", err)
	}
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "root"}); err == nil {
		t.Fatal("a desktop for root was accepted")
	}

	st, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: 1280, Height: 800, Keymap: "jp", Locale: "ja_JP.UTF-8"})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Running || st.User != "vagrant" || st.Width != 1280 || st.WaylandDisplay != "wayland-0" || st.RuntimeDir == "" {
		t.Fatalf("%+v", st)
	}
	rd := st.RuntimeDir
	// the process is the user's, the sockets are private to the user
	if got := sh(t, name, "ps -o user= -p $(cat /var/lib/wei-agent/desktop/state.json | sed -n 's/.*\"pid\": *\\([0-9]*\\).*/\\1/p' | head -1)"); got != "vagrant" {
		t.Logf("desktop process user: %q (state.json lookup is best effort)", got)
	}
	if got := sh(t, name, "stat -c '%U %a' "+rd+" "+rd+"/spice.sock "+rd+"/wayland-0 "+rd+"/ctl.sock"); got != "vagrant 700\nvagrant 600\nvagrant 600\nvagrant 600" {
		t.Fatalf("modes: %q", got)
	}
	if got := sh(t, name, "ps -eo user=,args= | grep -c '[d]esktop run' ; ps -eo user=,args= | grep '[d]esktop run' | awk '{print $1}' | sort -u"); got != "1\nvagrant" {
		t.Fatalf("desktop processes: %q", got)
	}
	// a second start with the same user returns the same desktop, another user is refused
	if _, err := cl.SetUser(ctx, api.UserRequest{Name: "other"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "other"}); err == nil || !strings.Contains(err.Error(), "vagrant") {
		t.Fatalf("a second desktop for another user: %v", err)
	}
	if st2, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: 1280, Height: 800, Keymap: "jp"}); err != nil || st2.RuntimeDir != rd {
		t.Fatalf("%v %+v", err, st2)
	}

	apps, err := cl.DesktopApps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, a := range apps {
		ids[a.ID] = a.Name
	}
	t.Logf("%d applications: %v", len(apps), ids)
	for _, want := range []string{"foot", "footclient", "org.gtk.PrintEditor4", "org.gtk.Demo4"} {
		if _, ok := ids[want]; !ok {
			t.Errorf("application %s is not listed", want)
		}
	}
	for _, hidden := range []string{"gtk3-demo"} { // NoDisplay=true
		if _, ok := ids[hidden]; ok {
			t.Errorf("%s is listed although it is hidden", hidden)
		}
	}

	// the viewer: every SPICE channel is one exec of `desktop connect`
	dial := func() (net.Conn, error) { return cl.DialDesktop(ctx) }
	viewer := &probe.Client{Dial: dial, AgentCaps: []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapClipboard, spice.AgentCapClipboardByDemand, spice.AgentCapTextInput}, AgentIn: make(chan probe.AgentMsg, 1024), Notices: make(chan string, 4)}
	if err := viewer.Connect(); err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	viewer.StartAgent()
	// one reader of the agent messages: requests for the viewer's clipboard are
	// answered, everything else goes to inbox
	inbox := make(chan probe.AgentMsg, 4096)
	var pasteText atomic.Value
	go func() {
		for m := range viewer.AgentIn {
			if m.Type == spice.AgentMsgClipboardRequest {
				if txt, _ := pasteText.Load().(string); txt != "" {
					body := make([]byte, 4)
					binary.LittleEndian.PutUint32(body, spice.ClipboardUTF8Text)
					viewer.SendAgent(spice.AgentMsgClipboard, append(body, txt...))
					continue
				}
			}
			select {
			case inbox <- m:
			default:
			}
		}
	}()
	full := image.Rect(0, 0, 1280, 800)
	// the empty desktop says so on screen
	waitInk(t, viewer, image.Rect(200, 250, 1080, 550), 400, 10*time.Second, "notice of the empty desktop")
	viewer.SavePNG(filepath.Join(shots, "desktop-empty.png"))

	// start foot through the agent, type into it through SPICE
	if err := cl.LaunchDesktopApp(ctx, api.DesktopLaunch{App: "foot"}); err != nil {
		t.Fatal(err)
	}
	waitInk(t, viewer, image.Rect(60, 60, 700, 500), 20000, 15*time.Second, "foot window")
	time.Sleep(1500 * time.Millisecond) // the shell starts
	typeKeys(viewer, "touch /tmp/typed-ok\n")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, ok := shOK(name, "[ -e /tmp/typed-ok ]"); ok {
			break
		}
		if time.Now().After(deadline) {
			viewer.SavePNG(filepath.Join(shots, "desktop-typing-failed.png"))
			t.Fatal("what was typed did not arrive in the terminal")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if got := sh(t, name, "stat -c %U /tmp/typed-ok"); got != "vagrant" {
		t.Fatalf("typed command ran as %q", got)
	}
	viewer.SavePNG(filepath.Join(shots, "desktop-foot.png"))

	// windows and pictures of them, through the control socket: foot alone,
	// then covered by a GTK 4 window
	ws, err := cl.DesktopWindows(ctx)
	if err != nil || ws.Width != 1280 || ws.Height != 800 {
		t.Fatalf("%v %+v", err, ws)
	}
	var foot *api.DesktopWindow
	for i := range ws.Windows {
		if ws.Windows[i].AppID == "foot" {
			foot = &ws.Windows[i]
		}
	}
	if foot == nil || !foot.Focused || foot.Width < 100 || foot.Height < 100 {
		t.Fatalf("foot is not in the window list: %+v", ws)
	}
	t.Logf("windows: %+v", ws.Windows)
	before, err := cl.CaptureDesktop(ctx, api.DesktopCaptureRequest{Window: foot.ID})
	if err != nil {
		t.Fatal(err)
	}
	if before.X != foot.X || before.Y != foot.Y || before.Width != foot.Width || before.Height != foot.Height {
		t.Fatalf("the picture is %d,%d %dx%d, the window %+v", before.X, before.Y, before.Width, before.Height, *foot)
	}
	os.WriteFile(filepath.Join(shots, "window-foot.png"), before.PNG, 0o644)
	beforeImg, _ := png.Decode(bytes.NewReader(before.PNG))
	if n := inkOf(beforeImg, beforeImg.Bounds()); n < 100 {
		t.Fatalf("the picture of foot is empty (%d pixels that are not the background)", n)
	}

	// a program that fails to start is an error with its output, not a silent nothing
	err = cl.LaunchDesktopApp(ctx, api.DesktopLaunch{Command: []string{"sh", "-c", "echo no display here >&2; exit 7"}})
	if err == nil || !strings.Contains(err.Error(), "no display here") {
		t.Fatalf("a command that fails: %v", err)
	}
	if err := cl.LaunchDesktopApp(ctx, api.DesktopLaunch{Command: []string{"/no/such/program"}}); err == nil {
		t.Fatal("a missing program was accepted")
	}

	// clipboard, a program to the viewer: wl-copy
	asUser(t, name, "vagrant", rd, "echo -n 'コピーしたテキスト' | wl-copy")
	var grabbed bool
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && !grabbed; {
		select {
		case m := <-inbox:
			grabbed = m.Type == spice.AgentMsgClipboardGrab
		case <-time.After(200 * time.Millisecond):
		}
	}
	if !grabbed {
		t.Fatal("the viewer was not told about the copy")
	}
	req := make([]byte, 4)
	binary.LittleEndian.PutUint32(req, spice.ClipboardUTF8Text)
	viewer.SendAgent(spice.AgentMsgClipboardRequest, req)
	var got string
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && got == ""; {
		select {
		case m := <-inbox:
			if m.Type == spice.AgentMsgClipboard && len(m.Data) > 4 {
				got = string(m.Data[4:])
			}
		case <-time.After(200 * time.Millisecond):
		}
	}
	if got != "コピーしたテキスト" {
		t.Fatalf("clipboard to the viewer: %q", got)
	}
	// clipboard, the viewer to a program: wl-paste
	pasteText.Store("viewer text 日本語")
	viewer.SendAgent(spice.AgentMsgClipboardGrab, req)
	time.Sleep(300 * time.Millisecond)
	if got := asUser(t, name, "vagrant", rd, "timeout 10 wl-paste -n"); got != "viewer text 日本語" {
		t.Fatalf("clipboard to the program: %q", got)
	}

	// GTK 4 and Qt text fields use text-input: the viewer learns where the cursor
	// is and what it composes shows up in the field
	for _, tc := range []struct {
		toolkit string
		launch  api.DesktopLaunch
		kill    string
		click   [2]int // where to click to focus a text field, if the program does not start there
	}{
		{"gtk4", api.DesktopLaunch{Command: []string{"sh", "-c", "WAYLAND_DEBUG=1 exec gtk4-print-editor 2>/tmp/wl-gtk4.log"}}, "gtk4-print-editor", [2]int{}},
		{"qt6", api.DesktopLaunch{Command: []string{"sh", "-c", "WAYLAND_DEBUG=1 exec /usr/lib/x86_64-linux-gnu/qt6/examples/widgets/widgets/lineedits/bin/lineedits 2>/tmp/wl-qt6.log"}}, "lineedits", [2]int{329, 327}},
	} {
		for len(inbox) > 0 {
			<-inbox
		}
		if err := cl.LaunchDesktopApp(ctx, tc.launch); err != nil {
			t.Fatalf("%s: %v", tc.toolkit, err)
		}
		time.Sleep(6 * time.Second) // the toolkit starts, the window takes the focus
		if tc.click != [2]int{} {
			viewer.Mouse(tc.click[0], tc.click[1])
			viewer.Button(1, true)
			viewer.Button(1, false)
			time.Sleep(1500 * time.Millisecond)
		}
		var rect [5]int32
		var seen bool
		for drained := false; !drained; {
			select {
			case m := <-inbox:
				if m.Type == spice.AgentMsgTextCursorRect && len(m.Data) == 20 {
					for i := range rect {
						rect[i] = int32(binary.LittleEndian.Uint32(m.Data[4*i:]))
					}
					seen = true
				}
			default:
				drained = true
			}
		}
		viewer.SavePNG(filepath.Join(shots, "desktop-"+tc.toolkit+".png"))
		if !seen || rect[0] != 1 || rect[3] < 0 || rect[4] <= 0 || rect[1] < 0 || rect[2] < 0 || rect[1] > 1280 || rect[2] > 800 {
			t.Errorf("%s: the text field did not report a usable cursor rectangle: seen=%v %v", tc.toolkit, seen, rect)
			t.Logf("wayland debug: %s", sh(t, name, "grep -i 'text_input' /tmp/wl-"+tc.toolkit+".log | head -30; ls -la /tmp/wl-"+tc.toolkit+".log"))
			asUser(t, name, "vagrant", rd, "pkill -f '^(.*/)?"+tc.kill+"( |$)' || true")
			continue
		}
		field := image.Rect(int(rect[1])-4, int(rect[2])-4, int(rect[1])+300, int(rect[2])+int(rect[4])+4)
		before := darkIn(viewer.Image(), field)
		pre := make([]byte, 8)
		binary.LittleEndian.PutUint32(pre, 0)
		binary.LittleEndian.PutUint32(pre[4:], uint32(len("にほんご")))
		viewer.SendAgent(spice.AgentMsgTextPreedit, append(pre, "にほんご"...))
		time.Sleep(1200 * time.Millisecond)
		viewer.SavePNG(filepath.Join(shots, "desktop-"+tc.toolkit+"-preedit.png"))
		afterPre := darkIn(viewer.Image(), field)
		viewer.SendAgent(spice.AgentMsgTextCommit, []byte("日本語のテスト"))
		time.Sleep(1200 * time.Millisecond)
		viewer.SavePNG(filepath.Join(shots, "desktop-"+tc.toolkit+"-commit.png"))
		afterCommit := darkIn(viewer.Image(), field)
		t.Logf("%s: field %v ink %d -> preedit %d -> commit %d", tc.toolkit, field, before, afterPre, afterCommit)
		if afterPre == before {
			t.Errorf("%s: the preedit text did not show", tc.toolkit)
		}
		if afterCommit == afterPre {
			t.Errorf("%s: the committed text did not show", tc.toolkit)
		}
		asUser(t, name, "vagrant", rd, "pkill -f '^(.*/)?"+tc.kill+"( |$)' || true")
		time.Sleep(500 * time.Millisecond)
	}

	// covering comes after the text input steps: every window that opens moves
	// the places of the next ones, and those steps click at fixed places
	foot0, err := cl.CaptureDesktop(ctx, api.DesktopCaptureRequest{Window: foot.ID})
	if err != nil {
		t.Fatal(err)
	}
	beforeImg, _ = png.Decode(bytes.NewReader(foot0.PNG))
	if err := cl.LaunchDesktopApp(ctx, api.DesktopLaunch{App: "org.gtk.Demo4"}); err != nil {
		t.Fatal(err)
	}
	var gtk *api.DesktopWindow
	for end := time.Now().Add(30 * time.Second); gtk == nil && time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		w2, err := cl.DesktopWindows(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i := range w2.Windows {
			if w2.Windows[i].AppID == "org.gtk.Demo4" && w2.Windows[i].Width > 100 {
				gtk = &w2.Windows[i]
			}
		}
	}
	if gtk == nil {
		t.Fatal("the GTK window did not appear in the list")
	}
	over := image.Rect(foot.X, foot.Y, foot.X+foot.Width, foot.Y+foot.Height).Intersect(image.Rect(gtk.X, gtk.Y, gtk.X+gtk.Width, gtk.Y+gtk.Height))
	t.Logf("foot %+v, gtk %+v, overlap %v", *foot, *gtk, over)
	if over.Dx()*over.Dy() < 5000 {
		t.Logf("the windows do not overlap enough to test covering")
	} else {
		time.Sleep(1500 * time.Millisecond) // let it draw
		desk, err := cl.CaptureDesktop(ctx, api.DesktopCaptureRequest{})
		if err != nil {
			t.Fatal(err)
		}
		deskImg, _ := png.Decode(bytes.NewReader(desk.PNG))
		os.WriteFile(filepath.Join(shots, "desktop-covered.png"), desk.PNG, 0o644)
		after, err := cl.CaptureDesktop(ctx, api.DesktopCaptureRequest{Window: foot.ID})
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(shots, "window-foot-covered.png"), after.PNG, 0o644)
		afterImg, _ := png.Decode(bytes.NewReader(after.PNG))
		// where the GTK window covers foot the desktop and foot's own picture differ
		// a lot, and foot's picture is what it was before
		local := over.Sub(image.Pt(foot.X, foot.Y))
		differ := func(a, b image.Image, r image.Rectangle, ra image.Point) int {
			n := 0
			for y := r.Min.Y; y < r.Max.Y; y++ {
				for x := r.Min.X; x < r.Max.X; x++ {
					if a.At(x, y) != b.At(x+ra.X, y+ra.Y) {
						n++
					}
				}
			}
			return n
		}
		area := local.Dx() * local.Dy()
		if d := differ(afterImg, deskImg, local, image.Pt(foot.X, foot.Y)); d < area/2 {
			t.Fatalf("the desktop shows foot where the GTK window covers it (%d of %d pixels differ)", d, area)
		}
		if d := differ(afterImg, beforeImg, local, image.Pt(0, 0)); d > area/50 {
			t.Fatalf("the picture of the covered window changed: %d of %d pixels", d, area)
		}
	}
	// close the GTK window, which a later step must not find in its way; its id
	// is not given to another window
	shOK(name, "pkill -x gtk4-demo")
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		if w2, err := cl.DesktopWindows(ctx); err == nil && !hasWindow(w2, gtk.ID) {
			break
		}
	}
	if w2, err := cl.DesktopWindows(ctx); err != nil || hasWindow(w2, gtk.ID) || !hasWindow(w2, foot.ID) {
		t.Fatalf("after closing the GTK window: %v %+v", err, w2)
	}
	if _, err := cl.CaptureDesktop(ctx, api.DesktopCaptureRequest{Window: gtk.ID}); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("a window that is gone: %v", err)
	}

	// a second viewer takes over, the first is told
	viewer2 := &probe.Client{Dial: dial}
	if err := viewer2.Connect(); err != nil {
		t.Fatal(err)
	}
	defer viewer2.Close()
	select {
	case n := <-viewer.Notices:
		if !strings.Contains(n, "took over") {
			t.Errorf("notice: %q", n)
		}
	case <-time.After(10 * time.Second):
		t.Error("the first viewer got no notice")
	}
	waitInk(t, viewer2, image.Rect(60, 60, 700, 500), 20000, 10*time.Second, "foot window on the second viewer")

	// the agent is upgraded while the desktop runs: the desktop and its programs live on
	pid := sh(t, name, "pgrep -u vagrant -f 'desktop run' | head -1")
	footPID := sh(t, name, "pgrep -u vagrant -x foot | head -1")
	cl2, res, err := mgr2.Ensure(ctx, name)
	if err != nil || !res.Installed {
		t.Fatalf("%v %+v", err, res)
	}
	if got := sh(t, name, "pgrep -u vagrant -f 'desktop run' | head -1"); got != pid {
		t.Fatalf("the desktop was replaced during the upgrade: %s -> %s", pid, got)
	}
	if got := sh(t, name, "pgrep -u vagrant -x foot | head -1"); got != footPID {
		t.Fatalf("foot did not survive the upgrade: %s -> %s", footPID, got)
	}
	if st, err := cl2.Desktop(ctx); err != nil || !st.Running || st.RuntimeDir != rd {
		t.Fatalf("after the upgrade: %v %+v", err, st)
	}
	viewer3 := &probe.Client{Dial: func() (net.Conn, error) { return cl2.DialDesktop(ctx) }}
	if err := viewer3.Connect(); err != nil {
		t.Fatalf("connect through the new agent: %v", err)
	}
	waitInk(t, viewer3, image.Rect(60, 60, 700, 500), 20000, 10*time.Second, "foot window after the upgrade")
	// a resize from the viewer reaches the programs
	viewer3.Resize(1024, 700)
	deadline = time.Now().Add(5 * time.Second)
	for {
		if w, h := viewer3.Size(); w == 1024 && h == 700 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no resize")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st, _ := cl2.Desktop(ctx); st == nil || st.Width != 1024 || st.Height != 700 {
		t.Fatalf("the agent does not know the new size: %+v", st)
	}
	_ = full

	viewer3.Close()

	// a crash of the enabled desktop: the agent starts it again, and says that it did;
	// the programs of the dead desktop are gone with it
	sh(t, name, "kill -9 "+pid)
	deadline = time.Now().Add(30 * time.Second)
	var again *api.DesktopStatus
	for time.Now().Before(deadline) {
		if s, err := cl2.Desktop(ctx); err == nil && s.Running && len(s.Notes) > 0 {
			again = s
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if again == nil || !strings.Contains(again.Notes[0], "started again") || !again.Enabled {
		t.Fatalf("a killed desktop did not come back with a word about it: %+v", again)
	}
	t.Logf("after the crash: %v", again.Notes)
	if newPID := sh(t, name, "pgrep -u vagrant -f 'desktop run' | head -1"); newPID == pid || newPID == "" {
		t.Fatalf("the desktop has the old pid %q", newPID)
	}
	if _, ok := shOK(name, "pgrep -u vagrant -x foot"); ok {
		t.Error("foot outlived its crashed desktop")
	}

	// start again, then stop: nothing is left, and the stop leaves no error behind
	if st, err = cl2.StartDesktop(ctx, api.DesktopRequest{User: "vagrant"}); err != nil || !st.Running || st.Error != "" {
		t.Fatalf("%v %+v", err, st)
	}
	if err := cl2.LaunchDesktopApp(ctx, api.DesktopLaunch{App: "org.gtk.Demo4"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if err := cl2.StopDesktop(ctx); err != nil {
		t.Fatal(err)
	}
	if s, err := cl2.Desktop(ctx); err != nil || s.Running || s.Error != "" {
		t.Fatalf("after stop: %v %+v", err, s)
	}
	if out, ok := shOK(name, "pgrep -u vagrant -f 'desktop run|gtk4-demo|foot'"); ok {
		t.Fatalf("processes left after the stop: %s", out)
	}
	if _, ok := shOK(name, "ls "+rd+"/spice.sock"); ok {
		t.Error("socket left after the stop")
	}
	if err := cl2.StopDesktop(ctx); err != nil {
		t.Fatalf("stopping twice: %v", err)
	}
	_ = fmt.Sprint
}

// TestPodmanSystemdDesktop runs the desktop in a container with systemd as
// PID 1 and logind: the user's /run/user/UID is mounted by systemd and stays
// alone, and the desktop outlives restarts, stops and upgrades of the agent unit.
func TestPodmanSystemdDesktop(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman not available")
	}
	const base = "localhost/wei-agent-test-systemd"
	if err := exec.Command("podman", "image", "exists", base).Run(); err != nil {
		if out, err := exec.Command("podman", "build", "-q", "-t", base, "-f", "testdata/systemd.Containerfile", "testdata").CombinedOutput(); err != nil {
			t.Fatalf("building the test image: %v\n%s", err, out)
		}
	}
	image := ensureImage(t, "localhost/wei-agent-test-systemd-desktop", "testdata/systemd-desktop.Containerfile")
	buildAgents(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	name := containerPrefix + "sddesk-" + rnd()
	podman(t, "run", "-d", "--name", name, "--systemd=always", "--cap-add", "NET_ADMIN", image)
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", name).Run() })
	for i := 0; i < 60; i++ {
		if out, _ := shOK(name, "systemctl is-system-running"); out == "running" || out == "degraded" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	pe := podmanExec{}
	copts := WithClientOptions(Options{CallTimeout: 15 * time.Second})
	mgr1 := NewManager(pe, copts, WithBinary(func() ([]byte, error) { return binV1, nil }))
	mgr2 := NewManager(pe, copts, WithBinary(func() ([]byte, error) { return binV2, nil }))
	cl, res, err := mgr1.Ensure(ctx, name)
	if err != nil || res.Info.Init != "systemd" {
		t.Fatalf("%v %+v", err, res)
	}
	if _, err := cl.SetUser(ctx, api.UserRequest{Name: "vagrant"}); err != nil {
		t.Fatal(err)
	}
	// logind manages /run/user/1000 for a user that lingers
	uid := sh(t, name, "id -u vagrant")
	sh(t, name, "loginctl enable-linger vagrant")
	for i := 0; i < 50; i++ {
		if _, ok := shOK(name, "mountpoint -q /run/user/"+uid); ok {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	userMount := sh(t, name, "findmnt -n -o SOURCE,TARGET /run/user/"+uid+" || true")

	st, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: 1024, Height: 768})
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(st.RuntimeDir, "/run/user/") {
		t.Fatalf("the desktop uses logind's directory: %s", st.RuntimeDir)
	}
	if got := sh(t, name, "findmnt -n -o SOURCE,TARGET /run/user/"+uid+" || true"); got != userMount {
		t.Fatalf("/run/user/%s changed: %q -> %q", uid, userMount, got)
	}
	if err := cl.LaunchDesktopApp(ctx, api.DesktopLaunch{App: "foot"}); err != nil {
		t.Fatal(err)
	}
	dial := func() (net.Conn, error) { return cl.DialDesktop(ctx) }
	viewer := &probe.Client{Dial: dial}
	if err := viewer.Connect(); err != nil {
		t.Fatal(err)
	}
	waitInk(t, viewer, image0(), 20000, 15*time.Second, "foot window")
	viewer.SavePNG(filepath.Join(scratch(t), "systemd-desktop.png"))
	viewer.Close()

	pid := sh(t, name, "pgrep -u vagrant -f 'desktop run' | head -1")
	footPID := sh(t, name, "pgrep -u vagrant -x foot | head -1")
	same := func(what string) {
		t.Helper()
		if got := sh(t, name, "pgrep -u vagrant -f 'desktop run' | head -1"); got != pid {
			t.Fatalf("%s: the desktop was replaced (%s -> %s)", what, pid, got)
		}
		if got := sh(t, name, "pgrep -u vagrant -x foot | head -1"); got != footPID {
			t.Fatalf("%s: foot is gone (%s -> %s)", what, footPID, got)
		}
	}
	// the unit is restarted (what `install` does for an upgrade)
	sh(t, name, "systemctl restart wei-agent")
	same("systemctl restart")
	if s, err := mgr1.Client(name).Desktop(ctx); err != nil || !s.Running {
		t.Fatalf("after restart: %v %+v", err, s)
	}
	// an upgrade through the manager
	cl2, res, err := mgr2.Ensure(ctx, name)
	if err != nil || !res.Installed {
		t.Fatalf("%v %+v", err, res)
	}
	same("upgrade")
	// the unit is stopped for a while and started again
	sh(t, name, "systemctl stop wei-agent")
	time.Sleep(2 * time.Second)
	same("systemctl stop")
	sh(t, name, "systemctl start wei-agent")
	if s, err := mgr2.Client(name).Desktop(ctx); err != nil || !s.Running || s.RuntimeDir != st.RuntimeDir {
		t.Fatalf("after stop and start: %v %+v", err, s)
	}
	// logind ends the user's session: the desktop is not part of it
	sh(t, name, "systemctl stop user@"+uid+".service || true")
	time.Sleep(time.Second)
	same("user@.service stopped")
	viewer2 := &probe.Client{Dial: func() (net.Conn, error) { return cl2.DialDesktop(ctx) }}
	if err := viewer2.Connect(); err != nil {
		t.Fatal(err)
	}
	waitInk(t, viewer2, image0(), 20000, 10*time.Second, "foot window after the unit was restarted")
	viewer2.Close()

	// an ssh login on a machine with systemd: the variables of the desktop are
	// there, and what logind made is not touched: systemctl --user works, and
	// XDG_RUNTIME_DIR is still /run/user/UID
	setupSSH(t, ctx, cl2, name, "vagrant", false)
	login := sshLogin(t, name, "vagrant", "systemctl --user show-environment >/dev/null 2>&1; echo systemctl=$?; echo R=$XDG_RUNTIME_DIR; echo W=$WAYLAND_DISPLAY; echo B=$DBUS_SESSION_BUS_ADDRESS")
	t.Logf("ssh login on systemd: %s", login)
	for _, want := range []string{"systemctl=0", "R=/run/user/" + uid, "W=" + st.RuntimeDir + "/wayland-0", "B=unix:path=" + st.RuntimeDir + "/bus"} {
		if !strings.Contains(login, want) {
			t.Errorf("ssh login shell lacks %q:\n%s", want, login)
		}
	}
	if got := sh(t, name, "findmnt -n -o SOURCE,TARGET /run/user/"+uid+" || true"); got != userMount {
		t.Fatalf("/run/user/%s changed by the login: %q -> %q", uid, userMount, got)
	}

	// the machine restarts: the desktop is back, with its size, and the shell
	// files are there
	if s, err := cl2.Desktop(ctx); err != nil || !s.Enabled {
		t.Fatalf("%v %+v", err, s)
	}
	podman(t, "restart", "-t", "10", name)
	for i := 0; i < 90; i++ {
		if out, _ := shOK(name, "systemctl is-system-running"); out == "running" || out == "degraded" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	var back *api.DesktopStatus
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(time.Second) {
		if s, err := mgr2.Client(name).Desktop(ctx); err == nil && s.Running {
			back = s
			break
		}
	}
	if back == nil || !back.Enabled || back.Width != 1024 || back.Height != 768 || back.User != "vagrant" || back.Error != "" || len(back.Notes) != 0 {
		t.Fatalf("after the machine restarted: %+v", back)
	}
	if _, ok := shOK(name, "test -e /etc/profile.d/wei-desktop.sh"); !ok {
		t.Error("no profile script after the restart")
	}
	if got := sshLogin(t, name, "vagrant", "echo $WAYLAND_DISPLAY"); got != back.RuntimeDir+"/wayland-0" {
		t.Errorf("a login shell after the restart: %q", got)
	}
	v3 := &probe.Client{Dial: func() (net.Conn, error) { return mgr2.Client(name).DialDesktop(ctx) }}
	if err := v3.Connect(); err != nil {
		t.Fatalf("connecting to the desktop after the restart: %v", err)
	}
	v3.Close()
	cl2 = mgr2.Client(name)

	if err := cl2.StopDesktop(ctx); err != nil {
		t.Fatal(err)
	}
	if out, ok := shOK(name, "pgrep -u vagrant -f 'desktop run|foot'"); ok {
		t.Fatalf("left after the stop: %s", out)
	}
}

func image0() image.Rectangle { return image.Rect(40, 40, 600, 400) }

var (
	oldOnce sync.Once
	binOld  []byte
	oldErr  error
)

// buildOldAgent builds an agent without the desktop endpoints (build tag
// nodesktop): its mux answers them like the agents that predate the desktop.
func buildOldAgent(t *testing.T) []byte {
	buildAgents(t)
	oldOnce.Do(func() {
		dir := os.Getenv("WEI_SCRATCH")
		if dir == "" {
			dir = os.TempDir()
		}
		out := filepath.Join(dir, "agent-old")
		cmd := exec.Command("go", "build", "-trimpath", "-tags", "nodesktop", "-ldflags", "-s -w -X github.com/moriyoshi/wei/internal/agent/api.BuildVersion=test-old", "-o", out, "../../../cmd/wei-agent")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
		if b, err := cmd.CombinedOutput(); err != nil {
			oldErr = fmt.Errorf("build: %v\n%s", err, b)
			return
		}
		binOld, oldErr = os.ReadFile(out)
	})
	if oldErr != nil {
		t.Fatal(oldErr)
	}
	return binOld
}

// An agent that is already running in a machine and has no desktop API gives
// a clear error from every desktop call, and works after it is upgraded.
func TestPodmanDesktopOldAgent(t *testing.T) {
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman not available")
	}
	old := buildOldAgent(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	name := startContainer(t, distros[0])
	pe := podmanExec{}
	copts := WithClientOptions(Options{CallTimeout: 15 * time.Second})
	cl, _, err := NewManager(pe, copts, WithBinary(func() ([]byte, error) { return old, nil })).Ensure(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := cl.Info(ctx); err != nil || info.AgentVersion != "test-old" {
		t.Fatalf("%v %+v", err, info)
	}
	if _, err := cl.Desktop(ctx); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("Desktop: %v", err)
	}
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant"}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("StartDesktop: %v", err)
	}
	if _, err := cl.DesktopApps(ctx); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("DesktopApps: %v", err)
	}
	if err := cl.LaunchDesktopApp(ctx, api.DesktopLaunch{App: "foot"}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("LaunchDesktopApp: %v", err)
	}
	if _, err := cl.FindApps(ctx, api.DesktopAppsQuery{Query: "foot"}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("FindApps: %v", err)
	}
	if _, err := cl.WatchWindows(ctx, api.WindowsWatch{After: 1, WaitMS: 10}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("WatchWindows: %v", err)
	}
	if _, err := cl.OpenDesktopApp(ctx, api.DesktopOpen{App: "foot"}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("OpenDesktopApp: %v", err)
	}
	if _, err := cl.SwitchWindow(ctx, api.WindowSwitch{ID: 1}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("SwitchWindow: %v", err)
	}
	if _, err := cl.CloseWindow(ctx, api.WindowClose{ID: 1}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("CloseWindow: %v", err)
	}
	if err := cl.StopDesktop(ctx); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("StopDesktop: %v", err)
	}
	if _, err := cl.DialDesktop(ctx); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("DialDesktop: %v", err)
	}
	// the same agent is still fine for everything else, and the upgrade fixes it
	if _, err := cl.Ready(ctx, api.ReadyQuery{Timeout: time.Second}); err != nil {
		t.Fatal(err)
	}
	cl2, res, err := NewManager(pe, copts, WithBinary(func() ([]byte, error) { return binV2, nil })).Ensure(ctx, name)
	if err != nil || !res.Installed {
		t.Fatalf("%v %+v", err, res)
	}
	if st, err := cl2.Desktop(ctx); err != nil || st.Running {
		t.Fatalf("after the upgrade: %v %+v", err, st)
	}
}
