package provision_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/mcpscreen"
	"github.com/moriyoshi/wei/internal/rest/provision"
	scrclient "github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/screensession"
)

const screenBase = "/environments/shop/machines/vm"

// screenEnv has a running VM ("vm") and container ("web").
func screenEnv(t *testing.T, kind provision.ListenerKind, mut ...func(*provision.Deps)) *env {
	t.Helper()
	e := newEnv(t, kind, mut...)
	body := specBody()
	ms := body["machines"].([]any)
	ms[1].(map[string]any)["name"] = "vm"
	ms[1].(map[string]any)["type"] = "vm"
	if r := e.do("PUT", "/environments/shop", body); r.status != 200 {
		t.Fatalf("PUT: %d %s", r.status, r.raw)
	}
	e.waitOp(e.do("POST", "/environments/shop/:up", `{"provision":"never"}`))
	return e
}

func linkMessage(typ uint8) []byte {
	return spice.LinkMess{ChannelType: typ}.Encode()
}

// dialChannel opens a channel and, if link is not nil, sends it and waits for
// the server's reply.
func dialChannel(t *testing.T, e *env, s map[string]any, query string, hdr http.Header) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return websocket.Dial(ctx, wsURL(e, screenBase+"/screens/"+s["id"].(string)+"/channel"+query), &websocket.DialOptions{HTTPHeader: hdr})
}

func TestScreensListAndOpen(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	r := e.do("GET", screenBase+"/screens", nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	list := r.meta()["screens"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["kind"] != "console" || list[0].(map[string]any)["available"] != true {
		t.Fatalf("%v", list)
	}
	web := e.do("GET", "/environments/shop/machines/web/screens", nil).meta()["screens"].([]any)
	if c := web[0].(map[string]any); c["available"] != false || !strings.Contains(c["reason"].(string), "container") {
		t.Fatalf("a container's console: %v", c)
	}

	r = e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"})
	if r.status != 201 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	s := r.meta()
	if len(s["id"].(string)) != 32 || s["ticket"] == "" || s["kind"] != "console" || s["expires_at"] == nil {
		t.Fatalf("%v", s)
	}
	if r.header.Get("Cache-Control") != "no-store" {
		t.Errorf("a response with a ticket must not be cached: %q", r.header.Get("Cache-Control"))
	}

	// The console is in use: a distinct, machine-readable 409.
	r2 := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"})
	if r2.status != 409 || r2.body["metadata"].(map[string]any)["code"] != "screen_in_use" {
		t.Fatalf("%d %s", r2.status, r2.raw)
	}
	r3 := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console", "take_over": true})
	if r3.status != 201 {
		t.Fatalf("take over: %d %s", r3.status, r3.raw)
	}
	// The taken-over session ends.
	eventually(t, "the old session to end", func() bool {
		_, resp, _ := dialChannel(t, e, s, "", nil)
		return resp != nil && resp.StatusCode == 404
	})

	// A container has no console.
	r = e.do("POST", "/environments/shop/machines/web/screens", map[string]any{"kind": "console"})
	if r.status != 409 || r.body["metadata"].(map[string]any)["code"] != "screen_unavailable" || !strings.Contains(r.body["error"].(string), "container") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestScreensOpenValidation(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	for name, c := range map[string]struct {
		body    any
		status  int
		pointer string
	}{
		"no body":           {nil, 400, ""},
		"no kind":           {map[string]any{}, 400, "/kind"},
		"bad kind":          {map[string]any{"kind": "serial"}, 400, "/kind"},
		"keymap on console": {map[string]any{"kind": "console", "keymap": "us"}, 400, "/keymap"},
		"width alone":       {map[string]any{"kind": "desktop", "width": 800}, 400, "/height"},
		"bad keymap":        {map[string]any{"kind": "desktop", "keymap": "de(nodeadkey)"}, 400, "/keymap"},
		"unknown field":     {map[string]any{"kind": "console", "sound": true}, 400, ""},
	} {
		r := e.do("POST", screenBase+"/screens", c.body)
		if r.status != c.status {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
			continue
		}
		if c.pointer != "" {
			found := false
			for _, f := range r.fields() {
				found = found || f["pointer"] == c.pointer
			}
			if !found {
				t.Errorf("%s: no error on %s: %s", name, c.pointer, r.raw)
			}
		}
	}
	if r := e.do("POST", "/environments/shop/machines/nope/screens", map[string]any{"kind": "console"}); r.status != 404 {
		t.Errorf("unknown machine: %d", r.status)
	}
	if r := e.do("GET", "/environments/shop/machines/nope/screens", nil); r.status != 404 {
		t.Errorf("unknown machine list: %d", r.status)
	}
}

func TestScreenChannelsShareOneTicket(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	s := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}).meta()
	hs := &spiceHandshake{}
	var conns []*websocket.Conn
	for _, typ := range []uint8{spice.ChannelMain, spice.ChannelDisplay, spice.ChannelInputs, spice.ChannelCursor} {
		c, _, err := dialChannel(t, e, s, "", nil)
		if err != nil {
			t.Fatalf("channel %d: %v", typ, err)
		}
		conns = append(conns, c)
		hs.link(t, c, typ)
	}
	for _, c := range conns {
		c.CloseNow()
	}
	if r := e.do("DELETE", screenBase+"/screens/"+s["id"].(string), nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", screenBase+"/screens/"+s["id"].(string), nil); r.status != 404 {
		t.Fatalf("a second delete: %d", r.status)
	}
	eventually(t, "the fake to close its screen", func() bool { return e.fake.OpenScreens() == 0 })
}

type spiceHandshake struct{}

// link sends a link message and expects the server's link reply to start with
// the SPICE magic.
func (spiceHandshake) link(t *testing.T, c *websocket.Conn, typ uint8) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageBinary, linkMessage(typ)); err != nil {
		t.Fatal(err)
	}
	var got []byte
	for len(got) < 16 {
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("reading the link reply (%x so far): %v", got, err)
		}
		got = append(got, b...)
	}
	if !bytes.HasPrefix(got, []byte("REDQ")) {
		t.Fatalf("link reply: %x", got[:16])
	}
}

