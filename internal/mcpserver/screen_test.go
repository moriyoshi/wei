package mcpserver_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/mcpscreen"
	"image/png"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/moriyoshi/wei/internal/screen/screentest"
)

// callFull is call with the pictures that came back.
func callFull(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) (text string, isErr bool, pngs [][]byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			b.WriteString(c.Text)
		case *mcp.ImageContent:
			if c.MIMEType != "image/png" {
				t.Errorf("a %s picture", c.MIMEType)
			}
			pngs = append(pngs, c.Data)
		}
	}
	return b.String(), res.IsError, pngs
}

func openDesktop(t *testing.T, r *rig, cs *mcp.ClientSession) string {
	t.Helper()
	text, isErr := call(t, cs, "screen_open", map[string]any{"environment": "shop", "machine": "web", "kind": "desktop"})
	if isErr {
		t.Fatal(text)
	}
	h := field(text, "handle")
	if !regexp.MustCompile(`^scr_[0-9a-f]{16}$`).MatchString(h) {
		t.Fatalf("handle %q in\n%s", h, text)
	}
	return h
}

func TestAScreenSessionFromOpenToClose(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	h := openDesktop(t, r, cs)

	// Pictures: scaled, with a record of how, and an id.
	text, isErr, pngs := callFull(t, cs, "screen_screenshot", map[string]any{"handle": h, "max_size": 640})
	if isErr || len(pngs) != 1 {
		t.Fatalf("%v %d\n%s", isErr, len(pngs), text)
	}
	img, err := png.Decode(bytes.NewReader(pngs[0]))
	if err != nil || img.Bounds().Dx() != 640 || img.Bounds().Dy() != 360 {
		t.Fatalf("%v %v", err, img.Bounds())
	}
	shot := field(text, "screenshot")
	for _, want := range []string{"scaled by 0.500", "1280x720", "frame:", "untrusted", "screenshot=" + shot} {
		if !strings.Contains(text, want) {
			t.Errorf("the reply lacks %q:\n%s", want, text)
		}
	}

	// A window of the desktop, which shows up in the list, with its text
	// fenced and its picture alone.
	id, err := r.eng.Fake.OpenDesktopWindow("shop", "web", "Notes HOSTILE-TITLE", "org.example.Notes", 400, 300, 0x3366cc)
	if err != nil {
		t.Fatal(err)
	}
	wl, isErr := call(t, cs, "screen_windows", map[string]any{"handle": h})
	if isErr || !strings.Contains(wl, "HOSTILE-TITLE") || !strings.Contains(wl, "untrusted") {
		t.Fatalf("%v\n%s", isErr, wl)
	}
	if outside := regexp.MustCompile(`(?s)\[guest window list begins.*?\[guest window list ends[^\]]*\]`).ReplaceAllString(wl, ""); strings.Contains(outside, "HOSTILE") {
		t.Fatalf("a window title is outside the fence:\n%s", wl)
	}
	wid := regexp.MustCompile(`id=(\d+) `).FindStringSubmatch(wl)
	if wid == nil {
		t.Fatalf("no window id in\n%s", wl)
	}
	text, isErr, pngs = callFull(t, cs, "screen_screenshot", map[string]any{"handle": h, "window": json_n(t, wid[1])})
	if isErr || len(pngs) != 1 || !strings.Contains(text, "window") || !strings.Contains(text, "x=") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	_ = id

	// A click, in the pixels of a scaled screenshot, and a picture after it.
	text, isErr, pngs = callFull(t, cs, "screen_input", map[string]any{"handle": h, "screenshot": shot,
		"actions":         []map[string]any{{"action": "click", "x": 100, "y": 100}, {"action": "type", "text": "hello"}, {"action": "keys", "keys": []string{"enter"}}},
		"take_screenshot": true})
	if isErr || len(pngs) != 1 || !strings.Contains(text, "done: 3 of 3 actions") || !strings.Contains(text, "frame:") || !strings.Contains(text, "untrusted") {
		t.Fatalf("%v\n%s", isErr, text)
	}

	// Without a picture it says so, and what frame it is.
	text, isErr, pngs = callFull(t, cs, "screen_input", map[string]any{"handle": h, "actions": []map[string]any{{"action": "move", "x": 5, "y": 5}}})
	if isErr || len(pngs) != 0 || !strings.Contains(text, "frame:") || !strings.Contains(text, "take_screenshot") {
		t.Fatalf("%v\n%s", isErr, text)
	}

	list, _ := call(t, cs, "screen_list", nil)
	if !strings.Contains(list, h) || !strings.Contains(list, "desktop") || !strings.Contains(list, "open") {
		t.Fatalf("%s", list)
	}
	if text, isErr := call(t, cs, "screen_close", map[string]any{"handle": h}); isErr || !strings.Contains(text, "closed") {
		t.Fatalf("%v %s", isErr, text)
	}
	if text, isErr := call(t, cs, "screen_screenshot", map[string]any{"handle": h}); !isErr || !strings.Contains(text, "ended") {
		t.Fatalf("%v %s", isErr, text)
	}
	if text, isErr := call(t, cs, "screen_close", map[string]any{"handle": h}); isErr {
		t.Fatalf("closing twice: %s", text)
	}
}

