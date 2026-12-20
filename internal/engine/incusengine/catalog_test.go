package incusengine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/catalog/build"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/isolate/isolatetest"
	"github.com/moriyoshi/wei/internal/machine"
)

// The test language of the fake guests (internal/incus/incustest/agent.go): echo, fail, exit N, sleep D, wait GATE.
func demoYAML(version, script string) string {
	return fmt.Sprintf(`
name: demo
title: Demo
description: A demonstration entry.
licence: MIT
upstream: https://example.org/
versions:
  - version: "%s"
    default: true
type: [container, vm]
base: images:debian/13/cloud
arch: [amd64, arm64]
egress:
  - deb.debian.org:80,443
build:
  - name: install
    run: |
%s
`, version, indent(script))
}

func indent(s string) string {
	var out []string
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		out = append(out, "      "+l)
	}
	return strings.Join(out, "\n")
}

func demoSet(t *testing.T, version, script string) *catalog.Set {
	t.Helper()
	e, ps := catalog.Parse([]byte(demoYAML(version, script)), "demo")
	if e == nil {
		t.Fatalf("the demo entry was refused: %v", ps)
	}
	return catalog.NewSet(e)
}

// buildEgress stands in for the egress service: it keeps what it was told, and reports a machine attached when the engine lists
// it as one that uses the proxy (what the service attaches).
type buildEgress struct {
	mu      sync.Mutex
	eng     *Engine
	rules   map[string][]api.EgressRuleSpec
	allows  int
	forgot  []string
	off     string // why it can't isolate
	refuse  error  // what Allow reports
	stayOff bool   // never attached
}

func (b *buildEgress) Enabled() (bool, string) { return b.off == "", b.off }

func (b *buildEgress) Allow(env, machine string, rules []api.EgressRuleSpec) []error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rules == nil {
		b.rules = map[string][]api.EgressRuleSpec{}
	}
	b.allows++
	if b.refuse != nil {
		return []error{b.refuse}
	}
	b.rules[env+"/"+machine] = rules
	return nil
}

func (b *buildEgress) Attached(env, machine string) (bool, string) {
	if b.stayOff {
		return false, "it did not attach"
	}
	ms, err := b.eng.EgressMachines(context.Background())
	if err != nil {
		return false, err.Error()
	}
	for _, m := range ms {
		if m.Env == env && m.Machine == machine && m.Via == api.EgressProxy && m.Running {
			return true, ""
		}
	}
	return false, "the machine is not isolated"
}

func (b *buildEgress) Forget(env string) {
	b.mu.Lock()
	b.forgot = append(b.forgot, env)
	b.mu.Unlock()
}

func (b *buildEgress) rulesFor(machine string) []api.EgressRuleSpec {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rules[engine.CatalogBuildEnvironment+"/"+machine]
}

func catRig(t *testing.T, set *catalog.Set, mut ...func(*Options)) (*rig, *buildEgress) {
	t.Helper()
	be := &buildEgress{}
	r := newRig(t, func(o *Options) {
		o.Catalog, o.CatalogArch, o.BuildEgress = set, "amd64", be
		for _, f := range mut {
			f(o)
		}
	})
	be.eng = r.eng
	return r, be
}

func catReq(force bool) api.CatalogBoxCreate {
	return api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: "demo"}, Force: force}
}

