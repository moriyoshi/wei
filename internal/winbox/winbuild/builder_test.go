package winbuild

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/winbox"
)

const testPassword = "TestPassw0rdForTheBuild1234"

// stub is the part of Incus the builder uses, with a guest that does what the
// trial's Windows did, scripted by the fields.
type stub struct {
	incus.API // everything else panics

	mu     sync.Mutex
	insts  map[string]*sinst
	images map[string]map[string]string
	calls  []string
	execs  [][]string // every argv given to Exec
	stdins []string   // every stdin given to Exec
	files  map[string][]byte

	// script
	agentAfter     time.Duration // after a start, the agent is offline this long
	stuckProbes    int           // after that, this many probes find it stuck (per start)
	selfStopAfter  time.Duration // the first run shuts itself down this long after a start (0: never)
	stopAlways     time.Duration // the machine is found stopped this long after a start, every time
	checkOut       string
	checkCode      int
	checkHangs     bool // the check never answers
	sysprepCode    int
	sysprepStops   bool
	buildLog       string
	createErr      error
	publishErr     error
	diskUsage      int64
	probesThisBoot map[string]int
}

type sinst struct {
	name      string
	config    map[string]string
	devices   map[string]map[string]string
	running   bool
	startedAt time.Time
	starts    int
	stopAt    time.Time
}

func newStub() *stub {
	return &stub{insts: map[string]*sinst{}, images: map[string]map[string]string{}, files: map[string][]byte{},
		checkOut: "CHECK-DONE 0\r\n", sysprepStops: true, buildLog: "STAGE start\r\nSTAGE drivers\r\n", probesThisBoot: map[string]int{}}
}

func (s *stub) rec(f string, a ...any) { s.calls = append(s.calls, fmt.Sprintf(f, a...)) }

func (s *stub) callsOf(prefix string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (s *stub) DefaultPool(context.Context) (string, error)                       { return "pool1", nil }
func (s *stub) DefaultProfileCards(context.Context) ([]string, error)             { return nil, nil }
func (s *stub) ListUSBDevices(context.Context) ([]iapi.ResourcesUSBDevice, error) { return nil, nil }

func (s *stub) CreateInstance(_ context.Context, req iapi.InstancesPost, img incus.ImageRef, _ func(string, int)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rec("create %s empty=%v", req.Name, img.Empty)
	if s.createErr != nil {
		return s.createErr
	}
	// the provisioning disc must exist and hold the password while the machine exists
	s.insts[req.Name] = &sinst{name: req.Name, config: req.Config, devices: req.Devices}
	s.files["request"] = []byte(fmt.Sprintf("%+v %v", req.Config, req.Profiles))
	if p := req.Devices["prov-iso"]["source"]; p != "" {
		if b, err := os.ReadFile(p); err == nil {
			s.files["prov-iso"] = b
		}
	}
	if req.Profiles == nil {
		s.files["profiles-nil"] = []byte("x")
	}
	return nil
}

func (s *stub) refresh(in *sinst) {
	if !in.running {
		return
	}
	since := time.Since(in.startedAt)
	switch {
	case s.stopAlways > 0 && since >= s.stopAlways:
		in.running = false
	case s.selfStopAfter > 0 && in.starts == 1 && since >= s.selfStopAfter:
		in.running = false
	case !in.stopAt.IsZero() && time.Now().After(in.stopAt):
		in.running = false
	}
}

func (s *stub) GetInstanceLight(_ context.Context, name string) (*iapi.Instance, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	in := s.insts[name]
	if in == nil {
		return nil, "", incus.Errorf(404, "Instance not found")
	}
	s.refresh(in)
	st := "Stopped"
	if in.running {
		st = "Running"
	}
	out := &iapi.Instance{Name: name, Status: st}
	out.Config = map[string]string{}
	for k, v := range in.config {
		out.Config[k] = v
	}
	out.Devices = map[string]map[string]string{}
	for k, v := range in.devices {
		out.Devices[k] = v
	}
	return out, "etag", nil
}

func (s *stub) ListInstancesLight(context.Context) ([]iapi.Instance, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []iapi.Instance
	for n, in := range s.insts {
		x := iapi.Instance{Name: n}
		x.Config = in.config
		out = append(out, x)
	}
	return out, nil
}

func (s *stub) UpdateInstance(_ context.Context, name string, put iapi.InstancePut, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rec("update %s", name)
	in := s.insts[name]
	if in == nil {
		return incus.Errorf(404, "not found")
	}
	in.devices = put.Devices
	return nil
}

func (s *stub) SetState(_ context.Context, name string, put iapi.InstanceStatePut) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	in := s.insts[name]
	if in == nil {
		return incus.Errorf(404, "not found")
	}
	s.rec("state %s %s force=%v", name, put.Action, put.Force)
	switch put.Action {
	case "start":
		in.running, in.startedAt, in.starts = true, time.Now(), in.starts+1
		in.stopAt = time.Time{}
		s.probesThisBoot[name] = 0
	case "stop":
		in.running = false
	}
	return nil
}

