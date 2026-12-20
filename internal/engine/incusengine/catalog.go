package incusengine

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/catalog/build"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/provisioner"
)

// The boxes of the catalog (internal/catalog, docs/catalog.md) are built here: a temporary machine from the entry's base image,
// with no network card at all, whose only way out is the proxy that its guest agent runs and that the egress service opens for
// the destinations the entry lists and nothing else. The entry's scripts run in it through the guest agent, the machine is stopped
// and published as the box, and the machine is deleted.
//
// The machine is not a machine of any environment: it has no mc, no identity keys, and the engine's cache (which holds only
// machines of environments) never sees it. The egress service learns of it through the registry below (EgressMachines), under
// the environment engine.CatalogBuildEnvironment.

// KeyCatalogBuild is on the instance of a catalog build, with the build's ID as the value. It is what reclaimCatalogBuilds finds
// the leftovers of a daemon that stopped in the middle by, and the only mark an instance has to be removed as such.
const KeyCatalogBuild = product.ConfigKeyPrefix + "catalogbuild"

const (
	// catalogInstancePrefix starts the name of a build machine. Names of machines of environments never start with it (they are
	// <env>-<machine>-<hash>, and these have no hash).
	catalogInstancePrefix = "provision-catalog-"
	// catalogNewAliasPrefix starts the alias a finished image has until the box's own alias is moved to it: the old box stays
	// whole until the new one exists. It isn't the alias of a box (box.IsAlias is false), so nothing lists it as one.
	catalogNewAliasPrefix = "provision-catalog-new/"
)

// catalogEngine is what the engine keeps for the catalog.
type catalogEngine struct {
	gate   build.Gate
	mu     sync.Mutex
	active map[string]*catalogMachine // by instance name
	once   sync.Once                  // reclaimCatalogBuilds
}

// catalogMachine is a build machine as the egress service sees it.
type catalogMachine struct {
	instance, machine, id string
	running               bool
	via                   api.EgressVia
}

func (c *catalogEngine) put(m *catalogMachine) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active == nil {
		c.active = map[string]*catalogMachine{}
	}
	c.active[m.instance] = m
}

func (c *catalogEngine) drop(instance string) {
	c.mu.Lock()
	delete(c.active, instance)
	c.mu.Unlock()
}

func (c *catalogEngine) has(instance string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.active[instance]
	return ok
}

// byMachine finds the build machine that the egress service knows as machine.
func (c *catalogEngine) byMachine(machine string) *catalogMachine {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.active {
		if m.machine == machine {
			return m
		}
	}
	return nil
}

func (c *catalogEngine) list() []catalogMachine {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]catalogMachine, 0, len(c.active))
	for _, m := range c.active {
		out = append(out, *m)
	}
	return out
}

func (c *catalogEngine) set(instance string, f func(*catalogMachine)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.active[instance]; m != nil {
		f(m)
	}
}

// catalogSet is the catalog this engine builds from.
func (e *Engine) catalogSet() *catalog.Set {
	if e.o.Catalog != nil {
		return e.o.Catalog
	}
	return catalog.Builtin()
}

// catalogArch is the architecture of this computer, as the catalog names it.
func (e *Engine) catalogArch() string {
	if e.o.CatalogArch != "" {
		return e.o.CatalogArch
	}
	return runtime.GOARCH
}

func (e *Engine) catalogLimits() map[build.Stage]time.Duration { return e.o.CatalogLimits }

// ---------------------------------------------------------------- the list

// egressText writes a rule as the catalog shows it: host:80,443.
func egressText(r api.EgressRuleSpec) string {
	if len(r.Ports) == 0 {
		return r.Host
	}
	ps := make([]string, len(r.Ports))
	for i, p := range r.Ports {
		ps[i] = strconv.Itoa(p)
	}
	return r.Host + ":" + strings.Join(ps, ",")
}

// CatalogProblems implements engine.Engine.
func (e *Engine) CatalogProblems() []api.CatalogProblem { return e.catalogSet().APIProblems() }

