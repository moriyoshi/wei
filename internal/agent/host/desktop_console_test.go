package host

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// A start on a console is answered with started or exited and the user it was
// started for, and nothing the guest says is believed beyond that: an agent
// that answers with a window did not start the program on the screen but on
// its own desktop.
func TestOpenOnTheConsoleIsCheckedLikeTheRestOfWhatTheGuestSays(t *testing.T) {
	ctx := context.Background()
	var got struct{ method, path, query, body string }
	req := api.DesktopOpen{App: "a", Target: api.TargetConsole, WaitMS: 2000}
	o, err := deskClient(recorder(200, `{"outcome":"started","pid":77,"running":true,"user":"vagrant"}`, &got)).OpenDesktopApp(ctx, req)
	if err != nil || o.Outcome != api.OpenStarted || o.User != "vagrant" || o.PID != 77 || !o.Running {
		t.Fatalf("%v %+v", err, o)
	}
	if !strings.Contains(got.body, `"target":"console"`) {
		t.Fatalf("the target was not sent: %s", got.body)
	}
	o, err = deskClient(jsonHandler(200, `{"outcome":"exited","exited":true,"exit_code":3,"output":"boom\u001b[0m","user":"vagrant"}`)).OpenDesktopApp(ctx, req)
	if err != nil || o.ExitCode != 3 || strings.ContainsRune(o.Output, 0x1b) || o.User != "vagrant" {
		t.Fatalf("%v %+v", err, o)
	}
	win := `{"id":5,"width":10,"height":10}`
	for name, body := range map[string]string{
		"a window":              `{"outcome":"window","via":"token","user":"vagrant","window":` + win + `,"windows":[` + win + `]}`,
		"nothing":               `{"outcome":"nothing","running":true,"user":"vagrant"}`,
		"existing":              `{"outcome":"existing","via":"app","user":"vagrant","window":` + win + `}`,
		"started, no user":      `{"outcome":"started","running":true}`,
		"root's session":        `{"outcome":"started","running":true,"user":"root"}`,
		"a user with a space":   `{"outcome":"started","running":true,"user":"a b"}`,
		"started, not running":  `{"outcome":"started","running":false,"user":"vagrant"}`,
		"started with a window": `{"outcome":"started","running":true,"user":"vagrant","window":` + win + `}`,
	} {
		if _, err := deskClient(jsonHandler(200, body)).OpenDesktopApp(ctx, req); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// started is for a console only
	if _, err := deskClient(jsonHandler(200, `{"outcome":"started","running":true,"user":"vagrant"}`)).OpenDesktopApp(ctx, api.DesktopOpen{App: "a"}); !errors.Is(err, ErrInvalidReply) {
		t.Errorf("started on a desktop: %v", err)
	}
	// the refusals of the console have their own errors
	for _, c := range []struct {
		body string
		want error
	}{
		{`{"error":"x","code":"no_session"}`, ErrNoSession},
		{`{"error":"x","code":"secure_desktop"}`, ErrSecureDesktop},
		{`{"error":"x","code":"no_graphical_session"}`, ErrNoGraphicalSession},
		{`{"error":"x","code":"other_user"}`, ErrOtherUser},
	} {
		if _, err := deskClient(jsonHandler(409, c.body)).OpenDesktopApp(ctx, req); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.body, err)
		}
	}
	// a command may name the user it is for; a bad name is refused before sending
	called := false
	for _, bad := range []string{"a b", "root;x", strings.Repeat("a", 80)} {
		c := deskClient(jsonHandlerFunc(func() { called = true }))
		if _, err := c.OpenDesktopApp(ctx, api.DesktopOpen{Command: []string{"x"}, Target: api.TargetConsole, CommandUser: bad}); err == nil || called {
			t.Errorf("command user %q: %v %v", bad, err, called)
		}
	}
}

func TestTheConsoleMenuHasNoWindows(t *testing.T) {
	ctx := context.Background()
	var got struct{ method, path, query, body string }
	q := api.DesktopAppsQuery{Query: "x", Target: api.TargetConsole}
	r, err := deskClient(recorder(200, `{"searched":true,"total":1,"apps":[{"id":"foot","name":"Terminal"}]}`, &got)).FindApps(ctx, q)
	if err != nil || len(r.Apps) != 1 || !strings.Contains(got.query, "target=console") {
		t.Fatalf("%v %+v %+v", err, r, got)
	}
	for name, body := range map[string]string{
		"an application with windows": `{"searched":true,"total":1,"apps":[{"id":"foot","name":"Terminal","windows":[3]}]}`,
		"a program with windows":      `{"searched":true,"total":1,"apps":[{"unlisted":true,"process":"x","windows":[3]}]}`,
	} {
		if _, err := deskClient(jsonHandler(200, body)).FindApps(ctx, q); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// running is refused before it is sent
	if _, err := deskClient(jsonHandlerFunc(func() { t.Error("it was sent") })).FindApps(ctx, api.DesktopAppsQuery{Running: true, Target: api.TargetConsole}); err == nil {
		t.Error("running on a console")
	}
}

func jsonHandlerFunc(f func()) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f()
		w.WriteHeader(200)
	})
}