// buildInstances are the instances of the catalog's builds that Incus has.
func (r *rig) buildInstances() []string {
	r.t.Helper()
	ins, err := r.inc.ListInstancesLight(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, in := range ins {
		if strings.HasPrefix(in.Name, catalogInstancePrefix) {
			out = append(out, in.Name)
		}
	}
	return out
}

func (r *rig) boxNamed(name, version string, typ api.MachineType) (api.Box, bool) {
	r.t.Helper()
	bs, err := r.eng.ListBoxes(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	for _, b := range bs {
		if string(b.Name) == name && b.Version == version && b.Type == typ {
			return b, true
		}
	}
	return api.Box{}, false
}

func TestBuildMakesTheBoxInStagesAndRemovesTheMachine(t *testing.T) {
	r, be := catRig(t, demoSet(t, "1", "echo installing\necho more"))
	op := r.ok(r.eng.CreateCatalogBox(context.Background(), catReq(false)))
	if op.Action != api.ActionBoxCreate {
		t.Fatalf("%+v", op)
	}
	steps := r.steps(op.ID)
	last := -1
	for _, st := range []string{"resolve", "launch", "isolate", "build", "stop", "publish", "cleanup"} {
		i := strings.Index(steps, build.StepPrefix+st)
		if i < 0 || i < last {
			t.Fatalf("stage %s is missing or out of order in:\n%s", st, steps)
		}
		last = i
	}
	if out := r.output(op.ID, "install"); !strings.Contains(out, "installing") || !strings.Contains(out, "more") {
		t.Errorf("the output of the script did not reach the operation: %q", out)
	}
	b, ok := r.boxNamed("wei/demo", "1", api.MachineContainer)
	if !ok || b.Catalog == nil || b.Catalog.Entry != "demo" || len(b.Catalog.RecipeHash) != 64 {
		t.Fatalf("the box: %+v %v", b, ok)
	}
	if left := r.buildInstances(); len(left) != 0 {
		t.Errorf("the build machine was left: %v", left)
	}
	// The box carries what it was built from.
	img, err := r.inc.FindImage(context.Background(), box.LocalAlias("wei/demo", "1", api.MachineContainer), "container")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{box.PropManaged, box.PropCatalog, box.PropCatalogRecipe, box.PropCatalogBase, box.PropCatalogBuild} {
		if img.Properties[k] == "" {
			t.Errorf("the image has no %s: %v", k, img.Properties)
		}
	}
	// The egress service was given exactly the recipe's destinations, and let go of the machine.
	rules := be.rulesFor("demo")
	if len(rules) != 0 {
		// the last call took the rules away again; the first gave them
		t.Errorf("rules were left for the machine: %+v", rules)
	}
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.forgot) == 0 || be.forgot[len(be.forgot)-1] != engine.CatalogBuildEnvironment {
		t.Errorf("the environment of the build was not forgotten: %v", be.forgot)
	}
	// The temporary alias is gone.
	al, _ := r.inc.ListAliases(context.Background())
	for _, a := range al {
		if strings.HasPrefix(a.Name, catalogNewAliasPrefix) {
			t.Errorf("alias %s was left", a.Name)
		}
	}
}

// The box of a build never leaves the host, so it is not worth Incus's default (gzip), which took 27 of the 57 seconds of a PostgreSQL
// build: it is compressed with zstd (8 s and 263 MiB, against 4 s and 891 MiB uncompressed; see JOURNAL.md, 2026-12-28).
func TestBuildPublishesTheBoxWithZstd(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "echo hi"))
	r.ok(r.eng.CreateCatalogBox(context.Background(), catReq(false)))
	img, err := r.inc.FindImage(context.Background(), box.LocalAlias("wei/demo", "1", api.MachineContainer), "container")
	if err != nil {
		t.Fatal(err)
	}
	got, made := r.inc.PublishedCompression(img.Fingerprint)
	if !made || got != "zstd" {
		t.Errorf("the box's image was made with compression %q (made from an instance: %v), want zstd", got, made)
	}
}

// A host without the zstd program (Incus says it can't) still gets its box, stored as it is.
func TestBuildStoresTheBoxAsItIsWhereThereIsNoZstd(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "echo hi"))
	r.inc.SetNoCompressor("zstd")
	r.ok(r.eng.CreateCatalogBox(context.Background(), catReq(false)))
	img, err := r.inc.FindImage(context.Background(), box.LocalAlias("wei/demo", "1", api.MachineContainer), "container")
	if err != nil {
		t.Fatal(err)
	}
	got, made := r.inc.PublishedCompression(img.Fingerprint)
	if !made || got != "none" {
		t.Errorf("the box's image was made with compression %q (made from an instance: %v), want none", got, made)
	}
}

