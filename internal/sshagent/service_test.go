package sshagent

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	osuser "os/user"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/egress/fakeguest"
	"github.com/moriyoshi/wei/internal/service"
)

// guestHost is a machine for the service: the real guest agent's code, in this process (the same fake that the end-to-end target uses).
type guestHost struct {
	g *fakeguest.Guest
}

func (h guestHost) Attach(ctx context.Context, env, machine string) (*mux.Session, error) {
	return h.g.AttachSSHAgent(ctx, mux.Config{})
}

func (h guestHost) OpenSession(ctx context.Context, env, machine, id, user string) (string, error) {
	s, err := h.g.PutSSHAgentSession(ctx, id, user)
	if err != nil {
		return "", err
	}
	return s.Path, nil
}

func (h guestHost) CloseSession(ctx context.Context, env, machine, id string) error {
	return h.g.DeleteSSHAgentSession(ctx, id)
}

type rig struct {
	t     *testing.T
	svc   *Service
	guest *fakeguest.Guest
	agent *testAgent
	user  string
}

func newRig(t *testing.T, cfg Config) *rig {
	t.Helper()
	g, err := fakeguest.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	a := newTestAgent(t, 2)
	cfg.Enabled = true
	if cfg.ConfirmSeconds == 0 {
		cfg.ConfirmSeconds = 5
	}
	svc, err := New(Options{Dir: t.TempDir(), Config: cfg, Host: guestHost{g}, Global: a})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	return &rig{t: t, svc: svc, guest: g, agent: a, user: currentUser(t)}
}

func (r *rig) policy(p provapi.SSHAgentPolicy) {
	r.t.Helper()
	p.Enabled = true
	if errs := r.svc.SyncPolicies("e", map[string]provapi.SSHAgentPolicy{"m": p}); len(errs) > 0 {
		r.t.Fatal(errs)
	}
}

func (r *rig) begin(ctx context.Context) *Session {
	r.t.Helper()
	s, err := r.svc.Begin(ctx, "e", "m", r.user, "")
	if err != nil || s == nil {
		r.t.Fatalf("Begin = %v, %v", s, err)
	}
	return s
}

func dialAgent(t *testing.T, path string) agent.ExtendedAgent {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return agent.NewClient(c)
}

