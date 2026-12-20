package incusengine

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

// Where the host's ids reach the guest as they are (a privileged container,
// whether it is the profile that makes it so or not, and a VM), the SSH user
// takes the synced folder owner's ids, so that it owns the files and can write
// to them. The image's own account that has them is moved out of the way.

func foldersSpec(mut ...func(*api.MachineSpec)) api.MachineSpec {
	return machineSpec("web", append([]func(*api.MachineSpec){func(m *api.MachineSpec) {
		m.SyncedFolders = []api.SyncedFolder{{Host: "/home/u/proj", Guest: "/vagrant"}}
	}}, mut...)...)
}

func (r *rig) putOwned(owner api.Owner, machines ...api.MachineSpec) {
	r.t.Helper()
	spec := api.EnvironmentSpec{ProjectPath: "/home/u/proj", Owner: owner, Machines: machines}
	if _, err := r.eng.PutEnvironment(context.Background(), "shop", spec); err != nil {
		r.t.Fatal(err)
	}
}

func TestPrivilegedContainerUserTakesTheOwnersIDs(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.inc.SetProfileConfig("security.privileged", "true") // from a profile, not the instance
	r.world.TakeMovableUID(1000, "debian")
	r.put("shop", foldersSpec())
	op := r.ok(r.eng.Up(ctx, "shop", upReq()))
	m := r.machine("shop", "web")
	u, _ := r.world.User(m.Instance, "vagrant")
	if u.UID != 1000 || u.GID != 1000 {
		t.Errorf("the SSH user is %d:%d", u.UID, u.GID)
	}
	if to := r.world.Moved("debian"); to == 0 {
		t.Error("the image's account was not moved")
	}
	if s := r.steps(op.ID); !strings.Contains(s, "Moved debian") {
		t.Errorf("the move isn't said:\n%s", s)
	}
	inst, _ := r.inc.Instance(m.Instance)
	if inst.Config["raw.idmap"] != "" {
		t.Errorf("raw.idmap = %q, which does nothing in a privileged container", inst.Config["raw.idmap"])
	}
	if inst.Devices["provision-folder-0"]["path"] != "/vagrant" {
		t.Errorf("the folder is not attached: %v", inst.Devices)
	}
}

func TestVMUserTakesTheOwnersIDsToo(t *testing.T) {
	r := newRig(t)
	r.world.TakeMovableUID(1000, "ubuntu")
	r.put("shop", foldersSpec(func(m *api.MachineSpec) { m.Type = api.MachineVM }))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	u, _ := r.world.User(r.machine("shop", "web").Instance, "vagrant")
	if u.UID != 1000 || r.world.Moved("ubuntu") == 0 {
		t.Errorf("uid %d, moved to %d", u.UID, r.world.Moved("ubuntu"))
	}
}

// An account the agent can't move (a system account, one in use) stays; `up`
// still succeeds, and says that the folders aren't the SSH user's to write.
func TestUserWithoutTheOwnersIDsIsExplained(t *testing.T) {
	r := newRig(t)
	r.inc.SetProfileConfig("security.privileged", "true")
	r.world.TakeUID(1000, "debian") // not movable
	r.put("shop", foldersSpec())
	op := r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	if op.Status != api.OpSucceeded {
		t.Fatal(op.Error)
	}
	u, _ := r.world.User(r.machine("shop", "web").Instance, "vagrant")
	s := r.steps(op.ID)
	if u.UID == 1000 || !strings.Contains(s, "debian, which was left alone") || !strings.Contains(s, "Warning: the synced folders' files belong to uid 1000") {
		t.Errorf("uid %d:\n%s", u.UID, s)
	}
}

// Root's ids are never taken, whoever the host's owner is.
func TestOwnerRootNeverMakesTheSSHUserRoot(t *testing.T) {
	r := newRig(t)
	r.inc.SetProfileConfig("security.privileged", "true")
	r.putOwned(api.Owner{UID: 0, GID: 0}, foldersSpec())
	op := r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	u, _ := r.world.User(r.machine("shop", "web").Instance, "vagrant")
	if u.UID == 0 || u.GID == 0 {
		t.Fatalf("the SSH user is %d:%d", u.UID, u.GID)
	}
	if s := r.steps(op.ID); !strings.Contains(s, "belong to root on the host") {
		t.Errorf("not explained:\n%s", s)
	}
}

// Where ids are mapped (an unprivileged container) nothing changes: the image's
// account stays and raw.idmap shows the owner as the SSH user.
func TestUnprivilegedContainerKeepsTheImagesAccounts(t *testing.T) {
	r := newRig(t)
	r.world.TakeMovableUID(1000, "debian")
	r.put("shop", foldersSpec())
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	m := r.machine("shop", "web")
	u, _ := r.world.User(m.Instance, "vagrant")
	inst, _ := r.inc.Instance(m.Instance)
	if r.world.Moved("debian") != 0 || u.UID == 1000 || !strings.HasPrefix(inst.Config["raw.idmap"], "uid 1000 ") {
		t.Errorf("moved %d, uid %d, raw.idmap %q", r.world.Moved("debian"), u.UID, inst.Config["raw.idmap"])
	}
}

// A machine that was set up before is never reshuffled; if it doesn't have the
// owner's ids, a later set-up says so and changes nothing.
func TestExistingUserKeepsItsIDs(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.world.TakeMovableUID(1000, "debian")
	r.put("shop", foldersSpec())
	r.ok(r.eng.Up(ctx, "shop", upReq())) // unprivileged: the SSH user gets another id
	m := r.machine("shop", "web")
	before, _ := r.world.User(m.Instance, "vagrant")

	r.inc.SetProfileConfig("security.privileged", "true")
	r.put("shop", foldersSpec(func(m *api.MachineSpec) { m.Hostname = "renamed" }))
	op := r.ok(r.eng.Reload(ctx, "shop", upReq()))
	after, _ := r.world.User(m.Instance, "vagrant")
	if after.UID != before.UID || r.world.Moved("debian") != 0 {
		t.Errorf("uid %d -> %d, debian moved to %d", before.UID, after.UID, r.world.Moved("debian"))
	}
	if s := r.steps(op.ID); !strings.Contains(s, "never changes an existing user's ids") {
		t.Errorf("not said:\n%s", s)
	}
}
