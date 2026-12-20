package egress

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress/dest"
)

// Actions of a rule.
const (
	Allow = "allow"
	Deny  = "deny"
)

// Where a rule comes from.
const (
	// SourceSpec: the Vagrantfile (or the API's spec) said so. Replaced as a set at each `up`; not editable.
	SourceSpec = "spec"
	// SourcePerson: a person decided, in the web UI, with the command line or on the socket.
	SourcePerson = "person"
	// SourceDaemon: the daemon made it for a feature of its own (the destinations of a catalog recipe, a Gossip remote). A person does not change
	// or remove it (`rule_from_daemon`): they change what made it.
	SourceDaemon = "daemon"
)

// Protocols the host expects on a connection (R1).
const (
	ProtoTLS  = "tls"
	ProtoHTTP = "http"
	ProtoSSH  = "ssh"
	ProtoAny  = "any"
)

// Rule is one decision about a destination. The JSON form is the file of the daemon's state, and what the API sends is built
// from it (api.EgressRule).
type Rule struct {
	ID      string `json:"id"`
	Env     string `json:"env"`
	Machine string `json:"machine,omitempty"` // empty: the whole environment
	Action  string `json:"action"`
	Host    string `json:"host"`
	Proto   string `json:"proto"`
	Ports   []int  `json:"ports,omitempty"` // empty: every port

	// What the host checks on the connection (access restrictions, docs/egress.md).
	Protocol     string   `json:"protocol,omitempty"`      // R1: tls, http, ssh or any; "" is by the port
	ECH          string   `json:"ech,omitempty"`           // R2: "allow" lets a hello with an encrypted name through
	Methods      []string `json:"methods,omitempty"`       // R5 and R6: HTTP methods allowed
	PathPrefixes []string `json:"path_prefixes,omitempty"` // R5 and R6: HTTP paths allowed
	// Queries are the query strings a request may carry (R6 only, exact, without the `?`): a request that has a query must have one of these, one that has none
	// is not held to it. A Gossip remote's rule says `service=git-upload-pack`, so that Git's discovery for a push (`info/refs?service=git-receive-pack`, which
	// shares its path with a fetch's) is refused while no push is let through. Daemon rules only; the API shows no query.
	Queries []string `json:"queries,omitempty"`
	Inspect bool     `json:"inspect,omitempty"` // R6: the host ends the TLS connection and judges each request
	// ClientCert names a client certificate of the environment (ClientCerts) that the host presents when the server of an inspected connection asks.
	ClientCert string `json:"client_cert,omitempty"`
	// Credentials names the headers the host adds (R7). Their values are not here: they are in Secrets (egress-secrets.json), so that
	// a copy of a rule, a log line or the policy file never has one.
	Credentials []string `json:"credentials,omitempty"`
	During      string   `json:"during,omitempty"`     // R4: "provision": only while the machine is being provisioned
	UntilStop   bool     `json:"until_stop,omitempty"` // R4: until the machine stops
	Duration    int      `json:"duration,omitempty"`   // R4: seconds the rule lasts from each `up` (a Vagrantfile rule)

	Source string `json:"source"`
	// Owner is what a rule of the daemon belongs to (`remote:origin`, `catalog`): the rule keeps its identity, and the values of its
	// credentials, while it belongs to the same owner, whatever else about it changes (the host of a remote). Empty for any other rule.
	Owner     string    `json:"owner,omitempty"`
	Once      bool      `json:"once,omitempty"`
	Expires   time.Time `json:"expires,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by,omitempty"`
	Hits      uint64    `json:"hits,omitempty"`
	LastHit   time.Time `json:"last_hit,omitempty"`

	pat dest.Pattern
}

// Compile parses the host pattern (after loading, and on any change).
func (r *Rule) Compile() error {
	p, err := dest.ParsePattern(r.Host)
	if err != nil {
		return fmt.Errorf("host %q: %w", r.Host, err)
	}
	r.pat = p
	r.Host = p.String()
	return nil
}

// Pattern is the compiled host.
func (r *Rule) Pattern() dest.Pattern { return r.pat }

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "r_" + hex.EncodeToString(b[:])
}

