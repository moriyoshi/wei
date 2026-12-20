// Package winbuild is the builder that installs Windows in a temporary virtual
// machine from the user's own installation ISO and publishes the result as a
// box. See .agents/docs/design/windows-boxes.md for the plan and
// build/windows-iso-trial/trial.md for the trial it follows.
//
// How a build goes: the machine has an empty NVMe disk, the Windows ISO as it
// came (a USB disc that boots), our small disc with the answer file and the
// scripts, the virtio-win disc, and Incus's agent disc. Enter is pressed at the
// console for the first seconds ("Press any key to boot from CD or DVD").
// Windows Setup installs from the answer file; its first logon runs build.ps1,
// which installs the drivers, the agent, WinFsp, closes the network doors and
// shuts the machine down. The host then starts it once more, checks that no
// copy of the build password is left in it, runs sysprep, and publishes the
// stopped machine as an image.
//
// Nothing is learnt from inside the guest except what the host asks for, and
// that is little: the guest's agent is asked a few things (the fault of
// virtio-win 0.1.285 makes it stop answering after a few calls), and what
// comes back is shown as text, never used as a path or a command.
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
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/product"
	"github.com/moriyoshi/wei/internal/winbox"
)

// KeyBuild is the config key on an installation machine. A machine that has it
// is ours; the daemon removes such machines when it starts, and no other.
const KeyBuild = product.ConfigKeyPrefix + "winbuild"

// Limits are the time limits of the stages of a real build (the trial took 10, 1, 5 and 1 minutes for the last four).
var Limits = winbox.DefaultLimits

// Timing is the pace of the build. Zero fields take the defaults.
type Timing struct {
	// Poll is how often the machine's state is read.
	Poll time.Duration
	// ProbeAfter is when the first look for the guest agent is made during
	// Setup; ProbeEvery the time between looks; ProbeTimeout how long one look may take.
	ProbeAfter, ProbeEvery, ProbeTimeout time.Duration
	// SampleEvery is how often Setup's disk and picture are looked at.
	SampleEvery time.Duration
	// SetupHang is how long the disk may stay flat and the picture unchanged
	// during Setup; BuildHang how long the build script may take before the
	// machine stops itself; SysprepHang the same for sysprep.
	SetupHang, BuildHang, SysprepHang time.Duration
	// GraceStopped is how long the machine may be stopped during Setup (it
	// restarts itself a few times) before that is taken as the end.
	GraceStopped time.Duration
	// PressFor and PressEvery: Enter is pressed every PressEvery for PressFor.
	PressFor, PressEvery time.Duration
	// AgentWait is how long the second start may take to bring the agent.
	AgentWait time.Duration
	// CheckTimeout is how long the search for the password may take.
	CheckTimeout time.Duration
}

func (t Timing) withDefaults() Timing {
	def := func(p *time.Duration, v time.Duration) {
		if *p <= 0 {
			*p = v
		}
	}
	def(&t.Poll, 5*time.Second)
	def(&t.ProbeAfter, 3*time.Minute)
	def(&t.ProbeEvery, 15*time.Second)
	def(&t.ProbeTimeout, 20*time.Second)
	def(&t.SampleEvery, 30*time.Second)
	def(&t.SetupHang, 3*time.Minute)
	def(&t.BuildHang, 5*time.Minute)
	def(&t.SysprepHang, 3*time.Minute)
	def(&t.GraceStopped, 90*time.Second)
	def(&t.PressFor, 8*time.Second)
	def(&t.PressEvery, 250*time.Millisecond)
	def(&t.AgentWait, 5*time.Minute)
	def(&t.CheckTimeout, 6*time.Minute)
	return t
}

// Options is what the builder works with.
type Options struct {
	Incus incus.API
	// StateDir is the daemon's state directory; work goes under winbuild/ in it.
	StateDir string
	Drivers  *Drivers
	Console  Console
	// Check says why this server can't build (nil: it can).
	Check func() error
	Log   *slog.Logger
	// Timing is the pace; the zero value is the real one.
	Timing Timing
	Now    func() time.Time
	// NewPassword makes the build password (nil: NewPassword).
	NewPassword func() (string, error)
	// Free reads the free space of a folder (nil: the real one).
	Free box.FreeSpace
}

// Builder implements winbox.Builder.
type Builder struct {
	o  Options
	tm Timing

	mu     sync.Mutex
	runs   map[*winbox.Job]*run
	kept   map[string]*run // failed builds' machines, kept for a look
	timers map[string]*time.Timer
	closed bool
}

