package host

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func jsonHandler(status int, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	})
}

func deskClient(h http.Handler) *Client {
	return NewClient(&handlerExec{h: h}, "m", Options{CallTimeout: 5 * time.Second})
}

func TestDesktopRepliesAreChecked(t *testing.T) {
	ctx := context.Background()
	good := `{"running":true,"user":"vagrant","width":1920,"height":1080,"keymap":"jp","wayland_display":"wayland-0","runtime_dir":"/run/wei-desktop/1000"}`
	st, err := deskClient(jsonHandler(200, good)).Desktop(ctx)
	if err != nil || !st.Running || st.User != "vagrant" || st.Keymap != "jp" {
		t.Fatalf("%v %+v", err, st)
	}
	for name, body := range map[string]string{
		"root":            `{"running":true,"user":"root"}`,
		"bad user":        `{"running":true,"user":"a b"}`,
		"huge size":       `{"running":true,"user":"u","width":999999}`,
		"negative size":   `{"running":true,"user":"u","height":-1}`,
		"keymap":          `{"running":true,"user":"u","keymap":"dvorak"}`,
		"display slash":   `{"running":true,"user":"u","wayland_display":"../../etc"}`,
		"display dots":    `{"running":true,"user":"u","wayland_display":".."}`,
		"dir relative":    `{"running":true,"user":"u","runtime_dir":"run/x"}`,
		"dir dotdot":      `{"running":true,"user":"u","runtime_dir":"/run/../etc"}`,
		"dir newline":     `{"running":true,"user":"u","runtime_dir":"/run/x\ny"}`,
		"dir shell chars": `{"running":true,"user":"u","runtime_dir":"/run/$(id)"}`,
		"dir long":        `{"running":true,"user":"u","runtime_dir":"/` + strings.Repeat("a", 300) + `"}`,
		"not json":        `[1,2,`,
	} {
		_, err := deskClient(jsonHandler(200, body)).Desktop(ctx)
		if !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// text of a stopped desktop's failure is cleaned, not rejected
	st, err = deskClient(jsonHandler(200, `{"running":false,"error":"boom\u001b[31m\nsecond line"}`)).Desktop(ctx)
	if err != nil || st.Running || strings.ContainsAny(st.Error, "\x1b\n") {
		t.Fatalf("%v %+v", err, st)
	}
}

func TestDesktopAppsAreChecked(t *testing.T) {
	ctx := context.Background()
	apps, err := deskClient(jsonHandler(200, `{"apps":[{"id":"a.b-c","name":"Alpha\u001b[1m","comment":"x"},{"id":"a.b-c","name":"dup"},{"id":"nm","name":""}]}`)).DesktopApps(ctx)
	if err != nil || len(apps) != 2 || strings.Contains(apps[0].Name, "\x1b") || apps[1].Name != "nm" {
		t.Fatalf("%v %+v", err, apps)
	}
	for _, id := range []string{"", "a/b", "a b", "a;b", strings.Repeat("x", 201), "日本"} {
		b, _ := json.Marshal(api.DesktopApps{Apps: []api.DesktopApp{{ID: id, Name: "n"}}})
		if _, err := deskClient(jsonHandler(200, string(b))).DesktopApps(ctx); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("id %q: %v", id, err)
		}
	}
	var many []api.DesktopApp
	for i := 0; i <= api.MaxDesktopApps; i++ {
		many = append(many, api.DesktopApp{ID: "a" + itoa(i), Name: "n"})
	}
	b, _ := json.Marshal(api.DesktopApps{Apps: many})
	if _, err := deskClient(jsonHandler(200, string(b))).DesktopApps(ctx); !errors.Is(err, ErrInvalidReply) {
		t.Fatalf("too many apps: %v", err)
	}
}

func TestDesktopOldAgent(t *testing.T) {
	ctx := context.Background()
	// what an agent without the desktop answers for an unknown path
	cl := deskClient(jsonHandler(404, `{"error":"no such endpoint","code":"not_found"}`))
	if _, err := cl.Desktop(ctx); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("Desktop: %v", err)
	}
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "vagrant"}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("StartDesktop: %v", err)
	}
	if err := cl.StopDesktop(ctx); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("StopDesktop: %v", err)
	}
	if _, err := cl.DesktopApps(ctx); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("DesktopApps: %v", err)
	}
	if err := cl.LaunchDesktopApp(ctx, api.DesktopLaunch{App: "x"}); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("Launch: %v", err)
	}
	if _, err := cl.DialDesktop(ctx); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("Dial: %v", err)
	}
}

