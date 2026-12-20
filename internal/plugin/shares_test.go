package plugin_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/probe"
)

// shareRig is a plugin with the two volume templates of Gossip (an export for every selected machine, an inbox for each).
func shareRig(t *testing.T) (*rig, string) {
	t.Helper()
	m := probe.Manifest()
	m.Name = "shareprobe"
	m.Command = []string{"/usr/lib/wei-plugin/shareprobe"}
	m.VolumeTemplates = []plugin.VolumeTemplate{
		{Name: "export", Per: api.PluginTemplateEnvironment, Select: plugin.SelectMountTransport, PluginPath: "/srv/gossip/export", PluginAccess: "rw",
			MachinePath: "/mnt/gossip", MachineAccess: "ro", QuotaBytes: 64 << 20, Mode: "0755"},
		{Name: "inbox", Per: api.PluginTemplateMachine, Select: plugin.SelectMountTransport, PluginPath: "/srv/gossip/inbox", PluginAccess: "ro",
			MachinePath: "/mnt/gossip-inbox", MachineAccess: "rw", QuotaBytes: 16 << 20, Mode: "1777"},
	}
	m.Permissions = append(m.Permissions, "volume:export", "volume:inbox")
	reg, err := plugin.NewRegistry(&plugin.Plugin{Manifest: m, Image: func() ([]byte, string, error) { return []byte("img"), "abcdef0123456789", nil }, Serve: probe.Serve})
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, eng: newStub(t, reg), vol: &stubVolumes{}, reg: reg, dir: t.TempDir()}
	r.open(nil)
	r.eng.setMachines(running("web"))
	return r, "shareprobe"
}

func (r *rig) disks(name string) []engine.PluginDisk {
	r.eng.mu.Lock()
	defer r.eng.mu.Unlock()
	if in := r.eng.insts["shop/"+name]; in != nil {
		return slices.Clone(in.disks)
	}
	return nil
}

func (r *rig) members(vol string) []string {
	r.vol.mu.Lock()
	defer r.vol.mu.Unlock()
	var out []string
	for _, m := range r.vol.members["shop/"+vol] {
		out = append(out, m.Machine+":"+m.Path+":"+string(m.Access))
	}
	slices.Sort(out)
	return out
}

func mountSpec(names ...string) *api.EnvironmentSpec {
	spec := &api.EnvironmentSpec{}
	for _, n := range names {
		m := api.MachineSpec{Name: api.Name(strings.TrimPrefix(n, "vm:")), Box: "images:debian/13", Gossip: &api.GossipSpec{Transport: api.GossipMount}}
		if strings.HasPrefix(n, "vm:") {
			m.Type = api.MachineVM
		}
		if strings.HasPrefix(n, "https:") {
			m.Name, m.Gossip = api.Name(strings.TrimPrefix(n, "https:")), nil
		}
		spec.Machines = append(spec.Machines, m)
	}
	return spec
}

