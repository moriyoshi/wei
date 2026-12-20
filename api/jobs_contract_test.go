package api

import (
	"encoding/json"
	"os"
	"slices"
	"sort"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// What the jobs plugin answers and takes is what api/openapi.yaml says (the same comparison as for Gossip).
func TestJobsJSONMatchesTheContract(t *testing.T) {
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
	job := Job{ID: "0123abcd", Machine: "web", Name: "n", Slot: JobKindHeavy, State: JobQueued, Source: JobSourceAgent, Position: 1, MemoryMiB: 1, CPUs: 1, Moved: true,
		QueuedAt: when, StartedAt: &when, ExpiresAt: &when, WaitedSecs: 1, Mine: true}
	slots := JobSlots{Kind: JobKindLight, Total: 1, Used: 1}
	mem := JobMemory{BudgetMiB: 1, UsedMiB: 1, HostMiB: 1, Source: JobBudgetHost}
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"Job", job, Job{}},
		{"JobSlots", slots, JobSlots{}},
		{"JobMemory", mem, JobMemory{}},
		{"JobsStatus", JobsStatus{Slots: []JobSlots{slots}, Memory: mem, Jobs: []Job{job}, HeartbeatSeconds: 15}, JobsStatus{}},
		{"JobAcquireRequest", JobAcquireRequest{Name: "n", Slot: JobKindHeavy, MemoryMiB: 1, CPUs: 1, HoldSeconds: 1}, JobAcquireRequest{}},
		{"JobTicket", JobTicket{ID: "x", State: JobQueued, Position: 1, HeartbeatSeconds: 15, ExpiresAt: &when, Reason: "r"}, JobTicket{}},
		{"JobIDRequest", JobIDRequest{ID: "x"}, JobIDRequest{}},
		{"JobMoveRequest", JobMoveRequest{ID: "x", First: true, Before: "y"}, JobMoveRequest{}},
		{"JobReleased", JobReleased{ID: "x", Released: true}, JobReleased{}},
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

func TestCheckJobIDAndTheRequestsValidation(t *testing.T) {
	for _, ok := range []string{"0123abcd", "0123abcd4567"} {
		if CheckJobID(ok) != nil {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "abc", "0123ABCD", "0123abcg", "0123abcd45678"} {
		if CheckJobID(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if errs := (JobAcquireRequest{Slot: "x", MemoryMiB: -1}).Validate(); len(errs) != 2 || errs[0].Pointer != "/slot" || errs[1].Pointer != "/memory_mib" {
		t.Errorf("%+v", errs)
	}
}
