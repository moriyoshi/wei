package agentupdate

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/agent/update"
	"github.com/moriyoshi/wei/internal/machine"
)

// build is a signed manifest of one Linux program, as `make agent` makes it, and what serves it.
type build struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
	prog []byte
	man  []byte
	sig  []byte
}

func newBuild(t *testing.T, prog string, serial int64) *build {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	b := &build{pub: pub, priv: priv, prog: []byte(prog)}
	b.resign(serial, b.prog)
	return b
}

func (b *build) resign(serial int64, listed []byte) {
	sum := sha256.Sum256(listed)
	m := update.Manifest{Format: 1, Version: "t", Serial: serial, Agents: []update.Entry{{OS: "linux", Arch: "amd64", File: "wei-agent", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(listed))}}}
	b.man, _ = json.Marshal(m)
	b.sig = update.Sign(b.priv, b.man)
}

func (b *build) Manifest() ([]byte, []byte, error) { return b.man, b.sig, nil }
func (b *build) File(name string) ([]byte, error) {
	if name != "wei-agent" {
		return nil, errors.New("no")
	}
	return b.prog, nil
}

func updater(t *testing.T, key ed25519.PublicKey, base string, self string, installed *[]string) *update.Updater {
	return &update.Updater{Key: key, OS: "linux", Arch: "amd64", BaseURL: base, Dir: t.TempDir(),
		Self:    func() (string, error) { return self, nil },
		Install: func(p string) error { *installed = append(*installed, p); return nil }}
}

