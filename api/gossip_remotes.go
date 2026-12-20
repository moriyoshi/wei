package api

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/egress/dest"
)

// Gossip's remotes (.agents/docs/design/gossip.md, "G4. Remotes, fetch and the policy"): the repositories outside the environment that the
// environment's Gossip fetches from (and, in G5, pushes to). The list is the daemon's, kept beside the plugin's record; the plugin never sees
// a credential: the daemon makes an egress rule for the remote's host and adds the header on the way out (plugin-egress.md).

// Limits of the remote registry.
const (
	MaxGossipRemotes     = 16
	MaxGossipPushRules   = 64
	MaxGossipURL         = 300
	MaxGossipFetchEvery  = 7 * 24 * 3600
	MinGossipFetchEvery  = 300
	MaxGossipRemoteRefs  = 5000
	MaxGossipSecretBytes = 4096
)

// GossipUpstreamNamespace is the pseudo machine whose namespace holds what the remotes' fetches bring (`refs/namespaces/upstream/refs/heads/<remote>/<branch>`);
// a machine fetches it as `refs/gossip/upstream/...`.
const GossipUpstreamNamespace = "upstream"

// The kinds of a remote's credential.
const (
	GossipCredNone   = "none"
	GossipCredBasic  = "basic"
	GossipCredBearer = "bearer"
)

// GossipCredential says what the daemon holds for a remote. It never has the secret.
type GossipCredential struct {
	// Kind is none, basic or bearer.
	Kind string `json:"kind"`
	// User is the user name of a basic credential (not a secret).
	User string `json:"user,omitempty"`
	// Set: the daemon holds the secret.
	Set bool `json:"set"`
}

// GossipCredentialRequest is PUT .../remotes/{name}/credential. Secret is write-only: nothing returns it, and nothing logs it.
type GossipCredentialRequest struct {
	Kind string `json:"kind" api:"required,enum=basic|bearer"`
	// User is the user name of a basic credential (GitHub accepts any name with a token as the password).
	User   string `json:"user,omitempty" api:"maxlen=128,pattern=printable"`
	Secret string `json:"secret" api:"required,minlen=1,maxlen=4096"`
}

// GossipFetchSettings says whether the daemon fetches the remote by itself.
type GossipFetchSettings struct {
	Enabled bool `json:"enabled"`
	// EverySeconds is how often (300 to 604800; 3600 when it says nothing and enabled).
	EverySeconds int `json:"every_seconds,omitempty" api:"min=300,max=604800"`
}

// GossipPushWhere are the bounds a push rule puts on what it lets go.
type GossipPushWhere struct {
	Commits int   `json:"commits,omitempty" api:"min=1,max=100000"`
	Files   int   `json:"files,omitempty" api:"min=1,max=1000000"`
	Bytes   int64 `json:"bytes,omitempty" api:"min=1"`
	// FF: only a fast-forward goes (always so for allow).
	FF bool `json:"ff,omitempty"`
}

// The actions of a push rule, how the commits go out, and whether the person may choose another at the card.
const (
	GossipActionAllow = "allow"
	GossipActionAsk   = "ask"
	GossipActionDeny  = "deny"

	GossipSignResign = "resign"
	GossipSignSquash = "squash"
	GossipSignNone   = "none"

	GossipOverrideAllowed = "allowed"
	GossipOverrideNever   = "never"

	GossipKindCommits  = "commits"
	GossipKindSnapshot = "snapshot"
	GossipKindNotes    = "notes"
)

// GossipPushRule is one rule of a remote's push policy: the first that matches decides. Every field that is set must match.
type GossipPushRule struct {
	// From is a glob over `<machine>/<ref>` (`web/feature/*`); Machine a glob over the machine's name; Label a label of the machine (`ai`).
	From    string `json:"from,omitempty" api:"maxlen=300,pattern=printable"`
	Machine string `json:"machine,omitempty" api:"maxlen=64,pattern=printable"`
	Label   string `json:"label,omitempty" api:"maxlen=32,pattern=printable"`
	// Kind is commits, snapshot or notes.
	Kind string `json:"kind,omitempty" api:"enum=commits|snapshot|notes"`
	// To is a glob over the remote's branch (`wei/*`).
	To    string          `json:"to,omitempty" api:"maxlen=300,pattern=printable"`
	Where GossipPushWhere `json:"where,omitzero"`
	// Action is allow, ask or deny (the default is ask: a rule that says nothing asks a person).
	Action string `json:"action,omitempty" api:"enum=allow|ask|deny"`
	// Protected: allow lets this rule decide for a protected branch (the remote's default branch, `release/*`, a tag); otherwise a push to one asks whatever the rule says.
	Protected string `json:"protected,omitempty" api:"enum=allow|ask"`
	// Sign is how the commits go out: resign, squash or none (none only where the machine's own commits are signed by keys the remote knows).
	Sign string `json:"sign,omitempty" api:"enum=resign|squash|none"`
	// Key is the fingerprint of the key that signs (the person's, held outside the plugin).
	Key string `json:"key,omitempty" api:"maxlen=100,pattern=printable"`
	// Override is whether a person may choose another way to sign at the card (never, by default).
	Override string `json:"override,omitempty" api:"enum=allowed|never"`
	// Rate is how many pushes an hour this rule lets go without asking.
	Rate int `json:"rate,omitempty" api:"min=1,max=1000"`
}

