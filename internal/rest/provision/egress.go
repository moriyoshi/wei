package provision

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// Egress is the egress service as the handlers need it (internal/egress.Service implements it).
type Egress interface {
	Overview() api.EgressOverview
	Environment(env string) api.EgressEnvironment
	MachineEgress(env, machine string) (api.EgressMachine, bool)
	Rules(env string) []api.EgressRule
	// A plugin's way out (.agents/docs/design/plugin-egress.md): PluginEgress is false for a plugin that has none.
	PluginEgress(env, plugin string) (api.EgressPlugin, bool)
	PluginRules(env, plugin string) []api.EgressRule
	AddPluginRule(env, plugin string, req api.EgressRuleRequest, by string) (api.EgressRule, error)
	UpdatePluginRule(env, plugin, id string, req api.EgressRuleRequest, by string) (api.EgressRule, error)
	DeletePluginRule(env, plugin, id, by string) error
	AddRule(env string, req api.EgressRuleRequest, by string) (api.EgressRule, error)
	UpdateRule(env, id string, req api.EgressRuleRequest, by string) (api.EgressRule, error)
	DeleteRule(env, id, by string) error
	PendingOf(env string) []api.EgressPending
	Decide(env, id string, d api.EgressDecision, by string) (api.EgressDecisionResult, error)
	Unmute(env, machine, by string) bool
	Adopt(env, by string) int
	// ForgetPersonal removes every rule of the environment that is not the Vagrantfile's.
	ForgetPersonal(env, by string) int
	// CA is the environment's CA certificate for HTTPS inspection (never its key); RotateCA makes it again.
	CA(env string) api.EgressCA
	RotateCA(env, by string) (api.EgressCA, error)
	// RotateAuthority makes one of the two CAs (api.CertCAEnvironment or api.CertCAInspection) and its issuer again, and answers both.
	RotateAuthority(env, kind, by string) (api.CertAuthority, error)
	// InspectUnavailable says why a rule that inspects can't be made in the environment ("" when it can): it has no certs plugin turned on.
	InspectUnavailable(env string) string
	// AuthorityOf is the state of the certificate manager as inspection sees it (nil: no rule of the environment inspects).
	AuthorityOf(env string) *api.EgressAuthority
	// InspectionSettings is what the environment's inspected connections do while its certificate manager is not running; SetInspectionSettings
	// is a person's choice of it.
	InspectionSettings(env string) api.EgressInspectionSettings
	SetInspectionSettings(env string, serveCached bool, by string) (api.EgressInspectionSettings, error)
	// UpstreamRequests are the cards that ask a person to trust an upstream's authority; DecideUpstream answers one; TrustChanged says that the
	// environment's trust was changed (the service reads it again).
	UpstreamRequests(env string) []api.CertUpstreamRequest
	DecideUpstream(ctx context.Context, env, id string, d api.CertUpstreamDecision, by string) error
	TrustChanged(env string)
	// ClientCerts lists the client certificates the host presents upstream (never a key); ClientCert returns one with its certificate chain;
	// ImportClientCert keeps a certificate and its key (write-only); DeleteClientCert removes them, refused while rules name it unless force.
	ClientCerts(env string) []api.ClientCert
	ClientCert(env, name string) (api.ClientCert, error)
	ImportClientCert(env string, req api.ClientCertRequest, by string) (api.ClientCert, error)
	DeleteClientCert(env, name string, force bool, by string) error
	Log(env string, since time.Time, limit int) []api.EgressLogEntry
	// Subscribe has a value whenever the overview may have changed.
	Subscribe() (<-chan struct{}, func())
	// SyncSpec makes the rules (and `ask`) of a spec the service's: per machine.
	SyncSpec(env string, machines map[string][]api.EgressRuleSpec, ask map[string]bool) []error
	// SetRates makes the byte rates the spec's machines ask for (`bytes_per_second`; 0: none) the service's, for the environment.
	SetRates(env string, bps map[string]int64)
	// ForgetEnvironment drops everything about an environment.
	ForgetEnvironment(env string)
	// Options is what the daemon's configuration says, for the validation of a spec.
	Options() *api.EgressOptions
	// The rules between the machines of an environment (routed peers; peers.go in the service). A change is sent to the host's firewall before it is
	// kept. PeerPolicyNote says what an environment has that only routed peers can hold ("" for nothing), for the validation of a spec.
	PeerPolicyOf(ctx context.Context, env string) api.PeerPolicy
	PeerRules(ctx context.Context, env string) []api.PeerRule
	AddPeerRule(ctx context.Context, env string, req api.PeerRuleRequest, by string) (api.PeerRule, error)
	DeletePeerRule(ctx context.Context, env, id, by string) error
	SetPeerMode(ctx context.Context, env, mode, by string) (api.PeerPolicy, error)
	PeerPolicyNote(env string) string
	// SyncPeerSpec makes the rules between the machines (and peer_default) a Vagrantfile gives the service's, as a set; AdoptPeerRules makes its allow
	// rules the person's own; PeerDenied is what the host denied between the machines, by their names.
	SyncPeerSpec(ctx context.Context, env string, sp egress.PeerSpec) []error
	AdoptPeerRules(ctx context.Context, env, by string) (int, error)
	PeerDenied(ctx context.Context, env string) api.PeerDenied
}