// ListCatalog implements engine.Engine.
func (e *Engine) ListCatalog(ctx context.Context, checkBase bool) ([]api.CatalogEntry, error) {
	entries, err := e.boxEntries(ctx)
	if err != nil {
		return nil, err
	}
	built := map[string]boxEntry{}
	for _, b := range entries {
		if b.Catalog == nil {
			continue
		}
		built[string(b.Name)+"\x00"+b.Version+"\x00"+string(b.Type)] = b
	}
	arch := e.catalogArch()
	out := []api.CatalogEntry{}
	for _, en := range e.catalogSet().Entries() {
		ce := api.CatalogEntry{Name: en.Key(), Box: api.BoxName(en.BoxName()), Title: en.Title, Description: en.Description, Licence: en.Licence,
			Upstream: en.Upstream, Preview: en.Preview, Origin: en.Origin, Types: append([]api.MachineType{}, en.Types...),
			Arch: append([]string{}, en.Arch...), Supported: en.BuildsFor(arch), Egress: []string{}, Versions: []api.CatalogVersion{}, Boxes: []api.CatalogBox{}, Service: en.Describe(), Lifecycle: en.DescribeLifecycle(), Parameters: en.DescribeParameters(), PluginImage: en.PluginImage, SuggestedPlugins: slices.Clone(en.SuggestedPlugins)}
		for _, r := range en.Egress {
			ce.Egress = append(ce.Egress, egressText(r))
		}
		for _, v := range en.Versions {
			ce.Versions = append(ce.Versions, api.CatalogVersion{Version: v.Version, Default: v.Default})
			for _, t := range en.Types {
				cb := api.CatalogBox{Version: v.Version, Type: t}
				plan, perr := en.Plan(v.Version, t, arch)
				if perr != nil {
					cb.Reason = perr.Error()
				} else {
					cb.RecipeHash = plan.RecipeHash
				}
				if have, ok := built[en.BoxName()+"\x00"+v.Version+"\x00"+string(t)]; ok {
					cb.Built, cb.BoxID = true, have.ID
					at := have.AddedAt
					cb.BuiltAt = &at
					cb.BuiltRecipeHash = have.Catalog.RecipeHash
					if plan != nil {
						switch {
						case have.Catalog.RecipeHash != plan.RecipeHash:
							cb.Outdated, cb.Reason = true, "the recipe changed since the box was built"
						case checkBase:
							cb.Outdated, cb.Reason = e.baseChanged(ctx, plan, have)
						}
					}
				}
				ce.Boxes = append(ce.Boxes, cb)
			}
		}
		out = append(out, ce)
	}
	return out, nil
}

// baseChanged asks the image server whether the base image of a built box is still the newest. A server that doesn't answer is
// not an error: the reason says the check was left out.
func (e *Engine) baseChanged(ctx context.Context, plan *catalog.Plan, have boxEntry) (bool, string) {
	ref, ok := baseRef(plan)
	if !ok {
		return false, ""
	}
	fp, err := e.o.Incus.RemoteFingerprint(ctx, ref)
	if err != nil {
		return false, "the image server did not answer, so the base image was not checked"
	}
	if was := have.Props[box.PropCatalogBase]; was != "" && was != fp {
		return true, "the base image " + plan.Base + " has a newer version"
	}
	return false, ""
}

func baseRef(plan *catalog.Plan) (incus.ImageRef, bool) {
	r, _, alias, ok := box.SplitRemote(plan.Base)
	if !ok {
		return incus.ImageRef{}, false
	}
	return incus.ImageRef{Server: r.URL, Protocol: r.Protocol, Alias: alias, Type: box.ImageType(plan.Type)}, true
}

// ---------------------------------------------------------------- the request

// catalogPlan turns a request into what will be built, or the refusal that names the field.
func (e *Engine) catalogPlan(src api.CatalogSource) (*catalog.Plan, error) {
	en, ok := e.catalogSet().Get(src.Name)
	if !ok {
		err := &catalog.UnknownError{Name: catalog.BoxNameOf(src.Name), Known: e.catalogSet().Names()}
		return nil, engine.Invalid(api.FieldErrors{{Pointer: "/catalog/name", Reason: err.Error()}}, "%s", err.Error())
	}
	plan, err := en.Plan(src.Version, src.Type, e.catalogArch())
	if err != nil {
		var fe *catalog.FieldError
		if errors.As(err, &fe) {
			return nil, engine.Invalid(api.FieldErrors{{Pointer: fe.Pointer, Reason: fe.Reason}}, "%s", fe.Error())
		}
		return nil, engine.Invalid(nil, "%s", err.Error())
	}
	return plan, nil
}

// canBuild says whether this daemon can isolate a build machine.
func (e *Engine) canBuild(plan *catalog.Plan) error {
	if e.o.BuildEgress == nil {
		return engine.Unsupported("this daemon has no way to limit what a build machine reaches, and a box of the catalog is never built without it")
	}
	if ok, why := e.o.BuildEgress.Enabled(); !ok {
		return engine.Unsupported("a box of the catalog is built in a machine that reaches only what its recipe lists, and the daemon can't limit a machine's network now: %s", why)
	}
	if plan.Type == api.MachineVM && !e.vmCapable() {
		return engine.Unsupported("this Incus can't run virtual machines (no KVM or no QEMU), which the build of a vm box needs; build it as a container")
	}
	return nil
}

