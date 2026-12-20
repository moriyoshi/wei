package vagrantcli

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// An operation is two lines of the change log (it started, it ended), with the operation's id; a volume change is one; both are listed by
// `wei changes`, which filters by kind, and `wei volume log` is the volume lines of the environment.
func TestChangesListsOperationsAndVolumes(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	p.must("volume", "create", "data", "--size", "64MiB", "--member", "web")

	ctx := context.Background()
	all, err := r.cl.Changes(ctx, client.ChangesQuery{Environment: env, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var started, ended int
	for _, e := range all.Entries {
		if e.Kind == api.ChangeOperation && e.Action == "up" {
			if e.Operation == "" || e.ByClass != api.ByPerson || e.Environment != env {
				t.Errorf("an operation entry without its id, class or environment: %+v", e)
			}
			switch e.Outcome {
			case api.OutcomeStarted:
				started++
			case api.OutcomeOK:
				ended++
			}
		}
	}
	if started != 1 || ended != 1 {
		t.Errorf("up should be one entry at its start and one at its end, got %d and %d: %+v", started, ended, all.Entries)
	}

	res := p.must("changes", "--env", env)
	contains(t, "all changes", res.out, "operation/up", "volume/create", "data")
	res = p.must("changes", "--env", env, "--kind", "volume")
	contains(t, "the volume changes", res.out, "volume/create")
	lacks(t, "the volume changes", res.out, "operation/up")
	res = p.must("changes", "--env", env, "--by", "machine")
	contains(t, "nothing a machine did", res.out, "nothing that matches")
	res = p.must("volume", "log")
	contains(t, "the volume log", res.out, "volume/create")
	lacks(t, "the volume log", res.out, "operation/up")

	// the machine filter keeps the entries of one machine of the environment
	res = p.must("changes", "--env", env, "--machine", "web")
	contains(t, "the changes of web", res.out, "operation/up")
	lacks(t, "the changes of web", res.out, "volume/create")
	res = p.must("changes", "--env", env, "--machine", "ghost")
	contains(t, "the changes of a machine that is not there", res.out, "nothing that matches")
	if bad := p.do("changes", "--machine", "web"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "--machine") {
		t.Errorf("a machine without its environment: %d %s %s", bad.code, bad.out, bad.errOut)
	}

	// what is not a kind or a class is refused, naming the flag
	bad := p.do("changes", "--kind", "volumes")
	if bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "--kind") {
		t.Errorf("a kind that does not exist: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	bad = p.do("changes", "--by", "robot")
	if bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "--by") {
		t.Errorf("a class that does not exist: %d %s %s", bad.code, bad.out, bad.errOut)
	}
}

// The API refuses a filter it doesn't know, naming it, and pages with the cursor.
func TestChangesAPIRefusesAndPages(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	ctx := context.Background()
	for name, q := range map[string]client.ChangesQuery{
		"kind":        {Kinds: []string{"nope"}},
		"by":          {By: "nope"},
		"cursor":      {Cursor: "nope"},
		"environment": {Machine: "web"},
		"limit":       {Limit: 100000},
	} {
		if _, err := r.cl.Changes(ctx, q); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	first, err := r.cl.Changes(ctx, client.ChangesQuery{Limit: 1})
	if err != nil || len(first.Entries) != 1 || first.NextCursor == "" {
		t.Fatalf("%+v %v", first, err)
	}
	next, err := r.cl.Changes(ctx, client.ChangesQuery{Limit: 1, Cursor: first.NextCursor})
	if err != nil || len(next.Entries) != 1 || next.Entries[0].ID == first.Entries[0].ID {
		t.Fatalf("%+v %v", next, err)
	}
}
