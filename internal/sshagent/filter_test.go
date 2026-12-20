package sshagent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	provapi "github.com/moriyoshi/wei/api"
)

// testAgent is a real agent (x/crypto's keyring) with generated keys, served over in-memory pipes.
type testAgent struct {
	kr      agent.Agent
	signers []ssh.Signer
	mu      sync.Mutex
	opened  int
	reqs    [][]byte // requests it saw (types only), for "never reached the agent" checks
}

func newTestAgent(t testing.TB, n int) *testAgent {
	t.Helper()
	a := &testAgent{kr: agent.NewKeyring()}
	for i := 0; i < n; i++ {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.kr.Add(agent.AddedKey{PrivateKey: priv, Comment: "secret-comment-" + string(rune('a'+i))}); err != nil {
			t.Fatal(err)
		}
		s, _ := ssh.NewSignerFromKey(priv)
		a.signers = append(a.signers, s)
	}
	return a
}

func (a *testAgent) Open(ctx context.Context) (io.ReadWriteCloser, error) {
	c1, c2 := net.Pipe()
	a.mu.Lock()
	a.opened++
	a.mu.Unlock()
	go func() {
		// A recording relay in front of the keyring.
		defer c2.Close()
		for {
			b, err := ReadMessage(c2, MaxRequest)
			if err != nil {
				return
			}
			a.mu.Lock()
			a.reqs = append(a.reqs, []byte{b[0]})
			a.mu.Unlock()
			var ans []byte
			switch b[0] {
			case msgRequestIdentities:
				ids, _ := a.kr.List()
				var out []Identity
				for _, k := range ids {
					out = append(out, Identity{Blob: k.Blob, Comment: k.Comment})
				}
				ans = BuildIdentitiesAnswer(out)
			case msgSignRequest:
				r, err := ParseSignRequest(b)
				if err != nil {
					ans = failureBody
					break
				}
				pk, _ := ssh.ParsePublicKey(r.Blob)
				sig, err := a.kr.(agent.ExtendedAgent).SignWithFlags(pk, r.Data, agent.SignatureFlags(r.Flags))
				if err != nil {
					ans = failureBody
					break
				}
				ans = (&wr{}).byte(msgSignResponse).str(ssh.Marshal(sig)).bytes()
			case msgExtension:
				ans = failureBody
			default:
				ans = failureBody
			}
			if WriteMessage(c2, ans) != nil {
				return
			}
		}
	}()
	return c1, nil
}

func (a *testAgent) seen(t byte) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, r := range a.reqs {
		if r[0] == t {
			n++
		}
	}
	return n
}

// confirmer answers with a fixed error and counts the questions.
type confirmer struct {
	mu  sync.Mutex
	err error
	qs  []Question
}

func (c *confirmer) Confirm(ctx context.Context, q Question) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.qs = append(c.qs, q)
	return c.err
}

type harness struct {
	t      *testing.T
	agent  *testAgent
	pol    *Policy
	conf   *confirmer
	events []Event
	mu     sync.Mutex
	client io.ReadWriter
	close  func()
}

func newHarness(t *testing.T, a *testAgent, pol Policy) *harness {
	t.Helper()
	h := &harness{t: t, agent: a, pol: &pol, conf: &confirmer{}}
	c1, c2 := net.Pipe()
	conn := &Conn{
		Policy:   func() Policy { return *h.pol },
		Upstream: func() Upstream { return a },
		Confirm:  h.conf,
		Audit:    func(e Event) { h.mu.Lock(); h.events = append(h.events, e); h.mu.Unlock() },
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = conn.Serve(context.Background(), c2); c2.Close() }()
	h.client = c1
	h.close = func() { c1.Close(); <-done }
	t.Cleanup(h.close)
	return h
}

func (h *harness) call(body []byte) []byte {
	h.t.Helper()
	_ = h.client.(net.Conn).SetDeadline(time.Now().Add(5 * time.Second))
	if err := WriteMessage(h.client, body); err != nil {
		h.t.Fatal(err)
	}
	ans, err := ReadMessage(h.client, MaxAnswer)
	if err != nil {
		h.t.Fatal(err)
	}
	return ans
}

