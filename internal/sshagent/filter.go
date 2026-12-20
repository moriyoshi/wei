package sshagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	provapi "github.com/moriyoshi/wei/api"
)

// Upstream opens connections to the real agent: one for each connection of a machine.
type Upstream interface {
	Open(ctx context.Context) (io.ReadWriteCloser, error)
}

// Question is what a person is asked about a signature.
type Question struct {
	Key     provapi.SSHAgentKey
	Purpose Purpose
	// HostNames are the names the policy's entries give the host key.
	HostNames []string
	Program   *provapi.SSHAgentProgram
}

// Confirmer asks a person. nil means allowed; ErrDenied, ErrExpired and ErrBusy say why not.
type Confirmer interface {
	Confirm(ctx context.Context, q Question) error
}

// Why a person's decision was not an allow.
var (
	ErrDenied  = errors.New("a person denied it")
	ErrExpired = errors.New("nobody answered in time")
	ErrBusy    = errors.New("too many questions wait for this machine, or it is muted")
)

// Event is something a connection did, for the counters and the audit.
type Event struct {
	// Kind is list, sign, refuse, bind or ask.
	Kind    string
	Outcome string // allowed, refused, denied, expired
	Reason  string
	Key     string // fingerprint
	Purpose Purpose
	// HostNames are the names the policy gives the host.
	HostNames []string
}

// Conn serves one connection of a machine's program. Its fields are set before Serve and not changed.
type Conn struct {
	// Policy is read at each request, so that a policy that changes applies to open connections.
	Policy func() Policy
	// Upstream is read at each request; nil (or a nil result) means no agent: nothing is listed and nothing is signed.
	Upstream func() Upstream
	Confirm  Confirmer
	Audit    func(Event)
	Program  *provapi.SSHAgentProgram
	// IdleTimeout ends a connection that sends nothing for this long (default 10 minutes); UpstreamTimeout bounds one exchange with
	// the real agent (default 30 seconds).
	IdleTimeout     time.Duration
	UpstreamTimeout time.Duration

	mu       sync.Mutex
	up       io.ReadWriteCloser
	binds    []bind
	comments map[string]provapi.SSHAgentKey
	warned   map[byte]bool
}

type deadliner interface{ SetReadDeadline(time.Time) error }