// GossipRemoteSpec is what makes a remote: its name, address, how it is fetched and its push policy. The credential is never part of it (a
// Vagrantfile carries none: a field that looks like one is refused naming it).
type GossipRemoteSpec struct {
	Name  Name                 `json:"name" api:"required"`
	URL   string               `json:"url" api:"required,minlen=1,maxlen=300"`
	Fetch *GossipFetchSettings `json:"fetch,omitempty"`
	Push  []GossipPushRule     `json:"push,omitempty" api:"maxitems=64"`
	// Committer is who the commits of a re-signed or squashed push go out as. A person sets it: a proposal of a Vagrantfile has none (it is refused naming the field).
	Committer *GossipIdentity `json:"committer,omitempty"`
}

// GossipRemoteUpdate is PUT .../remotes/{name}: the address, how it is fetched and the push policy (the name is the path's).
type GossipRemoteUpdate struct {
	URL       string               `json:"url" api:"required,minlen=1,maxlen=300"`
	Fetch     *GossipFetchSettings `json:"fetch,omitempty"`
	Push      []GossipPushRule     `json:"push,omitempty" api:"maxitems=64"`
	Committer *GossipIdentity      `json:"committer,omitempty"`
}

// GossipRemoteRule is the egress rule the daemon made for the remote.
type GossipRemoteRule struct {
	ID   string `json:"id"`
	Host string `json:"host"`
	Port int    `json:"port"`
	// State is the rule's: empty when it is in force, or why it is not (capped).
	State string `json:"state,omitempty"`
	// Inspect: the host inspects the connection and adds the credential's header.
	Inspect bool `json:"inspect"`
	// FetchOnly: the rule lets Git's read paths through and no `git-receive-pack` request (only with inspection).
	FetchOnly bool `json:"fetch_only"`
}

// GossipFetched is the outcome of the last fetch of a remote.
type GossipFetched struct {
	At time.Time `json:"at"`
	OK bool      `json:"ok"`
	// Error is why it failed (text the daemon or Git wrote, cut; a credential is never in it).
	Error string `json:"error,omitempty"`
	// Refs is how many refs the remote's namespace holds after it.
	Refs int `json:"refs"`
	// By is who asked: `person (web)`, `person (socket)` or `daemon` (the schedule).
	By string `json:"by,omitempty"`
}

// GossipRemote is a remote as the daemon holds it.
type GossipRemote struct {
	Name       Name                `json:"name"`
	URL        string              `json:"url"`
	Host       string              `json:"host"`
	Port       int                 `json:"port"`
	Credential GossipCredential    `json:"credential"`
	Fetch      GossipFetchSettings `json:"fetch"`
	Push       []GossipPushRule    `json:"push"`
	// Committer is who a re-signed or squashed push goes out as (absent: none is set, and such a push is refused until a person sets one).
	Committer *GossipIdentity `json:"committer,omitempty"`
	// Rule is the egress rule that lets the plugin reach the remote (absent when the daemon has none to make: the plugin is off or the remote was refused).
	Rule *GossipRemoteRule `json:"rule,omitempty"`
	// Source is person (made or confirmed by a person) or vagrantfile (a proposal of the project that a person confirmed).
	Source    string         `json:"source"`
	CreatedAt time.Time      `json:"created_at"`
	LastFetch *GossipFetched `json:"last_fetch,omitempty"`
	// Namespace is where its refs are in the repository: `refs/gossip/upstream/refs/heads/<name>/`, as a machine fetches them.
	Namespace string `json:"namespace"`
}

