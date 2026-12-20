package incusengine

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
)

// A set with the demo entry that is a box for machines and the image of the plugin certs.
func pluginImageSet(t *testing.T) *catalog.Set {
	t.Helper()
	text := strings.Replace(demoYAML("1", "echo hi"), "type: [container, vm]", "type: container\nplugin_image: certs", 1)
	text = strings.Replace(text, "name: demo", "name: demo-image", 1)
	e, ps := catalog.Parse([]byte(text), "demo-image")
	if e == nil {
		t.Fatal(ps)
	}
	b, ps := catalog.Parse([]byte(demoYAML("1", "echo hi")), "demo")
	if b == nil {
		t.Fatal(ps)
	}
	return catalog.NewSet(e, b)
}

// A plugin whose image is a box of the catalogue: the box is found by the alias of its entry (no network), described as the checks need it, and
// the container is made from the fingerprint that the daemon pinned, with no profile and no network card, and it passes what the daemon asks
// of a plugin's container.
func TestAPluginContainerIsMadeFromTheBoxThatWasPinned(t *testing.T) {
	r, _ := catRig(t, pluginImageSet(t))
	ctx := context.Background()
	if _, err := r.eng.PluginBoxFind(ctx, "demo"); err == nil || !strings.Contains(err.Error(), "not the image of a plugin") {
		t.Fatalf("an entry that is a box for machines is not a plugin's image: %v", err)
	}
	if _, err := r.eng.PluginBoxFind(ctx, "nothing"); err == nil {
		t.Fatal("an entry that is not there")
	}
	got, err := r.eng.PluginBoxFind(ctx, "demo-image")
	if err != nil || got.Built {
		t.Fatalf("no box is built yet: %+v %v", got, err)
	}
	en, _ := r.eng.catalogSet().Get("demo-image")
	fp := strings.Repeat("ab", 32)
	r.inc.SeedImage(fp, box.LocalAlias(en.BoxName(), en.Default().Version, api.MachineContainer), "container",
		map[string]string{imagecheck.PropPluginImage: "certs", imagecheck.PropRecipe: "r1"})
	got, err = r.eng.PluginBoxFind(ctx, "demo-image")
	if err != nil || !got.Built || got.Image.Fingerprint != fp || got.Image.Type != "container" || got.Image.Properties[imagecheck.PropRecipe] != "r1" {
		t.Fatalf("%+v %v", got, err)
	}
	m := pluginMake("lab", true, "h1")
	m.Image, m.Box = engine.PluginImage{}, &engine.PluginBoxRef{Fingerprint: fp}
	pi, err := r.eng.PluginEnsure(ctx, m)
	if err != nil || !pi.Running {
		t.Fatalf("%+v %v", pi, err)
	}
	in, ok := r.inc.Instance(machine.PluginInstanceName("lab", "certs"))
	if !ok || in.Config["volatile.base_image"] != fp || len(in.Profiles) != 0 {
		t.Fatalf("%+v %v", in, ok)
	}
	for dn, d := range in.ExpandedDevices {
		if d["type"] == "nic" {
			t.Errorf("a network card: %s", dn)
		}
	}
	// A box that is not in the store is a refusal, and nothing is left.
	m2 := pluginMake("lab2", true, "h1")
	m2.Image, m2.Box = engine.PluginImage{}, &engine.PluginBoxRef{Fingerprint: strings.Repeat("cd", 32)}
	if _, err := r.eng.PluginEnsure(ctx, m2); err == nil {
		t.Fatal("a box that is not there")
	}
	if _, ok := r.inc.Instance(machine.PluginInstanceName("lab2", "certs")); ok {
		t.Error("a refused container was left")
	}
}

// The image of a plugin is not a box for machines: a machine that names it is refused, naming the field, and it is the entry that says whose.
func TestTheImageOfAPluginIsNotABoxForMachines(t *testing.T) {
	r, _ := catRig(t, pluginImageSet(t))
	spec := api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1000, GID: 1000}, Machines: []api.MachineSpec{
		machineSpec("a", func(m *api.MachineSpec) { m.Box = "wei/demo-image" })}}
	_, err := r.eng.PutEnvironment(context.Background(), "e", spec)
	ee, ok := engine.AsError(err)
	if !ok || ee.Kind != engine.KindInvalid || len(ee.Fields) != 1 || ee.Fields[0].Pointer != "/machines/0/box" || !strings.Contains(ee.Fields[0].Reason, "plugin certs") {
		t.Fatalf("%#v", err)
	}
	spec.Machines[0].Box = "wei/demo"
	if _, err := r.eng.PutEnvironment(context.Background(), "e", spec); err != nil {
		t.Fatalf("a box that is not a plugin's image: %v", err)
	}
}

// The catalogue lists the image of a plugin with the plugin that uses it, so that nobody offers it for a machine.
func TestTheCatalogListsWhoseImageABoxIs(t *testing.T) {
	r, _ := catRig(t, pluginImageSet(t))
	list, err := r.eng.ListCatalog(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range list {
		got[e.Name] = e.PluginImage
	}
	if got["demo-image"] != "certs" || got["demo"] != "" {
		t.Fatalf("%v", got)
	}
}
