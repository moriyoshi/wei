package api

import (
	"fmt"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/egress/dest"
)

// The objects of the egress feature (isolated machines that reach the internet only through the guest agent: docs/egress.md).
// Every field is described in openapi.yaml, and api/egress_contract_test.go compares the two.

// EgressRuleSpec is a rule of a spec (the Vagrantfile's `egress_allow`) and the base of a rule request.
type EgressRuleSpec struct {
	// Action is allow (the default) or deny.
	Action string `json:"action,omitempty" api:"enum=allow|deny"`
	// Host is a name, `*.name` (exactly one label under it), `**.name` (any name under it, at any depth), an address, a CIDR or `*`.
	Host string `json:"host" api:"required,minlen=1,maxlen=300,pattern=printable"`
	// Proto is tcp (the default), udp or any.
	Proto string `json:"proto,omitempty" api:"enum=tcp|udp|any"`
	// Ports are the ports the rule is about; none means every port.
	Ports []int `json:"ports,omitempty" api:"elemmin=1,elemmax=65535"`
	// Protocol is what the host expects on the connection: tls, http, ssh or any. Absent: by the port (443 tls, 80 http, 22 ssh).
	Protocol string `json:"protocol,omitempty" api:"enum=tls|http|ssh|any"`
	// ECH: allow lets a TLS hello that hides its server name (Encrypted Client Hello) through.
	ECH string `json:"ech,omitempty" api:"enum=allow|refuse"`
	// Methods and PathPrefixes restrict the HTTP requests of the rule to these methods and paths: plain HTTP, or HTTPS with Inspect.
	Methods      []string `json:"methods,omitempty" api:"elemmaxlen=20"`
	PathPrefixes []string `json:"path_prefixes,omitempty" api:"elemmaxlen=512"`
	// Inspect: the host ends the TLS connection with its environment's CA and judges each request (R6).
	Inspect bool `json:"inspect,omitempty"`
	// ClientCert names a client certificate of the environment that the host presents to the server of an inspected connection when it asks for
	// one. Only with Inspect. A spec may name one that is not imported yet; it can never carry one.
	ClientCert Name `json:"client_cert,omitempty"`
	// During: provision makes the rule apply only while the machine is being provisioned.
	During string `json:"during,omitempty" api:"enum=provision"`
	// ExpiresIn ends the rule after this many seconds.
	ExpiresIn int `json:"expires_in,omitempty" api:"min=1,max=31536000"`
	// UntilStop ends the rule when the machine stops.
	UntilStop bool `json:"until_stop,omitempty"`
}

// EgressRuleRequest is the body of POST .../egress/rules and PATCH .../egress/rules/{id}: an EgressRuleSpec and the machine.
type EgressRuleRequest struct {
	Action       string   `json:"action,omitempty" api:"enum=allow|deny"`
	Host         string   `json:"host" api:"required,minlen=1,maxlen=300,pattern=printable"`
	Proto        string   `json:"proto,omitempty" api:"enum=tcp|udp|any"`
	Ports        []int    `json:"ports,omitempty" api:"elemmin=1,elemmax=65535"`
	Protocol     string   `json:"protocol,omitempty" api:"enum=tls|http|ssh|any"`
	ECH          string   `json:"ech,omitempty" api:"enum=allow|refuse"`
	Methods      []string `json:"methods,omitempty" api:"elemmaxlen=20"`
	PathPrefixes []string `json:"path_prefixes,omitempty" api:"elemmaxlen=512"`
	Inspect      bool     `json:"inspect,omitempty"`
	// ClientCert is a client certificate of the environment that the host presents upstream (see EgressRuleSpec); it must exist.
	ClientCert Name   `json:"client_cert,omitempty"`
	During     string `json:"during,omitempty" api:"enum=provision"`
	ExpiresIn  int    `json:"expires_in,omitempty" api:"min=1,max=31536000"`
	UntilStop  bool   `json:"until_stop,omitempty"`
	// Machine limits the rule to one machine; absent: the whole environment.
	Machine Name `json:"machine,omitempty"`
	// Credentials are the headers the host adds to the requests of the rule (R7). nil keeps what a rule has (PATCH); an empty list
	// (sent as []) removes them. They exist only here: a spec has none.
	Credentials []EgressCredentialRequest `json:"credentials,omitzero"`
}

