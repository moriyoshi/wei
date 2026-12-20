package provision

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// Certs is the environments' certificate managers as the handlers need them (internal/plugin/certs.Client implements it): the `certs` plugin,
// reached through the plugin service. The authority and the trust are the plugin's; the requests to trust an upstream are the egress service's.
type Certs interface {
	Status(env string) egress.AuthorityStatus
	Peek(ctx context.Context, env string) (api.CertAuthority, error)
	Trust(ctx context.Context, env string) (api.CertTrust, error)
	Issued(ctx context.Context, env, kind, name string, since time.Time, limit int) (api.CertIssuedList, error)
	AddAnchor(ctx context.Context, env string, req api.CertAnchorRequest, by string) (api.CertAnchor, error)
	AddPin(ctx context.Context, env string, req api.CertPinRequest, by string) (api.CertPin, error)
	Untrust(ctx context.Context, env, id, by string) (bool, error)
	// The machines' own certificates (phase 4).
	GrantsDeclined(ctx context.Context, env string) ([]api.CertGrant, map[string]string, error)
	SetGrant(ctx context.Context, env, machine string, names []string, source, by string) (api.CertGrant, error)
	RevokeGrant(ctx context.Context, env, machine, by string) (bool, error)
	DeclineGrant(ctx context.Context, env, machine, hash, by string) error
	Internal(ctx context.Context, env, machine string) (certs []api.CertInternal, live, revoked int, err error)
	Issue(ctx context.Context, env string, req api.CertIssueRequest, by string) (api.CertIssueResult, error)
	RevokeCert(ctx context.Context, env, serial, by string) error
	Policy(ctx context.Context, env string) (api.CertPolicy, error)
	SetPolicy(ctx context.Context, env string, days int, by string) (api.CertPolicy, error)
}

// certsEnv checks the environment and returns what the handlers of a certs route need.
func (h *Handler) certsEnv(w http.ResponseWriter, r *http.Request, p params) (Certs, Egress, bool) {
	if !name(w, "env", p["env"]) {
		return nil, nil, false
	}
	if h.d.Certs == nil || h.d.Egress == nil {
		response.Error(w, http.StatusConflict, "this daemon has no certificate manager", &api.ErrorMetadata{Code: api.CodePluginsUnavailable})
		return nil, nil, false
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return nil, nil, false
	}
	return h.d.Certs, h.d.Egress, true
}

// certsPerson is certsEnv for what only a person does: not over plain http from another computer.
func (h *Handler) certsPerson(w http.ResponseWriter, r *http.Request, p params) (Certs, Egress, bool) {
	c, e, ok := h.certsEnv(w, r, p)
	if !ok {
		return nil, nil, false
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return nil, nil, false
	}
	return c, e, true
}

func (h *Handler) getCerts(w http.ResponseWriter, r *http.Request, p params) {
	c, e, ok := h.certsEnv(w, r, p)
	if !ok {
		return
	}
	env := p["env"]
	st := c.Status(env)
	out := api.CertsOverview{Environment: api.Name(env), Plugin: api.CertsPlugin{Enabled: st.Enabled, State: st.State, Reason: st.Reason},
		Inspecting: e.AuthorityOf(env) != nil, Trust: api.CertTrust{Anchors: []api.CertAnchor{}, Pins: []api.CertPin{}}, Requests: e.UpstreamRequests(env), ClientCerts: e.ClientCerts(env),
		Grants: []api.CertGrant{}, Proposals: []api.CertGrantProposal{}}
	if out.Plugin.State == "" {
		out.Plugin.State = api.PluginOff
	}
	if st.Ready() {
		if a, err := c.Peek(r.Context(), env); err == nil {
			out.Authority = a
		}
		if grants, declined, err := c.GrantsDeclined(r.Context(), env); err == nil {
			out.Grants, out.Proposals = grants, h.certProposals(r.Context(), env, grants, declined)
		}
		if pol, err := c.Policy(r.Context(), env); err == nil {
			out.Policy = &pol
		}
		if _, live, revoked, err := c.Internal(r.Context(), env, ""); err == nil {
			out.Internal = api.CertInternalCount{Live: live, Revoked: revoked}
		}
		if t, err := c.Trust(r.Context(), env); err == nil {
			out.Trust = t
			if out.Trust.Anchors == nil {
				out.Trust.Anchors = []api.CertAnchor{}
			}
			if out.Trust.Pins == nil {
				out.Trust.Pins = []api.CertPin{}
			}
		}
	}
	response.Sync(w, out)
}

