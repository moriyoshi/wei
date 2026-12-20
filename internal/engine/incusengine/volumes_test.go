package incusengine

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	iapi "github.com/lxc/incus/v7/shared/api"
	"github.com/ulikunitz/xz"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/volumes"
)

// lateVolumes lets the engine (made first) reach the service that needs the engine.
type lateVolumes struct {
	svc *atomic.Pointer[volumes.Service]
}

func (l lateVolumes) VolumeDevices(ctx context.Context, env, m string) ([]machine.VolumeDevice, error) {
	if s := l.svc.Load(); s != nil {
		return s.VolumeDevices(ctx, env, m)
	}
	return nil, nil
}

func (l lateVolumes) MachineGone(ctx context.Context, env, m string) {
	if s := l.svc.Load(); s != nil {
		s.MachineGone(ctx, env, m)
	}
}

// rigHost follows the rig's engine across restarts.
type rigHost struct{ r *rig }

func (h rigHost) get() volumes.EngineHost {
	return volumes.EngineHost{Engine: h.r.eng, Volumer: h.r.eng}
}
func (h rigHost) Machines(ctx context.Context, env string) ([]volumes.MachineInfo, error) {
	return h.get().Machines(ctx, env)
}
func (h rigHost) Apply(ctx context.Context, env, m string) ([]engine.VolumeAttach, error) {
	return h.get().Apply(ctx, env, m)
}
func (h rigHost) Support(ctx context.Context, env, m string) string {
	return h.get().Support(ctx, env, m)
}

type volRig struct {
	*rig
	svc  *atomic.Pointer[volumes.Service]
	cl   atomic.Pointer[changelog.Log]
	dir  string
	opts []rigOpt
}

func newVolRig(t *testing.T) *volRig {
	t.Helper()
	v := &volRig{svc: &atomic.Pointer[volumes.Service]{}}
	v.opts = []rigOpt{func(o *Options) { o.Volumes = lateVolumes{v.svc} }}
	v.rig = newRig(t, v.opts...)
	v.dir = t.TempDir()
	v.newService()
	return v
}

func (v *volRig) newService() *volumes.Service {
	v.t.Helper()
	cl, err := changelog.Open(changelog.Options{Dir: v.dir})
	if err != nil {
		v.t.Fatal(err)
	}
	v.t.Cleanup(cl.Close)
	if old := v.cl.Swap(cl); old != nil {
		old.Close()
	}
	s, err := volumes.New(volumes.Options{Dir: v.dir, Storage: &volumes.IncusStorage{Incus: v.inc}, Host: rigHost{v.rig}, Every: time.Hour, Changes: cl})
	if err != nil {
		v.t.Fatal(err)
	}
	v.svc.Store(s)
	return s
}

func (v *volRig) service() *volumes.Service { return v.svc.Load() }

// changes is the change log of the environment "shop", newest first.
func (v *volRig) changes() []api.ChangeEntry {
	v.t.Helper()
	l, err := v.cl.Load().List(changelog.Query{Environment: "shop", Limit: 500})
	if err != nil {
		v.t.Fatal(err)
	}
	return l.Entries
}

func (v *volRig) instance(env, name string) (devices map[string]map[string]string, status string) {
	v.t.Helper()
	inst, ok := v.inc.Instance(machine.InstanceName(env, name))
	if !ok {
		v.t.Fatalf("no instance for %s/%s", env, name)
	}
	return inst.Devices, inst.Status
}

func (v *volRig) volDevice(env, name, volume string) map[string]string {
	d, _ := v.instance(env, name)
	return d[machine.VolumeDeviceName(volume)]
}

func vol(name string, members ...api.VolumeMemberSpec) api.VolumeRequest {
	return api.VolumeRequest{Name: api.Name(name), Members: members}
}