// New makes a Builder.
func New(o Options) *Builder {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.NewPassword == nil {
		o.NewPassword = NewPassword
	}
	return &Builder{o: o, tm: o.Timing.withDefaults(), runs: map[*winbox.Job]*run{}, kept: map[string]*run{}, timers: map[string]*time.Timer{}}
}

// run is what one build has made and knows. The password and the key live here
// and in the answer file on the build disc, nowhere else.
type run struct {
	id       string
	vm       string
	dir      string
	password string
	key      string
	paths    Paths
	pool     string

	created   bool
	restarted bool
	imageFP   string
	published bool
	agentSeen bool
}

// Available implements winbox.Builder.
func (b *Builder) Available() error {
	if b.o.Check != nil {
		return b.o.Check()
	}
	return nil
}

// Precheck implements winbox.Prechecker: the drivers must be here, or the
// person must have agreed to fetch them.
func (b *Builder) Precheck(req api.WindowsBoxCreate) *winbox.Refusal {
	missing := b.o.Drivers.Missing()
	if len(missing) == 0 || req.FetchDrivers {
		return nil
	}
	var what []string
	var size int64
	for _, m := range missing {
		what = append(what, fmt.Sprintf("%s from %s", m.Name, m.Maker))
		size += m.Size
	}
	return &winbox.Refusal{Pointer: "/fetch_drivers", Reason: fmt.Sprintf(
		"the drivers the installed Windows needs aren't on this computer: %s (about %d MB). Agree to the download (fetch_drivers), or put a virtio-win.iso in %s",
		strings.Join(what, " and "), size>>20, b.o.Drivers.Dir)}
}

// Close stops the timers of kept machines. The machines stay for the next
// start of the daemon to remove (Reclaim).
func (b *Builder) Close() {
	b.mu.Lock()
	b.closed = true
	for _, t := range b.timers {
		t.Stop()
	}
	b.mu.Unlock()
}

func (b *Builder) workRoot() string { return filepath.Join(b.o.StateDir, "winbuild") }

// Reclaim removes what a build that was cut short (by a stop of the daemon,
// or a crash) left: the machines that have KeyBuild, and the work folders.
// A build doesn't go on after a restart. It touches nothing else.
func (b *Builder) Reclaim(ctx context.Context) {
	insts, err := b.o.Incus.ListInstancesLight(ctx)
	if err != nil {
		b.o.Log.Warn("windows build: can't list machines to clean up", "error", err)
		return
	}
	for _, in := range insts {
		if in.Config[KeyBuild] == "" {
			continue
		}
		b.o.Log.Info("windows build: removing a machine left by an earlier build", "machine", in.Name)
		b.removeVM(ctx, in.Name)
	}
	if ents, err := os.ReadDir(b.workRoot()); err == nil {
		for _, e := range ents {
			_ = os.RemoveAll(filepath.Join(b.workRoot(), e.Name()))
		}
	}
}

// ErrNotBuildMachine says an instance is not an installation machine of ours.
var ErrNotBuildMachine = errors.New("not an installation machine")

// BuildMachine reads an installation machine of ours, for a client that wants
// to show its console. It refuses any machine that is not one.
func (b *Builder) BuildMachine(ctx context.Context, name string) (state string, err error) {
	in, _, err := b.o.Incus.GetInstanceLight(ctx, name)
	if err != nil {
		return "", err
	}
	if in.Config[KeyBuild] == "" {
		return "", ErrNotBuildMachine
	}
	return in.Status, nil
}

func (b *Builder) get(j *winbox.Job) *run {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.runs[j]
}

// Run implements winbox.Builder.
func (b *Builder) Run(ctx context.Context, st winbox.Stage, j *winbox.Job, rep winbox.Reporter) (err error) {
	var r *run
	if st == winbox.StagePrepare {
		r = &run{key: j.ProductKey()}
		b.mu.Lock()
		b.runs[j] = r // registered first, so Cleanup finds whatever prepare made
		b.mu.Unlock()
	} else if r = b.get(j); r == nil {
		return errors.New("internal error: the build has no state")
	}
	start := b.o.Now()
	defer func() {
		err = b.scrub(r, err)
		if err == nil {
			rep.Progress(fmt.Sprintf("Stage %s took %s", st, b.o.Now().Sub(start).Round(time.Second)), -1)
		}
	}()
	switch st {
	case winbox.StagePrepare:
		return b.prepare(ctx, j, r, rep)
	case winbox.StageInstall:
		return b.install(ctx, j, r, rep)
	case winbox.StageFinish:
		return b.finish(ctx, j, r, rep)
	case winbox.StagePublish:
		return b.publish(ctx, j, r, rep)
	}
	return fmt.Errorf("unknown stage %q", st)
}