func (h *harness) identities() []Identity {
	h.t.Helper()
	ans := h.call([]byte{msgRequestIdentities})
	ids, err := ParseIdentitiesAnswer(ans)
	if err != nil {
		h.t.Fatalf("answer %v: %v", ans, err)
	}
	return ids
}

func (h *harness) sign(blob, data []byte, flags uint32) (sig []byte, ok bool) {
	h.t.Helper()
	ans := h.call(BuildSignRequest(blob, data, flags))
	return ans, ans[0] == msgSignResponse
}

func policyOf(t *testing.T, p provapi.SSHAgentPolicy) Policy {
	t.Helper()
	pol, probs := ParsePolicy(Normalize(p), KnownHosts{})
	if len(probs) > 0 {
		t.Fatal(probs)
	}
	return pol
}

// userauthData is what an OpenSSH client asks its agent to sign.
func userauthData(sid []byte, user string, keyBlob []byte, hostBlob []byte) []byte {
	w := (&wr{}).str(sid).byte(userauthRequest).str([]byte(user)).str([]byte("ssh-connection"))
	if hostBlob != nil {
		w.str([]byte("publickey-hostbound-v00@openssh.com"))
	} else {
		w.str([]byte("publickey"))
	}
	w.byte(1).str([]byte("ssh-ed25519")).str(keyBlob)
	if hostBlob != nil {
		w.str(hostBlob)
	}
	return w.bytes()
}

// hostBind makes a session-bind of a fresh host key for a fresh session identifier.
func hostBind(t *testing.T, forwarding bool) (bindMsg, sid, hostBlob []byte) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	hs, _ := ssh.NewSignerFromKey(priv)
	sid = make([]byte, 32)
	_, _ = rand.Read(sid)
	sig, err := hs.Sign(rand.Reader, sid)
	if err != nil {
		t.Fatal(err)
	}
	spk, _ := ssh.NewPublicKey(pub)
	return BuildSessionBind(spk.Marshal(), sid, ssh.Marshal(sig), forwarding), sid, spk.Marshal()
}

func TestIdentitiesDropCommentsAndFilterKeys(t *testing.T) {
	a := newTestAgent(t, 3)
	h := newHarness(t, a, policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never"}))
	ids := h.identities()
	if len(ids) != 3 {
		t.Fatalf("want 3 keys, got %d", len(ids))
	}
	for _, id := range ids {
		if id.Comment != "" {
			t.Errorf("a comment reached the machine: %q", id.Comment)
		}
	}
	// Only the second key.
	fp := Fingerprint(a.signers[1].PublicKey().Marshal())
	h.pol = ptr(policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Keys: []string{fp}, Confirm: "never"}))
	ids = h.identities()
	if len(ids) != 1 || Fingerprint(ids[0].Blob) != fp {
		t.Fatalf("want only %s, got %d keys", fp, len(ids))
	}
	// A sign request for a key outside `keys` is refused, and the agent never sees it.
	before := a.seen(msgSignRequest)
	if _, ok := h.sign(a.signers[0].PublicKey().Marshal(), []byte("x"), 0); ok {
		t.Fatal("signed with a key outside the policy")
	}
	if a.seen(msgSignRequest) != before {
		t.Fatal("the request reached the agent")
	}
	if _, ok := h.sign(a.signers[1].PublicKey().Marshal(), []byte("x"), 0); !ok {
		t.Fatal("refused a key the policy allows")
	}
}

func ptr[T any](v T) *T { return &v }

