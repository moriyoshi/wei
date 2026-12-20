package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
)

// A plugin whose manifest has a box image (.agents/docs/design/gossip.md, "The image" and "As built: G0") is made from a box of the built-in
// catalogue instead of the program's own tarball. What this file does, in the order the service does it when it has to make the container:
//
//  1. find the box (no network). One that is not built, or built from another recipe than the manifest pins, is built from the catalogue in the
//     background (an operation, box_create); the plugin is `starting` and says so. A build that fails is the state `error` with the code
//     image_unavailable, and the plugin is not tried again until a person enables it again (a box that is built meanwhile is found then).
//  2. check it against the requirements (imagecheck.Check): a container of this computer's architecture, marked as the plugin's image, asking for
//     no profile.
//  3. pin it: the fingerprint of the first box the daemon built for this recipe is kept in the plugin's record (trust on first build). A box with
//     another fingerprint is the image state needs_review, and the plugin does not run on it until a person accepts it (`accept_image`).
//  4. make the container from that fingerprint, with no profile and no network card (the engine looks at what Incus made of it).
//  5. push the program into it, run its self-test (--selftest) and verify what it says (imagecheck.Verify). A box that fails is removed.
//
// The program is the daemon's: it is pushed at every start of the container and replaces what is there, so a box can't have another program under
// that path, and the manifest's hash covers the program's digest.

// imageError is a refusal that is about the image, with the state the API shows for it.
type imageError struct {
	state  string
	detail string
	// pending says it is not a refusal: the box is being built.
	pending bool
}

func (e *imageError) Error() string { return e.detail }

// reasonOf is the text of the plugin's reason: the state's code first, so that a person and a script both find it.
func (e *imageError) reason() string { return e.state + ": " + e.detail }

// imageRT is what the service keeps of a box image, under Service.mu.
type imageRT struct {
	state, detail string
	// fp is the fingerprint of the box seen last; selftestAt and programs say what the self-test found (at the start of the container).
	fp         string
	selftestAt time.Time
	programs   string

	building  bool
	buildErr  error
	buildStep string
	cancel    context.CancelFunc
}

// imagePin is what the record keeps of the image the person accepted (or the daemon trusted on its first build).
type imagePin struct {
	// Recipe is the recipe hash the box was built from; a new recipe (a new manifest that a person accepts) starts again.
	Recipe      string    `json:"recipe"`
	Fingerprint string    `json:"fingerprint"`
	PinnedAt    time.Time `json:"pinned_at"`
}

// SelftestArgv is the command that has the plugin's program say what it finds inside the container.
func SelftestArgv(m Manifest) []string {
	argv := []string{imagecheck.ProgramPath(m.Name), "--selftest"}
	for _, n := range m.Image.NeedsPrograms {
		argv = append(argv, "--need", n)
	}
	return argv
}

func (s *Service) hostArch() string {
	if s.o.HostArch != "" {
		return s.o.HostArch
	}
	return runtime.GOARCH
}

// pinOf returns the fingerprint the plugin's container is to be made from, or "".
func (s *Service) pinOf(r *rt) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.data.Plugins[r.env][r.m.Name]; rec != nil && rec.Image != nil {
		return rec.Image.Fingerprint
	}
	return ""
}

// instanceHash is what the container carries as the hash it was made for: the manifest's, and for a box image the fingerprint of the box too (a
// box that a person accepted makes another container).
func (s *Service) instanceHash(r *rt) string {
	if r.p.Package != nil {
		// What the sandbox is made of is part of what the container is: a daemon that changes it makes the container again.
		sum := sha256.Sum256([]byte(r.hash + "\x00sandbox-1"))
		return hex.EncodeToString(sum[:])[:32]
	}
	if !r.m.Image.IsBox() {
		return r.hash
	}
	sum := sha256.Sum256([]byte(r.hash + "\x00" + s.pinOf(r)))
	return hex.EncodeToString(sum[:])[:32]
}

func (s *Service) setImage(r *rt, state, detail string) {
	s.mu.Lock()
	changed := r.img.state != state || r.img.detail != detail
	r.img.state, r.img.detail = state, detail
	s.mu.Unlock()
	if changed {
		s.notify()
	}
}