// scrub is the last defence: whatever came up from the guest or from an error
// below, the password and the key are not in what is stored and shown.
func (b *Builder) scrub(r *run, err error) error {
	if err == nil || r == nil {
		return err
	}
	msg := err.Error()
	out := msg
	for _, s := range []string{r.password, r.key} {
		if len(s) >= 8 {
			out = strings.ReplaceAll(out, s, api.RedactedValue)
		}
	}
	if out == msg {
		return err
	}
	return errors.New(out)
}

// ---------------------------------------------------------------- prepare

func (b *Builder) prepare(ctx context.Context, j *winbox.Job, r *run, rep winbox.Reporter) error {
	osDir, err := VirtioOSDir(j.Disc)
	if err != nil {
		return err
	}
	// One build at a time, and a machine kept from a failed one is not kept for ever.
	b.removeKept(ctx)

	rep.Progress("Checking the drivers", -1)
	paths, err := b.o.Drivers.Ensure(ctx, j.Request.FetchDrivers, func(msg string, pct int) { rep.Progress(msg, pct) })
	if err != nil {
		return err
	}
	r.paths = paths
	if paths.VirtioDropped {
		rep.Step("Using the virtio-win.iso that was put in the drivers folder (not checked against a known version)")
	}
	msi, err := os.ReadFile(paths.WinFsp)
	if err != nil {
		return err
	}
	pw, err := b.o.NewPassword()
	if err != nil {
		return err
	}
	r.password = pw

	id, err := randomID()
	if err != nil {
		return err
	}
	r.id = id
	r.vm = "provision-winbuild-" + id
	r.dir = filepath.Join(b.workRoot(), id)
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return err
	}
	// 20 GiB of Windows' own file plus the disks: the disk in Incus's pool is made by Incus, but the files here are small.
	if err := box.CheckSpace(b.o.Free, r.dir, 256<<20, "the build's files"); err != nil {
		return err
	}

	files, err := Answer(AnswerParams{
		Language: Language(j.Disc), ImageIndex: j.Edition.ID, Password: pw, ProductKey: r.key, VirtioOS: osDir,
		WinFspName: filepath.Base(paths.WinFsp), WinFspSHA256: paths.WinFspSHA256, WinFsp: msi,
	})
	if err != nil {
		return err
	}
	provISO := filepath.Join(r.dir, "provision.iso")
	f, err := os.OpenFile(provISO, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := WriteDisc(f, files); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// The ISO is attached unchanged. Incus treats a file as a disc only when its name ends in .iso, and the
	// upload is named by its hash: a hard link (or a symbolic link across file systems) under a proper name.
	winISO := filepath.Join(r.dir, "windows.iso")
	if err := os.Link(j.ISOPath, winISO); err != nil {
		if err := os.Symlink(j.ISOPath, winISO); err != nil {
			return fmt.Errorf("make the ISO available to Incus: %w", err)
		}
	}
	virtioISO := filepath.Join(r.dir, "virtio-win.iso")
	if err := os.Symlink(paths.Virtio, virtioISO); err != nil {
		return err
	}
	spares := map[string]string{"spare-scsi": filepath.Join(r.dir, "spare-scsi.img"), "spare-blk": filepath.Join(r.dir, "spare-blk.img")}
	for _, p := range spares {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			return err
		}
		if err := os.Truncate(p, 64<<20); err != nil {
			return err
		}
	}

	pool, err := b.o.Incus.DefaultPool(ctx)
	if err != nil {
		return fmt.Errorf("find the storage pool: %w", err)
	}
	r.pool = pool
	req := iapi.InstancesPost{Name: r.vm, Type: iapi.InstanceTypeVM, Start: false}
	req.Profiles = []string{} // none: the machine has no network, and needs none
	req.Description = "wei: temporary machine that installs a Windows box; it is removed when the build ends"
	req.Config = map[string]string{
		"limits.cpu": "4", "limits.memory": "2560MiB", "security.secureboot": "false", "image.os": "Windows",
		"boot.autostart": "false", KeyBuild: id,
	}
	req.Devices = map[string]map[string]string{
		"root":       {"type": "disk", "path": "/", "pool": pool, "size": fmt.Sprintf("%dGiB", j.DiskGiB), "io.bus": "nvme"},
		"win-iso":    {"type": "disk", "source": winISO, "io.bus": "usb", "boot.priority": "10"},
		"prov-iso":   {"type": "disk", "source": provISO, "io.bus": "usb", "boot.priority": "5"},
		"virtio-iso": {"type": "disk", "source": virtioISO, "io.bus": "usb"},
		"agent":      {"type": "disk", "source": "agent:config"},
		// A virtio-scsi and a virtio-blk disk, so that Windows binds the boot-critical storage drivers to a real
		// device when the drivers go in (as the trial's last runs had it). They are removed after the build.
		"spare-scsi": {"type": "disk", "source": spares["spare-scsi"], "io.bus": "virtio-scsi"},
		"spare-blk":  {"type": "disk", "source": spares["spare-blk"], "io.bus": "virtio-blk"},
	}
	rep.Progress("Making the installation machine", -1)
	r.created = true // from here on Cleanup removes it, whatever happens
	if err := b.o.Incus.CreateInstance(ctx, req, incus.ImageRef{Empty: true}, nil); err != nil {
		return fmt.Errorf("make the installation machine: %w", err)
	}
	winbox.Machine(rep, r.vm, "The installation machine is "+r.vm+"; its console shows the installation")
	return nil
}

