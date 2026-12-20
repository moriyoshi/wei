package provision

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/rest/response"
)

// Tailnet is what the handlers need of the Tailscale feature (package
// tailnet). A handler without one answers as a daemon that has it off.
type Tailnet interface {
	Overview(ctx context.Context) api.TailnetOverview
	Machine(ctx context.Context, env, machine string) (api.TailnetMachine, error)
	Enable(ctx context.Context, env, machine string, req api.TailnetRequest) (api.TailnetMachine, error)
	Disable(ctx context.Context, env, machine string) error
	// Every machine of an environment at once, with one result per machine; and the environment's default for machines made later.
	EnableAll(ctx context.Context, env string, req api.TailnetMembersRequest) (api.TailnetMembersResult, error)
	DisableAll(ctx context.Context, env string) (api.TailnetMembersResult, error)
	ClearDefault(ctx context.Context, env string) error
	// The auth key is write-only: whether it is there, set (checked for its form), remove.
	AuthKeySet() bool
	SetAuthKey(key string) error
	ClearAuthKey() error
	// An environment's own auth key (also write-only).
	EnvKey(ctx context.Context, env string) (api.TailnetEnvKey, error)
	SetEnvKey(ctx context.Context, env, key string, ephemeral bool) (api.TailnetEnvKey, error)
	ClearEnvKey(ctx context.Context, env string) (api.TailnetEnvKey, error)
	// Funnel (docs/tailscale.md): the rule on a public port, opened by a person (by says through which door), closed, and an ask of a
	// Vagrantfile declined.
	FunnelPort(ctx context.Context, env, machine string, public int) (api.TailnetFunnelPort, error)
	OpenFunnel(ctx context.Context, env, machine string, public int, req api.TailnetFunnelRequest, by string) (api.TailnetFunnelRule, error)
	CloseFunnel(ctx context.Context, env, machine string, public int, by string) error
	DeclineFunnel(ctx context.Context, env, machine string, public int, by string) error
	// Subscribe has a value whenever the overview may have changed.
	Subscribe() (<-chan struct{}, func())
}

// TailnetFeature is what a Tailnet that can be turned on and off while the daemon runs adds: Active says whether the feature is on
// (the handlers answer as for a daemon that has none when it is not), and Switch turns it on or off.
type TailnetFeature interface {
	Active() bool
	Switch(ctx context.Context, on bool) (api.TailnetOverview, error)
}

// TailnetOffMessage is what a person is told when the feature is not turned on.
const TailnetOffMessage = "Tailscale is turned off: turn it on with `wei tailnet on`, or with the switch on the Tailnet page of the web UI (see docs/tailscale.md)"

// tailnet is the feature when it is on, else nil.
func (h *Handler) tailnet() Tailnet {
	t := h.d.Tailnet
	if t == nil {
		return nil
	}
	if f, ok := t.(TailnetFeature); ok && !f.Active() {
		return nil
	}
	return t
}

func (h *Handler) putTailnet(w http.ResponseWriter, r *http.Request, _ params) {
	f, ok := h.d.Tailnet.(TailnetFeature)
	if !ok {
		response.Error(w, http.StatusConflict, "this daemon has the feature turned on or off in its configuration only: set `tailscale: {enabled: true}` in /etc/wei/config.yaml and restart weid", &api.ErrorMetadata{Code: api.CodeTailnetLocked})
		return
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "the feature is not turned on or off over plain http at an address that is not loopback: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return
	}
	var req api.TailnetSwitchRequest
	if !h.body(w, r, &req) {
		return
	}
	o, err := f.Switch(r.Context(), req.Enabled)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, o)
}

func (h *Handler) getTailnet(w http.ResponseWriter, r *http.Request, _ params) {
	response.Sync(w, h.tailnetOverview(r.Context()))
}

// tailnetOverview is the answer of GET /tailnet and the payload of its event.
func (h *Handler) tailnetOverview(ctx context.Context) api.TailnetOverview {
	if h.d.Tailnet == nil {
		return api.TailnetOverview{Problems: []string{TailnetOffMessage}, Machines: []api.TailnetMachine{}, EnvironmentKeys: []api.TailnetEnvKey{}, EnvironmentDefaults: []api.TailnetEnvDefault{}}
	}
	return h.d.Tailnet.Overview(ctx)
}