func TestScreenChannelRefusals(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	s := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}).meta()
	id := s["id"].(string)
	// The daemon's own client of the console (its main channel) is there from the start: what is counted is what a viewer adds.
	before := e.fake.ScreenChannels()

	for _, p := range []string{"/screens/" + strings.Repeat("0", 32) + "/channel", "/screens/nope/channel"} {
		_, resp, err := websocket.Dial(context.Background(), wsURL(e, screenBase+p), nil)
		if err == nil || resp == nil || resp.StatusCode != 404 {
			t.Errorf("%s: %v %v", p, resp, err)
		}
	}
	// The same id through another machine is not found.
	_, resp, err := websocket.Dial(context.Background(), wsURL(e, "/environments/shop/machines/web/screens/"+id+"/channel"), nil)
	if err == nil || resp.StatusCode != 404 {
		t.Errorf("another machine: %v %v", resp, err)
	}

	// A channel type that is not allowed (the microphone: record) is refused with the reason, before
	// the machine sees a byte.
	c, _, err := dialChannel(t, e, s, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = c.Write(ctx, websocket.MessageBinary, linkMessage(spice.ChannelRecord))
	_, _, err = c.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusPolicyViolation || !strings.Contains(err.Error(), "channel type not allowed") {
		t.Fatalf("%v", err)
	}
	if e.fake.ScreenChannels() != before {
		t.Fatalf("the refused channel reached the machine")
	}

	// Nine channels: the ninth is a plain 409.
	var open []*websocket.Conn
	for i := 0; i < api.ScreenMaxChannels; i++ {
		c, _, err := dialChannel(t, e, s, "", nil)
		if err != nil {
			t.Fatalf("channel %d: %v", i, err)
		}
		open = append(open, c)
	}
	_, resp, err = dialChannel(t, e, s, "", nil)
	if err == nil || resp == nil || resp.StatusCode != 409 {
		t.Fatalf("the ninth channel: %v %v", resp, err)
	}
	for _, c := range open {
		c.CloseNow()
	}
}

func TestScreenTextMessageRefused(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	s := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}).meta()
	c, _, err := dialChannel(t, e, s, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = c.Write(ctx, websocket.MessageText, []byte(`{"hello":1}`))
	_, _, err = c.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusUnsupportedData {
		t.Fatalf("%v", err)
	}
}