// Valid names the field that is wrong, in the words of the API.
func (r *Rule) Valid() error {
	switch r.Action {
	case Allow, Deny:
	default:
		return fieldErr("action", "must be allow or deny")
	}
	if err := r.Compile(); err != nil {
		return fieldErr("host", err.Error())
	}
	switch r.Proto {
	case "tcp", "any":
	case "udp":
	default:
		return fieldErr("proto", "must be tcp, udp or any")
	}
	if len(r.Ports) > 64 {
		return fieldErr("ports", "at most 64 ports")
	}
	for _, p := range r.Ports {
		if p < 1 || p > 65535 {
			return fieldErr("ports", fmt.Sprintf("%d is not a port between 1 and 65535", p))
		}
	}
	switch r.Protocol {
	case "", ProtoTLS, ProtoHTTP, ProtoSSH, ProtoAny:
	default:
		return fieldErr("protocol", "must be tls, http, ssh or any")
	}
	switch r.ECH {
	case "", "allow", "refuse":
	default:
		return fieldErr("ech", "must be allow or refuse")
	}
	if r.ECH == "allow" && r.Protocol != "" && r.Protocol != ProtoTLS {
		return fieldErr("ech", "only means something for protocol tls")
	}
	if (len(r.Methods) > 0 || len(r.PathPrefixes) > 0) && r.Action != Allow {
		return fieldErr("methods", "methods and path prefixes restrict what a rule allows; a deny rule has none")
	}
	if len(r.Methods) > 0 || len(r.PathPrefixes) > 0 {
		if r.Protocol != "" && r.Protocol != ProtoHTTP && !(r.Inspect && r.Protocol == ProtoTLS) {
			return fieldErr("methods", "methods and path prefixes need protocol http (plain HTTP) or inspect (HTTPS): the host can read nothing else")
		}
	}
	if r.Inspect {
		if r.Action != Allow {
			return fieldErr("inspect", "a deny rule has nothing to inspect: it refuses the connection")
		}
		if r.Protocol != "" && r.Protocol != ProtoTLS {
			return fieldErr("inspect", "inspect is for HTTPS: protocol must be tls (or absent)")
		}
		if r.Proto != "tcp" {
			return fieldErr("inspect", "inspect is for TCP: proto must be tcp")
		}
		if r.ECH == "allow" {
			return fieldErr("ech", "ech allow lets a hello hide the name that inspect has to read")
		}
	}
	if r.ClientCert != "" {
		if !provapi.ValidName(r.ClientCert) {
			return fieldErr("client_cert", "is a name of letters, digits, `_`, `.` and `-`, up to 63 characters")
		}
		if r.Action != Allow {
			return fieldErr("client_cert", "a deny rule presents no certificate: it refuses the connection")
		}
		if !r.Inspect {
			return fieldErr("client_cert", "the host presents a client certificate only on a connection it ends itself: set inspect")
		}
	}
	if err := r.validCredentials(); err != nil {
		return err
	}
	if len(r.Queries) > 0 && (!r.Inspect || r.Action != Allow) {
		return fieldErr("queries", "a rule judges query strings only on a connection the host inspects")
	}
	if len(r.Queries) > 8 {
		return fieldErr("queries", "at most 8")
	}
	for _, q := range r.Queries {
		if q == "" || len(q) > 128 || strings.ContainsAny(q, "?#% \\") || strings.IndexFunc(q, func(c rune) bool { return c < 0x21 || c > 0x7e }) >= 0 {
			return fieldErr("queries", fmt.Sprintf("%q is not a query string (printable ASCII, no ?, #, %%, space or backslash)", q))
		}
	}
	if len(r.Methods) > 16 {
		return fieldErr("methods", "at most 16")
	}
	for i, m := range r.Methods {
		if m == "" || len(m) > 20 || strings.ToUpper(m) != m || strings.Trim(m, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
			return fieldErr("methods", fmt.Sprintf("%q (entry %d) is not an HTTP method in capitals", m, i))
		}
	}
	if len(r.PathPrefixes) > 32 {
		return fieldErr("path_prefixes", "at most 32")
	}
	for _, p := range r.PathPrefixes {
		if !dest.ValidPathPrefix(p) {
			return fieldErr("path_prefixes", fmt.Sprintf("%q is not a path that starts with / and has no .. , %%2e, %%2f, backslash, or control character", p))
		}
	}
	switch r.During {
	case "", "provision":
	default:
		return fieldErr("during", "must be provision")
	}
	if r.During != "" && r.UntilStop {
		return fieldErr("until_stop", "during already ends the rule")
	}
	if r.Source == "" {
		return errors.New("source is empty")
	}
	return nil
}

