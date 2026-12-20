package volumes_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/volumes"
)

// destroyLast makes the environment have no machine, as the destroy of the last one does, and tells the service.
func (r *rig) destroyLast(machine string) {
	r.h.mu.Lock()
	delete(r.h.ms, machine)
	r.h.mu.Unlock()
	r.s.MachineGone(context.Background(), "shop", machine)
}

// The passes that remove the volumes of an environment with no machine left wait for an operation that is building machines: an `up` makes
// the volumes its machines are members of before it creates the first instance, and two passes in a row (one every few seconds, and one
// after each wake) found "no machine" and removed them under it. This fails without the wait (cli volumes_vagrantfile on a real Incus).
func TestAPassDoesNotRemoveTheVolumesUnderAnOperationThatIsBuildingMachines(t *testing.T) {
	var building atomic.Bool
	r := newRigWith(t, func(o *volumes.Options) { o.Building = func(string) bool { return building.Load() } }, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "data", Members: []api.VolumeMemberSpec{{Machine: "web"}}})
	r.s.Reconcile(ctx) // the environment had a machine
	r.h.mu.Lock()
	delete(r.h.ms, "web") // the instance of the machine is not made (again) yet
	r.h.mu.Unlock()
	building.Store(true)
	for i := 0; i < 6; i++ {
		r.s.Reconcile(ctx)
	}
	if vs, _ := r.s.List(ctx, "shop"); len(vs) != 1 {
		t.Fatalf("the volumes were removed under an operation that builds machines: %d left", len(vs))
	}
	building.Store(false)
	for i := 0; i < 6; i++ {
		r.s.Reconcile(ctx)
	}
	if vs, _ := r.s.List(ctx, "shop"); len(vs) != 0 {
		t.Fatalf("the volumes of an environment with no machine and no operation stay: %d", len(vs))
	}
}

// The data of a plugin is a volume of the environment that destroying machines, the last one included, never removes (plugins.md, decision 4);
// a person's volume next to it goes as before. This is the test that fails without the exemption: the last destroy removed every volume.
func TestThePluginsVolumeSurvivesTheDestroyOfTheLastMachine(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "data", Members: []api.VolumeMemberSpec{{Machine: "web"}}})
	pool, src, err := r.s.EnsurePluginVolume(ctx, "shop", "wei-plugin-certs", "certs", 8<<20)
	if err != nil || pool == "" || src == "" {
		t.Fatalf("ensure: %q %q %v", pool, src, err)
	}
	// Again: the same volume, not another.
	if p2, s2, err := r.s.EnsurePluginVolume(ctx, "shop", "wei-plugin-certs", "certs", 8<<20); err != nil || p2 != pool || s2 != src {
		t.Fatalf("a second ensure: %q %q %v", p2, s2, err)
	}
	r.s.Reconcile(ctx) // sees the machine: the environment had one
	r.destroyLast("web")
	for i := 0; i < 6; i++ {
		r.s.Reconcile(ctx)
	}
	vs, err := r.s.List(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, v := range vs {
		names[string(v.Name)] = v.Source
	}
	if len(names) != 1 || names["wei-plugin-certs"] != "plugin:certs" {
		t.Fatalf("after the last destroy the volumes are %v: want the plugin's alone", names)
	}
	if _, _, ok := r.s.PluginVolume("shop", "wei-plugin-certs", "certs"); !ok {
		t.Error("the plugin's volume is not there for its container")
	}
	// HasPluginData is what keeps a launched environment from being forgotten with its last machine.
	if !r.s.HasPluginData("shop") || r.s.HasPluginData("other") {
		t.Errorf("HasPluginData: shop %v, other %v", r.s.HasPluginData("shop"), r.s.HasPluginData("other"))
	}
	// The person's word about the whole environment (delete) removes it.
	r.s.ForgetEnvironment(ctx, "shop")
	if r.s.HasPluginData("shop") {
		t.Error("the plugin's data is still there after the environment's removal")
	}
	if vs, _ := r.s.List(ctx, "shop"); len(vs) != 0 {
		t.Fatalf("delete does remove it: %+v", vs)
	}
}