func TestScreenRefusalsNameTheField(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	h := openDesktop(t, r, cs)
	vm, isErr := call(t, cs, "screen_open", map[string]any{"environment": "shop", "machine": "web", "kind": "console"})
	// The fake's "web" is a container: a console is unavailable, said so.
	if !isErr || !strings.Contains(vm, "can't be opened") {
		t.Fatalf("%v %s", isErr, vm)
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"screen_open", map[string]any{"environment": "shop", "machine": "web", "kind": "vnc"}, "kind"},
		{"screen_open", map[string]any{"environment": "shop", "machine": "web", "kind": "console", "width": 800}, "width and height are for a desktop"},
		{"screen_open", map[string]any{"environment": "shop", "machine": "web", "kind": "desktop", "width": 10}, "width must be 320 to 8192"},
		{"screen_open", map[string]any{"environment": "other", "machine": "web", "kind": "desktop"}, "may not use environment"},
		{"screen_input", map[string]any{"handle": h, "actions": []map[string]any{{"action": "click", "x": 99999, "y": 1}}}, "actions[0].x"},
		{"screen_input", map[string]any{"handle": h, "actions": []map[string]any{{"action": "keys", "keys": []string{"hyper-q"}}}}, "actions[0].keys"},
		{"screen_input", map[string]any{"handle": h, "screenshot": "shot_77", "actions": []map[string]any{{"action": "move", "x": 1, "y": 1}}}, "shot_77"},
		{"screen_input", map[string]any{"handle": h, "actions": []map[string]any{}}, "at least one"},
		{"screen_screenshot", map[string]any{"handle": h, "max_size": 3}, "max_size"},
		{"screen_screenshot", map[string]any{"handle": h, "window": 1, "region": map[string]any{"x": 0, "y": 0, "width": 5, "height": 5}}, "window or region"},
		{"screen_screenshot", map[string]any{"handle": "scr_0000000000000000"}, "no screen with that handle"},
		{"screen_windows", map[string]any{"handle": "nope"}, "no screen with that handle"},
		{"screen_screenshot", map[string]any{"handle": h, "window": 999}, "no such window"},
	} {
		text, isErr := call(t, cs, tc.tool, tc.args)
		if !isErr || !strings.Contains(text, tc.want) {
			t.Errorf("%s %v: %v %q (want %q)", tc.tool, tc.args, isErr, text, tc.want)
		}
	}
	// Nothing was typed by the refused call.
	if text, _ := call(t, cs, "screen_input", map[string]any{"handle": h, "actions": []map[string]any{{"action": "type", "text": "ok"}, {"action": "click", "x": -4, "y": 1}}}); !strings.Contains(text, "Nothing was done") {
		t.Fatalf("%s", text)
	}
}

