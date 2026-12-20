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

// What the daemon sends for the ssh-agent feature is what api/openapi.yaml says (as for the tailnet: see
// tailnet_contract_test.go).
func TestSSHAgentJSONMatchesTheContract(t *testing.T) {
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
	prog := &SSHAgentProgram{Name: "ssh", PID: 1, User: "u"}
	purpose := SSHAgentPurpose{Kind: "userauth", User: "u", HostFingerprint: "f", HostType: "t", HostNames: []string{"h"}, Namespace: "git", Digest: "d"}
	asked := SSHAgentAsked{ID: "sa_1", Environment: "e", Machine: "m", State: "waiting", Key: SSHAgentKey{Fingerprint: "f", Type: "t", Comment: "c"}, Purpose: purpose, Program: prog,
		Attempts: 1, CreatedAt: when, LastAt: when, ExpiresAt: when, DecidedBy: "web", Scope: "once"}
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"SSHAgentSpec", SSHAgentSpec{Keys: []string{"k"}, Hosts: []string{"h"}, Confirm: "each", Source: "any"}, SSHAgentSpec{}},
		{"SSHAgentPolicy", SSHAgentPolicy{Enabled: true, Keys: []string{"k"}, Hosts: []string{"h"}, Confirm: "each", Source: "any"}, SSHAgentPolicy{}},
		{"SSHAgentCounters", SSHAgentCounters{}, SSHAgentCounters{}},
		{"SSHAgentHost", SSHAgentHost{Names: []string{"n"}, Fingerprints: []string{"f"}}, SSHAgentHost{Names: []string{}, Fingerprints: []string{}}},
		{"SSHAgentMachine", SSHAgentMachine{Environment: "e", Machine: "m", Enabled: true, Origin: "person", Problems: []string{"p"}, Hosts: []SSHAgentHost{{}}, Sessions: 1, Leases: 1, Global: "ok", LastSession: &SSHAgentLastSession{}}, SSHAgentMachine{}},
		{"SSHAgentLastSession", SSHAgentLastSession{At: when, Socket: true, Why: SSHAgentWhyAgentDown, Message: "m"}, SSHAgentLastSession{}},
		{"SSHAgentGlobal", SSHAgentGlobal{Configured: true, Kind: "socket", State: "ok", Message: "m"}, SSHAgentGlobal{}},
		{"SSHAgentKey", SSHAgentKey{Fingerprint: "f", Type: "t", Comment: "c"}, SSHAgentKey{}},
		{"SSHAgentPurpose", purpose, SSHAgentPurpose{}},
		{"SSHAgentProgram", *prog, SSHAgentProgram{}},
		{"SSHAgentAsked", asked, SSHAgentAsked{}},
		{"SSHAgentDecision", SSHAgentDecision{Decision: "allow", Scope: "minutes", Minutes: 1}, SSHAgentDecision{}},
		{"SSHAgentOverview", SSHAgentOverview{Enabled: true, Pending: []SSHAgentAsked{}}, SSHAgentOverview{Pending: []SSHAgentAsked{}}},
		{"SSHAgentLogEntry", SSHAgentLogEntry{Time: when, Machine: "m", Kind: "sign", Outcome: "o", Reason: "r", Key: "k", Purpose: purpose, By: "b"}, SSHAgentLogEntry{}},
		{"SSHAgentLog", SSHAgentLog{Entries: []SSHAgentLogEntry{}}, SSHAgentLog{Entries: []SSHAgentLogEntry{}}},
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
