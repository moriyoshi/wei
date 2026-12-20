package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tailscale.com/logtail"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"

	"github.com/moriyoshi/wei/internal/narrow"
)

const (
	envKey      = "tskey-auth-kENVSENTINEL-aaaaaaaaaaaaaaaa"
	hostAuthKey = "tskey-auth-kHOSTSENTINEL-bbbbbbbbbbbbbbbb"
	wrongKey    = "tskey-auth-kWRONGSENTINEL-cccccccccccccccc"
	testSufix   = "tail-scale.ts.net"
)

func init() {
	logtail.Disable()
	netns.SetEnabled(false)
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestAKeyOfAnEnvironmentIsKeptWith0600AndOnlyWhileTheDaemonListsIt(t *testing.T) {
	st := t.TempDir()
	k := newKeyStore(st)
	if err := k.put("shop", envKey, true); err != nil {
		t.Fatal(err)
	}
	if err := k.put("lab", hostAuthKey, false); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(k.dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the folder: %v %v", fi, err)
	}
	ents, _ := os.ReadDir(k.dir)
	for _, e := range ents {
		fi, _ := e.Info()
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", e.Name(), fi.Mode().Perm())
		}
	}
	if key, eph, ok := k.get("shop"); !ok || key != envKey || !eph {
		t.Fatalf("get = %q %v %v", key, eph, ok)
	}
	if h := k.held(); len(h) != 2 {
		t.Fatalf("held = %v", h)
	}
	if del := k.prune(map[string]bool{"shop": true}); len(del) != 1 || del[0] != "lab" {
		t.Fatalf("deleted = %v", del)
	}
	if k.has("lab") || !k.has("shop") {
		t.Fatal("prune kept the wrong key")
	}
	// not a place that can escape the folder
	if err := k.put("../x", envKey, false); err == nil {
		t.Fatal("a name with a slash was taken")
	}
	// the state folder's own scan (a folder for each device) does not mistake the folder of keys for a device
	s := newSupervisor(supervisorOptions{Log: quiet(), StateDir: st, ControlURL: "http://127.0.0.1:1", LogoutTimeout: time.Second})
	s.reconcile(context.Background(), nil)
	s.retryLogouts(context.Background())
	if _, err := os.Stat(filepath.Join(k.dir)); err != nil {
		t.Fatal("the folder of keys was taken for a leftover device and deleted")
	}
	if _, err := os.Stat(filepath.Join(k.dir, pendingMarker)); err == nil {
		t.Fatal("the folder of keys was marked for a logout")
	}
}

// narrowStub is a daemon's narrow socket that offers one pending key and notes what the program says.
type narrowStub struct {
	mu      sync.Mutex
	pending []narrow.PendingKey
	stored  []narrow.KeyStoredRequest
	envKeys []narrow.EnvKeyInfo
}

func (n *narrowStub) serve(t *testing.T) string {
	sock := filepath.Join(t.TempDir(), "n.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	h := narrow.New(narrow.Options{Hooks: n, Policy: func() (narrow.Policy, error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		return narrow.Policy{EnvKeys: n.envKeys}, nil
	}, Engine: nil})
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}
func (n *narrowStub) Seen()                      {}
func (n *narrowStub) Report(narrow.StatusReport) {}
func (n *narrowStub) PendingKeys() []narrow.PendingKey {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]narrow.PendingKey(nil), n.pending...)
}
func (n *narrowStub) KeyStored(env, id, problem string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stored = append(n.stored, narrow.KeyStoredRequest{ID: id, Problem: problem})
	n.pending = nil
}

func TestTheProgramKeepsAPendingKeyAndSaysSoAndDeletesKeysTheDaemonNoLongerLists(t *testing.T) {
	stub := &narrowStub{pending: []narrow.PendingKey{{Env: "shop", ID: "k1", Key: envKey, Ephemeral: true}}}
	sock := stub.serve(t)
	st := t.TempDir()
	s := newSupervisor(supervisorOptions{Log: quiet(), Socket: sock, StateDir: st})
	if err := s.keys.put("old", hostAuthKey, false); err != nil {
		t.Fatal(err)
	}
	s.syncKeys(context.Background(), nil)
	if key, eph, ok := s.keys.get("shop"); !ok || key != envKey || !eph {
		t.Fatalf("the key was not kept: %q %v %v", key, eph, ok)
	}
	if len(stub.stored) != 1 || stub.stored[0].ID != "k1" || stub.stored[0].Problem != "" {
		t.Fatalf("the daemon was told %+v", stub.stored)
	}
	if s.keys.has("old") {
		t.Fatal("the key of an environment that is not listed stayed")
	}
	// the daemon now lists the environment: the key stays
	s.syncKeys(context.Background(), []narrow.EnvKeyInfo{{Env: "shop", Ephemeral: true}})
	if !s.keys.has("shop") {
		t.Fatal("a listed key was deleted")
	}
	// ... and when it does not list it any more (the key was taken away, or the environment deleted) it goes
	s.syncKeys(context.Background(), nil)
	if s.keys.has("shop") {
		t.Fatal("a key that was taken away stayed")
	}
}

