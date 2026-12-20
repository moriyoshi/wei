//go:build podman

package host

import (
	"context"
	"fmt"
	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/screen/spiceserver/probe"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// evdevOf maps what the tests type to Linux key codes.
func evdevOf(c rune) uint32 {
	letters := map[rune]uint32{'q': 16, 'w': 17, 'e': 18, 'r': 19, 't': 20, 'y': 21, 'u': 22, 'i': 23, 'o': 24, 'p': 25,
		'a': 30, 's': 31, 'd': 32, 'f': 33, 'g': 34, 'h': 35, 'j': 36, 'k': 37, 'l': 38, 'z': 44, 'x': 45, 'c': 46, 'v': 47, 'b': 48, 'n': 49, 'm': 50}
	if k, ok := letters[c]; ok {
		return k
	}
	switch c {
	case '-':
		return 12
	case '1':
		return 2
	}
	return 0
}

// Keys typed fast into a text field of a program arrive whole, whatever
// repeats in them (a letter pressed again shortly after it was released).
// WEI_KEYS_RUNS sets the number of lines per pace.
func TestPodmanKeysArriveWhole(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	runs := envInt("WEI_KEYS_RUNS", 30)
	const line = "guest-secret-1"
	r := newIMERig(t, img)
	r.start("zenity --entry --text=x >/tmp/out 2>>/tmp/err")
	defer r.stop("zenity")
	if !r.waitField(60 * time.Second) {
		t.Fatal("no text field")
	}
	time.Sleep(time.Second)
	for _, gap := range []time.Duration{0, time.Millisecond, 3 * time.Millisecond, 10 * time.Millisecond} {
		bad := map[string]int{}
		for i := 0; i < runs; i++ {
			if !r.clear() {
				t.Fatalf("not emptied: %q", r.content())
			}
			for _, c := range line {
				k := evdevOf(c)
				r.c.Key(k, true)
				if gap > 0 {
					time.Sleep(gap)
				}
				r.c.Key(k, false)
				if gap > 0 {
					time.Sleep(gap)
				}
			}
			if got := r.settled(); got != line {
				bad[got]++
			}
		}
		t.Logf("gap %v: %d of %d lines were wrong: %v", gap, len(bad), runs, bad)
		if len(bad) > 0 {
			t.Errorf("gap %v: %v", gap, bad)
		}
	}
}

// The same with a program that has just been started, the way the chain
// scenarios do it: a new text field for every line, the keys sent as soon as
// the program has a text cursor, a few milliseconds each, and Enter at the end.
func TestPodmanKeysIntoANewProgram(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	runs := envInt("WEI_KEYS_RUNS", 30)
	const line = "guest-secret-1"
	r := newIMERig(t, img)
	bad := map[string]int{}
	for i := 0; i < runs; i++ {
		sh(t, r.name, "rm -f /tmp/out; pkill -x zenity; true")
		r.start("zenity --entry --text=x >/tmp/out 2>>/tmp/err")
		if !r.waitField(60 * time.Second) {
			t.Fatalf("run %d: no text field", i)
		}
		for _, gap := range []time.Duration{5 * time.Millisecond} {
			for _, c := range line {
				k := evdevOf(c)
				r.c.Key(k, true)
				time.Sleep(gap)
				r.c.Key(k, false)
			}
		}
		r.tap(keyEnter)
		var got string
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			out, _ := shOK(r.name, "cat /tmp/out 2>/dev/null")
			if got = strings.TrimSpace(out); got != "" {
				break
			}
		}
		if got != line {
			bad[got]++
		}
	}
	t.Logf("%d of %d lines were wrong: %v", len(bad), runs, bad)
	if len(bad) > 0 {
		t.Errorf("%v", bad)
	}
}

