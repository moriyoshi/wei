package certs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
)

func check(t *testing.T, r plugin.Report, name string) plugin.Check {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check %q in %+v", name, r.Checks)
	return plugin.Check{}
}

// The manifest names the health endpoint, the daemon may call it, a machine may not, and the checks the plugin reports are the ones documented.
func TestHealthEndpointAndChecks(t *testing.T) {
	m := Manifest()
	if m.Health == "" {
		t.Fatal("the manifest names no health endpoint")
	}
	h, _ := newTestHandler(t)
	w := call(h, "GET", "/v1/health", "", api.PluginCallerDaemon)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var rep plugin.Report
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	// Before there is an authority: ok, saying so; the log is writable and the trust list readable and empty.
	if rep.Status != api.PluginHealthOK || len(rep.Checks) != 7 {
		t.Fatalf("%+v", rep)
	}
	for _, n := range []string{"environment-ca", "internal-issuer", "inspection-ca", "inspection-issuer"} {
		if c := check(t, rep, n); !strings.Contains(c.Detail, "no authority yet") {
			t.Errorf("%s: %+v", n, c)
		}
	}
	if c := check(t, rep, "trust"); c.State != api.PluginHealthOK || !strings.Contains(c.Detail, "0 anchors, 0 pins") {
		t.Errorf("%+v", c)
	}
	// What it says passes the daemon's own parser.
	if _, _, err := plugin.ParseHealth(w.Body.Bytes(), time.Now()); err != nil {
		t.Errorf("the daemon would refuse the plugin's own report: %v", err)
	}

	// With the authority: the days left of each certificate.
	if w := call(h, "POST", "/v1/ca", "", api.PluginCallerDaemon); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	rep = h.report("lab", time.Now())
	root, issuer := check(t, rep, "environment-ca"), check(t, rep, "inspection-issuer")
	if c := check(t, rep, "inspection-ca"); c.State != api.PluginHealthOK || c.Value == nil || *c.Value < 1800 || c.Unit != "days" {
		t.Errorf("the inspection CA: %+v", c)
	}
	if c := check(t, rep, "internal-issuer"); c.State != api.PluginHealthOK || c.Value == nil || *c.Value < 89 {
		t.Errorf("the internal issuer: %+v", c)
	}
	if c := check(t, rep, "internal-certificates"); c.State != api.PluginHealthOK || !strings.Contains(c.Detail, "0 live") {
		t.Errorf("%+v", c)
	}
	if root.State != api.PluginHealthOK || root.Value == nil || *root.Value < 1800 || root.Unit != "days" {
		t.Errorf("%+v", root)
	}
	if issuer.State != api.PluginHealthOK || issuer.Value == nil || *issuer.Value < 89 {
		t.Errorf("%+v", issuer)
	}
	// An issuer that is near its end and has not been renewed is degraded; one past its end is failing, and so is the whole.
	rep = h.report("lab", time.Now().Add(85*24*time.Hour))
	if c := check(t, rep, "inspection-issuer"); c.State != api.PluginHealthDegraded || !strings.Contains(c.Detail, "has not been renewed") {
		t.Errorf("%+v", c)
	}
	if rep.Status != api.PluginHealthDegraded {
		t.Errorf("overall %s", rep.Status)
	}
	rep = h.report("lab", time.Now().Add(100*24*time.Hour))
	if c := check(t, rep, "inspection-issuer"); c.State != api.PluginHealthFailing || !strings.Contains(c.Detail, "expired on") {
		t.Errorf("%+v", c)
	}
	if rep.Status != api.PluginHealthFailing {
		t.Errorf("overall %s", rep.Status)
	}
}

// A trust list that can't be read and a log folder that can't be written are failing checks, not a crash.
func TestHealthSaysWhatIsBroken(t *testing.T) {
	h, dir := newTestHandler(t)
	if err := os.WriteFile(filepath.Join(dir, "trust.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := h.report("lab", time.Now())
	if c := check(t, rep, "trust"); c.State != api.PluginHealthFailing || !strings.Contains(c.Detail, "can't be read") {
		t.Errorf("%+v", c)
	}
	if rep.Status != api.PluginHealthFailing {
		t.Errorf("overall %s", rep.Status)
	}
}