// CreateCatalogBox implements engine.Engine.
func (e *Engine) CreateCatalogBox(ctx context.Context, req api.CatalogBoxCreate) (api.Operation, error) {
	plan, err := e.catalogPlan(req.Catalog)
	if err != nil {
		return api.Operation{}, err
	}
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	if err := e.canBuild(plan); err != nil {
		return api.Operation{}, err
	}
	b := e.newCatalogBuilder(plan, nil)
	op, err := build.Start(e.o.Ops, b, &e.cat.gate, e.catalogLimits(), req, plan, func(_ api.Box, cached bool) {
		if !cached {
			e.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
		}
	})
	if errors.Is(err, build.ErrBusy) {
		return api.Operation{}, engine.Conflict("%s", err.Error())
	}
	return op, err
}

// ---------------------------------------------------------------- up

// catalogRef reads a box name of the catalog as a machine spec means it.
func (e *Engine) catalogRef(spec api.MachineSpec) (catalog.Ref, error) {
	return e.catalogSet().Resolve(string(spec.Box), spec.BoxVersion)
}

// catalogSpecErrors is what checkSpec says of the machines that name a box of the catalog: an unknown name (with the names there
// are), a version or type the entry doesn't have, and an architecture it isn't built for.
func (e *Engine) catalogSpecErrors(i int, m api.MachineSpec) api.FieldErrors {
	mp := fmt.Sprintf("/machines/%d", i)
	ref, err := e.catalogRef(m)
	if err != nil {
		ptr := mp + "/box"
		if m.BoxVersion != "" && !strings.Contains(err.Error(), "is not in the catalog") {
			ptr = mp + "/box_version"
		}
		return api.FieldErrors{{Pointer: ptr, Reason: err.Error()}}
	}
	if ref.Entry.PluginImage != "" {
		return api.FieldErrors{{Pointer: mp + "/box", Reason: catalog.PluginImageRefusal(ref.Entry)}}
	}
	if _, err := ref.Entry.Plan(ref.Version, m.Type, e.catalogArch()); err != nil {
		var fe *catalog.FieldError
		if errors.As(err, &fe) {
			ptr := mp + "/type"
			if fe.Pointer == "/arch" {
				ptr = mp + "/box"
			}
			return api.FieldErrors{{Pointer: ptr, Reason: fe.Reason}}
		}
		return api.FieldErrors{{Pointer: mp + "/box", Reason: err.Error()}}
	}
	return nil
}

// ensureCatalogBox makes sure the box that a machine names exists, building it when it doesn't: a stage of the machine's `up`.
// One build runs at a time; a machine whose box is being built by another operation waits for that build and then finds the box.
func (e *Engine) ensureCatalogBox(ctx context.Context, op *operation.Op, spec api.MachineSpec) error {
	ref, err := e.catalogRef(spec)
	if err != nil {
		return err
	}
	// The name the box has is the entry's, whatever way the spec spelled the version.
	alias := box.LocalAlias(ref.Entry.BoxName(), ref.Version, spec.Type)
	if img, err := e.boxExists(ctx, alias, spec.Type); err != nil {
		return err
	} else if img != nil {
		return nil
	}
	plan, err := ref.Entry.Plan(ref.Version, spec.Type, e.catalogArch())
	if err != nil {
		return err
	}
	if err := e.canBuild(plan); err != nil {
		return err
	}
	op.Step("", fmt.Sprintf("The box %s (%s) is not built yet; building it from the catalog", ref.Entry.BoxName(), ref.Version))
	if !e.cat.gate.TryAcquire() {
		op.Step("", "Another box of the catalog is being built; waiting for it")
		if err := e.cat.gate.Acquire(ctx); err != nil {
			return err
		}
	}
	defer e.cat.gate.Release()
	// The build we waited for may have made it.
	if img, err := e.boxExists(ctx, alias, spec.Type); err != nil {
		return err
	} else if img != nil {
		op.Step("", "The box was built meanwhile")
		return nil
	}
	job := &build.Job{Plan: plan}
	if _, err := build.Run(ctx, e.newCatalogBuilder(plan, nil), job, build.OpReporter{Op: op}, e.catalogLimits()); err != nil {
		return fmt.Errorf("build the box %s from the catalog: %w", ref.Entry.BoxName(), err)
	}
	e.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
	return nil
}

