package certs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/plugin"
)

// What an AI agent may see (cert-manager-plugin.md, "As built: phase 6"). Three read-only tools of a machine's MCP endpoint, each with an endpoint of its own so that
// the person's and the daemon's endpoints, which answer more, are never shared with an agent. They are the plugin's answers to the caller kind `mcp`; the daemon
// checks the grant and the scope before it asks, and says which machine's agent it is in Wei-Machine.
//
// What an agent never sees, whatever the grant: a private key (the plugin holds none of the machines' keys, and one made for a person's issue is in that answer
// only); a certificate or a request in PEM, or a signature; the issuance log (its inspection lines say which sites other machines visited); a trusted authority
// or a pinned key (the hosts a company's servers have); the client certificates (the daemon holds them: a subject and an issuer name a company's account);
// who revoked a certificate and why (a person's words and name). It sees fingerprints, serial numbers, names that are the machines' own, and dates.

// Limits of the answers.
const (
	// AgentDefaultList and AgentMaxList bound a list of certificates (a person's list stops at 500).
	AgentDefaultList = 50
	AgentMaxList     = 200
	// AgentCoverageMachines bounds the machines of a coverage answer, AgentLineBytes a line the agents wrote.
	AgentCoverageMachines = 64
	AgentLineBytes        = 240
	// AgentMaxPrograms bounds the lines of one machine (the daemon keeps 16 of an agent's report).
	AgentMaxPrograms = 16
)

// AgentIssuer is a certificate of the authority as an agent sees it.
type AgentIssuer struct {
	Purpose     string    `json:"purpose"`
	Fingerprint string    `json:"fingerprint"`
	NotAfter    time.Time `json:"not_after"`
}

// AgentRoot is the root as an agent sees it: the thing the machines trust.
type AgentRoot struct {
	Fingerprint string    `json:"fingerprint"`
	Subject     string    `json:"subject"`
	NotBefore   time.Time `json:"not_before"`
	NotAfter    time.Time `json:"not_after"`
}

// AgentMachine is what the grant says of one machine: the names it may hold certificates for.
type AgentMachine struct {
	Machine string `json:"machine"`
	// Own is `<machine>.<zone>`: the machine owns it and every name under it. Empty for a machine whose name is not a DNS label.
	Own string `json:"own,omitempty"`
	// Granted says whether the machine may ask for certificates at all (the agent's path requires a grant); Names are the names the grant adds.
	Granted bool     `json:"granted"`
	Names   []string `json:"names,omitempty"`
	Live    int      `json:"live_certificates"`
}

// AgentStatus is `certs_status`.
type AgentStatus struct {
	Environment string `json:"environment"`
	// Present says whether the environment has an authority yet (it is made when a rule first inspects, or a machine is first granted certificates).
	Present bool `json:"present"`
	// Zone is the environment's zone of names: a machine owns `<machine>.<zone>` and what is under it.
	Zone string `json:"zone,omitempty"`
	// Root is the environment CA (the root of the environment's own names, which the machines trust while the plugin is on); InspectionRoot is the inspection CA
	// (trusted only while a rule inspects).
	Root           *AgentRoot    `json:"root,omitempty"`
	InspectionRoot *AgentRoot    `json:"inspection_root,omitempty"`
	Issuers        []AgentIssuer `json:"issuers,omitempty"`
	LifetimeDays   int           `json:"lifetime_days"`
	Live           int           `json:"live_certificates"`
	Revoked        int           `json:"revoked_certificates"`
	Granted        int           `json:"machines_with_a_grant"`
	// TrustedAuthorities and PinnedKeys are counts: what they name is a person's.
	TrustedAuthorities int `json:"trusted_upstream_authorities"`
	PinnedKeys         int `json:"pinned_upstream_keys"`
	// Machine is the answer for one machine, when one was named.
	Machine *AgentMachine `json:"machine,omitempty"`
}

