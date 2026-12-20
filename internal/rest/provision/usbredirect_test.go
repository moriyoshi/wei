package provision_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/rest/provision"
	scrclient "github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/scriptspice"
	"github.com/moriyoshi/wei/internal/screensession"
	"github.com/moriyoshi/wei/internal/sharedconsole"
	"github.com/moriyoshi/wei/internal/usbredir"
	"github.com/moriyoshi/wei/internal/usbsession"
)

// usbScreen is a VM's console in front of the scripted SPICE server (which has three usbredir channels, as QEMU's usb-redir devices are).
type usbScreen struct {
	srv  *scriptspice.Server
	done chan struct{}
	once sync.Once
}

func (u *usbScreen) Kind() api.ScreenKind  { return api.ScreenConsole }
func (u *usbScreen) HasWindows() bool      { return false }
func (u *usbScreen) Password() string      { return "" }
func (u *usbScreen) Done() <-chan struct{} { return u.done }
func (u *usbScreen) Reason() string        { return "" }
func (u *usbScreen) Close()                { u.once.Do(func() { close(u.done) }) }
func (u *usbScreen) Channel(ctx context.Context, rw io.ReadWriteCloser) error {
	a, b := net.Pipe()
	go func() { _, _ = io.Copy(a, rw); _ = a.Close() }()
	go func() { _, _ = io.Copy(rw, a); _ = rw.Close() }()
	err := u.srv.ServeConn(b)
	_ = rw.Close()
	return err
}

// usbEngine opens the scripted console for a VM, in place of the fake's own screen.
type usbEngine struct {
	engine.Engine
	srv *scriptspice.Server
}

func (u usbEngine) OpenScreen(ctx context.Context, env, machine string, req api.ScreenRequest) (engine.Screen, error) {
	return &usbScreen{srv: u.srv, done: make(chan struct{})}, nil
}

type usbRig struct {
	*env
	qemu *scriptspice.Server
	usb  *usbsession.Manager
	log  *changelog.Log
}