// The machine of a build has no profile and no network card, and the scripts run as one privileged job each, with the entry's
// variables.
func TestBuildMachineHasNoNetworkCard(t *testing.T) {
	gate := "stay"
	r, be := catRig(t, demoSet(t, "1", "wait "+gate))
	ctx := context.Background()
	op, err := r.eng.CreateCatalogBox(ctx, catReq(false))
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the script runs", func() bool { return len(r.world.StartedJobs()) > 0 })
	names := r.buildInstances()
	if len(names) != 1 {
		t.Fatalf("%v", names)
	}
	in, _, err := r.inc.GetInstance(ctx, names[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Profiles) != 0 {
		t.Errorf("profiles %v", in.Profiles)
	}
	for n, d := range in.ExpandedDevices {
		if d["type"] == "nic" {
			t.Errorf("the build machine has a card: %s %v", n, d)
		}
	}
	if in.Config[KeyCatalogBuild] == "" || in.Config["boot.autostart"] != "false" {
		t.Errorf("config %v", in.Config)
	}
	// What the egress service is shown: an isolated machine of its own environment, which isn't an environment of a person.
	ms, err := r.eng.EgressMachines(ctx)
	if err != nil || len(ms) != 1 || ms[0].Env != engine.CatalogBuildEnvironment || ms[0].Machine != "demo" || ms[0].Isolation != api.IsolationAlone || ms[0].Via != api.EgressProxy || !ms[0].Running {
		t.Errorf("%+v %v", ms, err)
	}
	if got := be.rulesFor("demo"); len(got) != 1 || got[0].Host != "deb.debian.org" || len(got[0].Ports) != 2 {
		t.Errorf("the rules of the machine: %+v", got)
	}
	envs, err := r.eng.ListEnvironments(ctx)
	if err != nil || len(envs) != 0 {
		t.Errorf("the build machine shows as an environment: %v %v", envs, err)
	}
	for _, j := range r.world.StartedJobs() {
		_ = j
	}
	r.world.Open(gate)
	if op := r.waitID(op.ID); op.Status != api.OpSucceeded {
		t.Fatalf("%+v", op)
	}
	if ms, _ := r.eng.EgressMachines(ctx); len(ms) != 0 {
		t.Errorf("the machine is still offered to the egress service: %+v", ms)
	}
}

func TestBuiltAlreadyIsNotBuiltAgain(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "echo hi"))
	r.ok(r.eng.CreateCatalogBox(context.Background(), catReq(false)))
	jobs := len(r.world.AllStarts())
	before := r.inc.CallCount("CreateInstance")
	op := r.ok(r.eng.CreateCatalogBox(context.Background(), catReq(false)))
	if got := r.steps(op.ID); !strings.Contains(got, "nothing to do") || strings.Contains(got, build.StepPrefix+"launch") {
		t.Errorf("a cached build says so and makes no machine:\n%s", got)
	}
	if after := r.inc.CallCount("CreateInstance"); after != before || len(r.world.AllStarts()) != jobs {
		t.Errorf("a machine was made or a script run again (%d -> %d instances, %d jobs)", before, after, len(r.world.AllStarts())-jobs)
	}
	steps := strings.Split(strings.TrimSpace(r.steps(op.ID)), "\n")
	if !strings.Contains(steps[len(steps)-1], "nothing to do") {
		t.Errorf("the last step does not say the build was a no-op: %q", steps[len(steps)-1])
	}
	// force builds it again, and the old image is replaced, not kept
	imgs := func() int { l, _ := r.inc.ListImages(context.Background()); return len(l) }
	n := imgs()
	r.ok(r.eng.CreateCatalogBox(context.Background(), catReq(true)))
	if r.inc.CallCount("CreateInstance") != before+1 {
		t.Errorf("force did not build it again")
	}
	if imgs() != n {
		t.Errorf("the replaced image was kept (%d -> %d images)", n, imgs())
	}
}