// ---------------------------------------------------------------- the builder

// catalogBuilder is the build.Builder of one build.
type catalogBuilder struct {
	e    *Engine
	plan *catalog.Plan

	id       string // the build's: in the instance's name and key
	inst     string // the build machine's instance name
	machine  string // its name for the egress service
	created  bool   // the instance may exist
	started  bool
	uuid     string
	alias    string // the box's alias
	tmpAlias string // the alias of the finished image until the box's own is moved to it
	imageFP  string // the finished image, set when it was made
	moved    bool   // the box's alias points at the new image
	baseFP   string
	rep      build.Reporter

	agent incus.Agent
	jobs  []string
}

func (e *Engine) newCatalogBuilder(plan *catalog.Plan, _ build.Reporter) *catalogBuilder {
	return &catalogBuilder{e: e, plan: plan, machine: plan.Entry.Name, alias: box.LocalAlias(plan.Entry.BoxName(), plan.Version, plan.Type)}
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", b)
}

// Run implements build.Builder.
func (b *catalogBuilder) Run(ctx context.Context, stage build.Stage, j *build.Job, rep build.Reporter) error {
	b.rep = rep
	switch stage {
	case build.StageResolve:
		return b.resolve(ctx, j, rep)
	case build.StageLaunch:
		return b.launch(ctx, rep)
	case build.StageIsolate:
		return b.isolate(ctx, rep)
	case build.StageBuild:
		return b.runScripts(ctx, rep)
	case build.StageStop:
		return b.stop(ctx, rep)
	case build.StagePublish:
		return b.publish(ctx, j, rep)
	}
	return fmt.Errorf("unknown stage %q", stage)
}

// resolve finds the base image and says whether the box is built already.
func (b *catalogBuilder) resolve(ctx context.Context, j *build.Job, rep build.Reporter) error {
	e := b.e
	ref, ok := baseRef(b.plan)
	if !ok {
		return fmt.Errorf("the base image %q of the entry is not on an image server this daemon knows", b.plan.Base)
	}
	fp, ferr := e.o.Incus.RemoteFingerprint(ctx, ref)
	if ferr == nil {
		b.baseFP = fp
	}
	have, err := e.boxExists(ctx, b.alias, b.plan.Type)
	if err != nil {
		return err
	}
	if have != nil && !j.Force {
		built := have.Properties[box.PropCatalogRecipe]
		switch {
		case built != b.plan.RecipeHash:
			rep.Step(fmt.Sprintf("The box is built from another recipe (%s); building it again", short(built)))
		case ferr == nil && have.Properties[box.PropCatalogBase] != fp:
			rep.Step("The base image " + b.plan.Base + " has a newer version; building the box again")
		default:
			note := ""
			if ferr != nil {
				note = " (the image server did not answer, so the base image was not checked)"
			}
			rep.Step(fmt.Sprintf("%s %s (%s) is built already from this recipe (%s)%s: nothing to do", b.plan.Entry.BoxName(), b.plan.Version, b.plan.Type, catalog.Short(b.plan.RecipeHash), note))
			j.Cached = true
			j.Box = e.boxByAlias(ctx, b.alias)
			return nil
		}
	}
	if ferr != nil {
		return fmt.Errorf("ask the image server for %s: %w", b.plan.Base, wrap(ferr))
	}
	rep.Step(fmt.Sprintf("Base image %s (%s), recipe %s", b.plan.Base, short(fp), catalog.Short(b.plan.RecipeHash)))
	return nil
}

func short(h string) string {
	if h == "" {
		return "none"
	}
	return catalog.Short(h)
}

// boxByAlias is the box that an alias names, as the list shows it.
func (e *Engine) boxByAlias(ctx context.Context, alias string) api.Box {
	name, version, typ, ok := box.ParseAlias(alias)
	if !ok {
		return api.Box{}
	}
	entries, err := e.boxEntries(ctx)
	if err != nil {
		return api.Box{}
	}
	for _, en := range entries {
		if string(en.Name) == name && en.Version == version && en.Type == typ {
			return en.Box
		}
	}
	return api.Box{}
}