// EgressCredentialRequest is a header the host adds. Value is write-only: nothing returns it.
type EgressCredentialRequest struct {
	Header string `json:"header" api:"required,minlen=1,maxlen=100"`
	// Value is the whole value of the header. Empty keeps the stored value of this header (an update).
	Value string `json:"value,omitempty" api:"maxlen=4096"`
}

// EgressCredential says that the daemon holds a value for a header. It never has the value.
type EgressCredential struct {
	Header string `json:"header"`
	Set    bool   `json:"set"`
}

// Spec is the request without the machine.
func (r EgressRuleRequest) Spec() EgressRuleSpec {
	return EgressRuleSpec{Action: r.Action, Host: r.Host, Proto: r.Proto, Ports: r.Ports, Protocol: r.Protocol, ECH: r.ECH,
		Methods: r.Methods, PathPrefixes: r.PathPrefixes, Inspect: r.Inspect, ClientCert: r.ClientCert, During: r.During, ExpiresIn: r.ExpiresIn, UntilStop: r.UntilStop}
}

// EgressRule is a rule as the daemon holds it.
type EgressRule struct {
	ID          string `json:"id"`
	Environment Name   `json:"environment"`
	Machine     Name   `json:"machine,omitempty"`
	// Plugin is the plugin the rule is for (a rule for a plugin has no machine).
	Plugin       Name     `json:"plugin,omitempty"`
	Action       string   `json:"action"`
	Host         string   `json:"host"`
	Proto        string   `json:"proto"`
	Ports        []int    `json:"ports"`
	Protocol     string   `json:"protocol,omitempty"`
	ECH          string   `json:"ech,omitempty"`
	Methods      []string `json:"methods,omitempty"`
	PathPrefixes []string `json:"path_prefixes,omitempty"`
	Inspect      bool     `json:"inspect,omitempty"`
	// ClientCert is the client certificate the host presents upstream for this rule; ClientCertMissing says that no certificate of that name is
	// imported (the rule's inspected connections are refused until one is).
	ClientCert        Name `json:"client_cert,omitempty"`
	ClientCertMissing bool `json:"client_cert_missing,omitempty"`
	// Credentials lists the headers the host adds; only that each is set.
	Credentials []EgressCredential `json:"credentials,omitempty"`
	During      string             `json:"during,omitempty"`
	UntilStop   bool               `json:"until_stop,omitempty"`
	// Source is spec (the Vagrantfile), person or daemon.
	Source string `json:"source"`
	// Once: made by "allow once", which lasts a limited time.
	Once      bool       `json:"once,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	CreatedBy string     `json:"created_by,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Hits      uint64     `json:"hits"`
	LastHit   *time.Time `json:"last_hit,omitempty"`
	// State says why a rule is not in force now: capped, proposed, ignored, or expired. Empty: in force.
	State string `json:"state,omitempty"`
}

// EgressProgram is the program in the machine that asked, as the machine says it. It is shown, never decided on.
type EgressProgram struct {
	Name string `json:"name,omitempty"`
	PID  int    `json:"pid,omitempty"`
	User string `json:"user,omitempty"`
}

// EgressSuggestion is a rule a client may offer for a question.
type EgressSuggestion struct {
	Host  string `json:"host"`
	Ports []int  `json:"ports"`
	Label string `json:"label"`
}

