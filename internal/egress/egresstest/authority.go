package egresstest

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/egress"
)

// Authority is the certs plugin's authority in the process of a test: the same certauth code the plugin runs, over a folder of the test's,
// with the plugin's states (off, stopped, running) that a test sets. It keeps what the real one keeps (the authority, the issuance log, the
// trust) and behaves as it does when it is down: every call fails, and nothing is cached by it.
type Authority struct {
	t     testing.TB
	mu    sync.Mutex
	dir   string
	now   func() time.Time
	auth  *certauth.Authority
	trust *certauth.Trust
	state map[string]string // by environment; absent: running
	off   map[string]bool
	// Leaves counts the leaves asked for, by name.
	leaves map[string]int
}

// NewAuthority makes an authority whose plugin is turned on and running in every environment.
func NewAuthority(t testing.TB, now func() time.Time) *Authority {
	t.Helper()
	if now == nil {
		now = time.Now
	}
	a := &Authority{t: t, dir: t.TempDir(), now: now, state: map[string]string{}, off: map[string]bool{}, leaves: map[string]int{}}
	a.open()
	return a
}

func (a *Authority) open() {
	ca, err := certauth.Open(a.dir, a.now)
	if err != nil {
		a.t.Fatal(err)
	}
	tr, err := certauth.OpenTrust(a.dir, ca.Log(), a.now)
	if err != nil {
		a.t.Fatal(err)
	}
	a.auth, a.trust = ca, tr
}

// Disable turns the plugin off in an environment (Enable turns it on again).
func (a *Authority) Disable(env string) { a.mu.Lock(); a.off[env] = true; a.mu.Unlock() }

// Enable turns the plugin on in an environment, running.
func (a *Authority) Enable(env string) {
	a.mu.Lock()
	delete(a.off, env)
	delete(a.state, env)
	a.mu.Unlock()
}

// SetState sets the plugin's state in an environment (running, stopped, starting, error).
func (a *Authority) SetState(env, state string) { a.mu.Lock(); a.state[env] = state; a.mu.Unlock() }

// Restart is the plugin's container being made again: what is in its folder stays, nothing else does.
func (a *Authority) Restart() { a.mu.Lock(); a.open(); a.mu.Unlock() }

// Asked says how many leaves were asked for a name.
func (a *Authority) Asked(name string) int { a.mu.Lock(); defer a.mu.Unlock(); return a.leaves[name] }

// Log is the issuance log, as the plugin would answer for it.
func (a *Authority) Log(env string) []provapi.CertIssued {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []provapi.CertIssued
	for _, e := range a.auth.Log().Read(certauth.Filter{}) {
		out = append(out, certauth.IssuedOf(e))
	}
	return out
}

// Info is the authority of an environment (Present false: none yet).
func (a *Authority) Info(env string) provapi.CertAuthority {
	a.mu.Lock()
	defer a.mu.Unlock()
	i, err := a.auth.Info(env, false)
	if err != nil {
		a.t.Fatal(err)
	}
	return certauth.View(i)
}

func (a *Authority) Status(env string) egress.AuthorityStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.off[env] {
		return egress.AuthorityStatus{State: provapi.PluginOff}
	}
	st := a.state[env]
	if st == "" {
		st = provapi.PluginRunning
	}
	return egress.AuthorityStatus{Enabled: true, State: st}
}

// up returns the error a call gets when the plugin is not running.
func (a *Authority) up(env string) error {
	if a.off[env] {
		return egress.ErrAuthorityOff
	}
	if st := a.state[env]; st != "" && st != provapi.PluginRunning {
		return egress.ErrAuthorityDown
	}
	return nil
}

func wrap(err error) error {
	var ref *certauth.Refusal
	if errors.As(err, &ref) {
		return &egress.AuthorityError{Field: ref.Field, Why: ref.Why, Code: ref.Code}
	}
	return err
}

func (a *Authority) Ensure(_ context.Context, env string) (provapi.CertAuthority, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return provapi.CertAuthority{}, false, err
	}
	ch, err := a.auth.Ensure(env)
	if err != nil {
		return provapi.CertAuthority{}, false, wrap(err)
	}
	i, err := a.auth.Info(env, false)
	return certauth.View(i), ch.Any(), wrap(err)
}

func (a *Authority) Peek(_ context.Context, env string) (provapi.CertAuthority, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return provapi.CertAuthority{}, err
	}
	i, err := a.auth.Info(env, false)
	return certauth.View(i), wrap(err)
}

func (a *Authority) Leaf(_ context.Context, env, machine, name string, pub *ecdsa.PublicKey) (*certauth.Leaf, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	a.leaves[name]++
	l, err := a.auth.Leaf(env, certauth.LeafRequest{Name: name, PublicKey: base64.StdEncoding.EncodeToString(der), Machine: machine})
	return l, wrap(err)
}

func (a *Authority) Trust(_ context.Context, env string) (provapi.CertTrust, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return provapi.CertTrust{}, err
	}
	return a.trust.List(), nil
}

func (a *Authority) Rotate(_ context.Context, env, kind, by string) (provapi.CertAuthority, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return provapi.CertAuthority{}, err
	}
	if err := a.auth.Rotate(env, kind, by); err != nil {
		return provapi.CertAuthority{}, wrap(err)
	}
	i, err := a.auth.Info(env, false)
	return certauth.View(i), wrap(err)
}