// validCredentials checks the names of the headers a rule adds, and where they may be added (R7): only to the requests that the host
// can read (inspected HTTPS, plain HTTP), only by an allow rule, only for one name or the names under one, and never from a
// Vagrantfile.
func (r *Rule) validCredentials() error {
	if len(r.Credentials) == 0 {
		return nil
	}
	if r.Source == SourceSpec {
		return fieldErr("credentials", "a Vagrantfile can't carry credentials: it is a file that is copied and read (set them with `wei egress allow --header-from-file`)")
	}
	if len(r.Credentials) > provapi.MaxEgressCredentials {
		return fieldErr("credentials", fmt.Sprintf("at most %d headers", provapi.MaxEgressCredentials))
	}
	if r.Action != Allow {
		return fieldErr("credentials", "a deny rule lets nothing through: there is no request to add a header to")
	}
	if r.Inspect == (r.Protocol == ProtoHTTP) {
		return fieldErr("credentials", "the host can add a header only to a request it can read: set inspect (HTTPS) or protocol http (plain HTTP), not both")
	}
	if !r.pat.IsName() {
		return fieldErr("credentials", "credentials are for one name, `*.name` or `**.name`: a secret must not go to an address, a range or every destination")
	}
	seen := map[string]bool{}
	for _, h := range r.Credentials {
		if why := provapi.CheckEgressHeader(h); why != "" {
			return fieldErr("credentials", why)
		}
		l := strings.ToLower(h)
		if seen[l] {
			return fieldErr("credentials", h+" is listed twice")
		}
		seen[l] = true
	}
	return nil
}

// FieldError is a rule that is refused, naming its field.
type FieldError struct{ Field, Why string }

func (e *FieldError) Error() string { return e.Field + ": " + e.Why }

func fieldErr(f, why string) error { return &FieldError{Field: f, Why: why} }

// DefaultProtocol is what the host expects on a connection to a port when the rule says nothing (R1).
func DefaultProtocol(port int) string {
	switch port {
	case 443:
		return ProtoTLS
	case 80:
		return ProtoHTTP
	case 22:
		return ProtoSSH
	}
	return ProtoAny
}

// ProtocolFor is what the host expects for a connection to port under this rule.
func (r *Rule) ProtocolFor(port int) string {
	if r.Inspect {
		return ProtoTLS
	}
	if r.Protocol != "" {
		return r.Protocol
	}
	return DefaultProtocol(port)
}

// Matches says whether the rule is about this destination: a name, or an address (with the names the machine looked up for
// it), a protocol and a port.
func (r *Rule) Matches(t dest.Target, ringNames []string, proto string) bool {
	if r.Proto != "any" && r.Proto != "" && r.Proto != proto {
		return false
	}
	if len(r.Ports) > 0 && !slices.Contains(r.Ports, t.Port) {
		return false
	}
	return patternMatches(r.pat, t, ringNames)
}

// patternMatches: a name target is matched by name patterns and `*`; an address target by address and range patterns and `*`,
// and by a name pattern when the machine's recent lookups say that a name which the pattern covers resolved to the address.
func patternMatches(p dest.Pattern, t dest.Target, ringNames []string) bool {
	if !t.IsAddr() {
		return p.MatchName(t.Name)
	}
	if p.MatchAddr(t.Addr) {
		return true
	}
	if p.IsName() {
		for _, n := range ringNames {
			if p.MatchName(n) {
				return true
			}
		}
	}
	return false
}

// Live says whether the rule applies now: not expired, and its time box (R4) is open.
func (r *Rule) Live(now time.Time, provisioning bool) bool {
	if !r.Expires.IsZero() && !now.Before(r.Expires) {
		return false
	}
	if r.During == "provision" && !provisioning {
		return false
	}
	return true
}

// Key is what makes two rules the same decision (so that a rule from a Vagrantfile that did not change keeps its counters).
func (r *Rule) Key() string {
	return strings.Join([]string{r.Env, r.Machine, r.Action, r.Host, r.Proto, fmt.Sprint(r.Ports), r.Protocol, r.ECH,
		strings.Join(r.Methods, ","), strings.Join(r.PathPrefixes, ","), strings.Join(r.Queries, ","), r.During, fmt.Sprint(r.UntilStop), fmt.Sprint(r.Inspect), strings.Join(r.Credentials, ","), r.ClientCert}, "\x1f")
}

// ringAddrs lists addresses for a log line.
func addrList(as []netip.Addr) []string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = a.String()
	}
	return out
}
