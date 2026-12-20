package api

import (
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// What the Gossip plugin answers is what api/openapi.yaml says (the same comparison as for plugins).
func TestGossipJSONMatchesTheContract(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string                  `yaml:"required"`
				Properties map[string]map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	when := time.Unix(0, 0).UTC()
	ref := GossipRef{Ref: "refs/heads/main", Commit: strings.Repeat("a", 40), Author: "a", Time: when, Subject: "s"}
	mach := GossipMachine{Machine: "web", Refs: []GossipRef{ref}}
	leaf := GossipLeaf{State: GossipLeafOK, Name: "gossip.e.wei.internal", Serial: "01", NotBefore: &when, NotAfter: &when, Error: "e"}
	commit := GossipCommit{Commit: strings.Repeat("a", 40), Author: "a", Time: when, Subject: "s"}
	exp := GossipExport{State: GossipExportOK, Refs: 1, UpdatedAt: &when, Error: "e"}
	inbox := GossipInboxStatus{Machine: "web", Bundles: 1, LastAt: &when, LastError: "e"}
	mount := GossipMountState{Export: exp, Inboxes: []GossipInboxStatus{inbox}}
	path := GossipPath{Path: "/srv/app", Name: "app", Notes: []string{GossipNoteMemory}, Private: []string{GossipNoteMemory}}
	note := GossipNotes{Path: "/home/dev/notes", Name: "notes", Private: true}
	res := GossipBundleResult{Name: "a.bundle", State: GossipBundleAccepted, Refs: []string{"refs/heads/main"}, Reason: "r"}
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"GossipRef", ref, GossipRef{}},
		{"GossipMachine", mach, GossipMachine{Refs: []GossipRef{}}},
		{"GossipLeaf", leaf, GossipLeaf{}},
		{"GossipStatus", GossipStatus{Name: "n", MeURL: "https://n:8418/me.git", AllURL: "https://n:8418/all.git", Port: 8418, Leaf: leaf, Machines: []GossipMachine{mach}, Refs: 1, Bytes: 1, Truncated: true, Mount: &mount}, GossipStatus{Machines: []GossipMachine{}}},
		{"GossipCommit", commit, GossipCommit{}},
		{"GossipLog", GossipLog{Machine: "m", Ref: "r", Commits: []GossipCommit{commit}, Truncated: true}, GossipLog{Commits: []GossipCommit{}}},
		{"GossipDiff", GossipDiff{Machine: "m", Ref: "r", BaseMachine: "b", BaseRef: "r", Commit: "c", Diff: "d", Truncated: true}, GossipDiff{}},
		{"GossipSetup", GossipSetup{Name: "n", Machine: "m", Root: "r", Transport: GossipMount, Export: "/e", Inbox: "/i"}, GossipSetup{}},
		{"GossipMount", mount, GossipMountState{Inboxes: []GossipInboxStatus{}}},
		{"GossipIntake", GossipIntake{Machine: "m", Bundles: []GossipBundleResult{res}, UpdatedExport: true}, GossipIntake{Bundles: []GossipBundleResult{}}},
		{"GossipSpec", GossipSpec{Transport: GossipMount, Gather: GossipGatherInterval, IntervalSeconds: 60, Paths: []GossipPath{path}, Notes: []GossipNotes{note}}, GossipSpec{}},
		{"GossipPath", path, GossipPath{Path: "/srv"}},
		{"GossipNotes", note, GossipNotes{Path: "/srv", Name: "n"}},
		{"GossipMachineConfig", GossipMachineConfig{Machine: "web", Gather: GossipGatherManual, IntervalSeconds: 1, Paths: []GossipPath{path}, Notes: []GossipNotes{note}, Skip: []string{"/vagrant"}}, GossipMachineConfig{Paths: []GossipPath{}, Notes: []GossipNotes{}, Skip: []string{}}},
		{"GossipNotesResult", GossipNotesResult{Commit: "c", Changed: true, Sources: []GossipNotesSource{{Machine: "web", Source: "app/memory", Commit: "c"}}, Skipped: []string{"x"}}, GossipNotesResult{Sources: []GossipNotesSource{}}},
	} {
		sch, ok := doc.Components.Schemas[c.schema]
		if !ok {
			t.Fatalf("the contract has no schema %s", c.schema)
		}
		keys := func(v any) []string {
			b, _ := json.Marshal(v)
			var m map[string]json.RawMessage
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			var ks []string
			for k := range m {
				ks = append(ks, k)
			}
			sort.Strings(ks)
			return ks
		}
		zero, full := keys(c.zero), keys(c.full)
		for _, r := range sch.Required {
			if !slices.Contains(zero, r) {
				t.Errorf("%s: the contract requires %q but a zero value does not send it: sent %v", c.schema, r, zero)
			}
		}
		for _, k := range full {
			if _, ok := sch.Properties[k]; !ok {
				t.Errorf("%s: %q is sent but the contract does not describe it", c.schema, k)
			}
		}
		for p := range sch.Properties {
			if !slices.Contains(full, p) {
				t.Errorf("%s: the contract describes %q but a full value never sends it", c.schema, p)
			}
		}
	}
}

