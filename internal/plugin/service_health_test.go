package plugin_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin"
)

func (r *rig) health() *api.PluginHealth {
	v, _ := r.svc.View(context.Background(), "shop", "probe")
	return v.Health
}

func (r *rig) setHealth(body string, query string) {
	r.t.Helper()
	res, err := r.svc.Call(context.Background(), "shop", "probe", person, api.PluginCallRequest{Method: "PUT", Path: "/v1/health" + query, Body: body})
	if err != nil || res.Status != 200 {
		r.t.Fatalf("setting the plugin's health: %+v %v", res, err)
	}
}

func fastProbe(o *plugin.Options) {
	o.HealthEvery = 40 * time.Millisecond
	o.HealthTimeout = 400 * time.Millisecond
}

// The daemon asks a running plugin for its health right after it starts and then every interval, keeps the last answer and the changes, and
// shows the plugin's own checks.
func TestARunningPluginIsProbedAndItsHealthKept(t *testing.T) {
	r := newRig(t, fastProbe)
	r.enable()
	if r.health() != nil {
		t.Error("health before it ever ran")
	}
	r.eng.setMachines(running("web"))
	r.wait("a first answer", func() bool { return r.health() != nil })
	h := r.health()
	if h.State != api.PluginHealthOK || len(h.Checks) != 1 || h.Checks[0].Name != "data" || h.Stale || len(h.History) != 0 {
		t.Fatalf("%+v", h)
	}
	// The contract says arrays: an empty history is [] and not null.
	if b, _ := json.Marshal(h); !strings.Contains(string(b), `"history":[]`) {
		t.Errorf("an empty history is not an empty array: %s", b)
	}
	n := h.Probes
	r.wait("another probe", func() bool { return r.health().Probes > n })

	// A degraded check, then a failing one, then well again: three changes, in the order they came.
	r.setHealth(`{"status":"degraded","checks":[{"name":"disk","state":"degraded","detail":"90% full","value":90,"unit":"%"}]}`, "")
	r.wait("degraded", func() bool { return r.health().State == api.PluginHealthDegraded })
	r.setHealth(`{"status":"ok","checks":[{"name":"disk","state":"failing","detail":"full"}]}`, "") // the plugin says ok; its check says otherwise
	r.wait("failing", func() bool { return r.health().State == api.PluginHealthFailing })
	r.setHealth(`{"status":"ok","checks":[]}`, "")
	r.wait("ok", func() bool { return r.health().State == api.PluginHealthOK })
	h = r.health()
	var seq []string
	for _, c := range h.History {
		seq = append(seq, c.Check+":"+c.From+">"+c.To)
	}
	want := ":ok>degraded disk:>degraded :degraded>failing disk:degraded>failing :failing>ok disk:failing>ok"
	if got := strings.Join(seq, " "); got != want {
		t.Errorf("the changes seen:\n got %s\nwant %s", got, want)
	}
	if h.History[0].Detail == "" || !strings.Contains(h.History[0].Detail, "90% full") {
		t.Errorf("a change does not say what: %+v", h.History[0])
	}

	// The plugin stops with the last machine: its health stays, marked stale.
	r.eng.setMachines()
	r.wait("stopped", func() bool { return r.state() == api.PluginStopped })
	if h := r.health(); h == nil || !h.Stale {
		t.Errorf("a plugin that does not run has no stale health: %+v", h)
	}
}

