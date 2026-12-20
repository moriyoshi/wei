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

// What the daemon sends for a machine's tailnet membership is what api/openapi.yaml says: every field the contract
// requires is always there (a false value included: a page must not guess from an absent key), and no field is sent
// that the contract does not describe.
func TestTailnetMachineJSONMatchesTheContract(t *testing.T) {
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
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"TailnetMachine", TailnetMachine{Environment: "e", Machine: "m", State: TailnetUp, Node: "n", Assigned: "n-1", IP4: "1", IP6: "2", DNSStatus: "d", Message: "x", EnabledAt: &when, Key: "host", Tailnet: "t.ts.net", Funnel: []TailnetFunnelRule{{}}}, TailnetMachine{}},
		{"TailnetOverview", TailnetOverview{Tailnet: "t", Locked: "on", ServiceError: "x", FunnelForbidden: true, FunnelRequests: []TailnetFunnelAsk{{}}, Problems: []string{}, Machines: []TailnetMachine{}, EnvironmentKeys: []TailnetEnvKey{}, EnvironmentDefaults: []TailnetEnvDefault{}}, TailnetOverview{Problems: []string{}, Machines: []TailnetMachine{}, EnvironmentKeys: []TailnetEnvKey{}, EnvironmentDefaults: []TailnetEnvDefault{}}},
		{"TailnetEnvDefault", TailnetEnvDefault{Environment: "e", SetAt: &when}, TailnetEnvDefault{}},
		{"TailnetSettings", TailnetSettings{}, TailnetSettings{}},
		{"TailnetMembersRequest", TailnetMembersRequest{IncludeFuture: true}, TailnetMembersRequest{}},
		{"TailnetEnvKey", TailnetEnvKey{Environment: "e", AuthKeySet: true, Ephemeral: true, SetAt: &when, Held: true, Tailnet: "t"}, TailnetEnvKey{}},
		{"TailnetEnvKeyRequest", TailnetEnvKeyRequest{AuthKey: "k", Ephemeral: true}, TailnetEnvKeyRequest{}},
		{"TailnetFunnelRequest", TailnetFunnelRequest{MachinePort: 1, ConfirmURL: "u"}, TailnetFunnelRequest{}},
		{"TailnetFunnelRule", TailnetFunnelRule{PublicPort: 443, MachinePort: 1, URL: "u", State: FunnelUp, Message: "m", Source: FunnelByPerson, OpenedAt: &when, OpenedBy: "web"}, TailnetFunnelRule{}},
		{"TailnetFunnelAsk", TailnetFunnelAsk{Environment: "e", Machine: "m", PublicPort: 443, MachinePort: 1, URL: "u", State: FunnelAskPending, Message: "m"}, TailnetFunnelAsk{}},
		{"TailnetFunnelPort", TailnetFunnelPort{Environment: "e", Machine: "m", PublicPort: 443, URL: "u", Notice: "n", Rule: &TailnetFunnelRule{}, Ask: &TailnetFunnelAsk{}}, TailnetFunnelPort{}},
		{"TailnetSpec", TailnetSpec{Funnel: []TailnetFunnelSpec{{}}}, TailnetSpec{}},
		{"TailnetFunnelSpec", TailnetFunnelSpec{PublicPort: 443, MachinePort: 1}, TailnetFunnelSpec{}},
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