func TestSharedVolumeIsAttachedToItsMembersReadWriteAndReadOnly(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	v.put("shop", machineSpec("a"), machineSpec("b"), machineSpec("c"))
	if _, err := v.service().Create(ctx, "shop", vol("data", api.VolumeMemberSpec{Machine: "a", Path: "/srv/data"}, api.VolumeMemberSpec{Machine: "b", Access: api.VolumeRO}), "person"); err != nil {
		t.Fatal(err)
	}
	// The volume is an Incus custom volume of ours, marked, before any machine exists.
	obj := machine.VolumeObjectName("shop", "data")
	got, err := v.inc.GetStorageVolume(ctx, "default", obj)
	if err != nil || got.Config["user.wei.managed"] != "true" || got.Config["user.wei.environment"] != "shop" {
		t.Fatalf("the Incus volume: %+v %v", got, err)
	}
	// Found on a real Incus in a container (e2e podman): security.shifted needs idmapped mounts, which that host lacks, and the
	// device then fails to start. The volume does not ask for it (the fake fails a shifted one like that host; see incustest).
	if _, ok := got.Config["security.shifted"]; ok {
		t.Errorf("the volume asks for shifted ids: %v", got.Config)
	}
	v.ok(v.eng.Up(ctx, "shop", upReq()))

	a, b := v.volDevice("shop", "a", "data"), v.volDevice("shop", "b", "data")
	if a["source"] != obj || a["pool"] != "default" || a["path"] != "/srv/data" || a["readonly"] != "" {
		t.Errorf("a: %v", a)
	}
	if b["path"] != "/mnt/volumes/data" || b["readonly"] != "true" {
		t.Errorf("b: %v", b)
	}
	if c := v.volDevice("shop", "c", "data"); c != nil {
		t.Errorf("c is not a member and has %v", c)
	}
	// Incus knows who uses it.
	got, _ = v.inc.GetStorageVolume(ctx, "default", obj)
	if len(got.UsedBy) != 2 {
		t.Errorf("used by %v", got.UsedBy)
	}
	vv, err := v.service().Get(ctx, "shop", "data")
	if err != nil || vv.State != "ready" || len(vv.Attachments) != 2 {
		t.Fatalf("%+v %v", vv, err)
	}
	for _, at := range vv.Attachments {
		if at.State != api.AttachAttached {
			t.Errorf("%+v", at)
		}
	}
	// A halt and an up keep it.
	v.ok(v.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	if d := v.volDevice("shop", "a", "data"); d["source"] != obj {
		t.Errorf("after halt and up: %v", d)
	}
}

func TestMemberAddedToARunningContainerIsAttachedWithoutARestart(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	v.put("shop", machineSpec("a"))
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	inst := machine.InstanceName("shop", "a")
	boots := v.inc.Boots(inst)
	if _, err := v.service().Create(ctx, "shop", vol("data"), "person"); err != nil {
		t.Fatal(err)
	}
	if d := v.volDevice("shop", "a", "data"); d != nil {
		t.Fatalf("a volume with no members is on a: %v", d)
	}
	out, err := v.service().AddMember(ctx, "shop", "data", api.VolumeMemberSpec{Machine: "a"}, "person")
	if err != nil {
		t.Fatal(err)
	}
	if d := v.volDevice("shop", "a", "data"); d["path"] != "/mnt/volumes/data" {
		t.Errorf("not attached to the running container: %v", d)
	}
	if len(out.Attachments) != 1 || out.Attachments[0].State != api.AttachAttached {
		t.Errorf("%+v", out.Attachments)
	}
	if v.inc.Boots(inst) != boots {
		t.Errorf("the container was restarted")
	}
	// Removing the member takes the device away again, so the volume can be deleted.
	if _, err := v.service().RemoveMember(ctx, "shop", "data", "a", "person"); err != nil {
		t.Fatal(err)
	}
	if d := v.volDevice("shop", "a", "data"); d != nil {
		t.Errorf("still attached: %v", d)
	}
	if err := v.service().Delete(ctx, "shop", "data", "person"); err != nil {
		t.Fatal(err)
	}
	if n := v.inc.Volumes(); len(n) != 0 {
		t.Errorf("the Incus volume is still there: %v", n)
	}
}

func TestRunningVMGetsAVolumeAtItsNextStart(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	v.put("shop", vmSpec("vm"))
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	if _, err := v.service().Create(ctx, "shop", vol("data", api.VolumeMemberSpec{Machine: "vm"}), "person"); err != nil {
		t.Fatal(err)
	}
	got, _ := v.service().Get(ctx, "shop", "data")
	if len(got.Attachments) != 1 || got.Attachments[0].State != api.AttachPendingRestart || !strings.Contains(got.Attachments[0].Reason, "next starts") {
		t.Fatalf("%+v", got.Attachments)
	}
	if d := v.volDevice("shop", "vm", "data"); d != nil {
		t.Fatalf("a running VM was given a disk: %v", d)
	}
	v.ok(v.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	if d := v.volDevice("shop", "vm", "data"); d["path"] != "/mnt/volumes/data" {
		t.Fatalf("after up: %v", d)
	}
	inst, _ := v.inc.Instance(machine.InstanceName("shop", "vm"))
	if inst.Config["migration.stateful"] == "true" {
		t.Errorf("a VM with a volume can't save its memory, and says it can")
	}
	got, _ = v.service().Get(ctx, "shop", "data")
	if got.Attachments[0].State != api.AttachAttached {
		t.Errorf("%+v", got.Attachments)
	}
}

// A Windows machine is a member of a shared volume as it has a synced folder: Incus attaches the volume to the VM as a virtiofs device
// (without a path of its own: Incus's agent mounts nothing there) and our agent mounts the share where the member says.
func TestWindowsMachineIsAMemberOfASharedVolume(t *testing.T) {
	v := newVolRig(t)
	windowsImage(v.rig)
	ctx := context.Background()
	v.put("shop", windowsSpec("win"), machineSpec("a"))
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	// A running VM takes no disk: the member is pending until the next start, on Windows as on Linux.
	if _, err := v.service().Create(ctx, "shop", vol("data", api.VolumeMemberSpec{Machine: "win", Path: `D:\data`}, api.VolumeMemberSpec{Machine: "a"}), "person"); err != nil {
		t.Fatalf("a Windows machine is refused as a member: %v", err)
	}
	if _, err := v.service().Create(ctx, "shop", vol("ro", api.VolumeMemberSpec{Machine: "win", Access: api.VolumeRO}, api.VolumeMemberSpec{Machine: "a"}), "person"); err != nil {
		t.Fatal(err)
	}
	got, _ := v.service().Get(ctx, "shop", "data")
	states := map[string]string{}
	for _, a := range got.Attachments {
		states[string(a.Machine)] = a.State
	}
	if states["win"] != api.AttachPendingRestart || states["a"] != api.AttachAttached {
		t.Fatalf("%v", states)
	}
	if d := v.volDevice("shop", "win", "data"); d != nil {
		t.Fatalf("a running VM was given a disk: %v", d)
	}
	v.ok(v.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	d := v.volDevice("shop", "win", "data")
	if d["type"] != "disk" || d["source"] == "" || d["pool"] == "" || d["io.bus"] != "virtiofs" || d["path"] != "/wei/provision-vol-data" {
		t.Fatalf("the device of a Windows machine: %v", d)
	}
	if d := v.volDevice("shop", "win", "ro"); d["readonly"] != "true" {
		t.Errorf("a read-only member: %v", d)
	}
	m := v.machine("shop", "win")
	var mounts = map[string]string{}
	for _, sh := range v.world.Shares(m.Instance) {
		mounts[sh.Tag] = sh.MountPoint
	}
	// Where the member said, and the default for the one that said nothing.
	if mounts["incus_provision-vol-data"] != `D:\data` || mounts["incus_provision-vol-ro"] != `C:\ProgramData\wei\volumes\ro` {
		t.Fatalf("what the agent was told to mount: %v", mounts)
	}
	got, _ = v.service().Get(ctx, "shop", "data")
	for _, a := range got.Attachments {
		if a.State != api.AttachAttached {
			t.Errorf("after up: %+v", a)
		}
	}
	// A Linux machine is untouched by any of this.
	if d := v.volDevice("shop", "a", "data"); d["path"] != "/mnt/volumes/data" || d["io.bus"] != "" {
		t.Errorf("the Linux member: %v", d)
	}
}

// A path of the other system is a state that says so, not a mount at a place that means nothing.
func TestAWindowsMemberWithAUnixPathAndALinuxMemberWithAWindowsPathAreErrors(t *testing.T) {
	v := newVolRig(t)
	windowsImage(v.rig)
	ctx := context.Background()
	v.put("shop", windowsSpec("win"), machineSpec("a"))
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	if _, err := v.service().Create(ctx, "shop", vol("x", api.VolumeMemberSpec{Machine: "win", Path: "/srv/x"}, api.VolumeMemberSpec{Machine: "a", Path: `C:\ProgramData\x`}), "person"); err != nil {
		t.Fatal(err)
	}
	got, _ := v.service().Get(ctx, "shop", "x")
	for _, a := range got.Attachments {
		if a.State != api.AttachError || !strings.Contains(a.Reason, "path") {
			t.Errorf("%+v", a)
		}
	}
	if d := v.volDevice("shop", "a", "x"); d != nil {
		t.Errorf("a Windows path became a disk of a Linux machine: %v", d)
	}
}

// What the agent says about a share decides: a volume is attached when the agent has mounted it, never on the device alone, and a
// machine whose agent can't mount it still boots, with a note that says why.
func TestAWindowsVolumeIsAttachedOnlyWhenItsAgentMountedIt(t *testing.T) {
	old := optionalFolderWait
	optionalFolderWait = 200 * time.Millisecond
	defer func() { optionalFolderWait = old }()
	v := newVolRig(t)
	windowsImage(v.rig)
	ctx := context.Background()
	v.put("shop", windowsSpec("win"))
	if _, err := v.service().Create(ctx, "shop", vol("data", api.VolumeMemberSpec{Machine: "win"}), "person"); err != nil {
		t.Fatal(err)
	}
	v.world.NoFolderDriver(true)
	op := v.ok(v.eng.Up(ctx, "shop", upReq()))
	if s := v.steps(op.ID); !strings.Contains(s, "The volume data") || !strings.Contains(s, "virtiofs.exe was not found") {
		t.Errorf("no word on the volume that is not mounted:\n%s", s)
	}
	got, _ := v.service().Get(ctx, "shop", "data")
	if got.Attachments[0].State != api.AttachError || !strings.Contains(got.Attachments[0].Reason, "virtiofs.exe") {
		t.Fatalf("a device that its agent could not mount is attached: %+v", got.Attachments)
	}
	v.world.NoFolderDriver(false)
	v.service().Reconcile(ctx)
	got, _ = v.service().Get(ctx, "shop", "data")
	if got.Attachments[0].State != api.AttachAttached {
		t.Fatalf("with the driver: %+v", got.Attachments)
	}
}

func TestAVolumeWeDidNotMakeIsNeverTouched(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	v.put("shop", machineSpec("a"))
	obj := machine.VolumeObjectName("shop", "data")
	if err := v.inc.CreateStorageVolume(ctx, "default", volumeOf(obj)); err != nil {
		t.Fatal(err)
	}
	_, err := v.service().Create(ctx, "shop", vol("data"), "person")
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Code != api.CodeVolumeForeign {
		t.Fatalf("%v", err)
	}
	if got, err := v.inc.GetStorageVolume(ctx, "default", obj); err != nil || got.Config["user.wei.managed"] != "" {
		t.Errorf("the foreign volume changed: %+v %v", got, err)
	}
	// ...nor removed with the environment.
	v.service().ForgetEnvironment(ctx, "shop")
	if _, err := v.inc.GetStorageVolume(ctx, "default", obj); err != nil {
		t.Errorf("the foreign volume was removed: %v", err)
	}
}

func TestVolumesGoWithTheLastMachine(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	v.put("shop", machineSpec("a"), machineSpec("b"))
	if _, err := v.service().Create(ctx, "shop", vol("data", api.VolumeMemberSpec{Machine: "*"}), "person"); err != nil {
		t.Fatal(err)
	}
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	v.ok(v.eng.Destroy(ctx, "shop", api.StoppingRequest{Machines: []api.Name{"a"}, Force: true, Parallel: true}))
	if n := v.inc.Volumes(); len(n) != 1 {
		t.Fatalf("the volume went with one of two machines: %v", n)
	}
	if d := v.volDevice("shop", "b", "data"); d == nil {
		t.Errorf("b lost it")
	}
	v.ok(v.eng.Destroy(ctx, "shop", api.StoppingRequest{Machines: []api.Name{"b"}, Force: true, Parallel: true}))
	if n := v.inc.Volumes(); len(n) != 0 {
		t.Fatalf("the volume outlived the last machine: %v", n)
	}
	if got, err := v.service().List(ctx, "shop"); err != nil || len(got) != 0 {
		t.Errorf("%v %v", got, err)
	}
}

func TestVolumeOutlivesRestartsOfMachinesAndDaemon(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	v.put("shop", machineSpec("a"))
	if _, err := v.service().Create(ctx, "shop", vol("data", api.VolumeMemberSpec{Machine: "a"}), "person"); err != nil {
		t.Fatal(err)
	}
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	v.ok(v.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	v.restart(v.opts...)
	v.newService()
	got, err := v.service().Get(ctx, "shop", "data")
	if err != nil || len(got.Members) != 1 {
		t.Fatalf("after a daemon restart: %+v %v", got, err)
	}
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	if d := v.volDevice("shop", "a", "data"); d == nil {
		t.Errorf("not attached after the restart")
	}
}

func TestDynamicMounts(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	svc := v.service()
	v.put("shop", machineSpec("a"), machineSpec("b"))
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	if _, err := svc.Create(ctx, "shop", vol("data", api.VolumeMemberSpec{Machine: "a", Mount: api.MountOnDemand, Path: "/srv/data"}), "person"); err != nil {
		t.Fatal(err)
	}
	if d := v.volDevice("shop", "a", "data"); d != nil {
		t.Fatalf("an on-demand member has it mounted already: %v", d)
	}
	mv, err := svc.MachineVolumes(ctx, "shop", "a")
	if err != nil || len(mv.Volumes) != 1 || mv.Volumes[0].State != api.AttachDetached {
		t.Fatalf("%+v %v", mv, err)
	}
	// A machine that is not a member can't.
	_, err = svc.Mount(ctx, "shop", "b", "data", "", "guest")
	var ref *volumes.Refusal
	if !errors.As(err, &ref) || ref.Status != 403 || ref.Code != api.CodeVolumeNotMember {
		t.Fatalf("non-member: %v", err)
	}
	if d := v.volDevice("shop", "b", "data"); d != nil {
		t.Fatalf("b was given it: %v", d)
	}
	// Paths: the guest's choice only within the safe set.
	for _, p := range []string{"/etc/x", "/", "/usr/lib", "rel", "/a/../etc", "/var/lib/docker"} {
		_, err = svc.Mount(ctx, "shop", "a", "data", p, "guest")
		var ee *engine.Error
		if !errors.As(err, &ee) || ee.Kind != engine.KindInvalid || ee.Fields[0].Pointer != "/path" {
			t.Errorf("path %q: %v", p, err)
		}
	}
	got, err := svc.Mount(ctx, "shop", "a", "data", "/mnt/scratch", "guest")
	if err != nil || got.State != api.AttachAttached || got.Path != "/mnt/scratch" || !got.Dynamic {
		t.Fatalf("%+v %v", got, err)
	}
	if d := v.volDevice("shop", "a", "data"); d["path"] != "/mnt/scratch" {
		t.Fatalf("%v", d)
	}
	// Remembered across a machine restart and a daemon restart.
	v.ok(v.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	if d := v.volDevice("shop", "a", "data"); d["path"] != "/mnt/scratch" {
		t.Fatalf("after halt and up: %v", d)
	}
	log := v.changes()
	svc = v.newService()
	mv, _ = svc.MachineVolumes(ctx, "shop", "a")
	if len(mv.Volumes) != 1 || !mv.Volumes[0].Dynamic || mv.Volumes[0].Path != "/mnt/scratch" {
		t.Fatalf("after a daemon restart: %+v", mv)
	}
	if _, err := svc.Unmount(ctx, "shop", "a", "data", "guest"); err != nil {
		t.Fatal(err)
	}
	if d := v.volDevice("shop", "a", "data"); d != nil {
		t.Fatalf("still mounted: %v", d)
	}
	// Revocation: a mount goes with the membership.
	if _, err := svc.Mount(ctx, "shop", "a", "data", "", "person"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RemoveMember(ctx, "shop", "data", "a", "person"); err != nil {
		t.Fatal(err)
	}
	if d := v.volDevice("shop", "a", "data"); d != nil {
		t.Fatalf("revoked, and still mounted: %v", d)
	}
	// Every request is in the audit (the first service's; the second has its own memory).
	log = append(log, v.changes()...)
	var kinds []string
	for _, e := range log {
		kinds = append(kinds, e.Action+":"+e.Outcome)
	}
	for _, want := range []string{"refuse:refused", "mount:ok", "unmount:ok", "member_remove:ok"} {
		found := false
		for _, k := range kinds {
			found = found || k == want
		}
		if !found {
			t.Errorf("no %s in the audit: %v", want, kinds)
		}
	}
}

func TestMountRequestsAreRateLimitedAndCapped(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	svc := v.service()
	v.put("shop", machineSpec("a"))
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	if _, err := svc.Create(ctx, "shop", vol("data", api.VolumeMemberSpec{Machine: "a", Mount: api.MountOnDemand}), "person"); err != nil {
		t.Fatal(err)
	}
	var last error
	n := 0
	for ; n < 100; n++ {
		if _, last = svc.Mount(ctx, "shop", "a", "data", "", "guest"); last != nil {
			break
		}
	}
	var ref *volumes.Refusal
	if !errors.As(last, &ref) || ref.Status != 429 || ref.Code != api.CodeVolumeRateLimited || ref.RetryAfter <= 0 || n < 30 || n > 33 {
		t.Fatalf("after %d requests: %v", n, last)
	}
}

func TestSpecVolumesAreKeptAsAPersonsWhenTheSpecStopsDeclaringThem(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	svc := v.service()
	v.put("shop", machineSpec("a"), machineSpec("b"))
	errs := svc.SyncSpec(ctx, "shop", []api.VolumeSpec{{Name: "data", SizeBytes: 5 << 20, Members: []api.VolumeMemberSpec{{Machine: "a"}}}})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	got, _ := svc.Get(ctx, "shop", "data")
	if got.Source != "vagrantfile" || got.SizeBytes != 5<<20 || got.Members[0].Source != "vagrantfile" {
		t.Fatalf("%+v", got)
	}
	// A person can add members, not change the Vagrantfile's.
	if _, err := svc.AddMember(ctx, "shop", "data", api.VolumeMemberSpec{Machine: "b", Access: api.VolumeRO}, "person"); err != nil {
		t.Fatal(err)
	}
	_, err := svc.AddMember(ctx, "shop", "data", api.VolumeMemberSpec{Machine: "a", Access: api.VolumeRO}, "person")
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Code != api.CodeVolumeFromVagrantfile {
		t.Fatalf("%v", err)
	}
	// The same spec again changes nothing; a bigger size is applied.
	if errs := svc.SyncSpec(ctx, "shop", []api.VolumeSpec{{Name: "data", SizeBytes: 6 << 20, Members: []api.VolumeMemberSpec{{Machine: "a"}}}}); len(errs) > 0 {
		t.Fatal(errs)
	}
	got, _ = svc.Get(ctx, "shop", "data")
	if got.SizeBytes != 6<<20 || len(got.Members) != 2 {
		t.Fatalf("%+v", got)
	}
	// Dropped from the spec: kept, a person's, without the Vagrantfile's members.
	if errs := svc.SyncSpec(ctx, "shop", nil); len(errs) > 0 {
		t.Fatal(errs)
	}
	got, err = svc.Get(ctx, "shop", "data")
	if err != nil || got.Source != "person" || len(got.Members) != 1 || got.Members[0].Machine != "b" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestVolumeWithoutQuotasIsMadeWithoutASizeAndSaysSo(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	v.inc.SetPoolQuotas(false)
	v.put("shop", machineSpec("a"))
	got, err := v.service().Create(ctx, "shop", vol("data"), "person")
	if err != nil {
		t.Fatal(err)
	}
	if got.SizeEnforced || got.SizeBytes != api.DefaultVolumeSize {
		t.Errorf("%+v", got)
	}
	obj, _ := v.inc.GetStorageVolume(ctx, "default", machine.VolumeObjectName("shop", "data"))
	if obj.Config["size"] != "" {
		t.Errorf("a size was set on a pool that can't hold one: %v", obj.Config)
	}
}

func volumeOf(name string) iapi.StorageVolumesPost {
	p := iapi.StorageVolumesPost{Name: name, Type: "custom", ContentType: "filesystem"}
	p.Config = map[string]string{}
	return p
}

// Snapshots of a shared volume are Incus's, and Incus will not restore one under a running instance: the daemon says so first, naming the
// machines (found on a real Incus: "Cannot restore custom volume used by running instances", also with the other member stopped, and no
// refusal when every instance is stopped, even with the devices still on them). The fake behaves like that.
func TestSharedVolumeSnapshotsAreRestoredOnlyWhenItsMachinesAreStopped(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	v.put("shop", machineSpec("a"), machineSpec("b"))
	if _, err := v.service().Create(ctx, "shop", vol("data", api.VolumeMemberSpec{Machine: "a"}, api.VolumeMemberSpec{Machine: "b", Access: api.VolumeRO}), "person"); err != nil {
		t.Fatal(err)
	}
	v.ok(v.eng.Up(ctx, "shop", upReq()))
	obj := machine.VolumeObjectName("shop", "data")
	// Taken while the machines run.
	v.inc.SetVolumeUsed("default", obj, 100)
	if _, err := v.service().SaveSnapshot(ctx, "shop", "data", "clean", "person"); err != nil {
		t.Fatal(err)
	}
	if list, err := v.inc.ListStorageVolumeSnapshots(ctx, "default", obj); err != nil || len(list) != 1 || list[0].Name != "clean" {
		t.Fatalf("Incus has: %+v %v", list, err)
	}
	if _, err := v.service().SaveSnapshot(ctx, "shop", "data", "clean", "person"); err == nil {
		t.Fatal("the same name twice")
	}
	v.inc.SetVolumeUsed("default", obj, 5000)
	_, err := v.service().RestoreSnapshot(ctx, "shop", "data", "clean", "person")
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Code != api.CodeVolumeRunning || !strings.Contains(ee.Message, "a, b") {
		t.Fatalf("restore under running machines: %v", err)
	}
	if got := v.inc.VolumeRestoredFrom("default", obj); got != "" {
		t.Fatalf("Incus restored although machines run: %q", got)
	}
	// Both devices are still on the instances: nothing was detached to make it work.
	if d := v.volDevice("shop", "a", "data"); d["source"] != obj {
		t.Fatalf("a's device: %v", d)
	}
	// One stopped is not enough.
	v.ok(v.eng.Halt(ctx, "shop", api.StoppingRequest{Machines: []api.Name{"b"}}))
	if _, err := v.service().RestoreSnapshot(ctx, "shop", "data", "clean", "person"); err == nil || !strings.Contains(err.Error(), "a") {
		t.Fatalf("with a running: %v", err)
	}
	v.ok(v.eng.Halt(ctx, "shop", api.StoppingRequest{Parallel: true}))
	if _, err := v.service().RestoreSnapshot(ctx, "shop", "data", "clean", "person"); err != nil {
		t.Fatalf("all stopped: %v", err)
	}
	if got := v.inc.VolumeRestoredFrom("default", obj); got != "clean" {
		t.Fatalf("restored from %q", got)
	}
	if d := v.volDevice("shop", "a", "data"); d["source"] != obj {
		t.Fatalf("the device went with the restore: %v", d)
	}
	// The volume's deletion takes its snapshots with it, as Incus does.
	if err := v.service().Delete(ctx, "shop", "data", "person"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.inc.ListStorageVolumeSnapshots(ctx, "default", obj); err == nil {
		t.Fatal("the snapshots outlived the volume")
	}
}

// A smaller size than the pool says the volume holds is refused, naming the field, and nothing changes; a larger one is made, and the
// daemon-wide cap is respected.
func TestResizeOfASharedVolume(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	v.put("shop", machineSpec("a"))
	if _, err := v.service().Create(ctx, "shop", api.VolumeRequest{Name: "data", SizeBytes: 64 << 20}, "person"); err != nil {
		t.Fatal(err)
	}
	obj := machine.VolumeObjectName("shop", "data")
	v.inc.SetVolumeUsed("default", obj, 10<<20)
	_, err := v.service().Patch(ctx, "shop", "data", api.VolumePatch{SizeBytes: 4 << 20}, "person")
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindInvalid || !strings.Contains(err.Error(), "/size_bytes") {
		t.Fatalf("a shrink below what it holds: %v", err)
	}
	if got, _ := v.inc.GetStorageVolume(ctx, "default", obj); got.Config["size"] != "67108864" {
		t.Fatalf("the quota changed: %v", got.Config)
	}
	if got, err := v.service().Patch(ctx, "shop", "data", api.VolumePatch{SizeBytes: 16 << 20}, "person"); err != nil || got.SizeBytes != 16<<20 {
		t.Fatalf("a shrink that fits: %+v %v", got, err)
	}
	if got, _ := v.inc.GetStorageVolume(ctx, "default", obj); got.Config["size"] != "16777216" {
		t.Fatalf("the quota: %v", got.Config)
	}
	if got, err := v.service().Patch(ctx, "shop", "data", api.VolumePatch{SizeBytes: 1 << 30}, "person"); err != nil || got.SizeBytes != 1<<30 {
		t.Fatalf("a grow: %+v %v", got, err)
	}
	// The cap: with it at 2 GiB, a second volume of 2 GiB is refused and a grow of the first to 3 GiB is too.
	s2, err := volumes.New(volumes.Options{Dir: v.dir, Storage: &volumes.IncusStorage{Incus: v.inc}, Host: rigHost{v.rig}, Every: time.Hour, MaxTotalBytes: 2 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Patch(ctx, "shop", "data", api.VolumePatch{SizeBytes: 3 << 30}, "person"); err == nil || !strings.Contains(err.Error(), "/size_bytes") {
		t.Fatalf("a grow over the cap: %v", err)
	}
	if got, err := s2.Patch(ctx, "shop", "data", api.VolumePatch{SizeBytes: 2 << 30}, "person"); err != nil || got.SizeBytes != 2<<30 {
		t.Fatalf("a grow to the cap: %+v %v", got, err)
	}
}

// An archive that a person compressed with xz or zstd is imported through the fake Incus too. The fake, like an Incus whose host has no xz
// or zstd tool, reads gzip or a plain tar only, so this holds only if the daemon hands Incus what it scanned, as gzip.
func TestAnXZOrZstdArchiveReachesIncusAsGzip(t *testing.T) {
	v := newVolRig(t)
	ctx := context.Background()
	v.put("shop", machineSpec("a"))
	if _, err := v.service().Create(ctx, "shop", api.VolumeRequest{Name: "data", SizeBytes: 16 << 20}, "person"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.service().SaveSnapshot(ctx, "shop", "data", "one", "person"); err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	if err := v.service().Export(ctx, "shop", "data", "person", func(string) (io.Writer, error) { return &gz, nil }); err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"xz", "zstd"} {
		var out bytes.Buffer
		var w io.WriteCloser
		if format == "xz" {
			w, err = xz.NewWriter(&out)
		} else {
			w, err = zstd.NewWriter(&out)
		}
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(plain)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		name := "copy-" + format
		got, err := v.service().Import(ctx, "shop", name, bytes.NewReader(out.Bytes()), 1<<30, "person")
		if err != nil || got.Kind != api.VolumeShared || got.SnapshotCount != 1 {
			t.Fatalf("%s: %+v %v", format, got, err)
		}
		if snaps, err := v.inc.ListStorageVolumeSnapshots(ctx, "default", machine.VolumeObjectName("shop", name)); err != nil || len(snaps) != 1 || snaps[0].Name != "one" {
			t.Fatalf("%s: Incus has %+v %v", format, snaps, err)
		}
	}
}