// certCA picks the root of a kind out of the authority.
func certCA(a api.CertAuthority, kind string) *api.CertRoot {
	if kind == api.CertCAEnvironment {
		return a.Environment
	}
	return a.Inspection
}

func validCertCAKind(w http.ResponseWriter, kind string) bool {
	if kind != api.CertCAEnvironment && kind != api.CertCAInspection {
		response.InvalidField(w, "/kind", "is environment or inspection")
		return false
	}
	return true
}

// getCertCA is the download of one of the two roots: the certificate (PEM), its constraints and its issuer, never a key.
func (h *Handler) getCertCA(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsEnv(w, r, p)
	if !ok || !validCertCAKind(w, p["kind"]) {
		return
	}
	st := c.Status(p["env"])
	switch {
	case !st.Enabled:
		h.egressFail(w, r, egress.ErrAuthorityOff)
		return
	case !st.Ready():
		h.egressFail(w, r, egress.ErrAuthorityDown)
		return
	}
	a, err := c.Peek(r.Context(), p["env"])
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	root := certCA(a, p["kind"])
	if !a.Present || root == nil {
		response.NotFound(w, "the certificate manager has not made the environment's authorities yet: it makes them when it first answers for a machine of the environment")
		return
	}
	response.Sync(w, root)
}

// rotateCertCA makes one of the two roots and its issuer again (a person only).
func (h *Handler) rotateCertCA(w http.ResponseWriter, r *http.Request, p params) {
	_, e, ok := h.certsPerson(w, r, p)
	if !ok || !validCertCAKind(w, p["kind"]) {
		return
	}
	a, err := e.RotateAuthority(p["env"], p["kind"], h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	root := certCA(a, p["kind"])
	if root == nil {
		response.Internal(w)
		return
	}
	response.Sync(w, root)
}

func (h *Handler) listCertsIssued(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsEnv(w, r, p)
	if !ok {
		return
	}
	q := r.URL.Query()
	kind := q.Get("kind")
	if kind != "" && kind != api.CertKindInspection && kind != api.CertKindCA && kind != api.CertKindTrust && kind != api.CertKindInternal && kind != api.CertKindGrant {
		response.InvalidField(w, "/kind", "is inspection, ca, trust, internal or grant")
		return
	}
	var since time.Time
	if s := q.Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			response.InvalidField(w, "/since", "is not a time (RFC 3339)")
			return
		}
		since = t
	}
	limit := 200
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1000 {
			response.InvalidField(w, "/limit", "is a number from 1 to 1000")
			return
		}
		limit = n
	}
	if len(q.Get("name")) > 253 {
		response.InvalidField(w, "/name", "is longer than a name can be")
		return
	}
	l, err := c.Issued(r.Context(), p["env"], kind, q.Get("name"), since, limit)
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, l)
}

func (h *Handler) addCertAnchor(w http.ResponseWriter, r *http.Request, p params) {
	c, e, ok := h.certsPerson(w, r, p)
	if !ok {
		return
	}
	var req api.CertAnchorRequest
	if !h.body(w, r, &req) {
		return
	}
	a, err := c.AddAnchor(r.Context(), p["env"], req, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	e.TrustChanged(p["env"])
	response.Sync(w, a)
}

func (h *Handler) addCertPin(w http.ResponseWriter, r *http.Request, p params) {
	c, e, ok := h.certsPerson(w, r, p)
	if !ok {
		return
	}
	var req api.CertPinRequest
	if !h.body(w, r, &req) {
		return
	}
	pin, err := c.AddPin(r.Context(), p["env"], req, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	e.TrustChanged(p["env"])
	response.Sync(w, pin)
}

func (h *Handler) removeCertTrust(w http.ResponseWriter, r *http.Request, p params) {
	c, e, ok := h.certsPerson(w, r, p)
	if !ok {
		return
	}
	if _, err := c.Untrust(r.Context(), p["env"], p["id"], h.egressBy()); err != nil {
		h.egressFail(w, r, err)
		return
	}
	e.TrustChanged(p["env"])
	response.Empty(w)
}

func (h *Handler) listCertRequests(w http.ResponseWriter, r *http.Request, p params) {
	_, e, ok := h.certsEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, e.UpstreamRequests(p["env"]))
}

func (h *Handler) decideCertRequest(w http.ResponseWriter, r *http.Request, p params) {
	_, e, ok := h.certsPerson(w, r, p)
	if !ok {
		return
	}
	var d api.CertUpstreamDecision
	if !h.body(w, r, &d) {
		return
	}
	if err := e.DecideUpstream(r.Context(), p["env"], p["id"], d, h.egressBy()); err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Empty(w)
}

// clientCerts are the certificates the host presents upstream: the daemon holds them itself (they act with a person's authority), so the
// routes need the egress feature and no plugin.

func (h *Handler) listClientCerts(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, e.ClientCerts(p["env"]))
}

