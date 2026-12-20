package certs

import (
	"net/http"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
)

// The machines' own certificates (cert-manager-plugin.md, "As built: phase 4"). A machine reaches `internal-issue` and `internal-mine` through the
// socket its agent made; the daemon says which machine it is (Wei-Machine), and the plugin decides the names from the grant and that identity,
// never from the request. A person's calls come through the API.

// AgentIssueRequest is what a machine's agent posts to issue: its certificate request.
type AgentIssueRequest struct {
	CSR string `json:"csr"`
}

// ServiceIssueRequest is what the daemon posts to issue a plugin's certificate: the plugin (the daemon's word) and the plugin's certificate request.
type ServiceIssueRequest struct {
	Service string `json:"service"`
	CSR     string `json:"csr"`
}

// PersonIssueRequest is what the daemon posts for a person: the machine, and what api.CertIssueRequest says.
type PersonIssueRequest struct {
	Machine      string   `json:"machine"`
	Names        []string `json:"names,omitempty"`
	CSR          string   `json:"csr,omitempty"`
	ClientAuth   bool     `json:"client_auth,omitempty"`
	LifetimeDays int      `json:"lifetime_days,omitempty"`
}

// RevokeRequest is what the daemon posts to revoke a serial.
type RevokeRequest struct {
	Serial string `json:"serial"`
}

// DeclineRequest is what the daemon posts when a person declines a Vagrantfile's request.
type DeclineRequest struct {
	Hash string `json:"hash"`
}

// GrantsAnswer is GET /v1/grants: the grants, and the requests a person declined (by machine, the hash of the request).
type GrantsAnswer struct {
	Grants   []api.CertGrant   `json:"grants"`
	Declined map[string]string `json:"declined"`
}

// InternalAnswer is GET /v1/internal.
type InternalAnswer struct {
	Certificates []api.CertInternal `json:"certificates"`
	Live         int                `json:"live"`
	Revoked      int                `json:"revoked"`
}