func TestRecipeChangeMakesTheBoxOutdatedAndABuildReplacesIt(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "echo one"))
	ctx := context.Background()
	r.ok(r.eng.CreateCatalogBox(ctx, catReq(false)))
	list := func(check bool) api.CatalogBox {
		cs, err := r.eng.ListCatalog(ctx, check)
		if err != nil || len(cs) != 1 {
			t.Fatalf("%v %v", cs, err)
		}
		for _, b := range cs[0].Boxes {
			if b.Type == api.MachineContainer {
				return b
			}
		}
		t.Fatal("no container box in the list")
		return api.CatalogBox{}
	}
	if b := list(false); !b.Built || b.Outdated || b.BuiltRecipeHash != b.RecipeHash || b.RecipeHash == "" {
		t.Fatalf("%+v", b)
	}
	// vm is not built
	cs, _ := r.eng.ListCatalog(ctx, false)
	for _, b := range cs[0].Boxes {
		if b.Type == api.MachineVM && (b.Built || b.Outdated) {
			t.Errorf("%+v", b)
		}
	}
	// The recipe changes (the daemon starts with a changed entry).
	r.eng.o.Catalog = demoSet(t, "1", "echo two")
	b := list(false)
	if !b.Built || !b.Outdated || b.BuiltRecipeHash == b.RecipeHash || !strings.Contains(b.Reason, "recipe") {
		t.Fatalf("%+v", b)
	}
	old, _ := r.boxNamed("wei/demo", "1", api.MachineContainer)
	op := r.ok(r.eng.CreateCatalogBox(ctx, catReq(false)))
	if !strings.Contains(r.steps(op.ID), "another recipe") {
		t.Errorf("the build does not say why it builds:\n%s", r.steps(op.ID))
	}
	nb, _ := r.boxNamed("wei/demo", "1", api.MachineContainer)
	if nb.ID == old.ID || list(false).Outdated {
		t.Errorf("the box was not replaced: %+v -> %+v", old, nb)
	}
	// the old image is gone
	if _, err := r.inc.GetImage(ctx, old.ID); err == nil {
		// GetImage takes the full fingerprint; list instead
		imgs, _ := r.inc.ListImages(ctx)
		for _, im := range imgs {
			if boxID(im.Fingerprint) == old.ID {
				t.Errorf("the replaced image is still there")
			}
		}
	}
}

func TestBaseImageChangeIsSeenWithCheckBase(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "echo hi"))
	ctx := context.Background()
	r.ok(r.eng.CreateCatalogBox(ctx, catReq(false)))
	cs, _ := r.eng.ListCatalog(ctx, true)
	if cs[0].Boxes[0].Outdated {
		t.Fatalf("a box built on the newest base image is outdated: %+v", cs[0].Boxes[0])
	}
	// The image server has a newer image behind the base alias now.
	r.inc.SetRemoteImage(box.Remotes["images"].URL, "debian/13/cloud", "container", "fp-newer")
	cs, _ = r.eng.ListCatalog(ctx, false)
	if cs[0].Boxes[0].Outdated {
		t.Errorf("without check_base the image server is not asked")
	}
	cs, _ = r.eng.ListCatalog(ctx, true)
	if !cs[0].Boxes[0].Outdated || !strings.Contains(cs[0].Boxes[0].Reason, "base image") {
		t.Errorf("%+v", cs[0].Boxes[0])
	}
	op := r.ok(r.eng.CreateCatalogBox(ctx, catReq(false)))
	if !strings.Contains(r.steps(op.ID), "newer version") {
		t.Errorf("%s", r.steps(op.ID))
	}
}

func TestFailedScriptLeavesNothing(t *testing.T) {
	r, be := catRig(t, demoSet(t, "1", "echo about to fail\nexit 3"))
	op := r.wait(r.eng.CreateCatalogBox(context.Background(), catReq(false)))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "install") || !strings.Contains(op.Error, "3") || !strings.Contains(op.Error, "build") {
		t.Fatalf("%+v", op)
	}
	if left := r.buildInstances(); len(left) != 0 {
		t.Errorf("the build machine was left: %v", left)
	}
	if _, ok := r.boxNamed("wei/demo", "1", api.MachineContainer); ok {
		t.Errorf("a box was made of a failed build")
	}
	if out := r.output(op.ID, "install"); !strings.Contains(out, "about to fail") {
		t.Errorf("the output of the failing script is not in the operation: %q", out)
	}
	be.mu.Lock()
	n := len(be.forgot)
	be.mu.Unlock()
	if n == 0 {
		t.Errorf("the egress service was not told to forget the machine")
	}
	if ms, _ := r.eng.EgressMachines(context.Background()); len(ms) != 0 {
		t.Errorf("%+v", ms)
	}
	// The next build is not held up by the failed one.
	r.eng.o.Catalog = demoSet(t, "1", "echo fine")
	r.ok(r.eng.CreateCatalogBox(context.Background(), catReq(false)))
}