// AgentCertificate is an internal certificate as an agent sees it: no certificate, no key, no names of who revoked it or why.
type AgentCertificate struct {
	Serial     string    `json:"serial"`
	Machine    string    `json:"machine"`
	Names      []string  `json:"names"`
	ClientAuth bool      `json:"client_auth"`
	NotBefore  time.Time `json:"not_before"`
	NotAfter   time.Time `json:"not_after"`
	// State is live, revoked or ended.
	State string `json:"state"`
	// By is agent (the machine's own request), person or service (a plugin's own certificate).
	By        string     `json:"by"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// AgentList is `certs_list`: newest first. Only the internal certificates are listed, never the leaves that HTTPS inspection made.
type AgentList struct {
	Certificates []AgentCertificate `json:"certificates"`
	// Truncated says that more were left out by limit.
	Truncated bool `json:"truncated,omitempty"`
}

// AgentCoverageLine is one line of what a machine's agent reported.
type AgentCoverageLine struct {
	Target string `json:"target"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

// AgentTrust is one machine's trust of the root, as its agent reported it.
type AgentTrust struct {
	Machine string `json:"machine"`
	// State is the state of the machine's trust of the environment CA (ok, pending, down, unsupported, off).
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// HoldsCurrentRoot says that the environment CA the machine's trust store has is the environment's present one.
	HoldsCurrentRoot bool `json:"holds_current_root"`
	// InspectionState and HoldsInspectionCA are the same for the inspection CA (only trusted while a rule inspects: off otherwise).
	InspectionState   string              `json:"inspection_state,omitempty"`
	HoldsInspectionCA bool                `json:"holds_inspection_ca"`
	Programs          []AgentCoverageLine `json:"programs,omitempty"`
}

// AgentCoverage is `certs_trust_coverage`.
type AgentCoverage struct {
	RootFingerprint       string       `json:"root_fingerprint,omitempty"`
	InspectionFingerprint string       `json:"inspection_fingerprint,omitempty"`
	Machines              []AgentTrust `json:"machines"`
}

// CoverageSource asks the daemon what the machines' agents reported (the callback egress.trust-coverage).
type CoverageSource func(ctx context.Context) ([]plugin.MachineTrust, error)

// agent serves the three views; it says whether the request was one of them.
func (h *handler) agent(w http.ResponseWriter, r *http.Request, env string) bool {
	if !strings.HasPrefix(r.URL.Path, "/v1/agent/") {
		return false
	}
	if r.Method != "GET" {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "an agent's tool only reads"})
		return true
	}
	if r.Header.Get("Wei-Caller") != api.PluginCallerMCP {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "this is the view of an AI agent's tool"})
		return true
	}
	machine := r.URL.Query().Get("machine")
	if machine != "" && !api.ValidName(machine) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "machine: is not the name of a machine", "field": "machine"})
		return true
	}
	switch r.URL.Path {
	case "/v1/agent/status":
		h.agentStatus(w, env, machine)
	case "/v1/agent/list":
		limit := AgentDefaultList
		if s := r.URL.Query().Get("limit"); s != "" {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || n > AgentMaxList {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("limit: is a number from 1 to %d", AgentMaxList), "field": "limit"})
				return true
			}
			limit = n
		}
		h.agentList(w, machine, limit)
	case "/v1/agent/coverage":
		// What the agents reported is each machine's own account of itself, in its own words: an agent has its own machine's and no other's (the table of
		// grants says the same: the group is for the machine itself), whatever the arguments say.
		own := r.Header.Get("Wei-Machine")
		if own == "" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "the daemon did not say which machine's agent asks"})
			return true
		}
		if machine != "" && machine != own {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "machine: the report of a machine's trust is that machine's own, and an agent has its own machine's alone", "field": "machine"})
			return true
		}
		h.agentCoverage(w, r.Context(), env, own)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such path"})
	}
	return true
}

func (h *handler) agentStatus(w http.ResponseWriter, env, machine string) {
	info, err := h.auth.Info(env, false)
	if err != nil {
		fail(w, err)
		return
	}
	live, revoked := h.auth.InternalCount()
	anchors, pins, _ := h.trust.Check()
	grants := h.auth.Grants(env)
	out := AgentStatus{Environment: env, Present: info.Present, LifetimeDays: h.auth.Policy().LifetimeDays, Live: live, Revoked: revoked,
		Granted: len(grants), TrustedAuthorities: anchors, PinnedKeys: pins}
	if info.Present {
		out.Zone = info.Zone
		out.Root = &AgentRoot{Fingerprint: info.EnvCA.Fingerprint, Subject: info.EnvCA.Subject, NotBefore: info.EnvCA.NotBefore, NotAfter: info.EnvCA.NotAfter}
		out.InspectionRoot = &AgentRoot{Fingerprint: info.InspectionCA.Fingerprint, Subject: info.InspectionCA.Subject, NotBefore: info.InspectionCA.NotBefore, NotAfter: info.InspectionCA.NotAfter}
		out.Issuers = append(out.Issuers, AgentIssuer{Purpose: "inspection", Fingerprint: info.Issuer.Fingerprint, NotAfter: info.Issuer.NotAfter},
			AgentIssuer{Purpose: "internal", Fingerprint: info.Internal.Fingerprint, NotAfter: info.Internal.NotAfter})
	}
	if machine != "" {
		m := AgentMachine{Machine: machine, Own: certauth.OwnName(env, machine)}
		for _, g := range grants {
			if string(g.Machine) == machine {
				m.Granted, m.Names = true, slices.Clone(g.Names)
			}
		}
		now := time.Now()
		for _, c := range h.auth.InternalList(machine) {
			if !c.Revoked && c.NotAfter.After(now) {
				m.Live++
			}
		}
		out.Machine = &m
	}
	writeJSON(w, 200, out)
}