func (s *stub) DeleteInstance(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rec("delete %s", name)
	if s.insts[name] == nil {
		return incus.Errorf(404, "not found")
	}
	delete(s.insts, name)
	return nil
}

func (s *stub) VMDiskUsage(context.Context, string, string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.diskUsage, nil
}

func (s *stub) Exec(ctx context.Context, name string, spec incus.ExecSpec, eio incus.ExecIO) (int, error) {
	s.mu.Lock()
	in := s.insts[name]
	s.execs = append(s.execs, append([]string(nil), spec.Argv...))
	if in == nil {
		s.mu.Unlock()
		return -1, incus.Errorf(404, "not found")
	}
	s.refresh(in)
	if !in.running {
		s.mu.Unlock()
		return -1, errors.New("Instance is not running")
	}
	since := time.Since(in.startedAt)
	line := strings.Join(spec.Argv, " ")
	switch {
	case strings.Contains(line, "echo up"):
		if since < s.agentAfter {
			s.mu.Unlock()
			return -1, errors.New("VM agent isn't currently running")
		}
		s.probesThisBoot[name]++
		if s.probesThisBoot[name] <= s.stuckProbes {
			s.mu.Unlock()
			<-ctx.Done()
			return -1, ctx.Err()
		}
		s.mu.Unlock()
		return 0, nil
	case strings.Contains(line, "sysprep"):
		code, stops := s.sysprepCode, s.sysprepStops
		if stops && code == 0 {
			in.stopAt = time.Now().Add(5 * time.Millisecond)
		}
		s.mu.Unlock()
		if stops && code == 0 {
			return -1, errors.New("websocket: close 1006 (abnormal closure)") // the machine went away under the command
		}
		return code, nil
	case strings.Contains(line, "check.ps1"):
		hang, out, code := s.checkHangs, s.checkOut, s.checkCode
		s.mu.Unlock()
		if eio.Stdin != nil {
			b, _ := io.ReadAll(eio.Stdin)
			s.mu.Lock()
			s.stdins = append(s.stdins, string(b))
			s.mu.Unlock()
		}
		if hang {
			<-ctx.Done()
			return -1, ctx.Err()
		}
		io.WriteString(eio.Stdout, out)
		return code, nil
	}
	s.mu.Unlock()
	return 0, nil
}

func (s *stub) WriteFile(_ context.Context, name, path string, r io.Reader, _ incus.FileMeta) error {
	b, _ := io.ReadAll(r)
	s.mu.Lock()
	s.files["guest:"+path] = b
	s.mu.Unlock()
	return nil
}

func (s *stub) ReadFile(_ context.Context, name, path string, max int64) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasSuffix(path, "provision-build.log") {
		return []byte(s.buildLog), nil
	}
	return nil, incus.Errorf(404, "no such file")
}

func (s *stub) PublishInstance(_ context.Context, name, alias string, props map[string]string, _ ...incus.PublishOption) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rec("publish %s as %s", name, alias)
	if s.publishErr != nil {
		return "", s.publishErr
	}
	fp := strings.Repeat("ab", 32)
	s.images[fp] = props
	return fp, nil
}

func (s *stub) GetImage(_ context.Context, fp string) (*iapi.Image, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &iapi.Image{Fingerprint: fp, Size: 9 << 30, Properties: s.images[fp], UploadedAt: time.Now()}, nil
}

func (s *stub) DeleteImage(_ context.Context, fp string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rec("deleteimage")
	delete(s.images, fp)
	return nil
}

func (s *stub) vmCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.insts)
}

// console is the screen of the stub machine.
type console struct {
	mu       sync.Mutex
	pressed  int
	sample   func(n int) (string, bool)
	sampled  int
	pressErr error
}

func (c *console) PressEnter(ctx context.Context, vm string, d, every time.Duration) error {
	c.mu.Lock()
	c.pressed++
	err := c.pressErr
	c.mu.Unlock()
	return err
}

func (c *console) Sample(ctx context.Context, vm string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sampled++
	if c.sample == nil {
		return fmt.Sprintf("pic%d", c.sampled), false, nil
	}
	h, w := c.sample(c.sampled)
	return h, w, nil
}

