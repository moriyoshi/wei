package plugin_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
)

// pointerOf is the field a refusal names ("" when it names none).
func pointerOf(err error) string {
	var fe *plugin.FieldError
	var r *plugin.Refusal
	switch {
	case errors.As(err, &fe):
		return fe.Pointer
	case errors.As(err, &r):
		return r.Pointer
	case errors.Is(err, plugin.ErrUnknown):
		return "unknown"
	}
	return ""
}

// A launch asks the service whether each plugin could be turned on before it makes anything: CheckEnable gives the answer Set would, and changes nothing.
func TestCheckEnableAnswersAsSetDoesAndChangesNothing(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	data, digest := makePackage(t, pkgManifest, goodRootfs())
	v := p.mustStage(data, "")
	ctx := context.Background()
	all := &api.PluginMachines{All: true}
	cases := map[string]struct {
		name string
		req  api.PluginSetRequest
	}{
		"a plugin nobody ships":           {"nothing", api.PluginSetRequest{Accept: "x"}},
		"no hash":                         {"probe", api.PluginSetRequest{}},
		"another hash":                    {"probe", api.PluginSetRequest{Accept: strings.Repeat("2", 64)}},
		"a package for a built-in plugin": {"probe", api.PluginSetRequest{Accept: p.hash(), Package: digest}},
		"machines for a built-in plugin":  {"probe", api.PluginSetRequest{Accept: p.hash(), Machines: all}},
		"a setting it does not have":      {"probe", api.PluginSetRequest{Accept: p.hash(), Config: map[string]string{"colour": "red"}}},
		"a package without its digest":    {"pgbackup", api.PluginSetRequest{Accept: v.Manifest.Hash, Machines: all}},
		"a package without machines":      {"pgbackup", api.PluginSetRequest{Accept: v.Manifest.Hash, Package: digest}},
		"a package with another hash":     {"pgbackup", api.PluginSetRequest{Accept: strings.Repeat("3", 64), Package: digest, Machines: all}},
		"a package of another digest":     {"pgbackup", api.PluginSetRequest{Accept: v.Manifest.Hash, Package: strings.Repeat("1", 64), Machines: all}},
		"an image to accept":              {"probe", api.PluginSetRequest{Accept: p.hash(), AcceptImage: "abc"}},
	}
	for what, c := range cases {
		c.req.Enabled = true
		check := p.svc.CheckEnable(ctx, "shop", c.name, c.req)
		_, set := p.svc.Set(ctx, "shop", c.name, c.req, "person")
		if check == nil || set == nil {
			t.Errorf("%s: check %v, set %v", what, check, set)
			continue
		}
		if pointerOf(check) != pointerOf(set) {
			t.Errorf("%s: check names %q, set names %q", what, pointerOf(check), pointerOf(set))
		}
	}
	for _, name := range []string{"probe", "pgbackup"} {
		if enabled, _, _ := p.svc.State("shop", name); enabled || p.svc.Active("shop", name) {
			t.Errorf("%s is on after refusals", name)
		}
	}
	// What would be accepted is accepted, and still nothing changes.
	for _, c := range []struct {
		name string
		req  api.PluginSetRequest
	}{
		{"probe", api.PluginSetRequest{Accept: p.hash()}},
		{"pgbackup", api.PluginSetRequest{Accept: v.Manifest.Hash, Package: digest, Machines: all}},
	} {
		c.req.Enabled = true
		if err := p.svc.CheckEnable(ctx, "shop", c.name, c.req); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if p.svc.Active("shop", c.name) {
			t.Errorf("%s was turned on by a check", c.name)
		}
	}
	if logged := strings.Join(p.changes(), "\n"); strings.Contains(logged, "enable probe") || strings.Contains(logged, "enable pgbackup") {
		t.Errorf("a check wrote to the change log:\n%s", logged)
	}
	// ... and the real call does what the check said it would, with the line of the change log that a plugin turned on afterwards has.
	if _, err := p.svc.Set(ctx, "shop", "probe", api.PluginSetRequest{Enabled: true, Accept: p.hash()}, "person"); err != nil {
		t.Fatal(err)
	}
	if !p.svc.Active("shop", "probe") || !strings.Contains(strings.Join(p.changes(), "\n"), "enable probe person ok") {
		t.Errorf("not on, or not logged:\n%s", strings.Join(p.changes(), "\n"))
	}
	// HasPlugins is what keeps a launched environment from being forgotten with its last machine; turning the plugin off ends it.
	if !p.svc.HasPlugins("shop") || p.svc.HasPlugins("other") {
		t.Errorf("HasPlugins: shop %v, other %v", p.svc.HasPlugins("shop"), p.svc.HasPlugins("other"))
	}
	if _, err := p.svc.Set(ctx, "shop", "probe", api.PluginSetRequest{Enabled: false}, "person"); err != nil {
		t.Fatal(err)
	}
	if p.svc.HasPlugins("shop") {
		t.Error("HasPlugins after the plugin was turned off")
	}
}

// Shipped is what a person reads before the environment exists: the plugins the daemon carries, not the packages somebody installed.
func TestShippedListsTheBuiltInPluginsOnly(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	data, _ := makePackage(t, pkgManifest, goodRootfs())
	p.mustStage(data, "")
	var names []string
	for _, s := range p.svc.Shipped() {
		names = append(names, s.Name)
		if s.Source.Kind != api.PluginSourceBuiltin || s.Manifest.Hash == "" || s.Title == "" {
			t.Errorf("%+v", s)
		}
	}
	if len(names) != 1 || names[0] != "probe" {
		t.Errorf("shipped: %v", names)
	}
	if m, _ := p.svc.Manifest("probe"); m.Hash != p.svc.Shipped()[0].Manifest.Hash {
		t.Error("the hash a launch reads is not the one an environment's plugin shows")
	}
}
