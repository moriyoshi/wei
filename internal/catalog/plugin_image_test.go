package catalog

import (
	"strings"
	"testing"
)

func pluginImage(name string) string {
	return strings.Replace(goodEntry, "type: container", "type: container\nplugin_image: "+name, 1)
}

func TestAPluginImageEntryLoadsAndIsMarked(t *testing.T) {
	e := mustParse(t, pluginImage("gossip"), "demo")
	if e.PluginImage != "gossip" {
		t.Fatalf("%q", e.PluginImage)
	}
	if got := PluginImageRefusal(e); !strings.Contains(got, "plugin gossip") || !strings.Contains(got, "wei/demo") {
		t.Fatalf("a plugin's image is not a box for machines, and the refusal says whose: %q", got)
	}
	if got := PluginImageRefusal(mustParse(t, goodEntry, "demo")); got != "" {
		t.Fatalf("a box for machines is not refused: %q", got)
	}
}

func TestAPluginImageIsInTheRecipeHashAndOnlyThen(t *testing.T) {
	hash := func(text string) string {
		p, err := mustParse(t, text, "demo").Plan("", "", "amd64")
		if err != nil {
			t.Fatal(err)
		}
		return p.RecipeHash
	}
	if hash(goodEntry) == hash(pluginImage("gossip")) {
		t.Error("the plugin the box is the image of is part of what it is")
	}
	if hash(pluginImage("gossip")) == hash(pluginImage("other")) {
		t.Error("another plugin is another image")
	}
	if a, b := hash(pluginImage("gossip")), hash(pluginImage("gossip")); a != b {
		t.Error("not stable")
	}
}

func TestAPluginImageRefusalsNameTheField(t *testing.T) {
	for _, c := range []struct {
		name, text, pointer string
	}{
		{"not a plugin name", pluginImage("Gossip"), "/plugin_image"},
		{"a path", pluginImage("../gossip"), "/plugin_image"},
		{"too long", pluginImage(strings.Repeat("a", 80)), "/plugin_image"},
		{"a virtual machine", strings.Replace(pluginImage("gossip"), "type: container", "type: vm", 1), "/type"},
		{"either type", strings.Replace(pluginImage("gossip"), "type: container", "type: [container, vm]", 1), "/type"},
		{"a service", pluginImage("gossip") + "\nservice:\n  ports: [{name: x, port: 1}]\n", "/service"},
		{"a grant", pluginImage("gossip") + "\ngrants: [nesting]\n", "/grants"},
		{"a block, not a name", strings.Replace(goodEntry, "type: container", "type: container\nplugin_image: {name: gossip}", 1), ""},
		{"a list", strings.Replace(goodEntry, "type: container", "type: container\nplugin_image: [gossip]", 1), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ps := Parse([]byte(c.text), "demo")
			if e != nil {
				t.Fatalf("taken")
			}
			for _, p := range ps {
				if strings.HasPrefix(p.Pointer, c.pointer) && (c.pointer != "" || strings.Contains(p.Reason, "cannot unmarshal")) {
					return
				}
			}
			t.Fatalf("want %s; got %v", c.pointer, ps)
		})
	}
}

// An administrator's entry is not the image of a plugin: it is refused, naming the field and the file, and the others load.
func TestAnAdministratorsEntryMayNotBeAPluginImage(t *testing.T) {
	dir := writeTeam(t, map[string]string{
		"good.yaml":         named("good"),
		"mine.yaml":         strings.Replace(named("mine"), "type: container", "type: container\nplugin_image: certs", 1),
		"folder/entry.yaml": strings.Replace(named("folder"), "type: container", "type: container\nplugin_image: gossip", 1),
	})
	s := WithTeam(dir)
	if _, ok := s.Get("catalog/good"); !ok {
		t.Fatal("the good entry loads")
	}
	for _, n := range []string{"catalog/mine", "catalog/folder"} {
		if _, ok := s.Get(n); ok {
			t.Errorf("%s is the image of a plugin and an administrator's", n)
		}
	}
	found := map[string]bool{}
	for _, p := range s.Problems() {
		if p.Pointer == "/plugin_image" && strings.Contains(p.Reason, "built-in") {
			found[p.Path] = true
			if got := p.Error(); !strings.Contains(got, "/plugin_image") || !strings.HasPrefix(got, dir) {
				t.Errorf("the refusal names the file and the field: %s", got)
			}
		}
	}
	if !found["mine.yaml"] || !found["folder/entry.yaml"] {
		t.Errorf("%v (all: %v)", found, s.Problems())
	}
}

func TestTheBuiltInPluginImages(t *testing.T) {
	e, ok := Builtin().Get("gossip-image")
	if !ok {
		t.Fatalf("no gossip-image: %v", Builtin().Problems())
	}
	if e.PluginImage != "gossip" || e.BoxName() != "wei/gossip-image" {
		t.Fatalf("%+v", e)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		if _, err := e.Plan("", "", arch); err != nil {
			t.Errorf("%s: %v", arch, err)
		}
	}
	// What is not a plugin's image has no plugin_image.
	for _, n := range []string{"base", "postgres"} {
		if b, _ := Builtin().Get(n); b.PluginImage != "" {
			t.Errorf("%s", n)
		}
	}
}

func FuzzParsePluginImage(f *testing.F) {
	f.Add("gossip")
	f.Add("")
	f.Add("{name: gossip}")
	f.Add("[a, b]")
	f.Add("\"" + strings.Repeat("a", 100) + "\"")
	f.Add("Gossip")
	f.Add("a/../b")
	f.Add("null")
	f.Add("&x gossip")
	f.Fuzz(func(t *testing.T, v string) {
		if len(v) > 512 {
			return
		}
		text := strings.Replace(goodEntry, "type: container", "type: container\nplugin_image: "+v, 1)
		e, ps := Parse([]byte(text), "demo")
		if e == nil {
			if len(ps) == 0 {
				t.Fatal("refused with no problem")
			}
			return
		}
		// What is taken is a plugin name or nothing, and the refusal for machines agrees.
		if e.PluginImage != "" && (len(e.PluginImage) > 40 || strings.ContainsAny(e.PluginImage, "/ .\\\n")) {
			t.Fatalf("taken: %q", e.PluginImage)
		}
		if (PluginImageRefusal(e) != "") != (e.PluginImage != "") {
			t.Fatalf("%q", e.PluginImage)
		}
	})
}
