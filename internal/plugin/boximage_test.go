package plugin_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
	"github.com/moriyoshi/wei/internal/plugin/probe"
)

// boxEngine is the stub engine with a box that the test controls, and the program that says what it finds: what the service does with a box
// image is checked here, apart from the real engine and the fake one.
type boxEngine struct {
	*stubEngine
	bmu     sync.Mutex
	box     engine.PluginBox
	buildFn func() error // what a build does; nil: it builds the box
	builds  int
	pushes  map[string]int
	made    []engine.PluginMake
	flaw    func(*imagecheck.Selftest)
	raw     string // what the program answers, when it is not the good answer
	needs   []string
	starts  int // the init says `starting` this many times before it is ready (a real systemd does, for seconds)
	asked   int
}

const recipe = "recipe-1"

func goodBox(fp string) engine.PluginBox {
	return engine.PluginBox{Built: true, Image: imagecheck.Image{Fingerprint: fp, Type: "container", Architecture: "x86_64", Profiles: []string{"default"},
		Properties: map[string]string{imagecheck.PropPluginImage: probe.BoxName, imagecheck.PropRecipe: recipe}}}
}

func (e *boxEngine) PluginBoxFind(context.Context, string) (engine.PluginBox, error) {
	e.bmu.Lock()
	defer e.bmu.Unlock()
	return e.box, nil
}

func (e *boxEngine) PluginBoxBuild(ctx context.Context, _ string, progress func(string)) error {
	e.bmu.Lock()
	e.builds++
	fn := e.buildFn
	e.bmu.Unlock()
	progress("step")
	if fn != nil {
		return fn()
	}
	e.bmu.Lock()
	e.box = goodBox(strings.Repeat("b", 64))
	e.bmu.Unlock()
	return nil
}

func (e *boxEngine) PluginEnsure(ctx context.Context, m engine.PluginMake) (engine.PluginInstance, error) {
	e.bmu.Lock()
	e.made = append(e.made, m)
	e.bmu.Unlock()
	return e.stubEngine.PluginEnsure(ctx, m)
}

func (e *boxEngine) PluginPush(_ context.Context, env, name, path string, program []byte) error {
	e.bmu.Lock()
	defer e.bmu.Unlock()
	if len(program) == 0 || path != imagecheck.ProgramPath(name) {
		return engine.Conflict("pushed %q", path)
	}
	e.pushes[env+"/"+name]++
	return nil
}

func (e *boxEngine) PluginSelftest(_ context.Context, _, name string, argv []string) ([]byte, error) {
	e.bmu.Lock()
	defer e.bmu.Unlock()
	e.needs = argv
	if e.raw != "" {
		return []byte(e.raw), nil
	}
	st := imagecheck.Selftest{Schema: imagecheck.SelftestSchema, Plugin: name, Arch: "amd64", Home: true, Loopback: true, NICs: []string{}}
	st.Account.Found, st.Account.Name, st.Account.UID, st.Account.GID = true, imagecheck.Account, imagecheck.AccountUID, imagecheck.AccountGID
	st.Account.Home, st.Account.Shell = imagecheck.AccountHome, "/usr/sbin/nologin"
	st.Init.Name, st.Init.State = "systemd", "running"
	st.Programs = []imagecheck.Found{{Name: "git", Path: "/usr/bin/git", Version: "2.47.3"}}
	e.asked++
	if e.starts > 0 {
		e.starts--
		st.Init.State = "starting"
	}
	if e.flaw != nil {
		e.flaw(&st)
	}
	return json.Marshal(st)
}

func (e *boxEngine) count() (builds, pushes int) {
	e.bmu.Lock()
	defer e.bmu.Unlock()
	return e.builds, e.pushes["shop/"+probe.BoxName]
}

func (e *boxEngine) setBox(b engine.PluginBox) {
	e.bmu.Lock()
	e.box = b
	e.bmu.Unlock()
}

type boxRig struct {
	t   *testing.T
	eng *boxEngine
	svc *plugin.Service
	reg *plugin.Registry
}