// boxRef finds, builds, checks and pins the box the container is to be made from. A refusal is an *imageError.
func (s *Service) boxRef(ctx context.Context, r *rt) (*engine.PluginBoxRef, error) {
	entry := r.m.Image.Entry
	recipe, err := r.p.RecipeHash()
	if err != nil {
		return nil, &imageError{state: api.PluginImageUnavailable, detail: "the box can't be made on this computer: " + err.Error()}
	}
	want := imagecheck.Want{Plugin: r.m.Name, RecipeHash: recipe, Arch: s.hostArch()}
	box, err := s.o.Engine.PluginBoxFind(ctx, entry)
	if err != nil {
		return nil, err
	}
	if !box.Built || box.Image.Properties[imagecheck.PropRecipe] != recipe {
		return nil, s.buildBox(r, box.Built)
	}
	if ps := imagecheck.Check(box.Image, want); len(ps) > 0 {
		return nil, &imageError{state: api.PluginImageInvalid, detail: ps.Error()}
	}
	fp := box.Image.Fingerprint
	s.mu.Lock()
	rec := s.data.Plugins[r.env][r.m.Name]
	if rec == nil {
		s.mu.Unlock()
		return nil, errors.New("the plugin was disabled meanwhile")
	}
	r.img.fp = fp
	var accepted string
	if rec.Image != nil && rec.Image.Recipe == recipe {
		accepted = rec.Image.Fingerprint
	}
	if accepted == "" {
		// Trust on first build: the first box the daemon found for this recipe, on this host, is the one.
		rec.Image = &imagePin{Recipe: recipe, Fingerprint: fp, PinnedAt: s.now().UTC()}
		accepted = fp
		_ = s.data.save(s.o.Dir)
		s.mu.Unlock()
		s.note(r.env, "image", r.m.Name, "daemon", api.OutcomeOK, "the box "+shortFP(fp)+" is trusted (the first built for recipe "+shortFP(recipe)+")")
	} else {
		s.mu.Unlock()
	}
	if accepted != fp {
		return nil, &imageError{state: api.PluginImageReview, detail: fmt.Sprintf("the box %s was built again, and its fingerprint is %s; the one that was accepted is %s. Look at it and accept it (the plugin does not run on a box nobody accepted)", entry, shortFP(fp), shortFP(accepted))}
	}
	return &engine.PluginBoxRef{Fingerprint: fp}, nil
}

func shortFP(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// buildBox starts the build of the box (once) and says it is pending, or reports how a build that ended did.
func (s *Service) buildBox(r *rt, hadOne bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.img.building {
		return &imageError{state: api.PluginImageBuilding, pending: true, detail: s.buildingText(r)}
	}
	if err := r.img.buildErr; err != nil {
		r.img.buildErr = nil
		why := "no box of " + r.m.Image.Entry + " is built and building one failed: " + oneLine(err.Error(), 240)
		if hadOne {
			why = "the box of " + r.m.Image.Entry + " is built from another recipe than the plugin pins, and building it again failed: " + oneLine(err.Error(), 240)
		}
		return &imageError{state: api.PluginImageUnavailable, detail: why}
	}
	if s.closed || s.base == nil {
		return &imageError{state: api.PluginImageBuilding, pending: true, detail: "the daemon is stopping"}
	}
	ctx, cancel := context.WithCancel(s.base)
	r.img.building, r.img.cancel, r.img.buildStep = true, cancel, ""
	entry := r.m.Image.Entry
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		err := s.o.Engine.PluginBoxBuild(ctx, entry, func(step string) {
			s.mu.Lock()
			r.img.buildStep = oneLine(step, 160)
			s.mu.Unlock()
		})
		stopped := ctx.Err() != nil // asked to stop (the plugin was turned off, or the daemon ends), as against the build's own end
		cancel()
		s.mu.Lock()
		r.img.building, r.img.cancel = false, nil
		if err != nil && !stopped {
			r.img.buildErr = err
		}
		s.mu.Unlock()
		if err == nil {
			s.note(r.env, "image", r.m.Name, "daemon", api.OutcomeOK, "the box "+entry+" was built")
		} else if !stopped {
			s.note(r.env, "image", r.m.Name, "daemon", api.OutcomeFailed, "the box "+entry+" could not be built: "+oneLine(err.Error(), 200))
		}
		s.notify()
		if !stopped {
			s.Reconcile(context.WithoutCancel(ctx))
		}
	}()
	return &imageError{state: api.PluginImageBuilding, pending: true, detail: s.buildingText(r)}
}

