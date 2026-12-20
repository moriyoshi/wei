package provision_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/rest/provision"
)

// opIDs are the ids of the operations in a GET /operations answer.
func opIDs(r reply) []string {
	var out []string
	list, _ := r.body["metadata"].([]any)
	for _, o := range list {
		out = append(out, o.(map[string]any)["id"].(string))
	}
	return out
}

// GET /operations and GET /changes take `machine` (of `environment`): the filter comes before the limit, so the old operations of
// a machine are listed under more newer ones of other machines than the limit; a machine without its environment, or a name that
// is not one, is refused naming the field.
func TestMachineFilterOfOperationsAndChanges(t *testing.T) {
	log, err := changelog.Open(changelog.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	e := newEnv(t, provision.Socket, func(d *provision.Deps) { d.Changes = log })
	run := func(env string, machines ...string) string {
		t.Helper()
		op, err := e.mgr.Start(operation.Spec{Action: api.ActionUp, Environment: env, Machines: machines,
			Run: func(context.Context, *operation.Op) error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		log.Add(api.ChangeEntry{Environment: env, Kind: api.ChangeOperation, Action: "up", Machines: machines, By: "person", Outcome: api.OutcomeOK, Operation: op.ID})
		// Waited for with a sleep: spinning a fixed number of times ended before the operation had let go of its machines, and the
		// next one was refused as busy.
		for range 10000 {
			if got, _ := e.mgr.Get(op.ID); got.Status != api.OpRunning {
				break
			}
			time.Sleep(time.Millisecond)
		}
		return op.ID
	}
	old := run("shop", "web")
	for range 8 {
		run("shop", "db")
	}

	r := e.do("GET", "/operations?environment=shop&machine=web&limit=3", nil)
	if got := opIDs(r); r.status != 200 || len(got) != 1 || got[0] != old {
		t.Fatalf("operations of web: %d %s", r.status, r.raw)
	}
	r = e.do("GET", "/operations?environment=shop&limit=3", nil)
	if got := opIDs(r); len(got) != 3 {
		t.Fatalf("without the filter the limit applies: %s", r.raw)
	}
	r = e.do("GET", "/operations?environment=shop&machine=nobody", nil)
	if got := opIDs(r); r.status != 200 || len(got) != 0 || !strings.Contains(string(r.raw), `"metadata":[]`) {
		t.Fatalf("a machine without operations: %d %s", r.status, r.raw)
	}
	r = e.do("GET", "/changes?environment=shop&machine=web&limit=2", nil)
	entries, _ := r.meta()["entries"].([]any)
	if r.status != 200 || len(entries) != 1 || entries[0].(map[string]any)["operation"] != old {
		t.Fatalf("changes of web: %d %s", r.status, r.raw)
	}

	for _, c := range []struct{ path, field string }{
		{"/operations?machine=web", "/environment"},
		{"/operations?environment=shop&machine=a/b", "/machine"},
		{"/changes?machine=web", "/environment"},
		{"/changes?environment=shop&machine=a/b", "/machine"},
	} {
		r := e.do("GET", c.path, nil)
		if r.status != 400 || !strings.Contains(string(r.raw), c.field) {
			t.Errorf("%s: %d %s, want a refusal naming %s", c.path, r.status, r.raw, c.field)
		}
	}
}
