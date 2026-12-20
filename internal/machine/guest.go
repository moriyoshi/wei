package machine

import (
	"fmt"
	"path/filepath"
	"strings"

	provapi "github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// DevAgent is the disk device that carries Incus's own agent installer, for an
// image whose VM needs it (Windows images do). Incus attaches the volume as a
// CD-ROM; the image's builder runs the installer from it, and the VM keeps the
// disk so that the agent can update itself.
const DevAgent = DevicePrefix + "agent"

// agentConfigSource is the source of the disk device Incus recognises as the
// agent's configuration drive.
const agentConfigSource = "agent:config"

// ImageTraits is what the machine's image says about how its VM has to be set
// up. They are properties Incus stores with the image and copies to the
// instance as image.* keys, so the same answer comes from the image when the
// machine is created and from the instance afterwards.
type ImageTraits struct {
	// OS is the system, decided by Incus's own rule (see agentapi.IsWindowsImageOS).
	OS agentapi.GuestOS
	// CDROMAgent: the image has `requirements.cdrom_agent: true`, so Incus
	// refuses to start a VM without an agent:config disk.
	CDROMAgent bool
	// NoSecureBoot: the image has `requirements.secureboot: false`, so Incus
	// refuses to start a VM with secure boot on.
	NoSecureBoot bool
}

// TraitsOfProps reads the traits from an image's properties (the `os` and
// `requirements.*` keys of api.Image.Properties).
func TraitsOfProps(props map[string]string) ImageTraits {
	cfg := make(map[string]string, len(props))
	for k, v := range props {
		cfg["image."+k] = v
	}
	return TraitsOfConfig(cfg)
}

// TraitsOfConfig reads the traits from an instance's configuration.
func TraitsOfConfig(cfg map[string]string) ImageTraits {
	t := ImageTraits{OS: agentapi.GuestOSOfConfig(cfg)}
	t.CDROMAgent = isTrue(cfg["image.requirements.cdrom_agent"])
	t.NoSecureBoot = strings.EqualFold(strings.TrimSpace(cfg["image.requirements.secureboot"]), "false")
	return t
}

func isTrue(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "on":
		return true
	}
	return false
}

// KeyAgentMetrics is the Incus key that makes it read a virtual machine's
// figures from the guest's agent.
const KeyAgentMetrics = "security.agent.metrics"

// applyTraits adds to a built machine what the image needs: the agent disk,
// and secure boot off where the image can't use it. A security.secureboot the
// spec's incus_config sets is the user's and is never overwritten; Incus then
// answers with its own message if the image can't run that way.
func applyTraits(b *Built, spec provapi.MachineSpec, t ImageTraits) {
	if spec.Type != provapi.MachineVM {
		return
	}
	if t.CDROMAgent {
		b.Devices[DevAgent] = map[string]string{"type": "disk", "source": agentConfigSource}
	}
	if t.NoSecureBoot {
		if _, set := spec.IncusConfig["security.secureboot"]; !set {
			b.Config["security.secureboot"] = "false"
		}
	}
	// Incus reads a virtual machine's figures (GET /1.0/metrics, the sampler of
	// what machines use) from its own agent in the guest, one connection each
	// time, and a Windows guest's agent stops answering after a few dozen
	// of them. With this off Incus reads the machine from the host instead: no
	// processor time, but memory, disk and network, and nothing is asked of the
	// guest. The user's own incus_config wins, and so does a value a person
	// set on the instance: it is a default that a start fills in where there is
	// none (Merge), so that a machine made before this, or by hand, gets it the
	// next time it starts and never while it runs.
	if t.OS == agentapi.OSWindows {
		if _, set := spec.IncusConfig[KeyAgentMetrics]; !set {
			b.Config[KeyAgentMetrics] = "false"
			if b.Defaults == nil {
				b.Defaults = map[string]bool{}
			}
			b.Defaults[KeyAgentMetrics] = true
		}
	}
}

// PlanFoldersFor is PlanFolders for the system the machine runs.
//
// Synced folders on Windows (virtiofs through WinFsp) are not built yet; this
// is where they will be planned. Until then a spec with a folder is refused,
// naming it, rather than started without the folder.
func PlanFoldersFor(spec provapi.MachineSpec, os agentapi.GuestOS) ([]FolderPlan, error) {
	if os == agentapi.OSWindows {
		return planWindowsFolders(spec)
	}
	return PlanFolders(spec)
}

