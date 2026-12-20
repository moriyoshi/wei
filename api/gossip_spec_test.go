package api

import (
	"strings"
	"testing"
)

func TestGossipSpecErrors(t *testing.T) {
	synced := []SyncedFolder{{Host: "/h", Guest: "/vagrant"}}
	for _, c := range []struct {
		name    string
		g       GossipSpec
		pointer string // "" none
		reason  string
	}{
		{"nothing", GossipSpec{}, "", ""},
		{"a tree with its notes", GossipSpec{Paths: []GossipPath{{Path: "/srv/app", Notes: []string{"memory", "CLAUDE.md"}, Private: []string{"memory"}}}}, "", ""},
		{"a tree with no notes", GossipSpec{Paths: []GossipPath{{Path: "/srv/app", Notes: []string{"none"}}}}, "", ""},
		{"none with another", GossipSpec{Paths: []GossipPath{{Path: "/srv/app", Notes: []string{"none", "memory"}}}}, "/gossip/paths/0/notes/0", "not a note"},
		{"an unknown note", GossipSpec{Paths: []GossipPath{{Path: "/srv/app", Notes: []string{"diary"}}}}, "/gossip/paths/0/notes/0", "not a note"},
		{"private that is not a note of the tree", GossipSpec{Paths: []GossipPath{{Path: "/srv/app", Notes: []string{"memory"}, Private: []string{"AGENTS.md"}}}}, "/gossip/paths/0/private/0", "not one of"},
		{"a relative path", GossipSpec{Paths: []GossipPath{{Path: "app"}}}, "/gossip/paths/0/path", "absolute"},
		{"a Windows path", GossipSpec{Notes: []GossipNotes{{Path: `C:\Users\x`, Name: "n"}}}, "/gossip/notes/0/path", "absolute"},
		{"an unclean path", GossipSpec{Paths: []GossipPath{{Path: "/srv/../etc"}}}, "/gossip/paths/0/path", "clean"},
		{"the root", GossipSpec{Paths: []GossipPath{{Path: "/"}}}, "/gossip/paths/0/path", "root"},
		{"under a synced folder", GossipSpec{Paths: []GossipPath{{Path: "/vagrant/app"}}}, "/gossip/paths/0/path", "synced from the host"},
		{"a synced folder itself", GossipSpec{Notes: []GossipNotes{{Path: "/vagrant", Name: "n"}}}, "/gossip/notes/0/path", "synced from the host"},
		{"next to a synced folder", GossipSpec{Paths: []GossipPath{{Path: "/vagrant2/app"}}}, "", ""},
		{"a bad name", GossipSpec{Notes: []GossipNotes{{Path: "/srv/n", Name: "a b"}}}, "/gossip/notes/0/name", "not a name"},
		{"a name twice", GossipSpec{Paths: []GossipPath{{Path: "/srv/app"}, {Path: "/opt/app"}}}, "/gossip/paths/1/name", "already used"},
		{"a name that is a tree's", GossipSpec{Paths: []GossipPath{{Path: "/srv/app"}}, Notes: []GossipNotes{{Path: "/srv/n", Name: "app"}}}, "/gossip/notes/0/name", "already used"},
		{"interval with nothing to gather", GossipSpec{Gather: GossipGatherInterval}, "/gossip/gather", "nothing to gather"},
		{"an interval for a manual gather", GossipSpec{IntervalSeconds: 60}, "/gossip/interval_seconds", "only for"},
		{"provision is not built", GossipSpec{Gather: "provision", Paths: []GossipPath{{Path: "/srv/app"}}}, "/gossip/gather", "provision"},
		{"too many", GossipSpec{Paths: make([]GossipPath, MaxGossipPaths+1)}, "/gossip", "at most"},
	} {
		m := &MachineSpec{Name: "web", Gossip: &c.g, SyncedFolders: synced}
		errs := GossipSpecErrors(m, "/machines/0")
		if c.pointer == "" {
			if len(errs) != 0 {
				t.Errorf("%s: %v", c.name, errs)
			}
			continue
		}
		hit := false
		for _, e := range errs {
			if e.Pointer == "/machines/0"+c.pointer && strings.Contains(e.Reason, c.reason) {
				hit = true
			}
		}
		if !hit {
			t.Errorf("%s: want %s (%q) in %v", c.name, c.pointer, c.reason, errs)
		}
	}
	if GossipSpecErrors(&MachineSpec{Name: "web"}, "/machines/0") != nil {
		t.Error("a machine with no gossip has errors")
	}
}

// The whole machine spec is refused with the field named, and the reserved machine names are refused at the name.
func TestAMachineSpecWithBadGossipIsRefused(t *testing.T) {
	base := func(m MachineSpec) EnvironmentSpec {
		return EnvironmentSpec{ProjectPath: "/p", Owner: Owner{UID: 1000, GID: 1000}, Machines: []MachineSpec{m}}
	}
	m := NewMachineSpec("web", "images:debian/13/cloud")
	m.Gossip = &GossipSpec{Paths: []GossipPath{{Path: "/vagrant/x"}}}
	m.SyncedFolders = []SyncedFolder{{Host: "/h", Guest: "/vagrant"}}
	errs := ValidateSpec(base(m), SpecOptions{}).Error()
	if !strings.Contains(errs, "/machines/0/gossip/paths/0/path") {
		t.Errorf("%s", errs)
	}
	for _, n := range GossipPseudoMachines {
		errs := ValidateSpec(base(NewMachineSpec(Name(n), "images:debian/13/cloud")), SpecOptions{}).Error()
		if !strings.Contains(errs, "/machines/0/name") {
			t.Errorf("a machine called %s: %s", n, errs)
		}
	}
}

func TestGossipConfigFor(t *testing.T) {
	c := GossipConfigFor(&MachineSpec{Name: "web"})
	if c.Machine != "web" || c.Gather != GossipGatherManual || c.Paths == nil || c.Notes == nil || c.Skip == nil || c.IntervalSeconds != 0 {
		t.Errorf("%+v", c)
	}
	c = GossipConfigFor(&MachineSpec{Name: "web", Gossip: &GossipSpec{Gather: GossipGatherInterval, Paths: []GossipPath{{Path: "/srv/app"}}}, SyncedFolders: []SyncedFolder{{Host: "/h", Guest: "/vagrant/"}}})
	if c.Gather != GossipGatherInterval || c.IntervalSeconds != GossipDefaultInterval || len(c.Paths) != 1 || len(c.Skip) != 1 || c.Skip[0] != "/vagrant" {
		t.Errorf("%+v", c)
	}
	p := GossipPath{Path: "/srv/my-app", Private: []string{"memory"}}
	if p.TreeName() != "my-app" || !p.IsPrivate("memory") || p.IsPrivate("CLAUDE.md") || len(p.NotesOf()) != 3 {
		t.Errorf("%+v %v", p, p.NotesOf())
	}
	if n := (GossipPath{Path: "/x", Notes: []string{"none"}}).NotesOf(); len(n) != 0 {
		t.Errorf("none gives %v", n)
	}
}
