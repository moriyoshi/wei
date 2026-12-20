package narrow

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/moriyoshi/wei/api"
)

// FunnelPort is one Funnel rule in the policy: the device's public port, the machine's loopback port it leads to, and the machine it was opened
// for. The daemon serves it only while the machine under the name still is that machine (Instance, Incus's volatile.uuid), whatever
// Rule.FollowRecreate says: a rule is never carried to a machine that was made again.
type FunnelPort struct {
	PublicPort  int    `json:"public_port"`
	MachinePort int    `json:"machine_port"`
	Instance    string `json:"instance"`
	// Rev changes whenever a person acts on the rule, so that a program that gave up on it tries again.
	Rev int64 `json:"rev"`
}

// FunnelInfo is what the program is told of a rule: the public port, and the revision. The machine's port stays with the daemon.
type FunnelInfo struct {
	PublicPort int   `json:"public_port"`
	Rev        int64 `json:"rev"`
}

// FunnelStatus is the program's word about one rule. State is "up" (it serves it) or "error" (it could not, or gave up; Message says why).
type FunnelStatus struct {
	PublicPort int    `json:"public_port"`
	Rev        int64  `json:"rev"`
	State      string `json:"state"`
	Message    string `json:"message,omitempty"`
}

// Funnel states that the program may report.
const (
	FunnelStatusUp    = "up"
	FunnelStatusError = "error"
)

// funnelInfos lists the rules of the machine whose identity is id.
func funnelInfos(rules []FunnelPort, id string) []FunnelInfo {
	var out []FunnelInfo
	for _, f := range rules {
		if id != "" && f.Instance == id {
			out = append(out, FunnelInfo{PublicPort: f.PublicPort, Rev: f.Rev})
		}
	}
	return out
}

// checkFunnelStatus cleans what the program says of its rules: only the three public ports, once each, and two states.
func checkFunnelStatus(in []FunnelStatus) ([]FunnelStatus, error) {
	if len(in) > len(api.FunnelPublicPorts) {
		return nil, fmt.Errorf("at most %d Funnel ports", len(api.FunnelPublicPorts))
	}
	var out []FunnelStatus
	seen := map[int]bool{}
	for _, f := range in {
		if !api.ValidFunnelPublicPort(f.PublicPort) || seen[f.PublicPort] {
			return nil, fmt.Errorf("%d is not a Funnel port, or is said twice", f.PublicPort)
		}
		seen[f.PublicPort] = true
		switch f.State {
		case FunnelStatusUp, FunnelStatusError:
		default:
			return nil, fmt.Errorf("%q is not a state of a Funnel rule", f.State)
		}
		f.Message = tidy(f.Message)
		out = append(out, f)
	}
	return out, nil
}

// funnel serves GET /machines/{env}/{machine}/funnel/{public}: a connection from a visitor, which the program accepted on the device's public
// port, to the machine port that the person's rule names. The program never says which port: it names the public one, and only a rule that
// a person opened for the machine as it is now is answered.
func (h *Handler) funnel(w http.ResponseWriter, r *http.Request, env, machine, publicS string) {
	rule, ok := h.rule(w, r, env, machine)
	if !ok {
		return
	}
	public, ok := api.ParseFunnelPublicPort(publicS)
	if !ok {
		refuse(w, http.StatusBadRequest, "public_port", "%q is not a port that Funnel serves (443, 8443 or 10000)", publicS)
		return
	}
	i := slices.IndexFunc(rule.Funnel, func(f FunnelPort) bool { return f.PublicPort == public })
	if i < 0 {
		refuse(w, http.StatusForbidden, "public_port", "no Funnel rule is open on port %d of %s", public, Node(env, machine))
		return
	}
	id, err := h.o.Engine.MachineID(r.Context(), env, machine)
	if err != nil || id == "" || id != rule.Funnel[i].Instance {
		// The machine was made again (or copied, or is not there): the rule was for the one before it.
		refuse(w, http.StatusForbidden, "public_port", "no Funnel rule is open on port %d of %s", public, Node(env, machine))
		return
	}
	h.serveTCP(w, r, env, machine, rule.Funnel[i].MachinePort, fmt.Sprintf("funnel/%s/%s/%d", env, machine, public), h.o.MaxFunnelConns)
}
