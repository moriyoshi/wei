package incusengine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/machine"
)

// A machine that has been lived in: an identity, keys, the agent's state, a CA the agent installed, and a person's work.
var liveMachineFiles = map[string]string{
	"/etc/machine-id":                                        "0123456789abcdef0123456789abcdef\n",
	"/etc/ssh/ssh_host_ed25519_key":                          "HOSTKEY",
	"/etc/ssh/ssh_host_ed25519_key.pub":                      "HOSTPUB",
	"/etc/ssh/sshd_config":                                   "PasswordAuthentication no\n",
	"/var/lib/wei-agent/jobs/1.json":                         "{}",
	"/usr/local/share/ca-certificates/wei-egress-a1b2c3.crt": "CA",
	"/home/vagrant/work/notes.txt":                           "my work\n",
	"/etc/hostname":                                          "web\n",
}

func (r *rig) boxFiles(t *testing.T, name string) map[string]string {
	t.Helper()
	img, err := r.inc.FindImage(context.Background(), box.LocalAlias(name, "", api.MachineContainer), "container")
	if err != nil || img == nil {
		t.Fatalf("the box %s: %v, %v", name, img, err)
	}
	files := r.inc.ImageFiles(img.Fingerprint)
	if files == nil {
		t.Fatalf("the image of box %s was not made from an instance", name)
	}
	return files
}

func (r *rig) leftovers(t *testing.T) (copies, snapshots []string) {
	t.Helper()
	for _, n := range r.inc.Names() {
		if strings.HasPrefix(n, "wei-box-") {
			copies = append(copies, n)
		}
		ss, _ := r.inc.ListSnapshots(context.Background(), n)
		for _, s := range ss {
			snapshots = append(snapshots, n+"/"+s.Name)
		}
	}
	return
}

func upWithFiles(t *testing.T, r *rig) string {
	t.Helper()
	r.put("shop", machineSpec("web"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "web").Instance
	r.inc.SetGuestFiles(inst, liveMachineFiles)
	return inst
}

func TestPackageARunningMachineNeedsToBeToldHow(t *testing.T) {
	r := newRig(t)
	upWithFiles(t, r)
	_, err := r.eng.Package(context.Background(), "shop", "web", api.PackageRequest{Box: "mine/web"})
	if err == nil || !strings.Contains(err.Error(), "live") || !strings.Contains(err.Error(), "stop") {
		t.Fatalf("a running machine was packaged without saying how, or the refusal does not say what to do: %v", err)
	}
	if n := r.inc.CallCount("CreateSnapshot"); n != 0 {
		t.Errorf("a snapshot was taken for a request that was refused")
	}
}

// The live path: a snapshot of the running machine is copied, the copy is sealed and published, and the snapshot and the copy are gone. The
// machine is as it was.
func TestPackageLiveMakesABoxWithoutTheMachinesIdentityAndLeavesNothingBehind(t *testing.T) {
	r := newRig(t)
	inst := upWithFiles(t, r)
	op := r.ok(r.eng.Package(context.Background(), "shop", "web", api.PackageRequest{Box: "mine/web", Live: true, SuggestedPlugins: []string{"logs", "metrics"}}))

	files := r.boxFiles(t, "mine/web")
	for _, gone := range []string{"/etc/ssh/ssh_host_ed25519_key", "/etc/ssh/ssh_host_ed25519_key.pub", "/var/lib/wei-agent/jobs/1.json", "/usr/local/share/ca-certificates/wei-egress-a1b2c3.crt"} {
		if _, ok := files[gone]; ok {
			t.Errorf("the box has %s", gone)
		}
	}
	if _, ok := files[sealPath]; ok {
		t.Errorf("the box carries the program that took the identity out")
	}
	if got := strings.TrimSpace(files["/etc/machine-id"]); got != "" {
		t.Errorf("the box has the machine's id %q", got)
	}
	for p, want := range map[string]string{"/home/vagrant/work/notes.txt": "my work\n", "/etc/ssh/sshd_config": "PasswordAuthentication no\n", "/etc/hostname": "web\n"} {
		if files[p] != want {
			t.Errorf("%s in the box: %q, want %q", p, files[p], want)
		}
	}

	// The machine is untouched and still running.
	if m := r.machine("shop", "web"); m.State != api.StateRunning {
		t.Errorf("the machine is %s after the box was made", m.State)
	}
	if got := r.inc.GuestFiles(inst)["/etc/machine-id"]; got != liveMachineFiles["/etc/machine-id"] {
		t.Errorf("the machine's own id changed: %q", got)
	}
	if got := r.inc.GuestFiles(inst)["/etc/ssh/ssh_host_ed25519_key"]; got != "HOSTKEY" {
		t.Errorf("the machine lost its host key")
	}

	if n := r.inc.CallCount("CreateSnapshot"); n != 1 {
		t.Errorf("snapshots taken: %d, want 1", n)
	}
	if r.inc.CallCount("DeleteSnapshot") != 1 || r.inc.CallCount("CopyInstance") != 1 {
		t.Errorf("calls: %v", r.inc.Calls())
	}
	if copies, snaps := r.leftovers(t); len(copies) > 0 || len(snaps) > 0 {
		t.Errorf("left behind: copies %v, snapshots %v", copies, snaps)
	}
	if s := r.steps(op.ID); !strings.Contains(s, "crash-consistent") {
		t.Errorf("the operation does not say the copy is crash-consistent:\n%s", s)
	}
	if out := r.output(op.ID, "seal"); !strings.Contains(out, "seal: ") && out == "" {
		t.Logf("seal said nothing")
	}

	sug, err := r.st.BoxSuggestions()
	if err != nil || !slices.Equal(sug["mine/web"], []string{"logs", "metrics"}) {
		t.Errorf("suggestions: %v %v", sug, err)
	}
}

func TestPackageStopFirstHaltsTheMachineAndMakesACleanCopy(t *testing.T) {
	r := newRig(t)
	inst := upWithFiles(t, r)
	r.ok(r.eng.Package(context.Background(), "shop", "web", api.PackageRequest{Box: "mine/web", StopFirst: true}))
	if m := r.machine("shop", "web"); m.State != api.StatePoweroff {
		t.Errorf("the machine is %s, want halted", m.State)
	}
	if r.inc.CallCount("CreateSnapshot") != 0 {
		t.Error("a snapshot was taken of a machine that had been halted")
	}
	files := r.boxFiles(t, "mine/web")
	if _, ok := files["/etc/ssh/ssh_host_ed25519_key"]; ok {
		t.Error("the box has the machine's SSH host key")
	}
	if r.inc.GuestFiles(inst)["/etc/ssh/ssh_host_ed25519_key"] != "HOSTKEY" {
		t.Error("the machine lost its host key")
	}
	if copies, snaps := r.leftovers(t); len(copies)+len(snaps) > 0 {
		t.Errorf("left behind: %v %v", copies, snaps)
	}
}

func TestPackageAHaltedMachineIsSealedToo(t *testing.T) {
	r := newRig(t)
	upWithFiles(t, r)
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{}))
	r.ok(r.eng.Package(context.Background(), "shop", "web", api.PackageRequest{Box: "mine/web"}))
	files := r.boxFiles(t, "mine/web")
	if _, ok := files["/etc/ssh/ssh_host_ed25519_key"]; ok {
		t.Error("the box has the machine's SSH host key")
	}
	if files["/home/vagrant/work/notes.txt"] == "" {
		t.Error("the person's work is not in the box")
	}
}