// reporter records what the operation would show.
type reporter struct {
	mu    sync.Mutex
	steps []string
	prog  []string
	mach  []string
}

func (r *reporter) Step(m string) { r.mu.Lock(); r.steps = append(r.steps, m); r.mu.Unlock() }
func (r *reporter) StepMachine(vm, m string) {
	r.mu.Lock()
	r.steps = append(r.steps, m)
	r.mach = append(r.mach, vm)
	r.mu.Unlock()
}
func (r *reporter) Progress(m string, _ int) { r.mu.Lock(); r.prog = append(r.prog, m); r.mu.Unlock() }
func (r *reporter) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.steps, "\n") + "\n" + strings.Join(r.prog, "\n")
}

type rig struct {
	t    *testing.T
	st   *stub
	b    *Builder
	con  *console
	log  *bytes.Buffer
	dir  string
	iso  string
	rep  *reporter
	disc api.WindowsISO
	ed   api.WindowsEdition
}

var fastTiming = Timing{Poll: time.Millisecond, ProbeAfter: 5 * time.Millisecond, ProbeEvery: 2 * time.Millisecond, ProbeTimeout: 60 * time.Millisecond,
	SampleEvery: 3 * time.Millisecond, SetupHang: 400 * time.Millisecond, BuildHang: 250 * time.Millisecond, SysprepHang: 250 * time.Millisecond,
	GraceStopped: 40 * time.Millisecond, PressFor: time.Millisecond, PressEvery: time.Millisecond, AgentWait: 300 * time.Millisecond, CheckTimeout: 200 * time.Millisecond}