// EgressPending is a connection that waits for a person.
type EgressPending struct {
	ID          string   `json:"id"`
	Environment Name     `json:"environment"`
	Machines    []string `json:"machines"`
	// Plugins lists the plugins that asked (a question of a plugin has no machine, and the answers it may have are once and plugin).
	Plugins []string `json:"plugins,omitempty"`
	// Destination is the name or address the machine asked for, in ASCII; Unicode is the same name in Unicode when it is
	// different (an internationalised name), so that a person sees both.
	Destination string   `json:"destination"`
	Unicode     string   `json:"unicode,omitempty"`
	Address     string   `json:"address,omitempty"`
	Names       []string `json:"names,omitempty"`
	// ClaimedName is what the machine's own first bytes say the connection is for (a TLS server name, an HTTP Host), for a bare
	// address that no lookup names. It is the machine's claim, shown as such, and no rule is made for it.
	ClaimedName string `json:"claimed_name,omitempty"`
	Port        int    `json:"port"`
	Proto       string `json:"proto"`
	Via         string `json:"via"`
	Kind        string `json:"kind,omitempty"`
	// State is waiting, expired, decided or muted.
	State     string         `json:"state"`
	Attempts  int            `json:"attempts"`
	FirstAt   time.Time      `json:"first_at"`
	LastAt    time.Time      `json:"last_at"`
	ExpiresAt time.Time      `json:"expires_at"`
	Program   *EgressProgram `json:"program,omitempty"`
	// Decision, Scope and DecidedBy are the standing decision of a question that has one.
	Decision    string             `json:"decision,omitempty"`
	Scope       string             `json:"scope,omitempty"`
	DecidedBy   string             `json:"decided_by,omitempty"`
	Suggestions []EgressSuggestion `json:"suggestions"`
}

// EgressDecision is a person's answer to a question.
type EgressDecision struct {
	Decision string `json:"decision" api:"required,enum=allow|deny"`
	Scope    string `json:"scope" api:"required,enum=once|machine|environment|plugin"`
	// Rule overrides the rule the answer stands for: the host, ports, protocol and restrictions the person chose.
	Rule *EgressRuleSpec `json:"rule,omitempty"`
	// Machine, with scope machine, is the one machine the rule is for when several asked; absent: every machine that asked.
	Machine Name `json:"machine,omitempty"`
}

// EgressForgotten is the answer to POST .../egress/forget.
type EgressForgotten struct {
	Forgotten int `json:"forgotten"`
}

// EgressDecisionResult is the answer to a decision.
type EgressDecisionResult struct {
	Pending EgressPending `json:"pending"`
	Rules   []EgressRule  `json:"rules"`
}

// EgressLookup is a name the host looked up on a machine's behalf.
type EgressLookup struct {
	Name    string    `json:"name"`
	Answers []string  `json:"answers"`
	At      time.Time `json:"at"`
}

// EgressCounters are what the host did for a machine since the daemon started.
type EgressCounters struct {
	Allowed    uint64 `json:"allowed"`
	Denied     uint64 `json:"denied"`
	Refused    uint64 `json:"refused"`
	Limited    uint64 `json:"limited"`
	Failed     uint64 `json:"failed"`
	Restricted uint64 `json:"restricted"`
	BytesIn    uint64 `json:"bytes_in"`
	BytesOut   uint64 `json:"bytes_out"`
}