// Serve answers the requests of one connection until it ends. The error says why; io.EOF is a normal end.
func (c *Conn) Serve(ctx context.Context, rw io.ReadWriter) error {
	defer c.closeUpstream()
	idle := c.IdleTimeout
	if idle == 0 {
		idle = 10 * time.Minute
	}
	c.comments = map[string]provapi.SSHAgentKey{}
	for {
		if d, ok := rw.(deadliner); ok {
			_ = d.SetReadDeadline(time.Now().Add(idle))
		}
		body, err := ReadMessage(rw, MaxRequest)
		if err != nil {
			return err
		}
		if d, ok := rw.(deadliner); ok {
			_ = d.SetReadDeadline(time.Time{})
		}
		if err := WriteMessage(rw, c.handle(ctx, body)); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

func (c *Conn) audit(e Event) {
	if c.Audit != nil {
		c.Audit(e)
	}
}

func (c *Conn) handle(ctx context.Context, body []byte) []byte {
	switch body[0] {
	case msgRequestIdentities:
		if len(body) != 1 {
			return failureBody
		}
		return c.identities(ctx, body)
	case msgSignRequest:
		return c.sign(ctx, body)
	case msgExtension:
		return c.extension(ctx, body)
	}
	c.refuseOnce(body[0])
	return failureBody
}

// refuseOnce audits a request type that is never served, once per connection and type.
func (c *Conn) refuseOnce(t byte) {
	if c.warned == nil {
		c.warned = map[byte]bool{}
	}
	if c.warned[t] {
		return
	}
	c.warned[t] = true
	c.audit(Event{Kind: "refuse", Outcome: "refused", Reason: fmt.Sprintf("request type %d is never served (add, remove, lock, unlock and the rest are the person's, not the machine's)", t)})
}

func (c *Conn) upstream() Upstream {
	if c.Upstream == nil {
		return nil
	}
	return c.Upstream()
}

func (c *Conn) closeUpstream() {
	c.mu.Lock()
	up := c.up
	c.up = nil
	c.mu.Unlock()
	if up != nil {
		_ = up.Close()
	}
}

// exchange sends one request to the real agent and returns its answer (the type byte first).
func (c *Conn) exchange(ctx context.Context, body []byte) ([]byte, error) {
	u := c.upstream()
	if u == nil {
		return nil, errors.New("no agent to ask")
	}
	timeout := c.UpstreamTimeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	c.mu.Lock()
	up := c.up
	c.mu.Unlock()
	if up == nil {
		octx, cancel := context.WithTimeout(ctx, timeout)
		var err error
		up, err = u.Open(octx)
		cancel()
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.up = up
		c.mu.Unlock()
	}
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		if err := WriteMessage(up, body); err != nil {
			ch <- result{err: err}
			return
		}
		b, err := ReadMessage(up, MaxAnswer)
		ch <- result{b, err}
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r := <-ch:
		if r.err != nil {
			c.closeUpstream()
		}
		return r.b, r.err
	case <-t.C:
		c.closeUpstream()
		return nil, errors.New("the agent did not answer in time")
	case <-ctx.Done():
		c.closeUpstream()
		return nil, ctx.Err()
	}
}

func (c *Conn) identities(ctx context.Context, body []byte) []byte {
	pol := c.Policy()
	ans, err := c.exchange(ctx, body)
	if err != nil || len(ans) == 0 || ans[0] != msgIdentitiesAnswer {
		c.audit(Event{Kind: "list", Outcome: "refused", Reason: "the agent gave no list" + why(err)})
		return BuildIdentitiesAnswer(nil)
	}
	ids, err := ParseIdentitiesAnswer(ans)
	if err != nil {
		c.audit(Event{Kind: "list", Outcome: "refused", Reason: "the agent's list can't be read"})
		return BuildIdentitiesAnswer(nil)
	}
	var out []Identity
	for _, id := range ids {
		pk, err := ssh.ParsePublicKey(id.Blob)
		if err != nil {
			continue
		}
		fp := Fingerprint(id.Blob)
		c.comments[fp] = provapi.SSHAgentKey{Fingerprint: fp, Type: pk.Type(), Comment: cleanText(id.Comment, 128)}
		if !pol.KeyAllowed(fp) {
			continue
		}
		out = append(out, Identity{Blob: id.Blob}) // the comment is the person's, not the machine's
		if len(out) >= MaxIdentities {
			break
		}
	}
	c.audit(Event{Kind: "list", Outcome: "allowed", Reason: fmt.Sprintf("%d keys", len(out))})
	return BuildIdentitiesAnswer(out)
}

func (c *Conn) refuseSign(key string, p Purpose, names []string, reason string) []byte {
	c.audit(Event{Kind: "refuse", Outcome: "refused", Reason: reason, Key: key, Purpose: p, HostNames: names})
	return failureBody
}

func (c *Conn) sign(ctx context.Context, body []byte) []byte {
	req, err := ParseSignRequest(body)
	if err != nil {
		return c.refuseSign("", Purpose{}, nil, "a sign request that can't be read")
	}
	pk, err := ssh.ParsePublicKey(req.Blob)
	if err != nil {
		return c.refuseSign("", Purpose{}, nil, "a sign request for a key that can't be read")
	}
	fp := Fingerprint(req.Blob)
	pol := c.Policy()
	if !pol.KeyAllowed(fp) {
		return c.refuseSign(fp, Purpose{}, nil, "the key is not one the policy lets this machine use")
	}
	if req.Flags&^(flagRSASHA256|flagRSASHA512) != 0 || req.Flags == flagRSASHA256|flagRSASHA512 {
		return c.refuseSign(fp, Purpose{}, nil, fmt.Sprintf("signature flags %d are not served", req.Flags))
	}
	c.mu.Lock()
	binds := append([]bind(nil), c.binds...)
	c.mu.Unlock()
	pu := classify(req.Data, req.Blob, binds)
	var names []string
	if pu.Kind == PurposeUserauth {
		names, _ = pol.HostNames(pu.HostFP)
	}
	if pol.HostsSet {
		switch {
		case len(binds) == 0:
			return c.refuseSign(fp, pu, names, "signing is limited to named hosts and this client sent no session-bind (OpenSSH 8.9 or newer does)")
		case pu.Kind != PurposeUserauth:
			return c.refuseSign(fp, pu, names, "signing is limited to named hosts and this is not a login to a host the connection was bound to")
		case len(names) == 0:
			return c.refuseSign(fp, pu, names, "the host key is none of the policy's hosts")
		}
	}
	if c.upstream() == nil {
		return c.refuseSign(fp, pu, names, "no agent is available to this session")
	}
	if pol.Confirm != provapi.SSHAgentConfirmNever && c.Confirm != nil {
		key := c.comments[fp]
		if key.Fingerprint == "" {
			key = provapi.SSHAgentKey{Fingerprint: fp, Type: pk.Type()}
		}
		c.audit(Event{Kind: "ask", Key: fp, Purpose: pu, HostNames: names})
		if err := c.Confirm.Confirm(ctx, Question{Key: key, Purpose: pu, HostNames: names, Program: c.Program}); err != nil {
			out := "refused"
			switch {
			case errors.Is(err, ErrDenied):
				out = "denied"
			case errors.Is(err, ErrExpired):
				out = "expired"
			}
			c.audit(Event{Kind: "refuse", Outcome: out, Reason: err.Error(), Key: fp, Purpose: pu, HostNames: names})
			return failureBody
		}
	}
	ans, err := c.exchange(ctx, body)
	if err != nil || len(ans) == 0 || ans[0] != msgSignResponse {
		return c.refuseSign(fp, pu, names, "the agent did not sign"+why(err))
	}
	c.audit(Event{Kind: "sign", Outcome: "allowed", Key: fp, Purpose: pu, HostNames: names})
	return ans
}

func (c *Conn) extension(ctx context.Context, body []byte) []byte {
	name, rest, err := ParseExtension(body)
	if err != nil {
		return failureBody
	}
	switch name {
	case ExtQuery:
		if len(rest) != 0 {
			return failureBody
		}
		return (&wr{}).byte(msgSuccess).str([]byte(ExtQuery)).str([]byte(ExtSessionBind)).bytes()
	case ExtSessionBind:
		sb, err := ParseSessionBind(rest)
		if err != nil {
			return failureBody
		}
		pk, err := sb.Verify()
		if err != nil {
			c.audit(Event{Kind: "bind", Outcome: "refused", Reason: err.Error()})
			return failureBody
		}
		c.mu.Lock()
		if len(c.binds) >= MaxBinds {
			c.mu.Unlock()
			c.audit(Event{Kind: "bind", Outcome: "refused", Reason: "too many binds on one connection"})
			return failureBody
		}
		c.binds = append(c.binds, bind{hostBlob: pk.Marshal(), hostFP: Fingerprint(pk.Marshal()), hostType: pk.Type(), sessionID: sb.SessionID, forwarding: sb.Forwarding})
		c.mu.Unlock()
		// The real agent hears of it as well, so that what it knows about destinations works; its answer changes nothing here.
		if c.upstream() != nil {
			_, _ = c.exchange(ctx, body)
		}
		c.audit(Event{Kind: "bind", Outcome: "allowed", Key: Fingerprint(pk.Marshal())})
		return []byte{msgSuccess}
	}
	c.refuseOnce(msgExtension)
	return failureBody
}

// cleanText keeps printable text of at most n runes: guest and agent words are shown to people.
// why is ": " and the reason of a failed upstream (a relay program's own message, say), or nothing. The text comes from the host's
// own agent or relay, never from the machine, and is cut and cleaned all the same.
func why(err error) string {
	if err == nil {
		return ""
	}
	return ": " + cleanText(err.Error(), 300)
}

func cleanText(s string, n int) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			r = ' '
		}
		out = append(out, r)
		if len(out) >= n {
			break
		}
	}
	return string(out)
}