func (r *rig) waitFor(what string, ok func() bool) {
	r.t.Helper()
	for i := 0; i < 400; i++ {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	v, _ := r.svc.View(context.Background(), "shop", "shareprobe")
	r.t.Fatalf("timed out waiting for %s; the plugin is %s (%s)", what, v.State, v.Reason)
}

// The volumes of the templates follow the machines that ask for the mount: none while none does, an export for them all and an inbox for each when
// they do, and the container's disks follow, live. A machine that leaves loses its members and its disk (the volume stays: it is the machine's data).
func TestTheTemplatesFollowTheMachinesThatAskForTheMount(t *testing.T) {
	r, name := shareRig(t)
	ctx := context.Background()
	hash := func() string { m, _ := r.svc.Manifest(name); return m.Hash }
	r.svc.SyncSpec(ctx, "shop", mountSpec("https:web"))
	if _, err := r.svc.Set(ctx, "shop", name, api.PluginSetRequest{Enabled: true, Accept: hash()}, "person"); err != nil {
		t.Fatal(err)
	}
	r.waitFor("the plugin running", func() bool { return r.stateOf(name) == api.PluginRunning })
	if got := r.disks(name); len(got) != 1 || got[0].Path != "/var/lib/wei-plugin/data" {
		t.Fatalf("no machine asks: the disks are %+v, want the data volume alone", got)
	}
	if got := r.vol.ListPluginVolumes("shop", name); len(got) != 1 {
		t.Fatalf("no machine asks: the volumes are %v", got)
	}

	// Two ask (one is a VM: not selected), one does not.
	r.svc.SyncSpec(ctx, "shop", mountSpec("web", "db", "https:cache", "vm:win"))
	r.waitFor("the export for web and db", func() bool { return len(r.members("wei-plugin-shareprobe-export")) == 2 })
	if got := r.members("wei-plugin-shareprobe-export"); !slices.Equal(got, []string{"db:/mnt/gossip:ro", "web:/mnt/gossip:ro"}) {
		t.Errorf("the export's members: %v", got)
	}
	if got := r.members("wei-plugin-shareprobe-inbox-web"); !slices.Equal(got, []string{"web:/mnt/gossip-inbox:rw"}) {
		t.Errorf("web's inbox members: %v", got)
	}
	if got := r.members("wei-plugin-shareprobe-inbox-db"); !slices.Equal(got, []string{"db:/mnt/gossip-inbox:rw"}) {
		t.Errorf("db's inbox members: %v", got)
	}
	for _, v := range []string{"wei-plugin-shareprobe-inbox-cache", "wei-plugin-shareprobe-inbox-win"} {
		if slices.Contains(r.vol.ListPluginVolumes("shop", name), v) {
			t.Errorf("%s was made for a machine that does not ask, or can't have it", v)
		}
	}
	r.waitFor("the container's disks", func() bool { return len(r.disks(name)) == 4 })
	ds := r.disks(name)
	if !strings.HasSuffix(ds[0].Path, "/data") && ds[0].Device != "data0" {
		t.Errorf("the data disk is not first: %+v", ds)
	}
	byPath := map[string]engine.PluginDisk{}
	for _, d := range ds {
		byPath[d.Path] = d
	}
	if d := byPath["/srv/gossip/export"]; d.ReadOnly {
		t.Errorf("the plugin's export is read-only: %+v", d)
	}
	if d := byPath["/srv/gossip/inbox/web"]; !d.ReadOnly || d.Device == "" {
		t.Errorf("the plugin's view of web's inbox: %+v, want read-only", d)
	}
	if _, ok := byPath["/srv/gossip/inbox/db"]; !ok {
		t.Errorf("db's inbox is not a disk: %+v", ds)
	}
	// Mode of the inbox: any user of the machine writes in it.
	var modes []string
	r.vol.mu.Lock()
	modes = slices.Clone(r.vol.modes)
	r.vol.mu.Unlock()
	if !slices.Contains(modes, "wei-plugin-shareprobe-inbox-web=1777") || !slices.Contains(modes, "wei-plugin-shareprobe-export=0755") {
		t.Errorf("the volumes were made with the modes %v", modes)
	}

	// web leaves: its members and its disk go, db keeps its own.
	r.svc.SyncSpec(ctx, "shop", mountSpec("db"))
	r.waitFor("web's inbox taken away", func() bool { return len(r.members("wei-plugin-shareprobe-inbox-web")) == 0 && len(r.disks(name)) == 3 })
	if got := r.members("wei-plugin-shareprobe-export"); !slices.Equal(got, []string{"db:/mnt/gossip:ro"}) {
		t.Errorf("the export's members after web left: %v", got)
	}
	if !slices.Contains(r.vol.ListPluginVolumes("shop", name), "wei-plugin-shareprobe-inbox-web") {
		t.Error("web's inbox volume was removed when web left: it holds what web put there")
	}

	// Nobody asks: nothing is attached, and the plugin runs on.
	r.svc.SyncSpec(ctx, "shop", mountSpec("https:db"))
	r.waitFor("no member left", func() bool { return len(r.members("wei-plugin-shareprobe-export")) == 0 && len(r.disks(name)) == 1 })
	if r.stateOf(name) != api.PluginRunning {
		t.Errorf("the plugin is %s", r.stateOf(name))
	}
}

// A machine that asked for the mount and can't have it is not a member, and the plugin's view of its link says why, naming the spec's field.
func TestAMachineThatCantHaveTheMountIsToldWhy(t *testing.T) {
	r, name := shareRig(t)
	ctx := context.Background()
	r.vol.unsupported = map[string]string{"web": "the machine's engine can't attach a shared volume"}
	r.svc.SyncSpec(ctx, "shop", mountSpec("web", "db"))
	if _, err := r.svc.Set(ctx, "shop", name, api.PluginSetRequest{Enabled: true, Accept: func() string { m, _ := r.svc.Manifest(name); return m.Hash }()}, "person"); err != nil {
		t.Fatal(err)
	}
	r.waitFor("the plugin running", func() bool { return r.stateOf(name) == api.PluginRunning })
	r.waitFor("the link says why", func() bool {
		v, err := r.svc.View(ctx, "shop", name)
		if err != nil {
			return false
		}
		for _, l := range v.Links {
			if l.Machine == "web" && l.State == api.PluginLinkUnsupported && strings.Contains(l.Reason, "/gossip/transport") && strings.Contains(l.Reason, "can't attach") {
				return true
			}
		}
		return false
	})
	if got := r.members("wei-plugin-shareprobe-export"); !slices.Equal(got, []string{"db:/mnt/gossip:ro"}) {
		t.Errorf("the export's members: %v", got)
	}
	if slices.Contains(r.vol.ListPluginVolumes("shop", name), "wei-plugin-shareprobe-inbox-web") && len(r.members("wei-plugin-shareprobe-inbox-web")) > 0 {
		t.Error("the machine that can't have it is a member of its inbox")
	}
}

// Disable keeps the volumes and takes the machines from them; disable with the data's deletion removes them all.
func TestDisableTakesTheMachinesFromTheTemplatesVolumes(t *testing.T) {
	for _, del := range []bool{false, true} {
		r, name := shareRig(t)
		ctx := context.Background()
		r.svc.SyncSpec(ctx, "shop", mountSpec("web"))
		hash := func() string { m, _ := r.svc.Manifest(name); return m.Hash }
		if _, err := r.svc.Set(ctx, "shop", name, api.PluginSetRequest{Enabled: true, Accept: hash()}, "person"); err != nil {
			t.Fatal(err)
		}
		r.waitFor("the plugin running", func() bool { return r.stateOf(name) == api.PluginRunning })
		r.waitFor("the members", func() bool { return len(r.members("wei-plugin-shareprobe-inbox-web")) == 1 })
		if _, err := r.svc.Set(ctx, "shop", name, api.PluginSetRequest{Enabled: false, DeleteData: del}, "person"); err != nil {
			t.Fatal(err)
		}
		got := r.vol.ListPluginVolumes("shop", name)
		switch {
		case del && len(got) != 0:
			t.Errorf("delete-data left %v", got)
		case !del && len(got) != 3:
			t.Errorf("disable removed volumes: left %v", got)
		}
		if !del && (len(r.members("wei-plugin-shareprobe-export")) != 0 || len(r.members("wei-plugin-shareprobe-inbox-web")) != 0) {
			t.Error("the machines still have the volumes after disable")
		}
	}
}

func (r *rig) stateOf(name string) string {
	v, _ := r.svc.View(context.Background(), "shop", name)
	return v.State
}