// The whole guest chain of a viewer's keys: the agent's connection, the
// desktop process, the SPICE server, the compositor and a program that has
// just been started, with the text input and text order capabilities that the
// web page negotiates.
func TestPodmanKeysViaDesktop(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	buildAgents(t)
	runs := envInt("WEI_KEYS_RUNS", 30)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	name := containerPrefix + "keysdesk-" + rnd()
	args := []string{"run", "-d", "--init", "--name", name, "--shm-size=512m"}
	if v := os.Getenv("WEI_KEYS_CPUS"); v != "" {
		args = append(args, "--cpus", v) // a slow machine: the program answers late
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
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: 1280, Height: 800}); err != nil {
		t.Fatal(err)
	}
	viewer := &probe.Client{Dial: func() (net.Conn, error) { return cl.DialDesktop(ctx) },
		AgentCaps: []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapTextInput, spice.AgentCapTextOrder}, AgentIn: make(chan probe.AgentMsg, 4096), Notices: make(chan string, 4)}
	if err := viewer.Connect(); err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	viewer.StartAgent()
	cursor := make(chan struct{}, 1024)
	var traceMu sync.Mutex
	var traceOn bool
	var traceT0 time.Time
	var traceLines []string
	note := func(f string, a ...any) {
		traceMu.Lock()
		defer traceMu.Unlock()
		if traceOn {
			traceLines = append(traceLines, fmt.Sprintf("%6.1fms ", float64(time.Since(traceT0).Microseconds())/1000)+fmt.Sprintf(f, a...))
		}
	}
	go func() {
		for m := range viewer.AgentIn {
			if m.Type == spice.AgentMsgTextCursorRect {
				if cr, err := spice.DecodeCursorRect(m.Data); err == nil {
					note("  cursorrect enabled=%v x=%d y=%d w=%d h=%d", cr.Enabled, cr.X, cr.Y, cr.W, cr.H)
				}
				select {
				case cursor <- struct{}{}:
				default:
				}
			}
		}
	}()
	const line = "guest-secret-1"
	codeOf := func(r rune) string {
		switch {
		case r >= 'a' && r <= 'z':
			return "Key" + strings.ToUpper(string(r))
		case r == '-':
			return "Minus"
		case r >= '0' && r <= '9':
			return "Digit" + string(r)
		}
		return ""
	}
	bad := map[string]int{}
	for i := 0; i < runs; i++ {
		sh(t, name, "rm -f /tmp/out; touch /tmp/out; chmod 666 /tmp/out")
		for len(cursor) > 0 {
			<-cursor
		}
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
		select {
		case <-cursor: // the program has a text cursor: what the page waits for
		case <-time.After(20 * time.Second):
			t.Fatalf("run %d: no text cursor", i)
		}
		traceMu.Lock()
		traceOn, traceT0, traceLines = i == 0, time.Now(), nil
		traceMu.Unlock()
		for _, c := range line {
			k := codeOf(c)
			note("key %c down", c)
			viewer.Key(k, true)
			time.Sleep(5 * time.Millisecond)
			note("key %c up", c)
			viewer.Key(k, false)
		}
		time.Sleep(300 * time.Millisecond)
		traceMu.Lock()
		if traceOn {
			t.Logf("trace of the first line:\n%s", strings.Join(traceLines, "\n"))
		}
		traceOn = false
		traceMu.Unlock()
		viewer.Key("Enter", true)
		viewer.Key("Enter", false)
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			ws, err := cl.DesktopWindows(ctx)
			if err == nil && !hasWindow(ws, win) {
				break
			}
		}
		out, _ := shOK(name, "cat /tmp/out")
		if strings.TrimSpace(out) != line {
			bad[strings.TrimSpace(out)]++
		}
	}
	t.Logf("%d of %d lines were wrong: %v", len(bad), runs, bad)
	if len(bad) > 0 {
		t.Errorf("%v", bad)
	}
}

