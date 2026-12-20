// Package narrow is the daemon's narrow socket: a second Unix socket for a
// program that offers machines to another network (wei-tailscale).
// It is not the API socket, which is root-equivalent. It answers three things
// for the machines that a policy enables, and refuses everything else, naming
// what it is refusing:
//
//	GET /machines                                  the enabled machines
//	GET /machines/{env}/{machine}/session          a shell or one command (WebSocket)
//	GET /machines/{env}/{machine}/ports/{port}     a TCP connection to an enabled port (Upgrade: tcp)
//	POST /machines/{env}/{machine}/link            the machine's network link: the body is the address and names it
//	                                               asks for, the answer (Upgrade: tcp) the stream of its packets
//	DELETE /machines/{env}/{machine}/link          takes the link away
//	PUT /status                                    what the program says about its devices (for the people who ask the daemon)
//	GET /env-keys/pending                          the auth keys that people have just given to environments, not yet kept
//	PUT /env-keys/{env}/stored                     the program says that it kept one (or could not); the daemon forgets it then
//
// The program that uses it is not trusted with more than that: it can't list
// disabled machines, can't reach a port that isn't enabled, and can't pick a
// user the machine's settings don't allow.
package narrow

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// Engine is what the socket needs of the supervisor.
type Engine interface {
	engine.Narrow
	engine.Linker
	GetMachine(ctx context.Context, env, machine string) (api.Machine, error)
	// MachineID is what the machine is, apart from its name: it is different
	// for a machine made again under the same name (Incus's volatile.uuid).
	MachineID(ctx context.Context, env, machine string) (string, error)
	Terminal(ctx context.Context, env, machine string, size api.TerminalSize, stream io.ReadWriter, resize <-chan api.TerminalSize) (exitCode int, err error)
}

// Rule enables one machine.
type Rule struct {
	Env     string `json:"env"`
	Machine string `json:"machine"`
	// Node is the label that the device asks for (label.go). Empty: DeviceLabel of the two names.
	Node string `json:"node,omitempty"`
	// Instance is the identity of the machine that the person enabled (what
	// MachineID says; `incus config get <instance> volatile.uuid`). A machine
	// made again under the same name has another one and is not enabled: a
	// person enables it again. A rule without one enables nothing.
	Instance string `json:"instance,omitempty"`
	// FollowRecreate: the person said that the rule is also for a machine that
	// `up` makes again under the same name in the same environment (it then
	// goes by the name and Instance is not looked at).
	FollowRecreate bool `json:"follow_recreate,omitempty"`
	// Users are the names a session may ask for. Empty means the machine's
	// normal user only. Any other name is refused: only the normal user's
	// shell exists in the engine today.
	Users []string `json:"users,omitempty"`
	// Ports are the machine's loopback TCP ports that may be reached.
	Ports []int `json:"ports,omitempty"`
	// SSH: the person chose that the device answers on port 22 with the
	// network's own SSH server, whose sessions become shells and commands of
	// the machine's normal user (the session call). Without it the call is refused.
	SSH bool `json:"ssh,omitempty"`
	// Link, when set, gives the machine a network link: it is a member of
	// the other network with an address of its own.
	Link *LinkRule `json:"link,omitempty"`
	// Funnel are the machine's open Funnel rules (funnel.go): public ports of the device that lead to a port of the machine's loopback. A
	// rule is only served for the machine that the person opened it for, whatever FollowRecreate says.
	Funnel []FunnelPort `json:"funnel,omitempty"`
	// Key is the auth key the device joins with: "environment" when the machine's environment has one of its own (the program
	// keeps it; Ephemeral says how the devices registered with it are), else "host" (the host-wide key).
	Key       string `json:"key,omitempty"`
	Ephemeral bool   `json:"ephemeral,omitempty"`
}

// EnvKeyInfo says that an environment has an auth key of its own, which the program keeps. The key is not here.
type EnvKeyInfo struct {
	Env       string `json:"env"`
	Ephemeral bool   `json:"ephemeral,omitempty"`
}

// LinkRule says what the link of a machine may be.
type LinkRule struct {
	// IncomingOnly: the other network connects to the machine, and the machine
	// answers; it starts no connection of its own. The program that carries
	// the packets enforces it.
	IncomingOnly bool `json:"incoming_only,omitempty"`
	// DNS: names of the other network may be asked for in the machine.
	DNS bool `json:"dns,omitempty"`
}