func TestAVMConsoleHasNoWindowsAndTypesOnlyWhatHasKeys(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	if _, err := r.eng.Fake.PutEnvironment(context.Background(), "vms", vmSpec()); err != nil {
		t.Fatal(err)
	}
	r.up(t, "vms", "vm")
	rs := r.connect(r.screenToken("*"), "")
	_ = cs
	text, isErr := call(t, rs, "screen_open", map[string]any{"environment": "vms", "machine": "vm", "kind": "console"})
	if isErr {
		t.Fatal(text)
	}
	h := field(text, "handle")
	if w, isErr := call(t, rs, "screen_windows", map[string]any{"handle": h}); !isErr || !strings.Contains(w, "no windows") {
		t.Fatalf("%v %s", isErr, w)
	}
	if w, isErr := call(t, rs, "screen_screenshot", map[string]any{"handle": h, "window": 3}); !isErr || !strings.Contains(w, "no windows") {
		t.Fatalf("%v %s", isErr, w)
	}
	text, isErr = call(t, rs, "screen_input", map[string]any{"handle": h, "actions": []map[string]any{{"action": "type", "text": "caf\u00e9"}}})
	if !isErr || !strings.Contains(text, "U+00E9") || !strings.Contains(text, "no text input") || !strings.Contains(text, "actions[0].text") {
		t.Fatalf("%v %s", isErr, text)
	}
	if text, isErr, pngs := callFull(t, rs, "screen_screenshot", map[string]any{"handle": h}); isErr || len(pngs) != 1 || !strings.Contains(text, "1024x768") {
		t.Fatalf("%v %s", isErr, text)
	}
	if text, isErr := call(t, rs, "screen_input", map[string]any{"handle": h, "actions": []map[string]any{{"action": "type", "text": "ls -l\n"}, {"action": "keys", "keys": []string{"ctrl-alt-f2"}}}}); isErr || !strings.Contains(text, "done: 2 of 2") {
		t.Fatalf("%v %s", isErr, text)
	}
}

func TestRevokingATokenEndsItsScreens(t *testing.T) {
	r := newRig(t)
	tok, err := r.tokens.Create(apiScreenToken("shop"))
	if err != nil {
		t.Fatal(err)
	}
	cs := r.connect(tok.Token, "")
	h := openDesktop(t, r, cs)
	if _, err := r.tokens.Revoke(tok.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		l := r.scr.ListAll()
		if len(l) == 1 && l[0].ID == h && l[0].State == "ended" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%+v", l)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAuditOfScreenCallsHasNeitherTextNorPictures(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	h := openDesktop(t, r, cs)
	call(t, cs, "screen_input", map[string]any{"handle": h, "actions": []map[string]any{{"action": "type", "text": "hunter2-secret-password"}}})
	call(t, cs, "screen_screenshot", map[string]any{"handle": h})
	log := r.log.String()
	for _, want := range []string{"tool=screen_open", "tool=screen_input", "tool=screen_screenshot", "handle=" + h, "machine=shop/web", "in_bytes=", "out_bytes=", "result=ok"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "hunter2") || strings.Contains(log, "iVBOR") {
		t.Fatalf("typed text or a picture is in the log:\n%s", log)
	}
}

func vmSpec() api.EnvironmentSpec {
	vm := api.NewMachineSpec("vm", "images:debian/13/cloud")
	vm.Type = api.MachineVM
	return api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1000, GID: 1000}, Machines: []api.MachineSpec{vm}}
}

func (r *rig) up(t *testing.T, env, machine string) {
	t.Helper()
	op, err := r.eng.Fake.Up(context.Background(), env, api.ProvisioningRequest{Machines: []api.Name{api.Name(machine)}, Provision: "never"})
	if err != nil {
		t.Fatal(err)
	}
	waitOp(t, r.ops, op.ID)
}

func apiScreenToken(envs ...string) api.MCPTokenRequest {
	return api.MCPTokenRequest{Name: "s", Environments: envs, Allow: []api.MCPAllow{api.AllowTerminal, api.AllowScreen}}
}