func TestScreenWebListenerNeedsOriginAndTicket(t *testing.T) {
	e := screenEnv(t, provision.Web)
	hdr := http.Header{"Authorization": {"Bearer session-1"}}
	r := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}, "Authorization", "Bearer session-1")
	if r.status != 201 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	s := r.meta()
	ticket := s["ticket"].(string)
	origin := http.Header{"Origin": {e.srv.URL}}

	for name, c := range map[string]struct {
		query string
		hdr   http.Header
		want  int
	}{
		"no origin":    {"?ticket=" + ticket, nil, 403},
		"no ticket":    {"", origin, 401},
		"wrong ticket": {"?ticket=" + ticket + "x", origin, 401},
		"empty ticket": {"?ticket=", origin, 401},
	} {
		_, resp, err := dialChannel(t, e, s, c.query, c.hdr)
		if err == nil || resp == nil || resp.StatusCode != c.want {
			t.Errorf("%s: %v %v", name, resp, err)
		}
	}
	_ = hdr
	// The right ticket, as often as needed.
	for i := 0; i < 3; i++ {
		c, _, err := dialChannel(t, e, s, "?ticket="+ticket, origin)
		if err != nil {
			t.Fatalf("use %d: %v", i, err)
		}
		spiceHandshake{}.link(t, c, spice.ChannelMain)
		c.CloseNow()
	}
}

// A logout ends the screens that login opened, and no others.
func TestScreenEndsWithItsLogin(t *testing.T) {
	e := screenEnv(t, provision.Web)
	a := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}, "Authorization", "Bearer session-1").meta()
	b := e.do("POST", "/environments/shop/machines/vm/screens", map[string]any{"kind": "console", "take_over": true}, "Authorization", "Bearer session-2")
	if b.status != 201 {
		t.Fatalf("%d %s", b.status, b.raw)
	}
	// The second one took the console over, so the first has already ended.
	eventually(t, "the taken-over session to end", func() bool {
		_, resp, _ := dialChannel(t, e, a, "?ticket="+a["ticket"].(string), http.Header{"Origin": {e.srv.URL}})
		return resp != nil && resp.StatusCode == 404
	})
	// Another login can't close it.
	id := b.meta()["id"].(string)
	if r := e.do("DELETE", screenBase+"/screens/"+id, nil, "Authorization", "Bearer session-1"); r.status != 404 {
		t.Fatalf("another login deleted it: %d", r.status)
	}
	if e.fake.OpenScreens() != 1 {
		t.Fatalf("%d open", e.fake.OpenScreens())
	}
	// Logging out ends it.
	if r := e.do("DELETE", "/sessions/current", nil, "Authorization", "Bearer session-2"); r.status >= 300 {
		t.Fatalf("logout: %d %s", r.status, r.raw)
	}
	eventually(t, "the logged-out login's screen to close", func() bool { return e.fake.OpenScreens() == 0 })
}

func TestScreenEndsWhenTheMachineStops(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); e.screens.Watch(contextUntil(stop), e.fake) }()
	defer func() { close(stop); wg.Wait() }()

	s := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}).meta()
	c, _, err := dialChannel(t, e, s, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	spiceHandshake{}.link(t, c, spice.ChannelMain)
	e.waitOp(e.do("POST", "/environments/shop/:halt", `{"machines":["vm"]}`))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var err2 error
	for err2 == nil {
		_, _, err2 = c.Read(ctx)
	}
	if websocket.CloseStatus(err2) != websocket.StatusGoingAway {
		t.Fatalf("%v", err2)
	}
	eventually(t, "the screen to close", func() bool { return e.fake.OpenScreens() == 0 })
}

func contextUntil(stop <-chan struct{}) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-stop; cancel() }()
	return ctx
}