// EgressMachine is one machine's network, as far as the egress feature is concerned.
type EgressMachine struct {
	Environment Name      `json:"environment"`
	Machine     Name      `json:"machine"`
	Isolation   Isolation `json:"isolation"`
	Via         EgressVia `json:"via"`
	// ViaDefault: Via is the default of the isolation, not what the spec said.
	ViaDefault bool `json:"via_default,omitempty"`
	// PeerNetwork is the level of the peers' network (filtered, routed or open) of a machine with isolation peers.
	PeerNetwork PeerNetwork `json:"peer_network,omitempty"`
	// State is ok (the way out works), off (no way out by design), stopped, away (the agent's proxy is not attached),
	// down (it can't work: Reason says why), or unsupported.
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	ProxyPort int    `json:"proxy_port,omitempty"`
	// BytesPerSecond is the rate the host keeps the machine to, in each direction (0: no limit).
	BytesPerSecond int64  `json:"bytes_per_second,omitempty"`
	Address        string `json:"address,omitempty"`
	// Gateway is the host's address on the machine's isolated network (peers), where the transparent way out is served.
	Gateway     string         `json:"gateway,omitempty"`
	Connections int            `json:"connections"`
	Muted       bool           `json:"muted"`
	MutedUntil  *time.Time     `json:"muted_until,omitempty"`
	Counters    EgressCounters `json:"counters"`
	// Lookups are the last names the host looked up for the machine.
	Lookups []EgressLookup `json:"lookups"`
	// Settings says what the agent wrote in the machine for its programs.
	Settings []string `json:"settings,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// Inspection says whether the machine trusts its environment's inspection CA (HTTPS inspection).
	Inspection *EgressInspection `json:"inspection,omitempty"`
	// EnvironmentTrust says whether the machine trusts its environment CA (the root of the environment's own names), which it does while the `certs`
	// plugin is on.
	EnvironmentTrust *EgressInspection `json:"environment_trust,omitempty"`
	// Resolver is the machine's resolver, the DNS server of its guest agent for the environment's zone.
	Resolver *EgressResolver `json:"resolver,omitempty"`
}

// The states of EgressResolver.
const (
	ResolverOK          = "ok"
	ResolverFallback    = "fallback"
	ResolverPending     = "pending"
	ResolverStopped     = "stopped"
	ResolverDown        = "down"
	ResolverOff         = "off"
	ResolverUnsupported = "unsupported"
	// ResolverAway: the resolver runs, but the host is not attached to its control session, so the names outside the zone get SERVFAIL.
	ResolverAway = "away"
)

// EgressResolver is what the host knows of a machine's resolver: what the agent reported, and what the host did.
type EgressResolver struct {
	State             string `json:"state" api:"enum=ok|fallback|pending|stopped|down|off|unsupported|away"`
	Reason            string `json:"reason,omitempty"`
	Mode              string `json:"mode,omitempty" api:"enum=all|zone"`
	Listen            string `json:"listen,omitempty"`
	Pointed           string `json:"pointed,omitempty"`
	Verified          bool   `json:"verified,omitempty"`
	Generation        uint64 `json:"generation,omitempty"`
	Records           int    `json:"records,omitempty"`
	RecordsAgeSeconds int    `json:"records_age_seconds,omitempty"`
	// Coverage is the agent's own account of which programs get the names; it is shown to a person and nothing acts on it.
	Coverage []EgressCoverage        `json:"coverage,omitempty"`
	Warnings []string                `json:"warnings,omitempty"`
	Counters *EgressResolverCounters `json:"counters,omitempty"`
}

// EgressResolverCounters is what the agent's resolver did since it started.
type EgressResolverCounters struct {
	ZoneAnswered  uint64 `json:"zone_answered"`
	Outward       uint64 `json:"outward"`
	DroppedRate   uint64 `json:"dropped_rate"`
	Malformed     uint64 `json:"malformed"`
	RefusedType   uint64 `json:"refused_type"`
	ForeignSource uint64 `json:"foreign_source"`
	// Forwarded, Coalesced, DaemonAway and Held: the agent's questions for the host (a stream each; identical ones in flight share one; the host not attached
	// or not answering; more than a second to be answered).
	Forwarded  uint64 `json:"forwarded"`
	Coalesced  uint64 `json:"coalesced"`
	DaemonAway uint64 `json:"daemon_away"`
	Held       uint64 `json:"held"`
	// PTRAnswered: reverse questions answered from the records. Displaced: how many times something else changed a file the agent keeps for the
	// machine's resolution and the agent wrote it again.
	PTRAnswered uint64 `json:"ptr_answered"`
	Displaced   uint64 `json:"displaced"`
}

// The states of EgressInspection.
const (
	InspectionOff         = "off"
	InspectionOK          = "ok"
	InspectionPending     = "pending"
	InspectionDown        = "down"
	InspectionUnsupported = "unsupported"
)

// EgressInspection is the state of a machine's trust in the environment's CA.
type EgressInspection struct {
	State       string `json:"state" api:"enum=off|ok|pending|down|unsupported"`
	Reason      string `json:"reason,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	// Coverage is what the machine's agent reported of which programs trust the CA now (state ok only). It is the agent's own account of the
	// machine, which is not trusted: it is shown to a person and nothing acts on it.
	Coverage []EgressCoverage `json:"coverage,omitempty"`
}

