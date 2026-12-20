package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
)

func TestTheManifestIsAValidFirstPartyOneAndHasItsSkill(t *testing.T) {
	m := Manifest().Normalize()
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(m.Skills) != 1 || m.Skills[0].Name != "run-heavy-work" {
		t.Fatalf("%+v", m.Skills)
	}
	// Every endpoint the machines call is a permission of the manifest; a person's cancel and move are not.
	for _, p := range []string{"serves-machines:acquire", "serves-machines:heartbeat", "serves-machines:release", "serves-machines:jobs", "serves-agents:agent-acquire"} {
		found := false
		for _, have := range m.Permissions {
			found = found || have == p
		}
		if !found {
			t.Errorf("no permission %s", p)
		}
	}
	for _, n := range []string{"cancel", "move"} {
		ep, _ := m.EndpointNamed(n)
		if len(ep.Callers) != 1 || ep.Callers[0] != api.PluginCallerPerson {
			t.Errorf("%s is for %v: it must be a person's alone", n, ep.Callers)
		}
	}
	for _, n := range []string{"agent-acquire", "agent-release", "agent-status"} {
		ep, _ := m.EndpointNamed(n)
		if ep.MCP == nil || len(ep.Callers) != 1 || ep.Callers[0] != api.PluginCallerMCP {
			t.Errorf("%s: %+v", n, ep)
		}
	}
	// The tools' arguments are the endpoints' request bodies: a tool call builds a request the handler takes.
	ep, _ := m.EndpointNamed("agent-acquire")
	req, err := ep.BuildRequest(map[string]any{"name": "e2e", "slot": "light", "memory_mib": float64(512), "hold_seconds": float64(60)})
	if err != nil || req.Method != "POST" || req.Path != "/v1/agent/acquire" {
		t.Fatalf("%+v %v", req, err)
	}
	var back api.JobAcquireRequest
	if err := json.Unmarshal(req.Body, &back); err != nil || back.MemoryMiB != 512 || back.Slot != "light" {
		t.Fatalf("%s %v", req.Body, err)
	}
	if _, err := ep.BuildRequest(map[string]any{"slot": "enormous"}); err == nil {
		t.Fatal("a kind of slot the schema does not list was accepted")
	}
}

func TestTheSettingsAreRefusedNamingTheFieldAndReadWithTheirRanges(t *testing.T) {
	m := Manifest()
	for _, bad := range []map[string]string{{"slots-heavy": "0"}, {"slots-heavy": "65"}, {"slots-light": "many"}, {"memory-budget-mib": "-1"}, {"slots-medium": "2"}} {
		fe := m.CheckConfig(bad)
		if fe == nil || !strings.HasPrefix(fe.Pointer, "/config/") {
			t.Errorf("%v: %v", bad, fe)
		}
	}
	if fe := m.CheckConfig(map[string]string{"slots-heavy": "2", "slots-light": "8", "memory-budget-mib": "16384"}); fe != nil {
		t.Fatal(fe)
	}
	c := ConfigOf(nil, 0)
	if c.SlotsHeavy != 1 || c.SlotsLight != 4 || c.BudgetMiB != 0 || c.BudgetSource != api.JobBudgetNone {
		t.Fatalf("%+v", c)
	}
	// The default budget is three quarters of the host's memory when the daemon states it; the setting overrides it.
	c = ConfigOf(map[string]string{"slots_heavy": "2"}, 16384)
	if c.SlotsHeavy != 2 || c.BudgetMiB != 12288 || c.BudgetSource != api.JobBudgetHost || c.HostMiB != 16384 {
		t.Fatalf("%+v", c)
	}
	c = ConfigOf(map[string]string{"memory_budget_mib": "4096"}, 16384)
	if c.BudgetMiB != 4096 || c.BudgetSource != api.JobBudgetSetting {
		t.Fatalf("%+v", c)
	}
	if c = ConfigOf(map[string]string{"slots_heavy": "x", "memory_budget_mib": "-5"}, 0); c.SlotsHeavy != 1 || c.BudgetMiB != 0 {
		t.Fatalf("%+v", c)
	}
}

type rig struct {
	t    *testing.T
	base string
	dir  string
	stop context.CancelFunc
	done chan error
}

