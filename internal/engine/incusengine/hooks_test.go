package incusengine

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/machine"
)

// What the build puts in the image: the entry's hook scripts, in the hooks directory, as root's files that nobody else reads, before the
// proxy is taken out and the image is made. The daemon sends no script text to a machine afterwards.
func TestTheBuildPutsTheEntrysHooksIntoTheImage(t *testing.T) {
	r, _ := svcRig(t)
	op := r.ok(r.eng.CreateCatalogBox(context.Background(), api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: "demo"}}))
	puts := r.world.FilesTo(agentapi.HooksDir)
	if len(puts) != 1 || puts[0].Query.Kind != agentapi.KindDir || !puts[0].Query.Contents {
		t.Fatalf("%+v", puts)
	}
	tr := tar.NewReader(bytes.NewReader(puts[0].Tar))
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimPrefix(h.Name, "./") == "first-start.sh" {
			b, _ := io.ReadAll(tr)
			found = string(b) == demoHook && h.Mode == 0o700 && h.Uid == 0
		}
	}
	if !found {
		t.Errorf("the image does not get the script as root's 0700 file")
	}
	steps := r.steps(op.ID)
	put, proxy := strings.Index(steps, "Putting the hooks into the box"), strings.Index(steps, "cleanup")
	if put < 0 || proxy < 0 || put > proxy {
		t.Errorf("the hooks are put in before the image is made:\n%s", steps)
	}
	if !strings.Contains(steps, agentapi.HooksDir) || !strings.Contains(steps, "first-start.sh") {
		t.Errorf("the step does not say where:\n%s", steps)
	}
}

// Moving a script into the image makes a changed script another box: the built box is outdated, and a build replaces it.
func TestAChangedHookScriptMakesTheBuiltBoxOutdated(t *testing.T) {
	r, _ := svcRig(t)
	ctx := context.Background()
	r.ok(r.eng.CreateCatalogBox(ctx, api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: "demo"}}))
	outdated := func() bool {
		cs, err := r.eng.ListCatalog(ctx, false)
		if err != nil || len(cs) != 1 {
			t.Fatalf("%v %v", cs, err)
		}
		for _, b := range cs[0].Boxes {
			if b.Type == api.MachineContainer {
				if !b.Built {
					t.Fatal("not built")
				}
				return b.Outdated
			}
		}
		return false
	}
	if outdated() {
		t.Fatal("a box that was just built is outdated")
	}
	fsys := fstest.MapFS{"demo/entry.yaml": {Data: []byte(demoServiceYAML)}, "demo/first-start.sh": {Data: []byte(demoHook + "echo and one more thing\n")}}
	es, ps := catalog.Load(fsys, "test")
	if len(es) != 1 {
		t.Fatalf("%v", ps)
	}
	r.eng.o.Catalog = catalog.NewSet(es[0])
	if !outdated() {
		t.Error("the box of a recipe whose hook script changed is not outdated")
	}
}

// A hook that exits with status 3 refused, and nothing was changed: the `up` fails saying it was the box's refusal and why, the change log
// says refused (not failed), and the machine is not marked set up, so the next `up` runs it again.
func TestARefusedFirstStartFailsTheUpNamingTheReasonAndTheNextUpTriesAgain(t *testing.T) {
	r, _ := svcRig(t)
	inst := machine.InstanceName("shop", "db")
	r.world.RefuseFirstStart(inst, "the group vagrant does not exist")
	r.put("shop", svcMachine("db"))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "refused") || !strings.Contains(op.Error, "status 3") || !strings.Contains(op.Error, "the group vagrant does not exist") || !strings.Contains(op.Error, "nothing was changed") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	var refused, failed bool
	for _, c := range r.serviceChanges() {
		refused = refused || c.Action == api.ChangeServiceFirstBoot && c.Outcome == api.OutcomeRefused
		failed = failed || c.Action == api.ChangeServiceFirstBoot && c.Outcome == api.OutcomeFailed
	}
	if !refused || failed {
		t.Errorf("the change log must say refused and not failed: %+v", r.serviceChanges())
	}
	i, _ := r.inc.Instance(inst)
	var rec machine.ServiceRecord
	machine.Decode(i.Config, machine.KeyService, &rec)
	if rec.FirstBoot {
		t.Errorf("a refused first start marked the machine set up: %+v", rec)
	}
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if n := r.world.FirstStartRuns(inst); n != 2 {
		t.Errorf("the hook ran %d times, want the refused one and the retry", n)
	}
}

// A hook that fails says its exit status in the failure, and a reason that holds the service's password is cleaned by the daemon too.
func TestAFirstStartFailingWithAnExitStatusSaysSoAndIsCleaned(t *testing.T) {
	r, fc := svcRig(t)
	inst := machine.InstanceName("shop", "db")
	r.world.FailFirstStartWithExit(inst, 7)
	r.put("shop", svcMachine("db"))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "exit status 7") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	pw := fc.password("db-credentials")
	r.world.FailFirstStart(inst, "could not log in with "+pw)
	op = r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || strings.Contains(op.Error, pw) || !strings.Contains(op.Error, api.RedactedValue) {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
}

// What the daemon asks of the agent: the box's hook by name (never its text), the files to wait for, the names of the secret files (never
// their values), the clamped timeout, the names of the parameters that are "changed" at the first start, and the box's version.
func TestTheFirstStartRequestHasNamesAndNumbersOnly(t *testing.T) {
	r, fc := svcRig(t)
	_, inst := upService(t, r, "shop", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"database": "shop"} }))
	reqs := r.world.HookRequests(inst)
	if len(reqs) != 1 {
		t.Fatalf("%+v", reqs)
	}
	h := reqs[0]
	if h.Name != agentapi.HookFirstStart || h.Script != "first-start.sh" || h.TimeoutSeconds != 900 || h.Version != "1" || h.WaitSeconds != firstBootWait {
		t.Errorf("%+v", h)
	}
	if strings.Join(h.SecretKeys, ",") != "password,url" || strings.Join(h.Changed, ",") != "database,user" || h.Running {
		t.Errorf("secret files %v changed %v", h.SecretKeys, h.Changed)
	}
	pw := fc.password("db-credentials")
	for _, v := range []string{h.Name, h.Script, h.CredentialsDir, h.ParametersDir, h.Version, strings.Join(h.SecretKeys, ""), strings.Join(h.Changed, ""), strings.Join(h.Keys, "")} {
		if strings.Contains(v, pw) {
			t.Errorf("the request has the password: %q", v)
		}
	}
}

// A service with parameters on an agent that is older than lifecycle/1 is refused before anything is set up: that agent never knew the
// parameters directory of the request (it would have run the script without $WEI_PARAMETERS_DIR), and it has no lifecycle/1 now.
func TestAnAgentWithoutLifecycleIsRefusedForABoxWithParametersAndNothingRuns(t *testing.T) {
	r, _ := svcRig(t)
	inst := machine.InstanceName("shop", "db")
	r.world.OldLifecycle(true)
	r.put("shop", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"database": "shop"} }))
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "lifecycle/1") || !strings.Contains(op.Error, "agent update") {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	if n := r.world.FirstStartRuns(inst); n != 0 || len(r.world.HookRequests(inst)) != 0 {
		t.Errorf("an agent without lifecycle/1 was asked to run a hook (%d)", n)
	}
}
