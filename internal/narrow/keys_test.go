package narrow_test

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/internal/narrow"
)

// hooks stands in for the daemon's service: it has one pending key, and notes what the program says.
type hooks struct {
	mu      sync.Mutex
	pending []narrow.PendingKey
	stored  [][3]string
}

func (h *hooks) Seen()                      {}
func (h *hooks) Report(narrow.StatusReport) {}
func (h *hooks) PendingKeys() []narrow.PendingKey {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]narrow.PendingKey(nil), h.pending...)
}
func (h *hooks) KeyStored(env, id, problem string) {
	h.mu.Lock()
	h.stored = append(h.stored, [3]string{env, id, problem})
	h.mu.Unlock()
}

func setupKeys(t *testing.T, h narrow.Hooks, p narrow.Policy) *narrow.Client {
	t.Helper()
	fe := &fakeEngine{state: "running", listens: map[int]bool{}}
	nh := narrow.New(narrow.Options{Engine: fe, Hooks: h, Policy: func() (narrow.Policy, error) { return p, nil }})
	sock := filepath.Join(t.TempDir(), "n.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: nh}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return narrow.NewClient(sock)
}

func TestTheListSaysWhichKeyEachMachineUsesAndWhichEnvironmentsHaveOne(t *testing.T) {
	rule := web
	rule.Key, rule.Ephemeral = "environment", true
	c := setupKeys(t, nil, narrow.Policy{Machines: []narrow.Rule{rule}, EnvKeys: []narrow.EnvKeyInfo{{Env: "shop", Ephemeral: true}}})
	l, err := c.Listing(context.Background())
	if err != nil || len(l.Machines) != 1 || l.Machines[0].Key != "environment" || !l.Machines[0].Ephemeral {
		t.Fatalf("%+v %v", l, err)
	}
	if len(l.EnvKeys) != 1 || l.EnvKeys[0].Env != "shop" || !l.EnvKeys[0].Ephemeral {
		t.Fatalf("env keys = %+v", l.EnvKeys)
	}
}

func TestPendingKeysAreGivenUntilTheProgramSaysItKeptThem(t *testing.T) {
	h := &hooks{pending: []narrow.PendingKey{{Env: "shop", ID: "abc", Key: "tskey-auth-kX-yz", Ephemeral: true}}}
	c := setupKeys(t, h, narrow.Policy{})
	ctx := context.Background()
	for i := 0; i < 2; i++ { // asking does not take it: a program that crashed in between is given it again
		p, err := c.PendingKeys(ctx)
		if err != nil || len(p) != 1 || p[0].Key != "tskey-auth-kX-yz" || p[0].ID != "abc" || !p[0].Ephemeral {
			t.Fatalf("%+v %v", p, err)
		}
	}
	if err := c.KeyStored(ctx, "shop", "abc", "cannot write\x1b[2J it"); err != nil {
		t.Fatal(err)
	}
	if len(h.stored) != 1 || h.stored[0][0] != "shop" || h.stored[0][1] != "abc" || strings.ContainsRune(h.stored[0][2], 0x1b) {
		t.Fatalf("stored = %+v", h.stored)
	}
}

func TestNothingIsPendingForADaemonThatHasNoKeyHooks(t *testing.T) {
	c := setupKeys(t, nil, narrow.Policy{})
	if p, err := c.PendingKeys(context.Background()); err != nil || len(p) != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	if err := c.KeyStored(context.Background(), "shop", "abc", ""); err != nil {
		t.Fatal(err)
	}
}
