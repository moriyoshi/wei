package machine

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// FolderPlan is one synced folder as an Incus disk device.
type FolderPlan struct {
	Device string
	Host   string
	// Guest is the device's path, where Incus's own agent mounts it. Incus
	// insists on one for a host folder in a VM; on Windows its agent mounts
	// nothing, so there it is a neutral name (WindowsDevicePath) and ours
	// mounts the folder at Mount.
	Guest string
	// Mount is the Windows path where the agent mounts the folder, in its one
	// form (C:\vagrant); empty on other systems.
	Mount    string
	ReadOnly bool
	// Optional: the machine goes on without it when it can't be mounted
	// (Windows only).
	Optional bool
	// Volume is the name of the volume when this is a shared volume that a Windows machine is a member of (docs/volumes.md): it is
	// mounted as a folder is, but is never needed for the machine to boot.
	Volume string
}

// Describe says in a sentence what the share is, for a note about why it is not mounted.
func (f FolderPlan) Describe() string {
	if f.Volume != "" {
		return fmt.Sprintf("The volume %s (at %s)", f.Volume, f.MountPoint())
	}
	return fmt.Sprintf("The synced folder %s (from %s)", f.MountPoint(), f.Host)
}

// WindowsDevicePath is the path of the device of a folder of a Windows machine.
// Incus needs a path that is valid on its own host and records it only for
// its agent, which doesn't mount anything on Windows; a Windows path such as
// C:/data would be one that a stricter Incus could refuse.
func WindowsDevicePath(device string) string { return "/wei/" + device }

// MountPoint is where the folder appears in the machine, whichever agent
// mounts it.
func (f FolderPlan) MountPoint() string {
	if f.Mount != "" {
		return f.Mount
	}
	return f.Guest
}

// Tag is the mount tag Incus gives the device, by which the guest finds it.
func (f FolderPlan) Tag() string { return agentapi.MountTag(f.Device) }

// PlanFolders turns the spec's synced folders into devices. Only one guest
// user can own the files: a container maps one host uid and gid to one guest
// uid and gid (raw.idmap), and a VM shows the host's numbers as they are. A
// folder that asks for a different owner or group than the SSH user can't be
// honoured, so it is refused rather than silently owned by the wrong user.
func PlanFolders(spec api.MachineSpec) ([]FolderPlan, error) {
	user := spec.SSH.User
	if user == "" {
		user = api.DefaultSSHUser
	}
	var out []FolderPlan
	for i, f := range spec.SyncedFolders {
		if f.Owner != "" && f.Owner != user {
			return nil, fmt.Errorf("synced_folders/%d: owner %q isn't supported; files are owned by the SSH user %q", i, f.Owner, user)
		}
		if f.Group != "" && f.Group != user {
			return nil, fmt.Errorf("synced_folders/%d: group %q isn't supported; files belong to the SSH user's group %q", i, f.Group, user)
		}
		out = append(out, FolderPlan{
			Device: fmt.Sprintf("%s%d", DevFolder, i), Host: filepath.Clean(string(f.Host)),
			Guest: path.Clean(string(f.Guest)), ReadOnly: f.ReadOnly,
		})
	}
	return out, nil
}

// IDsUnmapped says whether the host's user and group numbers reach the guest
// as they are, which is so for a VM (virtiofs) and for a privileged container,
// where raw.idmap has no effect. cfg must be the instance's expanded config:
// privileged can come from a profile.
func IDsUnmapped(t api.MachineType, cfg map[string]string) bool {
	if t == api.MachineVM {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(cfg["security.privileged"])) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}

// IDMap returns the raw.idmap value that makes the owner's host uid and gid
// appear as the guest user's ids inside a container.
func IDMap(hostUID, hostGID, guestUID, guestGID int) string {
	return fmt.Sprintf("uid %d %d\ngid %d %d", hostUID, guestUID, hostGID, guestGID)
}

// PrepareHostFolder makes sure a synced folder's host path is usable: an
// existing directory, or one it creates (owned by owner) when create is set.
// It never follows the last element if that is a symlink to a file.
func PrepareHostFolder(f api.SyncedFolder, owner api.Owner) error {
	p := filepath.Clean(string(f.Host))
	st, err := os.Stat(p)
	switch {
	case err == nil:
		if !st.IsDir() {
			return fmt.Errorf("synced folder %s is not a directory", p)
		}
		return nil
	case !os.IsNotExist(err):
		return fmt.Errorf("synced folder %s: %w", p, err)
	case !f.Create:
		return fmt.Errorf("synced folder %s does not exist (set create: true to have it made)", p)
	}
	if err := mkdirAllOwned(p, owner); err != nil {
		return fmt.Errorf("create synced folder %s: %w", p, err)
	}
	return nil
}
