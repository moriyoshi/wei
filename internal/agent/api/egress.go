package api

import (
	"fmt"
	"strings"

	"github.com/moriyoshi/wei/internal/egress/dest"
)

// The machine's way to the internet when the host allows it (docs/egress.md, .agents/docs/design/egress.md): an HTTP proxy that
// the agent runs on the machine's loopback. Every connection a program makes through it is opened by the host, which decides.
//
//	PUT    PathEgress          set the proxy up (EgressConfig), answer EgressStatus; the agent writes its settings files
//	GET    PathEgress          EgressStatus
//	DELETE PathEgress          stop the proxy and put back what was found
//	GET    PathEgressControl   Upgrade: wei-egress/1; the host's end of the control stream
//	PUT    PathEgressCA        put an environment's inspection CA certificate in the machine's trust store (EgressCAConfig), answer EgressCAStatus
//	GET    PathEgressCA        EgressCAStatus
//	DELETE PathEgressCA        take it out again
//	PUT    PathEgressEnvCA     the same for the environment CA (the root of the environment's own names); GET and DELETE as above
//
// The control stream carries a second session of package mux with the roles reversed: the agent is the client and opens one
// stream (target EgressTarget) for each connection a program asks for; the host is the server. A stream starts with one JSON
// line from the agent (EgressOpen) and one from the host (EgressOpened); after an answer that says OK, bytes go both ways.
// What the agent sends is what a program in the machine asked for: the host checks it again, and decides on it alone.

const (
	PathEgress        = "/v1/egress"
	PathEgressControl = "/v1/egress/control"
	// PathEgressCA is the CA of HTTPS inspection (capability egress-ca/1); PathEgressEnvCA the environment CA, the root of the environment's own names
	// (capability egress-env-ca/1). A machine has one of each, and each is trusted system-wide while the host wants it.
	PathEgressCA    = "/v1/egress/ca"
	PathEgressEnvCA = "/v1/egress/env-ca"
	// EgressUpgrade is the value of the Upgrade header of the control request.
	EgressUpgrade = "wei-egress/1"
	// EgressTarget is the name of the streams the agent opens in the control session.
	EgressTarget = "egress"
	// DefaultProxyPort is the proxy's port when the host does not say.
	DefaultProxyPort = 3128
	// MaxEgressLine bounds the JSON lines of a stream's opening.
	MaxEgressLine = 4096
)

// CapEgress: the agent takes PathEgress, and runs the proxy.
const CapEgress = "egress/1"

// CapEgressListen: the agent takes `listen_only` in the proxy's configuration: it listens and carries connections to the host, and writes no
// settings (no profile, no apt or Windows setting, nothing that is outside its own state). It is how a plugin's container gets a proxy
// (.agents/docs/design/plugin-egress.md): the daemon puts the address in the job's environment. The host checks it before it sends the field,
// because an agent that does not have it would drop the field and write settings into the plugin's image.
const CapEgressListen = "egress-listen/1"

// CapEgressCA: the agent takes PathEgressCA: it puts the CA certificate of an environment's HTTPS inspection in the machine's trust
// store (Linux: the system's, for Debian, Ubuntu, Alpine, Fedora, RHEL, SUSE and Arch; Windows: the machine's Root store) and takes it out again.
const CapEgressCA = "egress-ca/1"

// CapEgressEnvCA: the agent takes PathEgressEnvCA: it puts the environment CA (the root that can sign only the environment's own names) in the machine's trust
// store, beside the inspection CA, and in the bundles of the programs that keep a store of their own.
const CapEgressEnvCA = "egress-env-ca/1"

// The two CAs a machine may have in its trust store.
const (
	// EgressCAInspection is the CA of HTTPS inspection: in the machine only while a rule inspects.
	EgressCAInspection = "inspection"
	// EgressCAEnvironment is the CA of the environment's own names: in the machine while the environment's `certs` plugin is on.
	EgressCAEnvironment = "environment"
)

// EgressCAPath is the path of the CA of a kind ("" is the inspection CA).
func EgressCAPath(kind string) string {
	if kind == EgressCAEnvironment {
		return PathEgressEnvCA
	}
	return PathEgressCA
}