// GossipRemoteProposal is a remote that the Vagrantfile proposes and no person confirmed yet (or that differs from the one a person accepted).
// Nothing of it is in force: no rule, no fetch, until a person confirms exactly this proposal.
type GossipRemoteProposal struct {
	Name  Name                `json:"name"`
	URL   string              `json:"url"`
	Fetch GossipFetchSettings `json:"fetch"`
	Push  []GossipPushRule    `json:"push"`
	// Digest names this proposal: confirming says it back, so that what is applied is what was shown.
	Digest string `json:"digest"`
	// Change is new (no such remote), looser (it would widen what an accepted remote may do: a new address, a rule that lets more go) or tighter
	// (only narrower: it is applied by the daemon and listed here for a moment, as `applied`).
	Change string `json:"change"`
	// Changes says what differs from the accepted remote, in words (absent for a new remote).
	Changes []string `json:"changes,omitempty"`
	// State is pending, declined (a person turned it down: it is not offered again while the Vagrantfile says the same) or applied.
	State string `json:"state"`
}

// The Change and State values of a proposal.
const (
	GossipChangeNew     = "new"
	GossipChangeLooser  = "looser"
	GossipChangeTighter = "tighter"
	GossipChangeSame    = "same"

	GossipProposalPending  = "pending"
	GossipProposalDeclined = "declined"
)

// GossipRemotes is GET /environments/{env}/gossip/remotes.
type GossipRemotes struct {
	Remotes   []GossipRemote         `json:"remotes"`
	Proposals []GossipRemoteProposal `json:"proposals"`
	// Egress says whether the plugin has a way out that remotes can use: the plugin is on and its proxy is attached.
	Egress string `json:"egress,omitempty"`
}

// GossipConfirm is POST .../remotes/proposals/{name}/confirm.
type GossipConfirm struct {
	Digest string `json:"digest" api:"required,minlen=8,maxlen=100"`
}

// GossipFetchResult is the answer to a fetch.
type GossipFetchResult struct {
	Remote Name          `json:"remote"`
	Fetch  GossipFetched `json:"fetch"`
	Refs   []GossipRef   `json:"refs"`
}

// GossipPolicyQuery is POST .../remotes/{name}/policy: a push to judge (a dry run of the remote's policy; nothing is pushed).
type GossipPolicyQuery struct {
	Machine string   `json:"machine" api:"required,pattern=name"`
	Ref     string   `json:"ref" api:"required,minlen=1,maxlen=200,pattern=printable"`
	To      string   `json:"to" api:"required,minlen=1,maxlen=200,pattern=printable"`
	Kind    string   `json:"kind,omitempty" api:"enum=commits|snapshot|notes"`
	Labels  []string `json:"labels,omitempty" api:"maxitems=16,elemmaxlen=32"`
	Commits int      `json:"commits,omitempty" api:"min=0"`
	Files   int      `json:"files,omitempty" api:"min=0"`
	Bytes   int64    `json:"bytes,omitempty" api:"min=0"`
	// FastForward: the push only adds commits to what the remote's branch has.
	FastForward bool `json:"fast_forward,omitempty"`
	// Flagged: the preview found something that looks like a secret.
	Flagged bool `json:"flagged,omitempty"`
	// Recent is how many pushes this rule let go in the last hour.
	Recent int `json:"recent,omitempty" api:"min=0"`
}

// GossipPolicyDecision is what the policy says of a push.
type GossipPolicyDecision struct {
	// Action is allow, ask or deny; Rule is the index of the rule that decided (-1: none matched, the default asked).
	Action string `json:"action"`
	Rule   int    `json:"rule"`
	Sign   string `json:"sign,omitempty"`
	Key    string `json:"key,omitempty"`
	// Override: a person may choose another way to sign at the card.
	Override bool `json:"override"`
	// Reason says why, in words (the rule, a protected branch, a secret, the rate).
	Reason    string `json:"reason"`
	Protected bool   `json:"protected"`
}