func (s *Service) buildingText(r *rt) string {
	t := "building the box wei/" + r.m.Image.Entry + " from the catalogue (it is the operation box_create, about a minute with the network)"
	if r.img.buildStep != "" {
		t += ": " + r.img.buildStep
	}
	return t
}

// errPluginGone is what afterContainer returns when the plugin was turned off while it waited (the step ends quietly).
var errPluginGone = errors.New("the plugin was turned off meanwhile")

// afterContainer runs when the container is made and running: it pushes the program, has it say what it finds, and verifies that. A box that is
// not good is removed with its container: never a half-working one. The caller (step) holds s.op, which the wait for the init gives up while it
// sleeps and takes again.
func (s *Service) afterContainer(ctx context.Context, r *rt) error {
	bin, _, err := r.p.Program()
	if err != nil {
		return &imageError{state: api.PluginImageUnavailable, detail: err.Error()}
	}
	path := imagecheck.ProgramPath(r.m.Name)
	if err := s.o.Engine.PluginPush(ctx, r.env, r.m.Name, path, bin); err != nil {
		return err
	}
	bad := func(detail string) error {
		_ = s.o.Engine.PluginRemove(ctx, r.env, r.m.Name)
		return &imageError{state: api.PluginImageInvalid, detail: detail}
	}
	// The agent answers a second or two before systemd has finished starting (a real Incus: `starting` for several seconds), and what the init says
	// is only settled when it is `running` or `degraded`: the program is asked again, for as long as the init says it is still starting.
	deadline := s.now().Add(s.o.StartTimeout)
	var st imagecheck.Selftest
	for {
		out, err := s.o.Engine.PluginSelftest(ctx, r.env, r.m.Name, SelftestArgv(r.m))
		if err != nil {
			return err
		}
		if st, err = imagecheck.ParseSelftest(out); err != nil {
			return bad(imagecheck.ReqSelftest + ": " + err.Error())
		}
		if !imagecheck.InitStarting(st) || !s.now().Before(deadline) {
			break
		}
		// The wait is up to StartTimeout (a minute): it does not hold the service's lock, or enabling, disabling and every other plugin's step would
		// wait for a container's init. The plugin may have been turned off meanwhile; then there is nothing to go on with.
		s.op.Unlock()
		select {
		case <-ctx.Done():
			s.op.Lock()
			return context.Cause(ctx)
		case <-time.After(500 * time.Millisecond):
		}
		s.op.Lock()
		if s.rtOf(r.env, r.m.Name) != r {
			return errPluginGone
		}
	}
	if ps := imagecheck.Verify(st, r.m.Name, r.m.Image.Needs()); len(ps) > 0 {
		return bad(ps.Error())
	}
	var found []string
	for _, f := range st.Programs {
		found = append(found, f.Name+" "+f.Version)
	}
	s.mu.Lock()
	r.img.selftestAt, r.img.programs = s.now(), strings.Join(found, ", ")
	s.mu.Unlock()
	s.setImage(r, api.PluginImageReady, "")
	return nil
}

// refreshImage looks at the box again (no network) and says where the plugin's image stands: the one the container was made from, or a box that was
// built again and waits for a person. It is what the health check `image` shows.
func (s *Service) refreshImage(ctx context.Context, r *rt) {
	if !r.m.Image.IsBox() {
		return
	}
	box, err := s.o.Engine.PluginBoxFind(ctx, r.m.Image.Entry)
	if err != nil {
		return
	}
	pin := s.pinOf(r)
	s.mu.Lock()
	if r.img.building {
		s.mu.Unlock()
		return
	}
	switch {
	case !box.Built:
		// The container runs; the box it came from is not in the store (it was removed by hand): worth saying, nothing to do.
		r.img.state, r.img.detail = api.PluginImageReady, "the box is not in the store any more; the container is made from it and runs"
	case pin != "" && box.Image.Fingerprint != pin:
		r.img.fp = box.Image.Fingerprint
		r.img.state = api.PluginImageReview
		r.img.detail = fmt.Sprintf("the box %s was built again (%s); the plugin runs on the accepted one (%s) until a person accepts the new one", r.m.Image.Entry, shortFP(box.Image.Fingerprint), shortFP(pin))
	case pin != "" && r.img.state != api.PluginImageInvalid:
		r.img.fp = box.Image.Fingerprint
		r.img.state, r.img.detail = api.PluginImageReady, ""
	}
	s.mu.Unlock()
	s.notify()
}

