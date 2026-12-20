package enginetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/catalog/build"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
)

// The fake's catalog: the real catalog package (entries, plans, hashes, resolution) with a builder that makes nothing. Each stage
// reports, waits for the step delay, and takes a failure set with FailOn(api.ActionBoxCreate, "", "Stage: build").

type fakeCatalog struct {
	mu     sync.Mutex
	gate   build.Gate
	set    *catalog.Set
	arch   string
	base   string            // the fingerprint the base image has now ("" is the default)
	built  map[string]string // box id -> base fingerprint it was built on
	stages []build.Stage
	// cleanups says how each build ended: "" for success, else the message.
	cleanups []string
	// gen counts the builds of each box (by id): a box that is built again is another image, with another fingerprint.
	gen map[string]int
	// check, when set, is asked at the build stage of every build: its error fails the build (no network, for a scenario of the fake target).
	check func(*catalog.Plan) error
}

// SetCatalogBuildCheck makes every build ask fn at its build stage; an error from it is the build's failure (a host with no network).
func (f *Fake) SetCatalogBuildCheck(fn func(*catalog.Plan) error) {
	f.cat.mu.Lock()
	f.cat.check = fn
	f.cat.mu.Unlock()
}

// CatalogPluginBox describes the box of a plugin's image entry as the fake has it, for the plugin service's checks: Built is false when it is not
// built. The fingerprint changes with each build of the box. The image is a good one: a container, for this architecture, marked, with no profile.
func (f *Fake) CatalogPluginBox(entry string) (engine.PluginBox, error) {
	en, ok := f.catalogSet().Get(entry)
	if !ok || en.PluginImage == "" {
		return engine.PluginBox{}, engine.NotFound("%q is not the image of a plugin in the built-in catalog", entry)
	}
	have, ok := f.catalogBox(en.BoxName(), en.Default().Version, api.MachineContainer)
	if !ok || have.Catalog == nil {
		return engine.PluginBox{}, nil
	}
	f.cat.mu.Lock()
	gen := f.cat.gen[have.ID]
	f.cat.mu.Unlock()
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s/%d", have.ID, gen)))
	arch := "x86_64"
	if f.catalogArch() == "arm64" {
		arch = "aarch64"
	}
	return engine.PluginBox{Built: true, Image: imagecheck.Image{Fingerprint: hex.EncodeToString(sum[:]), Type: "container", Architecture: arch,
		Properties: map[string]string{imagecheck.PropPluginImage: en.PluginImage, imagecheck.PropRecipe: have.Catalog.RecipeHash}, Profiles: []string{"default"}}}, nil
}

