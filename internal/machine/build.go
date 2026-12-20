package machine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/lxc/incus/v7/shared/api"

	provapi "github.com/moriyoshi/wei/api"
)

// KeyRootDev is "true" when the instance's own root disk device (as opposed
// to the profile's) was put there by us, for a pool or size.
const KeyRootDev = "user.wei.root-device"

// KeyIDMap records the raw.idmap this daemon wrote, so a raw.idmap it didn't
// write (someone's own mapping, set directly on the instance) is never removed.
const KeyIDMap = "user.wei.idmap"

// BuildInput is everything that turns a spec into instance config.
type BuildInput struct {
	Env   string
	Spec  provapi.MachineSpec
	Owner provapi.Owner
	// RootPool is the pool of the root disk when it is set locally: a
	// configured storage pool, or the default one when a size is given.
	// Empty leaves the profile's root disk alone.
	RootPool string
	// Ports are the container's forwarded ports with their final host ports.
	// VM ports are forwarded by the daemon, not by Incus, and aren't devices.
	Ports   []PlannedPort
	NICs    []NICPlan
	Folders []FolderPlan
	// Volumes are the volumes the machine is a member of, as disk devices (docs/volumes.md). A VM that has one can't save its
	// memory, as one with synced folders can't.
	Volumes []VolumeDevice
	// Guest is the SSH user as created; a container needs it for raw.idmap.
	Guest *GuestRecord
	// Unmapped is set where the host's ids reach the guest unchanged (see
	// IDsUnmapped); raw.idmap is then not written, as it would do nothing.
	Unmapped bool
	// SSH is where SSH is forwarded; containers get a proxy device for it.
	SSH SSHRecord
	// SSHHostIP is where the SSH forward listens.
	SSHHostIP string
	// Image is what the machine's image needs of its VM.
	Image ImageTraits
	// MaskNICs are the network cards of the profiles that the machine must not have (isolation): each is hidden by a
	// device of the same name with type none. Empty for a machine that is not isolated.
	MaskNICs []string
	// Forced: the isolation is what the daemon's configuration made of a spec that said less.
	Forced bool
}

// Built is the managed part of an instance's config and devices.
type Built struct {
	Config  map[string]string
	Devices map[string]map[string]string
	// Defaults are keys of Config that Merge sets only on an instance that has
	// no value of its own for them: a person's value, set on the instance
	// after it was made, is kept.
	Defaults map[string]bool
}

// InstanceType returns the Incus instance type of a spec.
func InstanceType(t provapi.MachineType) api.InstanceType {
	if t == provapi.MachineVM {
		return api.InstanceTypeVM
	}
	return api.InstanceTypeContainer
}