// launch makes the machine from the base image, starts it and waits for its guest agent.
func (b *catalogBuilder) launch(ctx context.Context, rep build.Reporter) error {
	e := b.e
	pool, err := e.o.Incus.DefaultPool(ctx)
	if err != nil {
		return fmt.Errorf("find the storage pool: %w", wrap(err))
	}
	b.id = randomHex(5)
	b.inst = catalogInstancePrefix + b.id
	e.cat.put(&catalogMachine{instance: b.inst, machine: b.machine, via: api.EgressNone})
	ref, _ := baseRef(b.plan)
	typ := iapi.InstanceTypeContainer
	if b.plan.Type == api.MachineVM {
		typ = iapi.InstanceTypeVM
	}
	req := iapi.InstancesPost{Name: b.inst, Type: typ}
	// No profile and no network card: the machine has no way out but the proxy of its agent.
	req.Profiles = []string{}
	req.Description = "wei: temporary machine that builds " + b.plan.Entry.BoxName() + "; it is removed when the build ends"
	req.Config = map[string]string{"boot.autostart": "false", KeyCatalogBuild: b.id}
	req.Devices = map[string]map[string]string{"root": {"type": "disk", "path": "/", "pool": pool}}
	rep.Progress("Making the build machine from "+b.plan.Base, -1)
	b.created = true // from here on Cleanup removes it, whatever happens
	err = e.o.Incus.CreateInstance(ctx, req, ref, func(msg string, pct int) {
		if pct >= 0 {
			rep.Progress(msg, pct)
		}
	})
	if err != nil {
		return fmt.Errorf("make the build machine: %w", wrap(err))
	}
	inst, etag, err := e.o.Incus.GetInstance(ctx, b.inst)
	if err != nil {
		return fmt.Errorf("read the build machine: %w", wrap(err))
	}
	for name, d := range inst.ExpandedDevices {
		if d["type"] == "nic" {
			return fmt.Errorf("the build machine has a network card (%q) that it must not have; refusing to run a build in it", name)
		}
	}
	// What Incus made it from: the fingerprint it used, which is the one to remember (its list of the server's images may be a
	// little older than the answer the first stage got).
	if v := inst.Config["volatile.base_image"]; v != "" {
		b.baseFP = v
	}
	b.uuid = inst.Config["volatile.uuid"]
	if b.uuid == "" {
		b.uuid = "created-" + b.id
	}
	if b.plan.Type == api.MachineVM {
		traits := machine.TraitsOfConfig(inst.Config)
		put := inst.Writable()
		changed := false
		if traits.NoSecureBoot && put.Config["security.secureboot"] == "" {
			put.Config["security.secureboot"] = "false"
			changed = true
		}
		if traits.CDROMAgent {
			put.Devices[machine.DevAgent] = map[string]string{"type": "disk", "source": "agent:config"}
			changed = true
		}
		if changed {
			if err := e.o.Incus.UpdateInstance(ctx, b.inst, put, etag); err != nil {
				return fmt.Errorf("set the build machine up: %w", wrap(err))
			}
		}
	}
	rep.Progress("Starting the build machine", -1)
	if err := e.o.Incus.SetState(ctx, b.inst, iapi.InstanceStatePut{Action: "start", Timeout: -1}); err != nil {
		return fmt.Errorf("start the build machine: %w", wrap(err))
	}
	b.started = true
	e.cat.set(b.inst, func(m *catalogMachine) { m.id, m.running = b.uuid, true })
	rep.Progress("Waiting for the build machine to boot", -1)
	// The boot of an image waits for a network that never comes: this ends the wait (the same way as for any isolated machine).
	e.releaseBootWait(ctx, b.inst)
	return b.waitAgent(ctx)
}

// waitAgent installs the guest agent in the machine (through Incus, which needs no network) and waits until it answers.
func (b *catalogBuilder) waitAgent(ctx context.Context) error {
	e := b.e
	var last error
	for {
		a, _, err := e.o.Agents.Ensure(ctx, b.inst)
		if err == nil {
			b.agent = a
			return nil
		}
		last = err
		select {
		case <-ctx.Done():
			if last != nil {
				return fmt.Errorf("the guest agent of the build machine did not start (%v)", last)
			}
			return context.Cause(ctx)
		case <-time.After(max(e.o.PollInterval, 100*time.Millisecond)):
		}
	}
}

