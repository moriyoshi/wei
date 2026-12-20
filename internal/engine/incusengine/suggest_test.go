package incusengine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/engine"
)

// A box suggests plugins (.agents/docs/design/box-plugin-suggestions.md): what a person said is kept with the daemon's state (never on an image,
// which may be the person's own), survives a restart, goes with the box's last name, and replaces what the catalog entry says.

func boxIDOf(t *testing.T, r *rig, name string) string {
	t.Helper()
	bs, err := r.eng.ListBoxes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bs {
		if string(b.Name) == name {
			return b.ID
		}
	}
	t.Fatalf("no box %s in %+v", name, bs)
	return ""
}

func suggestsOf(t *testing.T, r *rig, name string) []string {
	t.Helper()
	bs, _ := r.eng.ListBoxes(context.Background())
	for _, b := range bs {
		if string(b.Name) == name {
			return b.SuggestedPlugins
		}
	}
	t.Fatalf("no box %s", name)
	return nil
}

func TestABoxKeepsWhatItSuggestsAcrossRestartsAndChanges(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud", SuggestedPlugins: []string{"certs", "gossip"}}))
	if got := suggestsOf(t, r, "images:debian/13/cloud"); !slices.Equal(got, []string{"certs", "gossip"}) {
		t.Fatalf("%v", got)
	}
	// Nothing is written on the image: its properties are the box's own.
	imgs, err := r.inc.ListImages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, img := range imgs {
		for k, v := range img.Properties {
			if strings.Contains(k, "suggest") || strings.Contains(v, "certs") {
				t.Errorf("the image carries %s=%s", k, v)
			}
		}
	}
	r.restart()
	if got := suggestsOf(t, r, "images:debian/13/cloud"); !slices.Equal(got, []string{"certs", "gossip"}) {
		t.Fatalf("after a restart: %v", got)
	}
	id := boxIDOf(t, r, "images:debian/13/cloud")
	b, err := r.eng.SetBoxSuggestedPlugins(ctx, id, []string{"gossip"})
	if err != nil || !slices.Equal(b.SuggestedPlugins, []string{"gossip"}) || b.ID != id {
		t.Fatalf("%+v %v", b, err)
	}
	// An empty list says none, and a box with none says nothing at all.
	if b, err := r.eng.SetBoxSuggestedPlugins(ctx, id, nil); err != nil || b.SuggestedPlugins != nil {
		t.Fatalf("%+v %v", b, err)
	}
	if _, err := r.eng.SetBoxSuggestedPlugins(ctx, "0123456789ab", []string{"certs"}); err == nil {
		t.Error("changed the suggestions of a box that is not there")
	} else if ee := new(engine.Error); !errors.As(err, &ee) || ee.Kind != engine.KindNotFound {
		t.Errorf("%v", err)
	}
	// The same box added again with force and no list keeps the one it had; with a list, replaces it.
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud", Force: true, SuggestedPlugins: []string{"certs"}}))
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud", Force: true}))
	if got := suggestsOf(t, r, "images:debian/13/cloud"); !slices.Equal(got, []string{"certs"}) {
		t.Fatalf("a force add with no list: %v", got)
	}
	// Removing the box forgets what it suggested: the same name added again starts with nothing.
	r.ok(r.eng.RemoveBox(ctx, boxIDOf(t, r, "images:debian/13/cloud")))
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud"}))
	if got := suggestsOf(t, r, "images:debian/13/cloud"); got != nil {
		t.Fatalf("a removed box left its suggestions: %v", got)
	}
	if said, _ := r.st.BoxSuggestions(); len(said) != 0 {
		t.Errorf("%v", said)
	}
}

func TestACatalogBoxSuggestsWhatItsEntrySaysUntilAPersonSaysOtherwise(t *testing.T) {
	e, ps := catalog.Parse([]byte(demoYAML("1", "echo hi")+"suggested_plugins: [certs]\n"), "demo")
	if e == nil {
		t.Fatalf("%v", ps)
	}
	r, _ := catRig(t, catalog.NewSet(e))
	ctx := context.Background()
	en, err := r.eng.ListCatalog(ctx, false)
	if err != nil || len(en) == 0 {
		t.Fatalf("%v %v", en, err)
	}
	var seen bool
	for _, x := range en {
		if x.Name == "demo" {
			seen = true
			if !slices.Equal(x.SuggestedPlugins, []string{"certs"}) {
				t.Errorf("the entry's own list is in the catalog: %v", x.SuggestedPlugins)
			}
		}
	}
	if !seen {
		t.Fatal("no demo entry")
	}
	r.ok(r.eng.CreateCatalogBox(ctx, catReq(false)))
	b, ok := r.boxNamed("wei/demo", "1", api.MachineContainer)
	if !ok || !slices.Equal(b.SuggestedPlugins, []string{"certs"}) {
		t.Fatalf("%+v %v", b, ok)
	}
	// A person's list replaces the entry's; an empty one says none.
	if got, err := r.eng.SetBoxSuggestedPlugins(ctx, b.ID, []string{"gossip"}); err != nil || !slices.Equal(got.SuggestedPlugins, []string{"gossip"}) {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := r.eng.SetBoxSuggestedPlugins(ctx, b.ID, []string{}); err != nil || got.SuggestedPlugins != nil {
		t.Fatalf("%+v %v", got, err)
	}
	// Building the box again does not bring the entry's suggestion back over the person's word.
	r.ok(r.eng.CreateCatalogBox(ctx, catReq(true)))
	if b, _ := r.boxNamed("wei/demo", "1", api.MachineContainer); b.SuggestedPlugins != nil {
		t.Errorf("%v", b.SuggestedPlugins)
	}
}

// A damaged file of suggestions never stops the boxes from being listed.
func TestADamagedSuggestionsFileDoesNotHideTheBoxes(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.ok(r.eng.AddBox(ctx, api.BoxAdd{Name: "images:debian/13/cloud", SuggestedPlugins: []string{"certs"}}))
	if err := os.WriteFile(filepath.Join(r.st.Root(), "box-plugins.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	bs, err := r.eng.ListBoxes(ctx)
	if err != nil || len(bs) != 1 || bs[0].SuggestedPlugins != nil {
		t.Fatalf("%+v %v", bs, err)
	}
}
