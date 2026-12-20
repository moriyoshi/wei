package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeUnits stands in for systemd: it records what the daemon starts and stops.
type fakeUnits struct {
	mu      sync.Mutex
	running bool
	calls   []string
	failing string
}

func (u *fakeUnits) Start(context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, "start")
	if u.failing != "" {
		return &unitError{u.failing}
	}
	u.running = true
	return nil
}
func (u *fakeUnits) Stop(context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, "stop")
	u.running = false
	return nil
}
func (u *fakeUnits) Active(context.Context) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.running
}
func (u *fakeUnits) log() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return strings.Join(u.calls, ",")
}
func (u *fakeUnits) isRunning() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.running
}

type unitError struct{ s string }

func (e *unitError) Error() string { return e.s }

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if f() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("not within 5 s: %s", what)
}

func switchOpts(t *testing.T, u *fakeUnits) Options {
	o := opts(t)
	o.NarrowSocket = filepath.Join(filepath.Dir(o.SocketPath), "narrow.sock")
	o.NarrowEngine = idEngine{}
	if u != nil {
		o.TailnetUnits = u
	}
	return o
}

func overviewOf(t *testing.T, o Options) map[string]any {
	t.Helper()
	code, m := call(t, unixHTTP(o.SocketPath), "GET", "/tailnet", "")
	if code != 200 {
		t.Fatalf("GET /tailnet: %d %v", code, m)
	}
	return m["metadata"].(map[string]any)
}

