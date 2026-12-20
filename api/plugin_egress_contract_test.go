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

// The shapes of plugin egress and of Gossip's remotes are what api/openapi.yaml says (as api/egress_contract_test.go does for machines).
func TestPluginEgressAndRemotesJSONMatchTheContract(t *testing.T) {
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
	rule := GossipPushRule{From: "a/*", Machine: "m", Label: "ai", Kind: "commits", To: "wei/*", Where: GossipPushWhere{Commits: 1, Files: 1, Bytes: 1, FF: true}, Action: "allow", Protected: "ask", Sign: "resign", Key: "k", Override: "never", Rate: 1}
	fetch := GossipFetchSettings{Enabled: true, EverySeconds: 300}
	ident := GossipIdentity{Name: "n", Email: "e@x"}
	fetched := GossipFetched{At: when, OK: true, Error: "e", Refs: 1, By: "daemon"}
	pushCommit := GossipPushCommit{Commit: "c", Author: "a", Subject: "s"}
	pushFlag := GossipPushFlag{File: "f", Kind: "token"}
	pushPreview := GossipPushPreview{Kind: "commits", Tip: "t", Base: "b", FastForward: true, Commits: 1, Files: 1, Bytes: 1, List: []GossipPushCommit{pushCommit}, ListTruncated: true, Flags: []GossipPushFlag{pushFlag}, FlagsTruncated: true}
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"EgressPlugin", EgressPlugin{Plugin: "p", Environment: "e", Kind: "first_party", State: "ok", Reason: "r", Port: 1, Declared: []string{"a:1"}, DaemonRules: true, BytesPerSecond: 1, Connections: 1, Muted: true,
			Counters: EgressCounters{}, Inspection: &EgressInspection{State: InspectionOK}, Rules: []EgressRule{{}}, Pending: []EgressPending{{}}}, EgressPlugin{Declared: []string{}}},
		{"GossipCredential", GossipCredential{Kind: "basic", User: "u", Set: true}, GossipCredential{}},
		{"GossipCredentialRequest", GossipCredentialRequest{Kind: "basic", User: "u", Secret: "s"}, GossipCredentialRequest{}},
		{"GossipFetchSettings", fetch, GossipFetchSettings{}},
		{"GossipPushWhere", GossipPushWhere{Commits: 1, Files: 1, Bytes: 1, FF: true}, GossipPushWhere{}},
		{"GossipPushRule", rule, GossipPushRule{}},
		{"GossipRemoteSpec", GossipRemoteSpec{Name: "o", URL: "u", Fetch: &fetch, Push: []GossipPushRule{rule}, Committer: &ident}, GossipRemoteSpec{}},
		{"GossipRemoteUpdate", GossipRemoteUpdate{URL: "u", Fetch: &fetch, Push: []GossipPushRule{rule}, Committer: &ident}, GossipRemoteUpdate{}},
		{"GossipRemoteRule", GossipRemoteRule{ID: "r", Host: "h", Port: 1, State: "capped", Inspect: true, FetchOnly: true}, GossipRemoteRule{}},
		{"GossipFetched", fetched, GossipFetched{}},
		{"GossipRemote", GossipRemote{Name: "o", URL: "u", Host: "h", Port: 1, Credential: GossipCredential{}, Fetch: fetch, Push: []GossipPushRule{}, Rule: &GossipRemoteRule{}, Source: "person", CreatedAt: when, LastFetch: &fetched, Committer: &ident, Namespace: "n"},
			GossipRemote{Push: []GossipPushRule{}}},
		{"GossipRemoteProposal", GossipRemoteProposal{Name: "o", URL: "u", Fetch: fetch, Push: []GossipPushRule{}, Digest: "d", Change: "new", Changes: []string{"c"}, State: "pending"}, GossipRemoteProposal{Push: []GossipPushRule{}}},
		{"GossipRemotes", GossipRemotes{Remotes: []GossipRemote{}, Proposals: []GossipRemoteProposal{}, Egress: "ok"}, GossipRemotes{Remotes: []GossipRemote{}, Proposals: []GossipRemoteProposal{}}},
		{"GossipConfirm", GossipConfirm{Digest: "d"}, GossipConfirm{}},
		{"GossipFetchResult", GossipFetchResult{Remote: "o", Fetch: fetched, Refs: []GossipRef{}}, GossipFetchResult{Refs: []GossipRef{}}},
		{"GossipPolicyQuery", GossipPolicyQuery{Machine: "m", Ref: "r", To: "t", Kind: "commits", Labels: []string{"ai"}, Commits: 1, Files: 1, Bytes: 1, FastForward: true, Flagged: true, Recent: 1}, GossipPolicyQuery{}},
		{"GossipPolicyDecision", GossipPolicyDecision{Action: "ask", Rule: -1, Sign: "resign", Key: "k", Override: true, Reason: "r", Protected: true}, GossipPolicyDecision{}},
		{"GossipIdentity", ident, GossipIdentity{}},
		{"GossipPushRequest", GossipPushRequest{Remote: "o", Machine: "m", Ref: "r", To: "t", Force: true, Sign: "resign"}, GossipPushRequest{}},
		{"GossipPushCommit", pushCommit, GossipPushCommit{}},
		{"GossipPushFlag", pushFlag, GossipPushFlag{}},
		{"GossipPushPreview", pushPreview, GossipPushPreview{List: []GossipPushCommit{}, Flags: []GossipPushFlag{}}},
		{"GossipPush", GossipPush{ID: "p", Remote: "o", Machine: "m", Ref: "r", To: "t", Force: true, State: "waiting", Decision: GossipPolicyDecision{}, Rule: "rule 1", Preview: pushPreview, Sign: "resign", Key: "k", Committer: &ident,
			Override: true, By: "b", DecidedBy: "d", Error: "e", Pushed: "c", Signed: 1, Created: when, Decided: &when, Ended: &when, ExpiresAt: &when}, GossipPush{Preview: GossipPushPreview{List: []GossipPushCommit{}, Flags: []GossipPushFlag{}}}},
		{"GossipPushes", GossipPushes{Pushes: []GossipPush{}, Waiting: 1}, GossipPushes{Pushes: []GossipPush{}}},
		{"GossipPushDecision", GossipPushDecision{Decision: "approve", Sign: "squash"}, GossipPushDecision{}},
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
