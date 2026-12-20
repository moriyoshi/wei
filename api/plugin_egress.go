package api

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/internal/egress/dest"
)

// Plugin egress: a plugin's container is a subject of the egress feature (.agents/docs/design/plugin-egress.md). Its way out is the proxy of its guest
// agent, and nothing else; its rules are a person's, or the daemon's on a person's confirmed word, never the plugin's or a Vagrantfile's.

// PluginSubjectPrefix begins the name under which a plugin's container is a subject of egress, in the environment of the person it works for. ValidName
// refuses ':', so no machine a person can name has such a name: the rules, questions, counters and audit of a plugin can't be mixed with a
// machine's, and they stay in the person's environment (its CA, its change log, its forgetting).
const PluginSubjectPrefix = "plugin:"

// PluginSubject is the egress subject of a plugin of an environment. The name must be a valid plugin name.
func PluginSubject(plugin string) string { return PluginSubjectPrefix + plugin }

// IsPluginSubject says whether a machine name of the egress feature is a plugin's.
func IsPluginSubject(machine string) bool { return strings.HasPrefix(machine, PluginSubjectPrefix) }

// PluginOfSubject returns the plugin's name of a subject, and whether it is one.
func PluginOfSubject(machine string) (string, bool) {
	n, ok := strings.CutPrefix(machine, PluginSubjectPrefix)
	return n, ok && n != ""
}

// The kinds of an EgressPlugin: who wrote the plugin.
const (
	EgressPluginFirstParty = "first_party"
	EgressPluginThirdParty = "third_party"
)

// PluginEgressDaemon is the manifest's `egress` entry (permission `egress:daemon`) that lets a first-party plugin have rules that the daemon makes on a
// person's confirmed word (a Gossip remote). Every other entry is `host:port`.
const PluginEgressDaemon = "daemon"

// MaxPluginEgressFirstParty and MaxPluginEgressThirdParty are the most destinations a manifest may declare.
const (
	MaxPluginEgressFirstParty = 32
	MaxPluginEgressThirdParty = 8
)

// ParsePluginEgress judges one entry of a manifest's `egress` list: `daemon`, or `host:port` (TCP). A first-party plugin may declare a name, `*.name`
// or `**.name`; a third party's declares named hosts only (no wildcard, address or range). It returns the entry in its canonical form.
func ParsePluginEgress(entry string, thirdParty bool) (string, error) {
	if entry == PluginEgressDaemon {
		if thirdParty {
			return "", fmt.Errorf("%q is for the plugins of the daemon: a third party has no feature of the daemon that makes rules", entry)
		}
		return entry, nil
	}
	i := strings.LastIndexByte(entry, ':')
	if i <= 0 || i == len(entry)-1 {
		return "", fmt.Errorf("%q is not host:port (or daemon)", clipText(entry))
	}
	host, ps := entry[:i], entry[i+1:]
	port, err := strconv.Atoi(ps)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != ps {
		return "", fmt.Errorf("%q: the port is a number from 1 to 65535", clipText(entry))
	}
	if len(entry) > 300 || strings.ContainsAny(entry, " \t\r\n\x00/@?#[]") {
		return "", fmt.Errorf("%q is not a host name with a port", clipText(entry))
	}
	p, err := dest.ParsePattern(host)
	if err != nil {
		return "", fmt.Errorf("%q: %v", clipText(entry), err)
	}
	if !p.IsName() {
		return "", fmt.Errorf("%q: a plugin declares names, not addresses, ranges or every destination", clipText(entry))
	}
	if thirdParty && p.Kind != dest.KindName {
		return "", fmt.Errorf("%q: a third party's plugin declares named hosts only, no wildcard", clipText(entry))
	}
	return p.String() + ":" + ps, nil
}

func clipText(s string) string {
	if len(s) > 60 {
		return s[:60] + "..."
	}
	return s
}

// EgressPlugin is a plugin's way out, as far as the egress feature is concerned (`GET /environments/{env}/egress` lists them in `plugins`; the route of
// one plugin has its rules and questions too).
type EgressPlugin struct {
	Plugin      Name `json:"plugin"`
	Environment Name `json:"environment"`
	// Kind is first_party or third_party.
	Kind string `json:"kind"`
	// State is ok (the proxy is attached), away (not yet), down (it can't work: Reason says why), unsupported, stopped (the container is not running) or off.
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	Port   int    `json:"port,omitempty"`
	// Declared is what the manifest says the plugin may ask to reach (`host:port`), as a person accepted it.
	Declared []string `json:"declared"`
	// DaemonRules: the plugin may have rules that the daemon makes on a person's confirmed word (`egress:daemon`).
	DaemonRules    bool           `json:"daemon_rules"`
	BytesPerSecond int64          `json:"bytes_per_second,omitempty"`
	Connections    int            `json:"connections"`
	Muted          bool           `json:"muted"`
	Counters       EgressCounters `json:"counters"`
	// Inspection says whether the plugin's container trusts its environment's CA (HTTPS inspection).
	Inspection *EgressInspection `json:"inspection,omitempty"`
	// Rules and Pending are the plugin's own (the route of one plugin only).
	Rules   []EgressRule    `json:"rules,omitempty"`
	Pending []EgressPending `json:"pending,omitempty"`
}

// The codes of plugin egress.
const (
	// CodeEgressNotDeclared: a person's rule for a plugin names a destination that its manifest does not ask for (400, naming /host).
	CodeEgressNotDeclared = "egress_not_declared"
	// CodeRuleFromDaemon: the rule is made by the daemon for a feature of its own (a Gossip remote), and is changed by changing that (409).
	CodeRuleFromDaemon = "rule_from_daemon"
)
