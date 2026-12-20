package webui

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// Lifetimes from the security model.
const (
	// LoginTokenTTL is the life of a login link: single use, bound to one origin.
	LoginTokenTTL = 60 * time.Second
	// spentMemory is how long the hash of a login token that was used or
	// expired is kept, to say which of the two it was.
	spentMemory = 15 * time.Minute
	maxSpent    = 256
	SessionTTL  = 12 * time.Hour
	TicketTTL   = 30 * time.Second
	// ExportTokenTTL is the life of the token that lets a browser download a volume's export: long enough for the page to ask for it and
	// the browser to follow the link, short enough that a link that leaks (a browser's history, a log of a proxy) is dead by then.
	ExportTokenTTL = 60 * time.Second
)

// Caps keep a runaway client from growing memory; the oldest entry goes first.
const (
	maxLoginTokens = 32
	maxSessions    = 256
	maxTickets     = 64
	// maxExportTokens: when it is reached the oldest token is dropped, not the new one refused (a download that is asked for must work;
	// the one that is dropped belonged to a click made a long time ago in a minute's span).
	maxExportTokens = 64
)

type secretEntry struct {
	hash    [sha256.Size]byte
	expires time.Time
	// env and machine bind a ticket to one terminal; env and volume, an export token to one volume.
	env, machine, volume string
	// origin is where the login, the session or the ticket works: the
	// LoopbackOrigin or a public URL's "scheme://host[:port]". A secret
	// presented from anywhere else is refused.
	origin string
}

// spentLogin remembers a login token that is no longer good.
type spentLogin struct {
	at      time.Time // when it was used, or when it expired
	expired bool
}

// Auth issues and checks the web UI's credentials. Everything is in memory on
// purpose: a daemon restart logs everyone out. Tokens are 256 random bits,
// stored only as SHA-256 hashes, and compared in constant time.
type Auth struct {
	now func() time.Time
	// baseURL returns "http://IP:port" of the web UI, or "" when it is off.
	baseURL func() string
	// origins holds the public URLs; nil when there are none.
	origins *Origins

	// onEnd, if set, is told about every login that ends, with the owner id
	// of its session token (provision.TokenOwner), so that what the login
	// opened (screens) ends with it.
	onEnd func(owner string)

	mu       sync.Mutex
	logins   []secretEntry
	spent    map[[sha256.Size]byte]spentLogin
	sessions []secretEntry
	tickets  []secretEntry
	exports  []secretEntry
}

var _ provision.Authority = (*Auth)(nil)

// AuthOptions configures an Auth.
type AuthOptions struct {
	Now     func() time.Time
	BaseURL func() string
	// Origins holds the public URLs. May be nil.
	Origins *Origins
}

// NewAuth returns an Auth with no credentials.
func NewAuth(o AuthOptions) *Auth {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.BaseURL == nil {
		o.BaseURL = func() string { return "" }
	}
	return &Auth{now: o.Now, baseURL: o.BaseURL, origins: o.Origins}
}

// OnSessionEnd registers f to be called, without any lock held, whenever a
// login ends: by logout, or noticed as expired.
func (a *Auth) OnSessionEnd(f func(owner string)) {
	a.mu.Lock()
	a.onEnd = f
	a.mu.Unlock()
}

func hashOwner(h [sha256.Size]byte) string { return provision.HashOwner(h) }

func newToken() (token string, hash [sha256.Size]byte, err error) {
	var b [32]byte
	if _, err = rand.Read(b[:]); err != nil {
		return "", hash, fmt.Errorf("webui: no randomness: %w", err)
	}
	token = base64.RawURLEncoding.EncodeToString(b[:])
	return token, sha256.Sum256([]byte(token)), nil
}

// prune drops expired entries. Caller holds a.mu.
func (a *Auth) prune(list []secretEntry, now time.Time) []secretEntry {
	out := list[:0]
	for _, e := range list {
		if now.Before(e.expires) {
			out = append(out, e)
		}
	}
	return out
}

// pruneLogins drops the login tokens that expired and remembers them, and
// forgets what is old. Caller holds a.mu.
func (a *Auth) pruneLogins(now time.Time) []secretEntry {
	if a.spent == nil {
		a.spent = map[[sha256.Size]byte]spentLogin{}
	}
	out := a.logins[:0]
	for _, e := range a.logins {
		if now.Before(e.expires) {
			out = append(out, e)
		} else {
			a.spent[e.hash] = spentLogin{at: e.expires, expired: true}
		}
	}
	a.logins = out
	for h, s := range a.spent {
		if now.Sub(s.at) > spentMemory || len(a.spent) > maxSpent {
			delete(a.spent, h)
		}
	}
	return out
}