// ParseGossipRemoteURL judges a remote's address (the plan's list): https only, no `ext::`, `file:`, ssh or other transport, no user name or password in it
// (a credential is a thing of its own), a name and not an address, a name that is not this computer or a private network, a port from 1 to 65535, no
// query or fragment. It returns the host (ASCII, lower case), the port (443 when the address has none) and the path, with a pointer-less reason when it is
// not good. (What the host's own addresses are, and what the daemon's cap says, only the daemon knows; the egress rule it makes says them.)
func ParseGossipRemoteURL(raw string) (host string, port int, path string, why string) {
	if raw == "" || len(raw) > MaxGossipURL {
		return "", 0, "", fmt.Sprintf("an address of at most %d characters", MaxGossipURL)
	}
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c < 0x21 || c > 0x7e {
			return "", 0, "", "an address is printable ASCII with no space (write a name with non-ASCII letters in its xn-- form)"
		}
	}
	lower := strings.ToLower(raw)
	switch {
	case strings.HasPrefix(lower, "ext::"), strings.HasPrefix(lower, "file:"), strings.HasPrefix(lower, "ssh:"), strings.HasPrefix(lower, "git:"),
		strings.HasPrefix(lower, "http:"), strings.HasPrefix(lower, "ftp"), strings.Contains(lower, "::"):
		return "", 0, "", "only https:// addresses are fetched from (not ext::, file:, ssh:, git: or plain http:)"
	case !strings.HasPrefix(lower, "https://"):
		return "", 0, "", "an address begins with https://"
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", 0, "", "not an address"
	}
	if u.User != nil || strings.Contains(strings.TrimPrefix(raw, "https://"), "@") {
		return "", 0, "", "an address carries no user name or password: set the credential of the remote instead"
	}
	if u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#") {
		return "", 0, "", "an address has no query or fragment"
	}
	if strings.Contains(u.Path, "..") || strings.Contains(u.EscapedPath(), "%") || strings.Contains(u.Path, "//") || strings.Contains(u.Path, "\\") {
		return "", 0, "", "a path with no `..`, no `//` and no escapes"
	}
	h := u.Hostname()
	if h == "" || strings.HasPrefix(h, "[") {
		return "", 0, "", "the address has no host name"
	}
	if _, err := netip.ParseAddr(h); err == nil || strings.Trim(h, "0123456789.") == "" {
		return "", 0, "", "a remote is a name, not an address: a name can be checked against the destination the daemon lets the plugin reach"
	}
	name, err := dest.CheckName(h)
	if err != nil {
		return "", 0, "", err.Error()
	}
	for _, bad := range []string{"localhost", "local", "localdomain", "internal", "lan", "home", "corp", "intranet", "home.arpa"} {
		if name == bad || strings.HasSuffix(name, "."+bad) {
			return "", 0, "", name + " is a name of this computer or a private network: a plugin reaches nothing a machine of the environment can't"
		}
	}
	port = 443
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", 0, "", "the port is a number from 1 to 65535"
		}
		port = n
	}
	path = strings.TrimRight(u.Path, "/")
	if path == "" || path == "/" {
		return "", 0, "", "the address names a repository: https://host/path/repo.git"
	}
	return name, port, path, ""
}

// GossipRemoteErrors judges a remote's spec, naming the field of each fault. prefix is the pointer of the spec ("" or "/remotes/0").
func GossipRemoteErrors(prefix string, s GossipRemoteSpec) FieldErrors {
	var errs FieldErrors
	add := func(p, why string) { errs = append(errs, FieldError{Pointer: prefix + p, Reason: why}) }
	if !ValidName(string(s.Name)) || strings.ContainsAny(string(s.Name), ".") || len(s.Name) > 32 {
		add("/name", "a remote's name is letters, digits, - and _ (at most 32): it is part of the names of its refs")
	}
	if _, _, _, why := ParseGossipRemoteURL(s.URL); why != "" {
		add("/url", why)
	}
	errs = append(errs, GossipFetchErrors(prefix+"/fetch", s.Fetch)...)
	errs = append(errs, GossipPushErrors(prefix+"/push", s.Push)...)
	errs = append(errs, GossipIdentityErrors(prefix+"/committer", s.Committer)...)
	return errs
}

// GossipFetchErrors judges the fetch settings.
func GossipFetchErrors(prefix string, f *GossipFetchSettings) FieldErrors {
	if f == nil {
		return nil
	}
	if f.Enabled && f.EverySeconds != 0 && (f.EverySeconds < MinGossipFetchEvery || f.EverySeconds > MaxGossipFetchEvery) {
		return FieldErrors{{Pointer: prefix + "/every_seconds", Reason: fmt.Sprintf("from %d to %d seconds", MinGossipFetchEvery, MaxGossipFetchEvery)}}
	}
	if !f.Enabled && f.EverySeconds != 0 {
		return FieldErrors{{Pointer: prefix + "/every_seconds", Reason: "a time between fetches goes with enabled: true"}}
	}
	return nil
}