// isolate gives the machine its way out: the destinations of the entry, through the proxy of its agent, and waits until the
// proxy is attached.
func (b *catalogBuilder) isolate(ctx context.Context, rep build.Reporter) error {
	e := b.e
	be := e.o.BuildEgress
	if be == nil {
		return errors.New("no egress service to limit the build machine with")
	}
	// The machine is the egress service's from here on: with its rules before it first looks.
	if probs := be.Allow(engine.CatalogBuildEnvironment, b.machine, b.plan.Egress); len(probs) > 0 {
		return fmt.Errorf("the daemon's limits on egress don't let the build have what the recipe lists: %w", errors.Join(probs...))
	}
	e.cat.set(b.inst, func(m *catalogMachine) { m.via = api.EgressProxy })
	var hosts []string
	for _, r := range b.plan.Egress {
		hosts = append(hosts, egressText(r))
	}
	if len(hosts) == 0 {
		rep.Step("The build machine reaches nothing")
	} else {
		rep.Step("The build machine reaches only " + strings.Join(hosts, ", "))
	}
	var reason string
	for {
		ok, why := be.Attached(engine.CatalogBuildEnvironment, b.machine)
		if ok {
			return nil
		}
		reason = why
		select {
		case <-ctx.Done():
			if reason == "" {
				reason = "it did not attach in time"
			}
			return fmt.Errorf("the proxy of the build machine is not attached: %s", reason)
		case <-time.After(max(e.o.PollInterval, 50*time.Millisecond)):
		}
	}
}

// stepName is the label of a script's output.
func stepName(i int, s catalog.PlanStep) string {
	if s.Name != "" {
		return s.Name
	}
	return fmt.Sprintf("step%d", i+1)
}

// runScripts runs the downloads and the scripts, then takes the proxy out of the machine and cleans it.
func (b *catalogBuilder) runScripts(ctx context.Context, rep build.Reporter) error {
	e := b.e
	runner := &provisioner.Runner{Agent: b.agent, Shutdown: func() bool { return e.shutdown.Load() || operation.Stopping(ctx) }}
	run := func(name, script string, env map[string]string) error {
		sh := api.NewShellProvisioner(api.ProvisionerName(name), script)
		sh.Env = env
		sh.Privileged = true
		rep.Step("Running " + name)
		res := runner.Run(ctx, provisioner.Task{Spec: api.ProvisionerSpec{Shell: &sh}, Machine: b.machine, Operation: b.id}, buildOutput{rep})
		b.jobs = append(b.jobs, res.Jobs...)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if res.Err != nil || res.Status != api.ProvSucceeded {
			if res.ExitCode != nil {
				return fmt.Errorf("%s failed (exit status %d)", name, *res.ExitCode)
			}
			if res.Err != nil {
				return fmt.Errorf("%s failed: %w", name, res.Err)
			}
			return fmt.Errorf("%s failed (%s)", name, res.Status)
		}
		return nil
	}
	defer func() {
		runner.Cleanup(ctx, b.jobs)
		b.jobs = nil
	}()
	if len(b.plan.Downloads) > 0 {
		if err := run("fetch", b.plan.DownloadScript(), b.plan.Env(catalog.PlanStep{})); err != nil {
			return err
		}
	}
	for i, s := range b.plan.Steps {
		if err := run(stepName(i, s), string(s.Script), b.plan.Env(s)); err != nil {
			return err
		}
	}
	// The hooks of the box go into the image: the box carries its own scripts, and the daemon never sends script text to a machine.
	if err := b.putHooks(ctx, rep); err != nil {
		return err
	}
	// What isolation put in the machine goes out before the image is made.
	if err := b.removeProxy(ctx, rep); err != nil {
		return err
	}
	return run("finish", catalog.FinishScript+"\n"+verifyClean, nil)
}

// putHooks copies the hook scripts of the entry into the build machine's HooksDir (root, directory 0755, files 0700), through the agent
// and not through a shell: the text is never part of a command line or a heredoc.
func (b *catalogBuilder) putHooks(ctx context.Context, rep build.Reporter) error {
	if len(b.plan.Hooks) == 0 {
		return nil
	}
	tarball, err := catalog.HooksArchive(b.plan.Hooks)
	if err != nil {
		return err
	}
	var names []string
	for _, h := range b.plan.Hooks {
		names = append(names, h.Script)
	}
	rep.Step("Putting the hooks into the box (" + agentapi.HooksDir + ": " + strings.Join(names, ", ") + ")")
	if _, err := b.agent.PutFiles(ctx, agentapi.FilesQuery{Dest: agentapi.HooksDir, Kind: agentapi.KindDir, Contents: true}, bytes.NewReader(tarball)); err != nil {
		return fmt.Errorf("put the hooks into the build machine: %w", err)
	}
	return nil
}