func (h *Handler) getMachineTailnet(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	if h.tailnet() == nil {
		// A machine can't be a member of what is off: it says so, and the machine must still exist.
		if _, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"]); err != nil {
			h.fail(w, r, err)
			return
		}
		response.Sync(w, api.TailnetMachine{Environment: api.Name(p["env"]), Machine: api.Name(p["machine"]), State: api.TailnetOff})
		return
	}
	m, err := h.tailnet().Machine(r.Context(), p["env"], p["machine"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, m)
}

func (h *Handler) enableMachineTailnet(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	var req api.TailnetRequest
	if !h.body(w, r, &req) {
		return
	}
	if h.tailnet() == nil {
		response.Error(w, http.StatusConflict, TailnetOffMessage, &api.ErrorMetadata{Code: api.CodeTailnetOff})
		return
	}
	m, err := h.tailnet().Enable(r.Context(), p["env"], p["machine"], req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, m)
}

func (h *Handler) disableMachineTailnet(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	if h.tailnet() == nil {
		response.Empty(w) // nothing was a member
		return
	}
	if err := h.tailnet().Disable(r.Context(), p["env"], p["machine"]); err != nil {
		h.fail(w, r, err)
		return
	}
	response.Empty(w)
}

// insecureOrigin is a request that came over plain http at an address that is not loopback: through a public URL without
// TLS. A secret is not taken there.
func insecureOrigin(r *http.Request) bool {
	o := OriginFrom(r.Context())
	return strings.HasPrefix(o, "http://")
}

// tooManyAttempts is an error that says the same attempt was made too often (the answer is 429).
func tooManyAttempts(err error) bool {
	var t interface{ TooManyAttempts() bool }
	return errors.As(err, &t) && t.TooManyAttempts()
}

func (h *Handler) tailnetKey(w http.ResponseWriter) (Tailnet, bool) {
	if h.tailnet() == nil {
		response.Error(w, http.StatusConflict, TailnetOffMessage, &api.ErrorMetadata{Code: api.CodeTailnetOff})
		return nil, false
	}
	return h.tailnet(), true
}

func (h *Handler) getTailnetAuthKey(w http.ResponseWriter, r *http.Request, _ params) {
	t, ok := h.tailnetKey(w)
	if !ok {
		return
	}
	response.Sync(w, api.TailnetAuthKey{AuthKeySet: t.AuthKeySet()})
}

func (h *Handler) putTailnetAuthKey(w http.ResponseWriter, r *http.Request, _ params) {
	t, ok := h.tailnetKey(w)
	if !ok {
		return
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "an auth key is not taken over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return
	}
	var req api.TailnetAuthKeyRequest
	if !h.body(w, r, &req) {
		return
	}
	switch err := t.SetAuthKey(req.AuthKey); {
	case err == nil:
		response.Sync(w, api.TailnetAuthKey{AuthKeySet: t.AuthKeySet()})
	case tooManyAttempts(err):
		response.Error(w, http.StatusTooManyRequests, err.Error(), &api.ErrorMetadata{Code: api.CodeTooManyAttempts})
	default:
		h.fail(w, r, err)
	}
}

func (h *Handler) deleteTailnetAuthKey(w http.ResponseWriter, r *http.Request, _ params) {
	t, ok := h.tailnetKey(w)
	if !ok {
		return
	}
	if err := t.ClearAuthKey(); err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, api.TailnetAuthKey{AuthKeySet: t.AuthKeySet()})
}

// programAway is an error that says the host program is not there to keep a key (the answer is 503).
func programAway(err error) bool {
	var t interface{ ProgramAway() bool }
	return errors.As(err, &t) && t.ProgramAway()
}

func (h *Handler) getEnvironmentTailnetKey(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env") {
		return
	}
	t, ok := h.tailnetKey(w)
	if !ok {
		return
	}
	v, err := t.EnvKey(r.Context(), p["env"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) putEnvironmentTailnetKey(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env") {
		return
	}
	t, ok := h.tailnetKey(w)
	if !ok {
		return
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "an auth key is not taken over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return
	}
	var req api.TailnetEnvKeyRequest
	if !h.body(w, r, &req) {
		return
	}
	v, err := t.SetEnvKey(r.Context(), p["env"], req.AuthKey, req.Ephemeral)
	switch {
	case err == nil:
		response.Sync(w, v)
	case tooManyAttempts(err):
		response.Error(w, http.StatusTooManyRequests, err.Error(), &api.ErrorMetadata{Code: api.CodeTooManyAttempts})
	case programAway(err):
		response.Error(w, http.StatusServiceUnavailable, err.Error(), &api.ErrorMetadata{Code: api.CodeProgramAway})
	default:
		h.fail(w, r, err)
	}
}