// GossipPushErrors judges a push policy: each rule's fields against what a rule can say, naming the one that is wrong.
func GossipPushErrors(prefix string, rules []GossipPushRule) FieldErrors {
	var errs FieldErrors
	if len(rules) > MaxGossipPushRules {
		return FieldErrors{{Pointer: prefix, Reason: fmt.Sprintf("at most %d rules", MaxGossipPushRules)}}
	}
	for i, r := range rules {
		at := fmt.Sprintf("%s/%d", prefix, i)
		add := func(p, why string) { errs = append(errs, FieldError{Pointer: at + p, Reason: why}) }
		for _, g := range []struct{ field, v string }{{"from", r.From}, {"machine", r.Machine}, {"to", r.To}} {
			if g.v != "" && !validGlob(g.v) {
				add("/"+g.field, "a glob: letters, digits and . _ - / with * and ? (at most 300 characters)")
			}
		}
		if r.Label != "" && !validGlob(r.Label) {
			add("/label", "a label of a machine")
		}
		if r.Action == GossipActionAllow {
			if r.Sign == "" {
				add("/sign", "a rule that lets a push go says how its commits are signed: resign, squash or none")
			}
			if r.Sign == GossipSignNone && r.Key != "" {
				add("/key", "a push that is not re-signed has no key to sign with")
			}
		}
		if r.Action != GossipActionAllow && r.Rate != 0 {
			add("/rate", "a rate limits what a rule lets go without asking: it goes with action allow")
		}
		if r.Protected != "" && r.Action != GossipActionAllow {
			add("/protected", "a rule decides for a protected branch only when it allows")
		}
		if r.Override == GossipOverrideAllowed && r.Action == GossipActionDeny {
			add("/override", "a denied push has no card to choose at")
		}
		if r.Key != "" && !gossipKeyRe.MatchString(r.Key) {
			add("/key", "the fingerprint of a key, as `ssh-add -l` writes it: SHA256: and 43 characters")
		}
	}
	return errs
}

var gossipKeyRe = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)

func validGlob(s string) bool {
	if s == "" || len(s) > 300 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._-/*?@+=,", c) >= 0) {
			return false
		}
	}
	return true
}

// GossipRemoteNamesTaken lists names that may not be a remote's: they are namespaces or ref components of their own.
var GossipRemoteNamesTaken = []string{"upstream", "wei", "me", "all", "head", "refs", "proposals", "credential", "fetch", "policy"}

// GossipRemoteNameTaken says whether a name may not be a remote's (case-folded).
func GossipRemoteNameTaken(n string) bool {
	return slices.Contains(GossipRemoteNamesTaken, strings.ToLower(n))
}

// The codes of Gossip's remotes (409).
const (
	// CodeGossipRemoteExists: a remote of that name exists.
	CodeGossipRemoteExists = "gossip_remote_exists"
	// CodeGossipProposalChanged: the Vagrantfile's proposal is not the one the person saw (its digest differs).
	CodeGossipProposalChanged = "gossip_proposal_changed"
)

// EnvironmentGossipSpec is the environment-wide part of a Vagrantfile's Gossip settings (the machines' is MachineSpec.Gossip).
type EnvironmentGossipSpec struct {
	// Remotes are proposals. No credential is part of one: a Vagrantfile never carries a secret.
	Remotes []GossipRemoteSpec `json:"remotes,omitempty" api:"maxitems=16"`
}

// EnvironmentGossipErrors judges the environment's Gossip settings of a spec (pointer prefix "/gossip").
func EnvironmentGossipErrors(g *EnvironmentGossipSpec) FieldErrors {
	if g == nil {
		return nil
	}
	var errs FieldErrors
	if len(g.Remotes) > MaxGossipRemotes {
		return FieldErrors{{Pointer: "/gossip/remotes", Reason: fmt.Sprintf("at most %d remotes", MaxGossipRemotes)}}
	}
	seen := map[string]bool{}
	for i, r := range g.Remotes {
		at := fmt.Sprintf("/gossip/remotes/%d", i)
		errs = append(errs, GossipRemoteErrors(at, r)...)
		if r.Committer != nil {
			errs = append(errs, FieldError{Pointer: at + "/committer", Reason: "a proposal carries no committer: a person says who the commits go out as"})
		}
		l := strings.ToLower(string(r.Name))
		if GossipRemoteNameTaken(l) {
			errs = append(errs, FieldError{Pointer: at + "/name", Reason: string(r.Name) + " is not a name a remote may have (it is a namespace or a part of the routes)"})
		}
		if seen[l] {
			errs = append(errs, FieldError{Pointer: at + "/name", Reason: "two remotes have this name"})
		}
		seen[l] = true
	}
	return errs
}
