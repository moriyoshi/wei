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

// What the daemon sends for the certificate manager is what api/openapi.yaml says (as for plugins: see plugin_contract_test.go).
func TestCertsJSONMatchesTheContract(t *testing.T) {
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
	cons := CertConstraints{PermittedDNS: []string{"e.wei.internal"}, PermittedIP: []string{"10.99.1.0/24"}, ExcludedDNS: []string{"x"}, ExcludedIP: []string{"10.0.0.0/8"}}
	iss := CertIssuer{Purpose: "inspection", Fingerprint: "f", Subject: "s", NotBefore: when, NotAfter: when, Constraints: &cons}
	root := CertRoot{Purpose: CertCAEnvironment, Fingerprint: "f", Subject: "s", NotBefore: when, NotAfter: when, Certificate: "c", Constraints: cons, Issuer: &iss}
	auth := CertAuthority{Present: true, Zone: "e.wei.internal", PeerRange: "10.99.1.0/24", Environment: &root, Inspection: &root}
	issued := CertIssued{At: when, Kind: CertKindInspection, Name: "n", Names: []string{"n"}, Machine: "m", Serial: "s", NotAfter: &when, By: "egress", Detail: "d"}
	grant := CertGrant{Machine: "m", Own: "m.e.wei.internal", Names: []string{"api.e.wei.internal"}, Source: CertSourcePerson, By: "web", At: when}
	prop := CertGrantProposal{Machine: "m", Names: []string{"api"}, State: CertProposalPending, Problem: "p"}
	internal := CertInternal{Serial: "1", Machine: "m", Names: []string{"n"}, ClientAuth: true, NotBefore: when, NotAfter: when, By: CertByAgent, Revoked: true, Rotated: true, RevokedAt: &when, RevokedBy: "web", Reason: "r"}
	anchor := CertAnchor{ID: "a", Subject: "s", Fingerprint: "f", NotAfter: when, Hosts: []string{"h"}, Certificate: "c", Note: "n", AddedAt: when, By: "web"}
	pin := CertPin{ID: "p", Host: "h", SPKISHA256: "x", Note: "n", AddedAt: when, By: "web"}
	req := CertUpstreamRequest{ID: "r", Host: "h", Port: 443, Machines: []string{"m"}, Error: "e", Subject: "s", Issuer: "i", Selfsigned: true, Fingerprint: "f", NotAfter: when,
		IsCA: true, Certificate: "c", Attempts: 1, FirstAt: when, LastAt: when}
	trust := CertTrust{Anchors: []CertAnchor{anchor}, Pins: []CertPin{pin}}
	zeroTrust := CertTrust{Anchors: []CertAnchor{}, Pins: []CertPin{}}
	cc := ClientCert{Name: "n", Environment: "e", Subject: "s", Issuer: "i", Serial: "1", Fingerprint: "f", KeyType: "ed25519", NotBefore: when, NotAfter: when, Chain: 1, Expired: true,
		ExpiresSoon: true, Rules: []ClientCertRule{{ID: "r", Host: "h", Machine: "m"}}, LastUsed: &when, AddedAt: when, By: "web", Certificate: "c"}
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"CertIssuer", iss, CertIssuer{}},
		{"CertConstraints", cons, CertConstraints{}},
		{"CertRoot", root, CertRoot{}},
		{"CertAuthority", auth, CertAuthority{}},
		{"CertIssued", issued, CertIssued{}},
		{"CertIssuedList", CertIssuedList{Entries: []CertIssued{issued}}, CertIssuedList{Entries: []CertIssued{}}},
		{"CertAnchor", anchor, CertAnchor{Hosts: []string{}}},
		{"CertPin", pin, CertPin{}},
		{"CertTrust", trust, zeroTrust},
		{"CertAnchorRequest", CertAnchorRequest{Certificate: "c", Hosts: []string{"h"}, Note: "n"}, CertAnchorRequest{}},
		{"CertPinRequest", CertPinRequest{Host: "h", SPKISHA256: "x", Note: "n"}, CertPinRequest{}},
		{"CertUpstreamRequest", req, CertUpstreamRequest{Machines: []string{}}},
		{"CertUpstreamDecision", CertUpstreamDecision{Decision: CertDecisionTrust, Hosts: []string{"h"}}, CertUpstreamDecision{}},
		{"CertsPlugin", CertsPlugin{Enabled: true, State: "running", Reason: "r"}, CertsPlugin{}},
		{"CertsOverview", CertsOverview{Environment: "e", Plugin: CertsPlugin{}, Inspecting: true, Authority: auth, Trust: trust, Requests: []CertUpstreamRequest{req}, ClientCerts: []ClientCert{cc},
			Grants: []CertGrant{grant}, Proposals: []CertGrantProposal{prop}, Policy: &CertPolicy{LifetimeDays: 7}, Internal: CertInternalCount{Live: 1, Revoked: 1}},
			CertsOverview{Trust: zeroTrust, Requests: []CertUpstreamRequest{}, ClientCerts: []ClientCert{}, Grants: []CertGrant{}, Proposals: []CertGrantProposal{}}},
		{"CertInternalCount", CertInternalCount{Live: 1, Revoked: 1}, CertInternalCount{}},
		{"CertGrant", grant, CertGrant{Names: []string{}}},
		{"CertGrantRequest", CertGrantRequest{Names: []string{"a"}}, CertGrantRequest{}},
		{"CertGrantProposal", prop, CertGrantProposal{Names: []string{}}},
		{"CertGrants", CertGrants{Grants: []CertGrant{grant}, Proposals: []CertGrantProposal{prop}}, CertGrants{Grants: []CertGrant{}, Proposals: []CertGrantProposal{}}},
		{"CertPolicy", CertPolicy{LifetimeDays: 7}, CertPolicy{}},
		{"CertPolicyRequest", CertPolicyRequest{LifetimeDays: 7}, CertPolicyRequest{}},
		{"CertInternal", internal, CertInternal{Names: []string{}}},
		{"CertInternalList", CertInternalList{Certificates: []CertInternal{internal}}, CertInternalList{Certificates: []CertInternal{}}},
		{"CertIssueRequest", CertIssueRequest{Machine: "m", Names: []string{"n"}, CSR: "c", ClientAuth: true, LifetimeDays: 1}, CertIssueRequest{}},
		{"CertIssueResult", CertIssueResult{Serial: "1", Names: []string{"n"}, NotBefore: when, NotAfter: when, Certificate: "c", Chain: "c", Root: "r", PrivateKey: "k"}, CertIssueResult{Names: []string{}}},
		{"CertificatesSpec", CertificatesSpec{Names: []string{"api"}}, CertificatesSpec{}},
		{"ClientCert", cc, ClientCert{Rules: []ClientCertRule{}}},
		{"ClientCertRule", ClientCertRule{ID: "r", Host: "h", Machine: "m"}, ClientCertRule{}},
		{"ClientCertRequest", ClientCertRequest{Name: "n", Certificate: "c", PrivateKey: "k"}, ClientCertRequest{}},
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