func (h *Handler) deleteEnvironmentTailnetKey(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env") {
		return
	}
	t, ok := h.tailnetKey(w)
	if !ok {
		return
	}
	v, err := t.ClearEnvKey(r.Context(), p["env"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) enableEnvironmentTailnetMembers(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env") {
		return
	}
	var req api.TailnetMembersRequest
	if !h.body(w, r, &req) {
		return
	}
	t, ok := h.tailnetKey(w)
	if !ok {
		return
	}
	res, err := t.EnableAll(r.Context(), p["env"], req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, res)
}

func (h *Handler) disableEnvironmentTailnetMembers(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env") {
		return
	}
	t, ok := h.tailnetKey(w)
	if !ok {
		return
	}
	res, err := t.DisableAll(r.Context(), p["env"])
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, res)
}

func (h *Handler) deleteEnvironmentTailnetDefault(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env") {
		return
	}
	t, ok := h.tailnetKey(w)
	if !ok {
		return
	}
	if err := t.ClearDefault(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return
	}
	response.Empty(w)
}

// funnelPublic reads the public port of a Funnel route; a port that Funnel does not serve is a 400 naming it.
func funnelPublic(w http.ResponseWriter, p params) (int, bool) {
	n, ok := api.ParseFunnelPublicPort(p["public_port"])
	if !ok {
		response.Invalid(w, api.FieldErrors{{Pointer: "/public_port", Reason: "must be 443, 8443 or 10000: the only ports that Funnel serves"}})
	}
	return n, ok
}

func (h *Handler) getMachineTailnetFunnel(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	public, ok := funnelPublic(w, p)
	if !ok {
		return
	}
	if h.tailnet() == nil {
		// Off: the machine must still exist, and nothing is open.
		if _, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"]); err != nil {
			h.fail(w, r, err)
			return
		}
		response.Sync(w, api.TailnetFunnelPort{Environment: api.Name(p["env"]), Machine: api.Name(p["machine"]), PublicPort: public, Notice: api.FunnelNotice})
		return
	}
	v, err := h.tailnet().FunnelPort(r.Context(), p["env"], p["machine"], public)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, v)
}

// openMachineTailnetFunnel is a person's act, and only a person's: the routes are those of the web UI's login, the Unix socket and incusd's
// proxy, which no MCP token, machine or program reaches. Not over plain http at an address that is not loopback, and never without the typed address.
func (h *Handler) openMachineTailnetFunnel(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	public, ok := funnelPublic(w, p)
	if !ok {
		return
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "a service is not made public over plain http at an address that is not loopback: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return
	}
	var req api.TailnetFunnelRequest
	if !h.body(w, r, &req) {
		return
	}
	if h.tailnet() == nil {
		response.Error(w, http.StatusConflict, TailnetOffMessage, &api.ErrorMetadata{Code: api.CodeTailnetOff})
		return
	}
	v, err := h.tailnet().OpenFunnel(r.Context(), p["env"], p["machine"], public, req, h.egressBy())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) closeMachineTailnetFunnel(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	public, ok := funnelPublic(w, p)
	if !ok {
		return
	}
	if h.tailnet() == nil {
		response.Empty(w) // nothing was open
		return
	}
	if err := h.tailnet().CloseFunnel(r.Context(), p["env"], p["machine"], public, h.egressBy()); err != nil {
		h.fail(w, r, err)
		return
	}
	response.Empty(w)
}

func (h *Handler) declineMachineTailnetFunnel(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	public, ok := funnelPublic(w, p)
	if !ok {
		return
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "what a machine's Vagrantfile asks of Funnel is not answered over plain http at an address that is not loopback: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return
	}
	if h.tailnet() == nil {
		response.Error(w, http.StatusConflict, TailnetOffMessage, &api.ErrorMetadata{Code: api.CodeTailnetOff})
		return
	}
	if err := h.tailnet().DeclineFunnel(r.Context(), p["env"], p["machine"], public, h.egressBy()); err != nil {
		h.fail(w, r, err)
		return
	}
	response.Empty(w)
}