// MaxEgressCA bounds the PEM of a CA certificate.
const MaxEgressCA = 8 << 10

// EgressCAConfig is the host's PUT: the certificate (PEM, exactly one) and the label of the environment it belongs to. A machine
// has the CA of one environment (of each kind): a certificate of another label is refused (409) until the first is taken out.
type EgressCAConfig struct {
	Environment string `json:"environment"`
	Certificate string `json:"certificate"`
}

// EgressCAStatus is what the agent says of the CA.
type EgressCAStatus struct {
	Installed bool `json:"installed"`
	// Kind is which of the two CAs this is (EgressCAInspection or EgressCAEnvironment).
	Kind        string `json:"kind,omitempty"`
	Environment string `json:"environment,omitempty"`
	// Fingerprint is the SHA-256 of the certificate, in hex.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Stores says where it was put ("/usr/local/share/ca-certificates (update-ca-certificates)", "Windows Root store").
	Stores   []string `json:"stores,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// Problem says why it is not installed.
	Problem string `json:"problem,omitempty"`
	// Coverage says which programs of the machine trust the certificate now and which do not (those with a trust store of their own).
	// It is what the agent found and did on this machine: the host shows it to a person and uses it for nothing else.
	Coverage []EgressCACoverage `json:"coverage,omitempty"`
}

// The states of a line of coverage.
const (
	// CoverageCovered: programs of this kind trust the certificate (the agent put it where they read it).
	CoverageCovered = "covered"
	// CoverageNot: they do not, and a person may want to know.
	CoverageNot = "not_covered"
	// CoverageUnknown: the agent could not tell.
	CoverageUnknown = "unknown"
)

// MaxEgressCoverage is the most lines of coverage the agent reports.
const MaxEgressCoverage = 16

// EgressCACoverage is one line of the report of which programs trust the CA.
type EgressCACoverage struct {
	// Target names the programs ("the system's trust store", "Node.js", "Java").
	Target string `json:"target"`
	State  string `json:"state"`
	// Detail says how (the file and the variable) or why not.
	Detail string `json:"detail,omitempty"`
}

// Kinds of an opening.
const (
	// EgressConnect: a CONNECT request; bytes of any protocol follow the answer.
	EgressConnect = "connect"
	// EgressHTTP: a request in absolute form (plain HTTP); the agent sends the request in origin form after the answer.
	EgressHTTP = "http"
)

// EgressConfig is what the host asks for.
type EgressConfig struct {
	// Proxy is the proxy to run; nil takes the proxy away (as DELETE does).
	Proxy *EgressProxy `json:"proxy,omitempty"`
}

// EgressProxy configures the proxy.
type EgressProxy struct {
	// Port is the loopback port to listen on, on 127.0.0.1 and [::1] (1024 to 65535).
	Port int `json:"port"`
	// NoProxy lists what programs must not send to the proxy ("localhost", an address, a CIDR, a domain), as the machine's
	// own settings say it. The agent adds the loopback names itself.
	NoProxy []string `json:"no_proxy,omitempty"`
	// HoldSeconds is how long the host may keep a connection waiting for a person; the agent's own wait is this and five
	// seconds more.
	HoldSeconds int `json:"hold_seconds,omitempty"`
	// ListenOnly makes the agent listen and carry connections but write no settings for programs (capability egress-listen/1). A plugin's
	// container is given the proxy's address by the daemon, in the environment of its job, and nothing else in it is changed.
	ListenOnly bool `json:"listen_only,omitempty"`
}

// Validate checks a proxy configuration and says which field is wrong.
func (p EgressProxy) Validate() error {
	if p.Port < 1024 || p.Port > 65535 {
		return fmt.Errorf("proxy.port: %d is not between 1024 and 65535", p.Port)
	}
	if len(p.NoProxy) > 64 {
		return fmt.Errorf("proxy.no_proxy: at most 64 entries")
	}
	for _, e := range p.NoProxy {
		if e == "" || len(e) > 255 || strings.ContainsAny(e, " \t\r\n,\"'`$\\;&|<>()\x00") {
			return fmt.Errorf("proxy.no_proxy: %q is not a host, an address, a CIDR or a domain", e)
		}
	}
	if p.HoldSeconds < 0 || p.HoldSeconds > 3600 {
		return fmt.Errorf("proxy.hold_seconds: %d is not between 0 and 3600", p.HoldSeconds)
	}
	return nil
}

