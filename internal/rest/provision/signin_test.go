package provision_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/rest/provision"
)

// signInEnv has a running Windows machine "web" in the environment "shop", and the daemon's log.
func signInEnv(t *testing.T, kind provision.ListenerKind, origin string) (*env, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	e := newEnvAt(t, kind, origin, func(d *provision.Deps) {
		d.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	e.put("shop")
	e.waitOp(e.do("POST", "/environments/shop/:up", map[string]any{"machines": []string{"web"}}))
	e.fake.MakeWindows("shop", "web")
	return e, logs
}

func TestThePasswordIsGivenOnlyByTheSignInRoute(t *testing.T) {
	e, logs := signInEnv(t, provision.Socket, "")
	pw := e.fake.WindowsPassword("shop", "web")
	r := e.do("GET", "/environments/shop/machines/web/sign-in", nil)
	if r.status != 200 || r.meta()["password"] != pw || r.meta()["user"] != "vagrant" || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", r.status, strings.ReplaceAll(string(r.raw), pw, "***"))
	}
	var seen []string
	for _, p := range []string{"/environments/shop/machines/web", "/environments/shop", "/environments", "/", "/operations", "/events"} {
		if p == "/events" {
			continue
		}
		seen = append(seen, string(e.do("GET", p, nil).raw))
	}
	m := e.do("GET", "/environments/shop/machines/web", nil)
	if si, _ := m.meta()["console_sign_in"].(map[string]any); si == nil || si["state"] != "on" || si["has_password"] != true || si["user"] != "vagrant" {
		t.Fatalf("%s", m.raw)
	}
	seen = append(seen, logs.String())
	for i, s := range seen {
		if strings.Contains(s, pw) {
			t.Fatalf("the password is in answer or log %d", i)
		}
	}
	if !strings.Contains(logs.String(), "sign-in password shown") || !strings.Contains(logs.String(), "machine=web") {
		t.Fatalf("not recorded: %s", logs)
	}
}

func TestThePasswordIsNotShownOverPlainHTTPAwayFromLoopback(t *testing.T) {
	e, logs := signInEnv(t, provision.Web, "http://box.example:8460")
	pw := e.fake.WindowsPassword("shop", "web")
	r := e.do("GET", "/environments/shop/machines/web/sign-in", nil)
	if r.status != 403 || r.meta()["code"] != "insecure_origin" || strings.Contains(string(r.raw), pw) {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if strings.Contains(logs.String(), "sign-in password shown") {
		t.Fatal("recorded a show that did not happen")
	}
	// Over https, and at loopback, it is given.
	for _, o := range []string{"https://box.example", "loopback"} {
		e, _ := signInEnv(t, provision.Web, o)
		if r := e.do("GET", "/environments/shop/machines/web/sign-in", nil); r.status != 200 {
			t.Fatalf("%s: %d %s", o, r.status, r.raw)
		}
	}
}

func TestThePasswordIsRateLimited(t *testing.T) {
	e, _ := signInEnv(t, provision.Socket, "")
	for i := 0; i < 10; i++ {
		if r := e.do("GET", "/environments/shop/machines/web/sign-in", nil); r.status != 200 {
			t.Fatalf("%d: %d", i, r.status)
		}
	}
	if r := e.do("GET", "/environments/shop/machines/web/sign-in", nil); r.status != 429 || r.meta()["code"] != "too_many_attempts" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestThePasswordIsNotShownThroughTheProxy(t *testing.T) {
	e, _ := signInEnv(t, provision.Proxy, "")
	if r := e.do("GET", "/environments/shop/machines/web/sign-in", nil); r.status != 403 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestAMachineWithoutAPasswordHasNothingToGive(t *testing.T) {
	e, _ := signInEnv(t, provision.Socket, "")
	if r := e.do("GET", "/environments/shop/machines/db/sign-in", nil); r.status != 409 && r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r := e.do("GET", "/environments/shop/machines/web/sign-in", nil)
	if r.status != 200 {
		t.Fatal(r.status)
	}
	e.fake.ChangeWindowsPassword("shop", "web")
	if r := e.do("GET", "/environments/shop/machines/web/sign-in", nil); r.status != 409 || r.meta()["code"] != "no_sign_in" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestResetTakesAChangedPasswordBack(t *testing.T) {
	e, logs := signInEnv(t, provision.Socket, "")
	old := e.fake.WindowsPassword("shop", "web")
	e.fake.ChangeWindowsPassword("shop", "web")
	r := e.do("POST", "/environments/shop/machines/web/:reset-sign-in", nil)
	if r.status != 200 || r.meta()["state"] != "on" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	pw := e.fake.WindowsPassword("shop", "web")
	if pw == old || strings.Contains(string(r.raw), pw) || strings.Contains(logs.String(), pw) {
		t.Fatal("not new, or shown")
	}
}

func TestTypingThePasswordNeedsAScreenAndAConnectedKeyboardAndTellsNothing(t *testing.T) {
	logs := &bytes.Buffer{}
	e := screenEnv(t, provision.Socket, func(d *provision.Deps) {
		d.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	e.fake.MakeWindows("shop", "vm")
	pw := e.fake.WindowsPassword("shop", "vm")
	base := "/environments/shop/machines/vm"
	if r := e.do("POST", base+"/screens/"+strings.Repeat("a", 32)+"/type-password", nil); r.status != 404 {
		t.Fatalf("an unknown screen: %d %s", r.status, r.raw)
	}
	s := e.do("POST", base+"/screens", map[string]any{"kind": "console"})
	if s.status != 201 {
		t.Fatalf("%d %s", s.status, s.raw)
	}
	r := e.do("POST", base+"/screens/"+s.meta()["id"].(string)+"/type-password", nil)
	if r.status != 409 || strings.Contains(string(r.raw), pw) || !strings.Contains(string(r.raw), "keyboard") {
		t.Fatalf("no keyboard connected: %d %s", r.status, r.raw)
	}
	if strings.Contains(logs.String(), pw) || strings.Contains(logs.String(), "sign-in password typed") {
		t.Fatalf("logged: %s", logs)
	}
}

func TestThePasswordIsNotTypedFromPlainHTTPAwayFromLoopback(t *testing.T) {
	e, _ := signInEnv(t, provision.Web, "http://box.example:8460")
	r := e.do("POST", "/environments/shop/machines/web/screens/"+strings.Repeat("a", 32)+"/type-password", nil)
	if r.status != 403 || r.meta()["code"] != "insecure_origin" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}
