package gossip

import (
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

// mcpCall is a call of the plugin as the daemon makes it for an AI agent's tool: the caller kind mcp and the machine it runs in.
func mcpCall(h *handler, machine, target string) (int, string) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", target, nil)
	req.Header.Set("Wei-Caller", api.PluginCallerMCP)
	req.Header.Set("Wei-Machine", machine)
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// What a machine's AI agent reads through its tools is what the machine itself may read: another machine's private notes are not in its status, its
// branches, its log or its diff, and the agent can't compare against a ref of another machine (the diff takes the base of the same machine).
func TestAnAgentsToolsSeeWhatItsMachineSeesAndNothingMore(t *testing.T) {
	r := newRig(t)
	web, db := r.client("web"), r.client("db")
	secret := pushNote(t, web, "refs/wip/private-notes/app/memory", map[string]string{"MEMORY.md": "the password is hunter2\n"})
	pushNote(t, web, "refs/wip/code/app/main", map[string]string{"a.txt": "one\n"})
	pushNote(t, db, "refs/wip/code/app/main", map[string]string{"b.txt": "two\n"})
	h := &handler{repo: r.repo, now: time.Now, name: "gossip.e.wei.internal", leaf: r.leaf, export: NewExport(r.repo, ""), intake: NewIntake(r.repo, nil, "", "")}

	// The branches: db's agent sees both machines' code and not web's private notes; web's agent sees its own private notes.
	code, body := mcpCall(h, "db", "/v1/branches")
	if code != 200 || !strings.Contains(body, `"machine":"web"`) || !strings.Contains(body, `"machine":"db"`) {
		t.Fatalf("%d %s", code, body)
	}
	if strings.Contains(body, "private-notes") || strings.Contains(body, secret[:12]) {
		t.Fatalf("db's agent sees web's private notes: %s", body)
	}
	if _, body := mcpCall(h, "web", "/v1/branches"); !strings.Contains(body, "private-notes") {
		t.Fatalf("web's agent does not see its own private notes: %s", body)
	}
	// A machine that is named by no machine (the daemon did not say) is nobody's: it sees no private notes either.
	if _, body := mcpCall(h, "", "/v1/branches"); strings.Contains(body, "private-notes") {
		t.Fatalf("an unnamed caller sees private notes: %s", body)
	}

	// The filter and the limit.
	_, body = mcpCall(h, "db", "/v1/branches?machine=db")
	var rows struct {
		Branches []branchRow `json:"branches"`
	}
	if err := json.Unmarshal([]byte(body), &rows); err != nil || len(rows.Branches) != 1 || rows.Branches[0].Machine != "db" || len(rows.Branches[0].Commit) != 12 {
		t.Fatalf("%v %s", err, body)
	}
	_, body = mcpCall(h, "db", "/v1/branches?limit=1")
	if err := json.Unmarshal([]byte(body), &rows); err != nil || len(rows.Branches) != 1 || !strings.Contains(body, `"truncated":true`) {
		t.Fatalf("%v %s", err, body)
	}

	// The status is counts, not refs, and has no certificate but its state; a machine filter hides what is not asked for.
	code, body = mcpCall(h, "db", "/v1/status")
	if code != 200 || strings.Contains(body, "refs/wip") || strings.Contains(body, "BEGIN") || !strings.Contains(body, `"certificate"`) {
		t.Fatalf("%d %s", code, body)
	}
	_, body = mcpCall(h, "db", "/v1/status?machine=db")
	if strings.Contains(body, `"web"`) || !strings.Contains(body, `"db"`) {
		t.Fatalf("the filter shows web: %s", body)
	}
	// A person still gets the whole status, with the refs.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/status", nil)
	req.Header.Set("Wei-Caller", api.PluginCallerPerson)
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "refs/wip/code/app/main") {
		t.Fatalf("%s", rec.Body.String())
	}

	// Log and diff: web's private notes are not there for db, whatever the tool asks.
	code, _ = mcpCall(h, "db", "/v1/log?machine=web&ref=refs/wip/private-notes/app/memory")
	if code == 200 {
		t.Fatal("db's agent read the log of web's private notes")
	}
	if code, _ := mcpCall(h, "web", "/v1/log?machine=web&ref=refs/wip/private-notes/app/memory"); code != 200 {
		t.Fatalf("web's agent can't read its own private notes: %d", code)
	}
	// A diff of db's ref against web's private ref: the tool names no second machine, the plugin takes the base as db's own, and web's private ref is not db's.
	code, body = mcpCall(h, "db", "/v1/diff?machine=db&ref=refs/wip/code/app/main&base_machine=web&base_ref=refs/wip/private-notes/app/memory")
	if code == 200 && strings.Contains(body, "hunter2") {
		t.Fatalf("db's agent diffed against web's private notes: %s", body)
	}
	if code == 200 {
		t.Fatalf("the base was not taken as db's own: %d %s", code, body)
	}
	// A diff with no base is the change of the tip (the agent's tool names nothing else); found by the scenario gossip_mcp, where the base was forced to db's own
	// with no ref and the call failed.
	if code, body = mcpCall(h, "db", "/v1/diff?machine=db&ref=refs/wip/code/app/main"); code != 200 {
		t.Fatalf("an agent's diff of a tip with no base: %d %s", code, body)
	}
}

// The status says the URLs the machines use, from the zone's name and the port the daemon says (Wei-Relay-Port, the person's setting): the default when it
// says none, and never a port a machine could not have.
func TestStatusSaysTheMachinesGitUrls(t *testing.T) {
	r := newRig(t)
	h := &handler{repo: r.repo, now: time.Now, name: "gossip.shop.wei.internal", leaf: r.leaf, export: NewExport(r.repo, ""), intake: NewIntake(r.repo, nil, "", "")}
	status := func(port string) api.GossipStatus {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/v1/status", nil)
		req.Header.Set("Wei-Caller", api.PluginCallerPerson)
		if port != "" {
			req.Header.Set("Wei-Relay-Port", port)
		}
		h.ServeHTTP(rec, req)
		var st api.GossipStatus
		if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
			t.Fatalf("%v: %s", err, rec.Body.String())
		}
		return st
	}
	for port, want := range map[string]int{"": 8418, "9000": 9000, "80": 8418, "70000": 8418, "x": 8418} {
		st := status(port)
		if st.Port != want || st.MeURL != "https://gossip.shop.wei.internal:"+strconv.Itoa(want)+"/me.git" || st.AllURL != "https://gossip.shop.wei.internal:"+strconv.Itoa(want)+"/all.git" {
			t.Errorf("port header %q: %+v", port, st)
		}
	}
}