func (h *Handler) getClientCert(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok || !name(w, "name", p["name"]) {
		return
	}
	c, err := e.ClientCert(p["env"], p["name"])
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, c)
}

func (h *Handler) importClientCert(w http.ResponseWriter, r *http.Request, p params) {
	if !name(w, "env", p["env"]) {
		return
	}
	e, ok := h.egressPerson(w, r)
	if !ok {
		return
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	var req api.ClientCertRequest
	if !h.body(w, r, &req) {
		return
	}
	c, err := e.ImportClientCert(p["env"], req, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, c)
}

func (h *Handler) deleteClientCert(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "name") {
		return
	}
	e, ok := h.egressPerson(w, r)
	if !ok {
		return
	}
	force := false
	if s := r.URL.Query().Get("force"); s != "" {
		b, err := strconv.ParseBool(s)
		if err != nil {
			response.InvalidField(w, "/force", "is true or false")
			return
		}
		force = b
	}
	if err := e.DeleteClientCert(p["env"], p["name"], force, h.egressBy()); err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Empty(w)
}

// ---- the machines' own certificates (phase 4) ----

// certProposals are what the machines' Vagrantfiles ask for in `certificates` and nobody has answered: the stored spec says what is asked, the
// plugin's grants and its record of declines say what was decided. A request that is granted as asked is no proposal; one that can't be adopted as
// asked says why.
func (h *Handler) certProposals(ctx context.Context, env string, grants []api.CertGrant, declined map[string]string) []api.CertGrantProposal {
	out := []api.CertGrantProposal{}
	spec, err := h.d.Engine.GetEnvironmentSpec(ctx, env)
	if err != nil {
		return out
	}
	byMachine := map[string]api.CertGrant{}
	holder := map[string]string{}
	for _, g := range grants {
		byMachine[string(g.Machine)] = g
		for _, n := range g.Names {
			holder[n] = string(g.Machine)
		}
	}
	for _, ms := range spec.Machines {
		if ms.Certificates == nil {
			continue
		}
		machine := string(ms.Name)
		names, err := certauth.CleanGrantNames(env, machine, ms.Certificates.Names)
		prop := api.CertGrantProposal{Machine: ms.Name, Names: names, State: api.CertProposalPending}
		if err != nil {
			prop.Names = append([]string{}, ms.Certificates.Names...)
			prop.Problem = err.Error()
		} else {
			for _, n := range names {
				if o, ok := holder[n]; ok && o != machine {
					prop.Problem = fmt.Sprintf("names/%s: %s is held by the grant of the machine %s", n, n, o)
				}
			}
		}
		if g, ok := byMachine[machine]; ok && err == nil && sameStrings(g.Names, names) {
			continue // granted as asked, by whoever
		}
		if err == nil && declined[machine] != "" && declined[machine] == certauth.RequestHash(names) {
			prop.State = api.CertProposalDeclined
		}
		if prop.Names == nil {
			prop.Names = []string{}
		}
		out = append(out, prop)
	}
	return out
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}

// certSpecErrors checks the names that the machines' Vagrantfiles ask for against the environment's zone, naming the field.
func (h *Handler) certSpecErrors(env string, spec *api.EnvironmentSpec) api.FieldErrors {
	var errs api.FieldErrors
	for i, ms := range spec.Machines {
		if ms.Certificates == nil {
			continue
		}
		for j, n := range ms.Certificates.Names {
			if _, err := certauth.CleanGrantName(env, n); err != nil {
				errs = append(errs, api.FieldError{Pointer: fmt.Sprintf("/machines/%d/certificates/names/%d", i, j), Reason: err.Error()})
			}
		}
	}
	return errs
}

func (h *Handler) listCertGrants(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsEnv(w, r, p)
	if !ok {
		return
	}
	grants, declined, err := c.GrantsDeclined(r.Context(), p["env"])
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, api.CertGrants{Grants: grants, Proposals: h.certProposals(r.Context(), p["env"], grants, declined)})
}