func TestPodmanKeysViaDesktopCopyPaste(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	buildAgents(t)
	runs := envInt("WEI_KEYS_RUNS", 30)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	name := containerPrefix + "keyscopy-" + rnd()
	args := []string{"run", "-d", "--init", "--name", name, "--shm-size=512m"}
	if v := os.Getenv("WEI_KEYS_CPUS"); v != "" {
		args = append(args, "--cpus", v) // a slow machine: the program answers late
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
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant", Width: 1280, Height: 800}); err != nil {
		t.Fatal(err)
	}
	viewer := &probe.Client{Dial: func() (net.Conn, error) { return cl.DialDesktop(ctx) },
		AgentCaps: []int{spice.AgentCapMonitorsConfig, spice.AgentCapReply, spice.AgentCapTextInput, spice.AgentCapTextOrder}, AgentIn: make(chan probe.AgentMsg, 4096), Notices: make(chan string, 4)}
	if err := viewer.Connect(); err != nil {
		t.Fatal(err)
	}
	defer viewer.Close()
	viewer.StartAgent()
	cursor := make(chan struct{}, 1024)
	go func() {
		for m := range viewer.AgentIn {
			if m.Type == spice.AgentMsgTextCursorRect {
				select {
				case cursor <- struct{}{}:
				default:
				}
			}
		}
	}()
	const line = "guest-secret-1"
	codeOf := func(r rune) string {
		switch {
		case r >= 'a' && r <= 'z':
			return "Key" + strings.ToUpper(string(r))
		case r == '-':
			return "Minus"
		case r >= '0' && r <= '9':
			return "Digit" + string(r)
		}
		return ""
	}
	bad := map[string]int{}
	for i := 0; i < runs; i++ {
		sh(t, name, "rm -f /tmp/out; touch /tmp/out; chmod 666 /tmp/out")
		for len(cursor) > 0 {
			<-cursor
		}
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
		select {
		case <-cursor: // the program has a text cursor: what the page waits for
		case <-time.After(20 * time.Second):
			t.Fatalf("run %d: no text cursor", i)
		}
		typeLine := func() {
			for _, c := range line {
				k := codeOf(c)
				viewer.Key(k, true)
				time.Sleep(5 * time.Millisecond)
				viewer.Key(k, false)
			}
		}
		press := func(keys ...string) {
			for _, k := range keys {
				viewer.Key(k, true)
			}
			for j := len(keys) - 1; j >= 0; j-- {
				viewer.Key(keys[j], false)
			}
		}
		typeLine()
		shOK(name, "sleep 0.3")
		press("ControlLeft", "KeyA")
		press("ControlLeft", "KeyC")
		// a second field, the first window stays (a copied text lives as long as the program that has it)
		for len(cursor) > 0 {
			<-cursor
		}
		before2, _ := cl.DesktopWindows(ctx)
		if err := cl.LaunchDesktopApp(ctx, api.DesktopLaunch{Command: []string{"sh", "-c", "LANG=C.UTF-8 exec zenity --entry --text=y >/tmp/out 2>/tmp/err2"}}); err != nil {
			t.Fatal(err)
		}
		var win2 uint32
		for end := time.Now().Add(30 * time.Second); win2 == 0 && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			ws, err := cl.DesktopWindows(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range ws.Windows {
				if w.Width > 50 && !hasWindow(before2, w.ID) {
					win2 = w.ID
				}
			}
		}
		if win2 == 0 {
			t.Fatalf("run %d: no second window", i)
		}
		select {
		case <-cursor:
		case <-time.After(20 * time.Second):
			t.Fatalf("run %d: no text cursor in the second window", i)
		}
		press("ControlLeft", "KeyV")
		time.Sleep(500 * time.Millisecond)
		viewer.Key("Enter", true)
		viewer.Key("Enter", false)
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			ws, err := cl.DesktopWindows(ctx)
			if err == nil && !hasWindow(ws, win2) {
				break
			}
		}
		sh(t, name, "pkill -x zenity; true")
		out, _ := shOK(name, "cat /tmp/out")
		if strings.TrimSpace(out) != line {
			bad[strings.TrimSpace(out)]++
		}
	}
	t.Logf("%d of %d lines were wrong: %v", len(bad), runs, bad)
	if len(bad) > 0 {
		t.Errorf("%v", bad)
	}
}
