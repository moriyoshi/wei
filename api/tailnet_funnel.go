package api

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Tailscale Funnel: a machine's service reachable from the public internet (.agents/docs/design/tailscale-membership.md, "Funnel: built").
// A rule is per port, never per machine: a public port (443, 8443 or 10000, the only ones Funnel has) leads to one TCP port of the machine's own
// loopback. Only a person opens one, with the public address typed as the confirmation; a Vagrantfile may ask for one (TailnetSpec), and the ask
// waits for a person.

// FunnelPublicPorts are the ports that Funnel serves, the only ones a rule may name.
var FunnelPublicPorts = []int{443, 8443, 10000}

// The states of a Funnel rule (TailnetFunnelRule.State).
const (
	// FunnelPending: the rule is kept and the host program has not said that it serves it yet.
	FunnelPending = "pending"
	// FunnelUp: the host program serves the rule: the service is reachable from the internet.
	FunnelUp = "up"
	// FunnelError: the host program could not serve the rule, or kept failing (Message says why); it is not retried until a person acts again.
	FunnelError = "error"
	// FunnelHalted: the machine is not running; the rule is kept and nothing answers until it runs again.
	FunnelHalted = "halted"
)

// Where a rule came from (TailnetFunnelRule.Source).
const (
	// FunnelByPerson: a person opened it, and no Vagrantfile asked for it.
	FunnelByPerson = "person"
	// FunnelByVagrantfile: the machine's Vagrantfile asks for it and a person allowed it. It ends when the Vagrantfile stops asking.
	FunnelByVagrantfile = "vagrantfile"
)

// The states of an ask of a Vagrantfile that is not a rule (TailnetFunnelAsk.State).
const (
	// FunnelAskPending: nobody has answered; it is on the machine's card.
	FunnelAskPending = "pending"
	// FunnelAskDeclined: a person said no; it stays closed and is not offered again while the Vagrantfile says the same.
	FunnelAskDeclined = "declined"
	// FunnelAskNeedsMember: the machine is not a member of the tailnet, so there is nothing to allow yet.
	FunnelAskNeedsMember = "needs_member"
	// FunnelAskForbidden: the daemon's configuration forbids Funnel (tailscale.funnel: forbid).
	FunnelAskForbidden = "forbidden"
)

// Codes of the answers of the Funnel routes.
const (
	// CodeFunnelForbidden: the daemon's configuration forbids Funnel (409).
	CodeFunnelForbidden = "funnel_forbidden"
	// CodeFunnelAddressUnknown: the machine's public address is not known yet, because its device has not come up (409).
	CodeFunnelAddressUnknown = "funnel_address_unknown"
	// CodeFunnelConfirm: the typed address is missing or is not the machine's public address (a field error, 400).
	CodeFunnelConfirm = "funnel_confirm_url"
)

// FunnelNotice is the sentence that every place that offers to open a rule says, word for word.
const FunnelNotice = "Anyone on the internet can reach this service. Nothing on this computer or in the tailnet's rules asks them who they are."

// ValidFunnelPublicPort says whether p is one of the ports Funnel serves.
func ValidFunnelPublicPort(p int) bool { return slices.Contains(FunnelPublicPorts, p) }

// ParseFunnelPublicPort reads a public port written as text (a path segment, a command-line word).
func ParseFunnelPublicPort(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	if err != nil || !ValidFunnelPublicPort(n) || strconv.Itoa(n) != s {
		return 0, false
	}
	return n, true
}

// FunnelURL is the address a rule is reached at: https://NAME.SUFFIX/ for 443 and https://NAME.SUFFIX:PORT/ for the other two. name is the
// device's name on the tailnet and suffix its MagicDNS suffix; either missing gives "" (the address is not known yet).
func FunnelURL(name, suffix string, public int) string {
	name, suffix = strings.Trim(name, ". "), strings.Trim(suffix, ". ")
	if name == "" || suffix == "" {
		return ""
	}
	host := strings.ToLower(name + "." + suffix)
	if public == 443 {
		return "https://" + host + "/"
	}
	return "https://" + host + ":" + strconv.Itoa(public) + "/"
}

