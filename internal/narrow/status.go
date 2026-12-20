package narrow

import (
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"unicode"

	"github.com/moriyoshi/wei/internal/netframe"
)

// Device states that the program may report. The daemon works out the rest
// (the machine stopped, replaced, the program away) from what it knows itself.
const (
	StatusPending  = "pending"   // the device is not on the network yet
	StatusUp       = "up"        // the device is on the network and the machine's link carries packets
	StatusLinkDown = "link_down" // the device is on the network, the machine's link is not attached
	StatusError    = "error"     // the device could not come up
)

// StatusReport is the body of PUT /status: how the program's devices are doing.
type StatusReport struct {
	// Tailnet is the network's name (its MagicDNS suffix), once a device knows it.
	Tailnet  string          `json:"tailnet,omitempty"`
	Machines []MachineStatus `json:"machines"`
	// HeldKeys are the environments whose auth key the program keeps (never the keys). Absent: the program does not say.
	HeldKeys []string `json:"held_keys,omitempty"`
	// HoldsKeys is true when the program says what it holds (HeldKeys may be empty then).
	HoldsKeys bool `json:"holds_keys,omitempty"`
}

// MachineStatus is one device.
type MachineStatus struct {
	Env     string `json:"env"`
	Machine string `json:"machine"`
	// ID is the identity of the machine the device was made for (MachineInfo.ID).
	ID    string `json:"id,omitempty"`
	State string `json:"state"`
	IP4   string `json:"ip4,omitempty"`
	IP6   string `json:"ip6,omitempty"`
	// Assigned is the name the tailnet gave the device (the label that was asked for, perhaps with a number added), once
	// it has one.
	Assigned string `json:"assigned,omitempty"`
	// DNS says how names were set up in the machine, as the agent told.
	DNS     string `json:"dns,omitempty"`
	Message string `json:"message,omitempty"`
	// Key is which auth key made the device join ("environment" or "host"), once it has joined; Tailnet is the network it is on.
	Key     string `json:"key,omitempty"`
	Tailnet string `json:"tailnet,omitempty"`
	// Funnel is how each public port that the program was told to serve is doing.
	Funnel []FunnelStatus `json:"funnel,omitempty"`
}

const (
	maxStatusBody     = 512 << 10
	maxStatusMachines = 2000
	maxStatusText     = 300
)

// tidy cuts text to what a page may show: no control characters, at most
// maxStatusText runes. The program is trusted less than the daemon, and what it
// says ends up on people's screens.
func tidy(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > maxStatusText {
		s = string(r[:maxStatusText])
	}
	return strings.TrimSpace(s)
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	var rep StatusReport
	dec := json.NewDecoder(io.LimitReader(r.Body, maxStatusBody))
	if err := dec.Decode(&rep); err != nil {
		refuse(w, http.StatusBadRequest, "body", "the request needs a JSON body: %v", err)
		return
	}
	if len(rep.Machines) > maxStatusMachines {
		refuse(w, http.StatusBadRequest, "machines", "at most %d machines", maxStatusMachines)
		return
	}
	p, err := h.policy()
	if err != nil {
		refuse(w, http.StatusServiceUnavailable, "", "the policy can't be read: %v", err)
		return
	}
	enabled := map[[2]string]bool{}
	for _, rl := range p.Machines {
		enabled[[2]string{rl.Env, rl.Machine}] = true
	}
	out := StatusReport{Tailnet: tidy(rep.Tailnet), HoldsKeys: rep.HoldsKeys}
	for i, e := range rep.HeldKeys {
		if i >= maxStatusMachines {
			break
		}
		out.HeldKeys = append(out.HeldKeys, tidy(e))
	}
	for i, m := range rep.Machines {
		if !enabled[[2]string{m.Env, m.Machine}] {
			continue // nothing is said about a machine that is not enabled, and nothing about it is kept
		}
		switch m.State {
		case StatusPending, StatusUp, StatusLinkDown, StatusError:
		default:
			refuse(w, http.StatusBadRequest, "machines", "machine %d: %q is not a state", i, m.State)
			return
		}
		for _, a := range []string{m.IP4, m.IP6} {
			if a == "" {
				continue
			}
			ip, err := netip.ParseAddr(a)
			if err != nil || !netframe.InTailnet(ip) {
				refuse(w, http.StatusBadRequest, "machines", "machine %d: %q is not an address of the network", i, a)
				return
			}
		}
		fs, err := checkFunnelStatus(m.Funnel)
		if err != nil {
			refuse(w, http.StatusBadRequest, "funnel", "machine %d: %v", i, err)
			return
		}
		m.Funnel = fs
		m.ID, m.DNS, m.Message, m.Assigned, m.Tailnet = tidy(m.ID), tidy(m.DNS), tidy(m.Message), tidy(m.Assigned), tidy(m.Tailnet)
		if m.Key != "" && m.Key != "environment" && m.Key != "host" {
			m.Key = ""
		}
		out.Machines = append(out.Machines, m)
	}
	if h.o.Hooks != nil {
		h.o.Hooks.Report(out)
	}
	w.WriteHeader(http.StatusNoContent)
}