func waitPending(t *testing.T, svc *Service) provapi.SSHAgentAsked {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, p := range svc.Pending("e") {
			if p.State == "waiting" {
				return p
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no request waits")
	return provapi.SSHAgentAsked{}
}

func TestSessionSocketServesTheAgentThroughThePolicy(t *testing.T) {
	r := newRig(t, Config{})
	r.policy(provapi.SSHAgentPolicy{}) // confirm each, every key
	s := r.begin(t.Context())
	path := s.Env["SSH_AUTH_SOCK"]
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket %s: %v %v", path, fi, err)
	}
	ag := dialAgent(t, path)
	keys, err := ag.List()
	if err != nil || len(keys) != 2 {
		t.Fatalf("List = %v, %v", keys, err)
	}
	for _, k := range keys {
		if k.Comment != "" {
			t.Errorf("a comment reached the machine: %q", k.Comment)
		}
	}
	data := make([]byte, 40)
	_, _ = rand.Read(data)
	pk, _ := ssh.ParsePublicKey(keys[0].Blob)

	// Signing waits for a person; allowing signs.
	type res struct {
		sig *ssh.Signature
		err error
	}
	done := make(chan res, 1)
	go func() { sig, err := ag.Sign(pk, data); done <- res{sig, err} }()
	p := waitPending(t, r.svc)
	if p.Purpose.Kind != "other" || p.Key.Comment == "" {
		t.Errorf("the question is %+v: it should say what it is for and show the person the key's comment", p)
	}
	if _, err := r.svc.Decide("e", p.ID, provapi.SSHAgentDecision{Decision: "allow", Scope: "once"}, "test"); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || pk.Verify(data, got.sig) != nil {
		t.Fatalf("Sign = %v, %v", got.sig, got.err)
	}

	// A second request asks again.
	go func() { sig, err := ag.Sign(pk, data); done <- res{sig, err} }()
	p = waitPending(t, r.svc)
	if _, err := r.svc.Decide("e", p.ID, provapi.SSHAgentDecision{Decision: "deny"}, "test"); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err == nil {
		t.Errorf("a denied signature was made")
	}
	if _, err := r.svc.Decide("e", p.ID, provapi.SSHAgentDecision{Decision: "allow", Scope: "once"}, "test"); !errors.Is(err, ErrAlreadyDecided) {
		t.Errorf("deciding the other way after a decision = %v, want ErrAlreadyDecided", err)
	}

	// The socket goes with the session.
	s.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the socket outlived its session")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPersonPolicyWinsAndNeverMeansNoQuestions(t *testing.T) {
	r := newRig(t, Config{})
	r.policy(provapi.SSHAgentPolicy{})
	if _, err := r.svc.SetPerson("e", "m", provapi.SSHAgentPolicy{Enabled: true, Confirm: "never", Keys: []string{Fingerprint(r.agent.signers[1].PublicKey().Marshal())}}, "test"); err != nil {
		t.Fatal(err)
	}
	m := r.svc.Machine("e", "m")
	if m.Origin != "person" || m.Policy.Confirm != "never" {
		t.Fatalf("machine = %+v", m)
	}
	ag := dialAgent(t, r.begin(t.Context()).Env["SSH_AUTH_SOCK"])
	keys, err := ag.List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("only the chosen key should be listed: %v, %v", keys, err)
	}
	pk, _ := ssh.ParsePublicKey(keys[0].Blob)
	if sig, err := ag.Sign(pk, []byte("data")); err != nil || pk.Verify([]byte("data"), sig) != nil {
		t.Fatalf("Sign = %v, %v", sig, err)
	}
	if n := len(r.svc.Pending("e")); n != 0 {
		t.Errorf("%d questions with confirm never", n)
	}
	// The person's policy goes away; the Vagrantfile's confirm each is back.
	r.svc.ClearPerson("e", "m", "test")
	if got := r.svc.Machine("e", "m"); got.Origin != "vagrantfile" || got.Policy.Confirm != "each" {
		t.Errorf("after reset: %+v", got)
	}
	// And a person can turn it off whatever the Vagrantfile says.
	if _, err := r.svc.SetPerson("e", "m", provapi.SSHAgentPolicy{Enabled: false}, "test"); err != nil {
		t.Fatal(err)
	}
	if s, err := r.svc.Begin(t.Context(), "e", "m", r.user, ""); s != nil || err != nil {
		t.Errorf("Begin on a machine whose forwarding a person turned off = %v, %v", s, err)
	}
}

func TestMachineWithoutForwardingGetsNoSocket(t *testing.T) {
	r := newRig(t, Config{})
	if s, err := r.svc.Begin(t.Context(), "e", "m", r.user, ""); s != nil || err != nil {
		t.Errorf("Begin = %v, %v: an off machine has no socket", s, err)
	}
	if err := r.svc.CheckOffer("e", "m"); !errors.Is(err, ErrNotEnabled) {
		t.Errorf("CheckOffer = %v", err)
	}
}

func TestUnresolvedHostsFailClosed(t *testing.T) {
	r := newRig(t, Config{KnownHosts: []string{filepath.Join(t.TempDir(), "none")}})
	errs := r.svc.SyncPolicies("e", map[string]provapi.SSHAgentPolicy{"m": {Enabled: true, Hosts: []string{"github.com"}, Confirm: "never"}})
	if len(errs) == 0 {
		t.Fatal("a name that no known_hosts file resolves was accepted silently")
	}
	m := r.svc.Machine("e", "m")
	if len(m.Problems) == 0 {
		t.Errorf("the machine does not show the problem: %+v", m)
	}
	// Whatever the problem entry would have allowed is refused: with hosts set, a signature needs a bound host key.
	ag := dialAgent(t, r.begin(t.Context()).Env["SSH_AUTH_SOCK"])
	keys, _ := ag.List()
	if len(keys) > 0 {
		pk, _ := ssh.ParsePublicKey(keys[0].Blob)
		if _, err := ag.Sign(pk, []byte("not a login")); err == nil {
			t.Errorf("signed with an unresolved hosts entry")
		}
	}
}

