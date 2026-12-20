package gossip

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestDueAtTwoThirdsOfTheLife(t *testing.T) {
	nb := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := DueAt(nb, nb.Add(9*time.Hour)); !got.Equal(nb.Add(6 * time.Hour)) {
		t.Fatalf("%v", got)
	}
}

func TestLeafLifecycle(t *testing.T) {
	ca := newTestCA(t)
	ca.life, ca.back = 90*time.Hour, 0
	ck := &clock{t: time.Now()}
	ca.clock = ck.now
	dir := t.TempDir()
	l := NewLeaf(dir, "gossip.e.wei.internal", ca.issue, ck.now)
	if l.Info().State != api.GossipLeafPending || !l.Due() {
		t.Fatalf("before the first: %+v", l.Info())
	}
	if _, err := l.GetCertificate(nil); err == nil {
		t.Fatal("a certificate with none issued")
	}
	if err := l.Ensure(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if st := l.Info(); st.State != api.GossipLeafOK || st.NotAfter == nil || st.Serial == "" || st.Name != "gossip.e.wei.internal" {
		t.Fatalf("%+v", st)
	}
	if l.Root() != ca.rootPEM {
		t.Fatal("no root")
	}
	if fi, err := os.Stat(filepath.Join(dir, "tls", "leaf.pem")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the key's file: %v %v", fi, err)
	}
	// Not due before two thirds of 90 h, due after.
	ck.add(59 * time.Hour)
	if l.Due() {
		t.Fatal("due too early")
	}
	if err := l.Ensure(context.Background(), false); err != nil || ca.issued != 1 {
		t.Fatalf("issued %d: %v", ca.issued, err)
	}
	ck.add(2 * time.Hour)
	if !l.Due() {
		t.Fatal("not due at two thirds")
	}
	first := l.Info().Serial
	// The manager is down: the old certificate is kept and served, the failure is said, and the state is ok until renewal is a sixth of the life late.
	ca.fail = errors.New("the certificate manager is off")
	if err := l.Ensure(context.Background(), false); err == nil {
		t.Fatal("an issuance failed and said nothing")
	}
	if st := l.Info(); st.Serial != first || st.Error == "" || st.State != api.GossipLeafOK {
		t.Fatalf("after a failure: %+v", st)
	}
	if c, err := l.GetCertificate(nil); err != nil || c == nil {
		t.Fatalf("the old certificate is not served: %v", err)
	}
	ck.add(16 * time.Hour) // 77 h of 90: past 60 + 15
	if st := l.Info(); st.State != api.GossipLeafExpiring {
		t.Fatalf("%+v", st)
	}
	ck.add(14 * time.Hour)
	if st := l.Info(); st.State != api.GossipLeafExpired {
		t.Fatalf("%+v", st)
	}
	// It comes back: a new certificate, a new key, the error gone.
	ca.fail = nil
	if err := l.Ensure(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	st := l.Info()
	if st.Serial == first || st.Error != "" || st.State != api.GossipLeafOK {
		t.Fatalf("%+v", st)
	}
	// A restart reads what was kept.
	l2 := NewLeaf(dir, "gossip.e.wei.internal", ca.issue, ck.now)
	l2.Load()
	if l2.Info().Serial != st.Serial || l2.Root() != ca.rootPEM {
		t.Fatalf("after a restart: %+v", l2.Info())
	}
	// Another name's file is not taken.
	l3 := NewLeaf(dir, "gossip.other.wei.internal", ca.issue, ck.now)
	l3.Load()
	if l3.Info().State != api.GossipLeafPending {
		t.Fatalf("another name's certificate was loaded: %+v", l3.Info())
	}
}

// A certificate for another name than the one that was asked is not kept; one without the root is not either.
func TestLeafRefusesWhatIsNotForTheName(t *testing.T) {
	ca := newTestCA(t)
	l := NewLeaf(t.TempDir(), "gossip.e.wei.internal", ca.issue, nil)
	ca.names = []string{"gossip.other.wei.internal"}
	if err := l.Ensure(context.Background(), true); err == nil || !strings.Contains(err.Error(), "not for") {
		t.Fatalf("%v", err)
	}
	if l.Info().State != api.GossipLeafPending {
		t.Fatal("a certificate for another name is served")
	}
	ca.names = nil
	noRoot := func(ctx context.Context, csr string) (api.CertIssueResult, error) {
		res, err := ca.issue(ctx, csr)
		res.Root = ""
		return res, err
	}
	l2 := NewLeaf(t.TempDir(), "gossip.e.wei.internal", noRoot, nil)
	if err := l2.Ensure(context.Background(), true); err == nil {
		t.Fatal("a certificate without the root was kept")
	}
}

// Run keeps asking while there is none, and renews on its own once it is due.
func TestLeafRunRenewsOnItsOwn(t *testing.T) {
	ca := newTestCA(t)
	ca.life, ca.back = 3*time.Second, 0
	l := NewLeaf(t.TempDir(), "gossip.e.wei.internal", ca.issue, nil)
	l.Tick, l.RetryFirst, l.Retry = 50*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond
	ca.fail = errors.New("not yet")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go l.Run(ctx)
	time.Sleep(200 * time.Millisecond)
	if l.Info().State != api.GossipLeafPending || l.Info().Error == "" {
		t.Fatalf("%+v", l.Info())
	}
	ca.mu.Lock()
	ca.fail = nil
	ca.mu.Unlock()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ca.mu.Lock()
		n := ca.issued
		ca.mu.Unlock()
		if n >= 2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("issued %d times", n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A renewal that was asked for (the environment's CA was replaced) that fails is not forgotten: the certificate stays due, however young, and the manager
// keeps trying on its own until the certificate manager answers; the old certificate is served meanwhile.
func TestAForcedRenewalThatFailsIsTriedAgainUntilItWorks(t *testing.T) {
	ca := newTestCA(t)
	ca.life, ca.back = 90*time.Hour, 0
	l := NewLeaf(t.TempDir(), "gossip.e.wei.internal", ca.issue, nil)
	if err := l.Ensure(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	first := l.Info().Serial
	if l.Due() {
		t.Fatal("a new certificate is due")
	}
	ca.mu.Lock()
	ca.fail = errors.New("the certificate manager is starting")
	ca.mu.Unlock()
	if err := l.Ensure(context.Background(), true); err == nil {
		t.Fatal("a forced renewal that failed said nothing")
	}
	if !l.Due() {
		t.Fatal("the certificate is not due after a forced renewal failed")
	}
	if c, err := l.GetCertificate(nil); err != nil || c == nil || l.Info().Serial != first {
		t.Fatalf("the old certificate is not served meanwhile: %v", err)
	}
	l.Tick, l.RetryFirst, l.Retry = 20*time.Millisecond, 20*time.Millisecond, 20*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go l.Run(ctx)
	time.Sleep(100 * time.Millisecond)
	ca.mu.Lock()
	ca.fail = nil
	ca.mu.Unlock()
	deadline := time.Now().Add(10 * time.Second)
	for l.Info().Serial == first {
		if time.Now().After(deadline) {
			t.Fatal("the certificate was never renewed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if l.Due() {
		t.Fatal("still due after it was renewed")
	}
}

// The forced configuration of every Git process: what the plan lists, and nothing of the repository's own beats it.
func TestEnvironForcesTheSafeSettings(t *testing.T) {
	r := NewRepo(t.TempDir(), "git")
	cfgOf := func(env []string) (cfg, plain map[string]string) {
		cfg, plain = map[string]string{}, map[string]string{}
		vals := map[string]string{}
		for _, kv := range env {
			k, v, _ := strings.Cut(kv, "=")
			plain[k] = v
			if i, ok := strings.CutPrefix(k, "GIT_CONFIG_VALUE_"); ok {
				vals[i] = v
			}
		}
		for _, kv := range env {
			if k, v, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GIT_CONFIG_KEY_") {
				cfg[v] = vals[strings.TrimPrefix(k, "GIT_CONFIG_KEY_")]
			}
		}
		return cfg, plain
	}
	cfg, got := cfgOf(r.Environ(Env{Namespace: "m-web", Receive: true, CGI: true}))
	if got["GIT_CONFIG_COUNT"] == "" || len(cfg) == 0 {
		t.Fatal("no forced configuration")
	}
	for k, want := range map[string]string{"core.hooksPath": r.hooksDir(), "receive.fsckObjects": "true", "transfer.fsckObjects": "true",
		"http.receivepack": "true", "uploadpack.allowAnySHA1InWant": "false", "http.uploadpack": "true", "core.fsmonitor": "false", "receive.maxInputSize": "268435456"} {
		if cfg[k] != want {
			t.Errorf("%s is %q, want %q", k, cfg[k], want)
		}
	}
	for k, want := range map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_NAMESPACE": "m-web", "GIT_HTTP_EXPORT_ALL": "1", "GIT_TERMINAL_PROMPT": "0"} {
		if got[k] != want {
			t.Errorf("%s is %q, want %q", k, got[k], want)
		}
	}
	for k := range got {
		if strings.HasPrefix(k, "SSH_") || strings.HasPrefix(k, "GIT_SSH") || strings.HasPrefix(k, "WEI_") {
			t.Errorf("the environment carries %s", k)
		}
	}
	// /all.git: pushes are off in the process too (the front refuses them before), and no namespace narrows what it shows.
	cfg, got = cfgOf(r.Environ(Env{CGI: true}))
	if cfg["http.receivepack"] != "false" {
		t.Errorf("pushes are %q for /all.git", cfg["http.receivepack"])
	}
	if _, ok := got["GIT_NAMESPACE"]; ok {
		t.Error("a namespace on a process that shows all")
	}
}

func TestCleanText(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"plain", "plain"},
		{"two\nlines\there", "two lines here"},
		{"bidi \u202eevil\u202c end", "bidi evil end"},
		{"zero\u200bwidth", "zerowidth"},
		{"nul\x00byte", "nulbyte"},
		{"esc\x1b[31mred", "esc[31mred"},
		{"bad \xff\xfe utf8", "bad \uFFFD utf8"},
		{strings.Repeat("a", 300), strings.Repeat("a", 200) + "..."},
	} {
		if got := CleanText(c.in, 200); got != c.want {
			t.Errorf("%q: %q, want %q", c.in, got, c.want)
		}
	}
}

func FuzzCleanText(f *testing.F) {
	f.Add("a\u202eb\x00c\n")
	f.Fuzz(func(t *testing.T, s string) {
		out := CleanText(s, 50)
		for _, r := range out {
			if r < 0x20 || r == 0x7f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 || r == 0x200e || r == 0x200f {
				t.Fatalf("%q has %U", out, r)
			}
		}
		if len([]rune(out)) > 53 {
			t.Fatalf("%q is too long", out)
		}
	})
}
