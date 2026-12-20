package api

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// The objects of the rules between the machines of an environment (routed peers: docs/egress.md, "Between machines"). Every field is described in
// openapi.yaml, and api/egress_contract_test.go compares the two.

// The modes of an environment's routed peers.
const (
	PeerModeOpen       = "open"
	PeerModeRestricted = "restricted"
)

// The actions and protocols of a rule between machines.
const (
	PeerActionAllow = "allow"
	PeerActionDeny  = "deny"
	PeerProtoTCP    = "tcp"
	PeerProtoUDP    = "udp"
	PeerProtoICMP   = "icmp"
	PeerProtoAny    = "any"
)

// Who wrote a rule between machines (PeerRule.Source).
const (
	PeerSourcePerson      = "person"
	PeerSourceVagrantfile = "vagrantfile"
)

// The modes' sources besides "default" and "person" (PeerPolicy.ModeSource).
const (
	// PeerModeByVagrantfile: the Vagrantfile says peer_default deny.
	PeerModeByVagrantfile = "vagrantfile"
	// PeerModeByMark: the store was lost and the mark on the environment's isolated network says restricted.
	PeerModeByMark = "network_mark"
)

// What a Vagrantfile's peer_default says.
const (
	PeerDefaultAllow = "allow"
	PeerDefaultDeny  = "deny"
)

// PeerAnyMachine is the name of "every machine of the environment" in a rule.
const PeerAnyMachine = "*"

// MaxPeerPortRanges is how many ports and ranges of ports a rule names.
const MaxPeerPortRanges = 16

// The codes of the rules between machines.
const (
	// CodePeerNetworkNotRouted: the environment's peers are not routed, so no rule applies (400, naming /egress/peer_network).
	CodePeerNetworkNotRouted = "peer_network_not_routed"
	// CodePeersApplyFailed: the host's firewall program refused the new rules, which are not kept (502).
	CodePeersApplyFailed = "peers_apply_failed"
	// CodeModeFromVagrantfile: the Vagrantfile makes the environment restricted (peer_default deny), so a person can't open it (409).
	CodeModeFromVagrantfile = "mode_from_vagrantfile"
)

// PeerPortRange is a port or a range of ports.
type PeerPortRange struct {
	From int `json:"from" api:"required,min=1,max=65535"`
	// To is the last port of a range; 0: the one port From.
	To int `json:"to,omitempty" api:"min=1,max=65535"`
}

// String is "5432" or "6000-6010".
func (p PeerPortRange) String() string {
	if p.To == 0 || p.To == p.From {
		return strconv.Itoa(p.From)
	}
	return strconv.Itoa(p.From) + "-" + strconv.Itoa(p.To)
}

// PeerPortsString is the ports of a rule as people write them: "5432,6000-6010" ("" for every port).
func PeerPortsString(ps []PeerPortRange) string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.String()
	}
	return strings.Join(out, ",")
}

// ParsePeerPorts reads "5432", "5432,5433" and "6000-6010", or a mix, as the command line writes them.
func ParsePeerPorts(s string) ([]PeerPortRange, error) {
	var out []PeerPortRange
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("an empty port in %q", s)
		}
		lo, hi, isRange := strings.Cut(part, "-")
		from, err := strconv.Atoi(lo)
		if err != nil || from < 1 || from > 65535 {
			return nil, fmt.Errorf("%q is not a port (1 to 65535)", lo)
		}
		r := PeerPortRange{From: from}
		if isRange {
			to, err := strconv.Atoi(hi)
			if err != nil || to < 1 || to > 65535 {
				return nil, fmt.Errorf("%q is not a port (1 to 65535)", hi)
			}
			if to < from {
				return nil, fmt.Errorf("the range %s runs backwards", part)
			}
			r.To = to
		}
		out = append(out, r)
	}
	return out, nil
}

// PeerRule is a rule between two machines of an environment.
type PeerRule struct {
	ID     string          `json:"id"`
	Action string          `json:"action"`
	From   string          `json:"from"`
	To     string          `json:"to"`
	Proto  string          `json:"proto"`
	Ports  []PeerPortRange `json:"ports,omitempty"`
	Source string          `json:"source"`
	// DeclaredBy is the machine whose block of the Vagrantfile lists a rule of the Vagrantfile's.
	DeclaredBy string `json:"declared_by,omitempty"`
	// Held says why a Vagrantfile's allow rule is not in the host's table (egress.spec_rules: proposed, ignored); empty for a rule that is.
	Held    string     `json:"held,omitempty"`
	Created time.Time  `json:"created_at"`
	By      string     `json:"created_by"`
	Inert   bool       `json:"inert"`
	Waiting string     `json:"waiting_for,omitempty"`
	Hits    uint64     `json:"hits"`
	Bytes   uint64     `json:"bytes"`
	LastHit *time.Time `json:"last_hit,omitempty"`
}

// String is the rule as the command line writes it: "web -> db:5432" (a deny rule starts with "deny ").
func (r PeerRule) String() string {
	var b strings.Builder
	if r.Action == PeerActionDeny {
		b.WriteString("deny ")
	}
	b.WriteString(r.From + " -> ")
	if r.Proto != PeerProtoTCP && r.Proto != "" {
		b.WriteString(r.Proto + "://")
	}
	b.WriteString(r.To)
	if len(r.Ports) > 0 {
		b.WriteString(":" + PeerPortsString(r.Ports))
	}
	return b.String()
}

// PeerRuleRequest is the body of POST .../peers/rules.
type PeerRuleRequest struct {
	Action string          `json:"action,omitempty" api:"enum=allow|deny"`
	From   string          `json:"from" api:"required,minlen=1,maxlen=63,pattern=printable"`
	To     string          `json:"to" api:"required,minlen=1,maxlen=63,pattern=printable"`
	Proto  string          `json:"proto,omitempty" api:"enum=tcp|udp|icmp|any"`
	Ports  []PeerPortRange `json:"ports,omitempty" api:"maxitems=16"`
}

// PeerModeRequest is the body of PUT .../peers/mode.
type PeerModeRequest struct {
	Mode string `json:"mode" api:"required,enum=open|restricted"`
}

// PeerDrops is what the end of a bridge's rules dropped.
type PeerDrops struct {
	Packets uint64 `json:"packets"`
	Bytes   uint64 `json:"bytes"`
}

// PeerPolicy is what an environment's routed peers may do.
type PeerPolicy struct {
	Environment Name       `json:"environment"`
	Mode        string     `json:"mode"`
	ModeSource  string     `json:"mode_source"`
	State       string     `json:"state"`
	Reason      string     `json:"reason,omitempty"`
	Rules       []PeerRule `json:"rules"`
	Drops       *PeerDrops `json:"drops,omitempty"`
	CutPending  bool       `json:"cut_pending,omitempty"`
}

// PeerDeniedEntry is a tuple that the host denied between two machines.
type PeerDeniedEntry struct {
	From  string    `json:"from"`
	To    string    `json:"to"`
	Proto string    `json:"proto"`
	Port  int       `json:"port,omitempty"`
	Count uint64    `json:"count"`
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}

// PeerDenied is what the host denied between the machines of an environment lately.
type PeerDenied struct {
	Environment Name              `json:"environment"`
	Entries     []PeerDeniedEntry `json:"entries"`
	Full        bool              `json:"full,omitempty"`
	Dropped     uint64            `json:"dropped"`
}

// PeerLogEnds are the two machines of a log entry of kind peer_deny.
type PeerLogEnds struct {
	From string `json:"from"`
	To   string `json:"to"`
}
