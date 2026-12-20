package provision_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// peerHost is a host whose machines are routed peers, that keeps what the service tells it.
type peerHost struct {
	*egresstest.Host
	mu   sync.Mutex
	held map[string]egress.PeerSend
	fail error
}

func (h *peerHost) PeerApply(_ context.Context, env string, p egress.PeerSend) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fail != nil {
		return h.fail
	}
	h.held[env] = p
	return nil
}

func (h *peerHost) PeerStatus(context.Context, string) (egress.PeerStatus, error) {
	return egress.PeerStatus{Exists: true, Enforced: true, Hits: map[string]uint64{}}, nil
}

func peersEnv(t *testing.T, origin string) (*env, *peerHost) {
	t.Helper()
	host := &peerHost{Host: egresstest.NewHost(t), held: map[string]egress.PeerSend{}}
	host.AddRouted("shop", "web")
	host.AddRouted("shop", "db")
	host.Add("plain", "m")
	e := newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) {
		svc, err := egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true}, Host: host, ReconcileEvery: 50 * time.Millisecond, Dir: filepath.Join(t.TempDir(), "egress")})
		if err != nil {
			t.Fatal(err)
		}
		svc.Start(context.Background())
		t.Cleanup(svc.Close)
		d.Egress = svc
	})
	e.put("shop")
	e.put("plain")
	return e, host
}