// What a plugin says is validated: a report that is not understood, a plugin that does not answer in time, one that answers too much, are each a
// failing probe with a check named probe, and the plugin is not restarted for it (health is for diagnosis).
func TestAProbeThatFailsIsFailingNotFatal(t *testing.T) {
	r := newRig(t, fastProbe)
	r.enable()
	r.eng.setMachines(running("web"))
	r.wait("running", func() bool { return r.health() != nil })
	for _, c := range []struct{ what, body, query, want string }{
		{"a state that does not exist", `{"status":"great","checks":[]}`, "", "not understood"},
		{"a report that is not json", `<html>`, "", "not understood"},
		{"a field it does not know", `{"status":"ok","checks":[],"extra":1}`, "", "unknown field"},
		{"an answer that is too large", `{"status":"ok","checks":[{"name":"a","state":"ok","detail":"` + strings.Repeat("x", 20000) + `"}]}`, "", "larger"},
		{"no answer in time", ``, "?delay_ms=3000", "did not answer"},
	} {
		if c.query != "" {
			r.setHealth("", c.query)
		} else {
			r.setHealth(c.body, "")
		}
		r.wait(c.what, func() bool {
			h := r.health()
			return h.State == api.PluginHealthFailing && len(h.Checks) == 1 && h.Checks[0].Name == "probe" && strings.Contains(h.Checks[0].Detail, c.want)
		})
		if c.query != "" {
			res, _ := r.svc.Call(context.Background(), "shop", "probe", person, api.PluginCallRequest{Method: "DELETE", Path: "/v1/health"})
			_ = res
		}
		r.setHealth(`{"status":"ok","checks":[]}`, "")
		r.wait("ok again after "+c.what, func() bool { return r.health().State == api.PluginHealthOK })
	}
	if v, _ := r.svc.View(context.Background(), "shop", "probe"); v.Restarts != 0 || v.State != api.PluginRunning {
		t.Errorf("a failing health restarted or stopped the plugin: %+v", v)
	}
}

// A person can ask now; and the details of what the plugin said are the daemon's clean version of them.
func TestAProbeOnDemandAndCleanedText(t *testing.T) {
	r := newRig(t, func(o *plugin.Options) { o.HealthEvery = time.Hour; o.HealthTimeout = time.Second })
	r.enable()
	if _, err := r.svc.Probe(context.Background(), "shop", "nothing"); err != plugin.ErrUnknown {
		t.Errorf("%v", err)
	}
	r.eng.setMachines(running("web"))
	r.wait("the first probe after the start", func() bool { return r.health() != nil })
	r.setHealth("{\"status\":\"degraded\",\"checks\":[{\"name\":\"x\",\"state\":\"degraded\",\"detail\":\"one\\ntwo\\u202e three\"}]}", "")
	time.Sleep(1100 * time.Millisecond) // a probe is not repeated within a second
	v, err := r.svc.Probe(context.Background(), "shop", "probe")
	if err != nil || v.Health.State != api.PluginHealthDegraded || v.Health.Checks[0].Detail != "one two three" {
		t.Fatalf("%+v %v", v.Health, err)
	}
	if v.Health.Probes != 2 {
		t.Errorf("the hourly probe ran: %d", v.Health.Probes)
	}
	// The change log has what happened to the plugin as a whole (the overall changes), not every check.
}

// The permissions a person accepted are stored with the record; the daemon refuses at run time what is not among them.
func TestWhatIsNotAcceptedIsRefusedAtRunTime(t *testing.T) {
	r := newRig(t, nil)
	v := r.enable()
	if v.NeedsReview || len(v.AcceptedPermissions) == 0 || len(v.UnacceptedPermissions) != 0 || v.AcceptedHash != r.hash() {
		t.Fatalf("%+v", v)
	}
	if !contains(v.AcceptedPermissions, "volume:data") || !contains(v.AcceptedPermissions, "callback:machines.list") || !contains(v.AcceptedPermissions, "serves-machines:status") {
		t.Errorf("the record lacks a permission of the manifest: %v", v.AcceptedPermissions)
	}
	r.eng.setMachines(running("web"))
	r.wait("running", func() bool { return r.state() == api.PluginRunning })
	web := plugin.Caller{Kind: api.PluginCallerMachine, Machine: "web"}
	if res, err := r.call(web, "GET", "/v1/status", nil, ""); err != nil || res.Status != 200 {
		t.Fatalf("a machine, with the permission: %+v %v", res, err)
	}

	// A record from a daemon whose manifest asked for less (or from before there were permissions): what was accepted is all there is.
	r.svc.Close()
	b, _ := os.ReadFile(filepath.Join(r.dir, "plugins.json"))
	var st map[string]any
	_ = json.Unmarshal(b, &st)
	rec := st["plugins"].(map[string]any)["shop"].(map[string]any)["probe"].(map[string]any)
	rec["permissions"] = []string{"volume:data", "serves-machines:echo"}
	b, _ = json.Marshal(st)
	_ = os.WriteFile(filepath.Join(r.dir, "plugins.json"), b, 0o600)
	r.open(nil)
	r.wait("running with less", func() bool { return r.state() == api.PluginRunning })
	pv, _ := r.svc.View(context.Background(), "shop", "probe")
	if !pv.NeedsReview && pv.AcceptedHash == pv.Manifest.Hash {
		// the hash still matches (only the permissions were cut): the permissions are what is short
		if len(pv.UnacceptedPermissions) == 0 {
			t.Fatalf("the permissions that were not accepted are not said: %+v", pv)
		}
	}
	if !contains(pv.UnacceptedPermissions, "callback:machines.list") || !contains(pv.UnacceptedPermissions, "serves-machines:status") {
		t.Errorf("unaccepted: %v", pv.UnacceptedPermissions)
	}
	if _, err := r.call(web, "GET", "/v1/status", nil, ""); !isRefusal(err, 403, api.CodeEndpointRefused) || !strings.Contains(err.Error(), "serves-machines:status") {
		t.Errorf("a machine, without the permission: %v", err)
	}
	if res, err := r.call(web, "GET", "/v1/echo", nil, ""); err != nil || res.Status != 200 {
		t.Errorf("a machine, with another permission: %+v %v", res, err)
	}
	// Accepting again, with the hash, stores the whole list.
	if v, err := r.svc.Set(context.Background(), "shop", "probe", api.PluginSetRequest{Enabled: true, Accept: r.hash()}, "person"); err != nil || len(v.UnacceptedPermissions) != 0 {
		t.Errorf("%+v %v", v, err)
	}
	if res, err := r.call(web, "GET", "/v1/status", nil, ""); err != nil || res.Status != 200 {
		t.Errorf("after accepting again: %+v %v", res, err)
	}
}