func newRig(t *testing.T, mod ...func(*rig)) *rig {
	t.Helper()
	dir := t.TempDir()
	st := newStub()
	st.agentAfter = 20 * time.Millisecond
	st.selfStopAfter = 50 * time.Millisecond
	drv := &Drivers{Dir: filepath.Join(dir, "state", "drivers"), Free: func(string) (uint64, error) { return 1 << 40, nil }}
	os.MkdirAll(drv.Dir, 0o755)
	vcontent, mcontent := []byte("virtio"), []byte("msi")
	drv.Virtio = Driver{Name: "virtio", File: "virtio-win-9.iso", SHA256: sum(vcontent), Size: int64(len(vcontent))}
	drv.WinFsp = Driver{Name: "winfsp", File: "winfsp-9.msi", SHA256: sum(mcontent), Size: int64(len(mcontent))}
	os.WriteFile(filepath.Join(drv.Dir, "virtio-win-9.iso"), vcontent, 0o644)
	os.WriteFile(filepath.Join(drv.Dir, "winfsp-9.msi"), mcontent, 0o644)
	iso := filepath.Join(dir, "state", "uploads", strings.Repeat("c", 64))
	os.MkdirAll(filepath.Dir(iso), 0o755)
	os.WriteFile(iso, []byte("a windows iso"), 0o600)
	logbuf := &bytes.Buffer{}
	con := &console{}
	r := &rig{t: t, st: st, con: con, log: logbuf, dir: filepath.Join(dir, "state"), iso: iso, rep: &reporter{},
		disc: api.WindowsISO{Product: "Windows Server 2025", Version: "10.0.26100", DefaultLanguage: "en-US", TermsURL: api.WindowsTermsURL,
			Editions: []api.WindowsEdition{{ID: "1", Name: "Windows Server 2025 Standard Evaluation", Architecture: "x64", Evaluation: true, LicenceSHA256: strings.Repeat("a", 64)},
				{ID: "2", Name: "Windows Server 2025 Standard", Architecture: "x64", LicenceSHA256: strings.Repeat("a", 64)}}}}
	r.ed = r.disc.Editions[0]
	for _, m := range mod {
		m(r)
	}
	r.b = New(Options{Incus: st, StateDir: r.dir, Drivers: drv, Console: con, Timing: fastTiming,
		Log:         slog.New(slog.NewTextHandler(logbuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
		NewPassword: func() (string, error) { return testPassword, nil }, Free: func(string) (uint64, error) { return 1 << 40, nil }})
	return r
}

func (r *rig) job(key string, eval bool) *winbox.Job {
	ed := r.ed
	if !eval {
		ed = r.disc.Editions[1]
	}
	req := api.WindowsBoxCreate{Upload: api.UploadID(strings.Repeat("c", 64)), Edition: ed.ID, Name: "win", ProductKey: key, AcceptLicence: true,
		LicenceSHA256: ed.LicenceSHA256}
	return winbox.NewJob(r.iso, r.disc, ed, req)
}

var testLimits = map[winbox.Stage]time.Duration{winbox.StagePrepare: 5 * time.Second, winbox.StageInstall: 5 * time.Second,
	winbox.StageFinish: 5 * time.Second, winbox.StagePublish: 5 * time.Second}

func (r *rig) run(ctx context.Context, j *winbox.Job, limits map[winbox.Stage]time.Duration) (api.Box, error) {
	if limits == nil {
		limits = testLimits
	}
	return winbox.Run(ctx, r.b, j, r.rep, limits)
}

func (r *rig) workDirs() []string {
	ents, _ := os.ReadDir(filepath.Join(r.dir, "winbuild"))
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func TestBuildFromStartToBox(t *testing.T) {
	r := newRig(t)
	j := r.job("", true)
	box, err := r.run(context.Background(), j, nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if box.Name != "win" || box.Type != api.MachineVM || box.EvaluationUntil == nil || len(box.ID) != 12 {
		t.Errorf("%+v", box)
	}
	// the stages ran in order and each was announced
	var stages []string
	for _, s := range r.rep.steps {
		if strings.HasPrefix(s, winbox.StepPrefix) {
			stages = append(stages, strings.TrimPrefix(s, winbox.StepPrefix))
		}
	}
	if strings.Join(stages, ",") != "prepare,install,finish,publish" {
		t.Errorf("stages %v", stages)
	}
	// the machine is named for a client that wants to show its console
	if len(r.rep.mach) != 1 || !strings.HasPrefix(r.rep.mach[0], "provision-winbuild-") {
		t.Errorf("the installation machine is not named: %v", r.rep.mach)
	}
	if r.con.pressed != 1 {
		t.Errorf("Enter was pressed %d times (runs), want once", r.con.pressed)
	}
	// the machine had the discs and was made empty, without profiles
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	if string(r.st.files["profiles-nil"]) != "" {
		t.Errorf("the profiles were nil: Incus would then apply the default profile")
	}
	var create string
	for _, c := range r.st.calls {
		if strings.HasPrefix(c, "create ") {
			create = c
		}
	}
	if !strings.Contains(create, "empty=true") {
		t.Errorf("%s", create)
	}
	// ... and the machine and its files are gone, the image is there
	if len(r.st.insts) != 0 || len(r.workDirs()) != 0 {
		t.Errorf("left behind: %d machines, dirs %v", len(r.st.insts), r.workDirs())
	}
	props := r.st.images[strings.Repeat("ab", 32)]
	for k, v := range map[string]string{"os": "Windows", "requirements.cdrom_agent": "true", "requirements.secureboot": "false",
		"provision.managed": "true", "provision.box": "win"} {
		if props[k] != v {
			t.Errorf("property %s = %q, want %q", k, props[k], v)
		}
	}
	if props["provision.evaluation_until"] == "" {
		t.Errorf("no evaluation date")
	}
	if !strings.Contains(strings.Join(r.st.calls, "\n"), "publish "+r.rep.mach[0]+" as provision-box/v/win") {
		t.Errorf("published under the wrong alias: %v", r.st.calls)
	}
	// the discs were taken away before the second start
	var updated bool
	for _, c := range r.st.calls {
		updated = updated || strings.HasPrefix(c, "update ")
	}
	if !updated {
		t.Errorf("the discs were not taken away")
	}
	// the check had the password on its standard input
	if len(r.st.stdins) != 1 || r.st.stdins[0] != testPassword+"\n" {
		t.Errorf("stdin of the check: %q", r.st.stdins)
	}
	// the disc the machine was given held the answer file with the password
	if !bytes.Contains(r.st.files["prov-iso"], []byte(testPassword)) {
		t.Errorf("the answer file on the disc didn't have the build password")
	}
}

func TestPasswordAndKeyAreNowhereButTheAnswerFile(t *testing.T) {
	const key = "KEY12-34567-89ABC-DEFGH"
	r := newRig(t)
	j := r.job(key, false)
	box, err := r.run(context.Background(), j, nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	hay := map[string]string{
		"steps":      r.rep.all(),
		"log":        r.log.String(),
		"job":        fmt.Sprintf("%v %+v %#v %s", j, j, j, j),
		"box":        fmt.Sprintf("%+v", box),
		"request":    fmt.Sprintf("%+v %s", j.Request, j.Request),
		"calls":      strings.Join(r.st.calls, "\n"),
		"execs":      fmt.Sprint(r.st.execs),
		"images":     fmt.Sprint(r.st.images),
		"create-req": string(r.st.files["request"]),
	}
	for n, h := range hay {
		for _, secret := range []string{testPassword, key} {
			if strings.Contains(h, secret) {
				t.Errorf("%s contains %q", n, secret[:4]+"...")
			}
		}
	}
	// the check gets both on standard input
	if len(r.st.stdins) != 1 || r.st.stdins[0] != testPassword+"\n"+key+"\n" {
		t.Errorf("the check's standard input was %q", r.st.stdins)
	}
	// the product key is in the answer file for a licensed edition
	if !bytes.Contains(r.st.files["prov-iso"], []byte(key)) {
		t.Errorf("the key isn't in the answer file")
	}
}

func TestPasswordIsScrubbedFromErrors(t *testing.T) {
	r := newRig(t, func(r *rig) {})
	r.st.createErr = fmt.Errorf("Incus said no, with %s and KEY-ABCDEFGH-1234 in it", testPassword)
	j := r.job("KEY-ABCDEFGH-1234", false)
	_, err := r.run(context.Background(), j, nil)
	if err == nil {
		t.Fatal("no error")
	}
	for _, s := range []string{testPassword, "KEY-ABCDEFGH-1234"} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("the error has a secret: %v", err)
		}
	}
	if !strings.Contains(err.Error(), "prepare") {
		t.Errorf("the error doesn't name the stage: %v", err)
	}
}

func stageOf(t *testing.T, err error) winbox.Stage {
	t.Helper()
	var se *winbox.StageError
	if !errors.As(err, &se) {
		t.Fatalf("not a stage error: %v", err)
	}
	return se.Stage
}

func TestSetupThatIsStuckFails(t *testing.T) {
	r := newRig(t)
	r.st.agentAfter = time.Hour // Windows never gets to its agent
	r.st.selfStopAfter = 0
	r.con.sample = func(n int) (string, bool) { return "same picture", false }
	_, err := r.run(context.Background(), r.job("", true), nil)
	if err == nil || stageOf(t, err) != winbox.StageInstall || !strings.Contains(err.Error(), "looks stuck") {
		t.Fatalf("err = %v", err)
	}
	// the machine is kept for a look at it
	if r.st.vmCount() != 1 {
		t.Errorf("the machine of a failed build was removed at once")
	}
}

func TestSetupThatKeepsGrowingIsNotStuck(t *testing.T) {
	r := newRig(t)
	r.st.agentAfter = 150 * time.Millisecond
	r.st.selfStopAfter = 0
	r.con.sample = func(n int) (string, bool) { return "same picture", false }
	grow := make(chan struct{})
	go func() {
		for i := 0; ; i++ {
			select {
			case <-grow:
				return
			case <-time.After(5 * time.Millisecond):
				r.st.mu.Lock()
				r.st.diskUsage += 4 << 20
				r.st.mu.Unlock()
			}
		}
	}()
	defer close(grow)
	r.b.tm.SetupHang = 40 * time.Millisecond
	// the machine stops itself once the agent is there
	r.st.stopAlways = 170 * time.Millisecond
	j := r.job("", true)
	if _, err := r.run(context.Background(), j, nil); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
}

func TestSomebodyWatchingTheConsoleIsNotAHang(t *testing.T) {
	r := newRig(t)
	r.st.agentAfter = 120 * time.Millisecond
	r.st.selfStopAfter = 200 * time.Millisecond
	r.con.sample = func(n int) (string, bool) { return "", true } // somebody else holds the console
	r.b.tm.SetupHang = 30 * time.Millisecond
	if _, err := r.run(context.Background(), r.job("", true), nil); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
}

func TestStageTimeLimit(t *testing.T) {
	r := newRig(t)
	r.st.agentAfter = time.Hour
	r.st.selfStopAfter = 0
	r.b.tm.SetupHang = time.Hour
	lim := map[winbox.Stage]time.Duration{}
	for k, v := range testLimits {
		lim[k] = v
	}
	lim[winbox.StageInstall] = 80 * time.Millisecond
	_, err := r.run(context.Background(), r.job("", true), lim)
	if err == nil || stageOf(t, err) != winbox.StageInstall || !strings.Contains(err.Error(), "took longer than") {
		t.Fatalf("err = %v", err)
	}
}

func TestMachineThatStopsDuringSetupFails(t *testing.T) {
	r := newRig(t)
	r.st.agentAfter = time.Hour
	r.st.stopAlways = 10 * time.Millisecond
	_, err := r.run(context.Background(), r.job("", true), nil)
	if err == nil || stageOf(t, err) != winbox.StageInstall || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("err = %v", err)
	}
}

func TestRestartsDuringSetupAreTolerated(t *testing.T) {
	// Windows restarts itself a few times in Setup: a stop that is short is not the end
	r := newRig(t)
	r.st.agentAfter = 60 * time.Millisecond
	r.st.selfStopAfter = 150 * time.Millisecond
	done := make(chan struct{})
	defer close(done)
	go func() {
		for i := 0; i < 2; i++ {
			time.Sleep(12 * time.Millisecond)
			r.st.mu.Lock()
			for _, in := range r.st.insts {
				in.running = false
			}
			r.st.mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			r.st.mu.Lock()
			for _, in := range r.st.insts {
				if !in.running {
					in.running = true // the guest's reboot: same machine, same start time
				}
			}
			r.st.mu.Unlock()
		}
	}()
	if _, err := r.run(context.Background(), r.job("", true), nil); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
}

func TestBuildScriptThatNeverEndsFailsAndSaysWhy(t *testing.T) {
	r := newRig(t)
	r.st.selfStopAfter = 0
	r.st.buildLog = "STAGE winfsp\r\nFAIL winfsp checksum with " + testPassword + " in it\r\n"
	_, err := r.run(context.Background(), r.job("", true), nil)
	if err == nil || stageOf(t, err) != winbox.StageInstall || !strings.Contains(err.Error(), "didn't shut the machine down") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "FAIL winfsp checksum") {
		t.Errorf("the end of the log is not in the error: %v", err)
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Errorf("the password is in the error")
	}
}

func TestAPasswordFoundInTheImageFailsTheBuild(t *testing.T) {
	r := newRig(t)
	r.st.checkOut = "LEAK C:\\Windows\\Panther\\unattend-original.xml\r\nCHECK-DONE 1\r\n"
	_, err := r.run(context.Background(), r.job("", true), nil)
	if err == nil || stageOf(t, err) != winbox.StageFinish || !strings.Contains(err.Error(), "found in the image") ||
		!strings.Contains(err.Error(), "unattend-original.xml") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Errorf("the password is in the error")
	}
	if r.st.callsOf("publish") != 0 {
		t.Errorf("an image was published")
	}
}