// SameFunnelURL says whether a typed address is the address a rule is reached at: case and one trailing slash do not matter, nothing else.
func SameFunnelURL(typed, want string) bool {
	norm := func(s string) string { return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), "/") }
	return want != "" && norm(typed) != "" && norm(typed) == norm(want)
}

// TailnetFunnelRequest is the body of PUT .../tailnet/funnel/{public_port}: the machine's port, and the public address typed by the person.
type TailnetFunnelRequest struct {
	MachinePort int `json:"machine_port" api:"required,min=1,max=65535"`
	// ConfirmURL must be the address that GET of the same path says, as the person typed it.
	ConfirmURL string `json:"confirm_url" api:"required,maxlen=512"`
}

// TailnetFunnelRule is one open Funnel rule of a machine.
type TailnetFunnelRule struct {
	PublicPort  int    `json:"public_port"`
	MachinePort int    `json:"machine_port"`
	URL         string `json:"url,omitempty"`
	// State: pending, up, error or halted (the Funnel* constants).
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	// Source: person, or vagrantfile (the Vagrantfile asked and a person allowed).
	Source   string     `json:"source"`
	OpenedAt *time.Time `json:"opened_at,omitempty"`
	// OpenedBy is the way in of the person: web (the web UI's login) or socket (the Unix socket, which is the command line).
	OpenedBy string `json:"opened_by,omitempty"`
}

// TailnetFunnelAsk is what a machine's Vagrantfile asks for and nobody has opened.
type TailnetFunnelAsk struct {
	Environment Name   `json:"environment"`
	Machine     Name   `json:"machine"`
	PublicPort  int    `json:"public_port"`
	MachinePort int    `json:"machine_port"`
	URL         string `json:"url,omitempty"`
	// State: pending, declined, needs_member or forbidden (the FunnelAsk* constants).
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

// TailnetFunnelPort is GET .../tailnet/funnel/{public_port}: what the machine's public address would be, the sentence to show, and what
// stands on that port now.
type TailnetFunnelPort struct {
	Environment Name `json:"environment"`
	Machine     Name `json:"machine"`
	PublicPort  int  `json:"public_port"`
	// URL is the address, and what the person types to confirm. Empty until the machine's device has come up.
	URL    string `json:"url,omitempty"`
	Notice string `json:"notice"`
	// Rule is the open rule on that port, if any; Ask what the Vagrantfile asks for on it, if it does and no rule is open.
	Rule *TailnetFunnelRule `json:"rule,omitempty"`
	Ask  *TailnetFunnelAsk  `json:"ask,omitempty"`
}

// TailnetSpec is what a machine's Vagrantfile says about the tailnet: asks, which wait for a person, and nothing that changes anything by itself.
// A Vagrantfile can't make a machine a member of a tailnet, and an ask for Funnel is not a rule until a person opens it.
type TailnetSpec struct {
	Funnel []TailnetFunnelSpec `json:"funnel,omitempty"`
}

// TailnetFunnelSpec is one ask: a public port and the machine's port it leads to.
type TailnetFunnelSpec struct {
	PublicPort  int `json:"public_port" api:"required"`
	MachinePort int `json:"machine_port" api:"required,min=1,max=65535"`
}

// validateTailnet checks the syntax of what a machine's Vagrantfile asks of the tailnet.
func (m *MachineSpec) validateTailnet(c *collector, mp string) {
	t := m.Tailnet
	if t == nil {
		return
	}
	seen := map[int]bool{}
	for i, f := range t.Funnel {
		p := fmt.Sprintf("%s/tailnet/funnel/%d", mp, i)
		if !ValidFunnelPublicPort(f.PublicPort) {
			c.add(p+"/public_port", "%d is not a port that Funnel serves: use 443, 8443 or 10000", f.PublicPort)
			continue
		}
		if seen[f.PublicPort] {
			c.add(p+"/public_port", "public port %d is asked for twice", f.PublicPort)
		}
		seen[f.PublicPort] = true
	}
}