func TestAGuestAgentTakesASignedUpdate(t *testing.T) {
	b := newBuild(t, "the new program", 100)
	srv := httptest.NewServer(Handler(b))
	defer srv.Close()
	var got []string
	u := updater(t, b.pub, srv.URL, "oldhash", &got)
	res, err := u.Once(context.Background())
	if err != nil || !res.Started || len(got) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if data, _ := os.ReadFile(got[0]); string(data) != "the new program" {
		t.Fatalf("%q", data)
	}
	// Already the manifest's program: nothing to do.
	sum := sha256.Sum256(b.prog)
	got = nil
	u = updater(t, b.pub, srv.URL, hex.EncodeToString(sum[:]), &got)
	if res, err := u.Once(context.Background()); err != nil || !res.Current || len(got) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestAnUpdateThatTheKeyDoesNotVouchForIsRefused(t *testing.T) {
	b := newBuild(t, "the new program", 100)
	srv := httptest.NewServer(Handler(b))
	defer srv.Close()
	ctx := context.Background()
	check := func(name, want string, key ed25519.PublicKey, u *update.Updater, got *[]string) {
		t.Helper()
		_, err := u.Once(ctx)
		if err == nil || !strings.Contains(err.Error(), want) || len(*got) != 0 {
			t.Errorf("%s: %v (installs %v)", name, err, *got)
		}
	}
	// A manifest signed by another key.
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	var got []string
	check("wrong key", "signature", other, updater(t, other, srv.URL, "old", &got), &got)
	// A manifest that was changed after it was signed.
	tampered := *b
	tampered.man = []byte(strings.Replace(string(b.man), `"serial":100`, `"serial":101`, 1))
	srv2 := httptest.NewServer(Handler(&tampered))
	defer srv2.Close()
	got = nil
	check("tampered manifest", "signature", b.pub, updater(t, b.pub, srv2.URL, "old", &got), &got)
	// A program that is not the one the signed manifest names (the file replaced, the manifest left).
	swapped := *b
	swapped.prog = []byte("the new program, with something added")
	srv3 := httptest.NewServer(Handler(&swapped))
	defer srv3.Close()
	got = nil
	check("tampered program", "larger than", b.pub, updater(t, b.pub, srv3.URL, "old", &got), &got)
	// A program of the right size and another content.
	same := *b
	same.prog = []byte("The new program")
	srv4 := httptest.NewServer(Handler(&same))
	defer srv4.Close()
	got = nil
	check("same size", "not the one", b.pub, updater(t, b.pub, srv4.URL, "old", &got), &got)
	// No key built in.
	got = nil
	u := updater(t, nil, srv.URL, "old", &got)
	if _, err := u.Once(ctx); !errors.Is(err, update.ErrNoKey) || len(got) != 0 {
		t.Errorf("%v", err)
	}
	// An earlier build than the agent's own does not take it back.
	old := update.Serial
	update.Serial = "200"
	defer func() { update.Serial = old }()
	got = nil
	check("downgrade", "earlier build", b.pub, updater(t, b.pub, srv.URL, "old", &got), &got)
}

func TestAManifestWithAPathForAFileNameIsRefused(t *testing.T) {
	b := newBuild(t, "x", 1)
	m := update.Manifest{Format: 1, Agents: []update.Entry{{OS: "linux", Arch: "amd64", File: "../../etc/passwd", SHA256: strings.Repeat("a", 64), Size: 5}}}
	b.man, _ = json.Marshal(m)
	b.sig = update.Sign(b.priv, b.man)
	if _, err := update.Verify(b.pub, b.man, b.sig); err == nil || !strings.Contains(err.Error(), "plain name") {
		t.Fatalf("%v", err)
	}
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// The endpoint serves the manifest, its signature and the programs the manifest lists, and nothing else, read only.
func TestTheEndpointServesOnlyTheManifestAndItsPrograms(t *testing.T) {
	b := newBuild(t, "prog", 1)
	srv := httptest.NewServer(Handler(b))
	defer srv.Close()
	for path, want := range map[string]int{
		update.PathManifest: 200, update.PathSig: 200, update.PathFiles + "wei-agent": 200,
		update.PathFiles + "nope": 404, update.PathFiles + "../manifest.json": 404, update.PathFiles: 404,
		"/": 404, "/agent-update/v1/": 404, "/etc/passwd": 404, "/v1/info": 404, "/wei/1.0/environments": 404,
	} {
		if code, _ := get(t, srv.URL+path); code != want {
			t.Errorf("%s: %d, want %d", path, code, want)
		}
	}
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		req, _ := http.NewRequest(m, srv.URL+update.PathManifest, strings.NewReader("x"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 405 {
			t.Errorf("%s: %v %v", m, resp, err)
		}
	}
}

func TestTheEndpointLimitsWhatOneGuestMayAsk(t *testing.T) {
	b := newBuild(t, "prog", 1)
	srv := httptest.NewServer(handlerWith(b, time.Now))
	defer srv.Close()
	n429 := 0
	for i := 0; i < smallPerMinute+5; i++ {
		if code, _ := get(t, srv.URL+update.PathManifest); code == 429 {
			n429++
		}
	}
	if n429 != 5 {
		t.Errorf("%d refusals for the manifest, want 5", n429)
	}
	n429 = 0
	for i := 0; i < filePerMinute+3; i++ {
		if code, _ := get(t, srv.URL+update.PathFiles+"wei-agent"); code == 429 {
			n429++
		}
	}
	if n429 != 3 {
		t.Errorf("%d refusals for the program, want 3", n429)
	}
}

func network(name string, cfg map[string]string) iapi.Network {
	return iapi.Network{Name: name, Type: "bridge", Managed: true, NetworkPut: iapi.NetworkPut{Config: cfg}, Status: "Created"}
}

// freePort finds a port that is free on the loopback addresses the tests use as bridge gateways.
func freePort(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func listens(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err == nil {
		c.Close()
	}
	return err == nil
}

// Only bridges this daemon made are listened on (the bootstrap bridge and the private networks it makes); a network of anybody
// else, even one named alike, is not, and with none of ours the state says why.
func TestTheEndpointListensOnlyOnBridgesWeMade(t *testing.T) {
	port := freePort(t)
	b := newBuild(t, "prog", 1)
	svc := New(b, port, true, nil)
	defer svc.Close()
	ours := network("incusbr0", map[string]string{"ipv4.address": "127.0.0.2/24", "user.wei.bootstrap": "true"})
	foreign := network("incusbr1", map[string]string{"ipv4.address": "127.0.0.3/24"})
	lookalike := network("prv10-0-0-0", map[string]string{"ipv4.address": "127.0.0.4/24"}) // looks like ours, is not marked
	svc.Sync([]iapi.Network{foreign, lookalike})
	if st := svc.Status(); st.State != "idle" || len(st.Listen) != 0 || !strings.Contains(st.Reason, "no bridge") {
		t.Fatalf("%+v", st)
	}
	svc.Sync([]iapi.Network{ours, foreign, lookalike})
	if !listens(fmt.Sprintf("127.0.0.2:%d", port)) {
		t.Fatal("not listening on the gateway of our bridge")
	}
	for _, a := range []string{"127.0.0.3", "127.0.0.4", "127.0.0.1"} {
		if listens(fmt.Sprintf("%s:%d", a, port)) {
			t.Errorf("listening on %s, which is not the gateway of a bridge of ours", a)
		}
	}
	if st := svc.Status(); st.State != "on" || len(st.Listen) != 1 || st.Listen[0] != fmt.Sprintf("127.0.0.2:%d", port) {
		t.Fatalf("%+v", st)
	}
	// The bridge is gone: the listener goes.
	svc.Sync(nil)
	time.Sleep(50 * time.Millisecond)
	if listens(fmt.Sprintf("127.0.0.2:%d", port)) {
		t.Fatal("still listening on a bridge that is gone")
	}
	// A private network of ours (marked as the daemon marks them).
	cfg := machine.BridgeConfig(machine.Bridge{Name: machine.BridgeName(netip.MustParsePrefix("10.77.0.0/24")), Subnet: netip.MustParsePrefix("10.77.0.0/24"), Gateway: netip.MustParsePrefix("127.0.0.5/24")})
	br := OurBridges([]iapi.Network{network(machine.BridgeName(netip.MustParsePrefix("10.77.0.0/24")), cfg)})
	if len(br) != 1 || br[0].Gateway.String() != "127.0.0.5" {
		t.Fatalf("%+v", br)
	}
}

// An isolated network has no address on the host, so there is no bridge to listen on, and no guest of it may ever be offered
// the daemon's endpoint: a machine that is isolated is not to reach the host at all.
func TestAnIsolatedNetworkIsNeverOfferedTheEndpoint(t *testing.T) {
	name := machine.IsolatedBridgeName("shop")
	n := network(name, machine.IsolatedBridgeConfig("shop"))
	if br := OurBridges([]iapi.Network{n}); len(br) != 0 {
		t.Fatalf("picked an isolated network: %+v", br)
	}
	// Not even one that somebody gave an address, in the daemon's name.
	n.Config["ipv4.address"] = "10.99.1.1/24"
	if br := OurBridges([]iapi.Network{n}); len(br) != 0 {
		t.Fatalf("picked an isolated network that has an address: %+v", br)
	}
}

func TestTheEndpointIsSilentWhenTurnedOff(t *testing.T) {
	port := freePort(t)
	svc := New(newBuild(t, "p", 1), port, false, nil)
	defer svc.Close()
	svc.Sync([]iapi.Network{network("incusbr0", map[string]string{"ipv4.address": "127.0.0.2/24", "user.wei.bootstrap": "true"})})
	if listens(fmt.Sprintf("127.0.0.2:%d", port)) {
		t.Fatal("listening although agent.update_over_network is false")
	}
	if st := svc.Status(); st.State != "off" || !strings.Contains(st.Reason, "update_over_network") {
		t.Fatalf("%+v", st)
	}
}

type noManifest struct{}

func (noManifest) Manifest() ([]byte, []byte, error) { return nil, nil, errors.New("none") }
func (noManifest) File(string) ([]byte, error)       { return nil, errors.New("none") }

func TestABuildWithoutAManifestServesNothing(t *testing.T) {
	port := freePort(t)
	svc := New(noManifest{}, port, true, nil)
	defer svc.Close()
	svc.Sync([]iapi.Network{network("incusbr0", map[string]string{"ipv4.address": "127.0.0.2/24", "user.wei.bootstrap": "true"})})
	if listens(fmt.Sprintf("127.0.0.2:%d", port)) || svc.Status().State != "idle" {
		t.Fatalf("%+v", svc.Status())
	}
}

// The whole way: a guest agent (its updater, with the key it was built with) takes the update from the endpoint of the daemon on
// the gateway of our bridge. Nothing here goes through Incus's agent, so it works for a VM whose Incus agent does not answer
// (Windows with the viosock fault), which is what the host's own way can't do.
func TestAnAgentUpdatesItselfOverTheBridgeWithoutTheHostsHelp(t *testing.T) {
	port := freePort(t)
	b := newBuild(t, "the new program", 7)
	svc := New(b, port, true, nil)
	defer svc.Close()
	svc.Sync([]iapi.Network{network("incusbr0", map[string]string{"ipv4.address": "127.0.0.2/24", "user.wei.bootstrap": "true"})})
	var mu sync.Mutex
	var installed []string
	u := &update.Updater{Key: b.pub, OS: "linux", Arch: "amd64", Port: port, Dir: t.TempDir(),
		Gateway: func() (string, error) { return "127.0.0.2", nil },
		Self:    func() (string, error) { return "oldhash", nil },
		Install: func(p string) error { mu.Lock(); installed = append(installed, p); mu.Unlock(); return nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { u.Run(ctx, 10*time.Millisecond, 10*time.Millisecond, t.Logf); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent did not take the update")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(installed) != 1 {
		t.Fatalf("%v", installed)
	}
	if data, _ := os.ReadFile(installed[0]); string(data) != "the new program" {
		t.Fatalf("%q", data)
	}
}

// An isolated machine's gateway does not answer on the update port, so a look would only time out and be logged every ten minutes:
// the loop does not look at all, says so once, and looks again as soon as the machine is not isolated any more.
func TestAnIsolatedMachinesAgentDoesNotLookForAnUpdateAndSaysSoOnce(t *testing.T) {
	b := newBuild(t, "the new program", 100)
	var mu sync.Mutex
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		Handler(b).ServeHTTP(w, r)
	}))
	defer srv.Close()
	var installed []string
	u := updater(t, b.pub, srv.URL, "oldhash", &installed)
	var isolated atomic.Bool
	isolated.Store(true)
	u.Skip = isolated.Load
	var lines []string
	logf := func(f string, a ...any) { mu.Lock(); lines = append(lines, fmt.Sprintf(f, a...)); mu.Unlock() }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { u.Run(ctx, 5*time.Millisecond, 5*time.Millisecond, logf); close(done) }()
	time.Sleep(200 * time.Millisecond) // dozens of rounds
	mu.Lock()
	if hits != 0 {
		t.Errorf("an isolated machine asked the endpoint %d times", hits)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "isolated") {
		t.Errorf("it said %q, want one line about the isolation", lines)
	}
	mu.Unlock()
	// Let out of isolation: the next round looks, takes the update and ends the loop.
	isolated.Store(false)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent did not look again after it was no longer isolated")
	}
	if len(installed) != 1 {
		t.Errorf("installs: %v", installed)
	}
}