// Build maps a machine spec to the config and devices Incus needs.
func Build(in BuildInput) (Built, error) {
	spec := in.Spec
	isVM := spec.Type == provapi.MachineVM
	b := Built{Config: map[string]string{}, Devices: map[string]map[string]string{}}

	for k, v := range spec.IncusConfig {
		if ReservedKey(k) {
			return Built{}, fmt.Errorf("incus_config key %q is managed by the daemon and can't be set", k)
		}
		b.Config[k] = v
	}
	if keys := slices.Sorted(maps.Keys(spec.IncusConfig)); len(keys) > 0 {
		b.Config[KeyUserKeys] = Encode(keys)
	} else {
		b.Config[KeyUserKeys] = ""
	}

	b.Config[KeyManaged] = "true"
	b.Config[KeyEnv] = in.Env
	b.Config[KeyMachine] = string(spec.Name)
	b.Config[KeyType] = string(spec.Type)
	b.Config[KeyBox] = string(spec.Box)
	b.Config[KeySpecHash] = SpecHash(spec, in.Owner)
	b.Config[KeyOwner] = fmt.Sprintf("%d:%d", in.Owner.UID, in.Owner.GID)
	// The daemon, not Incus, decides what runs after a host restart.
	b.Config["boot.autostart"] = "false"
	if spec.CPUs > 0 {
		b.Config["limits.cpu"] = strconv.Itoa(spec.CPUs)
	}
	if spec.MemoryMiB > 0 {
		b.Config["limits.memory"] = strconv.Itoa(spec.MemoryMiB) + "MiB"
	}
	// Suspend saves a VM's memory with a stateful stop, which Incus allows
	// only for a VM that has no host-path disks, so a VM with synced folders
	// is suspended by freezing instead.
	stateful := Stateful(spec.Type, len(in.Folders)+len(in.Volumes) > 0)
	if stateful {
		b.Config["migration.stateful"] = "true"
	} else {
		b.Config["migration.stateful"] = ""
	}

	if in.RootPool != "" || spec.DiskGiB > 0 {
		if in.RootPool == "" {
			return Built{}, fmt.Errorf("a disk size needs a storage pool")
		}
		root := map[string]string{"type": "disk", "path": "/", "pool": in.RootPool}
		if spec.DiskGiB > 0 {
			root["size"] = strconv.Itoa(spec.DiskGiB) + "GiB"
		}
		if stateful {
			// The saved memory goes to a volume of this size; Incus refuses a
			// stateful stop when it is smaller than the memory limit.
			root["size.state"] = strconv.Itoa(StateSizeMiB(spec.MemoryMiB)) + "MiB"
		}
		b.Devices["root"] = root
		b.Config[KeyRootDev] = "true"
	} else {
		b.Config[KeyRootDev] = ""
	}

	if !isVM {
		for i, p := range in.Ports {
			b.Devices[fmt.Sprintf("%s%d", DevPort, i)] = ProxyDevice(p.HostIP, p.Host, p.Protocol, p.Guest)
		}
		if in.SSH.HostPort > 0 && in.SSH.GuestPort > 0 && in.SSHHostIP != "" {
			b.Devices[DevSSH] = ProxyDevice(in.SSHHostIP, in.SSH.HostPort, "tcp", in.SSH.GuestPort)
		}
	}
	// Recorded for VMs too, whose ports aren't devices: the daemon restores
	// its forwarders from this after a restart.
	b.Config[KeyPorts] = Encode(Records(in.Ports))

	var bridges []string
	rec := EgressRecord{Isolation: string(spec.EffectiveIsolation()), Forced: in.Forced, Via: string(ViaOf(spec)), ViaDefault: spec.ViaIsDefault(), PeerNetwork: string(spec.EffectivePeerNetwork())}
	if rec.Via == string(provapi.EgressProxy) {
		rec.ProxyPort = ProxyPortOf(spec)
	}
	for _, n := range in.NICs {
		d := map[string]string{"type": "nic", "network": n.Bridge, "hwaddr": n.MAC}
		if !isVM {
			d["name"] = n.IfName
		}
		if n.Isolated {
			// Static addresses are set by the agent; there is no DHCP on this network.
			d = IsolatedDevice(n, isVM)
			rec.Bridge, rec.Address = n.Bridge, n.IP.String()
		} else if n.IP.IsValid() && n.AutoConfig {
			// Reserved in Incus's DHCP as well as set by the agent, so a guest
			// that runs a DHCP client on the card gets the same address.
			d["ipv4.address"] = n.IP.String()
		}
		b.Devices[n.Device] = d
		if !slices.Contains(bridges, n.Bridge) {
			bridges = append(bridges, n.Bridge)
		}
	}
	b.Config[KeyBridges] = Encode(bridges)
	if spec.EffectiveIsolation() == provapi.IsolationNone {
		b.Config[KeyEgress], b.Config[KeyMasks] = "", ""
	} else {
		b.Config[KeyEgress] = Encode(rec)
		b.Config[KeyMasks] = Encode(in.MaskNICs)
		if len(in.MaskNICs) == 0 {
			b.Config[KeyMasks] = ""
		}
		for n, d := range Masks(in.MaskNICs) {
			b.Devices[n] = d
		}
	}

	for _, f := range in.Folders {
		d := map[string]string{"type": "disk", "source": f.Host, "path": f.Guest}
		if f.Mount != "" {
			// Windows can only use virtiofs; "auto" would fall back to 9p when
			// virtiofsd can't start, and the guest could not tell why.
			d["io.bus"] = "virtiofs"
		}
		if f.ReadOnly {
			d["readonly"] = "true"
		}
		b.Devices[f.Device] = d
	}
	for _, v := range in.Volumes {
		b.Devices[v.Device] = v.Config()
	}
	applyTraits(&b, spec, in.Image)
	b.Config["raw.idmap"], b.Config[KeyIDMap] = "", ""
	if !isVM && !in.Unmapped && len(in.Folders) > 0 && in.Guest != nil {
		m := IDMap(in.Owner.UID, in.Owner.GID, in.Guest.UID, in.Guest.GID)
		b.Config["raw.idmap"], b.Config[KeyIDMap] = m, m
	}
	return b, nil
}