// A volume's permission is needed to make the container: without it the plugin is in the error state, naming the permission, and is not
// retried; accepting again starts it.
func TestAPluginWithoutTheVolumePermissionDoesNotStart(t *testing.T) {
	r := newRig(t, nil)
	r.enable()
	r.svc.Close()
	b, _ := os.ReadFile(filepath.Join(r.dir, "plugins.json"))
	var st map[string]any
	_ = json.Unmarshal(b, &st)
	rec := st["plugins"].(map[string]any)["shop"].(map[string]any)["probe"].(map[string]any)
	rec["permissions"] = []string{}
	b, _ = json.Marshal(st)
	_ = os.WriteFile(filepath.Join(r.dir, "plugins.json"), b, 0o600)
	r.open(nil)
	r.eng.setMachines(running("web"))
	r.wait("error", func() bool { return r.state() == api.PluginError })
	v, _ := r.svc.View(context.Background(), "shop", "probe")
	if !strings.Contains(v.Reason, "volume:data") || !v.NeedsReview && len(v.UnacceptedPermissions) == 0 {
		t.Errorf("%+v", v)
	}
	if len(r.vol.vols) != 0 {
		t.Errorf("a volume was made without the permission: %v", r.vol.vols)
	}
	if _, err := r.svc.Set(context.Background(), "shop", "probe", api.PluginSetRequest{Enabled: true, Accept: r.hash()}, "person"); err != nil {
		t.Fatal(err)
	}
	r.wait("running after accepting", func() bool { return r.state() == api.PluginRunning })
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

type stubSpecs struct{ specs map[string][]string }

func (s stubSpecs) ListEnvironments(context.Context) ([]api.Environment, error) {
	var out []api.Environment
	for n := range s.specs {
		out = append(out, api.Environment{Name: api.Name(n)})
	}
	return out, nil
}
func (s stubSpecs) GetEnvironmentSpec(_ context.Context, env string) (api.EnvironmentSpec, error) {
	return api.EnvironmentSpec{Plugins: api.PluginRefs(s.specs[env]...)}, nil
}

// A Vagrantfile that lists a plugin proposes it; nothing is turned on, a person confirms (enables) or declines, and a restart replays the specs.
func TestAVagrantfileProposesAndAPersonDecides(t *testing.T) {
	ctx := context.Background()
	specs := stubSpecs{map[string][]string{"shop": {"probe"}}}
	r := newRig(t, func(o *plugin.Options) { o.Specs = specs })
	// Start replayed the spec: the proposal is there without anybody having put the spec again.
	if v, _ := r.svc.View(ctx, "shop", "probe"); v.Proposal != api.PluginProposalPending || v.Enabled {
		t.Fatalf("a proposal that the replay should have made: %+v", v)
	}
	if ov := r.svc.Overview(); len(ov.Proposals) != 1 || ov.Proposals[0].Plugin != "probe" || ov.Proposals[0].Environment != "shop" || len(ov.Environments) != 0 {
		t.Errorf("%+v", ov)
	}
	if v, _ := r.svc.View(ctx, "other", "probe"); v.Proposal != "" {
		t.Errorf("another environment is proposed to: %+v", v)
	}
	// SyncSpec twice changes nothing; a spec that lists nothing takes the proposal back.
	spec := &api.EnvironmentSpec{Plugins: api.PluginRefs("probe")}
	r.svc.SyncSpec(ctx, "shop", spec)
	r.svc.SyncSpec(ctx, "shop", spec)
	if len(r.svc.Overview().Proposals) != 1 {
		t.Error("syncing twice made two")
	}
	r.svc.SyncSpec(ctx, "shop", &api.EnvironmentSpec{})
	if len(r.svc.Overview().Proposals) != 0 {
		t.Error("a spec that does not list it still proposes it")
	}
	r.svc.SyncSpec(ctx, "shop", spec)

	// Declining: it stays off, is not on offer, and is declined while the Vagrantfile lists it; a line removed and written again is new.
	v, err := r.svc.Decline(ctx, "shop", "probe", "person")
	if err != nil || v.Proposal != api.PluginProposalDeclined || v.Enabled || len(r.svc.Overview().Proposals) != 0 {
		t.Fatalf("%+v %v", v, err)
	}
	if _, err := r.svc.Decline(ctx, "shop", "probe", "person"); err != nil {
		t.Errorf("declining twice: %v", err)
	}
	r.svc.SyncSpec(ctx, "shop", spec)
	if v, _ := r.svc.View(ctx, "shop", "probe"); v.Proposal != api.PluginProposalDeclined {
		t.Errorf("a spec put again forgot the decline: %+v", v)
	}
	r.svc.SyncSpec(ctx, "shop", &api.EnvironmentSpec{})
	r.svc.SyncSpec(ctx, "shop", spec)
	if v, _ := r.svc.View(ctx, "shop", "probe"); v.Proposal != api.PluginProposalPending {
		t.Errorf("written again, it is a new proposal: %+v", v)
	}
	if _, err := r.svc.Decline(ctx, "shop", "nothing", "person"); err != plugin.ErrUnknown {
		t.Errorf("%v", err)
	}
	if _, err := r.svc.Decline(ctx, "other", "probe", "person"); err != plugin.ErrNoProposal {
		t.Errorf("an environment that lists nothing: %v", err)
	}

	// Enabling is the confirmation. Nothing in the spec turned it on by itself.
	v = r.enable()
	if !v.Enabled || v.Proposal != "" {
		t.Errorf("%+v", v)
	}
	if _, err := r.svc.Decline(ctx, "shop", "probe", "person"); err != plugin.ErrNoProposal {
		t.Errorf("declining what is on: %v", err)
	}
	// Turning it off is an answer too: it is not proposed again by the next spec.
	if _, err := r.svc.Set(ctx, "shop", "probe", api.PluginSetRequest{Enabled: false}, "person"); err != nil {
		t.Fatal(err)
	}
	r.svc.SyncSpec(ctx, "shop", spec)
	if v, _ := r.svc.View(ctx, "shop", "probe"); v.Proposal != api.PluginProposalDeclined {
		t.Errorf("a plugin a person turned off is offered again: %+v", v)
	}

	// A daemon that restarts keeps the decisions, and the replay does not undo them.
	r.svc.Close()
	r.open(func(o *plugin.Options) { o.Specs = specs })
	if v, _ := r.svc.View(ctx, "shop", "probe"); v.Proposal != api.PluginProposalDeclined {
		t.Errorf("after a restart: %+v", v)
	}
	// An environment that went while the daemon was down loses its proposals.
	r.svc.Close()
	r.open(func(o *plugin.Options) { o.Specs = stubSpecs{map[string][]string{}} })
	if v, _ := r.svc.View(ctx, "shop", "probe"); v.Proposal != "" {
		t.Errorf("an environment that is gone still proposes: %+v", v)
	}
}

var _ = engine.Conflict