// The data of a plugin is not the person's (the owner, 2026-12-27): when the environment is removed it goes, whatever the person said about
// their own volumes. This fails without the change: keep used to keep the plugin's volume with the rest.
func TestTheKeepOfAnEnvironmentDoesNotKeepThePluginsVolume(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "data", Members: []api.VolumeMemberSpec{{Machine: "web"}}})
	if _, _, err := r.s.EnsurePluginVolume(ctx, "shop", "wei-plugin-certs", "certs", 8<<20); err != nil {
		t.Fatal(err)
	}
	r.removeEnvironment()
	r.s.KeepEnvironment(ctx, "shop")
	vs, err := r.s.List(ctx, "shop")
	if err != nil || len(vs) != 1 || vs[0].Name != "data" || !vs[0].Kept {
		t.Fatalf("kept: want the person's volume alone, have %+v %v", vs, err)
	}
	if _, _, ok := r.s.PluginVolume("shop", "wei-plugin-certs", "certs"); ok {
		t.Error("the plugin's data is still there for a plugin to find")
	}
	// The change log says whose data went, and why.
	var found bool
	for _, e := range r.changes().Entries {
		if e.Action == "delete" && e.Subject == "wei-plugin-certs" {
			found = e.Outcome == "ok" && e.By == "daemon" && strings.Contains(e.Detail, "for the plugin certs") && strings.Contains(e.Detail, "environment was removed")
		}
	}
	if !found {
		t.Errorf("no audit line for the plugin's data: %+v", r.changes().Entries)
	}
	// The kept volume is the person's to delete; the plugin's data is not there to keep or delete.
	if err := r.s.Delete(ctx, "shop", "data", "person"); err != nil {
		t.Fatal(err)
	}
	if vs, _ := r.s.List(ctx, "shop"); len(vs) != 0 {
		t.Errorf("left: %+v", vs)
	}
}

// With nothing of the person's, keep leaves nothing recorded: the environment is not "kept" for a volume that is gone.
func TestTheKeepOfAnEnvironmentWithOnlyPluginDataLeavesNothing(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	if _, _, err := r.s.EnsurePluginVolume(ctx, "shop", "wei-plugin-certs", "certs", 8<<20); err != nil {
		t.Fatal(err)
	}
	r.destroyLast("web")
	r.removeEnvironment()
	r.s.KeepEnvironment(ctx, "shop")
	if vs, err := r.s.List(ctx, "shop"); err == nil && len(vs) != 0 {
		t.Fatalf("kept: %+v", vs)
	}
	if o := r.s.Overview(ctx); len(o.Volumes) != 0 {
		t.Errorf("the overview lists %+v", o.Volumes)
	}
}

// A fake engine keeps a plugin's files in a folder of its own, so it is told when the volume is deleted, by whatever way: the environment's
// removal (delete or keep), and the plugin's own disable. Without it the folder outlived the volume, and an environment of the same name that
// was made again found the old data (found by plugin_lifetime on the fake). A person's volume is not announced.
func TestThePluginDataIsAnnouncedGoneWhenItsVolumeIsDeleted(t *testing.T) {
	for _, how := range []string{"keep", "delete", "disable"} {
		var gone []string
		r := newRigWith(t, func(o *volumes.Options) {
			o.PluginDataGone = func(env, name string) { gone = append(gone, env+"/"+name) }
		}, "web")
		ctx := context.Background()
		r.create(api.VolumeRequest{Name: "data", Members: []api.VolumeMemberSpec{{Machine: "web"}}})
		if _, _, err := r.s.EnsurePluginVolume(ctx, "shop", "wei-plugin-certs", "certs", 8<<20); err != nil {
			t.Fatal(err)
		}
		switch how {
		case "disable":
			if err := r.s.RemovePluginVolume(ctx, "shop", "wei-plugin-certs", "certs"); err != nil {
				t.Fatal(err)
			}
		case "keep":
			r.removeEnvironment()
			r.s.KeepEnvironment(ctx, "shop")
		case "delete":
			r.removeEnvironment()
			r.s.ForgetEnvironment(ctx, "shop")
		}
		if len(gone) != 1 || !strings.HasPrefix(gone[0], "shop/") || !strings.Contains(gone[0], "wei-plugin-certs") {
			t.Errorf("%s: announced %v, want the plugin's volume alone", how, gone)
		}
	}
}

