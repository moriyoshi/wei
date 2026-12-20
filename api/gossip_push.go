package api

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Gossip's pushes (.agents/docs/design/gossip.md, "G5"): what goes from the environment's repository to a remote. A person asks for it (a machine's ref, a
// branch of the remote); the remote's policy says whether it goes without asking (`allow`), waits for a person (`ask`: a card), or is refused (`deny`). What
// goes out is signed commits: the plugin makes them, the daemon signs each with a key of its own SSH agent (the plugin holds no key), and the host adds the
// remote's credential on the way out (the plugin holds no token). Every step is a line of the change log.

// Limits of a push.
const (
	// MaxGossipPushCommits is the most commits one push carries (each of a re-signed push is a signature).
	MaxGossipPushCommits = 1000
	// MaxGossipPushFiles is the most files a push may change.
	MaxGossipPushFiles = 20000
	// MaxGossipPushList is how many commits a push's preview lists.
	MaxGossipPushList = 50
	// MaxGossipPushKept is how many pushes the daemon keeps of an environment (the permanent record is the change log).
	MaxGossipPushKept = 200
	// MaxGossipPushFlags is how many flags a preview lists.
	MaxGossipPushFlags = 20
	// GossipSignNamespace is the SSH signature namespace of a commit.
	GossipSignNamespace = "git"
)

// The states of a push.
const (
	// GossipPushWaiting: the policy asked, and a card waits for a person.
	GossipPushWaiting = "waiting"
	// GossipPushRunning: it goes now (a rule let it, or a person said yes).
	GossipPushRunning = "running"
	// GossipPushPushed: the remote has it.
	GossipPushPushed = "pushed"
	// GossipPushFailed: it was let go and did not arrive: the reason says why.
	GossipPushFailed = "failed"
	// GossipPushDenied: a rule refused it (or the policy's own limits): nothing was sent.
	GossipPushDenied = "denied"
	// GossipPushDeclined: a person said no at the card.
	GossipPushDeclined = "declined"
	// GossipPushExpired: nobody answered the card in time.
	GossipPushExpired = "expired"
)

// The codes of Gossip's pushes.
const (
	// CodeGossipNotFastForward: the remote's branch has commits that the ref lacks; a push that rewrites it is asked for with `force` (409).
	CodeGossipNotFastForward = "gossip_not_fast_forward"
	// CodeGossipNothingToPush: the remote has everything the ref has (409).
	CodeGossipNothingToPush = "gossip_nothing_to_push"
	// CodeGossipPushNotWaiting: the push is not waiting for a person: it was decided, or it ended (409).
	CodeGossipPushNotWaiting = "gossip_push_not_waiting"
	// CodeGossipNoKey: the push needs a key to sign with and the daemon has none to offer (409).
	CodeGossipNoKey = "gossip_no_key"
	// CodeGossipNoCredential: a remote that is pushed to has a credential (409).
	CodeGossipNoCredential = "gossip_no_credential"
	// CodeGossipNoIdentity: the commits of a re-signed push are made by someone: the remote names who (409).
	CodeGossipNoIdentity = "gossip_no_identity"
	// CodeGossipPushDenied: the remote's policy denies this push (403 where a call has no record to say it with).
	CodeGossipPushDenied = "gossip_push_denied"
)

// GossipIdentity is who the committer of a re-signed or squashed push is: the person the commits go out as. It is the remote's (set by a person; a Vagrantfile's
// proposal carries none), and the commits' authors are kept as they were.
type GossipIdentity struct {
	Name  string `json:"name" api:"required,minlen=1,maxlen=100,pattern=printable"`
	Email string `json:"email" api:"required,minlen=3,maxlen=100,pattern=printable"`
}

// GossipPushRequest is POST /environments/{env}/gossip/pushes.
type GossipPushRequest struct {
	// Remote is the remote's name.
	Remote Name `json:"remote" api:"required"`
	// Machine is the machine whose ref goes (`wei` for the notes branch).
	Machine string `json:"machine" api:"required,pattern=name"`
	// Ref is the machine's ref as the machine names it: a branch (`feature/x` or `refs/heads/feature/x`) or a ref of its snapshots (`refs/wip/code/...`).
	Ref string `json:"ref" api:"required,minlen=1,maxlen=200,pattern=printable"`
	// To is the remote's branch (`wei/x`) or a tag (`refs/tags/v1`).
	To string `json:"to" api:"required,minlen=1,maxlen=200,pattern=printable"`
	// Force asks to rewrite what the remote's branch has (the push is `--force-with-lease` to the tip the preview saw). A rule never lets a force push go: it asks.
	Force bool `json:"force,omitempty"`
	// Sign names how the commits go out when a person asks for another way than the rule's (only where the rule's `override` is allowed).
	Sign string `json:"sign,omitempty" api:"enum=resign|squash"`
}

// GossipPushCommit is one commit of a push, as the card lists it (guest text, cleaned).
type GossipPushCommit struct {
	Commit  string `json:"commit"`
	Author  string `json:"author"`
	Subject string `json:"subject"`
}

// GossipPushFlag is something in a push that looks like a secret. It names the file and the kind, never the text.
type GossipPushFlag struct {
	File string `json:"file,omitempty"`
	// Kind is private-key, token or secret-file (a file whose name is one that holds secrets).
	Kind string `json:"kind"`
}

// GossipPushPreview is what goes: the plugin's reading of the machine's ref against what the remote has.
type GossipPushPreview struct {
	// Kind is commits, snapshot or notes.
	Kind string `json:"kind"`
	// Tip is the commit the ref is at; what is pushed is made from it.
	Tip string `json:"tip"`
	// Base is the tip of the remote's branch as Gossip last saw it ("" for a branch the remote does not have).
	Base string `json:"base,omitempty"`
	// FastForward: the push only adds commits to the remote's branch.
	FastForward bool  `json:"fast_forward"`
	Commits     int   `json:"commits"`
	Files       int   `json:"files"`
	Bytes       int64 `json:"bytes"`
	// List are the first commits (oldest first), at most MaxGossipPushList.
	List          []GossipPushCommit `json:"list"`
	ListTruncated bool               `json:"list_truncated,omitempty"`
	// Flags are what looks like a secret (at most MaxGossipPushFlags; FlagsTruncated says there are more).
	Flags          []GossipPushFlag `json:"flags"`
	FlagsTruncated bool             `json:"flags_truncated,omitempty"`
}

// GossipPush is a push: the request, what it was judged to be, and how it went. A card is a push in the state `waiting`.
type GossipPush struct {
	ID      string `json:"id"`
	Remote  Name   `json:"remote"`
	Machine string `json:"machine"`
	Ref     string `json:"ref"`
	To      string `json:"to"`
	Force   bool   `json:"force,omitempty"`
	State   string `json:"state"`
	// Decision is what the remote's policy said (the rule, and why).
	Decision GossipPolicyDecision `json:"decision"`
	// Rule is the rule that decided, in words, as the card and the log say it ("" when none matched).
	Rule    string            `json:"rule,omitempty"`
	Preview GossipPushPreview `json:"preview"`
	// Sign is how the commits go out (resign, squash or none); Key the fingerprint of the key that signs them (empty for none).
	Sign string `json:"sign"`
	Key  string `json:"key,omitempty"`
	// Committer is the identity the commits go out as (resign and squash).
	Committer *GossipIdentity `json:"committer,omitempty"`
	// Override: a person may choose another way to sign at the card (the rule says so).
	Override bool `json:"override"`
	// By is who asked: `person (web)` or `person (socket)`. DecidedBy is who let it go: `rule`, or the person at the card.
	By        string `json:"by"`
	DecidedBy string `json:"decided_by,omitempty"`
	// Error is why it failed, was denied or was not let go (text the daemon or Git wrote, cut; no credential is ever in it).
	Error string `json:"error,omitempty"`
	// Pushed is the commit the remote's branch is at after it; Signed how many commits were signed.
	Pushed  string     `json:"pushed,omitempty"`
	Signed  int        `json:"signed,omitempty"`
	Created time.Time  `json:"created_at"`
	Decided *time.Time `json:"decided_at,omitempty"`
	Ended   *time.Time `json:"ended_at,omitempty"`
	// ExpiresAt is when a waiting card ends unanswered.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// GossipPushes is GET /environments/{env}/gossip/pushes: the pushes of the environment, the newest first (cards that wait are in it, in the state `waiting`).
type GossipPushes struct {
	Pushes []GossipPush `json:"pushes"`
	// Waiting is how many cards wait for a person.
	Waiting int `json:"waiting"`
}

// GossipPushDecision is POST .../pushes/{id}/decision: a person answers a card.
type GossipPushDecision struct {
	// Decision is approve or decline.
	Decision string `json:"decision" api:"required,enum=approve|decline"`
	// Sign names another way to sign than the rule's; only where the rule's `override` is allowed.
	Sign string `json:"sign,omitempty" api:"enum=resign|squash"`
}

var pushRefRe = regexp.MustCompile(`^refs/(heads|tags|wip)/[A-Za-z0-9._/@+=,-]+$`)

// NormalGossipPushRef is a ref as the request names it, whole (`feature/x` is `refs/heads/feature/x`); "" with a reason when it is none a push may carry. A ref of a
// private notes source is refused here: those never leave Gossip.
func NormalGossipPushRef(ref string) (string, string) {
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + ref
	}
	if len(ref) > 200 || !pushRefRe.MatchString(ref) || strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.HasSuffix(ref, "/") ||
		strings.HasSuffix(ref, ".lock") || strings.Contains(ref, "/.") || strings.HasSuffix(ref, ".") {
		return "", "a branch of the machine (feature/x), or one of its refs under refs/heads, refs/tags or refs/wip, in letters, digits and . _ - / @ + = ,"
	}
	if strings.HasPrefix(ref, GossipPrivateRefDir) {
		return "", "a private notes source never leaves Gossip"
	}
	return ref, ""
}

// NormalGossipPushTo is the remote's ref a push goes to, whole: a branch (`wei/x` is `refs/heads/wei/x`) or a tag (`refs/tags/v1`); "" with a reason when it is neither.
func NormalGossipPushTo(to string) (string, string) {
	ref := to
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + ref
	}
	if !strings.HasPrefix(ref, "refs/heads/") && !strings.HasPrefix(ref, "refs/tags/") {
		return "", "a branch of the remote (wei/x) or a tag (refs/tags/v1)"
	}
	if len(ref) > 200 || !pushRefRe.MatchString(ref) || strings.Contains(ref, "..") || strings.Contains(ref, "//") ||
		strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".lock") || strings.Contains(ref, "/.") || strings.HasSuffix(ref, ".") || strings.HasPrefix(ref, "refs/heads/-") {
		return "", "a branch or tag name of letters, digits and . _ - / @ + = , with no .., no // and no component that begins with a dot"
	}
	return ref, ""
}