func TestDesktopRequestsAreRefusedBeforeSending(t *testing.T) {
	var hits int
	var mu sync.Mutex
	cl := deskClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mu.Lock(); hits++; mu.Unlock() }))
	ctx := context.Background()
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "root"}); err == nil {
		t.Fatal("root accepted")
	}
	if _, err := cl.StartDesktop(ctx, api.DesktopRequest{User: "u", Keymap: "xx"}); err == nil {
		t.Fatal("keymap accepted")
	}
	for _, l := range []api.DesktopLaunch{{}, {App: "a", Command: []string{"b"}}, {App: "a/b"}, {Command: []string{""}}, {Command: []string{"a\x00b"}}} {
		if err := cl.LaunchDesktopApp(ctx, l); err == nil {
			t.Errorf("accepted %+v", l)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("%d requests reached the guest", hits)
	}
}

// desktopExec serves the agent API on `connect` and an echo on `desktop connect`.
type desktopExec struct {
	handlerExec
	mu   sync.Mutex
	argv [][]string
}

func (e *desktopExec) Exec(ctx context.Context, inst string, cmd Command, io_ IO) (int, error) {
	e.mu.Lock()
	e.argv = append(e.argv, cmd.Argv)
	e.mu.Unlock()
	if len(cmd.Argv) >= 3 && cmd.Argv[1] == "desktop" && cmd.Argv[2] == "connect" {
		done := make(chan struct{})
		go func() { io.Copy(io_.Stdout, io_.Stdin); close(done) }()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return 0, nil
	}
	return e.handlerExec.Exec(ctx, inst, cmd, io_)
}

func TestDialDesktop(t *testing.T) {
	ctx := context.Background()
	running := true
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if running {
			io.WriteString(w, `{"running":true,"user":"vagrant"}`)
		} else {
			io.WriteString(w, `{"running":false,"error":"the desktop ended unexpectedly"}`)
		}
	})
	ex := &desktopExec{handlerExec: handlerExec{h: h}}
	cl := NewClient(ex, "m", Options{CallTimeout: 5 * time.Second})
	conn, err := cl.DialDesktop(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("RedQ")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "RedQ" {
		t.Fatalf("%v %q", err, buf)
	}
	conn.Close()
	ex.mu.Lock()
	last := ex.argv[len(ex.argv)-1]
	ex.mu.Unlock()
	if strings.Join(last, " ") != api.InstallPath+" desktop connect" {
		t.Fatalf("argv %q", last)
	}
	running = false
	if _, err := cl.DialDesktop(ctx); !errors.Is(err, ErrNoDesktop) || !strings.Contains(err.Error(), "ended unexpectedly") {
		t.Fatalf("%v", err)
	}
}

func FuzzDesktopReplies(f *testing.F) {
	f.Add([]byte(`{"running":true,"user":"vagrant","width":1920,"height":1080,"keymap":"jp","wayland_display":"wayland-0","runtime_dir":"/run/x/1000"}`), []byte(`[{"id":"a","name":"A\u001b"}]`))
	f.Add([]byte(`{"running":false,"error":"x\n\u0000"}`), []byte(`[]`))
	f.Fuzz(func(t *testing.T, st, apps []byte) {
		var s api.DesktopStatus
		if json.Unmarshal(st, &s) == nil {
			if out, err := validDesktopStatus(&s); err == nil {
				for _, v := range []string{out.User, out.Keymap, out.WaylandDisplay, out.RuntimeDir, out.Error} {
					if !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) {
						t.Fatalf("unclean text %q in %+v", v, out)
					}
				}
				if out.Running && (out.User == "root" || !api.ValidUserName(out.User)) {
					t.Fatalf("bad user passed: %+v", out)
				}
				if out.RuntimeDir != "" && (!strings.HasPrefix(out.RuntimeDir, "/") || slices.Contains(strings.Split(out.RuntimeDir, "/"), "..") || slices.Contains(strings.Split(out.RuntimeDir, "/"), ".") || strings.Contains(out.RuntimeDir, "//")) {
					t.Fatalf("bad runtime dir passed: %q", out.RuntimeDir)
				}
			}
		}
		var a []api.DesktopApp
		if json.Unmarshal(apps, &a) == nil {
			if out, err := validDesktopApps(a); err == nil {
				for _, x := range out {
					if !validAppID(x.ID) || x.Name == "" || len(x.Name) > api.MaxDesktopTextLen || !utf8.ValidString(x.Name+x.Comment) || strings.ContainsFunc(x.Name+x.Comment, unicode.IsControl) {
						t.Fatalf("bad app passed: %+v", x)
					}
				}
			}
		}
	})
}