// egressDecider names who decided: a person at a page, a person at the socket, or incusd's proxy.
func (h *Handler) egressBy() string {
	switch h.d.Kind {
	case Web:
		return "web"
	case Proxy:
		return "incus"
	}
	return "socket"
}

// specOptions is what the validation of a spec needs of the daemon's configuration.
func (h *Handler) specOptions(env string) api.SpecOptions {
	o := api.SpecOptions{ForwardAddress: h.d.ForwardAddress, ReservedPorts: h.d.ReservedPorts, ForceIsolation: h.d.ForceIsolation}
	if h.d.Egress != nil {
		o.Egress = h.egressOptions(env)
	}
	return o
}

// egressOptions is the egress service's options for validating the rules of one environment.
func (h *Handler) egressOptions(env string) *api.EgressOptions {
	eo := h.d.Egress.Options()
	if eo != nil {
		eo.InspectUnavailable = h.d.Egress.InspectUnavailable(env)
		eo.PeerPolicyKept = h.d.Egress.PeerPolicyNote(env)
	}
	return eo
}

// syncEgressSpec hands the rules of a spec that was accepted to the service.
func (h *Handler) syncEgressSpec(env string, spec api.EnvironmentSpec) {
	if h.d.Egress == nil {
		return
	}
	rules := map[string][]api.EgressRuleSpec{}
	ask := map[string]bool{}
	rates := map[string]int64{}
	for _, m := range spec.Machines {
		if m.EffectiveIsolation() == api.IsolationNone {
			continue
		}
		rules[string(m.Name)] = nil
		ask[string(m.Name)] = true
		if m.Egress != nil {
			rules[string(m.Name)] = m.Egress.Allow
			if m.Egress.BytesPerSecond > 0 {
				rates[string(m.Name)] = m.Egress.BytesPerSecond
			}
			if m.Egress.Ask != nil {
				ask[string(m.Name)] = *m.Egress.Ask
			}
		}
	}
	for _, err := range h.d.Egress.SyncSpec(env, rules, ask) {
		h.d.Log.Warn("egress: a rule of the spec was not kept", "environment", env, "error", err)
	}
	h.d.Egress.SetRates(env, rates)
}