// A machine can't be named for a plugin the daemon ships: the plugin's service name in the zone would be the machine's.
func TestFirstPartyPluginNamesAreReservedAsMachineNames(t *testing.T) {
	check := func(name string) FieldErrors {
		var got FieldErrors
		for _, e := range ValidateSpec(EnvironmentSpec{Machines: []MachineSpec{{Name: Name(name), Box: "images:debian/13"}}}, SpecOptions{}) {
			if e.Pointer == "/machines/0/name" {
				got = append(got, e)
			}
		}
		return got
	}
	for _, n := range FirstPartyPluginNames {
		if len(check(n)) == 0 {
			t.Errorf("a machine called %q is accepted", n)
		}
		if len(check(strings.ToUpper(n))) == 0 {
			t.Errorf("a machine called %q is accepted", strings.ToUpper(n))
		}
	}
	if got := check("gossip2"); len(got) != 0 {
		t.Errorf("gossip2 is refused: %v", got)
	}
}

// A machine can use the shared mount only when it is a container whose name leaves room for its inbox volume's name: a virtual machine (a Windows
// machine is one) and a name that is too long are refused at the spec, naming the field.
func TestTheSharedMountIsRefusedForWhatCantHaveIt(t *testing.T) {
	check := func(m MachineSpec) FieldErrors {
		var got FieldErrors
		for _, e := range ValidateSpec(EnvironmentSpec{Machines: []MachineSpec{m}}, SpecOptions{}) {
			if strings.HasPrefix(e.Pointer, "/machines/0/gossip") {
				got = append(got, e)
			}
		}
		return got
	}
	mount := &GossipSpec{Transport: GossipMount}
	if got := check(MachineSpec{Name: "web", Box: "images:debian/13", Gossip: mount}); len(got) != 0 {
		t.Errorf("a container: %v", got)
	}
	if got := check(MachineSpec{Name: "web", Box: "images:debian/13", Type: MachineVM, Gossip: &GossipSpec{Transport: GossipHTTPS}}); len(got) != 0 {
		t.Errorf("a VM on https: %v", got)
	}
	got := check(MachineSpec{Name: "web", Box: "images:debian/13", Type: MachineVM, Gossip: mount})
	if len(got) != 1 || got[0].Pointer != "/machines/0/gossip/transport" || !strings.Contains(got[0].Reason, "containers") {
		t.Errorf("a VM: %v", got)
	}
	long := Name(strings.Repeat("m", MaxGossipMountMachineName+1))
	if got := check(MachineSpec{Name: long, Box: "images:debian/13", Gossip: mount}); len(got) != 1 || !strings.Contains(got[0].Reason, "name") {
		t.Errorf("a long name: %v", got)
	}
	if got := check(MachineSpec{Name: Name(strings.Repeat("m", MaxGossipMountMachineName)), Box: "images:debian/13", Gossip: mount}); len(got) != 0 {
		t.Errorf("the longest name: %v", got)
	}
	if got := check(MachineSpec{Name: "web", Box: "images:debian/13", Gossip: &GossipSpec{Transport: "ftp"}}); len(got) != 1 || !strings.Contains(got[0].Reason, "one of") {
		t.Errorf("a transport that is not one: %v", got)
	}
}

func TestGossipRepoURL(t *testing.T) {
	for _, c := range []struct {
		port int
		repo string
		want string
	}{
		{0, GossipMeRepo, "https://gossip.shop.wei.internal:8418/me.git"},
		{8418, GossipAllRepo, "https://gossip.shop.wei.internal:8418/all.git"},
		{9000, GossipMeRepo, "https://gossip.shop.wei.internal:9000/me.git"},
	} {
		if got := GossipRepoURL("gossip.shop.wei.internal", c.port, c.repo); got != c.want {
			t.Errorf("%d %s: %s", c.port, c.repo, got)
		}
	}
}