// verifyClean fails the build when something of the proxy settings is left in the machine: the image would carry a proxy that
// nobody listens on.
const verifyClean = `if grep -rIl 'wei-egress' /etc 2>/dev/null | grep -q .; then echo "settings of the egress proxy are left in /etc:" >&2; grep -rIl 'wei-egress' /etc >&2; exit 1; fi`

// removeProxy takes the proxy out of the machine: the egress service is told the machine doesn't use one any more (it lets go and
// has the agent put the settings back), and the agent is asked as well, so that the machine is clean however that goes.
func (b *catalogBuilder) removeProxy(ctx context.Context, rep build.Reporter) error {
	e := b.e
	be := e.o.BuildEgress
	rep.Step("Taking the proxy out of the build machine")
	e.cat.set(b.inst, func(m *catalogMachine) { m.via = api.EgressNone })
	be.Allow(engine.CatalogBuildEnvironment, b.machine, nil) // also has the service look again now
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if ok, _ := be.Attached(engine.CatalogBuildEnvironment, b.machine); !ok {
			break
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(max(e.o.PollInterval, 50*time.Millisecond)):
		}
	}
	if err := e.EgressDetach(ctx, engine.CatalogBuildEnvironment, b.machine); err != nil {
		return fmt.Errorf("take the proxy settings out of the build machine: %w", err)
	}
	return nil
}

// buildOutput carries what the scripts print to the operation.
type buildOutput struct{ rep build.Reporter }

func (o buildOutput) Step(message string) { o.rep.Step(message) }
func (o buildOutput) Write(prov string, stream api.OutputStream, data []byte) {
	o.rep.Output(prov, stream, data)
}

// stop stops the machine; it is no longer the egress service's.
func (b *catalogBuilder) stop(ctx context.Context, rep build.Reporter) error {
	e := b.e
	rep.Step("Stopping the build machine")
	b.leaveEgress()
	e.o.Agents.Forget(b.inst)
	secs := max(int(e.o.StopTimeout/time.Second), 1)
	err := e.o.Incus.SetState(ctx, b.inst, iapi.InstanceStatePut{Action: "stop", Timeout: secs})
	if err != nil && ctx.Err() == nil && !incus.IsUnavailable(err) {
		rep.Step(fmt.Sprintf("The machine did not shut down cleanly (%v); forcing it off", err))
		err = e.o.Incus.SetState(ctx, b.inst, iapi.InstanceStatePut{Action: "stop", Force: true})
	}
	if err != nil {
		return fmt.Errorf("stop the build machine: %w", wrap(err))
	}
	b.started = false
	return nil
}

// leaveEgress ends what the egress service knows of the machine.
func (b *catalogBuilder) leaveEgress() {
	e := b.e
	e.cat.drop(b.inst)
	if be := e.o.BuildEgress; be != nil {
		be.Forget(engine.CatalogBuildEnvironment)
	}
}

// publish makes the image and gives the box its name. The box that was there is replaced only when the new image exists.
func (b *catalogBuilder) publish(ctx context.Context, j *build.Job, rep build.Reporter) error {
	e := b.e
	props := box.Props(b.plan.Entry.BoxName(), b.plan.Version)
	props["description"] = b.plan.Entry.Title
	props[box.PropCatalog] = b.plan.Entry.Key()
	props[box.PropCatalogRecipe] = b.plan.RecipeHash
	props[box.PropCatalogBase] = b.baseFP
	props[box.PropCatalogBuild] = catalog.BuildHash(b.plan.RecipeHash, b.baseFP)
	if b.plan.Entry.PluginImage != "" {
		props[box.PropPluginImage] = b.plan.Entry.PluginImage
	}
	b.tmpAlias = catalogNewAliasPrefix + b.id
	rep.Progress("Making the image", -1)
	fp, err := e.o.Incus.PublishInstance(ctx, b.inst, b.tmpAlias, props, incus.PublishWithZstd())
	if err != nil {
		b.imageFP = fp
		return fmt.Errorf("publish the image: %w", wrap(err))
	}
	b.imageFP = fp
	if err := e.releaseBox(context.WithoutCancel(ctx), b.alias); err != nil {
		return fmt.Errorf("replace the box that was there: %w", err)
	}
	if err := e.o.Incus.CreateAlias(context.WithoutCancel(ctx), b.alias, fp, box.ImageType(b.plan.Type), ""); err != nil {
		return fmt.Errorf("name the box: %w", wrap(err))
	}
	b.moved = true
	rep.Step(fmt.Sprintf("Built %s %s (%s), image %s", b.plan.Entry.BoxName(), b.plan.Version, b.plan.Type, boxID(fp)))
	j.Box = e.boxByAlias(ctx, b.alias)
	return nil
}