func TestAKeyThatCannotBeKeptIsReportedWithoutTheKey(t *testing.T) {
	stub := &narrowStub{pending: []narrow.PendingKey{{Env: "../bad", ID: "k2", Key: envKey}}}
	sock := stub.serve(t)
	s := newSupervisor(supervisorOptions{Log: quiet(), Socket: sock, StateDir: t.TempDir()})
	s.syncKeys(context.Background(), nil)
	if len(stub.stored) != 1 || stub.stored[0].Problem == "" || strings.Contains(stub.stored[0].Problem, envKey) {
		t.Fatalf("told %+v", stub.stored)
	}
}

func startControl(t *testing.T, requireKey string) string {
	t.Helper()
	logf := logger.Discard
	derpMap := integration.RunDERPAndSTUN(t, logf, "127.0.0.1")
	c := &testcontrol.Server{DERPMap: derpMap, DNSConfig: &tailcfg.DNSConfig{Proxied: true}, MagicDNSDomain: testSufix, Logf: logf, RequireAuthKey: requireKey}
	c.HTTPTestServer = httptest.NewUnstartedServer(http.HandlerFunc(c.ServeHTTP))
	c.HTTPTestServer.Start()
	t.Cleanup(c.HTTPTestServer.Close)
	return c.HTTPTestServer.URL
}