// A person turns the feature on while the daemon runs: the narrow socket opens and the program's service is started; off, the service
// is stopped and the socket is gone; the person's choice holds across a restart of the daemon, and while it is off nothing runs.
func TestTheFeatureIsTurnedOnAndOffWhileTheDaemonRuns(t *testing.T) {
	u := &fakeUnits{}
	o := switchOpts(t, u)
	d := start(t, o)
	hc := unixHTTP(o.SocketPath)
	if m := overviewOf(t, o); m["configured"] != false || m["locked"] != nil {
		t.Fatalf("off at first: %v", m)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(o.NarrowSocket); err == nil || u.log() != "" {
		t.Fatalf("the feature is off but the socket exists (%v) or the units were touched (%q)", err, u.log())
	}
	if code, m := call(t, hc, "PUT", "/environments/shop/machines/web/tailnet", `{}`); code != 409 || m["metadata"].(map[string]any)["code"] != "tailnet_off" {
		t.Fatalf("a machine can't join while it is off: %d %v", code, m)
	}

	code, m := call(t, hc, "PUT", "/tailnet", `{"enabled":true}`)
	if code != 200 || m["metadata"].(map[string]any)["configured"] != true {
		t.Fatalf("turn on: %d %v", code, m)
	}
	if _, err := os.Stat(o.NarrowSocket); err != nil {
		t.Fatalf("the narrow socket is not there: %v", err)
	}
	eventually(t, "the daemon starts the program's service", u.isRunning)
	if code, m := call(t, hc, "PUT", "/environments/shop/machines/web/tailnet", `{}`); code != 200 {
		t.Fatalf("a machine joins now: %d %v", code, m)
	}
	// What the person chose is kept.
	if b, err := os.ReadFile(filepath.Join(o.StateDir, "tailnet-feature.json")); err != nil || !strings.Contains(string(b), "true") {
		t.Fatalf("%q %v", b, err)
	}
	// Turning on what is on changes nothing.
	if code, _ := call(t, hc, "PUT", "/tailnet", `{"enabled":true}`); code != 200 {
		t.Fatal(code)
	}

	// A restart of the daemon: still on, and the service is started (or found running).
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d.Shutdown(ctx)
	d.Wait()
	if !u.isRunning() {
		t.Fatal("stopping the daemon stopped the program's service: its devices would go")
	}
	u.mu.Lock()
	u.running = false // as after a reboot
	u.mu.Unlock()
	start(t, o)
	if m := overviewOf(t, o); m["configured"] != true {
		t.Fatalf("a restart forgot the choice: %v", m)
	}
	eventually(t, "the daemon starts the service at its own start", u.isRunning)
	// The list of machines was kept.
	if code, m := call(t, unixHTTP(o.SocketPath), "GET", "/environments/shop/machines/web/tailnet", ""); code != 200 || m["metadata"].(map[string]any)["enabled"] != true {
		t.Fatalf("%d %v", code, m)
	}

	// Off: the service is stopped, the socket is gone, the machines are still listed in the file.
	hc = unixHTTP(o.SocketPath)
	if code, m := call(t, hc, "PUT", "/tailnet", `{"enabled":false}`); code != 200 || m["metadata"].(map[string]any)["configured"] != false {
		t.Fatalf("turn off: %d %v", code, m)
	}
	if u.isRunning() {
		t.Fatal("the service still runs after the feature was turned off")
	}
	if _, err := os.Stat(o.NarrowSocket); err == nil {
		t.Fatal("the narrow socket is still there")
	}
	if _, err := os.Stat(filepath.Join(o.StateDir, "tailnet.json")); err != nil {
		t.Fatalf("turning off must keep the list of machines: %v", err)
	}
	// And it stays off: no restart of the service by the loop that kept it going.
	calls := u.log()
	time.Sleep(300 * time.Millisecond)
	if u.log() != calls || u.isRunning() {
		t.Fatalf("something started the service while the feature is off: %q", u.log())
	}
}

func TestTheFileSettlesTheFeatureAndTheAPIDoesNotChangeIt(t *testing.T) {
	for _, tc := range []struct {
		lock     bool
		wantOn   bool
		wantName string
	}{{true, true, "on"}, {false, false, "off"}} {
		u := &fakeUnits{}
		o := switchOpts(t, u)
		o.Config.Tailscale.Enabled = ptrTo(tc.lock)
		start(t, o)
		m := overviewOf(t, o)
		if m["configured"] != tc.wantOn || m["locked"] != tc.wantName {
			t.Fatalf("%s: %v", tc.wantName, m)
		}
		code, r := call(t, unixHTTP(o.SocketPath), "PUT", "/tailnet", `{"enabled":`+map[bool]string{true: "false", false: "true"}[tc.lock]+`}`)
		if code != 409 || r["metadata"].(map[string]any)["code"] != "tailnet_locked" {
			t.Fatalf("%s: the API changed what the file settles: %d %v", tc.wantName, code, r)
		}
		if tc.wantOn {
			eventually(t, "the service is started", u.isRunning)
		} else if u.log() != "" {
			t.Fatalf("forced off, and the units were touched: %q", u.log())
		}
	}
}

// A service that can't be started is told to the person, not hidden; the feature stays on and tries again.
func TestAServiceThatCannotBeStartedIsReported(t *testing.T) {
	u := &fakeUnits{failing: "Unit wei-tailscale.service not found."}
	o := switchOpts(t, u)
	start(t, o)
	call(t, unixHTTP(o.SocketPath), "PUT", "/tailnet", `{"enabled":true}`)
	eventually(t, "the problem is shown", func() bool {
		for _, p := range overviewOf(t, o)["problems"].([]any) {
			if strings.Contains(p.(string), "could not be started: Unit wei-tailscale.service not found.") {
				return true
			}
		}
		return false
	})
}

// Turning it on with an engine that has no machines to offer is refused with the reason, and leaves the feature off and the choice unmade.
func TestTurningOnWithTheFakeEngineIsRefused(t *testing.T) {
	o := opts(t) // the fake engine, no NarrowEngine
	start(t, o)
	code, m := call(t, unixHTTP(o.SocketPath), "PUT", "/tailnet", `{"enabled":true}`)
	if code != 409 || !strings.Contains(m["error"].(string), "engine") {
		t.Fatalf("%d %v", code, m)
	}
	if _, err := os.Stat(filepath.Join(o.StateDir, "tailnet-feature.json")); err == nil {
		t.Fatal("a choice was kept that could not be carried out")
	}
	if overviewOf(t, o)["configured"] != false {
		t.Fatal("on after a refusal")
	}
}

// Off, the daemon says nothing about the feature, also after the person turned it on and off again once it has said so.
func TestTurnedOffAgainSaysNoMore(t *testing.T) {
	var logs bytes.Buffer
	u := &fakeUnits{}
	o := switchOpts(t, u)
	o.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	start(t, o)
	hc := unixHTTP(o.SocketPath)
	call(t, hc, "PUT", "/tailnet", `{"enabled":true}`)
	call(t, hc, "PUT", "/tailnet", `{"enabled":false}`)
	n := strings.Count(logs.String(), "\n")
	time.Sleep(500 * time.Millisecond)
	if strings.Count(logs.String(), "\n") != n {
		t.Fatalf("the daemon talks while the feature is off:\n%s", logs.String())
	}
}

// A shutdown while a person switches the feature on and off: the narrow listener has one owner, so under -race there is no
// unsynchronised access between the switch and the daemon's teardown, and the daemon ends.
func TestShutdownWhileTheFeatureIsSwitchedOnAndOff(t *testing.T) {
	for i := 0; i < 40; i++ {
		o := switchOpts(t, &fakeUnits{})
		parent, cancelParent := context.WithCancel(context.Background())
		d, err := Start(parent, o)
		if err != nil {
			t.Fatal(err)
		}
		stop := make(chan struct{})
		var wg sync.WaitGroup
		for g := 0; g < 3; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for on := true; ; on = !on {
					select {
					case <-stop:
						return
					default:
					}
					_, _ = d.feature.Switch(context.Background(), on)
				}
			}()
		}
		time.Sleep(time.Duration(5+i%7) * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		go cancelParent() // the parent's watcher and the caller both shut the daemon down
		d.Shutdown(ctx)
		cancel()
		cancelParent()
		close(stop)
		wg.Wait()
		if _, err := os.Stat(o.NarrowSocket); err == nil {
			t.Fatalf("round %d: the narrow socket is still there after the shutdown", i)
		}
	}
}