// planWindowsFolders plans the synced folders of a Windows machine. Incus
// attaches each as a virtiofs device (without a path: its agent mounts nothing
// on Windows), and our agent mounts it, by the device's tag, where the guest
// path says. The guest path must be a Windows one; "/vagrant" and other Linux
// paths are refused, naming the field, because there is no one place they mean
// (the Vagrant commands map the default "/vagrant" to C:\vagrant themselves).
func planWindowsFolders(spec provapi.MachineSpec) ([]FolderPlan, error) {
	var out []FolderPlan
	seen := map[string]int{}
	for i, f := range spec.SyncedFolders {
		if f.Owner != "" || f.Group != "" {
			return nil, fmt.Errorf("synced_folders/%d/owner: owner and group aren't supported on a Windows machine; the files show as owned by the project's owner", i)
		}
		mp, err := agentapi.NormalizeWindowsMountPoint(string(f.Guest))
		if err != nil {
			if strings.HasPrefix(string(f.Guest), "/") {
				// A Linux path on a Windows box: nearly always a Vagrantfile
				// that doesn't say the machine is Windows, so that the CLI kept
				// the default "/vagrant".
				return nil, fmt.Errorf("synced_folders/%d/guest: %q is a Linux path and this box is Windows: give a path with a drive such as C:/vagrant; in a Vagrantfile add config.vm.guest = :windows, which makes the default /vagrant folder C:\\vagrant", i, f.Guest)
			}
			return nil, fmt.Errorf("synced_folders/%d/guest: %v", i, err)
		}
		key := strings.ToLower(mp)
		if j, dup := seen[key]; dup {
			return nil, fmt.Errorf("synced_folders/%d/guest: %q is the same place as synced_folders/%d", i, f.Guest, j)
		}
		seen[key] = i
		dev := fmt.Sprintf("%s%d", DevFolder, i)
		out = append(out, FolderPlan{
			Device: dev, Host: filepath.Clean(string(f.Host)), Guest: WindowsDevicePath(dev), Mount: mp, ReadOnly: f.ReadOnly, Optional: f.Optional,
		})
	}
	return out, nil
}

// CheckSpecFor refuses what a machine of the given system can't do, naming the
// field. Nothing is ignored silently.
func CheckSpecFor(spec provapi.MachineSpec, os agentapi.GuestOS) error {
	if os != agentapi.OSWindows {
		for i, p := range spec.Provisioners {
			switch {
			case p.Shell != nil && p.Shell.Interpreter != "":
				return fmt.Errorf("provisioners/%d/interpreter: %q is for Windows machines; this machine doesn't run Windows", i, p.Shell.Interpreter)
			case p.File != nil && !strings.HasPrefix(string(p.File.Destination), "/"):
				return fmt.Errorf("provisioners/%d/destination: %q is not a path of this machine; give an absolute path starting with /", i, p.File.Destination)
			case p.Ansible != nil && p.Ansible.ProvisioningPath != "" && !strings.HasPrefix(string(p.Ansible.ProvisioningPath), "/"):
				return fmt.Errorf("provisioners/%d/provisioning_path: %q is not a path of this machine", i, p.Ansible.ProvisioningPath)
			}
		}
		for i, f := range spec.SyncedFolders {
			if f.Optional {
				return fmt.Errorf("synced_folders/%d/optional: only a Windows machine can go on without a folder it can't mount", i)
			}
			if !strings.HasPrefix(string(f.Guest), "/") {
				return fmt.Errorf("synced_folders/%d/guest: %q is not a path of this machine; give an absolute path starting with /", i, f.Guest)
			}
		}
		return nil
	}
	if len(spec.SSH.AuthorizedKeys) > 0 {
		return fmt.Errorf("ssh.authorized_keys: a Windows machine has no SSH server of ours; the agent runs commands, files and terminals, so keys aren't installed")
	}
	if spec.Type != provapi.MachineVM {
		return fmt.Errorf("type: Windows images run only as virtual machines")
	}
	for i, p := range spec.Provisioners {
		if p.Ansible != nil {
			return fmt.Errorf("provisioners/%d: ansible_local needs Ansible in the machine and runs on Linux only; use a shell provisioner", i)
		}
	}
	return nil
}