// Cleanup implements build.Builder.
func (b *catalogBuilder) Cleanup(ctx context.Context, j *build.Job, o build.Outcome) {
	e := b.e
	log := e.log.With("build", b.id, "instance", b.inst)
	b.leaveEgress()
	if b.agent != nil && len(b.jobs) > 0 {
		(&provisioner.Runner{Agent: b.agent}).Cleanup(ctx, b.jobs)
	}
	if b.tmpAlias != "" {
		if err := e.o.Incus.DeleteAlias(ctx, b.tmpAlias); err != nil && !incus.IsNotFound(err) {
			log.Warn("couldn't remove the temporary alias of a catalog image", "alias", b.tmpAlias, "error", err)
		}
		if b.imageFP != "" && (o.Err != nil && !b.moved) {
			// A build that failed after the image was made: nothing wants it.
			if err := e.deleteImageIfOurs(ctx, b.imageFP); err != nil {
				log.Warn("couldn't remove the image of a failed catalog build", "error", err)
			}
		}
	}
	if b.created {
		e.o.Agents.Forget(b.inst)
		if err := e.removeBuildInstance(ctx, b.inst); err != nil {
			log.Warn("couldn't remove the build machine of the catalog", "error", err)
		}
	}
}

// removeBuildInstance stops (forcing) and deletes a build machine, and does nothing to any other instance: the instance must
// carry the marker of a catalog build.
func (e *Engine) removeBuildInstance(ctx context.Context, name string) error {
	if !strings.HasPrefix(name, catalogInstancePrefix) {
		return fmt.Errorf("%q is not a build machine of the catalog", name)
	}
	in, _, err := e.o.Incus.GetInstanceLight(ctx, name)
	if err != nil {
		if incus.IsNotFound(err) {
			return nil
		}
		return wrap(err)
	}
	if in.Config[KeyCatalogBuild] == "" {
		return fmt.Errorf("instance %q is not one that a catalog build made; leaving it alone", name)
	}
	if in.StatusCode != iapi.Stopped {
		if err := e.o.Incus.SetState(ctx, name, iapi.InstanceStatePut{Action: "stop", Force: true}); err != nil && !incus.IsNotFound(err) {
			return wrap(err)
		}
	}
	if err := e.o.Incus.DeleteInstance(ctx, name); err != nil && !incus.IsNotFound(err) {
		return wrap(err)
	}
	return nil
}

// ---------------------------------------------------------------- leftovers

// reclaimCatalogBuilds removes what a build that a restart cut short left: the machine, an image that was made and not named, and
// what the egress service was told. Once per run of the daemon, when Incus first answers.
func (e *Engine) reclaimCatalogBuilds() {
	e.cat.once.Do(func() {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			ctx, cancel := context.WithTimeout(e.ctx, 5*time.Minute)
			defer cancel()
			e.reclaimCatalog(ctx)
		}()
	})
}

func (e *Engine) reclaimCatalog(ctx context.Context) {
	insts, err := e.o.Incus.ListInstancesLight(ctx)
	if err != nil {
		e.log.Warn("couldn't look for catalog builds that a restart cut short", "error", err)
		return
	}
	for _, in := range insts {
		if in.Config[KeyCatalogBuild] == "" || !strings.HasPrefix(in.Name, catalogInstancePrefix) || e.cat.has(in.Name) {
			continue
		}
		e.log.Info("removing the machine of a catalog build that was cut short", "instance", in.Name)
		if err := e.removeBuildInstance(ctx, in.Name); err != nil {
			e.log.Warn("couldn't remove the machine of a catalog build", "instance", in.Name, "error", err)
		}
	}
	aliases, err := e.o.Incus.ListAliases(ctx)
	if err != nil {
		return
	}
	sort.Slice(aliases, func(i, j int) bool { return aliases[i].Name < aliases[j].Name })
	for _, a := range aliases {
		if !strings.HasPrefix(a.Name, catalogNewAliasPrefix) || e.cat.has(catalogInstancePrefix+strings.TrimPrefix(a.Name, catalogNewAliasPrefix)) {
			continue
		}
		_ = e.o.Incus.DeleteAlias(ctx, a.Name)
		if err := e.deleteImageIfOurs(ctx, a.Target); err != nil {
			e.log.Warn("couldn't remove an image of a catalog build that was cut short", "error", err)
		}
	}
	if be := e.o.BuildEgress; be != nil {
		be.Forget(engine.CatalogBuildEnvironment)
	}
}