func usbRedirEnv(t *testing.T, kind provision.ListenerKind, origin string) *usbRig {
	t.Helper()
	srv, err := scriptspice.New(scriptspice.Options{USB: 3})
	if err != nil {
		t.Fatal(err)
	}
	log, err := changelog.Open(changelog.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var um *usbsession.Manager
	e := screenEnvAt(t, kind, origin, func(d *provision.Deps) {
		d.Engine = usbEngine{d.Engine, srv}
		d.Changes = log
		d.Screens = screensession.New(screensession.Options{Log: d.Log})
		// The viewers and the redirections share the daemon's client of the console, as in the daemon (internal/daemon).
		hub := sharedconsole.New(sharedconsole.Options{Log: d.Log})
		d.Consoles = hub
		t.Cleanup(hub.Close)
		um = usbsession.New(usbsession.Options{Changes: log, AckWait: 200 * time.Millisecond, Hub: hub,
			Open: func(ctx context.Context, env, machine string) (engine.Screen, error) {
				return d.Engine.OpenScreen(ctx, env, machine, api.ScreenRequest{Kind: api.ScreenConsole})
			}})
		d.USBRedirects = um
		t.Cleanup(um.Close)
	})
	return &usbRig{env: e, qemu: srv, log: log, usb: um}
}

// screenEnvAt is screenEnv (a running VM "vm" and container "web") behind an origin.
func screenEnvAt(t *testing.T, kind provision.ListenerKind, origin string, mut ...func(*provision.Deps)) *env {
	t.Helper()
	e := newEnvAt(t, kind, origin, mut...)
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

func redirBody() map[string]any {
	return map[string]any{"vendor_id": "1209", "product_id": "7e10", "name": "Echo", "class_id": 255, "configuration": 1,
		"interfaces": []any{map[string]any{"number": 0, "class_id": 255}}}
}

func TestUSBRedirectThroughTheAPI(t *testing.T) {
	e := usbRedirEnv(t, provision.Socket, "")
	vm := screenBase + "/usb-redirects"
	r := e.do("GET", vm, nil)
	if r.status != 200 || r.meta()["slots"] != float64(3) || r.meta()["used"] != float64(0) || r.meta()["available"] != true {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for name, c := range map[string]struct {
		path   string
		body   any
		status int
		field  string
		code   string
	}{
		"container":     {"/environments/shop/machines/web/usb-redirects", redirBody(), 400, "/machine", ""},
		"serial number": {vm, map[string]any{"vendor_id": "1209", "product_id": "7e10", "configuration": 1, "serial": "SECRET", "interfaces": []any{map[string]any{"number": 0}}}, 400, "serial", ""},
		"no interfaces": {vm, map[string]any{"vendor_id": "1209", "product_id": "7e10", "configuration": 1}, 400, "interfaces", ""},
		"upper case id": {vm, map[string]any{"vendor_id": "12AB", "product_id": "7e10", "configuration": 1, "interfaces": []any{map[string]any{"number": 0}}}, 400, "vendor_id", ""},
		"HID interface": {vm, map[string]any{"vendor_id": "1209", "product_id": "7e10", "configuration": 1, "interfaces": []any{map[string]any{"number": 0, "class_id": 3}}}, 400, "/interfaces/0/class_id", ""},
		"hub":           {vm, map[string]any{"vendor_id": "1209", "product_id": "7e10", "class_id": 9, "configuration": 1, "interfaces": []any{map[string]any{"number": 0}}}, 400, "/class_id", ""},
		"both":          {vm, map[string]any{"vendor_id": "1209", "product_id": "7e10", "configuration": 1, "interfaces": []any{map[string]any{"number": 0}}, "hidden_interfaces": []any{0}}, 400, "/hidden_interfaces/0", ""},
		"no machine":    {"/environments/shop/machines/nosuch/usb-redirects", redirBody(), 404, "", ""},
	} {
		r := e.do("POST", c.path, c.body)
		if r.status != c.status || (c.field != "" && !strings.Contains(string(r.raw), c.field)) {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
	}
	// Three, then the fourth is refused, naming the field.
	var ids []string
	for i := 0; i < 3; i++ {
		r = e.do("POST", vm, redirBody())
		if r.status != 201 || r.meta()["ticket"] == "" || r.meta()["state"] != "waiting" {
			t.Fatalf("%d: %d %s", i, r.status, r.raw)
		}
		ids = append(ids, r.meta()["id"].(string))
	}
	r = e.do("POST", vm, redirBody())
	if r.status != 409 || r.meta()["code"] != api.CodeUSBRedirectSlots || !strings.Contains(string(r.raw), "/machine/usb_slots") {
		t.Fatalf("the fourth: %d %s", r.status, r.raw)
	}
	r = e.do("GET", vm, nil)
	if r.meta()["used"] != float64(3) || r.meta()["available"] != false || len(r.meta()["sessions"].([]any)) != 3 || r.meta()["reason"] == "" {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if strings.Contains(string(r.raw), "ticket") {
		t.Errorf("the list holds a ticket: %s", r.raw)
	}
	if r = e.do("DELETE", vm+"/"+ids[0], nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", vm+"/"+ids[0], nil); r.status != 404 {
		t.Errorf("twice: %d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", vm+"/nonsense", nil); r.status != 404 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	// The refusals are in the change log, with no serial number and no device string.
	l := e.do("GET", "/changes?kind=usb", nil)
	if !strings.Contains(string(l.raw), "refused") || strings.Contains(string(l.raw), "SECRET") {
		t.Errorf("change log: %s", l.raw)
	}
}

func TestUSBRedirectIsDecidedOnASecureOriginOnly(t *testing.T) {
	e := usbRedirEnv(t, provision.Socket, "http://192.0.2.7:8460")
	if r := e.do("POST", screenBase+"/usb-redirects", redirBody()); r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

func TestUSBRedirectOffAndUnavailable(t *testing.T) {
	e := screenEnv(t, provision.Socket, func(d *provision.Deps) { d.USBOff = true })
	if r := e.do("POST", screenBase+"/usb-redirects", redirBody()); r.status != 501 {
		t.Errorf("no manager: %d %s", r.status, r.raw)
	}
}

func TestUSBRedirectWebListenerNeedsOriginAndTicket(t *testing.T) {
	e := usbRedirEnv(t, provision.Web, "")
	r := e.do("POST", screenBase+"/usb-redirects", redirBody(), "Authorization", "Bearer session-1")
	if r.status != 201 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	id, ticket := r.meta()["id"].(string), r.meta()["ticket"].(string)
	origin := http.Header{"Origin": {e.env.srv.URL}}
	for name, c := range map[string]struct {
		query string
		hdr   http.Header
		want  int
	}{
		"no origin":    {"?ticket=" + ticket, nil, 403},
		"no ticket":    {"", origin, 401},
		"wrong ticket": {"?ticket=" + ticket + "x", origin, 401},
	} {
		_, resp, err := websocket.Dial(context.Background(), wsURL(e.env, screenBase+"/usb-redirects/"+id+"/channel"+c.query), &websocket.DialOptions{HTTPHeader: c.hdr})
		if err == nil || resp == nil || resp.StatusCode != c.want {
			t.Errorf("%s: %v %v", name, resp, err)
		}
	}
	// Another login does not see the redirection and can't end it.
	if r := e.do("GET", screenBase+"/usb-redirects", nil, "Authorization", "Bearer other"); r.status == 200 && len(r.meta()["sessions"].([]any)) != 0 {
		t.Errorf("another login sees it: %s", r.raw)
	}
	// A logout ends it (the daemon calls CloseOwner when a login ends).
	e.usb.CloseOwner(provision.TokenOwner("session-1"))
	usbWait(t, "the logout to end the redirection", func() bool {
		return e.do("GET", screenBase+"/usb-redirects", nil).meta()["used"] == float64(0)
	})
}

func usbWait(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// wsPipe lets a usb-host read and write the WebSocket as a stream.
type wsPipe struct {
	c   *websocket.Conn
	ctx context.Context
	buf []byte
}

func (w *wsPipe) Read(p []byte) (int, error) {
	if len(w.buf) == 0 {
		_, b, err := w.c.Read(w.ctx)
		if err != nil {
			return 0, err
		}
		w.buf = b
	}
	n := copy(p, w.buf)
	w.buf = w.buf[n:]
	return n, nil
}
func (w *wsPipe) Write(p []byte) (int, error) {
	return len(p), w.c.Write(w.ctx, websocket.MessageBinary, p)
}
func (w *wsPipe) Close() error { return w.c.CloseNow() }

// The whole way: a browser's usb-host over a WebSocket, the daemon, SPICE, the scripted QEMU.
func TestUSBRedirectEndToEnd(t *testing.T) {
	e := usbRedirEnv(t, provision.Web, "")
	r := e.do("POST", screenBase+"/usb-redirects", redirBody(), "Authorization", "Bearer session-1")
	if r.status != 201 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	id, ticket := r.meta()["id"].(string), r.meta()["ticket"].(string)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(e.env, screenBase+"/usb-redirects/"+id+"/channel?ticket="+ticket), &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {e.env.srv.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadLimit(2 << 20)
	dd, cd := usbredir.VendorEchoDescriptors()
	dev, err := usbredir.NewFakeDevice(dd, cd)
	if err != nil {
		t.Fatal(err)
	}
	h := usbredir.NewHost(dev, usbredir.Grant{VendorID: 0x1209, ProductID: 0x7e10, Class: 0xff, Configuration: 1,
		Interfaces: []usbredir.GrantInterface{{Number: 0, Class: 0xff}}}, usbredir.HostOptions{AckWait: time.Second})
	go func() { _ = h.Run(ctx, &wsPipe{c: c, ctx: ctx}) }()
	usbWait(t, "the machine's usb channel", func() bool { return e.qemu.USBGuest(0) != nil })
	g := e.qemu.USBGuest(0)
	if _, ok := g.WaitConnected(5 * time.Second); !ok {
		t.Fatal("the machine did not get the device")
	}
	if st, err := g.BulkOut(ctx, 1, []byte("through the daemon")); err != nil || st != usbredir.StatusSuccess {
		t.Fatalf("%v %v", st, err)
	}
	if _, in, err := g.BulkIn(ctx, 0x81, 64); err != nil || string(in) != "through the daemon" {
		t.Fatalf("%q %v", in, err)
	}
	if got := e.do("GET", screenBase+"/usb-redirects", nil, "Authorization", "Bearer session-1").meta()["sessions"].([]any); len(got) != 1 || got[0].(map[string]any)["state"] != "attached" {
		t.Errorf("list: %v", got)
	}
	// A screen viewer is on the machine's console beside the redirection (one SPICE client): the viewer's keys reach the machine, and the
	// redirection is left as it was.
	vr := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console"}, "Authorization", "Bearer session-1")
	if vr.status != 201 {
		t.Fatalf("a viewer beside a redirection: %d %s", vr.status, vr.raw)
	}
	vs := vr.meta()
	viewer := scrclient.New(scrclient.Options{Dial: scrclient.WSDialer(wsURL(e.env, screenBase+"/screens/"+vs["id"].(string)+"/channel?ticket="+vs["ticket"].(string)), e.env.srv.URL)})
	if err := viewer.Run(ctx); err != nil {
		t.Fatalf("the viewer: %v", err)
	}
	defer viewer.Close()
	usbWait(t, "the viewer's inputs", viewer.InputReady)
	from := len(e.qemu.Events())
	if err := viewer.Key("KeyA", true); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.qemu.WaitEvent("key down", from, 5*time.Second); !ok {
		t.Errorf("the viewer's key did not reach the machine: %v", e.qemu.Events())
	}
	if n := countEvents(e.qemu.Events(), "channel main linked"); n != 1 {
		t.Errorf("%d SPICE clients of the machine: the viewer and the redirection are one", n)
	}
	if got := e.do("GET", screenBase+"/usb-redirects", nil, "Authorization", "Bearer session-1").meta()["sessions"].([]any); len(got) != 1 {
		t.Errorf("the viewer ended the redirection: %v", got)
	}
	// Ending it from the person's side tells the machine.
	if r := e.do("DELETE", screenBase+"/usb-redirects/"+id, nil, "Authorization", "Bearer session-1"); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if !g.WaitDisconnected(3 * time.Second) {
		t.Error("the machine was not told that the device left")
	}
	if len(e.qemu.Aborts()) != 0 {
		t.Errorf("QEMU aborted: %v", e.qemu.Aborts())
	}
	l := e.do("GET", "/changes?kind=usb", nil)
	if !strings.Contains(string(l.raw), "redirect") || strings.Contains(string(l.raw), "serial") {
		t.Errorf("change log: %s", l.raw)
	}
}

// A viewer that takes the console over from another viewer does not end the machine's redirections: the first viewer is told why, the
// redirection's channel stays open.
func TestUSBRedirectSurvivesAViewersTakeOver(t *testing.T) {
	e := usbRedirEnv(t, provision.Socket, "")
	r := e.do("POST", screenBase+"/usb-redirects", redirBody())
	id := r.meta()["id"].(string)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(e.env, screenBase+"/usb-redirects/"+id+"/channel"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Read(ctx); err != nil { // the machine's hello
		t.Fatal(err)
	}
	open := func(takeOver bool) (map[string]any, *scrclient.Client) {
		r := e.do("POST", screenBase+"/screens", map[string]any{"kind": "console", "take_over": takeOver})
		if r.status != 201 {
			return nil, nil
		}
		s := r.meta()
		v := scrclient.New(scrclient.Options{Dial: scrclient.WSDialer(wsURL(e.env, screenBase+"/screens/"+s["id"].(string)+"/channel"), "")})
		if err := v.Run(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(v.Close)
		return s, v
	}
	_, v1 := open(false)
	if v1 == nil {
		t.Fatal("the first viewer was refused")
	}
	usbWait(t, "the first viewer's inputs", v1.InputReady)
	if s, _ := open(false); s != nil {
		t.Fatal("a second viewer without take_over was let in")
	}
	_, v2 := open(true)
	if v2 == nil {
		t.Fatal("take over was refused")
	}
	select {
	case <-v1.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the first viewer was not ended")
	}
	if _, msg := scrclient.Classify(v1.Err()); !strings.Contains(msg, "took the machine's screen over") {
		t.Fatalf("the first viewer was told %q", msg)
	}
	usbWait(t, "the second viewer's inputs", v2.InputReady)
	time.Sleep(200 * time.Millisecond)
	if e.usb.Used("shop", "vm") != 1 {
		t.Fatalf("the redirection ended: %v", e.usb.List("shop", "vm"))
	}
	// The redirection's channel is open: it says nothing more than the machine's hello, and is not closed.
	rctx, rcancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer rcancel()
	if _, _, err := c.Read(rctx); websocket.CloseStatus(err) != -1 {
		t.Fatalf("the redirection's channel was closed: %v", err)
	}
}

func countEvents(events []string, e string) int {
	n := 0
	for _, x := range events {
		if x == e {
			n++
		}
	}
	return n
}

// A browser that sends a packet of a length QEMU would stop the machine for is closed with 1008 before QEMU sees it.
func TestUSBRedirectHostileLengthIsRefused(t *testing.T) {
	e := usbRedirEnv(t, provision.Socket, "")
	r := e.do("POST", screenBase+"/usb-redirects", redirBody())
	id := r.meta()["id"].(string)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(e.env, screenBase+"/usb-redirects/"+id+"/channel"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Read(ctx); err != nil { // the machine's hello
		t.Fatal(err)
	}
	_ = c.Write(ctx, websocket.MessageBinary, usbredir.AppendHello(nil, "evil", usbredir.OurCaps))
	_ = c.Write(ctx, websocket.MessageBinary, usbredir.AppendPacket(nil, usbredir.TypeInterfaceInfo, 0, make([]byte, 288), nil))
	_, _, err = c.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("want 1008, got %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if a := e.qemu.Aborts(); len(a) != 0 {
		t.Fatalf("QEMU aborted: %v", a)
	}
	usbWait(t, "the redirection to end", func() bool { return e.do("GET", screenBase+"/usb-redirects", nil).meta()["used"] == float64(0) })
}