// Policy lists the enabled machines.
type Policy struct {
	Machines []Rule `json:"machines"`
	// EnvKeys are the environments that have a key of their own. A key that the program keeps for any other environment is
	// deleted by it (the environment was deleted, or the person took the key away).
	EnvKeys []EnvKeyInfo `json:"env_keys,omitempty"`
}

// PolicyFunc returns the current policy. It is read for every request, so a
// change takes effect at once and a machine that is switched off is refused on
// its next connection.
type PolicyFunc func() (Policy, error)

func (r Rule) nodeLabel() string {
	if r.Node != "" {
		return r.Node
	}
	return DeviceLabel(r.Env, r.Machine)
}

// Node is the name that is asked for the machine's device on the other network, when no other machine has it already
// (see label.go).
func Node(env, machine string) string { return DeviceLabel(env, machine) }

// MachineInfo is one entry of GET /machines.
type MachineInfo struct {
	Env     string `json:"env"`
	Machine string `json:"machine"`
	Node    string `json:"node"`
	// ID is the machine's identity (Engine.MachineID): a machine made again
	// under the same name has another one, and with it another device.
	ID    string `json:"id,omitempty"`
	State string `json:"state"`
	// User is the machine's normal user ("" until it has one).
	User  string `json:"user,omitempty"`
	Ports []int  `json:"ports,omitempty"`
	// Link is what the link may be, nil when the machine has none.
	Link *LinkRule `json:"link,omitempty"`
	// SSH: the device serves SSH on port 22.
	SSH bool `json:"ssh,omitempty"`
	// Funnel are the public ports that the program is to serve, and nothing else: the machine's port is the daemon's to know, and a visitor
	// never chooses it. Only rules of the machine as it is now are listed.
	Funnel []FunnelInfo `json:"funnel,omitempty"`
	// Key and Ephemeral: see Rule.
	Key       string `json:"key,omitempty"`
	Ephemeral bool   `json:"ephemeral,omitempty"`
}

// PendingKey is an auth key that a person has given to an environment and that the program has not yet kept. It is held in the
// daemon's memory only, for as long as it takes the program to say that it has it, and is never written, logged or listed
// anywhere else.
type PendingKey struct {
	Env       string `json:"env"`
	ID        string `json:"id"`
	Key       string `json:"key"`
	Ephemeral bool   `json:"ephemeral,omitempty"`
}

// KeyHooks is what the daemon needs for handing keys over (a Hooks may also be one).
type KeyHooks interface {
	// PendingKeys are the keys waiting for the program.
	PendingKeys() []PendingKey
	// KeyStored: the program kept the key (problem empty), or could not (problem says why, in words, without the key).
	KeyStored(env, id, problem string)
}

// Options configure a Handler.
type Options struct {
	Engine Engine
	Policy PolicyFunc
	// Hooks hears what the program does (nil: nothing is listened to).
	Hooks Hooks
	Log   *slog.Logger
	// MaxSessionsPerMachine and MaxConnsPerMachine bound what one machine
	// carries at once (defaults 8 and 32). MaxFunnelConns bounds the connections of one Funnel rule at once (default 64).
	MaxSessionsPerMachine int
	MaxConnsPerMachine    int
	MaxFunnelConns        int
}

// Hooks are told what the program does, so that the daemon can say to people
// how the devices are doing.
type Hooks interface {
	// Seen: the program asked for its machines.
	Seen()
	// Report: the program said how its devices are doing. Only machines that
	// the policy enables are passed on, with checked fields.
	Report(StatusReport)
}

// Handler serves the narrow socket.
type Handler struct {
	o   Options
	log *slog.Logger

	mu       sync.Mutex
	sessions map[string]int
	conns    map[string]int
}

// New returns a Handler.
func New(o Options) *Handler {
	if o.MaxSessionsPerMachine <= 0 {
		o.MaxSessionsPerMachine = 8
	}
	if o.MaxConnsPerMachine <= 0 {
		o.MaxConnsPerMachine = 32
	}
	if o.MaxFunnelConns <= 0 {
		o.MaxFunnelConns = 64
	}
	h := &Handler{o: o, log: o.Log, sessions: map[string]int{}, conns: map[string]int{}}
	if h.log == nil {
		h.log = slog.New(slog.DiscardHandler)
	}
	return h
}