func TestACheckThatDoesNotFinishFailsTheBuild(t *testing.T) {
	r := newRig(t)
	r.st.checkOut = "something odd\r\n"
	_, err := r.run(context.Background(), r.job("", true), nil)
	if err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Fatalf("err = %v", err)
	}
}

func TestGuestThatStopsAnsweringIsRestartedOnce(t *testing.T) {
	r := newRig(t)
	// On the second start the agent is connected and never answers, until the machine is restarted by force.
	r.b.tm.ProbeTimeout = 8 * time.Millisecond
	r.b.o.Incus = &flakyAfterSecondStart{stub: r.st}
	box, err := r.run(context.Background(), r.job("", true), nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if box.Name != "win" {
		t.Fatal("no box")
	}
	if !strings.Contains(r.rep.all(), "Restarting the installation machine (once)") {
		t.Errorf("the restart is not in the operation:\n%s", r.rep.all())
	}
	forced := 0
	r.st.mu.Lock()
	for _, c := range r.st.calls {
		if strings.Contains(c, " stop force=true") {
			forced++
		}
	}
	r.st.mu.Unlock()
	// one forced stop for the restart, one when the machine is removed at the end
	if forced != 2 {
		t.Errorf("%d forced stops, want 2", forced)
	}
}

// flakyAfterSecondStart makes the agent not answer on the second start, until the machine is restarted by force.
type flakyAfterSecondStart struct{ *stub }

func (f *flakyAfterSecondStart) Exec(ctx context.Context, name string, spec incus.ExecSpec, eio incus.ExecIO) (int, error) {
	f.mu.Lock()
	in := f.insts[name]
	stuck := in != nil && in.starts == 2 && strings.Contains(strings.Join(spec.Argv, " "), "echo up")
	f.mu.Unlock()
	if stuck {
		f.mu.Lock()
		f.execs = append(f.execs, spec.Argv)
		f.mu.Unlock()
		<-ctx.Done()
		return -1, ctx.Err()
	}
	return f.stub.Exec(ctx, name, spec, eio)
}

func TestRestartIsOnlyDoneOnce(t *testing.T) {
	r := newRig(t)
	r.st.checkHangs = true
	_, err := r.run(context.Background(), r.job("", true), nil)
	if err == nil || stageOf(t, err) != winbox.StageFinish {
		t.Fatalf("err = %v", err)
	}
	forced := 0
	r.st.mu.Lock()
	for _, c := range r.st.calls {
		if strings.Contains(c, " stop force=true") {
			forced++
		}
	}
	r.st.mu.Unlock()
	// the stop at removal of the machine comes later (it is kept), so exactly one forced stop is the restart
	if forced != 1 {
		t.Errorf("%d forced stops, want exactly 1 (the one restart)\n%v", forced, r.st.calls)
	}
	if !strings.Contains(r.rep.all(), "Restarting the installation machine (once)") {
		t.Errorf("the restart is not in the operation")
	}
}

func TestSysprepThatDoesNotShutDownFails(t *testing.T) {
	r := newRig(t)
	r.st.sysprepStops = false
	_, err := r.run(context.Background(), r.job("", true), nil)
	if err == nil || stageOf(t, err) != winbox.StageFinish || !strings.Contains(err.Error(), "sysprep didn't shut") {
		t.Fatalf("err = %v", err)
	}
}

func TestSysprepExitCodeIsReported(t *testing.T) {
	r := newRig(t)
	r.st.sysprepCode = 3
	_, err := r.run(context.Background(), r.job("", true), nil)
	if err == nil || !strings.Contains(err.Error(), "sysprep ended with code 3") {
		t.Fatalf("err = %v", err)
	}
}

func TestPublishFailureRemovesNothingItDidntMake(t *testing.T) {
	r := newRig(t)
	r.st.publishErr = errors.New("no space left")
	_, err := r.run(context.Background(), r.job("", true), nil)
	if err == nil || stageOf(t, err) != winbox.StagePublish {
		t.Fatalf("err = %v", err)
	}
	if r.st.callsOf("deleteimage") != 0 {
		t.Errorf("deleted an image that was never made")
	}
}

func TestCancelRemovesTheMachineAndTheFiles(t *testing.T) {
	r := newRig(t)
	r.st.agentAfter = time.Hour
	r.st.selfStopAfter = 0
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for r.st.vmCount() == 0 || r.st.callsOf("state ") == 0 {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	_, err := r.run(ctx, r.job("", true), nil)
	if err == nil {
		t.Fatal("no error")
	}
	if r.st.vmCount() != 0 || len(r.workDirs()) != 0 {
		t.Errorf("left behind: %d machines, %v", r.st.vmCount(), r.workDirs())
	}
}

func TestFailedBuildKeepsTheMachineThenRemovesIt(t *testing.T) {
	r := newRig(t)
	j := r.job("", true)
	r.st.agentAfter = time.Hour
	r.st.selfStopAfter = 0
	r.con.sample = func(int) (string, bool) { return "x", false }
	r.b.tm.SetupHang = 20 * time.Millisecond
	if err := r.b.Run(context.Background(), winbox.StagePrepare, j, r.rep); err != nil {
		t.Fatal(err)
	}
	r.b.Cleanup(context.Background(), j, winbox.Outcome{Err: errors.New("boom"), Stage: winbox.StageInstall, KeepFor: 60 * time.Millisecond})
	if r.st.vmCount() != 1 || len(r.workDirs()) != 1 {
		t.Fatalf("the machine and files were not kept: %d %v", r.st.vmCount(), r.workDirs())
	}
	deadline := time.Now().Add(2 * time.Second)
	for (r.st.vmCount() != 0 || len(r.workDirs()) != 0) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if r.st.vmCount() != 0 || len(r.workDirs()) != 0 {
		t.Fatalf("not removed after the time: %d %v", r.st.vmCount(), r.workDirs())
	}
}

func TestANewBuildRemovesTheMachineKeptFromAFailedOne(t *testing.T) {
	r := newRig(t)
	j := r.job("", true)
	if err := r.b.Run(context.Background(), winbox.StagePrepare, j, r.rep); err != nil {
		t.Fatal(err)
	}
	r.b.Cleanup(context.Background(), j, winbox.Outcome{Err: errors.New("boom"), KeepFor: time.Hour})
	if r.st.vmCount() != 1 {
		t.Fatal("not kept")
	}
	j2 := r.job("", true)
	if err := r.b.Run(context.Background(), winbox.StagePrepare, j2, r.rep); err != nil {
		t.Fatal(err)
	}
	if r.st.vmCount() != 1 || len(r.workDirs()) != 1 {
		t.Errorf("%d machines and %v dirs: the old one should be gone", r.st.vmCount(), r.workDirs())
	}
	r.b.Close()
}

func TestCloseStopsTheTimersAndKeepsTheMachine(t *testing.T) {
	r := newRig(t)
	j := r.job("", true)
	r.b.Run(context.Background(), winbox.StagePrepare, j, r.rep)
	r.b.Cleanup(context.Background(), j, winbox.Outcome{Err: errors.New("boom"), KeepFor: 20 * time.Millisecond})
	r.b.Close()
	time.Sleep(80 * time.Millisecond)
	if r.st.vmCount() != 1 {
		t.Errorf("the timer ran after Close")
	}
	// the next start of the daemon removes it
	r.b.Reclaim(context.Background())
	if r.st.vmCount() != 0 || len(r.workDirs()) != 0 {
		t.Errorf("Reclaim left %d machines %v", r.st.vmCount(), r.workDirs())
	}
}

func TestReclaimTouchesOnlyOurMachines(t *testing.T) {
	r := newRig(t)
	r.st.insts["provision-winbuild-aaaa"] = &sinst{name: "provision-winbuild-aaaa", config: map[string]string{KeyBuild: "aaaa"}}
	r.st.insts["my-machine"] = &sinst{name: "my-machine", config: map[string]string{}}
	r.st.insts["lookalike"] = &sinst{name: "provision-winbuild-bbbb", config: map[string]string{"user.wei.environment": "e"}}
	os.MkdirAll(filepath.Join(r.dir, "winbuild", "aaaa"), 0o755)
	r.b.Reclaim(context.Background())
	if _, ok := r.st.insts["provision-winbuild-aaaa"]; ok {
		t.Errorf("ours was not removed")
	}
	if r.st.insts["my-machine"] == nil || r.st.insts["lookalike"] == nil {
		t.Errorf("something that isn't ours was removed: %v", r.st.calls)
	}
	if len(r.workDirs()) != 0 {
		t.Errorf("the work folders stayed")
	}
	for _, c := range r.st.calls {
		if strings.Contains(c, "my-machine") || strings.Contains(c, "bbbb") {
			t.Errorf("touched %s", c)
		}
	}
}

func TestBuildMachineOnlyAnswersForOurMachines(t *testing.T) {
	r := newRig(t)
	r.st.insts["x"] = &sinst{name: "x", config: map[string]string{KeyBuild: "1"}}
	r.st.insts["y"] = &sinst{name: "y", config: map[string]string{}}
	if st, err := r.b.BuildMachine(context.Background(), "x"); err != nil || st != "Stopped" {
		t.Errorf("%q %v", st, err)
	}
	if _, err := r.b.BuildMachine(context.Background(), "y"); !errors.Is(err, ErrNotBuildMachine) {
		t.Errorf("answered for a machine that isn't ours: %v", err)
	}
	if _, err := r.b.BuildMachine(context.Background(), "nope"); !incus.IsNotFound(err) {
		t.Errorf("%v", err)
	}
}

func TestPrepareRefusesWithoutDrivers(t *testing.T) {
	r := newRig(t)
	os.Remove(filepath.Join(r.b.o.Drivers.Dir, "winfsp-9.msi"))
	j := r.job("", true)
	_, err := r.run(context.Background(), j, nil)
	if err == nil || stageOf(t, err) != winbox.StagePrepare || !strings.Contains(err.Error(), "agreed") {
		t.Fatalf("err = %v", err)
	}
	if r.st.vmCount() != 0 || len(r.workDirs()) != 0 {
		t.Errorf("left behind: %d machines %v", r.st.vmCount(), r.workDirs())
	}
}

func TestUnsupportedWindowsIsRefusedInPrepare(t *testing.T) {
	r := newRig(t)
	r.disc.Product = "Windows 11"
	_, err := r.run(context.Background(), r.job("", true), nil)
	if err == nil || stageOf(t, err) != winbox.StagePrepare || !strings.Contains(err.Error(), "virtio") {
		t.Fatalf("err = %v", err)
	}
}

func TestAvailable(t *testing.T) {
	r := newRig(t)
	if r.b.Available() != nil {
		t.Fatal("not available")
	}
	r.b.o.Check = func() error { return errors.New("no KVM") }
	if r.b.Available() == nil {
		t.Fatal("available")
	}
}

func TestImageProperties(t *testing.T) {
	r := newRig(t)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	p := ImageProperties(r.job("", true), now)
	if p["provision.evaluation_until"] != "2027-06-16" {
		t.Errorf("until = %q", p["provision.evaluation_until"])
	}
	if p := ImageProperties(r.job("k", false), now); p["provision.evaluation_until"] != "" {
		t.Errorf("a licensed box has an evaluation date")
	}
}

func TestTidyMakesGuestTextSafe(t *testing.T) {
	got := tidy("a\x1b[31mb\r\nc\x00d"+strings.Repeat("x", 5000), 100)
	if strings.ContainsAny(got, "\x1b\x00\r\n") || len(got) > 110 {
		t.Errorf("%q", got)
	}
}