// GossipPushRequestErrors judges a request, naming the field of each fault.
func GossipPushRequestErrors(q GossipPushRequest) FieldErrors {
	var errs FieldErrors
	if _, why := NormalGossipPushRef(q.Ref); why != "" {
		errs = append(errs, FieldError{Pointer: "/ref", Reason: why})
	}
	if _, why := NormalGossipPushTo(q.To); why != "" {
		errs = append(errs, FieldError{Pointer: "/to", Reason: why})
	}
	if q.Machine == GossipUpstreamNamespace {
		errs = append(errs, FieldError{Pointer: "/machine", Reason: "what the remotes brought is not pushed back: name a machine's ref"})
	}
	return errs
}

// GossipIdentityErrors judges a remote's committer (the pointer prefix is the identity's own).
func GossipIdentityErrors(prefix string, id *GossipIdentity) FieldErrors {
	if id == nil {
		return nil
	}
	var errs FieldErrors
	for _, f := range []struct{ field, v string }{{"name", id.Name}, {"email", id.Email}} {
		if f.v == "" || len(f.v) > 100 || strings.ContainsAny(f.v, "<>\n\r\x00") || strings.TrimSpace(f.v) != f.v {
			errs = append(errs, FieldError{Pointer: prefix + "/" + f.field, Reason: fmt.Sprintf("a %s of at most 100 characters with no < > or newline, and no space at its ends", f.field)})
		}
	}
	if !strings.Contains(id.Email, "@") {
		errs = append(errs, FieldError{Pointer: prefix + "/email", Reason: "an address with an @"})
	}
	return errs
}
