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

// What the daemon sends for introspection is what api/openapi.yaml says (as for the ssh-agent: see sshagent_contract_test.go).
func TestIntrospectionJSONMatchesTheContract(t *testing.T) {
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
	when := time.Unix(0, 0)
	grant := IntrospectionGrant{Tool: "observe", Scope: IntrospectMachines, Machines: []Name{"db"}}
	endpoint := IntrospectionEndpoint{On: true, Origin: "person", State: "connected", Reason: "r", Socket: "/s"}
	entry := IntrospectionLogEntry{Time: when, Environment: "e", Machine: "m", Method: "tools/call", Tool: "t", Scope: "self", Result: "ok", Detail: "d", Ms: 1, InBytes: 1, OutBytes: 1}
	on := true
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"IntrospectionGrant", grant, IntrospectionGrant{}},
		{"IntrospectionSpec", IntrospectionSpec{Endpoint: &on, Requests: []IntrospectionGrant{grant}}, IntrospectionSpec{}},
		{"IntrospectionGrantEntry", IntrospectionGrantEntry{Tool: "t", Scope: IntrospectSelf, Machines: []string{"m"}, Origin: "person", By: "web", At: when, Tools: []string{"t"}, Capped: "c"}, IntrospectionGrantEntry{}},
		{"IntrospectionProposal", IntrospectionProposal{ID: "ip_1", Tool: "t", Scope: IntrospectSelf, Machines: []string{"m"}, State: ProposalPending, Problem: "p"}, IntrospectionProposal{}},
		{"IntrospectionEndpoint", endpoint, IntrospectionEndpoint{}},
		{"IntrospectionCounters", IntrospectionCounters{Calls: 1, Refused: 1, Errors: 1, LastAt: when}, IntrospectionCounters{}},
		{"IntrospectionMachine", IntrospectionMachine{Environment: "e", Machine: "m", Endpoint: endpoint, Grants: []IntrospectionGrantEntry{}, Proposals: []IntrospectionProposal{}}, IntrospectionMachine{}},
		{"IntrospectionEndpointRequest", IntrospectionEndpointRequest{Enabled: &on}, IntrospectionEndpointRequest{}},
		{"IntrospectionProposalDecision", IntrospectionProposalDecision{Decision: "adopt", ID: "x"}, IntrospectionProposalDecision{}},
		{"IntrospectionGroup", IntrospectionGroup{Name: "n", Description: "d", Acting: true, MaxScope: IntrospectSelf, Tools: []string{"t"}}, IntrospectionGroup{}},
		{"IntrospectionNever", IntrospectionNever{Match: "m", Prefix: true, Reason: "r"}, IntrospectionNever{}},
		{"IntrospectionMachineSummary", IntrospectionMachineSummary{Environment: "e", Machine: "m", Endpoint: endpoint, Grants: 1, Proposals: 1}, IntrospectionMachineSummary{}},
		{"IntrospectionOverview", IntrospectionOverview{Enabled: true, SpecPolicy: "propose", AllowTools: []string{"t"}, MaxScope: IntrospectSelf, Groups: []IntrospectionGroup{}, NeverGrantable: []IntrospectionNever{}, Machines: []IntrospectionMachineSummary{}}, IntrospectionOverview{}},
		{"IntrospectionLogEntry", entry, IntrospectionLogEntry{}},
		{"IntrospectionLog", IntrospectionLog{Entries: []IntrospectionLogEntry{entry}}, IntrospectionLog{Entries: []IntrospectionLogEntry{}}},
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
		zero := keys(c.zero)
		for _, r := range sch.Required {
			if !slices.Contains(zero, r) {
				t.Errorf("%s: the contract requires %q but a zero value does not send it (omitempty?): sent %v", c.schema, r, zero)
			}
		}
		for _, k := range keys(c.full) {
			if _, ok := sch.Properties[k]; !ok {
				t.Errorf("%s: %q is sent but the contract does not describe it", c.schema, k)
			}
		}
		for p := range sch.Properties {
			if !slices.Contains(keys(c.full), p) {
				t.Errorf("%s: the contract describes %q but a full value never sends it", c.schema, p)
			}
		}
	}
}