func randomID() (string, error) {
	b := make([]byte, 5)
	if _, err := io.ReadFull(randReader, b); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", b), nil
}

// ---------------------------------------------------------------- install

// status reads the machine's state without asking its agent.
func (b *Builder) status(ctx context.Context, vm string) (string, error) {
	in, _, err := b.o.Incus.GetInstanceLight(ctx, vm)
	if err != nil {
		return "", err
	}
	return in.Status, nil
}

func (b *Builder) start(ctx context.Context, vm string) error {
	return b.o.Incus.SetState(ctx, vm, iapi.InstanceStatePut{Action: "start", Timeout: 60})
}

func (b *Builder) forceStop(ctx context.Context, vm string) error {
	return b.o.Incus.SetState(ctx, vm, iapi.InstanceStatePut{Action: "stop", Force: true, Timeout: 60})
}

func (b *Builder) sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(d):
		return nil
	}
}

// agentResult is what one look for the guest agent found.
type agentResult int

const (
	agentOffline agentResult = iota // Incus says the agent isn't running (yet)
	agentUp                         // it answered
	agentStuck                      // it is connected and didn't answer in time
)

var offlineMsg = "agent isn't currently running"

// probe asks the guest agent for the smallest thing there is. When the agent
// isn't there Incus answers at once and the guest is not touched.
func (b *Builder) probe(ctx context.Context, vm string) (agentResult, error) {
	pctx, cancel := context.WithTimeout(ctx, b.tm.ProbeTimeout)
	defer cancel()
	var out bytes.Buffer
	code, err := b.o.Incus.Exec(pctx, vm, incus.ExecSpec{Argv: []string{"cmd.exe", "/c", "echo", "up"}}, incus.ExecIO{Stdout: &out})
	switch {
	case ctx.Err() != nil:
		return agentOffline, context.Cause(ctx)
	case err == nil && code == 0:
		return agentUp, nil
	case err != nil && strings.Contains(err.Error(), offlineMsg):
		return agentOffline, nil
	case err != nil && incus.IsNotFound(err):
		return agentOffline, err
	}
	return agentStuck, nil
}