// Stateful reports whether a machine can save its memory when suspended: a VM
// without host-path disks.
func Stateful(t provapi.MachineType, hasFolders bool) bool {
	return t == provapi.MachineVM && !hasFolders
}

// DefaultVMMemoryMiB is the memory Incus gives a VM that has no limit.
const DefaultVMMemoryMiB = 1024

// StateSizeMiB is the size of a VM's state volume: its memory, with room for
// device state.
func StateSizeMiB(memoryMiB int) int {
	if memoryMiB <= 0 {
		memoryMiB = DefaultVMMemoryMiB
	}
	return memoryMiB + 256
}

// ProxyDevice is the Incus proxy device that forwards a host port to a guest
// port on the guest's loopback, listening on the host itself (bind=host).
func ProxyDevice(ip string, hostPort int, proto string, guestPort int) map[string]string {
	return map[string]string{
		"type": "proxy", "bind": "host",
		"listen":  proto + ":" + ListenAddr(ip, hostPort),
		"connect": proto + ":" + ListenAddr("127.0.0.1", guestPort),
	}
}

// ReservedKey reports Incus config keys the daemon manages and specs may not
// set. The contract names raw.idmap and the two limits; the others would undo
// what the daemon relies on (boot.autostart, migration.stateful) or are
// Incus's own bookkeeping (volatile.*).
func ReservedKey(k string) bool { return provapi.ReservedIncusKey(k) }

// Merge applies built onto an instance's current config and devices and
// returns the result, leaving everything that isn't ours as it was. Empty
// values in built.Config delete the key.
func Merge(curCfg map[string]string, curDev map[string]map[string]string, b Built) (map[string]string, map[string]map[string]string) {
	cfg := maps.Clone(curCfg)
	if cfg == nil {
		cfg = map[string]string{}
	}
	// Keys the spec's incus_config set last time and no longer does.
	var oldKeys []string
	_ = json.Unmarshal([]byte(cfg[KeyUserKeys]), &oldKeys)
	for _, k := range oldKeys {
		delete(cfg, k)
	}
	for _, k := range []string{"limits.cpu", "limits.memory", "migration.stateful"} {
		delete(cfg, k)
	}
	// Our raw.idmap goes when we no longer need it; one we didn't write stays.
	foreignIDMap := cfg["raw.idmap"] != "" && cfg["raw.idmap"] != cfg[KeyIDMap]
	if !foreignIDMap {
		delete(cfg, "raw.idmap")
	}
	for k, v := range b.Config {
		if b.Defaults[k] {
			if _, has := cfg[k]; has {
				continue
			}
		}
		if v == "" {
			if k == "raw.idmap" && foreignIDMap {
				continue
			}
			delete(cfg, k)
		} else {
			cfg[k] = v
		}
	}

	// The devices that hid profile cards last time go, and come back with the new build if still wanted.
	var oldMasks []string
	_ = json.Unmarshal([]byte(curCfg[KeyMasks]), &oldMasks)
	dev := map[string]map[string]string{}
	for name, d := range curDev {
		if strings.HasPrefix(name, DevicePrefix) {
			continue
		}
		if d["type"] == "none" && slices.Contains(oldMasks, name) {
			continue
		}
		if name == "root" && curCfg[KeyRootDev] == "true" {
			continue
		}
		dev[name] = maps.Clone(d)
	}
	for name, d := range b.Devices {
		dev[name] = maps.Clone(d)
	}
	return cfg, dev
}

// SpecHash fingerprints the parts of a machine spec that `:reload` applies to
// the instance. Provisioners, autostart and the boot timeout are left out:
// changing them needs no reload, so they must not make the machine look
// outdated.
func SpecHash(spec provapi.MachineSpec, owner provapi.Owner) string {
	canon := struct {
		Box, BoxVersion, Type, Hostname string
		CPUs, MemoryMiB, DiskGiB        int
		SSH                             provapi.SSHSpec
		Networks                        []provapi.NetworkSpec
		Folders                         []provapi.SyncedFolder
		Config                          map[string]string
		Owner                           provapi.Owner
		Egress                          *provapi.EgressSpec `json:",omitempty"` // nil for a machine that is not isolated: the hash is what it was
	}{string(spec.Box), spec.BoxVersion, string(spec.Type), spec.Hostname, spec.CPUs, spec.MemoryMiB, spec.DiskGiB,
		spec.SSH, spec.Networks, spec.SyncedFolders, spec.IncusConfig, owner, EgressOf(spec)}
	data, _ := json.Marshal(canon) // map keys are sorted by encoding/json
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}
