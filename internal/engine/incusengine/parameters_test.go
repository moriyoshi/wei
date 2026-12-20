package incusengine

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/machine"
)

// demoNeeds is the demo service with a required parameter (zone) and a multi-line one (note).
var demoNeeds = strings.Replace(demoServiceYAML, "parameters:\n", `parameters:
  - { name: zone, required: true, pattern: "^[a-z]{2,8}$", description: Where it runs. }
  - { name: note, default: "", multiline: true, max_length: 200, pattern: "^(?s:.*)$" }
`, 1)

func needsRig(t *testing.T) (*rig, *fakeCreds) {
	t.Helper()
	fc := &fakeCreds{}
	r, _ := catRig(t, catalog.NewSet(loadServiceEntry(t, "demo", demoNeeds)), func(o *Options) { o.Credentials = fc })
	fc.r = r
	return r, fc
}

// A required parameter with no answer refuses the `up` before anything is made, naming each missing parameter as a field of the spec; the
// answer makes the machine, and a machine that exists is not asked again.
func TestARequiredParameterWithNoAnswerRefusesTheUpBeforeAnythingIsMade(t *testing.T) {
	r, fc := needsRig(t)
	r.put("shop", svcMachine("db"), svcMachine("db2", func(m *api.MachineSpec) { m.Parameters = map[string]string{"zone": "east"} }))
	_, err := r.eng.Up(context.Background(), "shop", upReq())
	if err == nil || !strings.Contains(err.Error(), "/machines/0/parameters/zone") || strings.Contains(err.Error(), "/machines/1/") {
		t.Fatalf("%v", err)
	}
	if r.machine("shop", "db").State != api.StateNotCreated || len(fc.reqs) != 0 || len(fc.paramReqs) != 0 {
		t.Errorf("something was made: %v %v", fc.reqs, fc.paramReqs)
	}
	// Naming only the machine that has its answer makes that one.
	r.ok(r.eng.Up(context.Background(), "shop", func() api.ProvisioningRequest { u := upReq(); u.Machines = []api.Name{"db2"}; return u }()))
	if len(fc.paramReqs) != 1 || fc.paramReqs[0].Machine != "db2" || string(fc.paramReqs[0].Files["zone"]) != "east" || string(fc.paramReqs[0].Files["note"]) != "" {
		t.Fatalf("%+v", fc.paramReqs)
	}
	// The answer for the other one, and then none: the machine that exists keeps what it was set up with.
	r.put("shop", svcMachine("db", func(m *api.MachineSpec) { m.Parameters = map[string]string{"zone": "west"} }), svcMachine("db2"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if got := string(fc.files["db-parameters"]["zone"]); got != "west" {
		t.Errorf("db has %q", got)
	}
	if got := string(fc.files["db2-parameters"]["zone"]); got != "east" {
		t.Errorf("db2 has %q: a machine that exists keeps its answers", got)
	}
}

// What a person answers is checked against the declaration, never repeated in the refusal, and a changed answer for a machine that exists
// is refused naming the parameter (apply: refuse).
func TestParametersAreCheckedAndAChangedAnswerIsRefused(t *testing.T) {
	r, fc := needsRig(t)
	put := func(params map[string]string) error {
		_, err := r.eng.PutEnvironment(context.Background(), "shop", api.EnvironmentSpec{ProjectPath: "/p", Machines: []api.MachineSpec{svcMachine("db", func(m *api.MachineSpec) { m.Parameters = params })}})
		return err
	}
	for name, c := range map[string]struct {
		params map[string]string
		want   string
	}{
		"a bad zone":     {map[string]string{"zone": "East-1"}, "/machines/0/parameters/zone"},
		"a long note":    {map[string]string{"zone": "east", "note": strings.Repeat("x", 201)}, "/machines/0/parameters/note"},
		"a control char": {map[string]string{"zone": "east", "note": "a\x07b"}, "/machines/0/parameters/note"},
		"an unknown one": {map[string]string{"zone": "east", "colour": "red"}, "/machines/0/parameters/colour"},
	} {
		err := put(c.params)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if strings.Contains(err.Error(), "East-1") {
			t.Errorf("%s: the value is in the refusal: %v", name, err)
		}
	}
	// A note of several lines is fine for a multi-line parameter, and lands in the volume as it is.
	if err := put(map[string]string{"zone": "east", "note": "one\ntwo\tthree"}); err != nil {
		t.Fatal(err)
	}
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if got := string(fc.files["db-parameters"]["note"]); got != "one\ntwo\tthree" {
		t.Errorf("note: %q", got)
	}
	// Another answer for the machine that exists is refused, naming every parameter that changed.
	if err := put(map[string]string{"zone": "west", "note": "other"}); err != nil {
		t.Fatal(err)
	}
	op := r.wait(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "parameters/note") || !strings.Contains(op.Error, "parameters/zone") || !strings.Contains(op.Error, `"east"`) || !strings.Contains(op.Error, `"west"`) {
		t.Fatalf("%s: %s", op.Status, op.Error)
	}
	if got := string(fc.files["db-parameters"]["zone"]); got != "east" {
		t.Errorf("the volume was changed: %q", got)
	}
	// ... and the machine is not started with them.
	if r.machine("shop", "db").State == api.StateRunning && string(fc.files["db-parameters"]["zone"]) != "east" {
		t.Error("started with another answer")
	}
	_ = machine.KeyService
}

// A machine whose name would make the parameters volume's name too long is refused naming the machine, when its box has parameters.
func TestAMachineNameThatMakesAParametersVolumeTooLongIsRefused(t *testing.T) {
	r, _ := needsRig(t)
	long := strings.Repeat("a", 53)
	_, err := r.eng.PutEnvironment(context.Background(), "shop", api.EnvironmentSpec{ProjectPath: "/p", Machines: []api.MachineSpec{svcMachine(long, func(m *api.MachineSpec) { m.Parameters = map[string]string{"zone": "east"} })}})
	if err == nil || !strings.Contains(err.Error(), "/machines/0/name") {
		t.Fatalf("%v", err)
	}
}