func (b *Builder) install(ctx context.Context, j *winbox.Job, r *run, rep winbox.Reporter) error {
	if err := b.start(ctx, r.vm); err != nil {
		return fmt.Errorf("start the installation machine: %w", err)
	}
	startedAt := b.o.Now()
	// "Press any key to boot from CD or DVD": the window is about 3 s long and starts about 3 s after the start.
	pctx, stopPress := context.WithCancel(ctx)
	defer stopPress()
	pressed := make(chan error, 1)
	go func() { pressed <- b.o.Console.PressEnter(pctx, r.vm, b.tm.PressFor, b.tm.PressEvery) }()
	rep.Progress("Windows Setup is starting", -1)

	var det = hangDetector{window: b.tm.SetupHang}
	var stoppedSince time.Time
	var lastSample, lastProbe time.Time
	pressDone := false
	for {
		if err := b.sleep(ctx, b.tm.Poll); err != nil {
			return err
		}
		if !pressDone {
			select {
			case err := <-pressed:
				pressDone = true
				if err != nil && ctx.Err() == nil {
					return fmt.Errorf("answer the boot prompt: %w", err)
				}
			default:
			}
		}
		now := b.o.Now()
		st, err := b.status(ctx, r.vm)
		if err != nil {
			return fmt.Errorf("read the installation machine: %w", err)
		}
		if st == "Stopped" || st == "Error" {
			if stoppedSince.IsZero() {
				stoppedSince = now
			}
			if now.Sub(stoppedSince) >= b.tm.GraceStopped {
				return errors.New("the installation machine stopped before Windows had installed the drivers (Setup failed or Windows shut itself down; the console shows what it said)")
			}
			continue
		}
		stoppedSince = time.Time{}

		if now.Sub(startedAt) >= b.tm.ProbeAfter && now.Sub(lastProbe) >= b.tm.ProbeEvery {
			lastProbe = now
			res, err := b.probe(ctx, r.vm)
			if err != nil {
				return err
			}
			if res != agentOffline {
				// Windows has started its agent: Setup is over, the first logon has run build.ps1 as far as the drivers.
				// (A connected agent that doesn't answer is the known fault; the build goes on regardless.)
				r.agentSeen = res == agentUp
				return b.drivers(ctx, j, r, rep)
			}
		}
		if now.Sub(lastSample) >= b.tm.SampleEvery {
			lastSample = now
			disk := b.diskUsage(ctx, r)
			hash, watched, serr := b.o.Console.Sample(ctx, r.vm)
			if serr != nil && ctx.Err() == nil {
				b.o.Log.Debug("windows build: no picture", "error", serr)
			}
			still, hung := det.Observe(now, disk, hash, watched)
			rep.Progress(fmt.Sprintf("Windows Setup: %s used on the disk", human(disk)), -1)
			if hung {
				return fmt.Errorf("the Windows Setup looks stuck: the disk didn't grow and the screen didn't change for %s (look at the console)", dur(still))
			}
		}
	}
}

func human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%d KiB", n>>10)
}

// diskUsage is the bytes the root disk uses, 0 when Incus can't say.
func (b *Builder) diskUsage(ctx context.Context, r *run) int64 {
	n, err := b.o.Incus.VMDiskUsage(ctx, r.pool, r.vm)
	if err != nil {
		return 0
	}
	return n
}

// ---------------------------------------------------------------- drivers

// drivers waits for build.ps1 to finish: it shuts the machine down.
func (b *Builder) drivers(ctx context.Context, j *winbox.Job, r *run, rep winbox.Reporter) error {
	rep.Progress("Installing the drivers, the agent and WinFsp in Windows", -1)
	start := b.o.Now()
	for {
		st, err := b.status(ctx, r.vm)
		if err != nil {
			return fmt.Errorf("read the installation machine: %w", err)
		}
		if st == "Stopped" {
			return nil
		}
		if b.o.Now().Sub(start) >= b.tm.BuildHang {
			return fmt.Errorf("the build script didn't shut the machine down in %s%s", dur(b.tm.BuildHang), b.guestLogTail(ctx, r))
		}
		if err := b.sleep(ctx, b.tm.Poll); err != nil {
			return err
		}
	}
}

// guestLogTail reads the end of the build's log from the guest, for an error
// message. It is guest text: it is shown, never used. It asks once.
func (b *Builder) guestLogTail(ctx context.Context, r *run) string {
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	data, err := b.o.Incus.ReadFile(rctx, r.vm, `C:\Windows\Temp\provision-build.log`, 64<<10)
	if err != nil || len(data) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > 12 {
		lines = lines[len(lines)-12:]
	}
	return "; the end of the build log: " + tidy(strings.Join(lines, " | "), 1200)
}

// tidy makes guest text safe to show: printable characters only, bounded.
func tidy(s string, max int) string {
	var sb strings.Builder
	for _, c := range s {
		switch {
		case c == '\t' || c == '\n' || c == '\r':
			sb.WriteByte(' ')
		case c < 0x20 || c == 0x7f:
		default:
			sb.WriteRune(c)
		}
		if sb.Len() >= max {
			sb.WriteString("...")
			break
		}
	}
	return strings.TrimSpace(sb.String())
}

// ---------------------------------------------------------------- finish