func newBoxRig(t *testing.T, box engine.PluginBox) *boxRig {
	t.Helper()
	p := probe.BoxPlugin(func() ([]byte, string, error) { return []byte("program"), "feedface", nil },
		func(plug, entry string) (string, error) { return recipe, nil })
	reg, err := plugin.NewRegistry(p)
	if err != nil {
		t.Fatal(err)
	}
	st := newStub(t, reg)
	eng := &boxEngine{stubEngine: st, box: box, pushes: map[string]int{}}
	st.setMachines(running("web"))
	o := plugin.Options{Dir: t.TempDir(), Engine: eng, Registry: reg, Volumes: &stubVolumes{}, ReconcileEvery: 20 * time.Millisecond, Grace: time.Minute,
		Backoff: 10 * time.Millisecond, StartTimeout: 2 * time.Second, HostArch: "amd64"}
	s, err := plugin.New(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.Start(ctx)
	t.Cleanup(func() { cancel(); s.Close() })
	return &boxRig{t: t, eng: eng, svc: s, reg: reg}
}

func (r *boxRig) view() api.Plugin {
	v, err := r.svc.View(context.Background(), "shop", probe.BoxName)
	if err != nil {
		r.t.Fatal(err)
	}
	return v
}

func (r *boxRig) enable(acceptImage string) (api.Plugin, error) {
	return r.svc.Set(context.Background(), "shop", probe.BoxName, api.PluginSetRequest{Enabled: true, Accept: r.view().Manifest.Hash, AcceptImage: acceptImage}, "person")
}

func (r *boxRig) wait(what string, ok func(api.Plugin) bool) api.Plugin {
	r.t.Helper()
	for i := 0; i < 400; i++ {
		if v := r.view(); ok(v) {
			return v
		}
		time.Sleep(20 * time.Millisecond)
	}
	v := r.view()
	r.t.Fatalf("timed out waiting for %s; the plugin is %s (%s), its image %+v", what, v.State, v.Reason, v.Image)
	return v
}

func state(s string) func(api.Plugin) bool { return func(v api.Plugin) bool { return v.State == s } }

func TestABoxImageIsCheckedPinnedPushedToAndVerified(t *testing.T) {
	fp := strings.Repeat("a", 64)
	r := newBoxRig(t, goodBox(fp))
	if m := r.view().Manifest; m.Image.Kind != api.PluginImageBox || m.Image.Entry != "probe-image" || m.Image.RecipeHash != recipe || len(m.Image.NeedsPrograms) != 1 {
		t.Fatalf("the manifest says what the image is: %+v", m.Image)
	}
	if _, err := r.enable(""); err != nil {
		t.Fatal(err)
	}
	v := r.wait("running", state(api.PluginRunning))
	if v.Image == nil || v.Image.State != api.PluginImageReady || v.Image.Fingerprint != fp || v.Image.AcceptedFingerprint != fp || v.NeedsReview {
		t.Fatalf("the first box is the one trusted: %+v", v.Image)
	}
	builds, pushes := r.eng.count()
	if builds != 0 || pushes != 1 {
		t.Fatalf("a box that is built is not built again, and the program is pushed once: builds=%d pushes=%d", builds, pushes)
	}
	r.eng.bmu.Lock()
	mk := r.eng.made[len(r.eng.made)-1]
	argv := r.eng.needs
	r.eng.bmu.Unlock()
	if mk.Box == nil || mk.Box.Fingerprint != fp || mk.Image.Digest != "" {
		t.Fatalf("the container is made from the pinned box and not from a tarball: %+v", mk)
	}
	if got := strings.Join(argv, " "); got != imagecheck.ProgramPath(probe.BoxName)+" --selftest --need git>=2.30" {
		t.Fatalf("the program is asked what it finds, with what the manifest needs: %s", got)
	}
	// The health has the daemon's check of the image, ok.
	r.wait("a health report", func(api.Plugin) bool {
		v, err := r.svc.Probe(context.Background(), "shop", probe.BoxName)
		return err == nil && v.Health != nil
	})
	p, _ := r.svc.Probe(context.Background(), "shop", probe.BoxName)
	var found bool
	for _, c := range p.Health.Checks {
		if c.Name == "image" {
			found = true
			if c.State != api.PluginHealthOK {
				t.Errorf("%+v", c)
			}
		}
	}
	if !found {
		t.Fatalf("no check named image: %+v", p.Health.Checks)
	}
}

// The program is the daemon's, and it is pushed at every start of the plugin, so that whatever the box holds under that path is replaced.
func TestTheProgramIsPushedAtEveryStart(t *testing.T) {
	r := newBoxRig(t, goodBox(strings.Repeat("a", 64)))
	if _, err := r.enable(""); err != nil {
		t.Fatal(err)
	}
	r.wait("running", state(api.PluginRunning))
	if _, err := r.svc.Call(context.Background(), "shop", probe.BoxName, plugin.Caller{Kind: api.PluginCallerPerson, Person: "socket"},
		api.PluginCallRequest{Method: "POST", Path: "/v1/crash"}); err != nil {
		t.Fatal(err)
	}
	r.wait("pushed again", func(api.Plugin) bool { _, p := r.eng.count(); return p >= 2 })
	r.wait("running again", state(api.PluginRunning))
}

// A box that is not built, with no way to build it, is image_unavailable; it is not built again and again, and a person who turns the plugin on
// again (with a network now) has it built and the plugin runs. A build that is asked for once is one build.
func TestNoBoxAndNoNetworkIsImageUnavailableAndIsNotRetriedByItself(t *testing.T) {
	r := newBoxRig(t, engine.PluginBox{})
	var mu sync.Mutex
	offline := true
	r.eng.bmu.Lock()
	r.eng.buildFn = func() error {
		mu.Lock()
		defer mu.Unlock()
		if offline {
			return context.DeadlineExceeded
		}
		r.eng.bmu.Lock()
		r.eng.box = goodBox(strings.Repeat("c", 64))
		r.eng.bmu.Unlock()
		return nil
	}
	r.eng.bmu.Unlock()
	if _, err := r.enable(""); err != nil {
		t.Fatal(err)
	}
	v := r.wait("an error", state(api.PluginError))
	if !strings.HasPrefix(v.Reason, "image_unavailable: ") || v.Image == nil || v.Image.State != api.PluginImageUnavailable {
		t.Fatalf("%q %+v", v.Reason, v.Image)
	}
	time.Sleep(300 * time.Millisecond)
	if b, _ := r.eng.count(); b != 1 {
		t.Fatalf("the build was tried %d times: a failure is not retried by itself", b)
	}
	if r.view().State != api.PluginError {
		t.Fatal("an error stays until a person turns the plugin on again")
	}
	mu.Lock()
	offline = false
	mu.Unlock()
	if _, err := r.enable(""); err != nil {
		t.Fatal(err)
	}
	v = r.wait("running", state(api.PluginRunning))
	if v.Image.State != api.PluginImageReady || v.Image.Fingerprint != strings.Repeat("c", 64) {
		t.Fatalf("%+v", v.Image)
	}
}

// A real systemd answers `starting` for the first seconds: the program is asked again until the init is settled, and the plugin runs on a box that was
// not ready when the container came up (found on a real Incus: the box was refused as one whose init waits for a network).
func TestTheSelftestWaitsForTheInitToSettle(t *testing.T) {
	r := newBoxRig(t, goodBox(strings.Repeat("a", 64)))
	r.eng.starts = 3
	if _, err := r.enable(""); err != nil {
		t.Fatal(err)
	}
	v := r.wait("running", state(api.PluginRunning))
	if v.Image.State != api.PluginImageReady {
		t.Fatalf("%+v", v.Image)
	}
	r.eng.bmu.Lock()
	asked := r.eng.asked
	r.eng.bmu.Unlock()
	if asked != 4 {
		t.Fatalf("the program was asked %d times", asked)
	}
}

// While the build runs the plugin is starting and says so (the build is not a wait the service holds its lock for).
func TestABuildThatTakesTimeIsStartingAndSaysSo(t *testing.T) {
	r := newBoxRig(t, engine.PluginBox{})
	release := make(chan struct{})
	r.eng.bmu.Lock()
	r.eng.buildFn = func() error {
		<-release
		r.eng.bmu.Lock()
		r.eng.box = goodBox(strings.Repeat("d", 64))
		r.eng.bmu.Unlock()
		return nil
	}
	r.eng.bmu.Unlock()
	if _, err := r.enable(""); err != nil {
		t.Fatal(err)
	}
	v := r.wait("building", func(v api.Plugin) bool {
		return v.Image != nil && v.Image.State == api.PluginImageBuilding && strings.Contains(v.Image.Detail, "building the box")
	})
	if v.State != api.PluginStarting || !strings.Contains(v.Reason, "building the box") {
		t.Fatalf("%s %q", v.State, v.Reason)
	}
	// Other work of the service goes on meanwhile.
	if _, err := r.svc.View(context.Background(), "shop", probe.BoxName); err != nil {
		t.Fatal(err)
	}
	close(release)
	r.wait("running", state(api.PluginRunning))
	if b, _ := r.eng.count(); b != 1 {
		t.Fatalf("builds: %d", b)
	}
}

// A box that was built again has another fingerprint: it is needs_review, the plugin does not start on it, a wrong fingerprint is refused naming
// the field, and the right one makes the container again from the new box.
func TestAChangedBoxIsNeedsReviewUntilAPersonAcceptsIt(t *testing.T) {
	old, fresh := strings.Repeat("a", 64), strings.Repeat("e", 64)
	r := newBoxRig(t, goodBox(old))
	if _, err := r.enable(""); err != nil {
		t.Fatal(err)
	}
	r.wait("running", state(api.PluginRunning))
	time.Sleep(1100 * time.Millisecond) // (a probe is made at most once a second)
	r.eng.setBox(goodBox(fresh))
	// What runs goes on running, and the health says the box changed.
	p, err := r.svc.Probe(context.Background(), "shop", probe.BoxName)
	if err != nil {
		t.Fatal(err)
	}
	if p.Image.State != api.PluginImageReview || !p.NeedsReview || p.Image.AcceptedFingerprint != old || p.Image.Fingerprint != fresh || p.State != api.PluginRunning {
		t.Fatalf("%+v %v %s", p.Image, p.NeedsReview, p.State)
	}
	if p.Health.State != api.PluginHealthDegraded {
		t.Fatalf("health: %+v", p.Health)
	}
	// It does not come back on that box.
	if _, err := r.svc.Call(context.Background(), "shop", probe.BoxName, plugin.Caller{Kind: api.PluginCallerPerson, Person: "socket"}, api.PluginCallRequest{Method: "POST", Path: "/v1/crash"}); err != nil {
		t.Fatal(err)
	}
	v := r.wait("an error", state(api.PluginError))
	if !strings.HasPrefix(v.Reason, "needs_review: ") || v.Image.State != api.PluginImageReview {
		t.Fatalf("%q %+v", v.Reason, v.Image)
	}
	// The wrong fingerprint is refused, naming the field, and so is one when nothing needs it.
	_, err = r.enable(strings.Repeat("0", 64))
	var fe *plugin.FieldError
	if !asField(err, &fe) || fe.Pointer != "/accept_image" {
		t.Fatalf("%v", err)
	}
	if r.view().State != api.PluginError {
		t.Fatal("a refused acceptance changes nothing")
	}
	if _, err := r.enable(fresh); err != nil {
		t.Fatal(err)
	}
	v = r.wait("running", state(api.PluginRunning))
	if v.Image.State != api.PluginImageReady || v.Image.AcceptedFingerprint != fresh || v.NeedsReview {
		t.Fatalf("%+v", v.Image)
	}
	r.eng.bmu.Lock()
	last := r.eng.made[len(r.eng.made)-1]
	first := r.eng.made[0]
	r.eng.bmu.Unlock()
	if last.Box.Fingerprint != fresh || last.Hash == first.Hash {
		t.Fatalf("the container is made again from the new box: %+v vs %+v", first, last)
	}
}

func TestAcceptImageNeedsAPluginThatIsOnAndABoxImage(t *testing.T) {
	r := newBoxRig(t, goodBox(strings.Repeat("a", 64)))
	_, err := r.enable(strings.Repeat("a", 64)) // not enabled yet
	var fe *plugin.FieldError
	if !asField(err, &fe) || fe.Pointer != "/accept_image" {
		t.Fatalf("%v", err)
	}
	_, err = r.svc.Set(context.Background(), "shop", probe.BoxName, api.PluginSetRequest{Enabled: false, AcceptImage: strings.Repeat("a", 64)}, "person")
	if err == nil || !strings.Contains(err.Error(), "accept_image") {
		t.Fatalf("%v", err)
	}
}

// Each thing that is wrong with the image is image_invalid, names the requirement, and leaves no container behind.
func TestABoxThatFailsARequirementIsImageInvalid(t *testing.T) {
	cases := []struct {
		name string
		box  func(*engine.PluginBox)
		st   func(*imagecheck.Selftest)
		raw  string
		req  string
	}{
		{name: "a virtual machine", box: func(b *engine.PluginBox) { b.Image.Type = "virtual-machine" }, req: imagecheck.ReqContainer},
		{name: "another architecture", box: func(b *engine.PluginBox) { b.Image.Architecture = "aarch64" }, req: imagecheck.ReqArch},
		{name: "not marked", box: func(b *engine.PluginBox) { delete(b.Image.Properties, imagecheck.PropPluginImage) }, req: imagecheck.ReqMarked},
		{name: "no git", st: func(s *imagecheck.Selftest) {
			s.Programs[0].Path, s.Programs[0].Version, s.Programs[0].Error = "", "", "not found"
		}, req: imagecheck.ReqPrograms},
		{name: "an old git", st: func(s *imagecheck.Selftest) { s.Programs[0].Version = "2.1" }, req: imagecheck.ReqPrograms},
		{name: "no account", st: func(s *imagecheck.Selftest) { s.Account.Found = false }, req: imagecheck.ReqAccount},
		{name: "an init that never gets ready", st: func(s *imagecheck.Selftest) { s.Init.State = "starting" }, req: imagecheck.ReqInit},
		{name: "a network interface", st: func(s *imagecheck.Selftest) { s.NICs = []string{"eth0"} }, req: imagecheck.ReqNoNetwork},
		{name: "nonsense from the program", raw: `{"schema":1,"unknown":true}`, req: imagecheck.ReqSelftest},
		{name: "text from the program", raw: `hello`, req: imagecheck.ReqSelftest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := goodBox(strings.Repeat("a", 64))
			if c.box != nil {
				c.box(&b)
			}
			r := newBoxRig(t, b)
			r.eng.flaw, r.eng.raw = c.st, c.raw
			if _, err := r.enable(""); err != nil {
				t.Fatal(err)
			}
			v := r.wait("an error", state(api.PluginError))
			if !strings.HasPrefix(v.Reason, "image_invalid: "+c.req+": ") || v.Image.State != api.PluginImageInvalid {
				t.Fatalf("%q %+v", v.Reason, v.Image)
			}
			r.eng.stubEngine.mu.Lock()
			left := len(r.eng.stubEngine.insts)
			r.eng.stubEngine.mu.Unlock()
			if left != 0 {
				t.Fatalf("a box that failed left %d container(s)", left)
			}
		})
	}
}