// Egress states.
const (
	EgressStateOK   = "ok"   // listening and the host is attached
	EgressStateAway = "away" // listening, the host is not attached (programs get 503)
	EgressStateDown = "down" // not listening: Problem says why
	EgressStateOff  = "off"  // no proxy configured
)

// EgressStatus is what the agent reports.
type EgressStatus struct {
	Enabled bool   `json:"enabled"`
	State   string `json:"state"`
	Port    int    `json:"port,omitempty"`
	// Listening lists the addresses the proxy listens on.
	Listening []string `json:"listening,omitempty"`
	// Attached: the host's end of the control stream is connected.
	Attached bool `json:"attached"`
	// Problem says why the proxy is down.
	Problem string `json:"problem,omitempty"`
	// Settings says what was written for programs ("environment, apt") or why not.
	Settings []string `json:"settings,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// Connections open now; Requests since the agent started; Refused are those the host said no to.
	Connections int    `json:"connections"`
	Requests    uint64 `json:"requests"`
	Refused     uint64 `json:"refused"`
}

// EgressProgram is what the agent says of the program that asked: its name, its process id and its user. It is read from
// the guest by the agent, so it is the machine's word and nothing more; it is shown to a person and never decides anything.
type EgressProgram struct {
	Name string `json:"name,omitempty"`
	PID  int    `json:"pid,omitempty"`
	User string `json:"user,omitempty"`
}

// EgressOpen is the first line of a stream: what the program asked for.
type EgressOpen struct {
	Kind string `json:"kind"`
	// Host is a name in its ASCII form, an IPv4 address, or an IPv6 address in brackets.
	Host string `json:"host"`
	Port int    `json:"port"`
	// Program is the requesting program as the machine reports it.
	Program *EgressProgram `json:"program,omitempty"`
}

// Check validates an opening the way the host does and returns the target. It is the same function in the agent and in the
// host; the host never trusts that the agent used it.
func (o EgressOpen) Check() (dest.Target, error) {
	if o.Kind != EgressConnect && o.Kind != EgressHTTP {
		return dest.Target{}, fmt.Errorf("kind %q is not connect or http", o.Kind)
	}
	return dest.ParseTarget(o.Host, o.Port)
}

// Codes of a refusal, which the agent turns into an X-Wei-Egress header, and the status that goes with each.
const (
	EgressCodeDenied      = "denied"              // 403: a rule, the cap or the host's setting says no
	EgressCodeRefused     = "refused"             // 403: the destination is never reachable
	EgressCodeLimit       = "limit"               // 429: too many connections or too many questions
	EgressCodeUnreachable = "unreachable"         // 502: the host could not connect
	EgressCodeAway        = "away"                // 503: the host is not attached
	EgressCodeTimeout     = "timeout"             // 504: nobody answered the question in time
	EgressCodeBad         = "bad"                 // 400: the request is not one the host takes
	EgressCodeInspection  = "inspection_down"     // 503: a rule inspects this connection and the environment's certificate manager is not running
	EgressCodeClientCert  = "client_cert_missing" // 503: the rule that allows the request names a client certificate that is not imported
)

// EgressStatusFor is the HTTP status a code stands for.
func EgressStatusFor(code string) int {
	switch code {
	case EgressCodeDenied, EgressCodeRefused:
		return 403
	case EgressCodeLimit:
		return 429
	case EgressCodeUnreachable:
		return 502
	case EgressCodeAway, EgressCodeInspection, EgressCodeClientCert:
		return 503
	case EgressCodeTimeout:
		return 504
	}
	return 400
}

// EgressOpened is the host's answer: OK, or a code and the sentence that tells a person what to do.
type EgressOpened struct {
	OK     bool   `json:"ok"`
	Code   string `json:"code,omitempty"`
	Reason string `json:"reason,omitempty"`
}