func TestCancelledBuildLeavesNothing(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "sleep 60s"))
	ctx := context.Background()
	op, err := r.eng.CreateCatalogBox(ctx, catReq(false))
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the script runs", func() bool { return len(r.world.StartedJobs()) > 0 })
	if _, err := r.ops.Cancel(op.ID); err != nil {
		t.Fatal(err)
	}
	done := r.waitID(op.ID)
	if done.Status != api.OpCancelled {
		t.Fatalf("%+v", done)
	}
	if left := r.buildInstances(); len(left) != 0 {
		t.Errorf("the build machine was left: %v", left)
	}
	if _, ok := r.boxNamed("wei/demo", "1", api.MachineContainer); ok {
		t.Errorf("a box was made of a cancelled build")
	}
	// the gate is free again
	r.eng.o.Catalog = demoSet(t, "1", "echo fine")
	r.ok(r.eng.CreateCatalogBox(ctx, catReq(false)))
}

func TestStageTimeLimitFailsTheBuildAndCleansUp(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "sleep 60s"), func(o *Options) {
		o.CatalogLimits = map[build.Stage]time.Duration{build.StageBuild: 300 * time.Millisecond}
	})
	op := r.wait(r.eng.CreateCatalogBox(context.Background(), catReq(false)))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "build") || !strings.Contains(op.Error, "longer") {
		t.Fatalf("%+v", op)
	}
	if left := r.buildInstances(); len(left) != 0 {
		t.Errorf("%v", left)
	}
}

func TestOnlyOneBuildAtATime(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "wait one"))
	ctx := context.Background()
	op, err := r.eng.CreateCatalogBox(ctx, catReq(false))
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.eng.CreateCatalogBox(ctx, catReq(false))
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindConflict {
		t.Fatalf("%v", err)
	}
	r.world.Open("one")
	r.waitID(op.ID)
}

func TestRequestsAreRefusedNamingTheField(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "echo hi"))
	for _, c := range []struct {
		src  api.CatalogSource
		ptr  string
		have string
	}{
		{api.CatalogSource{Name: "nosuch"}, "/catalog/name", "demo"},
		{api.CatalogSource{Name: "demo", Version: "9"}, "/catalog/version", "1"},
		{api.CatalogSource{Name: "demo", Type: "lxc"}, "/catalog/type", "container"},
	} {
		_, err := r.eng.CreateCatalogBox(context.Background(), api.CatalogBoxCreate{Catalog: c.src})
		ee, ok := engine.AsError(err)
		if !ok || ee.Kind != engine.KindInvalid || len(ee.Fields) != 1 || ee.Fields[0].Pointer != c.ptr || !strings.Contains(ee.Fields[0].Reason, c.have) {
			t.Errorf("%+v: %#v", c.src, err)
		}
	}
	if ops := r.ops.List("", 10); len(ops) != 0 {
		t.Errorf("an operation was started: %v", ops)
	}
	// an architecture the entry isn't built for
	r.eng.o.CatalogArch = "riscv64"
	_, err := r.eng.CreateCatalogBox(context.Background(), catReq(false))
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindInvalid || ee.Fields[0].Pointer != "/arch" {
		t.Errorf("%#v", err)
	}
}

// A build is never run without limiting what the machine reaches.
func TestNoIsolationNoBuild(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Catalog, o.CatalogArch = demoSet(t, "1", "echo hi"), "amd64" })
	_, err := r.eng.CreateCatalogBox(context.Background(), catReq(false))
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindUnsupported {
		t.Fatalf("%#v", err)
	}
	r2, be := catRig(t, demoSet(t, "1", "echo hi"))
	be.off = "egress.enabled is off"
	_, err = r2.eng.CreateCatalogBox(context.Background(), catReq(false))
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindUnsupported || !strings.Contains(ee.Message, "egress.enabled") {
		t.Fatalf("%#v", err)
	}
	if got := r2.inc.CallCount("CreateInstance"); got != 0 {
		t.Errorf("a machine was made")
	}
}

func TestRuleTheDaemonCapRefusesFailsTheBuildBeforeAnyScript(t *testing.T) {
	r, be := catRig(t, demoSet(t, "1", "echo hi"))
	be.refuse = errors.New("host deb.debian.org is not allowed by egress.cap")
	op := r.wait(r.eng.CreateCatalogBox(context.Background(), catReq(false)))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "egress.cap") {
		t.Fatalf("%+v", op)
	}
	if n := len(r.world.StartedJobs()); n != 0 {
		t.Errorf("%d scripts ran in a machine that was not isolated", n)
	}
	if left := r.buildInstances(); len(left) != 0 {
		t.Errorf("%v", left)
	}
}