func add(list []secretEntry, e secretEntry, limit int) []secretEntry {
	list = append(list, e)
	if len(list) > limit {
		list = list[len(list)-limit:]
	}
	return list
}

// find returns the index of the entry matching token, or -1. It compares
// against every entry without stopping early, so timing doesn't reveal how
// many entries matched a prefix.
func find(list []secretEntry, token string) int {
	h := sha256.Sum256([]byte(token))
	idx := -1
	for i := range list {
		if subtle.ConstantTimeCompare(h[:], list[i].hash[:]) == 1 {
			idx = i
		}
	}
	return idx
}

func remove(list []secretEntry, i int) []secretEntry { return append(list[:i], list[i+1:]...) }

// CreateLoginLink implements provision.Authority.
//
// The link is for one origin, and the login works only there. Without a
// requested address that is the first public URL when there is one, and the
// answer carries a second link, with a token of its own, at the loopback
// address. A requested address must be a public URL or the loopback one.
func (a *Auth) CreateLoginLink(requested string) (api.LoginLink, error) {
	base := a.baseURL()
	if base == "" {
		return api.LoginLink{}, provision.ErrUIDisabled
	}
	target, alt := base, ""
	targetKey := LoopbackOrigin
	if requested != "" {
		p, err := config.ParsePublicURL(requested)
		if err != nil {
			return api.LoginLink{}, &provision.URLError{Reason: fmt.Sprintf("%q %v", requested, err)}
		}
		switch n := p.Origin(); {
		case n == base:
		case a.origins != nil && a.origins.Has(n):
			target, targetKey = n, n
		default:
			return api.LoginLink{}, &provision.URLError{Reason: fmt.Sprintf("%s is not a public URL of the web UI (ui.public_urls, or added with ui --public-url) or its loopback address %s", n, base)}
		}
	} else if a.origins != nil {
		if first := a.origins.first(); first != "" {
			target, targetKey, alt = first, first, base
		}
	}
	link := api.LoginLink{}
	exp, tok, err := a.newLogin(targetKey)
	if err != nil {
		return link, err
	}
	// The token goes in the fragment: browsers never send it to a server, so
	// it can't end up in a request log or a Referer header.
	link.URL, link.ExpiresAt = target+"/#login="+tok, exp
	if alt != "" {
		_, tok, err := a.newLogin(LoopbackOrigin)
		if err != nil {
			return link, err
		}
		link.LoopbackURL = alt + "/#login=" + tok
	}
	return link, nil
}

func (a *Auth) newLogin(origin string) (time.Time, string, error) {
	tok, h, err := newToken()
	if err != nil {
		return time.Time{}, "", err
	}
	now := a.now()
	exp := now.Add(LoginTokenTTL)
	a.mu.Lock()
	a.logins = add(a.pruneLogins(now), secretEntry{hash: h, expires: exp, origin: origin}, maxLoginTokens)
	a.mu.Unlock()
	return exp.UTC(), tok, nil
}

// Login implements provision.Authority: the login token works once.
//
// It works once, and only at the origin that the link was made for. Presented
// at another it is refused and burned, as a ticket is.
func (a *Auth) Login(loginToken, origin string) (api.Secret, error) {
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneLogins(now)
	i := find(a.logins, loginToken)
	if i < 0 {
		if sp, ok := a.spent[sha256.Sum256([]byte(loginToken))]; ok {
			ago := now.Sub(sp.at).Round(time.Second)
			if sp.expired {
				return api.Secret{}, fmt.Errorf("%w %s ago (a link lasts %s); get a new one", provision.ErrLoginExpired, ago, LoginTokenTTL)
			}
			return api.Secret{}, fmt.Errorf("%w %s ago; a link works once, and a reload, a second tab or an earlier try at the wrong address spends it", provision.ErrLoginUsed, ago)
		}
		return api.Secret{}, fmt.Errorf("%w: this daemon did not make that link, or it was restarted since (a restart ends links and sessions)", provision.ErrInvalidToken)
	}
	bound := a.logins[i].origin
	a.spent[a.logins[i].hash] = spentLogin{at: now}
	a.logins = remove(a.logins, i)
	if bound != origin {
		return api.Secret{}, fmt.Errorf("%w (the link was made for %s; this request is for %s; the link is spent)", provision.ErrTokenOrigin, bound, origin)
	}

	tok, h, err := newToken()
	if err != nil {
		return api.Secret{}, err
	}
	exp := now.Add(SessionTTL)
	a.sessions = add(a.prune(a.sessions, now), secretEntry{hash: h, expires: exp, origin: origin}, maxSessions)
	return api.Secret{Token: tok, ExpiresAt: exp.UTC()}, nil
}