func TestWindowResizeSaysWhatTheProgramReallyDid(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	h := openDesktop(t, r, cs)
	fake := r.eng.Fake
	plain, err := fake.OpenDesktopWindow("shop", "web", "Editor", "org.example.Editor", 400, 300, 0x3366cc)
	if err != nil {
		t.Fatal(err)
	}
	// A terminal: whole cells of 10 by 20 pixels.
	snap := func(w, h int) (int, int) { return w / 10 * 10, h / 20 * 20 }
	term, err := fake.OpenDesktopWindowWith("shop", "web", "term", "foot", 400, 300, 0x202020, screentest.WindowOptions{Snap: snap})
	if err != nil {
		t.Fatal(err)
	}
	dialog, err := fake.OpenDesktopWindowWith("shop", "web", "Sure?", "org.example.Dialog", 200, 100, 0xcccccc, screentest.WindowOptions{MinW: 200, MinH: 100, MaxW: 200, MaxH: 100})
	if err != nil {
		t.Fatal(err)
	}
	size := func(id uint32) (int, int) {
		ws, err := fake.DesktopWindows(context.Background(), "shop", "web")
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range ws.Windows {
			if w.ID == id {
				return w.Width, w.Height
			}
		}
		t.Fatalf("no window %d", id)
		return 0, 0
	}
	w0, h0 := size(plain)

	// As asked.
	text, isErr := call(t, cs, "screen_window_arrange", map[string]any{"handle": h, "window": plain, "width": 500, "height": 350})
	if isErr || !strings.Contains(text, "as asked: yes") || !strings.Contains(text, "width=500 height=350") || !strings.Contains(text, "was: ") || !strings.Contains(text, "frame:") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	if w, h := size(plain); w != 500 || h != 350 {
		t.Fatalf("the window is %dx%d", w, h)
	}
	_, _ = w0, h0

	// Adjusted: says so, with the real size.
	text, isErr = call(t, cs, "screen_window_arrange", map[string]any{"handle": h, "window": term, "width": 457, "height": 333})
	if isErr || !strings.Contains(text, "as asked: NO") || !strings.Contains(text, "asked 457x333, the window has 450x320") || !strings.Contains(text, "width is 450, not the 457") || !strings.Contains(text, "height is 320, not the 333") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	// Only the width: the height stays.
	text, _ = call(t, cs, "screen_window_arrange", map[string]any{"handle": h, "window": plain, "width": 640})
	if !strings.Contains(text, "width=640 height=350") {
		t.Fatalf("%s", text)
	}
	// Position, maximize and restore.
	if text, isErr = call(t, cs, "screen_window_arrange", map[string]any{"handle": h, "window": plain, "x": 30, "y": 40}); isErr || !strings.Contains(text, "x=30 y=40") || !strings.Contains(text, "as asked: yes") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	if text, isErr = call(t, cs, "screen_window_arrange", map[string]any{"handle": h, "window": plain, "maximize": true}); isErr || !strings.Contains(text, "maximized") || !strings.Contains(text, "as asked: yes") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	if text, isErr = call(t, cs, "screen_window_arrange", map[string]any{"handle": h, "window": plain, "restore": true}); isErr || strings.Contains(text, "now: x=0 y=0 width=1280") {
		t.Fatalf("%v\n%s", isErr, text)
	}

	// Refusals, by name, and nothing changes.
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"window": dialog, "width": 300}, "fixed size"},
		{map[string]any{"window": 999, "width": 300}, "no window 999"},
		{map[string]any{"window": plain}, "nothing to do"},
		{map[string]any{"window": plain, "maximize": true, "width": 100}, "maximize cannot be combined with width or height"},
		{map[string]any{"window": plain, "width": 0}, "width must be"},
		{map[string]any{"window": plain, "maximize": true, "restore": true}, "maximize and restore"},
		{map[string]any{"window": 0, "width": 100}, "window: give a window id"},
	} {
		tc.args["handle"] = h
		text, isErr := call(t, cs, "screen_window_arrange", tc.args)
		if !isErr || !strings.Contains(text, tc.want) {
			t.Errorf("%v: %v %q (want %q)", tc.args, isErr, text, tc.want)
		}
	}
	// A fixed window can still be moved, as the refusal says.
	if text, isErr := call(t, cs, "screen_window_arrange", map[string]any{"handle": h, "window": dialog, "x": 50, "y": 60}); isErr || !strings.Contains(text, "x=50 y=60") {
		t.Errorf("moving a fixed dialog: %v\n%s", isErr, text)
	}
	if w, h := size(dialog); w != 200 || h != 100 {
		t.Errorf("the fixed dialog changed to %dx%d", w, h)
	}
}