func (h *Handler) setCertGrant(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsPerson(w, r, p)
	if !ok || !name(w, "machine", p["machine"]) {
		return
	}
	var req api.CertGrantRequest
	if !h.body(w, r, &req) {
		return
	}
	if len(req.Names) > api.MaxCertGrantNames {
		response.InvalidField(w, "/names", fmt.Sprintf("at most %d names", api.MaxCertGrantNames))
		return
	}
	g, err := c.SetGrant(r.Context(), p["env"], p["machine"], req.Names, api.CertSourcePerson, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, g)
}

func (h *Handler) revokeCertGrant(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsPerson(w, r, p)
	if !ok || !name(w, "machine", p["machine"]) {
		return
	}
	if _, err := c.RevokeGrant(r.Context(), p["env"], p["machine"], h.egressBy()); err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Empty(w)
}

// proposalOf finds the machine's proposal (pending or declined).
func (h *Handler) proposalOf(w http.ResponseWriter, r *http.Request, c Certs, env, machine string) (api.CertGrantProposal, bool) {
	grants, declined, err := c.GrantsDeclined(r.Context(), env)
	if err != nil {
		h.egressFail(w, r, err)
		return api.CertGrantProposal{}, false
	}
	for _, pr := range h.certProposals(r.Context(), env, grants, declined) {
		if string(pr.Machine) == machine {
			return pr, true
		}
	}
	response.Error(w, http.StatusNotFound, "the machine's Vagrantfile asks for no certificates that are not granted already", &api.ErrorMetadata{Code: api.CodeNoSuchProposal})
	return api.CertGrantProposal{}, false
}

func (h *Handler) adoptCertGrant(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsPerson(w, r, p)
	if !ok || !name(w, "machine", p["machine"]) {
		return
	}
	pr, ok := h.proposalOf(w, r, c, p["env"], p["machine"])
	if !ok {
		return
	}
	if pr.Problem != "" {
		response.InvalidField(w, "/names", pr.Problem)
		return
	}
	g, err := c.SetGrant(r.Context(), p["env"], p["machine"], pr.Names, api.CertSourceVagrantfile, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, g)
}

func (h *Handler) declineCertGrant(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsPerson(w, r, p)
	if !ok || !name(w, "machine", p["machine"]) {
		return
	}
	pr, ok := h.proposalOf(w, r, c, p["env"], p["machine"])
	if !ok {
		return
	}
	if pr.Problem != "" {
		response.InvalidField(w, "/names", pr.Problem)
		return
	}
	if err := c.DeclineGrant(r.Context(), p["env"], p["machine"], certauth.RequestHash(pr.Names), h.egressBy()); err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Empty(w)
}

func (h *Handler) listInternalCerts(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsEnv(w, r, p)
	if !ok {
		return
	}
	machine := r.URL.Query().Get("machine")
	if machine != "" && !api.ValidName(machine) {
		response.InvalidField(w, "/machine", "is a machine's name")
		return
	}
	list, _, _, err := c.Internal(r.Context(), p["env"], machine)
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, api.CertInternalList{Certificates: list})
}

func (h *Handler) revokeCertificate(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsPerson(w, r, p)
	if !ok {
		return
	}
	if err := c.RevokeCert(r.Context(), p["env"], p["serial"], h.egressBy()); err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Empty(w)
}

func (h *Handler) issueCertificate(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsPerson(w, r, p)
	if !ok {
		return
	}
	var req api.CertIssueRequest
	if !h.body(w, r, &req) {
		return
	}
	if len(req.Names) > api.MaxCertNames {
		response.InvalidField(w, "/names", fmt.Sprintf("at most %d names", api.MaxCertNames))
		return
	}
	res, err := c.Issue(r.Context(), p["env"], req, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	// The key, when the plugin made it, is in this answer once.
	w.Header().Set("Cache-Control", "no-store")
	response.Sync(w, res)
}

func (h *Handler) getCertPolicy(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsEnv(w, r, p)
	if !ok {
		return
	}
	pol, err := c.Policy(r.Context(), p["env"])
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, pol)
}

func (h *Handler) setCertPolicy(w http.ResponseWriter, r *http.Request, p params) {
	c, _, ok := h.certsPerson(w, r, p)
	if !ok {
		return
	}
	var req api.CertPolicyRequest
	if !h.body(w, r, &req) {
		return
	}
	pol, err := c.SetPolicy(r.Context(), p["env"], req.LifetimeDays, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, pol)
}