func TestOnlyReadsAndSignsAreServed(t *testing.T) {
	a := newTestAgent(t, 1)
	h := newHarness(t, a, policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never"}))
	for _, typ := range []byte{17 /* add identity */, 18 /* remove */, 19 /* remove all */, 22 /* lock */, 23 /* unlock */, 20, 21, 25, 26, 0, 99, 255} {
		body := []byte{typ, 0, 0, 0, 0}
		if ans := h.call(body); len(ans) != 1 || ans[0] != msgFailure {
			t.Errorf("type %d answered %v, want failure", typ, ans)
		}
	}
	// Extensions: unknown ones fail, query lists ours.
	unknown := (&wr{}).byte(msgExtension).str([]byte("restrict-destination-v00@openssh.com")).bytes()
	if ans := h.call(unknown); ans[0] != msgFailure {
		t.Errorf("an unknown extension was answered %v", ans)
	}
	if ans := h.call((&wr{}).byte(msgExtension).str([]byte("query")).bytes()); ans[0] != msgSuccess {
		t.Errorf("query: %v", ans)
	}
	// Nothing of that reached the agent.
	for _, typ := range []byte{17, 18, 19, 22, 23, msgExtension} {
		if n := a.seen(typ); n != 0 && typ != msgExtension {
			t.Errorf("type %d reached the agent %d times", typ, n)
		}
	}
	if a.seen(msgExtension) != 0 {
		t.Errorf("an extension that is not session-bind reached the agent")
	}
	// Garbage in a request that is served.
	if ans := h.call([]byte{msgSignRequest, 1, 2, 3}); ans[0] != msgFailure {
		t.Errorf("a short sign request was answered %v", ans)
	}
	if ans := h.call([]byte{msgRequestIdentities, 9}); ans[0] != msgFailure {
		t.Errorf("identities with a body was answered %v", ans)
	}
}

func TestSignFlags(t *testing.T) {
	a := newTestAgent(t, 1)
	h := newHarness(t, a, policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never"}))
	blob := a.signers[0].PublicKey().Marshal()
	for _, f := range []uint32{1, 3, 6, 8, 1 << 31} {
		if _, ok := h.sign(blob, []byte("d"), f); ok {
			t.Errorf("flags %d were served", f)
		}
	}
}

func TestLongMessageEndsTheConnection(t *testing.T) {
	a := newTestAgent(t, 1)
	h := newHarness(t, a, policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never"}))
	c := h.client.(net.Conn)
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = c.Write([]byte{0, 1, 0, 1}) // 65537 bytes: one more than the cap
	if _, err := ReadMessage(c, 100); err == nil {
		t.Fatal("the connection answered a message that is too long")
	}
}

func TestConfirmEach(t *testing.T) {
	a := newTestAgent(t, 1)
	h := newHarness(t, a, policyOf(t, provapi.SSHAgentPolicy{Enabled: true}))
	blob := a.signers[0].PublicKey().Marshal()
	h.conf.err = ErrDenied
	if _, ok := h.sign(blob, []byte("m"), 0); ok {
		t.Fatal("signed after a denial")
	}
	if a.seen(msgSignRequest) != 0 {
		t.Fatal("the request reached the agent after a denial")
	}
	h.conf.err = ErrExpired
	if _, ok := h.sign(blob, []byte("m"), 0); ok {
		t.Fatal("signed after an expiry")
	}
	h.conf.err = nil
	if _, ok := h.sign(blob, []byte("m"), 0); !ok {
		t.Fatal("refused after an allow")
	}
	if len(h.conf.qs) != 3 {
		t.Fatalf("%d questions, want 3", len(h.conf.qs))
	}
	q := h.conf.qs[0]
	if q.Key.Fingerprint != Fingerprint(blob) || q.Purpose.Kind != PurposeOther {
		t.Errorf("the question: %+v", q)
	}
	// With confirm never nobody is asked.
	h.pol = ptr(policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never"}))
	n := len(h.conf.qs)
	if _, ok := h.sign(blob, []byte("m"), 0); !ok || len(h.conf.qs) != n {
		t.Fatal("confirm: never asked, or refused")
	}
}

func TestSSHSIGPurpose(t *testing.T) {
	a := newTestAgent(t, 1)
	h := newHarness(t, a, policyOf(t, provapi.SSHAgentPolicy{Enabled: true}))
	data := append([]byte("SSHSIG"), (&wr{}).str([]byte("git")).str(nil).str([]byte("sha512")).str(make([]byte, 64)).bytes()...)
	if _, ok := h.sign(a.signers[0].PublicKey().Marshal(), data, 0); !ok {
		t.Fatal("refused")
	}
	if p := h.conf.qs[0].Purpose; p.Kind != PurposeSSHSIG || p.Namespace != "git" {
		t.Errorf("purpose %+v", p)
	}
}

func TestHostsNeedASessionBind(t *testing.T) {
	a := newTestAgent(t, 1)
	blob := a.signers[0].PublicKey().Marshal()
	bindMsg, sid, hostBlob := hostBind(t, false)
	hostFP := Fingerprint(hostBlob)
	pol := policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never", Hosts: []string{"github.example " + hostFP}})
	h := newHarness(t, a, pol)

	data := userauthData(sid, "git", blob, nil)
	// No bind yet: refused.
	if _, ok := h.sign(blob, data, 0); ok {
		t.Fatal("signed for named hosts with no session-bind")
	}
	// A bind with a bad signature: refused, and nothing is bound.
	bad := append([]byte(nil), bindMsg...)
	bad[len(bad)-5] ^= 0xff
	if ans := h.call(bad); ans[0] != msgFailure {
		t.Fatalf("a bad bind was accepted: %v", ans)
	}
	if _, ok := h.sign(blob, data, 0); ok {
		t.Fatal("signed after a bad bind")
	}
	// The good bind.
	if ans := h.call(bindMsg); ans[0] != msgSuccess {
		t.Fatalf("bind: %v", ans)
	}
	if _, ok := h.sign(blob, data, 0); !ok {
		t.Fatal("refused a login to a named host")
	}
	// Host-bound form that names the same host key.
	if _, ok := h.sign(blob, userauthData(sid, "git", blob, hostBlob), 0); !ok {
		t.Fatal("refused the host-bound form")
	}
	// ... and one that names another host key.
	_, _, other := hostBind(t, false)
	if _, ok := h.sign(blob, userauthData(sid, "git", blob, other), 0); ok {
		t.Fatal("signed a host-bound request that names another host key")
	}
	// Another session identifier: not the one that was bound.
	if _, ok := h.sign(blob, userauthData(append([]byte{1}, sid...), "git", blob, nil), 0); ok {
		t.Fatal("signed data of a session that was never bound")
	}
	// Another key than the one in the data.
	other2 := newTestAgent(t, 1)
	_ = other2
	if _, ok := h.sign(blob, userauthData(sid, "git", []byte("not the key"), nil), 0); ok {
		t.Fatal("signed data that names another key")
	}
	// A message is not a login.
	msg := append([]byte("SSHSIG"), (&wr{}).str([]byte("git")).bytes()...)
	if _, ok := h.sign(blob, msg, 0); ok {
		t.Fatal("an SSHSIG was signed under a hosts restriction")
	}
	// The bind went to the agent as well.
	if a.seen(msgExtension) != 1 {
		t.Errorf("the agent heard %d binds, want 1", a.seen(msgExtension))
	}
}

func TestHostsRefuseAnotherHost(t *testing.T) {
	a := newTestAgent(t, 1)
	blob := a.signers[0].PublicKey().Marshal()
	_, _, named := hostBind(t, false)
	bindMsg, sid, _ := hostBind(t, false) // a host that is not named
	h := newHarness(t, a, policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never", Hosts: []string{"github.example " + Fingerprint(named)}}))
	if ans := h.call(bindMsg); ans[0] != msgSuccess {
		t.Fatalf("bind: %v", ans)
	}
	if _, ok := h.sign(blob, userauthData(sid, "git", blob, nil), 0); ok {
		t.Fatal("signed for a host that is not named")
	}
}

func TestForwardingBindIsNotTheHost(t *testing.T) {
	a := newTestAgent(t, 1)
	blob := a.signers[0].PublicKey().Marshal()
	hop, hopSid, hopBlob := hostBind(t, true)
	h := newHarness(t, a, policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never", Hosts: []string{"machine " + Fingerprint(hopBlob)}}))
	if ans := h.call(hop); ans[0] != msgSuccess {
		t.Fatalf("bind: %v", ans)
	}
	// Only a forwarding bind (person to machine): the connection has no host.
	if _, ok := h.sign(blob, userauthData(hopSid, "u", blob, nil), 0); ok {
		t.Fatal("a forwarding bind was taken for the destination host")
	}
	// Then the machine's own client binds github.
	gh, ghSid, ghBlob := hostBind(t, false)
	h.pol = ptr(policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never", Hosts: []string{"github.example " + Fingerprint(ghBlob)}}))
	if ans := h.call(gh); ans[0] != msgSuccess {
		t.Fatalf("bind: %v", ans)
	}
	if _, ok := h.sign(blob, userauthData(ghSid, "git", blob, nil), 0); !ok {
		t.Fatal("refused the login after the machine's own bind")
	}
}

func TestBindsAreCapped(t *testing.T) {
	a := newTestAgent(t, 1)
	h := newHarness(t, a, policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never"}))
	for i := 0; i < MaxBinds+3; i++ {
		b, _, _ := hostBind(t, false)
		ans := h.call(b)
		if i < MaxBinds && ans[0] != msgSuccess {
			t.Fatalf("bind %d: %v", i, ans)
		}
		if i >= MaxBinds && ans[0] != msgFailure {
			t.Fatalf("bind %d past the cap was accepted", i)
		}
	}
}

func TestNoAgentNoKeys(t *testing.T) {
	pol := policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never"})
	c1, c2 := net.Pipe()
	conn := &Conn{Policy: func() Policy { return pol }, Upstream: func() Upstream { return nil }}
	go func() { _ = conn.Serve(context.Background(), c2); c2.Close() }()
	defer c1.Close()
	_ = c1.SetDeadline(time.Now().Add(3 * time.Second))
	_ = WriteMessage(c1, []byte{msgRequestIdentities})
	ans, err := ReadMessage(c1, MaxAnswer)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := ParseIdentitiesAnswer(ans)
	if err != nil || len(ids) != 0 {
		t.Fatalf("%v %v", ids, err)
	}
	a := newTestAgent(t, 1)
	_ = WriteMessage(c1, BuildSignRequest(a.signers[0].PublicKey().Marshal(), []byte("x"), 0))
	ans, _ = ReadMessage(c1, MaxAnswer)
	if ans[0] != msgFailure {
		t.Fatal("signed with no agent")
	}
}

func TestUpstreamFailureAndHang(t *testing.T) {
	pol := policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never"})
	hang := upstreamFunc(func(ctx context.Context) (io.ReadWriteCloser, error) {
		c1, c2 := net.Pipe()
		_ = c2 // never answers
		return c1, nil
	})
	c1, c2 := net.Pipe()
	conn := &Conn{Policy: func() Policy { return pol }, Upstream: func() Upstream { return hang }, UpstreamTimeout: 200 * time.Millisecond}
	go func() { _ = conn.Serve(context.Background(), c2); c2.Close() }()
	defer c1.Close()
	_ = c1.SetDeadline(time.Now().Add(5 * time.Second))
	_ = WriteMessage(c1, []byte{msgRequestIdentities})
	ans, err := ReadMessage(c1, MaxAnswer)
	if err != nil {
		t.Fatal(err)
	}
	if ids, _ := ParseIdentitiesAnswer(ans); len(ids) != 0 {
		t.Fatal("keys from a hung agent")
	}
	failing := upstreamFunc(func(ctx context.Context) (io.ReadWriteCloser, error) { return nil, errors.New("down") })
	conn.Upstream = func() Upstream { return failing }
	_ = WriteMessage(c1, []byte{msgRequestIdentities})
	if _, err := ReadMessage(c1, MaxAnswer); err != nil {
		t.Fatal(err)
	}
}

type upstreamFunc func(ctx context.Context) (io.ReadWriteCloser, error)

func (f upstreamFunc) Open(ctx context.Context) (io.ReadWriteCloser, error) { return f(ctx) }