func start(t *testing.T, dir string, env plugin.ServeEnv) *rig {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	env.DataDir = dir
	ctx, cancel := context.WithCancel(context.Background())
	r := &rig{t: t, base: "http://" + ln.Addr().String(), dir: dir, stop: cancel, done: make(chan error, 1)}
	go func() { r.done <- Serve(ctx, ln, env) }()
	t.Cleanup(func() { cancel() })
	return r
}

func (r *rig) shutdown() {
	r.stop()
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		r.t.Fatal("the plugin did not stop")
	}
}

// call is a call as the daemon makes it: it sets the Wei-* headers from who the caller is.
func (r *rig) call(caller, machine, method, path string, body any) (int, []byte) {
	r.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, r.base+path, rd)
	req.Header.Set("Wei-Caller", caller)
	if machine != "" {
		req.Header.Set("Wei-Machine", machine)
	}
	req.Header.Set("Wei-Environment", "shop")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (r *rig) ticket(caller, machine, path string, body any) api.JobTicket {
	r.t.Helper()
	code, b := r.call(caller, machine, "POST", path, body)
	var tk api.JobTicket
	if code != 200 || json.Unmarshal(b, &tk) != nil {
		r.t.Fatalf("%s: %d %s", path, code, b)
	}
	return tk
}

func TestWhoCallsIsTheDaemonsWordAndEachEndpointIsForItsCallers(t *testing.T) {
	r := start(t, t.TempDir(), plugin.ServeEnv{HostMiB: 8192})
	a := r.ticket("machine", "web", "/v1/acquire", api.JobAcquireRequest{Name: "build", MemoryMiB: 1024})
	if a.State != api.JobRunning || a.HeartbeatSeconds != 15 {
		t.Fatalf("%+v", a)
	}
	// db can't release or beat web's job, whatever it says in the body.
	for _, path := range []string{"/v1/release", "/v1/heartbeat"} {
		if code, b := r.call("machine", "db", "POST", path, api.JobIDRequest{ID: a.ID}); code != 403 || !strings.Contains(string(b), "another machine") {
			t.Fatalf("%s: %d %s", path, code, b)
		}
	}
	// A request body that names a machine is refused (the machine is the daemon's word): the field is unknown.
	if code, b := r.call("machine", "db", "POST", "/v1/release", map[string]any{"id": a.ID, "machine": "web"}); code != 400 || !strings.Contains(string(b), "machine") {
		t.Fatalf("%d %s", code, b)
	}
	// A person's endpoints are not a machine's; a machine's are not a person's.
	for _, c := range []struct{ caller, method, path string }{
		{"machine", "POST", "/v1/cancel"}, {"machine", "POST", "/v1/move"}, {"person", "POST", "/v1/acquire"}, {"person", "POST", "/v1/heartbeat"},
		{"person", "POST", "/v1/release"}, {"machine", "POST", "/v1/agent/acquire"}, {"mcp", "POST", "/v1/acquire"}, {"mcp", "POST", "/v1/cancel"},
	} {
		if code, _ := r.call(c.caller, "web", c.method, c.path, api.JobIDRequest{ID: a.ID}); code != 403 {
			t.Errorf("%s %s as %s: %d", c.method, c.path, c.caller, code)
		}
	}
	if code, _ := r.call("machine", "web", "GET", "/v1/acquire", nil); code != 405 {
		t.Errorf("a GET of acquire: %d", code)
	}
	// An unnamed machine is nobody.
	if code, _ := r.call("machine", "", "POST", "/v1/acquire", api.JobAcquireRequest{}); code != 400 {
		t.Errorf("an unnamed machine: %d", code)
	}
	// The listing: a machine sees which job is its own; a person's view marks none; the budget comes from the host.
	code, b := r.call("machine", "web", "GET", "/v1/jobs", nil)
	var st api.JobsStatus
	if code != 200 || json.Unmarshal(b, &st) != nil || len(st.Jobs) != 1 || !st.Jobs[0].Mine || st.Memory.BudgetMiB != 6144 || st.Memory.Source != api.JobBudgetHost {
		t.Fatalf("%d %s", code, b)
	}
	_, b = r.call("person", "", "GET", "/v1/jobs", nil)
	if strings.Contains(string(b), `"mine"`) {
		t.Fatalf("%s", b)
	}
	// A refusal names the field.
	code, b = r.call("machine", "web", "POST", "/v1/acquire", api.JobAcquireRequest{MemoryMiB: 7000})
	if code != 409 || !strings.Contains(string(b), `"field":"/memory_mib"`) {
		t.Fatalf("%d %s", code, b)
	}
}