func TestWindowResizeIsForADesktopOfTheCaller(t *testing.T) {
	r := newRig(t)
	if _, err := r.eng.Fake.PutEnvironment(context.Background(), "vms", vmSpec()); err != nil {
		t.Fatal(err)
	}
	r.up(t, "vms", "vm")
	cs := r.connect(r.screenToken("*"), "")
	text, _ := call(t, cs, "screen_open", map[string]any{"environment": "vms", "machine": "vm", "kind": "console"})
	h := field(text, "handle")
	if text, isErr := call(t, cs, "screen_window_arrange", map[string]any{"handle": h, "window": 1, "width": 300}); !isErr || !strings.Contains(text, "no windows") || !strings.Contains(text, "title bar") || strings.Contains(text, "our desktop") {
		t.Fatalf("a console: %v %s", isErr, text)
	}
	// Somebody else's handle is an unknown handle, and the screen of a token
	// that may not use screens is refused.
	other := r.connect(r.screenToken("shop"), "")
	if text, isErr := call(t, other, "screen_window_arrange", map[string]any{"handle": h, "window": 1, "width": 300}); !isErr || !strings.Contains(text, "no screen with that handle") {
		t.Fatalf("%v %s", isErr, text)
	}
	term := r.connect(r.token("shop"), "")
	if text, isErr := call(t, term, "screen_window_arrange", map[string]any{"handle": h, "window": 1, "width": 300}); !isErr || !strings.Contains(text, "may not use screen") {
		t.Fatalf("%v %s", isErr, text)
	}
}

// A window's picture with a scrollbar drawn in it, as a toolkit would.
func windowWithScrollbar(t *testing.T, w, h int) []byte { return windowWithScrollbarAt(t, w, h, 20) }

// windowWithScrollbarAt draws the lines of text from y=top: another top is
// the same window scrolled.
func windowWithScrollbarAt(t *testing.T, w, h, top int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fill := func(r image.Rectangle, c color.RGBA) { draw.Draw(img, r, &image.Uniform{c}, image.Point{}, draw.Src) }
	fill(img.Bounds(), color.RGBA{250, 250, 250, 255})
	for y := top; y < h-10; y += 16 { // lines of text
		for x := 10; x < w-40; x += 7 {
			fill(image.Rect(x, y, x+2, y+9), color.RGBA{50, 50, 50, 255})
		}
	}
	fill(image.Rect(w-14, 0, w, h), color.RGBA{232, 232, 232, 255})
	fill(image.Rect(w-12, 60, w-2, 160), color.RGBA{150, 150, 150, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestScrollbarsOfAWindowAreFoundInScreenCoordinates(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	h := openDesktop(t, r, cs)
	win, err := r.eng.Fake.OpenDesktopWindow("shop", "web", "Editor", "x.Editor", 400, 300, 0x3366cc)
	if err != nil {
		t.Fatal(err)
	}
	r.eng.mu.Lock()
	r.eng.windowPic, r.eng.windowPicW, r.eng.windowPicH, r.eng.windowPicPos = windowWithScrollbar(t, 400, 300), 400, 300, [2]int{100, 50}
	r.eng.mu.Unlock()

	text, isErr := call(t, cs, "screen_scrollbars", map[string]any{"handle": h, "window": win})
	if isErr {
		t.Fatal(text)
	}
	// The thumb is at x=386..396 and y=60..160 of the window, which is at
	// x=100 y=50 of the screen.
	for _, want := range []string{"1. vertical", "(likely)", "thumb: x=488 y=110 width=10 height=100", "track: x=486", "analysis of the picture", "position: 0.", "visible: 3", "searched: window"} {
		if !strings.Contains(text, want) {
			t.Errorf("the reply lacks %q:\n%s", want, text)
		}
	}
	// Reveal moves the pointer and says so, and the wheel is turned back.
	text, isErr = call(t, cs, "screen_scrollbars", map[string]any{"handle": h, "window": win, "reveal": true})
	if isErr || !strings.Contains(text, "reveal: the pointer was moved to") || !strings.Contains(text, "1. vertical") {
		t.Fatalf("%v\n%s", isErr, text)
	}

	// A picture with nothing in it: none found, and it says that hidden
	// scrollbars are possible.
	blank := image.NewRGBA(image.Rect(0, 0, 400, 300))
	draw.Draw(blank, blank.Bounds(), &image.Uniform{color.RGBA{255, 255, 255, 255}}, image.Point{}, draw.Src)
	var b bytes.Buffer
	_ = png.Encode(&b, blank)
	r.eng.mu.Lock()
	r.eng.windowPic = b.Bytes()
	r.eng.mu.Unlock()
	text, _ = call(t, cs, "screen_scrollbars", map[string]any{"handle": h, "window": win})
	if !strings.Contains(text, "none found") || !strings.Contains(text, "reveal: true") {
		t.Fatalf("%s", text)
	}

	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"window": win, "region": map[string]any{"x": 0, "y": 0, "width": 5, "height": 5}}, "window or region"},
		{map[string]any{"window": 999}, "no such window"},
		{map[string]any{"region": map[string]any{"x": 0, "y": 0, "width": 0, "height": 5}}, "region needs"},
	} {
		tc.args["handle"] = h
		text, isErr := call(t, cs, "screen_scrollbars", tc.args)
		if !isErr || !strings.Contains(text, tc.want) {
			t.Errorf("%v: %v %q", tc.args, isErr, text)
		}
	}
	// A window capture shown to the model is not part of the reply: no picture.
	if _, _, pngs := callFull(t, cs, "screen_scrollbars", map[string]any{"handle": h, "window": win}); len(pngs) != 0 {
		t.Error("scrollbars returned a picture")
	}
}