// syncPeerSpec hands the rules between the machines that a spec gives (peer_rules, peer_default) to the service: only for the spec of an environment, whole,
// since each `up` replaces them as a set (a launch of one machine is no spec of the environment).
func (h *Handler) syncPeerSpec(ctx context.Context, env string, spec api.EnvironmentSpec) {
	if h.d.Egress == nil {
		return
	}
	sp := egress.PeerSpec{Rules: map[string][]api.PeerRuleRequest{}}
	deny := false
	for _, m := range spec.Machines {
		if m.EffectiveIsolation() != api.IsolationPeers || m.EffectivePeerNetwork() != api.PeerRouted {
			continue
		}
		sp.Machines = append(sp.Machines, string(m.Name))
		if m.Egress != nil {
			if m.Egress.PeerDefault == api.PeerDefaultDeny {
				deny = true
			}
			if len(m.Egress.PeerRules) > 0 {
				sp.Rules[string(m.Name)] = m.Egress.PeerRules
			}
		}
	}
	sp.Deny = deny
	for _, err := range h.d.Egress.SyncPeerSpec(ctx, env, sp) {
		h.d.Log.Warn("egress: a rule of the spec between the machines was not kept", "environment", env, "error", err)
	}
}

// egressOfLaunch hands the egress object of a launch to the service. A launch has no Vagrantfile: the machine's `ask` and byte rate
// are its spec's, but the destinations typed in the form are rules of the person who launched it (source person, made by them:
// they can be changed and deleted like any rule of a person, and egress.spec_rules does not apply to them). Each is for the
// machine. A rule that the cap or the checks refuse now is logged and left out, as a rule of a spec is.
func (h *Handler) egressOfLaunch(env string, machine api.Name, e *api.EgressSpec) {
	if h.d.Egress == nil {
		return
	}
	spec := *e
	spec.Allow = nil
	h.syncEgressSpec(env, api.EnvironmentSpec{Machines: []api.MachineSpec{{Name: machine, Egress: &spec}}})
	h.egressDestinations(env, machine, e)
}

// egressOfAdd is egressOfLaunch for a machine added to an environment: the service replaces what it holds of the whole environment, so it is given the
// whole spec (the typed destinations of every machine left out, as egressOfLaunch leaves them out), and then the destinations typed for this machine.
func (h *Handler) egressOfAdd(env string, machine api.Name, e *api.EgressSpec, whole api.EnvironmentSpec) {
	if h.d.Egress == nil {
		return
	}
	h.syncEgressSpec(env, whole)
	h.egressDestinations(env, machine, e)
}

// egressDestinations makes the destinations typed in a launch form the rules of the person, each for the machine.
func (h *Handler) egressDestinations(env string, machine api.Name, e *api.EgressSpec) {
	for _, r := range e.Allow {
		req := api.EgressRuleRequest{Action: r.Action, Host: r.Host, Proto: r.Proto, Ports: r.Ports, Protocol: r.Protocol, ECH: r.ECH, Methods: r.Methods,
			PathPrefixes: r.PathPrefixes, Inspect: r.Inspect, ClientCert: r.ClientCert, During: r.During, ExpiresIn: r.ExpiresIn, UntilStop: r.UntilStop, Machine: machine}
		if _, err := h.d.Egress.AddRule(env, req, h.egressBy()); err != nil {
			h.d.Log.Warn("egress: a destination of the launch was not kept", "environment", env, "host", r.Host, "error", err)
		}
	}
}

// egressOn answers the people who ask for the feature's objects when the daemon has none.
func (h *Handler) egress(w http.ResponseWriter) (Egress, bool) {
	if h.d.Egress == nil {
		response.Error(w, http.StatusConflict, "this daemon has no egress feature (its engine can't offer machines to it)", &api.ErrorMetadata{Code: api.CodeEgressUnavailable})
		return nil, false
	}
	return h.d.Egress, true
}

// egressPerson is egress for the calls that change what machines may reach: only a person decides. MCP tokens and guests don't
// reach this API at all (MCP is served beside it, and has no tool for it); what is checked here is the origin, as for a secret.
func (h *Handler) egressPerson(w http.ResponseWriter, r *http.Request) (Egress, bool) {
	e, ok := h.egress(w)
	if !ok {
		return nil, false
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "what machines may reach is not decided over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return nil, false
	}
	return e, true
}