// EgressCoverage is one line of that report: programs of one kind, and whether they trust the CA.
type EgressCoverage struct {
	Target string `json:"target"`
	State  string `json:"state" api:"enum=covered|not_covered|unknown"`
	Detail string `json:"detail,omitempty"`
}

// EgressCA is the environment's CA, without its key.
type EgressCA struct {
	Present     bool       `json:"present"`
	InUse       bool       `json:"in_use"`
	Fingerprint string     `json:"fingerprint,omitempty"`
	Subject     string     `json:"subject,omitempty"`
	NotBefore   *time.Time `json:"not_before,omitempty"`
	NotAfter    *time.Time `json:"not_after,omitempty"`
	Certificate string     `json:"certificate,omitempty"`
}

// EgressEnvironment is an environment's rules, questions and machines.
type EgressEnvironment struct {
	Environment Name            `json:"environment"`
	Rules       []EgressRule    `json:"rules"`
	Pending     []EgressPending `json:"pending"`
	Machines    []EgressMachine `json:"machines"`
	// Plugins are the plugins that have a way out of their own (a separate list: nothing that walks `machines` meets a plugin).
	Plugins []EgressPlugin `json:"plugins"`
	CA      *EgressCA      `json:"ca,omitempty"`
	// Authority says whether the certificate manager that inspection needs is there (absent when no rule of the environment inspects).
	Authority *EgressAuthority `json:"authority,omitempty"`
	// Inspection is what inspected connections do while the certificate manager is not running.
	Inspection EgressInspectionSettings `json:"inspection"`
	// UpstreamRequests are the cards that ask a person to trust an upstream's certificate authority.
	UpstreamRequests []CertUpstreamRequest `json:"upstream_requests"`
}

// EgressInspectionSettings is what the environment's inspected connections do while its certificate manager (the certs plugin) is not running.
type EgressInspectionSettings struct {
	// ServeCachedLeaves (the default): a connection to a name whose certificate the daemon holds, still valid, is carried; the others are refused.
	// false is strict: every inspected connection is refused.
	ServeCachedLeaves bool `json:"serve_cached_leaves"`
}

// EgressInspectionRequest is PUT .../egress/inspection.
type EgressInspectionRequest struct {
	ServeCachedLeaves bool `json:"serve_cached_leaves" api:"required"`
}

// EgressAuthority is the state of the certificate manager as inspection sees it: the `certs` plugin of the environment. While it is not
// running, a connection that a rule inspects is refused (it never goes through uninspected, or with another authority's certificate).
type EgressAuthority struct {
	Environment Name `json:"environment"`
	// Ready: the plugin answers, and inspection works.
	Ready bool `json:"ready"`
	// State is the plugin's: off, starting, running, stopped or error.
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// ServingCached: the plugin is turned on and not running, and the environment serves cached leaves: names the daemon holds a valid certificate
	// for are still inspected, the others are refused.
	ServingCached bool `json:"serving_cached,omitempty"`
}