func TestWindowResizeSaysWhyItWasRefusedOrNotAnswered(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	h := openDesktop(t, r, cs)
	win, err := r.eng.Fake.OpenDesktopWindow("shop", "web", "Editor", "x.Editor", 400, 300, 0x3366cc)
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"handle": h, "window": win, "width": 500}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{engine.ErrWindowBusy, "A person is moving or resizing window"},
		{engine.ErrWindowFixed, "fixed size"},
		{engine.ConflictCode(api.CodeScreenUnavailable, "No desktop is running on the machine: open it first."), "can't be opened now"},
		{engine.NotFound("no such window: it may have been closed"), "no such window"},
	} {
		r.eng.mu.Lock()
		r.eng.arrangeErr = tc.err
		r.eng.mu.Unlock()
		text, isErr := call(t, cs, "screen_window_arrange", args)
		if !isErr || !strings.Contains(text, tc.want) {
			t.Errorf("%v: %v %q (want %q)", tc.err, isErr, text, tc.want)
		}
	}
	r.eng.mu.Lock()
	r.eng.arrangeErr, r.eng.arrangePending = nil, true
	r.eng.mu.Unlock()
	text, isErr := call(t, cs, "screen_window_arrange", args)
	if isErr || !strings.Contains(text, "had NOT drawn at the new size") || !strings.Contains(text, "as asked: NO") || !strings.Contains(text, "width=400") {
		t.Fatalf("%v\n%s", isErr, text)
	}
}

// scrollRig is a desktop with a window that has a scrollbar, and counters for
// how often the wheel was turned (the session's runs of actions).
func scrollRig(t *testing.T) (r *rig, cs *mcp.ClientSession, handle string, win uint32, sess func() *mcpscreen.Session) {
	t.Helper()
	r = newRig(t)
	cs = r.connect(r.screenToken("shop"), "")
	handle = openDesktop(t, r, cs)
	var err error
	win, err = r.eng.Fake.OpenDesktopWindow("shop", "web", "Editor", "x.Editor", 400, 300, 0x3366cc)
	if err != nil {
		t.Fatal(err)
	}
	r.eng.mu.Lock()
	r.eng.windowPic, r.eng.windowPicW, r.eng.windowPicH, r.eng.windowPicPos = windowWithScrollbar(t, 400, 300), 400, 300, [2]int{100, 50}
	r.eng.mu.Unlock()
	sess = func() *mcpscreen.Session {
		for _, i := range r.scr.ListAll() {
			if s, err := r.scr.GetAny(i.ID); err == nil {
				return s
			}
		}
		t.Fatal("no screen session")
		return nil
	}
	return
}