// Nothing is published with the identity in it: a copy that cannot be sealed fails the packaging, and the copy and the snapshot are removed.
func TestPackageThatCannotSealPublishesNothingAndCleansUp(t *testing.T) {
	r := newRig(t)
	upWithFiles(t, r)
	r.inc.OnCall(func(method, name string) error {
		if method == "Exec" && strings.HasPrefix(name, "wei-box-") {
			return errors.New("exec refused")
		}
		return nil
	})
	op := r.wait(r.eng.Package(context.Background(), "shop", "web", api.PackageRequest{Box: "mine/web", Live: true}))
	if op.Status != api.OpFailed {
		t.Fatalf("status %s", op.Status)
	}
	if img, _ := r.inc.FindImage(context.Background(), box.LocalAlias("mine/web", "", api.MachineContainer), "container"); img != nil {
		t.Error("a box was published though the copy was not sealed")
	}
	if r.inc.CallCount("PublishInstance") != 0 {
		t.Error("PublishInstance was called")
	}
	if copies, snaps := r.leftovers(t); len(copies)+len(snaps) > 0 {
		t.Errorf("left behind: %v %v", copies, snaps)
	}
	if m := r.machine("shop", "web"); m.State != api.StateRunning {
		t.Errorf("the machine is %s", m.State)
	}
}

// A copy that an earlier daemon left (it stopped in the middle) is found and removed when the daemon reads the instances.
func TestALeftoverBoxCopyIsRemovedAtStart(t *testing.T) {
	r := newRig(t)
	upWithFiles(t, r)
	inst := r.machine("shop", "web").Instance
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{}))
	put := boxTempPut(mustInstance(t, r, inst), "op-gone")
	if err := r.inc.CopyInstance(context.Background(), "wei-box-gone", inst, put); err != nil {
		t.Fatal(err)
	}
	r.restart()
	until(t, "the leftover copy to be removed", func() bool { return !slices.Contains(r.inc.Names(), "wei-box-gone") })
	if !slices.Contains(r.inc.Names(), inst) {
		t.Fatal("the machine itself was removed")
	}
}

func mustInstance(t *testing.T, r *rig, name string) *iapi.InstanceFull {
	t.Helper()
	in, _, err := r.inc.GetInstance(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// What the copy is made with: none of our keys (so it is not taken for a machine, and does not start by itself), no device but the disk, and
// a mark that says whose it is.
func TestBoxTempPutNeutralisesWhatMustNotCarryOver(t *testing.T) {
	r := newRig(t)
	inst := upWithFiles(t, r)
	in := mustInstance(t, r, inst)
	put := boxTempPut(in, "op-1")
	if put.Config[machine.KeyManaged] != "" {
		t.Errorf("the copy keeps the managed mark: %q", put.Config[machine.KeyManaged])
	}
	if _, ok := put.Config[machine.KeyManaged]; !ok {
		t.Error("the managed mark is not overridden: Incus would copy it from the machine")
	}
	if put.Config[machine.KeyBoxTemp] != "op-1" || put.Config["boot.autostart"] != "false" {
		t.Errorf("config %v", put.Config)
	}
	for name, d := range in.ExpandedDevices {
		if d["type"] == "disk" && d["path"] == "/" {
			if _, ok := put.Devices[name]; ok {
				t.Errorf("the root disk %s is overridden", name)
			}
			continue
		}
		if put.Devices[name]["type"] != "none" {
			t.Errorf("device %s (%s) is not neutralised: %v", name, d["type"], put.Devices[name])
		}
	}
}