func (a *Authority) AddAnchor(_ context.Context, env string, req provapi.CertAnchorRequest, by string) (provapi.CertAnchor, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return provapi.CertAnchor{}, err
	}
	an, err := a.trust.AddAnchor(req, by)
	return an, wrap(err)
}

// AddPin pins a key for names.
func (a *Authority) AddPin(_ context.Context, env string, req provapi.CertPinRequest, by string) (provapi.CertPin, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return provapi.CertPin{}, err
	}
	p, err := a.trust.AddPin(req, by)
	return p, wrap(err)
}

// Untrust removes an anchor or a pin.
func (a *Authority) Untrust(_ context.Context, env, id, by string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return false, err
	}
	ok, err := a.trust.Remove(id, by)
	return ok, wrap(err)
}

// Issued is the issuance log, as GET /v1/issued answers.
func (a *Authority) Issued(_ context.Context, env, kind, name string, since time.Time, limit int) (provapi.CertIssuedList, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return provapi.CertIssuedList{Entries: []provapi.CertIssued{}}, err
	}
	out := provapi.CertIssuedList{Entries: []provapi.CertIssued{}}
	for _, e := range a.auth.Log().Read(certauth.Filter{Kind: kind, Name: name, Since: since, Limit: limit}) {
		out.Entries = append(out.Entries, certauth.IssuedOf(e))
	}
	return out, nil
}

var _ egress.Authority = (*Authority)(nil)

// Grants returns the machines' grants.
func (a *Authority) Grants(_ context.Context, env string) ([]provapi.CertGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return nil, err
	}
	return a.auth.Grants(env), nil
}

// GrantsDeclined returns the grants and the declined requests, as the plugin answers for them.
func (a *Authority) GrantsDeclined(_ context.Context, env string) ([]provapi.CertGrant, map[string]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return nil, nil, err
	}
	return a.auth.Grants(env), a.auth.Declined(), nil
}

// SetGrant sets a machine's grant.
func (a *Authority) SetGrant(_ context.Context, env, machine string, names []string, source, by string) (provapi.CertGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return provapi.CertGrant{}, err
	}
	g, err := a.auth.SetGrant(env, certauth.GrantSet{Machine: machine, Names: names, Source: source, By: by})
	return g, wrap(err)
}

// RevokeGrant takes a machine's grant away (and revokes what it holds).
func (a *Authority) RevokeGrant(_ context.Context, env, machine, by string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return false, err
	}
	ok, err := a.auth.RevokeGrant(env, machine, by)
	return ok, wrap(err)
}

// DeclineGrant remembers that a person declined a Vagrantfile's request.
func (a *Authority) DeclineGrant(_ context.Context, env, machine, hash, by string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return err
	}
	return wrap(a.auth.Decline(machine, hash, by))
}

// Internal lists the internal certificates (a machine's, or all with "") and how many are live and revoked.
func (a *Authority) Internal(_ context.Context, env, machine string) ([]provapi.CertInternal, int, int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return nil, 0, 0, err
	}
	live, revoked := a.auth.InternalCount()
	return a.auth.InternalList(machine), live, revoked, nil
}

// Issue has a person's certificate made for a machine.
func (a *Authority) Issue(_ context.Context, env string, req provapi.CertIssueRequest, by string) (provapi.CertIssueResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return provapi.CertIssueResult{}, err
	}
	person := strings.TrimSuffix(strings.TrimPrefix(by, "person ("), ")")
	r, err := a.auth.IssueInternal(env, certauth.InternalRequest{Machine: string(req.Machine), CSR: req.CSR, Names: req.Names, ClientAuth: req.ClientAuth, LifetimeDays: req.LifetimeDays, By: provapi.CertByPerson, Person: person})
	if err != nil {
		return provapi.CertIssueResult{}, wrap(err)
	}
	return *r, nil
}

// IssueForAgent is what a machine's agent asks of the plugin, for a test that plays the plugin's machine endpoint.
func (a *Authority) IssueForAgent(env, machine, csr string) (*certauth.InternalResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	r, err := a.auth.IssueInternal(env, certauth.InternalRequest{Machine: machine, CSR: csr, By: provapi.CertByAgent})
	return r, wrap(err)
}

// RevokeCert revokes the certificate with the serial for a person.
func (a *Authority) RevokeCert(_ context.Context, env, serial, by string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return err
	}
	found, err := a.auth.RevokeSerial(env, serial, by)
	if err != nil {
		return wrap(err)
	}
	if !found {
		return &egress.AuthorityError{Field: "serial", Why: "the plugin has no record of a certificate with that serial", Code: provapi.CodeNoSuchCertificate}
	}
	return nil
}

// Policy returns the lifetime policy.
func (a *Authority) Policy(_ context.Context, env string) (provapi.CertPolicy, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return provapi.CertPolicy{}, err
	}
	return a.auth.Policy(), nil
}

// SetPolicy sets the lifetime policy.
func (a *Authority) SetPolicy(_ context.Context, env string, days int, by string) (provapi.CertPolicy, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.up(env); err != nil {
		return provapi.CertPolicy{}, err
	}
	p, err := a.auth.SetPolicy(days, by)
	return p, wrap(err)
}