// Neither a ticket nor a password reaches the log, whatever the request.
func TestScreenSecretsNeverLogged(t *testing.T) {
	var buf lockedBuffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e := screenEnv(t, provision.Web, func(d *provision.Deps) { d.Log = log })
	r := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}, "Authorization", "Bearer session-1")
	s := r.meta()
	ticket := s["ticket"].(string)
	// Right, wrong and missing-Origin uses.
	for _, q := range []string{"?ticket=" + ticket, "?ticket=" + ticket + "z"} {
		for _, hdr := range []http.Header{{"Origin": {"http://x"}}, nil} {
			if c, _, err := dialChannel(t, e, s, q, hdr); err == nil {
				c.CloseNow()
			}
		}
	}
	e.do("DELETE", screenBase+"/screens/"+s["id"].(string), nil, "Authorization", "Bearer session-1")
	out := buf.String()
	for _, secret := range []string{ticket, "session-1"} {
		if strings.Contains(out, secret) {
			t.Fatalf("the log contains %q:\n%s", secret, out)
		}
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func TestDesktopEndpoints(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	if r := e.do("GET", "/environments/shop/machines/web/desktop/apps", nil); r.status != 200 || len(r.meta()["apps"].([]any)) == 0 {
		// the fake serves a fixed list even before the desktop runs
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// A launch needs a running desktop.
	if r := e.do("POST", "/environments/shop/machines/web/desktop/:launch", map[string]any{"app": "foot"}); r.status != 409 {
		t.Fatalf("launch without a desktop: %d %s", r.status, r.raw)
	}
	s := e.do("POST", "/environments/shop/machines/web/screens", map[string]any{"kind": "desktop", "width": 800, "height": 600})
	if s.status != 201 {
		t.Fatalf("%d %s", s.status, s.raw)
	}
	for name, body := range map[string]any{
		"both":    map[string]any{"app": "foot", "command": []string{"x"}},
		"neither": map[string]any{},
		"unknown": map[string]any{"app": "nope"},
	} {
		if r := e.do("POST", "/environments/shop/machines/web/desktop/:launch", body); r.status != 400 && r.status != 404 {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
	}
	if r := e.do("POST", "/environments/shop/machines/web/desktop/:launch", map[string]any{"app": "foot"}); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if got := e.fake.LaunchedApps("shop", "web"); len(got) != 1 {
		t.Fatalf("%v", got)
	}
	if r := e.do("POST", "/environments/shop/machines/web/desktop/:stop", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// Stopping the desktop ends its screens.
	id := s.meta()["id"].(string)
	if r := e.do("DELETE", "/environments/shop/machines/web/screens/"+id, nil); r.status != 404 {
		t.Fatalf("the desktop's session outlived it: %d", r.status)
	}
	_ = io.Discard
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 2000 {
		if f() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

var _ = screensession.ErrEnded

// slowOpen makes the engine's OpenScreen wait, so a test can end the login
// while a screen is being opened.
type slowOpen struct {
	engine.Engine
	once    *sync.Once
	entered chan struct{}
	release chan struct{}
}

func (s slowOpen) OpenScreen(ctx context.Context, env, machine string, req api.ScreenRequest) (engine.Screen, error) {
	scr, err := s.Engine.OpenScreen(ctx, env, machine, req)
	s.once.Do(func() { close(s.entered) })
	<-s.release
	return scr, err
}

// A logout that arrives while POST /screens is still opening the screen must
// not leave the session alive: CloseOwner ran before the session existed.
func TestScreenOpenedDuringLogoutDoesNotSurvive(t *testing.T) {
	so := slowOpen{once: new(sync.Once), entered: make(chan struct{}), release: make(chan struct{})}
	e := screenEnv(t, provision.Web, func(d *provision.Deps) { so.Engine = d.Engine; d.Engine = so })
	done := make(chan reply, 1)
	go func() {
		done <- e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}, "Authorization", "Bearer session-1")
	}()
	<-so.entered
	if r := e.do("DELETE", "/sessions/current", nil, "Authorization", "Bearer session-1"); r.status >= 300 {
		t.Fatalf("logout: %d %s", r.status, r.raw)
	}
	close(so.release)
	r := <-done
	if r.status != 401 {
		t.Fatalf("a screen opened for an ended login: %d %s", r.status, r.raw)
	}
	if n := e.screens.Count(); n != 0 {
		t.Fatalf("%d screen sessions left alive", n)
	}
	// The console is free again: the next login can open it.
	if r := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}, "Authorization", "Bearer session-2"); r.status != 201 {
		t.Fatalf("the console was left in use: %d %s", r.status, r.raw)
	}
}

func TestDesktopEnabledMissingAndInstallDeps(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	e.fake.LackDesktopDeps("shop", "web", "dbus")
	desktop := func() map[string]any {
		r := e.do("GET", "/environments/shop/machines/web/screens", nil)
		if r.status != 200 {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		return r.meta()["screens"].([]any)[1].(map[string]any)
	}
	d := desktop()
	if d["enabled"] != false || fmt.Sprint(d["missing"]) != "[dbus]" {
		t.Fatalf("%v", d)
	}
	if r := e.do("POST", "/environments/shop/machines/web/screens", `{"kind":"desktop"}`); r.status != 201 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if d := desktop(); d["enabled"] != true || fmt.Sprint(d["missing"]) != "[dbus]" {
		t.Fatalf("opening must not install: %v", d)
	}
	op := e.waitOp(e.do("POST", "/environments/shop/machines/web/desktop/:install-deps", nil))
	if op["status"] != "succeeded" || op["action"] != "desktop_install_deps" {
		t.Fatalf("%v", op)
	}
	if d := desktop(); d["missing"] != nil {
		t.Fatalf("%v", d)
	}
	e.do("POST", "/environments/shop/machines/web/desktop/:stop", nil)
	if d := desktop(); d["enabled"] != false {
		t.Fatalf("stop leaves it enabled: %v", d)
	}
	if r := e.do("POST", "/environments/shop/machines/nope/desktop/:install-deps", nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	e.waitOp(e.do("POST", "/environments/shop/:halt", `{"machines":["vm"]}`))
	if r := e.do("POST", "/environments/shop/machines/vm/desktop/:install-deps", nil); r.status != 409 {
		t.Fatalf("a machine that is off: %d %s", r.status, r.raw)
	}
}

func TestKeyboardLayoutsAreListedAndAcceptedByName(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	r := e.do("GET", "/keyboard-layouts", nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	byID := map[string]map[string]any{}
	list, _ := r.meta()["layouts"].([]any)
	for _, v := range list {
		l := v.(map[string]any)
		byID[l["id"].(string)] = l
	}
	if len(byID) < 700 {
		t.Fatalf("%d layouts", len(byID))
	}
	for _, id := range []string{"us", "jp", "de", "de(nodeadkeys)", "us(intl)", "ru"} {
		if byID[id] == nil || byID[id]["description"] == "" {
			t.Errorf("%s: %v", id, byID[id])
		}
	}
	if langs, _ := byID["jp"]["languages"].([]any); len(langs) < 2 || langs[0] != "jpn" || langs[1] != "ja" {
		t.Errorf("jp languages: %v", byID["jp"]["languages"])
	}
	// every listed layout is one the API takes
	if r := e.do("POST", "/environments/shop/machines/web/screens", `{"kind":"desktop","keymap":"de(nodeadkeys)"}`); r.status != 201 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/machines/web/desktop/:keymap", `{"keymap":"fr(bepo)"}`); r.status != 200 || r.meta()["keymap"] != "fr(bepo)" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestDesktopKeymapChangesWhileItRuns(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	keymap := func(body string) reply {
		return e.do("POST", "/environments/shop/machines/web/desktop/:keymap", body)
	}
	if r := keymap(`{"keymap":"jp"}`); r.status != 409 {
		t.Fatalf("no desktop yet: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/machines/web/screens", `{"kind":"desktop"}`); r.status != 201 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r := keymap(`{"keymap":"jp"}`)
	if r.status != 200 || r.meta()["keymap"] != "jp" || r.meta()["kind"] != "desktop" || r.meta()["profile_script"] == nil {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, bad := range []string{`{"keymap":"dvorak"}`, `{}`, `{"keymap":"jp","x":1}`} {
		if r := keymap(bad); r.status != 400 {
			t.Errorf("%s: %d %s", bad, r.status, r.raw)
		}
	}
	if r := e.do("POST", "/environments/shop/machines/nope/desktop/:keymap", `{"keymap":"us"}`); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
	// The change is what the list says afterwards.
	l := e.do("GET", "/environments/shop/machines/web/screens", nil)
	if d := l.meta()["screens"].([]any)[1].(map[string]any); d["keymap"] != "jp" {
		t.Fatalf("%v", d)
	}
}

// openForAI opens a screen the way an MCP client does.
func openForAI(t *testing.T, e *env, machine string, kind api.ScreenKind) *mcpscreen.Session {
	t.Helper()
	s, err := e.mscreens.Open(context.Background(), mcpscreen.OpenRequest{Owner: "token:abc", Client: "Claude", Env: "shop", Machine: machine, Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPeopleSeeAndCloseTheScreensOfAIClients(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	if r := e.do("GET", "/mcp/screens", nil); r.status != 200 || len(r.meta()["screens"].([]any)) != 0 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	s := openForAI(t, e, "web", api.ScreenDesktop)
	r := e.do("GET", "/mcp/screens", nil)
	list := r.meta()["screens"].([]any)
	if r.status != 200 || len(list) != 1 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	got := list[0].(map[string]any)
	if got["id"] != s.ID() || got["kind"] != "desktop" || got["environment"] != "shop" || got["machine"] != "web" || got["state"] != "open" || got["client"] != "Claude" {
		t.Fatalf("%v", got)
	}
	if strings.Contains(string(r.raw), "token:abc") && got["owner"] == nil {
		t.Fatalf("%s", r.raw)
	}
	for _, id := range []string{"scr_zz", "nope", "scr_0000000000000000"} {
		if r := e.do("DELETE", "/mcp/screens/"+id, nil); r.status != 404 {
			t.Errorf("%s: %d %s", id, r.status, r.raw)
		}
	}
	if r := e.do("DELETE", "/mcp/screens/"+s.ID(), nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if !s.Ended() {
		t.Fatal("closing it left it open")
	}
	if l := e.do("GET", "/mcp/screens", nil).meta()["screens"].([]any); l[0].(map[string]any)["state"] != "ended" {
		t.Fatalf("%v", l)
	}
}

func TestAPersonIsRefusedAScreenAnAIClientHoldsUntilTheyTakeItOver(t *testing.T) {
	for _, kind := range []api.ScreenKind{api.ScreenDesktop, api.ScreenConsole} {
		t.Run(string(kind), func(t *testing.T) {
			e := screenEnv(t, provision.Socket)
			machine := "web"
			if kind == api.ScreenConsole {
				machine = "vm"
			}
			s := openForAI(t, e, machine, kind)
			path := "/environments/shop/machines/" + machine + "/screens"
			r := e.do("POST", path, `{"kind":"`+string(kind)+`"}`)
			if r.status != 409 || !strings.Contains(string(r.raw), "screen_in_use") || !strings.Contains(string(r.raw), "Claude") {
				t.Fatalf("%d %s", r.status, r.raw)
			}
			if s.Ended() {
				t.Fatal("a refused person ended the client's screen")
			}
			r = e.do("POST", path, `{"kind":"`+string(kind)+`","take_over":true}`)
			if r.status != 201 {
				t.Fatalf("%d %s", r.status, r.raw)
			}
			if !s.Ended() || !strings.Contains(s.Reason(), "a person took the "+string(kind)+" over") {
				t.Fatalf("the client's screen: ended=%v reason=%q", s.Ended(), s.Reason())
			}
		})
	}
}

// watchScreen opens a watch the way the page does, and a viewer on it.
func watchScreen(t *testing.T, e *env, machine string, kind api.ScreenKind) (map[string]any, *scrclient.Client) {
	t.Helper()
	path := "/environments/shop/machines/" + machine + "/screens"
	r := e.do("POST", path, map[string]any{"kind": string(kind), "watch": true})
	if r.status != 201 {
		t.Fatalf("watch: %d %s", r.status, r.raw)
	}
	s := r.meta()
	url := wsURL(e, path+"/"+s["id"].(string)+"/channel")
	if tk, _ := s["ticket"].(string); tk != "" {
		url += "?ticket=" + tk
	}
	v := scrclient.New(scrclient.Options{Dial: scrclient.WSDialer(url, ""), Password: fmt.Sprint(s["password"])})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	t.Cleanup(v.Close)
	if err := v.Run(ctx); err != nil {
		t.Fatalf("the watcher's viewer: %v", err)
	}
	return s, v
}

func TestAWatchNeedsAClientsScreen(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	path := "/environments/shop/machines/web/screens"
	r := e.do("POST", path, map[string]any{"kind": "desktop", "watch": true})
	if r.status != 409 || r.meta()["code"] != "screen_not_held" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// Nothing was opened for the refused watch.
	if e.fake.OpenScreens() != 0 {
		t.Fatalf("%d screens open", e.fake.OpenScreens())
	}
	// A watch only looks: the fields of an open are refused, named.
	openForAI(t, e, "web", api.ScreenDesktop)
	for field, body := range map[string]map[string]any{
		"/take_over": {"kind": "desktop", "watch": true, "take_over": true},
		"/width":     {"kind": "desktop", "watch": true, "width": 800, "height": 600},
		"/keymap":    {"kind": "desktop", "watch": true, "keymap": "us"},
	} {
		r := e.do("POST", path, body)
		found := false
		for _, f := range r.fields() {
			found = found || f["pointer"] == field
		}
		if r.status != 400 || !found {
			t.Errorf("%s: %d %s", field, r.status, r.raw)
		}
	}
}

func TestAWatchSeesWhatTheClientHoldsAndEndsWithItsReason(t *testing.T) {
	for _, kind := range []api.ScreenKind{api.ScreenDesktop, api.ScreenConsole} {
		t.Run(string(kind), func(t *testing.T) {
			e := screenEnv(t, provision.Socket)
			machine := "web"
			if kind == api.ScreenConsole {
				machine = "vm"
			}
			ai := openForAI(t, e, machine, kind)
			opened := e.fake.OpenScreens()
			s, v := watchScreen(t, e, machine, kind)
			if s["read_only"] != true || s["client"] != "Claude" {
				t.Fatalf("%v", s)
			}
			if e.fake.OpenScreens() != opened {
				t.Fatalf("a watch opened a screen in the machine: %d -> %d", opened, e.fake.OpenScreens())
			}
			eventually(t, "the picture", func() bool { w, h := v.Size(); return w > 0 && h > 0 })
			aw, ah := ai.Size()
			if w, h := v.Size(); w != aw || h != ah {
				t.Fatalf("the watcher sees %dx%d, the client %dx%d", w, h, aw, ah)
			}
			// The client's list says there is a watcher.
			list := e.do("GET", "/mcp/screens", nil).meta()["screens"].([]any)
			if list[0].(map[string]any)["watchers"] != float64(1) {
				t.Fatalf("%v", list)
			}
			// The client's screen goes on being the client's: ending it ends the watch, in words.
			if r := e.do("DELETE", "/mcp/screens/"+ai.ID(), nil); r.status != 200 {
				t.Fatalf("%d %s", r.status, r.raw)
			}
			select {
			case <-v.Done():
			case <-time.After(10 * time.Second):
				t.Fatal("the watch did not end")
			}
			code, msg := scrclient.Classify(v.Err())
			if code != scrclient.CodeClientFinished || !strings.Contains(msg, "finished") {
				t.Fatalf("the watch ended with %q %q", code, msg)
			}
			// A new client's screen can be watched at once.
			openForAI(t, e, machine, kind)
			watchScreen(t, e, machine, kind)
		})
	}
}

func TestAPersonTakingOverEndsTheWatchesApart(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	openForAI(t, e, "web", api.ScreenDesktop)
	_, v := watchScreen(t, e, "web", api.ScreenDesktop)
	eventually(t, "the picture", func() bool { w, _ := v.Size(); return w > 0 })
	if r := e.do("POST", "/environments/shop/machines/web/screens", map[string]any{"kind": "desktop", "take_over": true}); r.status != 201 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	select {
	case <-v.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the watch did not end")
	}
	if code, _ := scrclient.Classify(v.Err()); code != scrclient.CodePersonTookOver {
		t.Fatalf("the watch ended with %q: %v", code, v.Err())
	}
	// Watching what nobody holds any more is refused with the named code.
	if r := e.do("POST", "/environments/shop/machines/web/screens", map[string]any{"kind": "desktop", "watch": true}); r.status != 409 || r.meta()["code"] != "screen_not_held" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestWatchesDoNotCountAsAPersonOrFillTheScreenLimit(t *testing.T) {
	e := screenEnv(t, provision.Socket)
	ai := openForAI(t, e, "web", api.ScreenDesktop)
	for i := 0; i < api.ScreenMaxWatchersPerScreen; i++ {
		watchScreen(t, e, "web", api.ScreenDesktop)
	}
	r := e.do("POST", "/environments/shop/machines/web/screens", map[string]any{"kind": "desktop", "watch": true})
	if r.status != 409 || r.meta()["code"] != "screen_watchers_full" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if e.screens.InUse("shop", "web", api.ScreenDesktop) || e.screens.RecentInput("shop", "web", api.ScreenDesktop, mcpscreen.PersonWindow) {
		t.Fatal("watchers count as a person using the screen")
	}
	// A person's own screen on the other machine opens, and the client's take_over of another screen
	// is not stopped by the watchers: the client's screen is the one that was watched.
	if r := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}); r.status != 201 {
		t.Fatalf("a person's screen with %d watches open: %d %s", api.ScreenMaxWatchersPerScreen, r.status, r.raw)
	}
	if ai.Ended() {
		t.Fatal("watchers ended the client's screen")
	}
	// The windows list is a plain read of the machine: it works while the client holds the screen.
	if r := e.do("GET", "/environments/shop/machines/web/desktop/windows", nil); r.status != 200 {
		t.Fatalf("windows: %d %s", r.status, r.raw)
	}
}

// A client takes an idle person's desktop: the person's end is its own code,
// and by then the client's screen exists, so the page's watch at once works.
func TestAClientTakingAPersonsScreenEndsThemWithTheirOwnCode(t *testing.T) {
	var skew atomic.Int64 // seconds the screens' clock is ahead
	e := screenEnv(t, provision.Socket, func(d *provision.Deps) {
		d.Screens = screensession.New(screensession.Options{Log: d.Log, Now: func() time.Time { return time.Now().Add(time.Duration(skew.Load()) * time.Second) }})
	})
	path := "/environments/shop/machines/web/screens"
	r := e.do("POST", path, map[string]any{"kind": "desktop"})
	if r.status != 201 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	s := r.meta()
	person := scrclient.New(scrclient.Options{Dial: scrclient.WSDialer(wsURL(e, path+"/"+s["id"].(string)+"/channel"), ""), Password: fmt.Sprint(s["password"])})
	if err := person.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer person.Close()
	// Idle: the person's own input is older than the window.
	time.Sleep(300 * time.Millisecond) // the viewer's own first messages are over
	skew.Store(int64(mcpscreen.PersonWindow/time.Second) + 5)
	ai, err := e.mscreens.Open(context.Background(), mcpscreen.OpenRequest{Owner: "token:abc", Client: "Claude", Env: "shop", Machine: "web", Kind: api.ScreenDesktop, TakeOver: true})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-person.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the person's screen did not end")
	}
	if code, msg := scrclient.Classify(person.Err()); code != scrclient.CodeTakenOver || !strings.Contains(msg, "took the desktop over") {
		t.Fatalf("%q %q", code, msg)
	}
	if _, ok := e.mscreens.Holder("shop", "web", api.ScreenDesktop); !ok {
		t.Fatal("the client's screen was not there when the person was told")
	}
	watchScreen(t, e, "web", api.ScreenDesktop)
	_ = ai
}

func TestScreenStatsStartWhenAskedAndBelongToTheirLogin(t *testing.T) {
	e := screenEnv(t, provision.Web)
	s := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}, "Authorization", "Bearer session-1").meta()
	id := s["id"].(string)
	r := e.do("GET", screenBase+"/screens/"+id+"/stats", nil, "Authorization", "Bearer session-1")
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if m := r.meta(); m["collecting"] != true || m["chunks"] != float64(0) {
		t.Fatalf("%v", m)
	}
	if r := e.do("GET", screenBase+"/screens/"+id+"/stats?reset=true", nil, "Authorization", "Bearer session-1"); r.status != 200 {
		t.Fatalf("reset: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", screenBase+"/screens/"+id+"/stats", nil, "Authorization", "Bearer session-2"); r.status != 404 {
		t.Fatalf("another login read the numbers: %d", r.status)
	}
	if r := e.do("GET", screenBase+"/screens/"+strings.Repeat("0", 32)+"/stats", nil, "Authorization", "Bearer session-1"); r.status != 404 {
		t.Fatalf("an unknown session: %d", r.status)
	}
	if r := e.do("GET", screenBase+"/screens/"+id+"/stats", nil); r.status != 404 {
		t.Fatalf("without a login: %d", r.status)
	}
}