type errBody struct {
	Error string `json:"error"`
	Field string `json:"field,omitempty"`
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func refuse(w http.ResponseWriter, status int, field, format string, a ...any) {
	reply(w, status, errBody{Error: fmt.Sprintf(format, a...), Field: field})
}

// ServeHTTP routes the three requests and refuses the rest.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	segs := strings.Split(strings.Trim(r.URL.EscapedPath(), "/"), "/")
	if len(segs) == 1 && segs[0] == "status" {
		if r.Method != http.MethodPut {
			refuse(w, http.StatusMethodNotAllowed, "method", "the status takes PUT, not %s", r.Method)
			return
		}
		h.status(w, r)
		return
	}
	if len(segs) == 3 && segs[0] == "env-keys" && segs[1] != "" && segs[2] == "stored" {
		if r.Method != http.MethodPut {
			refuse(w, http.StatusMethodNotAllowed, "method", "this takes PUT, not %s", r.Method)
			return
		}
		h.keyStored(w, r, segs[1])
		return
	}
	if len(segs) == 4 && segs[0] == "machines" && segs[3] == "link" {
		switch r.Method {
		case http.MethodPost:
			h.link(w, r, segs[1], segs[2])
		case http.MethodDelete:
			h.unlink(w, r, segs[1], segs[2])
		default:
			refuse(w, http.StatusMethodNotAllowed, "method", "the link takes POST and DELETE, not %s", r.Method)
		}
		return
	}
	if r.Method != http.MethodGet {
		refuse(w, http.StatusMethodNotAllowed, "method", "the narrow socket answers GET only, not %s", r.Method)
		return
	}
	switch {
	case len(segs) == 1 && segs[0] == "machines":
		h.list(w, r)
	case len(segs) == 2 && segs[0] == "env-keys" && segs[1] == "pending":
		h.pendingKeys(w)
	case len(segs) == 4 && segs[0] == "machines" && segs[3] == "session":
		h.session(w, r, segs[1], segs[2])
	case len(segs) == 5 && segs[0] == "machines" && segs[3] == "ports":
		h.connect(w, r, segs[1], segs[2], segs[4])
	case len(segs) == 5 && segs[0] == "machines" && segs[3] == "funnel":
		h.funnel(w, r, segs[1], segs[2], segs[4])
	default:
		refuse(w, http.StatusNotFound, "path", "the narrow socket does not offer %s", r.URL.Path)
	}
}

func (h *Handler) policy() (Policy, error) {
	if h.o.Policy == nil {
		return Policy{}, nil
	}
	return h.o.Policy()
}

// Why a rule does not enable the machine that has its name.
const (
	notBound     = "unbound"      // the rule names no instance
	replaced     = "replaced"     // the machine is not the one that was enabled
	unidentified = "unidentified" // the machine can't be told from the one that was enabled (it is not there, or not yet)
)

// enabled finds the rule for a machine and checks that the machine is the one
// that was enabled. state is "" when it is, else why not.
func (h *Handler) enabled(ctx context.Context, rule Rule) (state string) {
	if rule.FollowRecreate {
		return ""
	}
	if rule.Instance == "" {
		return notBound
	}
	id, err := h.o.Engine.MachineID(ctx, rule.Env, rule.Machine)
	return judge(rule, id, err)
}

// judge is enabled for an identity that was read already (the list reads it once, so that the check and the answer can't
// differ when the machine changes between two reads: found on a real Incus, a snapshot restore).
func judge(rule Rule, id string, err error) string {
	if rule.FollowRecreate {
		return ""
	}
	if rule.Instance == "" {
		return notBound
	}
	if err != nil {
		// No machine (destroyed), or one that is not there to be told yet (being made again): not
		// enabled. Found on a real Incus: treating "can't tell" as "enabled" let a machine that was
		// being made again start a device of its own for a moment.
		return unidentified
	}
	if id != rule.Instance {
		return replaced
	}
	return ""
}