func TestBuildThatNeverAttachesFailsAtIsolate(t *testing.T) {
	r, be := catRig(t, demoSet(t, "1", "echo hi"), func(o *Options) {
		o.CatalogLimits = map[build.Stage]time.Duration{build.StageIsolate: 300 * time.Millisecond}
	})
	be.stayOff = true
	op := r.wait(r.eng.CreateCatalogBox(context.Background(), catReq(false)))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "isolate") || !strings.Contains(op.Error, "did not attach") {
		t.Fatalf("%+v", op)
	}
	if n := len(r.world.StartedJobs()); n != 0 {
		t.Errorf("%d scripts ran in a machine whose proxy is not attached", n)
	}
	if left := r.buildInstances(); len(left) != 0 {
		t.Errorf("%v", left)
	}
}

// A daemon that stopped in the middle of a build leaves a machine, an image and rules behind; the next one removes them, and only
// them.
func TestReclaimRemovesWhatACutShortBuildLeft(t *testing.T) {
	r, be := catRig(t, demoSet(t, "1", "echo hi"))
	ctx := context.Background()
	mk := func(name string, cfg map[string]string) {
		req := iapi.InstancesPost{Name: name, Type: iapi.InstanceTypeContainer}
		req.Config = cfg
		if err := r.inc.CreateInstance(ctx, req, incus.ImageRef{Empty: true}, nil); err != nil {
			t.Fatal(err)
		}
		if err := r.inc.SetState(ctx, name, iapi.InstanceStatePut{Action: "start"}); err != nil {
			t.Fatal(err)
		}
	}
	mk(catalogInstancePrefix+"cafe", map[string]string{KeyCatalogBuild: "cafe"})
	// Named like a build machine but not marked, and marked but not named like one: neither is ours.
	mk(catalogInstancePrefix+"beef", map[string]string{})
	mk("someone-elses", map[string]string{KeyCatalogBuild: "x"})
	// The build got as far as the image: stopped, published under the temporary alias.
	if err := r.inc.SetState(ctx, catalogInstancePrefix+"cafe", iapi.InstanceStatePut{Action: "stop", Force: true}); err != nil {
		t.Fatal(err)
	}
	fp, err := r.inc.PublishInstance(ctx, catalogInstancePrefix+"cafe", catalogNewAliasPrefix+"cafe", map[string]string{box.PropManaged: "true"})
	if err != nil {
		t.Fatal(err)
	}
	r.restart(func(o *Options) { o.Catalog, o.CatalogArch, o.BuildEgress = demoSet(t, "1", "echo hi"), "amd64", be })
	until(t, "the leftovers are removed", func() bool {
		ins, _ := r.inc.ListInstancesLight(ctx)
		for _, in := range ins {
			if in.Name == catalogInstancePrefix+"cafe" {
				return false
			}
		}
		return true
	})
	have := map[string]bool{}
	ins, _ := r.inc.ListInstancesLight(ctx)
	for _, in := range ins {
		have[in.Name] = true
	}
	if !have[catalogInstancePrefix+"beef"] || !have["someone-elses"] {
		t.Errorf("an instance that is not a build machine was removed: %v", have)
	}
	until(t, "the temporary alias and its image are removed", func() bool {
		al, _ := r.inc.ListAliases(ctx)
		for _, a := range al {
			if strings.HasPrefix(a.Name, catalogNewAliasPrefix) {
				return false
			}
		}
		_, err := r.inc.GetImage(ctx, fp)
		return incus.IsNotFound(err)
	})
}

func TestUpBuildsTheBoxOnceAndTheSecondUpDoesNot(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "echo installing"))
	ctx := context.Background()
	spec := func(n string) api.MachineSpec {
		return machineSpec(n, func(m *api.MachineSpec) { m.Box = "wei/demo" })
	}
	r.put("one", spec("a"))
	op := r.ok(r.eng.Up(ctx, "one", upReq()))
	if !strings.Contains(r.steps(op.ID), build.StepPrefix+"build") {
		t.Errorf("the up did not build the box:\n%s", r.steps(op.ID))
	}
	if st := r.machine("one", "a").State; st != api.StateRunning {
		t.Fatalf("%s", st)
	}
	builds := r.inc.CallCount("CreateInstance")
	if _, ok := r.boxNamed("wei/demo", "1", api.MachineContainer); !ok {
		t.Fatal("no box after the up")
	}
	r.put("two", spec("b"))
	op = r.ok(r.eng.Up(ctx, "two", upReq()))
	if strings.Contains(r.steps(op.ID), build.StepPrefix) {
		t.Errorf("the second up built again:\n%s", r.steps(op.ID))
	}
	if got := r.inc.CallCount("CreateInstance") - builds; got != 1 {
		t.Errorf("the second up made %d instances, want its own machine only", got)
	}
	if left := r.buildInstances(); len(left) != 0 {
		t.Errorf("%v", left)
	}
}