func (h *Handler) egressEnv(w http.ResponseWriter, r *http.Request, p params) (Egress, bool) {
	if !name(w, "env", p["env"]) {
		return nil, false
	}
	e, ok := h.egress(w)
	if !ok {
		return nil, false
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return e, true
}

// egressFail maps what the service says to the answer.
func (h *Handler) egressFail(w http.ResponseWriter, r *http.Request, err error) {
	var ref *egress.RefusedError
	var fe *egress.FieldError
	var dec *egress.ErrAlreadyDecided
	var ae *egress.AuthorityError
	var pae *egress.PeerApplyError
	switch {
	case errors.As(err, &ref):
		switch ref.Code {
		case egress.CodeTooManyRules, egress.CodeRuleFromSpec, egress.CodeModeFromSpec, egress.CodeRuleFromDaemon, egress.CodeClientCertInUse, egress.CodeTooManyClientCerts:
			response.Error(w, http.StatusConflict, ref.Why, &api.ErrorMetadata{Code: ref.Code})
		default:
			field := ref.Field
			if field == "" {
				field = "host"
			}
			response.Invalid(w, api.FieldErrors{{Pointer: "/" + field, Reason: ref.Why, Code: ref.Code}})
		}
	case errors.As(err, &fe):
		response.InvalidField(w, "/"+fe.Field, fe.Why)
	case errors.As(err, &dec):
		response.Error(w, http.StatusConflict, err.Error(), &api.ErrorMetadata{Code: api.CodeAlreadyDecided})
	case errors.As(err, &pae):
		response.Error(w, http.StatusBadGateway, err.Error(), &api.ErrorMetadata{Code: api.CodePeersApplyFailed})
	case errors.Is(err, egress.ErrPeersUnsupported):
		response.Error(w, http.StatusConflict, err.Error(), &api.ErrorMetadata{Code: api.CodeEgressUnavailable})
	case errors.Is(err, egress.ErrNoRule), errors.Is(err, egress.ErrNoPending), errors.Is(err, egress.ErrNoClientCert):
		response.NotFound(w, err.Error())
	case errors.Is(err, egress.ErrNoUpstreamRequest):
		response.Error(w, http.StatusNotFound, err.Error(), &api.ErrorMetadata{Code: api.CodeNoSuchRequest})
	case errors.Is(err, egress.ErrAuthorityOff):
		response.Error(w, http.StatusConflict, err.Error(), &api.ErrorMetadata{Code: api.CodePluginOff})
	case errors.Is(err, egress.ErrAuthorityDown):
		response.Error(w, http.StatusServiceUnavailable, err.Error(), &api.ErrorMetadata{Code: api.CodePluginDown})
	case errors.As(err, &ae):
		switch ae.Code {
		case api.CodeNoSuchCertificate:
			response.Error(w, http.StatusNotFound, ae.Why, &api.ErrorMetadata{Code: ae.Code})
		case api.CodeCertNameTaken:
			response.Error(w, http.StatusConflict, ae.Why, &api.ErrorMetadata{Code: ae.Code})
		default:
			response.InvalidField(w, "/"+ae.Field, ae.Why)
		}
	default:
		h.fail(w, r, err)
	}
}

func (h *Handler) getEgress(w http.ResponseWriter, r *http.Request, _ params) {
	if h.d.Egress == nil {
		response.Sync(w, api.EgressOverview{Helper: api.EgressHelper{State: "unsupported"}, Settings: api.EgressSettings{AllowVia: []string{}, ForceIsolation: api.IsolationNone}, Pending: []api.EgressPending{}, Authorities: []api.EgressAuthority{}, UpstreamRequests: []api.CertUpstreamRequest{}})
		return
	}
	response.Sync(w, h.d.Egress.Overview())
}

func (h *Handler) getEnvironmentEgress(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, e.Environment(p["env"]))
}

func (h *Handler) getMachineEgress(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	if _, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"]); err != nil {
		h.fail(w, r, err)
		return
	}
	if h.d.Egress != nil {
		if v, ok := h.d.Egress.MachineEgress(p["env"], p["machine"]); ok {
			response.Sync(w, v)
			return
		}
	}
	response.Sync(w, api.EgressMachine{Environment: api.Name(p["env"]), Machine: api.Name(p["machine"]), Isolation: api.IsolationNone, Via: api.EgressNone, State: "off",
		Lookups: []api.EgressLookup{}})
}