// imageCheck is the health check `image`: the box the container is made from, and what the daemon found of it.
func (s *Service) imageCheck(r *rt) api.PluginHealthCheck {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := api.PluginHealthCheck{Name: imageCheckName, State: api.PluginHealthOK}
	switch r.img.state {
	case api.PluginImageReady, "":
		c.Detail = "the box meets the requirements"
		if r.img.programs != "" {
			c.Detail += " (" + r.img.programs + ")"
		}
		if !r.img.selftestAt.IsZero() {
			t := r.img.selftestAt
			c.Since = &t
		}
	case api.PluginImageReview:
		c.State, c.Detail = api.PluginHealthDegraded, r.img.detail
	default:
		c.State, c.Detail = api.PluginHealthFailing, r.img.detail
	}
	c.Detail = cleanText(c.Detail, api.MaxHealthDetail)
	return c
}

// imageCheckName is the name of the daemon's own check; a plugin's report with a check of that name is refused.
const imageCheckName = "image"

// view is the image's state as the API shows it.
func (s *Service) imageView(r *rt, rec *record) *api.PluginImageState {
	if !r.m.Image.IsBox() {
		return nil
	}
	v := &api.PluginImageState{State: r.img.state, Detail: r.img.detail, Fingerprint: r.img.fp}
	if v.State == "" {
		// Not looked at yet (the plugin has just been turned on, or the daemon has just started): it is running, or it is about to be looked at.
		v.State = api.PluginImageBuilding
		v.Detail = "the box has not been looked at yet"
		if r.state == api.PluginRunning {
			v.State, v.Detail = api.PluginImageReady, ""
		}
	}
	if rec != nil && rec.Image != nil {
		v.AcceptedFingerprint = rec.Image.Fingerprint
		if v.Fingerprint == "" {
			v.Fingerprint = rec.Image.Fingerprint
		}
	}
	return v
}

// acceptImage pins the fingerprint a person saw, when it is the box that is built now. The caller holds s.op.
func (s *Service) acceptImage(ctx context.Context, env string, p *Plugin, fp string) error {
	if !p.Manifest.Image.IsBox() {
		return &FieldError{Pointer: "/accept_image", Reason: "the plugin " + p.Manifest.Name + " has no box image"}
	}
	recipe, err := p.RecipeHash()
	if err != nil {
		return &FieldError{Pointer: "/accept_image", Reason: "the box can't be made on this computer: " + err.Error()}
	}
	box, err := s.o.Engine.PluginBoxFind(ctx, p.Manifest.Image.Entry)
	if err != nil {
		return err
	}
	if !box.Built || box.Image.Properties[imagecheck.PropRecipe] != recipe {
		return &FieldError{Pointer: "/accept_image", Reason: "no box of " + p.Manifest.Image.Entry + " is built from the recipe the plugin pins"}
	}
	if box.Image.Fingerprint != fp {
		return &FieldError{Pointer: "/accept_image", Reason: "is not the fingerprint of the box that is built now (" + box.Image.Fingerprint + "); it was built again since it was shown"}
	}
	if ps := imagecheck.Check(box.Image, imagecheck.Want{Plugin: p.Manifest.Name, RecipeHash: recipe, Arch: s.hostArch()}); len(ps) > 0 {
		return &FieldError{Pointer: "/accept_image", Reason: "the box does not meet the requirements: " + ps.Error()}
	}
	s.mu.Lock()
	rec := s.data.Plugins[env][p.Manifest.Name]
	if rec == nil {
		s.mu.Unlock()
		return ErrNotEnabled
	}
	changed := rec.Image == nil || rec.Image.Fingerprint != fp
	rec.Image = &imagePin{Recipe: recipe, Fingerprint: fp, PinnedAt: s.now().UTC()}
	err = s.data.save(s.o.Dir)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if changed {
		s.note(env, "image", p.Manifest.Name, "person", api.OutcomeOK, "the box "+shortFP(fp)+" was accepted")
		// The container was made from the old box: it is made again from this one.
		if err := s.removeInstance(ctx, env, p.Manifest.Name); err != nil {
			return err
		}
	}
	return nil
}