func TestPeerRulesThroughTheAPI(t *testing.T) {
	e, host := peersEnv(t, "")
	base := "/environments/shop/peers"
	if r := e.do("GET", base, nil); r.status != 200 || r.meta()["mode"] != "open" || r.meta()["state"] != "enforced" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r := e.do("POST", base+"/rules", `{"from":"web","to":"db","ports":[{"from":5432},{"from":6000,"to":6010}]}`)
	if r.status != 200 || r.meta()["action"] != "allow" || r.meta()["proto"] != "tcp" || r.meta()["created_by"] != "socket" || r.meta()["inert"] != true {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	id := r.meta()["id"].(string)
	if r := e.do("GET", base+"/rules", nil); r.status != 200 || len(r.body["metadata"].([]any)) != 1 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// The mode is a switch of its own.
	if r := e.do("PUT", base+"/mode", `{"mode":"restricted"}`); r.status != 200 || r.meta()["mode"] != "restricted" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if h := host.held["shop"]; !h.Restricted || len(h.Rules) != 1 {
		t.Errorf("%+v", h)
	}
	if r := e.do("PUT", base+"/mode", `{"mode":"sideways"}`); r.status != 400 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	// Refusals name the field.
	for body, ptr := range map[string]string{
		`{"from":"nobody","to":"db"}`:                                  "/from",
		`{"from":"web","to":"nobody"}`:                                 "/to",
		`{"from":"web","to":"web"}`:                                    "/to",
		`{"from":"web","to":"db","proto":"icmp","ports":[{"from":1}]}`: "/ports",
		`{"from":"web","to":"db","proto":"ftp"}`:                       "/proto",
		`{"from":"web","to":"db","ports":[{"from":99999}]}`:            "/ports/0/from",
		`{"from":"web","to":"db","action":"maybe"}`:                    "/action",
		`{"from":"web"}`:                                               "/to",
	} {
		r := e.do("POST", base+"/rules", body)
		fs := r.fields()
		if (r.status != 400 && r.status != 422) || len(fs) != 1 || fs[0]["pointer"] != ptr {
			t.Errorf("%s: %d %s (wanted %s)", body, r.status, r.raw, ptr)
		}
	}
	// A host that refuses: 502 with its words, and the rule is not kept.
	host.fail = errors.New("nft: Operation not supported")
	if r := e.do("POST", base+"/rules", `{"from":"db","to":"web"}`); r.status != 502 || r.meta()["code"] != api.CodePeersApplyFailed {
		t.Errorf("%d %s", r.status, r.raw)
	}
	host.fail = nil
	if r := e.do("GET", base+"/rules", nil); len(r.body["metadata"].([]any)) != 1 {
		t.Errorf("%s", r.raw)
	}
	if r := e.do("DELETE", base+"/rules/"+id, nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", base+"/rules/"+id, nil); r.status != 200 {
		t.Errorf("a rule that is gone: %d %s", r.status, r.raw)
	}
	// An environment that does not exist is 404.
	if r := e.do("GET", "/environments/nope/peers", nil); r.status != 404 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

func TestPeerRulesAreRefusedWhereThePeersAreNotRouted(t *testing.T) {
	e, _ := peersEnv(t, "")
	base := "/environments/plain/peers"
	if r := e.do("GET", base, nil); r.status != 200 || r.meta()["state"] != "not_routed" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, c := range []struct{ method, path, body string }{
		{"POST", base + "/rules", `{"from":"*","to":"*"}`},
		{"PUT", base + "/mode", `{"mode":"restricted"}`},
	} {
		r := e.do(c.method, c.path, c.body)
		fs := r.fields()
		if r.status != 400 || len(fs) != 1 || fs[0]["pointer"] != "/egress/peer_network" || fs[0]["code"] != api.CodePeerNetworkNotRouted {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
}

func TestPeerRulesNeedASecureOriginAndAPerson(t *testing.T) {
	e, _ := peersEnv(t, "http://192.0.2.7:8460")
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/environments/shop/peers/rules", `{"from":"web","to":"db"}`},
		{"PUT", "/environments/shop/peers/mode", `{"mode":"restricted"}`},
		{"DELETE", "/environments/shop/peers/rules/pr_00000001", ``},
	} {
		var body any
		if c.body != "" {
			body = c.body
		}
		r := e.do(c.method, c.path, body)
		if r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	// Reading is open.
	if r := e.do("GET", "/environments/shop/peers", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

func TestASpecThatTakesTheRoutingAwayIsRefusedWhileThereAreRules(t *testing.T) {
	e, _ := peersEnv(t, "")
	spec := func(level string) map[string]any {
		s := specBody()
		for _, m := range s["machines"].([]any) {
			m.(map[string]any)["egress"] = map[string]any{"isolation": "peers", "peer_network": level}
		}
		return s
	}
	// Nothing to hold: any level.
	if r := e.do("PUT", "/environments/shop", spec("filtered")); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/peers/rules", `{"from":"web","to":"db"}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r := e.do("PUT", "/environments/shop", spec("filtered"))
	fs := r.fields()
	if r.status != 400 && r.status != 422 || len(fs) == 0 || fs[0]["pointer"] != "/machines/0/egress/peer_network" || fs[0]["code"] != api.CodePeerNetworkNotRouted {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("PUT", "/environments/shop", spec("routed")); r.status != 200 {
		t.Errorf("routed stays routed: %d %s", r.status, r.raw)
	}
	// With the rules gone and the mode open it may change.
	for _, x := range e.do("GET", "/environments/shop/peers/rules", nil).body["metadata"].([]any) {
		e.do("DELETE", "/environments/shop/peers/rules/"+x.(map[string]any)["id"].(string), nil)
	}
	if r := e.do("PUT", "/environments/shop", spec("filtered")); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

// A spec that says peer_rules and peer_default: the rules are the Vagrantfile's (listed with their source, not removable), the default restricts, the person
// can't open what the spec closes, `adopt` makes the allow rules theirs, and the list of what was denied answers.
func TestPeerRulesOfASpecThroughTheAPI(t *testing.T) {
	e, host := peersEnv(t, "")
	machine := func(name string, rules []any) map[string]any {
		eg := map[string]any{"isolation": "peers", "peer_network": "routed", "peer_default": "deny"}
		if rules != nil {
			eg["peer_rules"] = rules
		}
		return map[string]any{"name": name, "box": "images:debian/13/cloud", "egress": eg}
	}
	put := func(web, db map[string]any) reply {
		spec := specBody()
		spec["machines"] = []any{web, db}
		return e.do("PUT", "/environments/shop", spec)
	}
	rules := []any{map[string]any{"from": "web", "to": "db", "ports": []any{map[string]any{"from": 5432}}}, map[string]any{"action": "deny", "from": "db", "to": "web"}}
	if r := put(machine("web", rules), machine("db", nil)); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	base := "/environments/shop/peers"
	pol := e.do("GET", base, nil).meta()
	if pol["mode"] != "restricted" || pol["mode_source"] != "vagrantfile" {
		t.Fatalf("%v", pol)
	}
	list := e.do("GET", base+"/rules", nil).body["metadata"].([]any)
	if len(list) != 2 {
		t.Fatalf("%v", list)
	}
	first := list[0].(map[string]any)
	if first["source"] != "vagrantfile" || first["declared_by"] != "web" {
		t.Errorf("%v", first)
	}
	if h := host.held["shop"]; !h.Restricted || len(h.Rules) != 2 {
		t.Errorf("%+v", h)
	}
	if r := e.do("DELETE", base+"/rules/"+first["id"].(string), nil); r.status != 409 || r.meta()["code"] != "rule_from_vagrantfile" {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("PUT", base+"/mode", `{"mode":"open"}`); r.status != 409 || r.meta()["code"] != api.CodeModeFromVagrantfile {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", base+"/denied", nil); r.status != 200 || r.meta()["environment"] != "shop" {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/egress/adopt", nil); r.status != 200 || r.meta()["peer_rules"] != float64(1) {
		t.Errorf("%d %s", r.status, r.raw)
	}
	// The spec's refusals name the key: allow rules need the default, a name that is not a machine.
	web := machine("web", rules)
	web["egress"].(map[string]any)["peer_default"] = nil
	db := machine("db", nil)
	db["egress"].(map[string]any)["peer_default"] = nil
	if r := put(web, db); r.status != 400 || r.fields()[0]["pointer"] != "/machines/0/egress/peer_default" {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r := put(machine("web", []any{map[string]any{"from": "web", "to": "nobody"}}), machine("db", nil)); r.status != 400 || r.fields()[0]["pointer"] != "/machines/0/egress/peer_rules/0/to" {
		t.Errorf("%d %s", r.status, r.raw)
	}
}