func (h *Handler) unmuteMachineEgress(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	e, ok := h.egressPerson(w, r)
	if !ok {
		return
	}
	if _, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"]); err != nil {
		h.fail(w, r, err)
		return
	}
	e.Unmute(p["env"], p["machine"], h.egressBy())
	v, _ := e.MachineEgress(p["env"], p["machine"])
	if v.Machine == "" {
		v = api.EgressMachine{Environment: api.Name(p["env"]), Machine: api.Name(p["machine"]), State: "off", Via: api.EgressNone, Lookups: []api.EgressLookup{}}
	}
	response.Sync(w, v)
}

func (h *Handler) listEgressRules(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, e.Rules(p["env"]))
}

func (h *Handler) addEgressRule(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	var req api.EgressRuleRequest
	if !h.body(w, r, &req) || !h.egressMachine(w, r, p["env"], req) {
		return
	}
	rule, err := e.AddRule(p["env"], req, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, rule)
}

// egressMachine checks that the machine a rule names exists.
func (h *Handler) egressMachine(w http.ResponseWriter, r *http.Request, env string, req api.EgressRuleRequest) bool {
	if req.Machine == "" {
		return true
	}
	if _, err := h.d.Engine.GetMachine(r.Context(), env, string(req.Machine)); err != nil {
		response.InvalidField(w, "/machine", "no machine of that name in the environment")
		return false
	}
	return true
}

func (h *Handler) updateEgressRule(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	var req api.EgressRuleRequest
	if !h.body(w, r, &req) || !h.egressMachine(w, r, p["env"], req) {
		return
	}
	rule, err := e.UpdateRule(p["env"], p["id"], req, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, rule)
}

func (h *Handler) deleteEgressRule(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	if err := e.DeleteRule(p["env"], p["id"], h.egressBy()); err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Empty(w)
}

func (h *Handler) adoptEgressRules(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	adopted := api.EgressAdopted{Adopted: e.Adopt(p["env"], h.egressBy())}
	n, err := e.AdoptPeerRules(r.Context(), p["env"], h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	adopted.PeerRules = n
	response.Sync(w, adopted)
}

func (h *Handler) forgetEgressRules(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	response.Sync(w, api.EgressForgotten{Forgotten: e.ForgetPersonal(p["env"], h.egressBy())})
}

func (h *Handler) listEgressPending(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, e.PendingOf(p["env"]))
}

func (h *Handler) decideEgressPending(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	var req api.EgressDecision
	if !h.body(w, r, &req) {
		return
	}
	if req.Rule != nil {
		if errs := api.ValidateEgressRuleSpec(*req.Rule, h.egressOptions(p["env"])); len(errs) > 0 {
			for i := range errs {
				errs[i].Pointer = "/rule" + errs[i].Pointer
			}
			response.Invalid(w, errs)
			return
		}
	}
	res, err := e.Decide(p["env"], p["id"], req, h.egressBy())
	var already *egress.ErrAlreadyDecided
	if errors.As(err, &already) {
		// The answer that stands goes with the refusal, so that a window can say what was decided.
		response.Error(w, http.StatusConflict, err.Error(), &api.ErrorMetadata{Code: api.CodeAlreadyDecided, Pending: &res.Pending})
		return
	}
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, res)
}

func (h *Handler) getEgressLog(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	var since time.Time
	if v := r.URL.Query().Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			response.InvalidField(w, "/since", "not an RFC 3339 time")
			return
		}
		since = t
	}
	limit := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 500 {
			response.InvalidField(w, "/limit", "not a number between 1 and 500")
			return
		}
		limit = n
	}
	response.Sync(w, api.EgressLog{Entries: e.Log(p["env"], since, limit)})
}

// egressOverview is what the `egress` event carries.
func (h *Handler) egressOverview(_ context.Context) api.EgressOverview {
	return h.d.Egress.Overview()
}

