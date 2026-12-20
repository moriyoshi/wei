package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/narrow"
)

// theProgramSays is the host program's report: the device is up under the name web-shop.tail1234.ts.net.
func theProgramSays(t *testing.T, o Options, fs ...narrow.FunnelStatus) {
	t.Helper()
	err := narrow.NewClient(o.NarrowSocket).PutStatus(context.Background(), narrow.StatusReport{Tailnet: "tail1234.ts.net", Machines: []narrow.MachineStatus{
		{Env: "shop", Machine: "web", ID: "uuid-1", State: "up", Assigned: "web-shop", Tailnet: "tail1234.ts.net", IP4: "100.64.0.5", Funnel: fs}}})
	if err != nil {
		t.Fatal(err)
	}
}

const funnelOpen = "/environments/shop/machines/web/tailnet/funnel/443"

// What a person opens through the API is in the narrow socket's list for the program (the public port, and not the machine's port), it
// survives a restart of the daemon, and it is closed for good when the feature is turned off.
func TestAFunnelRuleReachesTheProgramSurvivesARestartAndGoesWhenTheFeatureIsOff(t *testing.T) {
	u := &fakeUnits{}
	o := switchOpts(t, u)
	d := start(t, o)
	hc := unixHTTP(o.SocketPath)
	if code, _ := call(t, hc, "PUT", "/tailnet", `{"enabled":true}`); code != 200 {
		t.Fatal(code)
	}
	if code, m := call(t, hc, "PUT", "/environments/shop/machines/web/tailnet", `{}`); code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	theProgramSays(t, o)
	body := `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/"}`
	if code, m := call(t, hc, "PUT", funnelOpen, `{"machine_port":8080,"confirm_url":"nope"}`); code != 400 {
		t.Fatalf("a wrong address: %d %v", code, m)
	}
	code, m := call(t, hc, "PUT", funnelOpen, body)
	if code != 200 || m["metadata"].(map[string]any)["state"] != "pending" || m["metadata"].(map[string]any)["opened_by"] != "socket" {
		t.Fatalf("%d %v", code, m)
	}
	list, err := narrow.NewClient(o.NarrowSocket).List(context.Background())
	if err != nil || len(list) != 1 || len(list[0].Funnel) != 1 || list[0].Funnel[0].PublicPort != 443 || list[0].Funnel[0].Rev == 0 {
		t.Fatalf("%+v %v", list, err)
	}
	// The program serves it and says so: the machine is Public, and up.
	theProgramSays(t, o, narrow.FunnelStatus{PublicPort: 443, Rev: list[0].Funnel[0].Rev, State: "up"})
	_, m = call(t, hc, "GET", "/environments/shop/machines/web/tailnet", "")
	fs := m["metadata"].(map[string]any)["funnel"].([]any)
	if len(fs) != 1 || fs[0].(map[string]any)["state"] != "up" {
		t.Fatalf("%v", m)
	}
	// Restart.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d.Shutdown(ctx)
	d.Wait()
	d = start(t, o)
	hc = unixHTTP(o.SocketPath)
	list, err = narrow.NewClient(o.NarrowSocket).List(context.Background())
	if err != nil || len(list) != 1 || len(list[0].Funnel) != 1 {
		t.Fatalf("after the restart: %+v %v", list, err)
	}
	// Off: nothing is public, and when it is on again nothing comes back.
	if code, _ := call(t, hc, "PUT", "/tailnet", `{"enabled":false}`); code != 200 {
		t.Fatal(code)
	}
	if b, _ := os.ReadFile(filepath.Join(o.StateDir, "tailnet.json")); strings.Contains(string(b), "public_port") {
		t.Fatalf("the file still holds a rule:\n%s", b)
	}
	if code, _ := call(t, hc, "PUT", "/tailnet", `{"enabled":true}`); code != 200 {
		t.Fatal(code)
	}
	list, _ = narrow.NewClient(o.NarrowSocket).List(context.Background())
	if len(list) != 1 || len(list[0].Funnel) != 0 {
		t.Fatalf("the rule came back: %+v", list)
	}
	d.Shutdown(ctx)
	d.Wait()
}

// A rule that a file of an earlier run holds is closed when the daemon starts with the feature off, with no word in the log of a feature
// that has nothing to say, and a configuration that forbids Funnel starts with none.
func TestFunnelRulesInTheFileAreClosedWhenTheFeatureStartsOffOrForbidden(t *testing.T) {
	o := switchOpts(t, &fakeUnits{})
	d := start(t, o)
	hc := unixHTTP(o.SocketPath)
	call(t, hc, "PUT", "/tailnet", `{"enabled":true}`)
	call(t, hc, "PUT", "/environments/shop/machines/web/tailnet", `{}`)
	theProgramSays(t, o)
	if code, m := call(t, hc, "PUT", funnelOpen, `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net"}`); code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d.Shutdown(ctx)
	d.Wait()
	// The same state directory, the configuration forbids Funnel: the rule is not there, and a new one is refused.
	o2 := o
	o2.Config.Tailscale.Funnel = "forbid"
	d2 := start(t, o2)
	list, err := narrow.NewClient(o2.NarrowSocket).List(context.Background())
	if err != nil || len(list) != 1 || len(list[0].Funnel) != 0 {
		t.Fatalf("%+v %v", list, err)
	}
	theProgramSays(t, o2)
	code, m := call(t, unixHTTP(o2.SocketPath), "PUT", funnelOpen, `{"machine_port":8080,"confirm_url":"https://web-shop.tail1234.ts.net/"}`)
	if code != 409 || m["metadata"].(map[string]any)["code"] != "funnel_forbidden" {
		t.Fatalf("%d %v", code, m)
	}
	d2.Shutdown(ctx)
	d2.Wait()
}

func TestAStaleFileOfARuleIsClosedByAFeatureThatStartsOff(t *testing.T) {
	o := switchOpts(t, nil)
	stale := `{"version":1,"machines":[{"env":"shop","machine":"web","instance":"uuid-1","dns":true,"enabled_at":"2026-01-01T00:00:00Z",` +
		`"funnel":[{"public_port":443,"machine_port":8080,"instance":"uuid-1","source":"person","confirmed":"x","at":"2026-01-01T00:00:00Z","rev":1}]}]}`
	if err := os.MkdirAll(o.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(o.StateDir, "tailnet.json"), []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	d := start(t, o)
	b, err := os.ReadFile(filepath.Join(o.StateDir, "tailnet.json"))
	if err != nil || strings.Contains(string(b), "public_port") || !strings.Contains(string(b), `"machine": "web"`) {
		t.Fatalf("the rule is still there, or the membership was lost: %v\n%s", err, b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d.Shutdown(ctx)
	d.Wait()
}