func TestRevealTurnsTheWheelBackOnlyIfTheContentMoved(t *testing.T) {
	top := windowWithScrollbarAt(t, 400, 300, 20)
	scrolled := windowWithScrollbarAt(t, 400, 300, 28)

	// The step down moved the content: the wheel is turned back (two runs).
	r, cs, h, win, sess := scrollRig(t)
	r.eng.capHook = func(_ context.Context, n int) ([]byte, error) {
		if n == 1 {
			return top, nil
		}
		return scrolled, nil
	}
	before := sess().Runs()
	text, isErr := call(t, cs, "screen_scrollbars", map[string]any{"handle": h, "window": win, "reveal": true})
	if isErr || !strings.Contains(text, "turned back up one step") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	if n := sess().Runs() - before; n != 2 {
		t.Errorf("%d runs of actions, want the step down and the step back", n)
	}

	// The content was at its end: nothing moved (a thumb that shows is not
	// content), and turning the wheel up would have scrolled it away.
	r, cs, h, win, sess = scrollRig(t)
	r.eng.capHook = func(_ context.Context, n int) ([]byte, error) { return top, nil }
	before = sess().Runs()
	text, isErr = call(t, cs, "screen_scrollbars", map[string]any{"handle": h, "window": win, "reveal": true})
	if isErr || !strings.Contains(text, "did not move") || !strings.Contains(text, "was not turned back") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	if n := sess().Runs() - before; n != 1 {
		t.Errorf("%d runs of actions at the end of the content, want only the step down", n)
	}
}

func TestRevealTurnsTheWheelBackWhenTheCallIsCancelled(t *testing.T) {
	top := windowWithScrollbarAt(t, 400, 300, 20)
	scrolled := windowWithScrollbarAt(t, 400, 300, 28)
	r, cs, h, win, sess := scrollRig(t)
	inSecond := make(chan struct{})
	r.eng.capHook = func(ctx context.Context, n int) ([]byte, error) {
		switch n {
		case 1:
			return top, nil
		case 2:
			// The picture after the step: the client gives up while it is taken.
			close(inSecond)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return scrolled, nil
	}
	before := sess().Runs()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: "screen_scrollbars", Arguments: map[string]any{"handle": h, "window": win, "reveal": true}})
	}()
	<-inSecond
	cancel()
	<-done
	deadline := time.Now().Add(10 * time.Second)
	for sess().Runs()-before < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := sess().Runs() - before; n != 2 {
		t.Fatalf("%d runs of actions after a cancelled call: the content is left scrolled", n)
	}
}

// The model's word that the user agreed is not enough: a person who is
// working on the screen cannot be taken it from, and the reply says so.
func TestTakeOverFromAPersonWhoIsWorkingIsRefused(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	r.people.set(true, false)
	text, isErr := call(t, cs, "screen_open", map[string]any{"environment": "shop", "machine": "web", "kind": "desktop"})
	if !isErr || !strings.Contains(text, "take_over: true") {
		t.Fatalf("an idle person's screen is refused without take_over, with the way to ask: %v %s", isErr, text)
	}
	r.people.set(true, true)
	text, isErr = call(t, cs, "screen_open", map[string]any{"environment": "shop", "machine": "web", "kind": "desktop", "take_over": true})
	if !isErr || !strings.Contains(text, "right now") || !strings.Contains(text, "whatever the user has said") || strings.Contains(text, "call screen_open again with take_over") {
		t.Fatalf("%v %s", isErr, text)
	}
	if len(r.people.released) != 0 {
		t.Fatal("the person lost the screen")
	}
	r.people.set(true, false)
	if text, isErr = call(t, cs, "screen_open", map[string]any{"environment": "shop", "machine": "web", "kind": "desktop", "take_over": true}); isErr {
		t.Fatalf("a person who stopped working is taken from: %s", text)
	}
}

// A machine whose agent can't move a window says why, in words that name what to do instead.
func TestWindowArrangeRefusalsOfAMachineThatCannotSay(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	h := openDesktop(t, r, cs)
	win, err := r.eng.Fake.OpenDesktopWindow("shop", "web", "Editor", "org.example.Editor", 400, 300, 0x3366cc)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{engine.ErrWindowElevated, "more rights"},
		{engine.ErrArrangeUnsupported, "cannot move or resize windows yet"},
	} {
		r.eng.Fake.ArrangeAnswers("shop", "web", tc.err)
		text, isErr := call(t, cs, "screen_window_arrange", map[string]any{"handle": h, "window": win, "x": 10, "y": 10})
		if !isErr || !strings.Contains(text, tc.want) || !strings.Contains(text, "title bar") || !strings.Contains(text, "Nothing was changed") {
			t.Errorf("%v: %v %q", tc.err, isErr, text)
		}
	}
}