func TestUpOfAFailedBuildFailsNamingTheBox(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "exit 1"))
	r.put("one", machineSpec("a", func(m *api.MachineSpec) { m.Box = "wei/demo" }))
	op := r.wait(r.eng.Up(context.Background(), "one", upReq()))
	if op.Status != api.OpFailed || !strings.Contains(op.Error, "wei/demo") {
		t.Fatalf("%+v", op)
	}
	if left := r.buildInstances(); len(left) != 0 {
		t.Errorf("%v", left)
	}
}

func TestUnknownCatalogNamesAreRefusedWithTheNamesThereAre(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "echo hi"))
	spec := api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1000, GID: 1000}, Machines: []api.MachineSpec{
		machineSpec("a"), machineSpec("b", func(m *api.MachineSpec) { m.Box = "wei/nosuch" })}}
	_, err := r.eng.PutEnvironment(context.Background(), "e", spec)
	ee, ok := engine.AsError(err)
	if !ok || ee.Kind != engine.KindInvalid || len(ee.Fields) != 1 || ee.Fields[0].Pointer != "/machines/1/box" || !strings.Contains(ee.Fields[0].Reason, "wei/demo") {
		t.Fatalf("%#v", err)
	}
	// a version the entry doesn't have, and a type
	for box, ptr := range map[string]string{"wei/demo-9": "/machines/0/box"} {
		spec.Machines = []api.MachineSpec{machineSpec("a", func(m *api.MachineSpec) { m.Box = api.BoxName(box) })}
		_, err = r.eng.PutEnvironment(context.Background(), "e", spec)
		ee, ok = engine.AsError(err)
		if !ok || len(ee.Fields) != 1 || ee.Fields[0].Pointer != ptr {
			t.Errorf("%s: %#v", box, err)
		}
	}
	// a good one, by name and by name-version
	for _, b := range []string{"wei/demo", "wei/demo-1"} {
		spec.Machines = []api.MachineSpec{machineSpec("a", func(m *api.MachineSpec) { m.Box = api.BoxName(b) })}
		if _, err := r.eng.PutEnvironment(context.Background(), "e", spec); err != nil {
			t.Errorf("%s: %v", b, err)
		}
	}
}

func TestTheReservedPrefixIsRefusedWherePeopleNameBoxes(t *testing.T) {
	r, _ := catRig(t, demoSet(t, "1", "echo hi"))
	ctx := context.Background()
	_, err := r.eng.AddBox(ctx, api.BoxAdd{Name: "wei/mine", Type: api.MachineContainer, URL: "https://example.org/b.box"})
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindInvalid || ee.Fields[0].Pointer != "/name" {
		t.Errorf("box add: %#v", err)
	}
	r.put("e", machineSpec("a"))
	r.ok(r.eng.Up(ctx, "e", upReq()))
	r.ok(r.eng.Halt(ctx, "e", api.StoppingRequest{}))
	_, err = r.eng.Package(ctx, "e", "a", api.PackageRequest{Box: "wei/mine"})
	if ee, ok := engine.AsError(err); !ok || ee.Kind != engine.KindInvalid {
		t.Errorf("package: %#v", err)
	}
}

func TestMachineSpecsTypeAndBoxAgree(t *testing.T) {
	// An entry that is a container only can't be asked for as a vm.
	e, ps := catalog.Parse([]byte(strings.Replace(demoYAML("1", "echo hi"), "type: [container, vm]", "type: container", 1)), "demo")
	if e == nil {
		t.Fatal(ps)
	}
	r, _ := catRig(t, catalog.NewSet(e))
	spec := api.EnvironmentSpec{ProjectPath: "/p", Owner: api.Owner{UID: 1000, GID: 1000}, Machines: []api.MachineSpec{
		machineSpec("a", func(m *api.MachineSpec) { m.Box, m.Type = "wei/demo", api.MachineVM })}}
	_, err := r.eng.PutEnvironment(context.Background(), "e", spec)
	if ee, ok := engine.AsError(err); !ok || len(ee.Fields) != 1 || ee.Fields[0].Pointer != "/machines/0/type" {
		t.Fatalf("%#v", err)
	}
	_ = machine.KeyEgress
}