// offerFrom makes the command line's side of a lease for the agent a, and returns the lease.
func offerFrom(t *testing.T, r *rig, a *testAgent) *Offer {
	t.Helper()
	c1, c2 := net.Pipe()
	go func() { _ = r.svc.ServeLease(t.Context(), "e", "m", c1) }()
	o, err := OfferAgent(t.Context(), c2, func(ctx context.Context) (io.ReadWriteCloser, error) { return a.Open(ctx) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { o.Close() })
	return o
}

func TestLeaseOffersTheCommandLinesAgent(t *testing.T) {
	r := newRig(t, Config{})
	r.policy(provapi.SSHAgentPolicy{Confirm: "never", Source: "cli"})
	own := newTestAgent(t, 1)
	// Without a lease, source cli has nothing to use: no socket is made.
	if s, err := r.svc.Begin(t.Context(), "e", "m", r.user, ""); s != nil || err != nil {
		t.Fatalf("Begin without a lease and source cli = %v, %v", s, err)
	}
	o := offerFrom(t, r, own)
	if got := r.svc.Leases("e", "m"); got != 1 {
		t.Fatalf("Leases = %d", got)
	}
	ag := dialAgent(t, r.begin(WithLease(t.Context(), o.ID)).Env["SSH_AUTH_SOCK"])
	keys, err := ag.List()
	if err != nil || len(keys) != 1 || Fingerprint(keys[0].Blob) != Fingerprint(own.signers[0].PublicKey().Marshal()) {
		t.Fatalf("keys = %v, %v: the lease's agent is the source, not the daemon's", keys, err)
	}
	// A lease made for another machine is not taken.
	if err := r.svc.ServeConnect(t.Context(), "e", "other", o.ID, nopCloser{}); !errors.Is(err, ErrNotEnabled) && !errors.Is(err, ErrNoLease) {
		t.Errorf("ServeConnect for another machine = %v", err)
	}
	// The relay, as the command line's ssh sees it: the same agent, through the same policy.
	relay, err := NewRelay(t.Context(), func(ctx context.Context) (io.ReadWriteCloser, error) {
		c1, c2 := net.Pipe()
		go func() { _ = r.svc.ServeConnect(ctx, "e", "m", o.ID, c1) }()
		return c2, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	if fi, err := os.Stat(filepath.Dir(relay.Path)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("the relay's folder: %v %v", fi, err)
	}
	keys, err = dialAgent(t, relay.Path).List()
	if err != nil || len(keys) != 1 {
		t.Fatalf("relay keys = %v, %v", keys, err)
	}
	// The offer ends: the lease is gone.
	_ = o.Close()
	deadline := time.Now().Add(5 * time.Second)
	for r.svc.Leases("e", "m") != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if r.svc.Leases("e", "m") != 0 {
		t.Error("the lease outlived its offer")
	}
}

type nopCloser struct{}

func (nopCloser) Read([]byte) (int, error)    { return 0, io.EOF }
func (nopCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopCloser) Close() error                { return nil }

func TestRefusedLeases(t *testing.T) {
	r := newRig(t, Config{RefuseLeases: true})
	r.policy(provapi.SSHAgentPolicy{})
	if err := r.svc.CheckOffer("e", "m"); err == nil {
		t.Error("leases were taken though the configuration refuses them")
	}
}

func TestForgetEndsSessions(t *testing.T) {
	r := newRig(t, Config{})
	r.policy(provapi.SSHAgentPolicy{Confirm: "never"})
	s := r.begin(t.Context())
	path := s.Env["SSH_AUTH_SOCK"]
	r.svc.Forget("e", "m")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the socket of a destroyed machine is still there")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if m := r.svc.Machine("e", "m"); m.Enabled {
		t.Errorf("a forgotten machine is still enabled")
	}
}

// The daemon's service contract (internal/service): a destroyed machine's state is gone. What a person set (their policy), what they
// were asked (a waiting question) and its sockets go; the Vagrantfile's own policy is the spec's and stays until the next `up`
// replaces it; another machine is not touched; and nothing of the person's policy comes back after a restart.
func TestAMachineGoneForgetsWhatAPersonSetAndWasAsked(t *testing.T) {
	dir := t.TempDir()
	g, err := fakeguest.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	a := newTestAgent(t, 2)
	svc, err := New(Options{Dir: dir, Config: Config{Enabled: true, ConfirmSeconds: 5}, Host: guestHost{g}, Global: a})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	var _ service.Service = svc
	r := &rig{t: t, svc: svc, guest: g, agent: a, user: currentUser(t)}
	r.policy(provapi.SSHAgentPolicy{}) // the Vagrantfile's, for the machine m
	if errs := svc.SyncPolicies("e", map[string]provapi.SSHAgentPolicy{"m": {Enabled: true}, "other": {Enabled: true}}); len(errs) > 0 {
		t.Fatal(errs)
	}
	if _, err := svc.SetPerson("e", "m", provapi.SSHAgentPolicy{Enabled: true, Confirm: "never", Keys: []string{Fingerprint(a.signers[1].PublicKey().Marshal())}}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetPerson("e", "other", provapi.SSHAgentPolicy{Enabled: true, Confirm: "never"}, "test"); err != nil {
		t.Fatal(err)
	}
	s := r.begin(t.Context())
	path := s.Env["SSH_AUTH_SOCK"]
	// A question waits for a person: the person's policy is lifted for it, so that the machine asks.
	if _, err := svc.SetPerson("e", "m", provapi.SSHAgentPolicy{Enabled: true, Confirm: "each"}, "test"); err != nil {
		t.Fatal(err)
	}
	ag := dialAgent(t, path)
	keys, err := ag.List()
	if err != nil || len(keys) == 0 {
		t.Fatalf("List = %v, %v", keys, err)
	}
	pk, _ := ssh.ParsePublicKey(keys[0].Blob)
	signed := make(chan error, 1)
	go func() { _, err := ag.Sign(pk, []byte("data")); signed <- err }()
	waitPending(t, svc)
	svc.MachineGone("e", "m")
	select {
	case <-signed:
	case <-time.After(5 * time.Second):
		t.Error("a request of a destroyed machine is still waiting")
	}

	if m := svc.Machine("e", "m"); m.Origin != "vagrantfile" || m.Policy.Confirm != "each" {
		t.Errorf("the person's policy outlived the machine: %+v", m)
	}
	if m := svc.Machine("e", "other"); m.Origin != "person" || m.Policy.Confirm != "never" {
		t.Errorf("another machine was touched: %+v", m)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the socket of a destroyed machine is still there")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := len(svc.Pending("e")); n != 0 {
		t.Errorf("%d questions of a destroyed machine are still listed", n)
	}
	var logged bool
	for _, e := range svc.Log("e").Entries {
		logged = logged || (e.Machine == "m" && e.Kind == "policy" && e.Outcome == "reset" && e.Reason == "the machine was destroyed")
	}
	if !logged {
		t.Errorf("the audit log does not say that the policy was dropped: %+v", svc.Log("e").Entries)
	}

	// After a restart: the person's policy is not in the state file for m, and still is for the other machine.
	svc.Close()
	again, err := New(Options{Dir: dir, Config: Config{Enabled: true, ConfirmSeconds: 5}})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if m := again.Machine("e", "m"); m.Origin == "person" {
		t.Errorf("after a restart the destroyed machine has a person's policy: %+v", m)
	}
	if m := again.Machine("e", "other"); m.Origin != "person" {
		t.Errorf("after a restart the other machine lost its policy: %+v", m)
	}

	// EnvironmentGone takes the rest, the Vagrantfile's policies with it.
	again.EnvironmentGone("e")
	if m := again.Machine("e", "other"); m.Enabled || m.Origin == "person" {
		t.Errorf("after EnvironmentGone: %+v", m)
	}
}

func TestPolicyIsKeptAcrossARestart(t *testing.T) {
	dir := t.TempDir()
	mk := func() *Service {
		svc, err := New(Options{Dir: dir, Config: Config{Enabled: true, ConfirmSeconds: 5}})
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	a := mk()
	if _, err := a.SetPerson("e", "m", provapi.SSHAgentPolicy{Enabled: true, Confirm: "never"}, "test"); err != nil {
		t.Fatal(err)
	}
	a.Close()
	st, err := os.Stat(filepath.Join(dir, "ssh-agent.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v %v", st, err)
	}
	b := mk()
	defer b.Close()
	if m := b.Machine("e", "m"); !m.Enabled || m.Policy.Confirm != "never" || m.Origin != "person" {
		t.Errorf("after a restart: %+v", m)
	}
}

func currentUser(t *testing.T) string {
	t.Helper()
	u, err := osuser.Current()
	if err != nil {
		t.Fatal(err)
	}
	return u.Username
}