// A new recipe is a new box: the pin of the old one is not carried over, and the first box built from the new recipe is trusted as the first ever was.
func TestTheRecipeIsInTheManifestHash(t *testing.T) {
	mk := func(rec string) string {
		p := probe.BoxPlugin(func() ([]byte, string, error) { return []byte("p"), "d", nil }, func(string, string) (string, error) { return rec, nil })
		return p.Digest()
	}
	if mk("one") == mk("two") {
		t.Fatal("the recipe the box is built from is covered by the hash a person accepts")
	}
	if a, b := mk("one"), mk("one"); a != b {
		t.Fatal("not stable")
	}
	p := probe.BoxPlugin(func() ([]byte, string, error) { return []byte("p"), "d1", nil }, func(string, string) (string, error) { return "one", nil })
	q := probe.BoxPlugin(func() ([]byte, string, error) { return []byte("p"), "d2", nil }, func(string, string) (string, error) { return "one", nil })
	if p.Digest() == q.Digest() {
		t.Fatal("the program is covered by the hash a person accepts")
	}
}

// The wait for the init is not done under the service's lock (found in G0's review): while a plugin's box says `starting`, a person can still turn the
// plugin off at once, and the step that was waiting ends without making a failure of it.
func TestTheSelftestWaitDoesNotHoldTheServiceLock(t *testing.T) {
	r := newBoxRig(t, goodBox(strings.Repeat("a", 64)))
	r.eng.starts = 1 << 20
	if _, err := r.enable(""); err != nil {
		t.Fatal(err)
	}
	// Wait until the self-test has been asked at least twice: the step is in its wait.
	deadline := time.Now().Add(10 * time.Second)
	for {
		r.eng.bmu.Lock()
		asked := r.eng.asked
		r.eng.bmu.Unlock()
		if asked >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the self-test was not asked twice")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i := 0; i < 5; i++ {
		start := time.Now()
		if _, err := r.svc.View(context.Background(), "shop", probe.BoxName); err != nil {
			t.Fatal(err)
		}
		if _, err := r.svc.Set(context.Background(), "shop", probe.BoxName, api.PluginSetRequest{Enabled: false}, "person"); err != nil {
			t.Fatal(err)
		}
		// The wait is half a second at a time: the old code held the lock for up to the start timeout (two seconds here).
		if d := time.Since(start); d > time.Second {
			t.Fatalf("turning the plugin off took %v while its box was starting: the service's lock is held through the wait", d)
		}
		if _, err := r.enable(""); err != nil {
			t.Fatal(err)
		}
		time.Sleep(40 * time.Millisecond)
	}
	if _, err := r.svc.Set(context.Background(), "shop", probe.BoxName, api.PluginSetRequest{Enabled: false}, "person"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	if v := r.view(); v.State != api.PluginOff || v.Reason != "" && strings.Contains(v.Reason, "meanwhile") {
		t.Fatalf("the plugin is %s (%s)", v.State, v.Reason)
	}
}