// rule finds the rule that enables a machine, or answers the request itself.
func (h *Handler) rule(w http.ResponseWriter, r *http.Request, env, machine string) (Rule, bool) {
	p, err := h.policy()
	if err != nil {
		refuse(w, http.StatusServiceUnavailable, "", "the policy can't be read: %v", err)
		return Rule{}, false
	}
	for _, rl := range p.Machines {
		if rl.Env == env && rl.Machine == machine {
			if h.enabled(r.Context(), rl) == "" {
				return rl, true
			}
			break
		}
	}
	// The same answer for a machine that doesn't exist or is not the one
	// that was enabled: the program learns nothing about machines that aren't enabled.
	refuse(w, http.StatusForbidden, "machine", "machine %q of environment %q is not enabled", machine, env)
	return Rule{}, false
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	p, err := h.policy()
	if err != nil {
		refuse(w, http.StatusServiceUnavailable, "", "the policy can't be read: %v", err)
		return
	}
	if h.o.Hooks != nil {
		h.o.Hooks.Seen()
	}
	out := []MachineInfo{}
	for _, rule := range p.Machines {
		id, idErr := h.o.Engine.MachineID(r.Context(), rule.Env, rule.Machine)
		if idErr != nil && engineStatus(idErr) == http.StatusServiceUnavailable {
			// The daemon can't tell yet (it has just started, or Incus is away). Saying "no such machine"
			// would make the program take every device away and log it out: it is told to wait instead.
			refuse(w, http.StatusServiceUnavailable, "", "the machines can't be told yet: %v", idErr)
			return
		}
		mi := MachineInfo{Env: rule.Env, Machine: rule.Machine, Node: rule.nodeLabel(), State: "unknown", Ports: slices.Clone(rule.Ports), Link: rule.Link, SSH: rule.SSH, Key: rule.Key, Ephemeral: rule.Ephemeral}
		if idErr == nil {
			mi.Funnel = funnelInfos(rule.Funnel, id)
		}
		if st := judge(rule, id, idErr); st != "" {
			// Listed so that the program takes the device away; nothing else of it is told.
			mi.State, mi.Ports, mi.Link, mi.SSH, mi.Key, mi.Ephemeral, mi.Funnel = st, nil, nil, false, "", false, nil
			out = append(out, mi)
			continue
		}
		if m, err := h.o.Engine.GetMachine(r.Context(), rule.Env, rule.Machine); err == nil {
			if m.State == api.StateNotCreated {
				// Reading the machine afresh can find its instance gone for a moment while an operation changes it (found on a real
				// Incus: a snapshot restore, `tailnet_lifecycle`): "not created" would take the device away and log it out. Asked again,
				// the engine says whether it can't tell yet.
				if _, err := h.o.Engine.MachineID(r.Context(), rule.Env, rule.Machine); err != nil && engineStatus(err) == http.StatusServiceUnavailable {
					refuse(w, http.StatusServiceUnavailable, "", "the machines can't be told yet: %v", err)
					return
				}
			}
			mi.State = string(m.State)
			mi.ID = id
			if m.State == api.StateRunning {
				mi.User, _ = h.o.Engine.GuestUser(r.Context(), rule.Env, rule.Machine)
			}
		} else {
			mi.State = "missing"
		}
		out = append(out, mi)
	}
	reply(w, http.StatusOK, map[string]any{"machines": out, "env_keys": slices.Clone(p.EnvKeys)})
}

// take counts one more use of a machine against max, or says it is full.
func (h *Handler) take(m map[string]int, key string, max int) (release func(), ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m[key] >= max {
		return nil, false
	}
	m[key]++
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			m[key]--
			h.mu.Unlock()
		})
	}, true
}

// engineStatus maps an engine error to the answer the program sees.
func engineStatus(err error) int {
	var ee *engine.Error
	if asEngineError(err, &ee) {
		switch ee.Kind {
		case engine.KindNotFound:
			return http.StatusNotFound
		case engine.KindConflict:
			return http.StatusConflict
		case engine.KindUnavailable:
			return http.StatusServiceUnavailable
		case engine.KindInvalid:
			return http.StatusBadRequest
		}
	}
	return http.StatusBadGateway
}

func portOf(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 1 && n <= 65535
}

func contextWithTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}