func (h *Handler) getEgressCA(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, e.CA(p["env"]))
}

func (h *Handler) rotateEgressCA(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	ca, err := e.RotateCA(p["env"], h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, ca)
}

func (h *Handler) getEgressInspection(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, e.InspectionSettings(p["env"]))
}

func (h *Handler) setEgressInspection(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	var req api.EgressInspectionRequest
	if !h.body(w, r, &req) {
		return
	}
	out, err := e.SetInspectionSettings(p["env"], req.ServeCachedLeaves, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, out)
}

// ---- a plugin's way out ----

// egressPlugin checks the environment and the plugin's name, and that the plugin has a way out of its own.
func (h *Handler) egressPlugin(w http.ResponseWriter, r *http.Request, p params) (Egress, api.EgressPlugin, bool) {
	if !h.names(w, p, "env", "plugin") {
		return nil, api.EgressPlugin{}, false
	}
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return nil, api.EgressPlugin{}, false
	}
	v, ok := e.PluginEgress(p["env"], p["plugin"])
	if !ok {
		response.NotFound(w, "the plugin "+p["plugin"]+" has no way out of its own in this environment (it is not turned on, or its manifest asks for none)")
		return nil, api.EgressPlugin{}, false
	}
	return e, v, true
}

func (h *Handler) getPluginEgress(w http.ResponseWriter, r *http.Request, p params) {
	_, v, ok := h.egressPlugin(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, v)
}

func (h *Handler) listPluginEgressRules(w http.ResponseWriter, r *http.Request, p params) {
	e, _, ok := h.egressPlugin(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, e.PluginRules(p["env"], p["plugin"]))
}

func (h *Handler) addPluginEgressRule(w http.ResponseWriter, r *http.Request, p params) {
	e, _, ok := h.egressPlugin(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	var req api.EgressRuleRequest
	if !h.body(w, r, &req) {
		return
	}
	rule, err := e.AddPluginRule(p["env"], p["plugin"], req, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, rule)
}

func (h *Handler) updatePluginEgressRule(w http.ResponseWriter, r *http.Request, p params) {
	e, _, ok := h.egressPlugin(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	var req api.EgressRuleRequest
	if !h.body(w, r, &req) {
		return
	}
	rule, err := e.UpdatePluginRule(p["env"], p["plugin"], p["id"], req, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, rule)
}

func (h *Handler) deletePluginEgressRule(w http.ResponseWriter, r *http.Request, p params) {
	e, _, ok := h.egressPlugin(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	if err := e.DeletePluginRule(p["env"], p["plugin"], p["id"], h.egressBy()); err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Empty(w)
}

// getPeers answers the rules between the machines of an environment, and what the host holds of them.
func (h *Handler) getPeers(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, e.PeerPolicyOf(r.Context(), p["env"]))
}

// getPeersDenied answers what the host denied between the machines of an environment lately.
func (h *Handler) getPeersDenied(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, e.PeerDenied(r.Context(), p["env"]))
}

func (h *Handler) listPeerRules(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, e.PeerRules(r.Context(), p["env"]))
}

func (h *Handler) addPeerRule(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	var req api.PeerRuleRequest
	if !h.body(w, r, &req) {
		return
	}
	rule, err := e.AddPeerRule(r.Context(), p["env"], req, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, rule)
}

func (h *Handler) deletePeerRule(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	if err := e.DeletePeerRule(r.Context(), p["env"], p["id"], h.egressBy()); err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Empty(w)
}

func (h *Handler) setPeersMode(w http.ResponseWriter, r *http.Request, p params) {
	e, ok := h.egressEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.egressPerson(w, r); !ok {
		return
	}
	var req api.PeerModeRequest
	if !h.body(w, r, &req) {
		return
	}
	pol, err := e.SetPeerMode(r.Context(), p["env"], req.Mode, h.egressBy())
	if err != nil {
		h.egressFail(w, r, err)
		return
	}
	response.Sync(w, pol)
}
