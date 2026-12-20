package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/narrow"
)

// idEngine knows one machine, shop/web, made and running.
type idEngine struct{ narrow.Engine }

func (idEngine) GetMachine(_ context.Context, env, machine string) (api.Machine, error) {
	return api.Machine{Name: api.Name(machine), State: api.StateRunning}, nil
}
func (idEngine) MachineID(context.Context, string, string) (string, error) { return "uuid-1", nil }
func (idEngine) GuestUser(context.Context, string, string) (string, error) { return "dev", nil }

func call(t *testing.T, hc *http.Client, method, path, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, "http://wei/wei/1.0"+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return resp.StatusCode, m
}

// What a person chooses is the daemon's own record: it is in the state
// directory, it makes the policy of the narrow socket, and it is still there
// after a restart.
func TestAPIEnableMakesThePolicyAndSurvivesARestart(t *testing.T) {
	o := opts(t)
	o.Config.Tailscale.Enabled = ptrTo(true)
	o.NarrowSocket = filepath.Join(filepath.Dir(o.SocketPath), "narrow.sock")
	o.NarrowEngine = idEngine{}
	d := start(t, o)
	hc := unixHTTP(o.SocketPath)
	code, m := call(t, hc, "GET", "/tailnet", "")
	if code != 200 || m["metadata"].(map[string]any)["configured"] != true {
		t.Fatalf("%d %v", code, m)
	}
	code, m = call(t, hc, "PUT", "/environments/shop/machines/web/tailnet", `{"ssh":true,"follow_recreate":false}`)
	if code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	// The narrow socket lists the machine, with the person's choices and nothing else.
	list, err := narrow.NewClient(o.NarrowSocket).List(context.Background())
	if err != nil || len(list) != 1 || list[0].Node != "web-shop" || !list[0].SSH || list[0].Link == nil || !list[0].Link.DNS || list[0].Link.IncomingOnly {
		t.Fatalf("%+v %v", list, err)
	}
	if _, err := os.Stat(filepath.Join(o.StateDir, "tailnet.json")); err != nil {
		t.Fatal(err)
	}
	// No file of a policy exists next to the socket.
	if ents, _ := os.ReadDir(filepath.Dir(o.SocketPath)); len(ents) != 2 {
		t.Fatalf("%v", ents)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10e9)
	defer cancel()
	d.Shutdown(ctx)
	d.Wait()

	d2 := start(t, o)
	_ = d2
	code, m = call(t, unixHTTP(o.SocketPath), "GET", "/environments/shop/machines/web/tailnet", "")
	if md := m["metadata"].(map[string]any); code != 200 || md["enabled"] != true || md["ssh"] != true {
		t.Fatalf("after the restart: %d %v", code, m)
	}
}

func TestTailscaleNeedsTheEngineOfIncus(t *testing.T) {
	o := opts(t)
	o.Config.Tailscale.Enabled = ptrTo(true) // with the fake engine and no test engine
	if _, err := Start(context.Background(), o); err == nil || !strings.Contains(err.Error(), "tailscale.enabled") {
		t.Fatalf("%v", err)
	}
}