func (b *Builder) finish(ctx context.Context, j *winbox.Job, r *run, rep winbox.Reporter) error {
	// Take away everything but the root disk and the agent: the machine is what the box will be.
	rep.Progress("Taking the installation discs away", -1)
	inst, etag, err := b.o.Incus.GetInstanceLight(ctx, r.vm)
	if err != nil {
		return err
	}
	put := inst.Writable()
	devs := map[string]map[string]string{}
	for n, d := range put.Devices {
		if n == "root" || n == "agent" {
			devs[n] = d
		}
	}
	put.Devices = devs
	if err := b.o.Incus.UpdateInstance(ctx, r.vm, put, etag); err != nil {
		return fmt.Errorf("take the installation discs away: %w", err)
	}

	rep.Progress("Starting the installed Windows once more", -1)
	if err := b.start(ctx, r.vm); err != nil {
		return fmt.Errorf("start the installed machine: %w", err)
	}
	if err := b.waitAgent(ctx, r, rep, b.tm.AgentWait); err != nil {
		return err
	}

	rep.Progress("Looking for copies of the build password in the image", -1)
	if err := b.guest(ctx, r, rep, func(ctx context.Context) error { return b.checkLeaks(ctx, r) }); err != nil {
		return err
	}

	rep.Progress("Generalizing Windows (sysprep)", -1)
	sctx, cancel := context.WithTimeout(ctx, b.tm.SysprepHang)
	defer cancel()
	cmd := `del /f /q C:\Windows\Temp\check.ps1 & C:\Windows\System32\Sysprep\sysprep.exe /generalize /oobe /shutdown /quiet /unattend:C:\Windows\Temp\oobe-unattend.xml`
	var out bytes.Buffer
	code, err := b.o.Incus.Exec(sctx, r.vm, incus.ExecSpec{Argv: []string{"cmd.exe", "/c", cmd}}, incus.ExecIO{Stdout: &out, Stderr: &out})
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if err == nil && code != 0 {
		return fmt.Errorf("sysprep ended with code %d%s", code, b.sysprepLog(ctx, r, out.String()))
	}
	// An error here is how the end looks when the machine shuts down under the command: look at the state instead.
	start := b.o.Now()
	for {
		st, err := b.status(ctx, r.vm)
		if err != nil {
			return err
		}
		if st == "Stopped" {
			return nil
		}
		if b.o.Now().Sub(start) >= b.tm.SysprepHang {
			return fmt.Errorf("sysprep didn't shut the machine down in %s%s", dur(b.tm.SysprepHang), b.sysprepLog(ctx, r, out.String()))
		}
		if err := b.sleep(ctx, b.tm.Poll); err != nil {
			return err
		}
	}
}

// sysprepLog reads the end of sysprep's own logs in the guest to say why it
// didn't finish. The text is the guest's: it is only shown, bounded and
// printable, never used as a path or a command.
func (b *Builder) sysprepLog(ctx context.Context, r *run, out string) string {
	var parts []string
	if t := tidy(out, 200); t != "" {
		parts = append(parts, "output: "+t)
	}
	for _, f := range []struct{ name, path string }{
		{"error log", `C:\Windows\System32\Sysprep\Panther\setuperr.log`},
		{"log", `C:\Windows\System32\Sysprep\Panther\setupact.log`},
	} {
		rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		data, err := b.o.Incus.ReadFile(rctx, r.vm, f.path, 32<<10)
		cancel()
		if err != nil {
			parts = append(parts, "can't read sysprep's "+f.name+": "+tidy(err.Error(), 120))
			continue
		}
		if len(strings.TrimSpace(string(data))) == 0 {
			continue
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) > 5 {
			lines = lines[len(lines)-5:]
		}
		parts = append(parts, "sysprep's "+f.name+": "+tidy(strings.Join(lines, " | "), 700))
	}
	if len(parts) == 0 {
		return ""
	}
	return "; " + strings.Join(parts, "; ")
}

// waitAgent waits for the guest agent after a start. Looks that find it stuck
// are counted; three in a row restart the machine, once per build (the fault
// of virtio-win 0.1.285 stopped the agent in the trial, and a forced restart
// brought it back). Both are told in the operation.
func (b *Builder) waitAgent(ctx context.Context, r *run, rep winbox.Reporter, wait time.Duration) error {
	deadline := b.o.Now().Add(wait)
	stuck := 0
	for {
		res, err := b.probe(ctx, r.vm)
		if err != nil {
			return err
		}
		switch res {
		case agentUp:
			return nil
		case agentStuck:
			stuck++
			if stuck >= 3 {
				if err := b.restartOnce(ctx, r, rep, "the guest agent didn't answer three times"); err != nil {
					return err
				}
				stuck = 0
				deadline = b.o.Now().Add(wait)
			}
		default:
			stuck = 0
		}
		if b.o.Now().After(deadline) {
			return fmt.Errorf("the installed Windows didn't bring its agent up in %s", dur(wait))
		}
		if err := b.sleep(ctx, b.tm.Poll); err != nil {
			return err
		}
	}
}

