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

// What the daemon sends for the egress feature is what api/openapi.yaml says (as for the tailnet: see
// tailnet_contract_test.go).
func TestEgressJSONMatchesTheContract(t *testing.T) {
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
	prog := &EgressProgram{Name: "curl", PID: 1, User: "u"}
	rule := EgressRule{ID: "r", Environment: "e", Machine: "m", Plugin: "p", Action: "allow", Host: "h", Proto: "tcp", Ports: []int{1}, Protocol: "tls", ECH: "allow",
		Methods: []string{"GET"}, PathPrefixes: []string{"/"}, Inspect: true, ClientCert: "c", ClientCertMissing: true, Credentials: []EgressCredential{{Header: "Authorization", Set: true}}, During: "provision", UntilStop: true, Source: "spec", Once: true, CreatedAt: when, CreatedBy: "web",
		ExpiresAt: &when, Hits: 1, LastHit: &when, State: "capped"}
	zeroRule := EgressRule{Ports: []int{}}
	pend := EgressPending{ID: "p", Environment: "e", Machines: []string{"m"}, Plugins: []string{"p"}, Destination: "d", Unicode: "u", Address: "a", Names: []string{"n"}, ClaimedName: "c", Port: 1, Proto: "tcp",
		Via: "proxy", Kind: "connect", State: "waiting", Attempts: 1, FirstAt: when, LastAt: when, ExpiresAt: when, Program: prog, Decision: "allow", Scope: "once",
		DecidedBy: "web", Suggestions: []EgressSuggestion{{Host: "h", Ports: []int{1}, Label: "l"}}}
	zeroPend := EgressPending{Machines: []string{}, Suggestions: []EgressSuggestion{}}
	mach := EgressMachine{Environment: "e", Machine: "m", Isolation: IsolationAlone, Via: EgressProxy, ViaDefault: true, PeerNetwork: PeerFiltered, Gateway: "g", State: "ok", Reason: "r", ProxyPort: 1, BytesPerSecond: 1, Address: "a", Connections: 1,
		Muted: true, MutedUntil: &when, Counters: EgressCounters{}, Lookups: []EgressLookup{{Name: "n", Answers: []string{"a"}, At: when}}, Settings: []string{"s"}, Warnings: []string{"w"}, Inspection: &EgressInspection{State: InspectionOK, Reason: "r", Fingerprint: "f"}, EnvironmentTrust: &EgressInspection{State: InspectionOK},
		Resolver: &EgressResolver{State: ResolverOK}}
	fullResolver := EgressResolver{State: ResolverFallback, Reason: "r", Mode: "all", Listen: "127.0.0.57:53", Pointed: "hosts", Verified: true, Generation: 1, Records: 1, RecordsAgeSeconds: 1,
		Coverage: []EgressCoverage{{Target: "t", State: "covered", Detail: "d"}}, Warnings: []string{"w"}, Counters: &EgressResolverCounters{}}
	zeroMach := EgressMachine{Lookups: []EgressLookup{}}
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"EgressRule", rule, zeroRule},
		{"PeerPortRange", PeerPortRange{From: 1, To: 2}, PeerPortRange{}},
		{"PeerRule", PeerRule{ID: "pr_00000001", Action: "allow", From: "a", To: "b", Proto: "tcp", Ports: []PeerPortRange{{From: 1}}, Source: "vagrantfile", DeclaredBy: "a", Held: "proposed", Created: when, By: "web", Inert: true, Waiting: "c", Hits: 1, Bytes: 1, LastHit: &when}, PeerRule{}},
		{"PeerDeniedEntry", PeerDeniedEntry{From: "a", To: "b", Proto: "tcp", Port: 1, Count: 1, First: when, Last: when}, PeerDeniedEntry{}},
		{"PeerDenied", PeerDenied{Environment: "e", Entries: []PeerDeniedEntry{}, Full: true, Dropped: 1}, PeerDenied{Entries: []PeerDeniedEntry{}}},
		{"EgressLogPeer", PeerLogEnds{From: "a", To: "b"}, PeerLogEnds{}},
		{"PeerRuleRequest", PeerRuleRequest{Action: "allow", From: "a", To: "b", Proto: "tcp", Ports: []PeerPortRange{{From: 1}}}, PeerRuleRequest{}},
		{"PeerModeRequest", PeerModeRequest{Mode: "open"}, PeerModeRequest{}},
		{"PeerDrops", PeerDrops{Packets: 1, Bytes: 1}, PeerDrops{}},
		{"PeerPolicy", PeerPolicy{Environment: "e", Mode: "open", ModeSource: "default", State: "enforced", Reason: "r", Rules: []PeerRule{}, Drops: &PeerDrops{}, CutPending: true}, PeerPolicy{Rules: []PeerRule{}}},
		{"EgressProgram", *prog, EgressProgram{}},
		{"EgressSuggestion", EgressSuggestion{Host: "h", Ports: []int{1}, Label: "l"}, EgressSuggestion{}},
		{"EgressPending", pend, zeroPend},
		{"EgressDecision", EgressDecision{Decision: "allow", Scope: "machine", Rule: &EgressRuleSpec{Host: "h"}, Machine: "m"}, EgressDecision{}},
		{"EgressDecisionResult", EgressDecisionResult{Pending: zeroPend, Rules: []EgressRule{}}, EgressDecisionResult{Pending: zeroPend, Rules: []EgressRule{}}},
		{"EgressLookup", EgressLookup{Name: "n", Answers: []string{}, At: when}, EgressLookup{}},
		{"EgressCounters", EgressCounters{}, EgressCounters{}},
		{"EgressMachine", mach, zeroMach},
		{"EgressEnvironment", EgressEnvironment{Environment: "e", Rules: []EgressRule{}, Pending: []EgressPending{}, Machines: []EgressMachine{}, Plugins: []EgressPlugin{}, CA: &EgressCA{}, Authority: &EgressAuthority{}, Inspection: EgressInspectionSettings{ServeCachedLeaves: true}, UpstreamRequests: []CertUpstreamRequest{}}, EgressEnvironment{Rules: []EgressRule{}, Pending: []EgressPending{}, Machines: []EgressMachine{}, Plugins: []EgressPlugin{}, UpstreamRequests: []CertUpstreamRequest{}}},
		{"EgressAuthority", EgressAuthority{Environment: "e", Ready: true, State: "running", Reason: "r", ServingCached: true}, EgressAuthority{}},
		{"EgressInspectionSettings", EgressInspectionSettings{ServeCachedLeaves: true}, EgressInspectionSettings{}},
		{"EgressInspectionRequest", EgressInspectionRequest{ServeCachedLeaves: true}, EgressInspectionRequest{}},
		{"EgressHelper", EgressHelper{State: "ok", Message: "m"}, EgressHelper{}},
		{"EgressSettings", EgressSettings{AllowOpenPeers: true, BytesPerSecond: 1, DNSGate: "strict", InspectWaitSeconds: 30}, EgressSettings{}},
		{"EgressOverview", EgressOverview{Enabled: true, Pending: []EgressPending{}, Authorities: []EgressAuthority{}, UpstreamRequests: []CertUpstreamRequest{}}, EgressOverview{Pending: []EgressPending{}, Authorities: []EgressAuthority{}, UpstreamRequests: []CertUpstreamRequest{}}},
		{"EgressLogEntry", EgressLogEntry{At: when, Kind: "allow", Machine: "m", Plugin: "p", Destination: "d", Port: 1, Proto: "tcp", Detail: "d", Rule: "r", By: "b", Count: 1, Peer: &PeerLogEnds{From: "a", To: "b"}}, EgressLogEntry{}},
		{"EgressLog", EgressLog{Entries: []EgressLogEntry{}}, EgressLog{Entries: []EgressLogEntry{}}},
		{"EgressAdopted", EgressAdopted{Adopted: 1, PeerRules: 1}, EgressAdopted{}},
		{"EgressForgotten", EgressForgotten{}, EgressForgotten{}},
		{"EgressRuleSpec", EgressRuleSpec{Action: "allow", Host: "h", Proto: "tcp", Ports: []int{1}, Protocol: "tls", ECH: "allow", Methods: []string{"GET"}, PathPrefixes: []string{"/"}, Inspect: true, ClientCert: "c", During: "provision", ExpiresIn: 1, UntilStop: true}, EgressRuleSpec{}},
		{"EgressRuleRequest", EgressRuleRequest{Action: "allow", Host: "h", Proto: "tcp", Ports: []int{1}, Protocol: "tls", ECH: "allow", Methods: []string{"GET"}, PathPrefixes: []string{"/"}, Inspect: true, ClientCert: "c", During: "provision", ExpiresIn: 1, UntilStop: true, Machine: "m", Credentials: []EgressCredentialRequest{{Header: "h", Value: "v"}}}, EgressRuleRequest{}},
		{"EgressCredentialRequest", EgressCredentialRequest{Header: "h", Value: "v"}, EgressCredentialRequest{}},
		{"EgressCredential", EgressCredential{Header: "h", Set: true}, EgressCredential{}},
		{"EgressInspection", EgressInspection{State: InspectionOK, Reason: "r", Fingerprint: "f", Coverage: []EgressCoverage{{Target: "t", State: "covered", Detail: "d"}}}, EgressInspection{}},
		{"EgressCoverage", EgressCoverage{Target: "t", State: "covered", Detail: "d"}, EgressCoverage{}},
		{"EgressResolver", fullResolver, EgressResolver{}},
		{"EgressResolverCounters", EgressResolverCounters{ZoneAnswered: 1, Outward: 1, DroppedRate: 1, Malformed: 1, RefusedType: 1, ForeignSource: 1, Forwarded: 1, Coalesced: 1, DaemonAway: 1, Held: 1}, EgressResolverCounters{}},
		{"EgressCA", EgressCA{Present: true, InUse: true, Fingerprint: "f", Subject: "s", NotBefore: &when, NotAfter: &when, Certificate: "c"}, EgressCA{}},
		{"EgressSpec", EgressSpec{Isolation: IsolationAlone, Via: EgressProxy, PeerNetwork: PeerFiltered, ProxyPort: 1024, BytesPerSecond: 1024, Ask: new(bool), Allow: []EgressRuleSpec{{Host: "h"}}, PeerDefault: "deny", PeerRules: []PeerRuleRequest{{From: "a", To: "b"}}}, EgressSpec{}},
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