// ValidSession reports whether token is a live session that was started at
// origin.
func (a *Auth) ValidSession(token, origin string) bool {
	ok, _ := a.CheckSession(token, origin)
	return ok
}

// CheckSession is ValidSession that also says when the session is live but
// was started at another origin (only a holder of the token learns that).
func (a *Auth) CheckSession(token, origin string) (ok, otherOrigin bool) {
	now := a.now()
	a.mu.Lock()
	var gone []string
	kept := a.sessions[:0:0]
	for _, e := range a.sessions {
		if now.Before(e.expires) {
			kept = append(kept, e)
		} else {
			gone = append(gone, hashOwner(e.hash))
		}
	}
	a.sessions = kept
	i := -1
	if token != "" {
		i = find(a.sessions, token)
	}
	ok = i >= 0 && a.sessions[i].origin == origin
	otherOrigin = i >= 0 && !ok
	f := a.onEnd
	a.mu.Unlock()
	if f != nil {
		for _, o := range gone {
			f(o)
		}
	}
	return ok, otherOrigin
}

// Logout implements provision.Authority.
func (a *Auth) Logout(token string) {
	a.mu.Lock()
	owner := ""
	if i := find(a.sessions, token); i >= 0 {
		owner = hashOwner(a.sessions[i].hash)
		a.sessions = remove(a.sessions, i)
	}
	f := a.onEnd
	a.mu.Unlock()
	if owner != "" && f != nil {
		f(owner)
	}
}

// IssueTicket implements provision.Authority.
func (a *Auth) IssueTicket(env, machine, origin string) (api.Secret, error) {
	tok, h, err := newToken()
	if err != nil {
		return api.Secret{}, err
	}
	now := a.now()
	exp := now.Add(TicketTTL)
	a.mu.Lock()
	a.tickets = add(a.prune(a.tickets, now), secretEntry{hash: h, expires: exp, env: env, machine: machine, origin: origin}, maxTickets)
	a.mu.Unlock()
	return api.Secret{Token: tok, ExpiresAt: exp.UTC()}, nil
}

// ConsumeTicket checks and burns a terminal ticket. A ticket presented for
// the wrong machine is burned too: it was stolen or misused either way.
func (a *Auth) ConsumeTicket(token, env, machine, origin string) bool {
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tickets = a.prune(a.tickets, now)
	i := find(a.tickets, token)
	if i < 0 {
		return false
	}
	e := a.tickets[i]
	a.tickets = remove(a.tickets, i)
	return e.env == env && e.machine == machine && e.origin == origin
}

// IssueExportToken implements provision.Authority.
func (a *Auth) IssueExportToken(env, volume, origin string) (api.Secret, error) {
	tok, h, err := newToken()
	if err != nil {
		return api.Secret{}, err
	}
	now := a.now()
	exp := now.Add(ExportTokenTTL)
	a.mu.Lock()
	a.exports = add(a.prune(a.exports, now), secretEntry{hash: h, expires: exp, env: env, volume: volume, origin: origin}, maxExportTokens)
	a.mu.Unlock()
	return api.Secret{Token: tok, ExpiresAt: exp.UTC()}, nil
}

// ConsumeExportToken checks and burns an export token. It is spent by the first request that presents it, for whatever volume: one
// presented for another volume was stolen or misused either way, as with a ticket. It reports whether it was good for env and volume.
//
// The token is not tied to the origin it was asked for at: a link followed by the browser carries no header that says where the page is
// (a tunnel that rewrites Host would make every download look like one at the loopback address). What an origin binds is the asking, which
// is the person's, and ends the token with the origin (EndOrigin).
func (a *Auth) ConsumeExportToken(token, env, volume string) bool {
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.exports = a.prune(a.exports, now)
	i := find(a.exports, token)
	if i < 0 {
		return false
	}
	e := a.exports[i]
	a.exports = remove(a.exports, i)
	return e.env == env && e.volume == volume
}

// EndOrigin ends everything that was made for origin, which has stopped being
// accepted: its logins and tickets are dropped and its sessions end, each
// reported to the function of OnSessionEnd, so that what they opened ends too.
func (a *Auth) EndOrigin(origin string) {
	var gone []string
	a.mu.Lock()
	keep := func(list []secretEntry) []secretEntry {
		out := list[:0:0]
		for _, e := range list {
			if e.origin != origin {
				out = append(out, e)
			}
		}
		return out
	}
	for _, e := range a.sessions {
		if e.origin == origin {
			gone = append(gone, hashOwner(e.hash))
		}
	}
	a.logins, a.sessions, a.tickets, a.exports = keep(a.logins), keep(a.sessions), keep(a.tickets), keep(a.exports)
	f := a.onEnd
	a.mu.Unlock()
	if f != nil {
		for _, o := range gone {
			f(o)
		}
	}
}