// BuildCatalogBox builds the box of an entry and waits for the operation, as the plugin service asks for it.
func (f *Fake) BuildCatalogBox(ctx context.Context, entry string) error {
	op, err := f.CreateCatalogBox(ctx, api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: entry}})
	if err != nil {
		return err
	}
	for {
		got, gerr := f.mgr.Get(op.ID)
		if gerr == nil && got.Status != api.OpRunning {
			if got.Status != api.OpSucceeded {
				return fmt.Errorf("the build of %s did not succeed: %s", entry, got.Error)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			_, _ = f.mgr.Cancel(op.ID)
			return context.Cause(ctx)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (f *Fake) catalogSet() *catalog.Set {
	f.cat.mu.Lock()
	defer f.cat.mu.Unlock()
	if f.cat.set == nil {
		f.cat.set = catalog.Builtin()
	}
	return f.cat.set
}

func (f *Fake) catalogArch() string {
	f.cat.mu.Lock()
	defer f.cat.mu.Unlock()
	if f.cat.arch == "" {
		return "amd64"
	}
	return f.cat.arch
}

// SetCatalog replaces the catalog the fake builds from (default: the built-in one).
func (f *Fake) SetCatalog(s *catalog.Set) {
	f.cat.mu.Lock()
	f.cat.set = s
	f.cat.mu.Unlock()
}

// SetCatalogArch sets the architecture the fake builds for (default amd64).
func (f *Fake) SetCatalogArch(a string) {
	f.cat.mu.Lock()
	f.cat.arch = a
	f.cat.mu.Unlock()
}

// SetCatalogBaseImage says that the base images of the catalog's entries are another image now: the boxes built on the old one
// are outdated for `check_base` and are built again.
func (f *Fake) SetCatalogBaseImage(fp string) {
	f.cat.mu.Lock()
	f.cat.base = fp
	f.cat.mu.Unlock()
}

func (f *Fake) baseFP() string {
	f.cat.mu.Lock()
	defer f.cat.mu.Unlock()
	if f.cat.base == "" {
		return "fake-base-1"
	}
	return f.cat.base
}

// CatalogStages lists the stages the fake builds ran, in order, over all builds.
func (f *Fake) CatalogStages() []build.Stage {
	f.cat.mu.Lock()
	defer f.cat.mu.Unlock()
	return append([]build.Stage{}, f.cat.stages...)
}

// CatalogCleanups says how the builds ended, one entry each ("" for success).
func (f *Fake) CatalogCleanups() []string {
	f.cat.mu.Lock()
	defer f.cat.mu.Unlock()
	return append([]string{}, f.cat.cleanups...)
}

func (f *Fake) catalogBoxID(name, version string, t api.MachineType) string {
	sum := sha256.Sum256([]byte(name + string(t) + version))
	return hex.EncodeToString(sum[:])[:12]
}

func (f *Fake) catalogBox(name, version string, t api.MachineType) (api.Box, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.boxes {
		if string(b.Name) == name && b.Version == version && b.Type == t {
			return b, true
		}
	}
	return api.Box{}, false
}

// ListCatalog implements engine.Engine.
// CatalogProblems implements engine.Engine.
func (f *Fake) CatalogProblems() []api.CatalogProblem { return f.catalogSet().APIProblems() }

func (f *Fake) ListCatalog(ctx context.Context, checkBase bool) ([]api.CatalogEntry, error) {
	arch := f.catalogArch()
	base := f.baseFP()
	out := []api.CatalogEntry{}
	for _, en := range f.catalogSet().Entries() {
		ce := api.CatalogEntry{Name: en.Key(), Box: api.BoxName(en.BoxName()), Title: en.Title, Description: en.Description, Licence: en.Licence,
			Upstream: en.Upstream, Preview: en.Preview, Origin: en.Origin, Types: append([]api.MachineType{}, en.Types...),
			Arch: append([]string{}, en.Arch...), Supported: en.BuildsFor(arch), Egress: []string{}, Versions: []api.CatalogVersion{}, Boxes: []api.CatalogBox{}, Service: en.Describe(), Lifecycle: en.DescribeLifecycle(), Parameters: en.DescribeParameters(), PluginImage: en.PluginImage, SuggestedPlugins: slices.Clone(en.SuggestedPlugins)}
		for _, r := range en.Egress {
			s := r.Host
			if len(r.Ports) > 0 {
				ps := make([]string, len(r.Ports))
				for i, p := range r.Ports {
					ps[i] = strconv.Itoa(p)
				}
				s += ":" + strings.Join(ps, ",")
			}
			ce.Egress = append(ce.Egress, s)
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
				if have, ok := f.catalogBox(en.BoxName(), v.Version, t); ok && have.Catalog != nil {
					at := have.AddedAt
					cb.Built, cb.BoxID, cb.BuiltAt, cb.BuiltRecipeHash = true, have.ID, &at, have.Catalog.RecipeHash
					if plan != nil {
						f.cat.mu.Lock()
						was := f.cat.built[have.ID]
						f.cat.mu.Unlock()
						switch {
						case have.Catalog.RecipeHash != plan.RecipeHash:
							cb.Outdated, cb.Reason = true, "the recipe changed since the box was built"
						case checkBase && was != "" && was != base:
							cb.Outdated, cb.Reason = true, "the base image "+plan.Base+" has a newer version"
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

func (f *Fake) catalogPlan(src api.CatalogSource) (*catalog.Plan, error) {
	en, ok := f.catalogSet().Get(src.Name)
	if !ok {
		err := &catalog.UnknownError{Name: catalog.BoxNameOf(src.Name), Known: f.catalogSet().Names()}
		return nil, engine.Invalid(api.FieldErrors{{Pointer: "/catalog/name", Reason: err.Error()}}, "%s", err.Error())
	}
	plan, err := en.Plan(src.Version, src.Type, f.catalogArch())
	if err != nil {
		var fe *catalog.FieldError
		if errors.As(err, &fe) {
			return nil, engine.Invalid(api.FieldErrors{{Pointer: fe.Pointer, Reason: fe.Reason}}, "%s", fe.Error())
		}
		return nil, engine.Invalid(nil, "%s", err.Error())
	}
	return plan, nil
}

// catalogSpecErrors is what the real engine's checkSpec says of the machines that name a box of the catalog.
func (f *Fake) catalogSpecErrors(spec api.EnvironmentSpec) api.FieldErrors {
	var errs api.FieldErrors
	for i, m := range spec.Machines {
		errs = append(errs, f.catalogSet().ParameterErrors(fmt.Sprintf("/machines/%d", i), m)...)
		errs = append(errs, f.catalogSet().GrantErrors(fmt.Sprintf("/machines/%d", i), m)...)
		if !catalog.IsCatalogName(string(m.Box)) {
			continue
		}
		mp := fmt.Sprintf("/machines/%d", i)
		ref, err := f.catalogSet().Resolve(string(m.Box), m.BoxVersion)
		if err != nil {
			errs = append(errs, api.FieldError{Pointer: mp + "/box", Reason: err.Error()})
			continue
		}
		if ref.Entry.PluginImage != "" {
			errs = append(errs, api.FieldError{Pointer: mp + "/box", Reason: catalog.PluginImageRefusal(ref.Entry)})
			continue
		}
		if _, err := ref.Entry.Plan(ref.Version, m.Type, f.catalogArch()); err != nil {
			var fe *catalog.FieldError
			ptr := mp + "/type"
			if errors.As(err, &fe) && fe.Pointer == "/arch" {
				ptr = mp + "/box"
			}
			errs = append(errs, api.FieldError{Pointer: ptr, Reason: err.Error()})
		}
	}
	return errs
}

// CreateCatalogBox implements engine.Engine.
func (f *Fake) CreateCatalogBox(ctx context.Context, req api.CatalogBoxCreate) (api.Operation, error) {
	plan, err := f.catalogPlan(req.Catalog)
	if err != nil {
		return api.Operation{}, err
	}
	op, err := build.Start(f.mgr, &fakeBuilder{f: f, plan: plan}, &f.cat.gate, nil, req, plan, func(api.Box, bool) {})
	if errors.Is(err, build.ErrBusy) {
		return api.Operation{}, engine.Conflict("%s", err.Error())
	}
	return op, err
}

// ensureCatalogBox is the `up` of a machine whose box is the catalog's: the box is built first, when it isn't here.
func (f *Fake) ensureCatalogBox(ctx context.Context, op *operation.Op, spec api.MachineSpec) error {
	ref, err := f.catalogSet().Resolve(string(spec.Box), spec.BoxVersion)
	if err != nil {
		return err
	}
	typ := spec.Type
	if typ == "" {
		typ = api.MachineContainer
	}
	if _, ok := f.catalogBox(ref.Entry.BoxName(), ref.Version, typ); ok {
		return nil
	}
	plan, err := ref.Entry.Plan(ref.Version, typ, f.catalogArch())
	if err != nil {
		return err
	}
	op.Step("", fmt.Sprintf("The box %s (%s) is not built yet; building it from the catalog", ref.Entry.BoxName(), ref.Version))
	if err := f.cat.gate.Acquire(ctx); err != nil {
		return err
	}
	defer f.cat.gate.Release()
	if _, ok := f.catalogBox(ref.Entry.BoxName(), ref.Version, typ); ok {
		return nil
	}
	_, err = build.Run(ctx, &fakeBuilder{f: f, plan: plan}, &build.Job{Plan: plan}, build.OpReporter{Op: op}, nil)
	return err
}

// fakeBuilder is a build.Builder that makes nothing but the box.
type fakeBuilder struct {
	f    *Fake
	plan *catalog.Plan
}

func (b *fakeBuilder) Run(ctx context.Context, st build.Stage, j *build.Job, rep build.Reporter) error {
	f := b.f
	f.cat.mu.Lock()
	f.cat.stages = append(f.cat.stages, st)
	f.cat.mu.Unlock()
	f.mu.Lock()
	d := f.delay
	f.mu.Unlock()
	if d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	} else if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}
	if err := f.takeFailure(api.ActionBoxCreate, "", build.StepPrefix+string(st)); err != nil {
		return err
	}
	name := b.plan.Entry.BoxName()
	switch st {
	case build.StageResolve:
		have, ok := f.catalogBox(name, b.plan.Version, b.plan.Type)
		if !ok || j.Force {
			rep.Step(fmt.Sprintf("Base image %s, recipe %s", b.plan.Base, catalog.Short(b.plan.RecipeHash)))
			return nil
		}
		f.cat.mu.Lock()
		was := f.cat.built[have.ID]
		f.cat.mu.Unlock()
		switch {
		case have.Catalog == nil || have.Catalog.RecipeHash != b.plan.RecipeHash:
			rep.Step("The box is built from another recipe; building it again")
		case was != "" && was != f.baseFP():
			rep.Step("The base image " + b.plan.Base + " has a newer version; building the box again")
		default:
			rep.Step(fmt.Sprintf("%s %s (%s) is built already from this recipe (%s): nothing to do", name, b.plan.Version, b.plan.Type, catalog.Short(b.plan.RecipeHash)))
			j.Cached, j.Box = true, have
		}
	case build.StageBuild:
		f.cat.mu.Lock()
		check := f.cat.check
		f.cat.mu.Unlock()
		if check != nil {
			if err := check(b.plan); err != nil {
				return err
			}
		}
		for i, s := range b.plan.Steps {
			label := s.Name
			if label == "" {
				label = fmt.Sprintf("step%d", i+1)
			}
			rep.Step("Running " + label)
			rep.Output(label, api.StreamStdout, []byte("fake: ran "+label+"\n"))
		}
		if len(b.plan.Hooks) > 0 {
			var names []string
			for _, h := range b.plan.Hooks {
				names = append(names, h.Script)
			}
			rep.Step("Putting the hooks into the box (" + agentapi.HooksDir + ": " + strings.Join(names, ", ") + ")")
		}
	case build.StagePublish:
		nb := api.Box{Name: api.BoxName(name), Version: b.plan.Version, Type: b.plan.Type, SizeBytes: 300 << 20, Description: b.plan.Entry.Title,
			Catalog: &api.BoxCatalogRef{Entry: b.plan.Entry.Key(), RecipeHash: b.plan.RecipeHash}, Parameters: b.plan.Entry.DescribeParameters(), Lifecycle: b.plan.Entry.DescribeLifecycle()}
		f.addBox(nb)
		nb.ID = f.catalogBoxID(name, b.plan.Version, b.plan.Type)
		base := f.baseFP()
		f.cat.mu.Lock()
		if f.cat.built == nil {
			f.cat.built = map[string]string{}
		}
		f.cat.built[nb.ID] = base
		if f.cat.gen == nil {
			f.cat.gen = map[string]int{}
		}
		f.cat.gen[nb.ID]++
		f.cat.mu.Unlock()
		j.Box = nb
		rep.Step(fmt.Sprintf("Built %s %s (%s)", name, b.plan.Version, b.plan.Type))
	}
	return nil
}

func (b *fakeBuilder) Cleanup(ctx context.Context, j *build.Job, o build.Outcome) {
	msg := ""
	if o.Err != nil {
		msg = o.Err.Error()
	}
	b.f.cat.mu.Lock()
	b.f.cat.cleanups = append(b.f.cat.cleanups, msg)
	b.f.cat.mu.Unlock()
}
