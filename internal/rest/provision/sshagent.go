package provision

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"

	"github.com/coder/websocket"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/sshagent"
)

// SSHAgent is the ssh-agent service as the handlers need it (internal/sshagent.Service implements it).
type SSHAgent interface {
	Overview(ctx context.Context) api.SSHAgentOverview
	Machine(env, machine string) api.SSHAgentMachine
	SetPerson(env, machine string, p api.SSHAgentPolicy, by string) (api.SSHAgentMachine, error)
	ClearPerson(env, machine, by string) api.SSHAgentMachine
	Pending(env string) []api.SSHAgentAsked
	Decide(env, id string, d api.SSHAgentDecision, by string) (api.SSHAgentAsked, error)
	Log(env string) api.SSHAgentLog
	Subscribe() (<-chan struct{}, func())
	CheckOffer(env, machine string) error
	ServeLease(ctx context.Context, env, machine string, conn net.Conn) error
	ServeConnect(ctx context.Context, env, machine, lease string, rw io.ReadWriteCloser) error
	SyncPolicies(env string, machines map[string]api.SSHAgentPolicy) []error
}

func (h *Handler) sshAgentOverview(ctx context.Context) api.SSHAgentOverview {
	return h.d.SSHAgent.Overview(ctx)
}

// syncSSHAgentSpec hands the agent policy of a machine that a launch made to the service. (The policies of an environment's spec
// reach it through the service contract, internal/service: SyncSpec, MachineGone and EnvironmentGone.)
func (h *Handler) syncSSHAgentSpec(env string, spec api.EnvironmentSpec) {
	if h.d.SSHAgent == nil {
		return
	}
	ms := map[string]api.SSHAgentPolicy{}
	for _, m := range spec.Machines {
		if m.SSH.ForwardAgent {
			ms[string(m.Name)] = sshagent.PolicyOfSpec(true, m.SSH.Agent)
		}
	}
	for _, err := range h.d.SSHAgent.SyncPolicies(env, ms) {
		h.d.Log.Warn("ssh-agent: an entry of the spec's policy can't be used; what it would have allowed is refused", "environment", env, "error", err)
	}
}

func (h *Handler) sshAgent(w http.ResponseWriter) (SSHAgent, bool) {
	if h.d.SSHAgent == nil {
		response.Error(w, http.StatusConflict, sshagent.ErrOff.Error(), &api.ErrorMetadata{Code: api.CodeSSHAgentOff})
		return nil, false
	}
	return h.d.SSHAgent, true
}

// sshAgentPerson is sshAgent for what a person decides: the origin is checked as for egress.
func (h *Handler) sshAgentPerson(w http.ResponseWriter, r *http.Request) (SSHAgent, bool) {
	s, ok := h.sshAgent(w)
	if !ok {
		return nil, false
	}
	if insecureOrigin(r) {
		response.Error(w, http.StatusForbidden, "what machines may sign is not decided over plain http: open the web UI at an https address, or at the loopback address, or use the command line or the Unix socket", &api.ErrorMetadata{Code: api.CodeInsecureOrigin})
		return nil, false
	}
	return s, true
}

func (h *Handler) sshAgentEnv(w http.ResponseWriter, r *http.Request, p params) (SSHAgent, bool) {
	if !name(w, "env", p["env"]) {
		return nil, false
	}
	s, ok := h.sshAgent(w)
	if !ok {
		return nil, false
	}
	if _, err := h.d.Engine.GetEnvironment(r.Context(), p["env"]); err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return s, true
}

func (h *Handler) sshAgentMachine(w http.ResponseWriter, r *http.Request, p params) (SSHAgent, bool) {
	if !h.names(w, p, "env", "machine") {
		return nil, false
	}
	s, ok := h.sshAgent(w)
	if !ok {
		return nil, false
	}
	if _, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"]); err != nil {
		h.fail(w, r, err)
		return nil, false
	}
	return s, true
}

// sshAgentFail maps what the service says to the answer.
func (h *Handler) sshAgentFail(w http.ResponseWriter, r *http.Request, err error) {
	var fe *sshagent.FieldError
	switch {
	case errors.As(err, &fe):
		errs := api.FieldErrors{}
		for _, e := range fe.Errs {
			errs = append(errs, api.FieldError{Pointer: sshAgentPointer(e.Error()), Reason: e.Error()})
		}
		response.Invalid(w, errs)
	case errors.Is(err, sshagent.ErrOff):
		response.Error(w, http.StatusConflict, err.Error(), &api.ErrorMetadata{Code: api.CodeSSHAgentOff})
	case errors.Is(err, sshagent.ErrNotEnabled):
		response.Error(w, http.StatusConflict, err.Error(), &api.ErrorMetadata{Code: api.CodeSSHAgentNotEnabled})
	case errors.Is(err, host.ErrSSHAgentUnsupported):
		response.Error(w, http.StatusConflict, err.Error(), &api.ErrorMetadata{Code: api.CodeSSHAgentUnsupported})
	case errors.Is(err, sshagent.ErrAlreadyDecided):
		response.Error(w, http.StatusConflict, err.Error(), &api.ErrorMetadata{Code: api.CodeAlreadyDecided})
	case errors.Is(err, sshagent.ErrNotFound), errors.Is(err, sshagent.ErrNoLease):
		response.NotFound(w, err.Error())
	default:
		h.fail(w, r, err)
	}
}