func (h *handler) agentList(w http.ResponseWriter, machine string, limit int) {
	now := time.Now()
	out := AgentList{Certificates: []AgentCertificate{}}
	for _, c := range h.auth.InternalList(machine) {
		if len(out.Certificates) == limit {
			out.Truncated = true
			break
		}
		st := "live"
		switch {
		case c.Revoked:
			st = "revoked"
		case !c.NotAfter.After(now):
			st = "ended"
		}
		out.Certificates = append(out.Certificates, AgentCertificate{Serial: c.Serial, Machine: string(c.Machine), Names: slices.Clone(c.Names), ClientAuth: c.ClientAuth,
			NotBefore: c.NotBefore, NotAfter: c.NotAfter, State: st, By: c.By, RevokedAt: c.RevokedAt})
	}
	writeJSON(w, 200, out)
}

func (h *handler) agentCoverage(w http.ResponseWriter, ctx context.Context, env, machine string) {
	if h.coverage == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the daemon's report of the machines' trust is not available here"})
		return
	}
	info, err := h.auth.Info(env, false)
	if err != nil {
		fail(w, err)
		return
	}
	ms, err := h.coverage(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "the daemon did not give the machines' trust: " + oneLine(err.Error(), 160)})
		return
	}
	out := AgentCoverage{RootFingerprint: info.EnvCA.Fingerprint, InspectionFingerprint: info.InspectionCA.Fingerprint, Machines: []AgentTrust{}}
	for _, m := range ms {
		if machine != "" && m.Machine != machine {
			continue
		}
		if len(out.Machines) == AgentCoverageMachines {
			break
		}
		t := AgentTrust{Machine: m.Machine, State: oneLine(m.State, 24), Reason: oneLine(m.Reason, AgentLineBytes),
			HoldsCurrentRoot: info.Present && m.Fingerprint != "" && strings.EqualFold(m.Fingerprint, info.EnvCA.Fingerprint),
			InspectionState:  oneLine(m.InspectionState, 24), HoldsInspectionCA: info.Present && m.InspectionFingerprint != "" && strings.EqualFold(m.InspectionFingerprint, info.InspectionCA.Fingerprint)}
		for _, c := range m.Coverage {
			if len(t.Programs) == AgentMaxPrograms {
				break
			}
			t.Programs = append(t.Programs, AgentCoverageLine{Target: oneLine(c.Target, 80), State: oneLine(c.State, 16), Detail: oneLine(c.Detail, AgentLineBytes)})
		}
		out.Machines = append(out.Machines, t)
	}
	if machine != "" && len(out.Machines) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "the daemon has no report of the trust of that machine (the environment's network rules do not look after it, or it is not known yet)"})
		return
	}
	writeJSON(w, 200, out)
}

// oneLine makes what a guest's agent wrote plain text of one line, cut at max bytes (at a character).
func oneLine(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		cut := max
		for cut > 0 && s[cut]&0xC0 == 0x80 {
			cut--
		}
		s = s[:cut] + "..."
	}
	return s
}

// CallbackCoverage asks the daemon, through the callback socket, what the machines' agents reported (the callback egress.trust-coverage).
func CallbackCoverage(socket string) CoverageSource {
	return func(ctx context.Context) ([]plugin.MachineTrust, error) {
		if socket == "" {
			return nil, errors.New("the plugin has no callback socket")
		}
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}, DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		req, err := http.NewRequestWithContext(ctx, "GET", "http://daemon/v1/egress/trust-coverage", bytes.NewReader(nil))
		if err != nil {
			return nil, err
		}
		c := &http.Client{Transport: tr, Timeout: 10 * time.Second}
		resp, err := c.Do(req)
		if err != nil {
			return nil, fmt.Errorf("the daemon did not answer: %w", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode != http.StatusOK {
			var e struct{ Error string }
			_ = json.Unmarshal(b, &e)
			if e.Error == "" {
				e.Error = fmt.Sprintf("the daemon answered %d", resp.StatusCode)
			}
			return nil, errors.New(e.Error)
		}
		var out struct {
			Machines []plugin.MachineTrust `json:"machines"`
		}
		if err := json.Unmarshal(b, &out); err != nil {
			return nil, fmt.Errorf("the daemon's answer can't be read: %w", err)
		}
		return out.Machines, nil
	}
}