// restartOnce restarts the machine by force, the first time only.
func (b *Builder) restartOnce(ctx context.Context, r *run, rep winbox.Reporter, why string) error {
	if r.restarted {
		return fmt.Errorf("%s, after the machine had been restarted once already", why)
	}
	r.restarted = true
	rep.Step("Restarting the installation machine (once): " + why + ". This is a known fault of the virtio-win 0.1.285 drivers.")
	if err := b.forceStop(ctx, r.vm); err != nil {
		return err
	}
	return b.start(ctx, r.vm)
}

// guest runs fn, a call into the guest, again once when it times out, and when it
// still does, restarts the machine once and tries twice more.
func (b *Builder) guest(ctx context.Context, r *run, rep winbox.Reporter, fn func(context.Context) error) error {
	var last error
	for round := 0; round < 2; round++ {
		for try := 0; try < 2; try++ {
			err := fn(ctx)
			if err == nil {
				return nil
			}
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			var te *timeoutError
			if !errors.As(err, &te) {
				return err
			}
			last = err
		}
		if round == 0 {
			if err := b.restartOnce(ctx, r, rep, "a call to the guest agent timed out twice"); err != nil {
				return err
			}
			if err := b.waitAgent(ctx, r, rep, b.tm.AgentWait); err != nil {
				return err
			}
		}
	}
	return last
}

type timeoutError struct{ what string }

func (e *timeoutError) Error() string { return e.what + " timed out" }

// checkLeaks pushes the check script, runs it with the secrets on its standard
// input, and fails the build when it names a file that has one.
func (b *Builder) checkLeaks(ctx context.Context, r *run) error {
	pctx, cancel := context.WithTimeout(ctx, b.tm.CheckTimeout)
	defer cancel()
	if err := b.o.Incus.WriteFile(pctx, r.vm, `C:\Windows\Temp\check.ps1`, bytes.NewReader(CheckScript()), incus.FileMeta{Mode: 0o600}); err != nil {
		if pctx.Err() != nil && ctx.Err() == nil {
			return &timeoutError{"pushing the check script"}
		}
		return fmt.Errorf("put the check script in the machine: %w", err)
	}
	stdin := r.password + "\n"
	if r.key != "" {
		stdin += r.key + "\n"
	}
	var out bytes.Buffer
	code, err := b.o.Incus.Exec(pctx, r.vm,
		incus.ExecSpec{Argv: []string{"powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", `C:\Windows\Temp\check.ps1`}},
		incus.ExecIO{Stdin: strings.NewReader(stdin), Stdout: &limitedWriter{w: &out, n: 256 << 10}, Stderr: io.Discard})
	if err != nil {
		if pctx.Err() != nil && ctx.Err() == nil {
			return &timeoutError{"the search for the build password"}
		}
		return fmt.Errorf("run the check in the machine: %w", err)
	}
	leaks, done := ParseCheck(out.String())
	if len(leaks) > 0 {
		return fmt.Errorf("the build password was found in the image, in %s; the box was not made", strings.Join(leaks, ", "))
	}
	if code != 0 || !done {
		return fmt.Errorf("the check for the build password did not finish (exit code %d)", code)
	}
	return nil
}

// ParseCheck reads the output of check.ps1: the paths it reported (cleaned for
// display) and whether it finished with no leak counted. The output is guest
// text and the paths are only ever shown.
func ParseCheck(out string) (leaks []string, done bool) {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "LEAK "):
			if len(leaks) < 5 {
				leaks = append(leaks, tidy(strings.TrimPrefix(line, "LEAK "), 200))
			}
		case line == "CHECK-DONE 0":
			done = true
		case strings.HasPrefix(line, "CHECK-DONE "):
			if len(leaks) == 0 {
				leaks = append(leaks, "files that it didn't name")
			}
		}
	}
	return leaks, done
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n <= 0 {
		return len(p), nil
	}
	q := p
	if len(q) > l.n {
		q = q[:l.n]
	}
	l.n -= len(q)
	_, err := l.w.Write(q)
	return len(p), err
}

// ---------------------------------------------------------------- publish

// BoxAlias is the alias of the image of a box of ours.
func BoxAlias(name api.BoxName) string { return box.LocalAlias(string(name), "", api.MachineVM) }