func waitStatus(t *testing.T, n *node, want string) narrow.MachineStatus {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if st := n.status(); st.State == want {
			return st
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the device did not reach %q: %+v", want, n.status())
	return narrow.MachineStatus{}
}

// The environment's key wins over the host's for a machine of that environment, the host's key is used for the others, the device
// says which key made it join and which tailnet it is on, and a key the network refuses is reported by whose it is, never as the key.
func TestADeviceJoinsWithTheKeyOfItsEnvironmentElseTheHostsAndSaysWhich(t *testing.T) {
	ctl := startControl(t, envKey)
	var logs strings.Builder
	st := t.TempDir()
	s := newSupervisor(supervisorOptions{Log: slog.New(slog.NewTextHandler(&logs, nil)), StateDir: st, ControlURL: ctl, AuthKey: wrongKey})
	if err := s.keys.put("shop", envKey, false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// A machine of an environment with a key: the host key is wrong and would be refused, so a device that is up used the other.
	a := newNode(s, narrow.MachineInfo{Env: "shop", Machine: "web", Node: "web-shop", ID: "i1", State: "running", Key: "environment"}, filepath.Join(st, "web-shop.i1"))
	go a.start(ctx)
	got := waitStatus(t, a, narrow.StatusUp)
	if got.Key != "environment" || !strings.HasSuffix(got.Tailnet, testSufix) {
		t.Fatalf("status = %+v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(a.dir, keyUsedFile)); strings.TrimSpace(string(b)) != "environment" {
		t.Fatalf("the record of the key used = %q", b)
	}
	if strings.Contains(logs.String(), envKey) || strings.Contains(logs.String(), wrongKey) {
		t.Fatal("a key is in the log")
	}

	// A machine of an environment without one: the host's key, which this network refuses.
	b := newNode(s, narrow.MachineInfo{Env: "lab", Machine: "db", Node: "db-lab", ID: "i2", State: "running", Key: "host"}, filepath.Join(st, "db-lab.i2"))
	go b.start(ctx)
	bad := waitStatus(t, b, narrow.StatusError)
	if !strings.Contains(bad.Message, "host-wide auth key") || strings.Contains(bad.Message, wrongKey) {
		t.Fatalf("message = %q", bad.Message)
	}
	if strings.Contains(logs.String(), wrongKey) {
		t.Fatal("the refused key is in the log")
	}

	// A device that has its keys comes up again, and the record of which key made it join stays (it is written once).
	a.close()
	s2 := newSupervisor(supervisorOptions{Log: quiet(), StateDir: st, ControlURL: ctl, AuthKey: wrongKey})
	a2 := newNode(s2, narrow.MachineInfo{Env: "shop", Machine: "web", Node: "web-shop", ID: "i1", State: "running", Key: "environment"}, a.dir)
	s2.keys.put("shop", envKey, false)
	go a2.start(ctx)
	if got := waitStatus(t, a2, narrow.StatusUp); got.Key != "environment" {
		t.Fatalf("restarted: %+v", got)
	}
	a2.close()
	b.close()
}

func TestAnEnvironmentWhoseKeyIsLostGetsNoDeviceAndSaysWhatToDo(t *testing.T) {
	s := newSupervisor(supervisorOptions{Log: quiet(), StateDir: t.TempDir()})
	m := narrow.MachineInfo{Env: "shop", Machine: "web", Node: "web-shop", ID: "i1", State: "running", Key: "environment"}
	s.reconcile(context.Background(), []narrow.MachineInfo{m})
	if s.Count() != 0 {
		t.Fatal("a device was made without the key of its environment")
	}
	w, ok := s.waiting["web-shop"]
	if !ok || w.State != narrow.StatusError || !strings.Contains(w.Message, "tailnet key set --env shop") {
		t.Fatalf("waiting = %+v", s.waiting)
	}
	// once the key is kept the device is made
	s.keys.put("shop", envKey, false)
	s.reconcile(context.Background(), []narrow.MachineInfo{m})
	if s.Count() != 1 || len(s.waiting) != 0 {
		t.Fatalf("count = %d, waiting = %v", s.Count(), s.waiting)
	}
	s.closeAll()
}

// A device whose key was refused is tried again with the key that is kept then: a person who sets the key again need not enable
// the machine again.
func TestADeviceWhoseKeyWasRefusedJoinsWhenTheKeyIsSetAgain(t *testing.T) {
	ctl := startControl(t, envKey)
	st := t.TempDir()
	s := newSupervisor(supervisorOptions{Log: quiet(), StateDir: st, ControlURL: ctl})
	if err := s.keys.put("shop", wrongKey, false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := newNode(s, narrow.MachineInfo{Env: "shop", Machine: "web", Node: "web-shop", ID: "i1", State: "running", Key: "environment"}, filepath.Join(st, "web-shop.i1"))
	go n.start(ctx)
	bad := waitStatus(t, n, narrow.StatusError)
	if !strings.Contains(bad.Message, "environment shop") || strings.Contains(bad.Message, wrongKey) {
		t.Fatalf("message = %q", bad.Message)
	}
	if err := s.keys.put("shop", envKey, false); err != nil {
		t.Fatal(err)
	}
	got := waitStatus(t, n, narrow.StatusUp)
	if got.Key != "environment" || got.Message != "" {
		t.Fatalf("status = %+v", got)
	}
	n.close()
}

// The host-wide key is optional: with none, the machines of an environment that has a key join, and the others say that no key is
// there (and no device is made that would ask a person to sign in by a link).
func TestWithoutAHostKeyOnlyTheEnvironmentsWithAKeyJoin(t *testing.T) {
	ctl := startControl(t, "")
	st := t.TempDir()
	s := newSupervisor(supervisorOptions{Log: quiet(), StateDir: st, ControlURL: ctl}) // no AuthKey
	if err := s.keys.put("shop", envKey, false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := newNode(s, narrow.MachineInfo{Env: "shop", Machine: "web", Node: "web-shop", ID: "i1", State: "running", Key: "environment"}, filepath.Join(st, "web-shop.i1"))
	go a.start(ctx)
	if got := waitStatus(t, a, narrow.StatusUp); got.Key != "environment" {
		t.Fatalf("%+v", got)
	}
	b := newNode(s, narrow.MachineInfo{Env: "lab", Machine: "db", Node: "db-lab", ID: "i2", State: "running", Key: "host"}, filepath.Join(st, "db-lab.i2"))
	go b.start(ctx)
	bad := waitStatus(t, b, narrow.StatusError)
	if !strings.Contains(bad.Message, "no key for this environment or host") || !strings.Contains(bad.Message, "--env lab") {
		t.Fatalf("message = %q", bad.Message)
	}
	a.close()
	b.close()
}