// An environment of a person may be called "catalog-build" and have a machine named as an entry of the catalog is. The build machines
// are offered to the egress service in a daemon-owned environment, which no person can name, so both are there at once, each reaches its
// own agent, and the end of the build lets go of the build's environment only.
func TestAnEnvironmentCalledCatalogBuildKeepsItsEgressAcrossABuild(t *testing.T) {
	const person = "catalog-build"
	gate := "stay-owned"
	r, be := catRig(t, demoSet(t, "1", "wait "+gate), func(o *Options) { o.Isolator = isolatetest.New() })
	ctx := context.Background()
	r.put(person, proxyMachine("demo"))
	r.ok(r.eng.Up(ctx, person, upReq()))
	own := r.machine(person, "demo").Instance

	op, err := r.eng.CreateCatalogBox(ctx, catReq(false))
	if err != nil {
		t.Fatal(err)
	}
	until(t, "the script runs", func() bool { return len(r.world.StartedJobs()) > 0 })
	builds := r.buildInstances()
	if len(builds) != 1 {
		t.Fatalf("%v", builds)
	}
	ms, err := r.eng.EgressMachines(ctx)
	if err != nil || len(ms) != 2 {
		t.Fatalf("%+v %v", ms, err)
	}
	if ms[0].Env == ms[1].Env || ms[0].Machine != "demo" || ms[1].Machine != "demo" {
		t.Errorf("a person's environment and the build share a name: %+v", ms)
	}
	var seenPerson, seenBuild bool
	for _, m := range ms {
		if m.Env == person {
			seenPerson = true
		} else if m.Env == engine.CatalogBuildEnvironment {
			seenBuild = true
		} else {
			t.Errorf("an environment nobody named: %+v", m)
		}
	}
	if !seenPerson || !seenBuild {
		t.Errorf("a machine is missing: %+v", ms)
	}
	if api.ValidName(engine.CatalogBuildEnvironment) {
		t.Errorf("%q is a name that a person can give", engine.CatalogBuildEnvironment)
	}

	// Each reaches its own agent.
	sess, _, err := r.eng.EgressAttach(ctx, person, "demo", agentapi.EgressProxy{Port: 3200})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if r.world.EgressConfig(own) == nil || r.world.EgressConfig(builds[0]) != nil {
		t.Errorf("the person's machine was not the one that was reached: own %v build %v", r.world.EgressConfig(own), r.world.EgressConfig(builds[0]))
	}
	sess2, _, err := r.eng.EgressAttach(ctx, engine.CatalogBuildEnvironment, "demo", agentapi.EgressProxy{Port: 3201})
	if err != nil {
		t.Fatal(err)
	}
	defer sess2.Close()
	if p := r.world.EgressConfig(builds[0]); p == nil || p.Port != 3201 {
		t.Errorf("the build machine was not reached: %v", p)
	}
	if p := r.world.EgressConfig(own); p == nil || p.Port != 3200 {
		t.Errorf("the person's machine was told something of the build's: %v", p)
	}

	r.world.Open(gate)
	if op := r.waitID(op.ID); op.Status != api.OpSucceeded {
		t.Fatalf("%+v", op)
	}
	be.mu.Lock()
	for _, env := range be.forgot {
		if env == person {
			t.Errorf("the person's environment was forgotten: %v", be.forgot)
		}
	}
	be.mu.Unlock()
	ms, err = r.eng.EgressMachines(ctx)
	if err != nil || len(ms) != 1 || ms[0].Env != person || ms[0].Machine != "demo" {
		t.Errorf("after the build: %+v %v", ms, err)
	}
	if _, _, err := r.eng.EgressAttach(ctx, person, "demo", agentapi.EgressProxy{Port: 3200}); err != nil {
		t.Errorf("the person's machine lost its egress agent: %v", err)
	}
}