// EgressHelper says whether the program that carries the transparent mode is there (the proxy needs none).
type EgressHelper struct {
	// State is ok, absent, down or unsupported.
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

// EgressSettings is what the daemon's configuration says, as far as clients need it.
type EgressSettings struct {
	ForceIsolation Isolation `json:"force_isolation"`
	AllowVia       []string  `json:"allow_via"`
	// AllowOpenPeers is egress.allow_open_peers (default true): false refuses `peer_network: open`.
	AllowOpenPeers bool `json:"allow_open_peers"`
	Ask            bool `json:"ask"`
	HoldSeconds    int  `json:"hold_seconds"`
	OnceSeconds    int  `json:"once_seconds"`
	// InspectWaitSeconds is egress.inspect_wait_seconds (0: refuse at once).
	InspectWaitSeconds int    `json:"inspect_wait_seconds"`
	SpecRules          string `json:"spec_rules"`
	// CapSet: an administrator limits what can be allowed (egress.cap).
	CapSet bool `json:"cap_set"`
	// BytesPerSecond is the daemon's egress.limits.bytes_per_second (0: none).
	BytesPerSecond int64 `json:"bytes_per_second,omitempty"`
	// DNSGate is egress.dns.gate: strict or connect.
	DNSGate string `json:"dns_gate,omitempty"`
}

// EgressOverview is GET /egress and the payload of the `egress` event.
type EgressOverview struct {
	Enabled  bool            `json:"enabled"`
	Helper   EgressHelper    `json:"helper"`
	Settings EgressSettings  `json:"settings"`
	Pending  []EgressPending `json:"pending"`
	// RulesRevision changes whenever a rule of any environment is added, changed or removed, by anyone: a client that holds
	// the rules of an environment fetches them again when it changes. The overview has no rules, and the stream sends it
	// only when it differs from the last one sent.
	RulesRevision int64 `json:"rules_revision"`
	// Authorities lists the environments where a rule inspects HTTPS and the certificate manager is not running: their inspected connections
	// are refused until it is.
	Authorities []EgressAuthority `json:"authorities"`
	// UpstreamRequests are the cards that ask a person to trust an upstream's certificate authority, of every environment.
	UpstreamRequests []CertUpstreamRequest `json:"upstream_requests"`
}

// EgressLogEntry is a line of the audit log.
type EgressLogEntry struct {
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Machine string    `json:"machine,omitempty"`
	// Plugin is the plugin the entry is about (such an entry has no machine).
	Plugin      string `json:"plugin,omitempty"`
	Destination string `json:"destination,omitempty"`
	Port        int    `json:"port,omitempty"`
	Proto       string `json:"proto,omitempty"`
	Detail      string `json:"detail,omitempty"`
	Rule        string `json:"rule,omitempty"`
	By          string `json:"by,omitempty"`
	Count       int    `json:"count,omitempty"`
	// Peer is the sender and receiver of an entry of kind peer_deny.
	Peer *PeerLogEnds `json:"peer,omitempty"`
}

// EgressLog is GET .../egress/log.
type EgressLog struct {
	Entries []EgressLogEntry `json:"entries"`
}

// EgressAdopted is the answer to adopting the Vagrantfile's proposed rules.
type EgressAdopted struct {
	Adopted int `json:"adopted"`
	// PeerRules is how many of them are rules between the machines of the environment.
	PeerRules int `json:"peer_rules,omitempty"`
}

// The codes of the egress feature (409 unless said).
const (
	// CodeEgressOff: the daemon's configuration turns the feature off (409).
	CodeEgressOff = "egress_off"
	// CodeEgressUnavailable: the feature can't work here, for example the engine can't offer machines to it (409).
	CodeEgressUnavailable = "egress_unavailable"
	// CodeEgressRefusedDestination: a destination that is never reachable, whatever a rule says (400).
	CodeEgressRefusedDestination = "egress_refused_destination"
	// CodeEgressCap: outside what the daemon's configuration lets anybody allow (400).
	CodeEgressCap = "egress_cap"
	// CodeIsolationForced: a spec that asks for less isolation than the daemon's configuration forces (400).
	CodeIsolationForced = "isolation_forced"
	// CodeAlreadyDecided: another window or person decided first, differently (409).
	CodeAlreadyDecided = "already_decided"
	// CodeRuleFromVagrantfile: the rule comes from a Vagrantfile and is not edited here (409).
	CodeRuleFromVagrantfile = "rule_from_vagrantfile"
	// CodeTooManyRules: the environment has the most rules the daemon's configuration allows (409).
	CodeTooManyRules = "too_many_rules"
	// CodeNoSuchClientCert: a rule names a client certificate that is not imported in the environment (400, naming /client_cert).
	CodeNoSuchClientCert = "no_such_client_cert"
	// CodeClientCertInUse: rules name the certificate that is being removed (409).
	CodeClientCertInUse = "client_cert_in_use"
	// CodeTooManyClientCerts: the environment has the most client certificates allowed (409).
	CodeTooManyClientCerts = "too_many_client_certs"
)

// The codes of peers.go are in api/peers.go.

// CheckInspect says what is wrong with the `inspect` field of a rule: the field that has the problem and why, or "" when it is
// fine. (The host checks the same again when it saves the rule: internal/egress.Rule.Valid.)
func (r EgressRuleSpec) CheckInspect() (field, why string) {
	if r.ClientCert != "" {
		if r.Action == "deny" {
			return "client_cert", "a deny rule presents no certificate: it refuses the connection"
		}
		if !r.Inspect {
			return "client_cert", "the host presents a client certificate only on a connection it ends itself: set inspect: true"
		}
	}
	if !r.Inspect {
		return "", ""
	}
	if r.Action == "deny" {
		return "inspect", "a deny rule has nothing to inspect: it refuses the connection"
	}
	if r.Protocol != "" && r.Protocol != "tls" {
		return "inspect", "inspect is for HTTPS: protocol must be tls (or absent)"
	}
	if r.Proto != "" && r.Proto != "tcp" {
		return "inspect", "inspect is for TCP: proto must be tcp"
	}
	if r.ECH == "allow" {
		return "ech", "ech allow lets a hello hide the name that inspect has to read"
	}
	return "", ""
}

// The headers a host never adds: they frame the request or choose where it goes, so a value that a person sets could break the
// host's own reading of it.
var forbiddenCredentialHeaders = map[string]bool{
	"host": true, "content-length": true, "transfer-encoding": true, "connection": true, "upgrade": true, "expect": true, "te": true,
	"trailer": true, "keep-alive": true, "content-encoding": true,
}

// MaxEgressCredentials is the most headers a rule adds.
const MaxEgressCredentials = 8

// CheckEgressHeader says what is wrong with a credential's header name, or "".
func CheckEgressHeader(h string) string {
	if h == "" || len(h) > 100 {
		return "a header name has 1 to 100 characters"
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return fmt.Sprintf("%q is not a header name (letters, digits and - only)", h)
		}
	}
	l := strings.ToLower(h)
	if forbiddenCredentialHeaders[l] || strings.HasPrefix(l, "proxy-") {
		return fmt.Sprintf("the host does not add %s: it frames the request or says where it goes", h)
	}
	return ""
}

