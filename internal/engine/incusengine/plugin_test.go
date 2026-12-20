package incusengine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	iapi "github.com/lxc/incus/v7/shared/api"
	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

func pluginMake(env string, run bool, hash string) engine.PluginMake {
	return engine.PluginMake{Env: env, Name: "certs", Hash: hash, Run: run, MemoryMiB: 64, CPUs: 1,
		Image: engine.PluginImage{Alias: "wei-plugin/certs/abc123", Digest: "d1", Open: func() (io.ReadSeeker, error) { return bytes.NewReader([]byte("an image")), nil }}}
}

// A plugin's instance is not a machine anywhere: not in the lists of machines, not in the cache, not in what the other features walk (egress,
// introspection, USB, the environments). It is found by its own marker, it has no network card and no profile, and nothing that happens to the
// machines of the environment (the last one destroyed too) touches it. This is the test that walks the walkers: a new list of instances that
// forgets to go by machine.Identity fails here.
func TestAPluginInstanceIsNeverAMachine(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.put("lab", machineSpec("web"))
	r.ok(r.eng.Up(ctx, "lab", upReq()))
	// An environment that has a plugin and no machine at all, and one of the machine's own environment.
	for _, env := range []string{"lab", "ghost"} {
		if _, err := r.eng.PluginEnsure(ctx, pluginMake(env, true, "h1")); err != nil {
			t.Fatalf("%s: %v", env, err)
		}
	}
	insts, err := r.eng.PluginInstances(ctx)
	if err != nil || len(insts) != 2 {
		t.Fatalf("the plugin instances: %+v %v", insts, err)
	}
	// What the incus fake holds: a container with no profile and no network card, our markers, and no machine key.
	name := machine.PluginInstanceName("lab", "certs")
	in, ok := r.inc.Instance(name)
	if !ok || in.StatusCode != iapi.Running {
		t.Fatalf("the instance %s: %+v %v", name, in, ok)
	}
	if in.Config[machine.KeyManaged] != "true" || in.Config[machine.KeyPlugin] != "certs" || in.Config[machine.KeyEnv] != "lab" || in.Config[machine.KeyMachine] != "" || in.Config[machine.KeyPluginHash] != "h1" {
		t.Errorf("markers: %v", in.Config)
	}
	if len(in.Profiles) != 0 {
		t.Errorf("profiles: %v", in.Profiles)
	}
	for dn, d := range in.ExpandedDevices {
		if d["type"] == "nic" {
			t.Errorf("a network card: %s", dn)
		}
	}
	if _, _, ok := machine.Identity(in.Config, name); ok {
		t.Error("Identity takes a plugin for a machine")
	}
	if env, p, ok := machine.PluginIdentity(in.Config, name); !ok || env != "lab" || p != "certs" {
		t.Errorf("PluginIdentity: %q %q %v", env, p, ok)
	}
	// The walkers.
	if err := r.eng.resync(ctx); err != nil {
		t.Fatal(err)
	}
	r.eng.mu.Lock()
	for n := range r.eng.cache {
		if strings.Contains(n, "plugin") || n == name {
			t.Errorf("the cache has %s", n)
		}
	}
	r.eng.mu.Unlock()
	im, err := r.eng.IntrospectMachines(ctx)
	if err != nil || len(im) != 1 || im[0].Machine != "web" {
		t.Errorf("IntrospectMachines: %+v %v", im, err)
	}
	em, err := r.eng.EgressMachines(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range em {
		if m.Machine != "web" {
			t.Errorf("EgressMachines: %+v", m)
		}
	}
	envs, err := r.eng.ListEnvironments(ctx)
	if err != nil || len(envs) != 1 || envs[0].Name != "lab" || len(envs[0].Machines) != 1 {
		t.Errorf("ListEnvironments: %+v %v", envs, err)
	}
	if _, err := r.eng.GetEnvironment(ctx, "ghost"); err == nil {
		t.Error("an environment of a plugin alone exists")
	}
	if _, err := r.eng.GetMachine(ctx, "lab", "certs"); err == nil {
		t.Error("the plugin is a machine of its environment")
	}
	usb, err := r.eng.USBHostDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = usb
	// Destroying the machines, the last one too, does not touch the plugin; nor does deleting the environment.
	r.ok(r.eng.Destroy(ctx, "lab", api.StoppingRequest{Parallel: true}))
	if _, ok := r.inc.Instance(name); !ok {
		t.Error("destroying the last machine removed the plugin's container")
	}
	if err := r.eng.DeleteEnvironment(ctx, "lab"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.inc.Instance(name); !ok {
		t.Error("deleting the environment removed the plugin's container (the plugin service does, before it)")
	}
	// An instance of that name that is not ours is never touched.
	if err := r.eng.PluginRemove(ctx, "ghost", "certs"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.inc.Instance(machine.PluginInstanceName("ghost", "certs")); ok {
		t.Error("PluginRemove left the container")
	}
}

// The image is imported once and found by its alias after; a build with another image is another alias, and an instance made for another hash is
// made again with its volumes.
func TestAPluginImageIsImportedOnceAndAChangedHashMakesTheInstanceAgain(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	first, err := r.eng.PluginEnsure(ctx, pluginMake("lab", true, "h1"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.eng.PluginEnsure(ctx, pluginMake("lab", true, "h1"))
	if err != nil || second.ID != first.ID {
		t.Fatalf("the same hash made the instance again: %+v %+v %v", first, second, err)
	}
	pool, _ := r.inc.DefaultPool(ctx)
	if err := r.inc.CreateStorageVolume(ctx, pool, iapi.StorageVolumesPost{Name: "vol", Type: "custom", ContentType: "filesystem"}); err != nil {
		t.Fatal(err)
	}
	disks := []engine.PluginDisk{{Device: "data0", Pool: pool, Source: "vol", Path: "/var/lib/wei-plugin/data"}}
	m := pluginMake("lab", true, "h2")
	m.Disks = disks
	third, err := r.eng.PluginEnsure(ctx, m)
	if err != nil || third.Hash != "h2" {
		t.Fatalf("%+v %v", third, err)
	}
	in, _ := r.inc.Instance(machine.PluginInstanceName("lab", "certs"))
	if in.Devices["data0"]["source"] != "vol" {
		t.Errorf("the volume was not attached: %v", in.Devices)
	}
	// Stopped: the container stops and the instance stays.
	st, err := r.eng.PluginEnsure(ctx, pluginMake("lab", false, "h2"))
	if err != nil || st.Running {
		t.Fatalf("%+v %v", st, err)
	}
	if in, _ := r.inc.Instance(machine.PluginInstanceName("lab", "certs")); in.StatusCode == iapi.Running {
		t.Error("still running")
	}
}

// A plugin's container that is stopped (the plugin stops it a little after the last machine halts) is removed all the same. Incus answers "The
// instance is already stopped" to a stop of a stopped instance, and the removal gave up on it: the container stayed, with the plugin's volume
// on it, so the volume could not be deleted when the environment was removed (found on podman by plugin_lifetime; the fake Incus answers the same).
func TestAStoppedPluginContainerIsRemoved(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	name := machine.PluginInstanceName("lab", "certs")
	if _, err := r.eng.PluginEnsure(ctx, pluginMake("lab", true, "h1")); err != nil {
		t.Fatal(err)
	}
	if err := r.inc.SetState(ctx, name, iapi.InstanceStatePut{Action: "stop", Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.inc.SetState(ctx, name, iapi.InstanceStatePut{Action: "stop"}); err == nil {
		t.Fatal("the fake Incus stops a stopped instance: it is not like the real one")
	}
	if err := r.eng.PluginRemove(ctx, "lab", "certs"); err != nil {
		t.Fatalf("a stopped container: %v", err)
	}
	if _, ok := r.inc.Instance(name); ok {
		t.Error("the stopped container is still there")
	}
}

// An instance of the name that is not a plugin's is a conflict that names it, and is left as it is.
func TestAnInstanceOfAPluginsNameThatIsNotOursIsLeftAlone(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	name := machine.PluginInstanceName("lab", "certs")
	if err := r.inc.CreateInstance(ctx, iapi.InstancesPost{Name: name, Type: iapi.InstanceTypeContainer, InstancePut: iapi.InstancePut{Config: map[string]string{"user.x": "y"}}}, incus.ImageRef{Empty: true}, nil); err != nil {
		t.Fatal(err)
	}
	_, err := r.eng.PluginEnsure(ctx, pluginMake("lab", true, "h1"))
	if err == nil || !strings.Contains(err.Error(), "not the plugin") {
		t.Fatalf("%v", err)
	}
	if err := r.eng.PluginRemove(ctx, "lab", "certs"); err == nil {
		t.Error("removed an instance that is not ours")
	}
	if _, ok := r.inc.Instance(name); !ok {
		t.Error("the instance was removed")
	}
}

// A `dir` pool keeps a container's files in containers/<instance>/rootfs and a custom volume's in custom/default_<volume> under the pool's source:
// the daemon is told those paths (to keep the soft disk limit), from the pool's own layout and the names it gave. A pool that is not a folder of this
// computer, or one whose folders are not here, is said to be so, in words.
func TestAPluginsFoldersAreThePoolsOwn(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	src := t.TempDir()
	r.inc.SetPoolSource(src, "")
	inst := machine.PluginInstanceName("lab", "certs")
	disks := []engine.PluginDisk{{Device: "data0", Pool: "local", Source: "wei-plugin-certs", Path: "/data"}}
	if _, err := r.eng.PluginFolders(ctx, "lab", "certs", disks); !errors.As(err, new(*engine.Error)) || !strings.Contains(err.Error(), "not a folder the daemon can see") {
		t.Fatalf("folders that are not there: %v", err)
	}
	for _, d := range []string{filepath.Join(src, "containers", inst, "rootfs"), filepath.Join(src, "custom", "default_wei-plugin-certs")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f, err := r.eng.PluginFolders(ctx, "lab", "certs", disks)
	if err != nil {
		t.Fatal(err)
	}
	if f.Root != filepath.Join(src, "containers", inst, "rootfs") || f.Volumes["wei-plugin-certs"] != filepath.Join(src, "custom", "default_wei-plugin-certs") {
		t.Errorf("%+v", f)
	}
	// A folder that is a link is not a folder of the pool's.
	os.RemoveAll(filepath.Join(src, "custom", "default_wei-plugin-certs"))
	if err := os.Symlink("/etc", filepath.Join(src, "custom", "default_wei-plugin-certs")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.eng.PluginFolders(ctx, "lab", "certs", disks); err == nil {
		t.Error("a link was taken for the volume's folder")
	}
	// No source, or another driver.
	r.inc.SetPoolSource("", "")
	if _, err := r.eng.PluginFolders(ctx, "lab", "certs", nil); err == nil || !strings.Contains(err.Error(), "no folder on this computer") {
		t.Errorf("a pool with no source: %v", err)
	}
	r.inc.SetPoolSource(src, "zfs")
	if _, err := r.eng.PluginFolders(ctx, "lab", "certs", nil); err == nil || !strings.Contains(err.Error(), "dir pool") {
		t.Errorf("a zfs pool: %v", err)
	}
}

// A person's setting that changes a plugin's memory changes the limit of the container that is there (the same instance, running or not), and a
// plugin whose memory did not change is not touched.
func TestAPluginMemoryChangeIsAppliedToTheExistingContainer(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	name := machine.PluginInstanceName("lab", "certs")
	first, err := r.eng.PluginEnsure(ctx, pluginMake("lab", true, "h1"))
	if err != nil {
		t.Fatal(err)
	}
	if in, _ := r.inc.Instance(name); in.Config["limits.memory"] != "64MiB" {
		t.Fatalf("limits.memory at first: %q", in.Config["limits.memory"])
	}
	m := pluginMake("lab", false, "h1")
	m.MemoryMiB = 512
	second, err := r.eng.PluginEnsure(ctx, m)
	if err != nil || second.ID != first.ID {
		t.Fatalf("the container was made again: %+v %+v %v", first, second, err)
	}
	if in, _ := r.inc.Instance(name); in.Config["limits.memory"] != "512MiB" {
		t.Errorf("limits.memory after the change: %q", in.Config["limits.memory"])
	}
	m.Run = true
	if _, err := r.eng.PluginEnsure(ctx, m); err != nil {
		t.Fatal(err)
	}
	if in, _ := r.inc.Instance(name); in.Config["limits.memory"] != "512MiB" || in.StatusCode != iapi.Running {
		t.Errorf("after the start: %q %v", in.Config["limits.memory"], in.StatusCode)
	}
}
