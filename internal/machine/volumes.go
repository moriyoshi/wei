package machine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// VolumeDevice is a volume that a machine is a member of, as the disk device that carries it (docs/volumes.md). Only the daemon
// makes these: the name has the prefix that Merge replaces on every build, so the devices follow the member list.
type VolumeDevice struct {
	// Device is the device's name on the instance (see VolumeDeviceName).
	Device string
	// Volume is the volume's name in its environment.
	Volume string
	// Pool and Source are the storage pool and the name of the custom volume in Incus.
	Pool, Source string
	// Path is the mount point in the machine (for a Windows machine the device's neutral path, WindowsDevicePath: Incus's agent mounts
	// nothing there, and ours mounts the share at Mount).
	Path     string
	ReadOnly bool
	// Explicit says that Path was named (by the member or a mount request), not the default of the volume. The engine decides what a
	// default is on a machine of its system.
	Explicit bool
	// Mount is where a Windows machine's agent mounts the share, in its one form (C:\ProgramData\wei\volumes\data); empty elsewhere.
	Mount string
}

// Tag is the mount tag Incus gives the device, by which a Windows machine's agent finds it.
func (v VolumeDevice) Tag() string { return agentapi.MountTag(v.Device) }

// Config is the device's Incus configuration.
func (v VolumeDevice) Config() map[string]string {
	d := map[string]string{"type": "disk", "pool": v.Pool, "source": v.Source, "path": v.Path}
	if v.Mount != "" {
		// Windows can only use virtiofs (as for a synced folder): "auto" could fall back to 9p, and the guest could not tell why.
		d["io.bus"] = "virtiofs"
	}
	if v.ReadOnly {
		d["readonly"] = "true"
	}
	return d
}

// VolumeDeviceName is the name of the device of a volume on an instance: short, and one name for one volume.
func VolumeDeviceName(volume string) string {
	if len(volume) <= 40 {
		return DevVolume + volume
	}
	sum := sha256.Sum256([]byte(volume))
	return DevVolume + volume[:31] + "-" + hex.EncodeToString(sum[:4])
}

// VolumeObjectName is the name of the custom volume in Incus. The hash keeps "a-b"/"c" and "a"/"b-c" apart, as it does for instances.
func VolumeObjectName(env, volume string) string { return InstanceName(env, "vol-"+volume) }

// IsVolumeDevice says whether a device of an instance is one that carries a volume of ours.
func IsVolumeDevice(name string, d map[string]string) bool {
	return strings.HasPrefix(name, DevVolume) && d["type"] == "disk"
}

// VolumeProvider is what the engine asks of the volume service (internal/volumes): the volumes a machine is a member of, when it
// builds the machine's instance, and a word when a machine is gone.
type VolumeProvider interface {
	// VolumeDevices returns the disk devices of the volumes the machine is to have now. A volume that does not exist yet is made.
	// An error means the machine can't be built with its volumes (Incus can't make one): the build fails, naming it.
	VolumeDevices(ctx context.Context, env, machine string) ([]VolumeDevice, error)
	// MachineGone is told after a machine's instance was destroyed. The service removes the environment's volumes when no
	// machine of it is left.
	MachineGone(ctx context.Context, env, machine string)
}