// CheckEgressHeaderValue says what is wrong with a credential's value (a header value: printable, one line), or "". The value is
// never repeated in the message.
func CheckEgressHeaderValue(v string) string {
	if len(v) > 4096 {
		return "a value has at most 4096 characters"
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < 0x20 && c != '\t' || c == 0x7f {
			return "a value has no line break or other control character"
		}
	}
	return ""
}

// CheckCredentials judges the credentials of a request against its rule: where they may be (a rule the host can read the requests
// of, for one name), and the headers. It returns the pointer within the request and why, or "". Values are not judged for being
// present here: a header without a value keeps its stored one (the host checks that it has one).
func (r EgressRuleRequest) CheckCredentials() (pointer, why string) {
	if len(r.Credentials) == 0 {
		return "", ""
	}
	if len(r.Credentials) > MaxEgressCredentials {
		return "/credentials", fmt.Sprintf("at most %d headers", MaxEgressCredentials)
	}
	if r.Action == "deny" {
		return "/credentials", "a deny rule lets nothing through: there is no request to add a header to"
	}
	if !r.Inspect && r.Protocol != "http" {
		return "/credentials", "the host can add a header only to a request it can read: set inspect (HTTPS) or protocol http (plain HTTP, where the secret crosses the internet unencrypted)"
	}
	if r.Inspect && r.Protocol == "http" {
		return "/credentials", "inspect is for HTTPS and protocol http is plain HTTP: a rule is one or the other"
	}
	if p, err := dest.ParsePattern(r.Host); err != nil || !p.IsName() {
		return "/credentials", "credentials are for one name, `*.name` or `**.name`: a secret must not go to an address, a range or every destination"
	}
	seen := map[string]bool{}
	for i, c := range r.Credentials {
		if why := CheckEgressHeader(c.Header); why != "" {
			return fmt.Sprintf("/credentials/%d/header", i), why
		}
		l := strings.ToLower(c.Header)
		if seen[l] {
			return fmt.Sprintf("/credentials/%d/header", i), "this header is listed twice"
		}
		seen[l] = true
		if why := CheckEgressHeaderValue(c.Value); why != "" {
			return fmt.Sprintf("/credentials/%d/value", i), why
		}
	}
	return "", ""
}