// ImageProperties are the properties of the box's image: what makes it a Windows
// box of ours, and when an evaluation ends.
func ImageProperties(j *winbox.Job, now time.Time) map[string]string {
	props := map[string]string{
		"os": "Windows", "requirements.cdrom_agent": "true", "requirements.secureboot": "false",
		"description": j.Edition.Name, box.PropManaged: "true", box.PropName: string(j.Request.Name),
	}
	if j.Edition.Evaluation {
		props[box.PropEvaluationUntil] = now.UTC().AddDate(0, 0, winbox.EvaluationDays).Format("2006-01-02")
	}
	return props
}

func (b *Builder) publish(ctx context.Context, j *winbox.Job, r *run, rep winbox.Reporter) error {
	if st, err := b.status(ctx, r.vm); err != nil {
		return err
	} else if st != "Stopped" {
		return fmt.Errorf("the machine is %s, not stopped", strings.ToLower(st))
	}
	rep.Progress("Making the image", -1)
	now := b.o.Now()
	alias := BoxAlias(j.Request.Name)
	fp, err := b.o.Incus.PublishInstance(ctx, r.vm, alias, ImageProperties(j, now))
	if err != nil {
		return fmt.Errorf("publish the image: %w", err)
	}
	r.imageFP, r.published = fp, true
	img, err := b.o.Incus.GetImage(ctx, fp)
	if err != nil {
		return err
	}
	id := fp
	if len(id) > 12 {
		id = id[:12]
	}
	bx := api.Box{ID: id, Name: j.Request.Name, Type: api.MachineVM, Description: j.Edition.Name, SizeBytes: img.Size, AddedAt: img.UploadedAt}
	if t, perr := time.Parse("2006-01-02", img.Properties[box.PropEvaluationUntil]); perr == nil {
		bx.EvaluationUntil = &t
	}
	j.Box = bx
	return nil
}

// ---------------------------------------------------------------- cleanup

// Cleanup implements winbox.Builder.
func (b *Builder) Cleanup(ctx context.Context, j *winbox.Job, o winbox.Outcome) {
	b.mu.Lock()
	r := b.runs[j]
	delete(b.runs, j)
	b.mu.Unlock()
	if r == nil {
		return
	}
	failed := o.Err != nil
	if failed && r.published && r.imageFP != "" {
		// The image is not a box that anybody asked to keep: a cancel or a failure after publishing.
		if err := b.o.Incus.DeleteImage(ctx, r.imageFP); err != nil && !incus.IsNotFound(err) {
			b.o.Log.Warn("windows build: can't remove the image of a build that ended", "error", err)
		}
	}
	if failed && o.KeepFor > 0 && r.created {
		b.keep(r, o.KeepFor)
		return
	}
	b.discard(ctx, r)
}

// keep leaves the machine of a failed build for a look at its console, and
// removes it later.
func (b *Builder) keep(r *run, d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.kept[r.vm] = r
	b.timers[r.vm] = time.AfterFunc(d, func() {
		b.mu.Lock()
		delete(b.kept, r.vm)
		delete(b.timers, r.vm)
		b.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		b.discard(ctx, r)
	})
}

// removeKept removes the machines of failed builds that are still kept.
func (b *Builder) removeKept(ctx context.Context) {
	b.mu.Lock()
	kept := b.kept
	b.kept = map[string]*run{}
	for _, t := range b.timers {
		t.Stop()
	}
	b.timers = map[string]*time.Timer{}
	b.mu.Unlock()
	for _, r := range kept {
		b.discard(ctx, r)
	}
}

// discard removes the machine and the build's files.
func (b *Builder) discard(ctx context.Context, r *run) {
	if r.created {
		b.removeVM(ctx, r.vm)
	}
	if r.dir != "" {
		if err := os.RemoveAll(r.dir); err != nil {
			b.o.Log.Warn("windows build: can't remove the build's files", "error", err)
		}
	}
}

func (b *Builder) removeVM(ctx context.Context, vm string) {
	if err := b.forceStop(ctx, vm); err != nil && !incus.IsNotFound(err) {
		b.o.Log.Debug("windows build: stop before removing", "machine", vm, "error", err)
	}
	if err := b.o.Incus.DeleteInstance(ctx, vm); err != nil && !incus.IsNotFound(err) {
		b.o.Log.Warn("windows build: can't remove the installation machine", "machine", vm, "error", err)
	}
}

// dur writes a time for a message: whole seconds from ten seconds up.
func dur(d time.Duration) string {
	if d >= 10*time.Second {
		return d.Round(time.Second).String()
	}
	return d.Round(time.Millisecond).String()
}