// The catalog's credentials volumes carry a plugin-shaped source but are not a plugin's data: a person's word about the environment covers them.
func TestTheCatalogsCredentialsAreNotPluginData(t *testing.T) {
	for src, want := range map[string]bool{"plugin:certs": true, "plugin:gossip": true, volumes.SourceCatalog: false, "person": false, "vagrantfile": false, "plugin:": false} {
		if got := volumes.IsPluginData(src); got != want {
			t.Errorf("IsPluginData(%q) = %v, want %v", src, got, want)
		}
	}
}

// Nobody gives the plugin's volume members, no machine asks for it, no Vagrantfile declares it, and no person makes one of that name:
// a machine that held it would hold the plugin's keys.
func TestAMachineCanNotBeGivenThePluginsVolume(t *testing.T) {
	r := newRigWith(t, func(o *volumes.Options) { o.AskNonMembers = true }, "web")
	ctx := context.Background()
	if _, _, err := r.s.EnsurePluginVolume(ctx, "shop", "wei-plugin-certs", "certs", 8<<20); err != nil {
		t.Fatal(err)
	}
	var ee *engine.Error
	_, err := r.s.AddMember(ctx, "shop", "wei-plugin-certs", api.VolumeMemberSpec{Machine: "web"}, "person")
	if !errors.As(err, &ee) || ee.Code != api.CodeVolumePluginOwned {
		t.Errorf("a member of a person's: %v", err)
	}
	_, err = r.s.Patch(ctx, "shop", "wei-plugin-certs", api.VolumePatch{Members: []api.VolumeMemberSpec{{Machine: "web"}}}, "person")
	if !errors.As(err, &ee) || ee.Code != api.CodeVolumePluginOwned {
		t.Errorf("members by patch: %v", err)
	}
	// A program in the machine asking for it is refused outright: no card waits for a person.
	r.agentReady("web")
	_, err = r.s.GuestMount(ctx, "shop", "web", "wei-plugin-certs", "", nil)
	if err == nil || len(r.s.Requests("shop")) != 0 {
		t.Errorf("a machine's request for the plugin's volume: %v, cards %v", err, r.s.Requests("shop"))
	}
	_, err = r.s.Create(ctx, "shop", api.VolumeRequest{Name: "wei-plugin-mine"}, "person")
	if err == nil || !strings.Contains(err.Error(), "/name") {
		t.Errorf("a person's volume in the plugins' names: %v", err)
	}
	if errs := r.s.CheckSpec("shop", []api.VolumeSpec{{Name: "wei-plugin-certs"}}); len(errs) != 1 || errs[0].Pointer != "/volumes/0/name" {
		t.Errorf("a Vagrantfile's volume in the plugins' names: %v", errs)
	}
	if errs := r.s.SyncSpec(ctx, "shop", []api.VolumeSpec{{Name: "wei-plugin-certs", Members: []api.VolumeMemberSpec{{Machine: "web"}}}}); len(errs) == 0 {
		t.Error("a Vagrantfile gave a machine the plugin's volume")
	}
	v, _ := r.s.Get(ctx, "shop", "wei-plugin-certs")
	if len(v.Members) != 0 {
		t.Errorf("the plugin's volume has members: %+v", v.Members)
	}
	// Somebody else's volume of that name is not taken over.
	if _, _, err := r.s.EnsurePluginVolume(ctx, "shop", "wei-plugin-other", "certs", 8<<20); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.s.EnsurePluginVolume(ctx, "shop", "wei-plugin-other", "gossip", 8<<20); err == nil {
		t.Error("another plugin took a volume that is not its own")
	}
}

// A person can delete the plugin's data only when the plugin is off, and the plugin removes it itself (disable --delete-data).
func TestThePluginsVolumeIsDeletedWhenThePluginIsOff(t *testing.T) {
	active := true
	r := newRigWith(t, func(o *volumes.Options) {
		o.PluginActive = func(env, plugin string) bool { return active && env == "shop" && plugin == "certs" }
	}, "web")
	ctx := context.Background()
	if _, _, err := r.s.EnsurePluginVolume(ctx, "shop", "wei-plugin-certs", "certs", 8<<20); err != nil {
		t.Fatal(err)
	}
	var ee *engine.Error
	if err := r.s.Delete(ctx, "shop", "wei-plugin-certs", "person"); !errors.As(err, &ee) || ee.Code != api.CodeVolumePluginOwned {
		t.Fatalf("a person deleted the data of a plugin that is on: %v", err)
	}
	active = false
	if err := r.s.Delete(ctx, "shop", "wei-plugin-certs", "person"); err != nil {
		t.Fatalf("a plugin that is off has data a person may delete: %v", err)
	}
	if _, _, err := r.s.EnsurePluginVolume(ctx, "shop", "wei-plugin-certs", "certs", 8<<20); err != nil {
		t.Fatal(err)
	}
	if err := r.s.RemovePluginVolume(ctx, "shop", "wei-plugin-certs", "certs"); err != nil {
		t.Fatal(err)
	}
	if vs, _ := r.s.List(ctx, "shop"); len(vs) != 0 {
		t.Fatalf("%+v", vs)
	}
}