func (h *Handler) getSSHAgent(w http.ResponseWriter, r *http.Request, _ params) {
	if h.d.SSHAgent == nil {
		response.Sync(w, api.SSHAgentOverview{Global: api.SSHAgentGlobal{State: "absent"}, Pending: []api.SSHAgentAsked{}})
		return
	}
	response.Sync(w, h.d.SSHAgent.Overview(r.Context()))
}

func (h *Handler) getMachineSSHAgent(w http.ResponseWriter, r *http.Request, p params) {
	if !h.names(w, p, "env", "machine") {
		return
	}
	if _, err := h.d.Engine.GetMachine(r.Context(), p["env"], p["machine"]); err != nil {
		h.fail(w, r, err)
		return
	}
	if h.d.SSHAgent == nil {
		response.Sync(w, api.SSHAgentMachine{Environment: p["env"], Machine: p["machine"], Origin: "off", Global: "absent"})
		return
	}
	response.Sync(w, h.d.SSHAgent.Machine(p["env"], p["machine"]))
}

func (h *Handler) putMachineSSHAgent(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.sshAgentMachine(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.sshAgentPerson(w, r); !ok {
		return
	}
	var req api.SSHAgentPolicy
	if !h.body(w, r, &req) {
		return
	}
	v, err := s.SetPerson(p["env"], p["machine"], req, h.egressBy())
	if err != nil {
		h.sshAgentFail(w, r, err)
		return
	}
	response.Sync(w, v)
}

func (h *Handler) deleteMachineSSHAgent(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.sshAgentMachine(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.sshAgentPerson(w, r); !ok {
		return
	}
	response.Sync(w, s.ClearPerson(p["env"], p["machine"], h.egressBy()))
}

func (h *Handler) listSSHAgentPending(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.sshAgentEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, s.Pending(p["env"]))
}

func (h *Handler) decideSSHAgentPending(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.sshAgentEnv(w, r, p)
	if !ok {
		return
	}
	if _, ok := h.sshAgentPerson(w, r); !ok {
		return
	}
	var req api.SSHAgentDecision
	if !h.body(w, r, &req) {
		return
	}
	res, err := s.Decide(p["env"], p["id"], req, h.egressBy())
	if err != nil {
		h.sshAgentFail(w, r, err)
		return
	}
	response.Sync(w, res)
}

func (h *Handler) getSSHAgentLog(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.sshAgentEnv(w, r, p)
	if !ok {
		return
	}
	response.Sync(w, s.Log(p["env"]))
}

// sshAgentLease takes the agent of a command line: a WebSocket on which the daemon is the mux client; the first message names the lease.
func (h *Handler) sshAgentLease(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.sshAgentMachine(w, r, p)
	if !ok {
		return
	}
	if err := s.CheckOffer(p["env"], p["machine"]); err != nil {
		h.sshAgentFail(w, r, err)
		return
	}
	conn, err := websocket.Accept(w, r, wsOptions(r, nil))
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	nc := websocket.NetConn(ctx, conn, websocket.MessageBinary)
	if err := s.ServeLease(ctx, p["env"], p["machine"], nc); err != nil {
		h.log.Debug("ssh-agent lease ended", "env", p["env"], "machine", p["machine"], "error", err)
		_ = conn.Close(websocket.StatusInternalError, "lease failed")
		return
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

// sshAgentConnect serves one connection of a command line's relay as if a program of the machine had made it.
func (h *Handler) sshAgentConnect(w http.ResponseWriter, r *http.Request, p params) {
	s, ok := h.sshAgentMachine(w, r, p)
	if !ok {
		return
	}
	lease := r.URL.Query().Get("lease")
	if err := s.CheckOffer(p["env"], p["machine"]); err != nil {
		h.sshAgentFail(w, r, err)
		return
	}
	conn, err := websocket.Accept(w, r, wsOptions(r, nil))
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	nc := websocket.NetConn(ctx, conn, websocket.MessageBinary)
	if err := s.ServeConnect(ctx, p["env"], p["machine"], lease, nc); err != nil {
		h.log.Debug("ssh-agent connection ended", "env", p["env"], "machine", p["machine"], "error", err)
		_ = conn.Close(websocket.StatusPolicyViolation, "refused")
		return
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
}

var sshAgentField = regexp.MustCompile(`^(keys|hosts)\[(\d+)\]|^(confirm|source)\b`)

// sshAgentPointer turns the start of a policy complaint (keys[2]: ..., hosts[0]: ..., confirm: ...) into the pointer of the field.
func sshAgentPointer(msg string) string {
	m := sshAgentField.FindStringSubmatch(msg)
	switch {
	case m == nil:
		return ""
	case m[3] != "":
		return "/" + m[3]
	}
	return "/" + m[1] + "/" + m[2]
}