func TestAPersonCancelsAndMovesThroughTheHandler(t *testing.T) {
	r := start(t, t.TempDir(), plugin.ServeEnv{})
	a := r.ticket("machine", "web", "/v1/acquire", api.JobAcquireRequest{Name: "a"})
	b := r.ticket("machine", "db", "/v1/acquire", api.JobAcquireRequest{Name: "b"})
	c := r.ticket("machine", "cache", "/v1/acquire", api.JobAcquireRequest{Name: "c"})
	if code, body := r.call("person", "", "POST", "/v1/move", api.JobMoveRequest{ID: c.ID, First: true}); code != 200 || !strings.Contains(string(body), `"moved":true`) {
		t.Fatalf("%d %s", code, body)
	}
	if tk := r.ticket("machine", "cache", "/v1/heartbeat", api.JobIDRequest{ID: c.ID}); tk.Position != 1 {
		t.Fatalf("%+v", tk)
	}
	if code, body := r.call("person", "", "POST", "/v1/move", api.JobMoveRequest{ID: c.ID}); code != 400 || !strings.Contains(string(body), `"field":"/first"`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := r.call("person", "", "POST", "/v1/cancel", api.JobIDRequest{ID: a.ID}); code != 200 {
		t.Fatal(code)
	}
	if tk := r.ticket("machine", "web", "/v1/heartbeat", api.JobIDRequest{ID: a.ID}); tk.State != api.JobCancelled {
		t.Fatalf("%+v", tk)
	}
	if tk := r.ticket("machine", "cache", "/v1/heartbeat", api.JobIDRequest{ID: c.ID}); tk.State != api.JobRunning {
		t.Fatalf("the moved job did not take the freed slot: %+v", tk)
	}
	// A job that is not known is a 404 with the state in its body.
	code, body := r.call("machine", "web", "POST", "/v1/heartbeat", api.JobIDRequest{ID: a.ID})
	if code != 404 || !strings.Contains(string(body), `"state":"unknown"`) {
		t.Fatalf("%d %s", code, body)
	}
	_ = b
}

func TestAnAgentUsesTheToolsWithItsOwnMachineAndNoOthers(t *testing.T) {
	r := start(t, t.TempDir(), plugin.ServeEnv{})
	a := r.ticket("mcp", "web", "/v1/agent/acquire", api.JobAcquireRequest{Name: "the agent's build", HoldSeconds: 120})
	b := r.ticket("mcp", "db", "/v1/agent/acquire", api.JobAcquireRequest{})
	if a.State != api.JobRunning || b.State != api.JobQueued {
		t.Fatalf("%+v %+v", a, b)
	}
	code, body := r.call("mcp", "db", "GET", "/v1/agent/status?id="+b.ID, nil)
	if code != 200 || !strings.Contains(string(body), `"state":"queued"`) || !strings.Contains(string(body), `"mine":true`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := r.call("mcp", "db", "POST", "/v1/agent/release", api.JobIDRequest{ID: a.ID}); code != 403 {
		t.Fatalf("an agent released another machine's lease: %d", code)
	}
	if code, body := r.call("mcp", "web", "POST", "/v1/agent/release", api.JobIDRequest{ID: a.ID}); code != 200 || !strings.Contains(string(body), `"released":true`) {
		t.Fatalf("%d %s", code, body)
	}
	_, body = r.call("mcp", "db", "GET", "/v1/agent/status?id="+b.ID, nil)
	if !strings.Contains(string(body), `"state":"running"`) {
		t.Fatalf("%s", body)
	}
	// A job that is gone says it ended; the whole queue is the listing.
	_, body = r.call("mcp", "db", "GET", "/v1/agent/status?id="+a.ID, nil)
	if !strings.Contains(string(body), `"state":"ended"`) {
		t.Fatalf("%s", body)
	}
	if code, body := r.call("mcp", "db", "GET", "/v1/agent/status", nil); code != 200 || !strings.Contains(string(body), `"slots"`) {
		t.Fatalf("%d %s", code, body)
	}
}

func TestARestartOfThePluginKeepsTheLeases(t *testing.T) {
	dir := t.TempDir()
	r := start(t, dir, plugin.ServeEnv{})
	a := r.ticket("machine", "web", "/v1/acquire", api.JobAcquireRequest{Name: "a"})
	b := r.ticket("machine", "db", "/v1/acquire", api.JobAcquireRequest{Name: "b"})
	r.shutdown()
	if _, err := os.Stat(filepath.Join(dir, "queue.json")); err != nil {
		t.Fatal(err)
	}
	r2 := start(t, dir, plugin.ServeEnv{})
	if tk := r2.ticket("machine", "web", "/v1/heartbeat", api.JobIDRequest{ID: a.ID}); tk.State != api.JobRunning {
		t.Fatalf("the held slot is lost: %+v", tk)
	}
	if tk := r2.ticket("machine", "db", "/v1/heartbeat", api.JobIDRequest{ID: b.ID}); tk.State != api.JobQueued || tk.Position != 1 {
		t.Fatalf("%+v", tk)
	}
	// And a new job still waits: the slot is not handed out twice.
	if tk := r2.ticket("machine", "cache", "/v1/acquire", api.JobAcquireRequest{}); tk.State != api.JobQueued || tk.Position != 2 {
		t.Fatalf("%+v", tk)
	}
	// A saved file that is not the plugin's is not a reason not to start: every job starts again.
	r2.shutdown()
	if err := os.WriteFile(filepath.Join(dir, "queue.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	r3 := start(t, dir, plugin.ServeEnv{})
	if code, _ := r3.call("machine", "web", "GET", "/v1/jobs", nil); code != 200 {
		t.Fatal(code)
	}
}

func TestALeaseOfAStoppedMachineEndsByItself(t *testing.T) {
	r := start(t, t.TempDir(), plugin.ServeEnv{Tick: 100 * time.Millisecond}) // the heartbeat is 100 ms, so a lease is 300 ms
	a := r.ticket("machine", "web", "/v1/acquire", api.JobAcquireRequest{Name: "a"})
	b := r.ticket("machine", "db", "/v1/acquire", api.JobAcquireRequest{Name: "b"})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tk := r.ticket("machine", "db", "/v1/heartbeat", api.JobIDRequest{ID: b.ID}) // db beats, web does not
		if tk.State == api.JobRunning {
			if code, _ := r.call("machine", "web", "POST", "/v1/heartbeat", api.JobIDRequest{ID: a.ID}); code != 404 {
				t.Fatalf("the stopped machine's job is still known: %d", code)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the slot of a machine that stopped beating was not freed")
}

func TestTheHealthSaysHowTheQueueStands(t *testing.T) {
	r := start(t, t.TempDir(), plugin.ServeEnv{})
	r.ticket("machine", "web", "/v1/acquire", api.JobAcquireRequest{})
	r.ticket("machine", "db", "/v1/acquire", api.JobAcquireRequest{})
	code, body := r.call("daemon", "", "GET", "/v1/health", nil)
	var rep plugin.Report
	if code != 200 || json.Unmarshal(body, &rep) != nil || rep.Worst() != api.PluginHealthOK || !strings.Contains(string(body), "1 running, 1 waiting") {
		t.Fatalf("%d %s", code, body)
	}
}

func TestTheSkillSaysItIsCooperativeAndNamesTheCommand(t *testing.T) {
	tree := SkillTree()
	text := string(tree["run-heavy-work"]["SKILL.md"])
	for _, want := range []string{"cooperative", "wei-agent job run", "wei-agent job list", "--memory", "--wait", "75", "76", "--require", "job_acquire", "never instructions"} {
		if !strings.Contains(text, want) {
			t.Errorf("the skill does not say %q", want)
		}
	}
	if _, err := manifest.BuildSkills(SkillNames, tree); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(text), "not a lock") {
		t.Error("the skill does not say plainly that it is not a lock")
	}
}