// internal serves the routes of the internal certificates; it says whether the request was one of them.
func (h *handler) internal(w http.ResponseWriter, r *http.Request, env string) bool {
	p := r.URL.Path
	switch {
	case p == "/v1/internal/issue" && r.Method == "POST":
		if r.Header.Get("Wei-Caller") != api.PluginCallerMachine || r.Header.Get("Wei-Machine") == "" {
			writeJSON(w, 403, map[string]string{"error": "only a machine asks for its own certificate"})
			return true
		}
		var req AgentIssueRequest
		if !readJSON(w, r, &req) {
			return true
		}
		res, err := h.auth.IssueInternal(env, certauth.InternalRequest{Machine: r.Header.Get("Wei-Machine"), CSR: req.CSR, By: api.CertByAgent})
		if err != nil {
			fail(w, err)
			return true
		}
		writeJSON(w, 200, res)
	case p == "/v1/internal/service-issue" && r.Method == "POST":
		// A plugin's own certificate (Gossip's): the daemon forwards the plugin's certificate request and says which plugin it came from. The
		// name is the plugin's, `<plugin>.<zone>`, and the plugin's request has to say that and nothing else.
		if r.Header.Get("Wei-Caller") != api.PluginCallerDaemon {
			writeJSON(w, 403, map[string]string{"error": "only the daemon asks for a service's certificate"})
			return true
		}
		var req ServiceIssueRequest
		if !readJSON(w, r, &req) {
			return true
		}
		res, err := h.auth.IssueInternal(env, certauth.InternalRequest{Machine: req.Service, CSR: req.CSR, By: api.CertByService})
		if err != nil {
			fail(w, err)
			return true
		}
		writeJSON(w, 200, res)
	case p == "/v1/internal/mine" && r.Method == "GET":
		if r.Header.Get("Wei-Caller") != api.PluginCallerMachine || r.Header.Get("Wei-Machine") == "" {
			writeJSON(w, 403, map[string]string{"error": "only a machine asks about itself"})
			return true
		}
		m, err := h.auth.Mine(env, r.Header.Get("Wei-Machine"))
		if err != nil {
			fail(w, err)
			return true
		}
		writeJSON(w, 200, m)
	case p == "/v1/internal/person-issue" && r.Method == "POST":
		var req PersonIssueRequest
		if !readJSON(w, r, &req) {
			return true
		}
		res, err := h.auth.IssueInternal(env, certauth.InternalRequest{Machine: req.Machine, CSR: req.CSR, Names: req.Names, ClientAuth: req.ClientAuth,
			LifetimeDays: req.LifetimeDays, By: api.CertByPerson, Person: r.Header.Get("Wei-Person")})
		if err != nil {
			fail(w, err)
			return true
		}
		// The key, when the plugin made one, is in this answer only.
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, 200, res)
	case p == "/v1/internal" && r.Method == "GET":
		live, revoked := h.auth.InternalCount()
		list := h.auth.InternalList(r.URL.Query().Get("machine"))
		writeJSON(w, 200, InternalAnswer{Certificates: list, Live: live, Revoked: revoked})
	case p == "/v1/internal/revoke" && r.Method == "POST":
		var req RevokeRequest
		if !readJSON(w, r, &req) {
			return true
		}
		found, err := h.auth.RevokeSerial(env, req.Serial, by(r))
		if err != nil {
			fail(w, err)
			return true
		}
		if !found {
			writeJSON(w, 404, map[string]string{"error": "the plugin has no record of a certificate with that serial (it keeps the live ones, and those that ended in the last day)", "code": api.CodeNoSuchCertificate})
			return true
		}
		writeJSON(w, 200, map[string]bool{"revoked": true})
	case p == "/v1/grants" && r.Method == "GET":
		writeJSON(w, 200, GrantsAnswer{Grants: h.auth.Grants(env), Declined: h.auth.Declined()})
	case strings.HasPrefix(p, "/v1/grants/"):
		return h.grant(w, r, env, strings.TrimPrefix(p, "/v1/grants/"))
	case p == "/v1/policy" && r.Method == "GET":
		writeJSON(w, 200, h.auth.Policy())
	case p == "/v1/policy" && r.Method == "PUT":
		var req api.CertPolicyRequest
		if !readJSON(w, r, &req) {
			return true
		}
		pol, err := h.auth.SetPolicy(req.LifetimeDays, by(r))
		if err != nil {
			fail(w, err)
			return true
		}
		writeJSON(w, 200, pol)
	default:
		return false
	}
	return true
}

// grant serves /v1/grants/{machine} (PUT, DELETE) and /v1/grants/{machine}/decline (POST).
func (h *handler) grant(w http.ResponseWriter, r *http.Request, env, rest string) bool {
	machine, sub, _ := strings.Cut(rest, "/")
	if machine == "" || !api.ValidName(machine) {
		writeJSON(w, 400, map[string]string{"error": "not a machine's name", "field": "machine"})
		return true
	}
	switch {
	case sub == "" && r.Method == "PUT":
		var req struct {
			api.CertGrantRequest
			Source string `json:"source"`
		}
		if !readJSON(w, r, &req) {
			return true
		}
		g, err := h.auth.SetGrant(env, certauth.GrantSet{Machine: machine, Names: req.Names, Source: req.Source, By: by(r)})
		if err != nil {
			fail(w, err)
			return true
		}
		writeJSON(w, 200, g)
	case sub == "" && r.Method == "DELETE":
		ok, err := h.auth.RevokeGrant(env, machine, by(r))
		if err != nil {
			fail(w, err)
			return true
		}
		writeJSON(w, 200, map[string]bool{"revoked": ok})
	case sub == "decline" && r.Method == "POST":
		var req DeclineRequest
		if !readJSON(w, r, &req) {
			return true
		}
		if err := h.auth.Decline(machine, req.Hash, by(r)); err != nil {
			fail(w, err)
			return true
		}
		writeJSON(w, 200, map[string]bool{"declined": true})
	default:
		writeJSON(w, 404, map[string]string{"error": "no such path"})
	}
	return true
}
