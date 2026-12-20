package host

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func recorder(status int, body string, got *struct{ method, path, query, body string }) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.method, got.path, got.query, got.body = r.Method, r.URL.Path, r.URL.RawQuery, string(b)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	})
}

func TestFindApps(t *testing.T) {
	ctx := context.Background()
	var got struct{ method, path, query, body string }
	body := `{"searched":true,"total":3,"apps":[
	  {"id":"org.example.Edit","name":"Edit\u001b[0m","comment":"c","generic_name":"Editor","categories":["Utility"],"keywords":["text"],"running":true,"windows":[4,9]},
	  {"id":"viewer","name":"","running":false},
	  {"unlisted":true,"process":"mystery\u0007","running":true,"windows":[12]}]}`
	res, err := deskClient(recorder(200, body, &got)).FindApps(ctx, api.DesktopAppsQuery{Query: "ed it", Running: false, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if got.method != "GET" || got.path != api.PathDesktopApps || !strings.Contains(got.query, "query=ed+it") || !strings.Contains(got.query, "limit=5") {
		t.Fatalf("%+v", got)
	}
	if len(res.Apps) != 3 || res.Total != 3 || strings.ContainsRune(res.Apps[0].Name, 0x1b) || res.Apps[1].Name != "viewer" ||
		!res.Apps[2].Unlisted || res.Apps[2].Process != "mystery?" || res.Apps[2].Name != "mystery?" || res.Apps[1].Running {
		t.Fatalf("%+v", res)
	}
	// an agent that does not know the search answers with the whole list
	if _, err := deskClient(jsonHandler(200, `{"apps":[{"id":"a","name":"A"}]}`)).FindApps(ctx, api.DesktopAppsQuery{Query: "a"}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("%v", err)
	}
	if _, err := deskClient(jsonHandler(404, `{"error":"no such endpoint","code":"not_found"}`)).FindApps(ctx, api.DesktopAppsQuery{}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("%v", err)
	}
	// refused before anything is sent
	for _, q := range []api.DesktopAppsQuery{{Query: strings.Repeat("a", 201)}, {Limit: -1}, {Limit: api.MaxAppsLimit + 1}, {Query: "\xff"}} {
		called := false
		c := deskClient(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
		if _, err := c.FindApps(ctx, q); err == nil || called {
			t.Errorf("%+v: %v %v", q, err, called)
		}
	}
	// what the guest may say
	for name, body := range map[string]string{
		"bad id":              `{"searched":true,"apps":[{"id":"a b","name":"x"}]}`,
		"id with a slash":     `{"searched":true,"apps":[{"id":"../x","name":"x"}]}`,
		"unlisted with an id": `{"searched":true,"total":1,"apps":[{"id":"a","unlisted":true,"process":"p","windows":[1]}]}`,
		"unlisted, no window": `{"searched":true,"total":1,"apps":[{"unlisted":true,"process":"p"}]}`,
		"unlisted, no name":   `{"searched":true,"total":1,"apps":[{"unlisted":true,"windows":[1]}]}`,
		"window 0":            `{"searched":true,"total":1,"apps":[{"id":"a","windows":[0]}]}`,
		"a window twice":      `{"searched":true,"total":1,"apps":[{"id":"a","windows":[3,3]}]}`,
		"too many windows":    `{"searched":true,"total":1,"apps":[{"id":"a","windows":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17]}]}`,
		"too many keywords":   `{"searched":true,"total":1,"apps":[{"id":"a","keywords":["1","2","3","4","5","6","7","8","9","10","11","12","13","14","15","16","17"]}]}`,
		"total below count":   `{"searched":true,"total":0,"apps":[{"id":"a"}]}`,
		"more than asked":     `{"searched":true,"total":99,"apps":[` + strings.Repeat(`{"id":"a1"},`, 40) + `{"id":"a2"}]}`,
		"not json":            `{"searched":`,
	} {
		if _, err := deskClient(jsonHandler(200, body)).FindApps(ctx, api.DesktopAppsQuery{}); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// the same application twice is listed once
	res, err = deskClient(jsonHandler(200, `{"searched":true,"total":2,"apps":[{"id":"a","name":"A"},{"id":"a","name":"B"}]}`)).FindApps(ctx, api.DesktopAppsQuery{})
	if err != nil || len(res.Apps) != 1 || res.Apps[0].Name != "A" {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestWatchWindows(t *testing.T) {
	ctx := context.Background()
	var got struct{ method, path, query, body string }
	body := `{"width":800,"height":600,"revision":9,"windows":[
	  {"id":3,"title":"T\u001b","width":10,"height":10,"app":"org.x.A","app_match":"near","process":"a\u0000b","pid":77,"last_use":5,"modal":true},
	  {"id":4,"parent_id":3,"width":10,"height":10,"app_also":["a","b"],"app_match":"exe"}]}`
	ws, err := deskClient(recorder(200, body, &got)).WatchWindows(ctx, api.WindowsWatch{After: 8, WaitMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	if got.method != "GET" || got.path != api.PathDesktopWindows || got.query != "after=8&wait_ms=2000" {
		t.Fatalf("%+v", got)
	}
	w := ws.Windows[0]
	if ws.Revision != 9 || w.App != "org.x.A" || w.AppMatch != api.MatchNear || w.Process != "a?b" || w.PID != 77 || w.LastUse != 5 || !w.Modal || strings.ContainsRune(w.Title, 0x1b) {
		t.Fatalf("%+v", ws)
	}
	// an agent that does not watch answers at once with no revision
	ws, err = deskClient(jsonHandler(200, `{"width":800,"height":600,"windows":[]}`)).WatchWindows(ctx, api.WindowsWatch{After: 8, WaitMS: 2000})
	if err != nil || ws.Revision != 0 {
		t.Fatalf("%v %+v", err, ws)
	}
	if _, err := deskClient(nil).WatchWindows(ctx, api.WindowsWatch{WaitMS: 5}); err == nil {
		t.Fatal("a wait without a revision")
	}
	// links the guest made up badly
	for name, w := range map[string]string{
		"level without link": `{"id":3,"width":1,"height":1,"app_match":"id"}`,
		"link without level": `{"id":3,"width":1,"height":1,"app":"a"}`,
		"unknown level":      `{"id":3,"width":1,"height":1,"app":"a","app_match":"magic"}`,
		"app and also":       `{"id":3,"width":1,"height":1,"app":"a","app_also":["b"],"app_match":"id"}`,
		"bad app id":         `{"id":3,"width":1,"height":1,"app":"a b","app_match":"id"}`,
		"too many also":      `{"id":3,"width":1,"height":1,"app_also":["a","b","c","d","e","f","g","h","i"],"app_match":"exe"}`,
		"negative pid":       `{"id":3,"width":1,"height":1,"pid":-1}`,
		"huge pid":           `{"id":3,"width":1,"height":1,"pid":99999999999}`,
	} {
		if _, err := deskClient(jsonHandler(200, `{"width":8,"height":6,"windows":[`+w+`]}`)).WatchWindows(ctx, api.WindowsWatch{}); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOpenDesktopApp(t *testing.T) {
	ctx := context.Background()
	var got struct{ method, path, query, body string }
	win := `{"id":5,"title":"New\u001b","width":10,"height":10,"app":"a","app_match":"launch"}`
	o, err := deskClient(recorder(200, `{"outcome":"window","via":"token","pid":42,"running":true,"window":`+win+`,"windows":[`+win+`]}`, &got)).
		OpenDesktopApp(ctx, api.DesktopOpen{App: "a", WaitMS: 3000})
	if err != nil {
		t.Fatal(err)
	}
	if got.method != "POST" || got.path != api.PathDesktopOpen || !strings.Contains(got.body, `"wait_ms":3000`) {
		t.Fatalf("%+v", got)
	}
	if o.Outcome != api.OpenWindow || o.Via != api.ViaToken || o.Window.ID != 5 || o.Window != &o.Windows[0] || strings.ContainsRune(o.Window.Title, 0x1b) {
		t.Fatalf("%+v", o)
	}
	// the other outcomes
	good := map[string]string{
		"existing": `{"outcome":"existing","via":"token","running":false,"exited":true,"window":` + win + `}`,
		"nothing":  `{"outcome":"nothing","running":true,"pid":9}`,
		"exited":   `{"outcome":"exited","exited":true,"exit_code":3,"output":"oops\u001b[0m\nsecond"}`,
		"killed":   `{"outcome":"exited","exited":true,"exit_code":-1,"signal":"killed"}`,
	}
	for name, body := range good {
		if o, err := deskClient(jsonHandler(200, body)).OpenDesktopApp(ctx, api.DesktopOpen{App: "a"}); err != nil {
			t.Errorf("%s: %v", name, err)
		} else if name == "exited" && (o.ExitCode != 3 || strings.ContainsRune(o.Output, 0x1b) || !strings.Contains(o.Output, "second")) {
			t.Errorf("%+v", o)
		}
	}
	for name, body := range map[string]string{
		"unknown outcome":        `{"outcome":"maybe"}`,
		"window outcome, none":   `{"outcome":"window","via":"token"}`,
		"window not listed":      `{"outcome":"window","via":"token","window":` + win + `,"windows":[{"id":6,"width":1,"height":1}]}`,
		"window without a way":   `{"outcome":"window","window":` + win + `,"windows":[` + win + `]}`,
		"unknown way":            `{"outcome":"window","via":"telepathy","window":` + win + `,"windows":[` + win + `]}`,
		"nothing with a window":  `{"outcome":"nothing","window":` + win + `}`,
		"exited, not ended":      `{"outcome":"exited"}`,
		"both running and ended": `{"outcome":"nothing","running":true,"exited":true}`,
		"too many windows":       `{"outcome":"window","via":"app","window":` + win + `,"windows":[` + strings.Repeat(win+",", 9) + win + `]}`,
		"a window twice":         `{"outcome":"window","via":"app","window":` + win + `,"windows":[` + win + `,` + win + `]}`,
		"bad pid":                `{"outcome":"nothing","pid":-5}`,
		"huge exit code":         `{"outcome":"exited","exited":true,"exit_code":99999999999}`,
		"a broken window":        `{"outcome":"existing","via":"app","window":{"id":0}}`,
	} {
		if _, err := deskClient(jsonHandler(200, body)).OpenDesktopApp(ctx, api.DesktopOpen{App: "a"}); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, o := range []api.DesktopOpen{{}, {App: "a", Command: []string{"x"}}, {App: "a/b"}, {App: "a", WaitMS: -1}, {App: "a", WaitMS: api.MaxOpenWaitMS + 1}} {
		called := false
		c := deskClient(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
		if _, err := c.OpenDesktopApp(ctx, o); err == nil || called {
			t.Errorf("%+v: %v %v", o, err, called)
		}
	}
	for _, c := range []struct {
		status int
		body   string
		want   error
	}{
		{409, `{"error":"x","code":"no_desktop"}`, ErrNoDesktop},
		{409, `{"error":"x","code":"no_session"}`, ErrNoSession},
		{409, `{"error":"x","code":"secure_desktop"}`, ErrSecureDesktop},
		{404, `{"error":"no such endpoint","code":"not_found"}`, ErrAgentTooOld},
	} {
		if _, err := deskClient(jsonHandler(c.status, c.body)).OpenDesktopApp(ctx, api.DesktopOpen{App: "a"}); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.body, err)
		}
	}
}

func TestSwitchWindow(t *testing.T) {
	ctx := context.Background()
	var got struct{ method, path, query, body string }
	w := func(id int, extra string) string {
		return `{"id":` + string(rune('0'+id)) + `,"width":10,"height":10` + extra + `}`
	}
	body := `{"window":` + w(3, "") + `,"focus":` + w(5, `,"parent_id":3,"modal":true`) + `,"raised":[3,4,5],"children":[` + w(4, `,"parent_id":3`) + `,` + w(5, `,"parent_id":3,"modal":true`) + `],"popups":1}`
	s, err := deskClient(recorder(200, body, &got)).SwitchWindow(ctx, api.WindowSwitch{ID: 3})
	if err != nil {
		t.Fatal(err)
	}
	if got.method != "POST" || got.path != api.PathDesktopSwitch || got.body != `{"id":3}` {
		t.Fatalf("%+v", got)
	}
	if s.Focus.ID != 5 || len(s.Children) != 2 || s.Popups != 1 || len(s.Raised) != 3 {
		t.Fatalf("%+v", s)
	}
	for name, body := range map[string]string{
		"another window":      `{"window":` + w(4, "") + `,"focus":` + w(4, "") + `}`,
		"focus out of family": `{"window":` + w(3, "") + `,"focus":` + w(6, "") + `}`,
		"child twice":         `{"window":` + w(3, "") + `,"focus":` + w(3, "") + `,"children":[` + w(4, "") + `,` + w(4, "") + `]}`,
		"itself a child":      `{"window":` + w(3, "") + `,"focus":` + w(3, "") + `,"children":[` + w(3, "") + `]}`,
		"raised 0":            `{"window":` + w(3, "") + `,"focus":` + w(3, "") + `,"raised":[0]}`,
		"raised twice":        `{"window":` + w(3, "") + `,"focus":` + w(3, "") + `,"raised":[3,3]}`,
		"negative popups":     `{"window":` + w(3, "") + `,"focus":` + w(3, "") + `,"popups":-1}`,
		"too many children":   `{"window":` + w(3, "") + `,"focus":` + w(3, "") + `,"children":[` + strings.TrimSuffix(strings.Repeat(w(4, "")+",", 40), ",") + `]}`,
		"no window":           `{}`,
	} {
		if _, err := deskClient(jsonHandler(200, body)).SwitchWindow(ctx, api.WindowSwitch{ID: 3}); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := deskClient(nil).SwitchWindow(ctx, api.WindowSwitch{}); err == nil {
		t.Fatal("window 0")
	}
	for _, c := range []struct {
		status int
		body   string
		want   error
	}{
		{409, `{"error":"x","code":"no_window"}`, ErrNoWindow},
		{409, `{"error":"x","code":"user_busy"}`, ErrWindowBusy},
		{409, `{"error":"x","code":"no_desktop"}`, ErrNoDesktop},
		{409, `{"error":"x","code":"no_session"}`, ErrNoSession},
		{409, `{"error":"x","code":"secure_desktop"}`, ErrSecureDesktop},
		{404, `{"error":"no such endpoint","code":"not_found"}`, ErrAgentTooOld},
	} {
		if _, err := deskClient(jsonHandler(c.status, c.body)).SwitchWindow(ctx, api.WindowSwitch{ID: 3}); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.body, err)
		}
	}
}

func TestCloseWindow(t *testing.T) {
	ctx := context.Background()
	var got struct{ method, path, query, body string }
	w := func(id int) string { return `{"id":` + string(rune('0'+id)) + `,"width":10,"height":10}` }
	c, err := deskClient(recorder(200, `{"outcome":"closed"}`, &got)).CloseWindow(ctx, api.WindowClose{ID: 3, WaitMS: 500})
	if err != nil || c.Outcome != api.CloseClosed || got.path != api.PathDesktopClose || !strings.Contains(got.body, `"wait_ms":500`) {
		t.Fatalf("%v %+v %+v", err, c, got)
	}
	c, err = deskClient(jsonHandler(200, `{"outcome":"dialog","window":`+w(3)+`,"dialogs":[{"id":6,"title":"Save changes?\u001b","width":5,"height":5,"parent_id":3}]}`)).CloseWindow(ctx, api.WindowClose{ID: 3})
	if err != nil || c.Outcome != api.CloseDialog || len(c.Dialogs) != 1 || c.Dialogs[0].ParentID != 3 || strings.ContainsRune(c.Dialogs[0].Title, 0x1b) {
		t.Fatalf("%v %+v", err, c)
	}
	if c, err = deskClient(jsonHandler(200, `{"outcome":"nothing","window":`+w(3)+`}`)).CloseWindow(ctx, api.WindowClose{ID: 3}); err != nil || c.Window == nil {
		t.Fatalf("%v %+v", err, c)
	}
	for name, body := range map[string]string{
		"unknown":                `{"outcome":"gone"}`,
		"closed with a window":   `{"outcome":"closed","window":` + w(3) + `}`,
		"closed with dialogs":    `{"outcome":"closed","dialogs":[` + w(4) + `]}`,
		"nothing, no window":     `{"outcome":"nothing"}`,
		"another window":         `{"outcome":"nothing","window":` + w(4) + `}`,
		"dialog without dialogs": `{"outcome":"dialog","window":` + w(3) + `}`,
		"nothing with dialogs":   `{"outcome":"nothing","window":` + w(3) + `,"dialogs":[` + w(4) + `]}`,
		"the window as dialog":   `{"outcome":"dialog","window":` + w(3) + `,"dialogs":[` + w(3) + `]}`,
		"dialogs twice":          `{"outcome":"dialog","window":` + w(3) + `,"dialogs":[` + w(4) + `,` + w(4) + `]}`,
		"too many dialogs":       `{"outcome":"dialog","window":` + w(3) + `,"dialogs":[` + strings.TrimSuffix(strings.Repeat(w(4)+",", 12), ",") + `]}`,
	} {
		if _, err := deskClient(jsonHandler(200, body)).CloseWindow(ctx, api.WindowClose{ID: 3}); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, r := range []api.WindowClose{{}, {ID: 1, WaitMS: -1}, {ID: 1, WaitMS: api.MaxCloseWaitMS + 1}} {
		if _, err := deskClient(nil).CloseWindow(ctx, r); err == nil {
			t.Errorf("%+v", r)
		}
	}
	if _, err := deskClient(jsonHandler(409, `{"error":"x","code":"no_window"}`)).CloseWindow(ctx, api.WindowClose{ID: 3}); !errors.Is(err, ErrNoWindow) {
		t.Fatalf("%v", err)
	}
	if _, err := deskClient(jsonHandler(404, `{"error":"no such endpoint","code":"not_found"}`)).CloseWindow(ctx, api.WindowClose{ID: 3}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("%v", err)
	}
}

// Whatever the guest answers, what the caller gets is within the rules.
func FuzzAppsAndWindowReplies(f *testing.F) {
	win := `{"id":3,"title":"t","width":10,"height":10,"app":"a","app_match":"id"}`
	f.Add(0, `{"searched":true,"total":1,"apps":[{"id":"a","name":"A","windows":[3]}]}`)
	f.Add(1, `{"width":8,"height":6,"revision":2,"windows":[`+win+`]}`)
	f.Add(2, `{"outcome":"window","via":"token","window":`+win+`,"windows":[`+win+`]}`)
	f.Add(3, `{"window":`+win+`,"focus":`+win+`,"raised":[3],"children":[]}`)
	f.Add(4, `{"outcome":"dialog","window":`+win+`,"dialogs":[{"id":4,"width":1,"height":1}]}`)
	f.Fuzz(func(t *testing.T, which int, body string) {
		ctx := context.Background()
		c := deskClient(jsonHandler(200, body))
		clean := func(w api.DesktopWindow) {
			if w.ID == 0 || w.ParentID == w.ID || w.Width < 0 || w.Height < 0 || len(w.Title) > api.MaxDesktopTextLen ||
				strings.ContainsAny(w.Title+w.AppID+w.Process+w.App, "\x00\x1b\n") ||
				(w.App != "" || len(w.AppAlso) > 0) != (w.AppMatch != "") || len(w.AppAlso) > api.MaxAppAlso {
				t.Fatalf("accepted %+v", w)
			}
		}
		switch ((which % 5) + 5) % 5 {
		case 0:
			if r, err := c.FindApps(ctx, api.DesktopAppsQuery{}); err == nil {
				if len(r.Apps) > api.DefaultAppsLimit || r.Total < len(r.Apps) {
					t.Fatalf("accepted %+v", r)
				}
				for _, a := range r.Apps {
					if a.Unlisted == (a.ID != "") || len(a.Windows) > 16 || strings.ContainsAny(a.Name+a.Comment+a.Process, "\x00\x1b\n") || a.Running != (len(a.Windows) > 0) {
						t.Fatalf("accepted %+v", a)
					}
				}
			}
		case 1:
			if r, err := c.WatchWindows(ctx, api.WindowsWatch{}); err == nil {
				for _, w := range r.Windows {
					clean(w)
				}
			}
		case 2:
			if r, err := c.OpenDesktopApp(ctx, api.DesktopOpen{App: "a"}); err == nil {
				if len(r.Windows) > api.MaxOpenWindows || len(r.Output) > api.MaxOpenOutput || strings.ContainsAny(r.Output+r.Signal, "\x00\x1b") ||
					(r.Outcome == api.OpenWindow) != (r.Window != nil && len(r.Windows) > 0) && r.Outcome != api.OpenExisting {
					t.Fatalf("accepted %+v", r)
				}
				for _, w := range r.Windows {
					clean(w)
				}
				if r.Window != nil {
					clean(*r.Window)
				}
			}
		case 3:
			if r, err := c.SwitchWindow(ctx, api.WindowSwitch{ID: 3}); err == nil {
				clean(r.Window)
				clean(r.Focus)
				if r.Window.ID != 3 || len(r.Children) > api.MaxSwitchChildren {
					t.Fatalf("accepted %+v", r)
				}
				ok := r.Focus.ID == 3
				for _, ch := range r.Children {
					clean(ch)
					ok = ok || ch.ID == r.Focus.ID
				}
				if !ok {
					t.Fatalf("the keyboard is outside the family: %+v", r)
				}
			}
		case 4:
			if r, err := c.CloseWindow(ctx, api.WindowClose{ID: 3}); err == nil {
				if (r.Outcome == api.CloseClosed) == (r.Window != nil) || len(r.Dialogs) > api.MaxOpenWindows {
					t.Fatalf("accepted %+v", r)
				}
				if r.Window != nil {
					clean(*r.Window)
					if r.Window.ID != 3 {
						t.Fatalf("accepted %+v", r)
					}
				}
				for _, d := range r.Dialogs {
					clean(d)
				}
			}
		}
	})
}

// The program the desktop runs is a hash or nothing.
func TestDesktopExeHashIsChecked(t *testing.T) {
	ctx := context.Background()
	h := strings.Repeat("ab", 32)
	st, err := deskClient(jsonHandler(200, `{"running":true,"user":"u","exe_sha256":"`+h+`"}`)).Desktop(ctx)
	if err != nil || st.ExeSHA256 != h {
		t.Fatalf("%v %+v", err, st)
	}
	if st, err = deskClient(jsonHandler(200, `{"running":true,"user":"u"}`)).Desktop(ctx); err != nil || st.ExeSHA256 != "" {
		t.Fatalf("%v %+v", err, st)
	}
	for name, v := range map[string]string{"short": "abcd", "upper": strings.Repeat("AB", 32), "not hex": strings.Repeat("zz", 32), "long": h + "00", "text": "a\nb"} {
		if _, err := deskClient(jsonHandler(200, `{"running":true,"user":"u","exe_sha256":"`+v+`"}`)).Desktop(ctx); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