// ---- the volumes of a plugin's templates: members by the daemon's rule ----

// recStorage remembers the labels each volume was made with.
type recStorage struct {
	volumes.Storage
	mu     sync.Mutex
	labels map[string]map[string]string
}

func (r *recStorage) Ensure(ctx context.Context, pool, name string, size int64, labels map[string]string) (bool, error) {
	r.mu.Lock()
	if r.labels == nil {
		r.labels = map[string]map[string]string{}
	}
	if _, ok := r.labels[name]; !ok {
		r.labels[name] = labels
	}
	r.mu.Unlock()
	return r.Storage.Ensure(ctx, pool, name, size, labels)
}

func (r *recStorage) mode(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.labels[machine.VolumeObjectName("shop", name)][volumes.LabelInitialMode]
}

func devicesOf(t *testing.T, r *rig, name string) map[string]machine.VolumeDevice {
	t.Helper()
	ds, err := r.s.VolumeDevices(context.Background(), "shop", name)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]machine.VolumeDevice{}
	for _, d := range ds {
		out[d.Volume] = d
	}
	return out
}

// The member rule of a plugin's volume: the export is read-only for each machine that is a member, the inbox read-write for the one machine that is, and
// the volume's root folder is made with the mode the template asks for. Nothing but the plugin's rule gives or takes a member (a person's request is
// refused), and a machine that can't have a shared volume is not made a member and is told why.
func TestThePluginsTemplatesGiveMembersByTheDaemonsRule(t *testing.T) {
	st := &recStorage{Storage: volumes.NewMemStorage()}
	r := newRigWith(t, func(o *volumes.Options) { o.Storage = st }, "web", "db", "vm")
	r.h.unsupported = map[string]string{"vm": "a virtual machine takes a disk only at its next start"}
	ctx := context.Background()
	export, inboxWeb, inboxDB := "wei-plugin-gossip-export", "wei-plugin-gossip-inbox-web", "wei-plugin-gossip-inbox-db"
	if _, _, err := r.s.EnsurePluginShare(ctx, "shop", export, "gossip", 1<<30, "0755"); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{inboxWeb, inboxDB} {
		if _, _, err := r.s.EnsurePluginShare(ctx, "shop", n, "gossip", 1<<30, "1777"); err != nil {
			t.Fatal(err)
		}
	}
	if got := st.mode(inboxWeb); got != "1777" {
		t.Errorf("the inbox was made with the initial mode %q, want 1777", got)
	}
	if got := st.mode(export); got != "0755" {
		t.Errorf("the export was made with the initial mode %q, want 0755", got)
	}
	if _, _, err := r.s.EnsurePluginVolume(ctx, "shop", "wei-plugin-gossip", "gossip", 1<<30); err != nil {
		t.Fatal(err)
	}
	if got := st.mode("wei-plugin-gossip"); got != "" {
		t.Errorf("the plain data volume was made with the initial mode %q: only the templates ask for one", got)
	}

	un, err := r.s.SetPluginMembers(ctx, "shop", export, "gossip", []api.VolumeMemberSpec{
		{Machine: "web", Path: "/mnt/gossip", Access: api.VolumeRO}, {Machine: "db", Path: "/mnt/gossip", Access: api.VolumeRO}, {Machine: "vm", Path: "/mnt/gossip", Access: api.VolumeRO}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(un["vm"], "virtual machine") || len(un) != 1 {
		t.Errorf("the machine that can't have it is not told why: %v", un)
	}
	for _, c := range []struct{ vol, machine string }{{inboxWeb, "web"}, {inboxDB, "db"}} {
		if _, err := r.s.SetPluginMembers(ctx, "shop", c.vol, "gossip", []api.VolumeMemberSpec{{Machine: c.machine, Path: "/mnt/gossip-inbox", Access: api.VolumeRW}}); err != nil {
			t.Fatal(err)
		}
	}
	web := devicesOf(t, r, "web")
	if d := web[export]; d.Path != "/mnt/gossip" || !d.ReadOnly {
		t.Errorf("web's export: %+v, want read-only at /mnt/gossip", d)
	}
	if d := web[inboxWeb]; d.Path != "/mnt/gossip-inbox" || d.ReadOnly {
		t.Errorf("web's inbox: %+v, want read-write at /mnt/gossip-inbox", d)
	}
	if _, ok := web[inboxDB]; ok {
		t.Error("web has db's inbox: two machines see each other's inbox")
	}
	db := devicesOf(t, r, "db")
	if _, ok := db[inboxWeb]; ok || db[inboxDB].ReadOnly {
		t.Errorf("db's volumes: %+v", db)
	}
	if len(devicesOf(t, r, "vm")) != 1 { // only the plugin's data volume has no member; the vm has nothing
		if d := devicesOf(t, r, "vm"); len(d) != 0 {
			t.Errorf("the machine that can't have it has %+v", d)
		}
	}

	// Nobody else gives or takes a member of such a volume.
	var ee *engine.Error
	if _, err := r.s.AddMember(ctx, "shop", export, api.VolumeMemberSpec{Machine: "vm", Path: "/x"}, "person"); !errors.As(err, &ee) || ee.Code != api.CodeVolumePluginOwned {
		t.Errorf("a person's member of the export: %v", err)
	}
	if _, err := r.s.RemoveMember(ctx, "shop", export, "web", "person"); !errors.As(err, &ee) || ee.Code != api.CodeVolumePluginOwned {
		t.Errorf("a person's removal of a member of the export: %v", err)
	}
	// A volume that is not the plugin's, or another plugin's, is not for this rule.
	r.create(api.VolumeRequest{Name: "mine", Members: []api.VolumeMemberSpec{{Machine: "web"}}})
	if _, err := r.s.SetPluginMembers(ctx, "shop", "mine", "gossip", nil); err == nil {
		t.Error("the plugin set the members of a person's volume")
	}
	if _, err := r.s.SetPluginMembers(ctx, "shop", export, "certs", nil); err == nil {
		t.Error("a plugin set the members of another plugin's volume")
	}

	// The machine that leaves the selection loses the disk; the others keep theirs.
	if _, err := r.s.SetPluginMembers(ctx, "shop", export, "gossip", []api.VolumeMemberSpec{{Machine: "db", Path: "/mnt/gossip", Access: api.VolumeRO}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := devicesOf(t, r, "web")[export]; ok {
		t.Error("web still has the export after it left the rule")
	}
	if _, ok := devicesOf(t, r, "db")[export]; !ok {
		t.Error("db lost the export")
	}
	// The removal of a volume that has members takes them first.
	if err := r.s.RemovePluginVolume(ctx, "shop", export, "gossip"); err != nil {
		t.Fatal(err)
	}
	if _, ok := devicesOf(t, r, "db")[export]; ok {
		t.Error("db has a volume that was removed")
	}
	if got := r.s.ListPluginVolumes("shop", "gossip"); len(got) != 3 || slices.Contains(got, export) {
		t.Errorf("the plugin's volumes: %v", got)
	}
}

// A volume that machines are members of is a plugin's data all the same: destroying the last machine does not remove it.
func TestAPluginsShareSurvivesTheDestroyOfItsMembers(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	if _, _, err := r.s.EnsurePluginShare(ctx, "shop", "wei-plugin-gossip-inbox-web", "gossip", 1<<30, "1777"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.SetPluginMembers(ctx, "shop", "wei-plugin-gossip-inbox-web", "gossip", []api.VolumeMemberSpec{{Machine: "web", Path: "/mnt/gossip-inbox", Access: api.VolumeRW}}); err != nil {
		t.Fatal(err)
	}
	r.s.Reconcile(ctx)
	r.destroyLast("web")
	for i := 0; i < 6; i++ {
		r.s.Reconcile(ctx)
	}
	if got := r.s.ListPluginVolumes("shop", "gossip"); len(got) != 1 {
		t.Fatalf("after the last destroy the plugin's volumes are %v", got)
	}
}
