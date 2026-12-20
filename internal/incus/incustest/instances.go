package incustest

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

// ListInstances implements incus.API.
func (f *Fake) ListInstances(ctx context.Context) ([]api.InstanceFull, error) {
	if err := f.begin("ListInstances", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]api.InstanceFull, 0, len(f.insts))
	for _, fi := range f.insts {
		out = append(out, f.fullLocked(fi))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ListInstancesLight implements incus.API: no live state, so no contact with a
// Windows guest's agent.
func (f *Fake) ListInstancesLight(ctx context.Context) ([]api.Instance, error) {
	if err := f.begin("ListInstancesLight", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]api.Instance, 0, len(f.insts))
	for _, fi := range f.insts {
		out = append(out, f.fullLocked(fi).Instance)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetInstanceLight implements incus.API.
func (f *Fake) GetInstanceLight(ctx context.Context, name string) (*api.Instance, string, error) {
	if err := f.begin("GetInstanceLight", name); err != nil {
		return nil, "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil {
		return nil, "", notFound("Instance", name)
	}
	in := f.fullLocked(fi).Instance
	return &in, strconv.Itoa(fi.etag), nil
}

// ListInstancesFullExcept implements incus.API.
func (f *Fake) ListInstancesFullExcept(ctx context.Context, names []string) ([]api.InstanceFull, error) {
	if err := f.begin("ListInstancesFullExcept", ""); err != nil {
		return nil, err
	}
	// through the request that is really sent, read as Incus reads it
	u, err := url.Parse(incus.ExceptQuery(names))
	if err != nil {
		return nil, err
	}
	keep, err := parseNameFilter(u.Query().Get("filter"))
	if err != nil {
		return nil, api.StatusErrorf(http.StatusBadRequest, "Invalid filter: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []api.InstanceFull
	for n, fi := range f.insts {
		if keep(n) {
			out = append(out, f.fullLocked(fi))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetInstance implements incus.API.
func (f *Fake) GetInstance(ctx context.Context, name string) (*api.InstanceFull, string, error) {
	if err := f.begin("GetInstance", name); err != nil {
		return nil, "", err
	}
	f.mu.Lock()
	fi := f.insts[name]
	if fi == nil {
		f.mu.Unlock()
		return nil, "", notFound("Instance", name)
	}
	full := f.fullLocked(fi)
	etag := strconv.Itoa(fi.etag)
	gate := f.holdGet[name]
	delete(f.holdGet, name)
	f.mu.Unlock()
	if gate != nil {
		<-gate // the answer is already decided; it just arrives late
	}
	return &full, etag, nil
}

// HoldNextGet makes the next GetInstance of name read the instance as it is
// now but not return until release is called, so a test can have a slow,
// out-of-date answer arrive after newer ones.
func (f *Fake) HoldNextGet(name string) (release func()) {
	gate := make(chan struct{})
	f.mu.Lock()
	if f.holdGet == nil {
		f.holdGet = map[string]chan struct{}{}
	}
	f.holdGet[name] = gate
	f.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(gate) }) }
}

func (f *Fake) validateDevicesLocked(dev map[string]map[string]string) error {
	for name, d := range dev {
		switch d["type"] {
		case "nic":
			if n := d["network"]; n != "" && f.nets[n] == nil {
				return incus.Errorf(http.StatusBadRequest, "Device %q: network %q not found", name, n)
			}
			// host_name names the host's end of the card (the veth, the tap): Linux takes up to 15 characters, none of them a slash,
			// a space or a colon, and not "." or "..".
			if h, ok := d["host_name"]; ok && !validHostIfName(h) {
				return incus.Errorf(http.StatusBadRequest, "Device %q: Invalid value for device option \"host_name\": %q is not a valid interface name", name, h)
			}
			// security.port_isolation isolates the card's port from the other isolated ports of its bridge: a boolean, and a key that only a server with the
			// extension knows (an older one says it is not a device option).
			if v, ok := d["security.port_isolation"]; ok {
				if f.noExts[incus.ExtPortIsolation] {
					return incus.Errorf(http.StatusBadRequest, "Device %q: Invalid device option \"security.port_isolation\"", name)
				}
				if v != "true" && v != "false" {
					return incus.Errorf(http.StatusBadRequest, "Device %q: Invalid value for device option \"security.port_isolation\": Invalid boolean %q", name, v)
				}
			}
		case "proxy":
			if d["listen"] == "" || d["connect"] == "" {
				return incus.Errorf(http.StatusBadRequest, "Device %q: listen and connect are required", name)
			}
		case "usb":
			if err := validateUSB(name, d); err != nil {
				return err
			}
		case "disk":
			if err := f.checkVolumeDeviceLocked(name, d); err != nil {
				return err
			}
			// The agent drive of a VM is a CD-ROM with no path in the guest.
			if d["path"] == "" && d["source"] != "agent:config" {
				return incus.Errorf(http.StatusBadRequest, "Device %q: path is required", name)
			}
		}
	}
	return nil
}

// checkStatefulLocked applies the rule Incus enforces when an instance with
// migration.stateful is created or changed: it can't have host-path disks.
func checkStatefulLocked(typ string, cfg map[string]string, dev map[string]map[string]string) error {
	if cfg["migration.stateful"] != "true" {
		return nil
	}
	for name, d := range dev {
		if d["type"] == "disk" && strings.HasPrefix(d["source"], "/") {
			return incus.Errorf(http.StatusBadRequest, "Failed creating instance record: Device %q: Stateful migration unsupported with host path disk devices (migration.stateful is set)", name)
		}
	}
	return nil
}

// stateSize is the size of the state volume a stateful stop saves memory to,
// in MiB. ASSUMPTION: without size.state Incus's default is small (100MiB), so
// a stateful stop of a VM with more memory than that fails.
func stateSizeMiB(cfg map[string]string, dev map[string]map[string]string) int {
	if v := parseMiB(dev["root"]["size.state"]); v > 0 {
		return v
	}
	return 100
}

func parseMiB(s string) int {
	var n int
	var unit string
	if _, err := fmt.Sscanf(s, "%d%s", &n, &unit); err != nil {
		return 0
	}
	switch unit {
	case "MiB", "MB":
		return n
	case "GiB", "GB":
		return n * 1024
	}
	return 0
}

// CreateInstance implements incus.API.
func (f *Fake) CreateInstance(ctx context.Context, req api.InstancesPost, img incus.ImageRef, progress func(string, int)) error {
	if err := f.begin("CreateInstance", req.Name); err != nil {
		return err
	}
	if !machine.ValidInstanceName(req.Name) {
		return incus.Errorf(http.StatusBadRequest, "Invalid instance name %q", req.Name)
	}
	f.mu.Lock()
	if f.insts[req.Name] != nil {
		f.mu.Unlock()
		return incus.Errorf(http.StatusConflict, "Instance %q already exists", req.Name)
	}
	if err := f.validateDevicesLocked(req.Devices); err != nil {
		f.mu.Unlock()
		return err
	}
	if err := checkStatefulLocked(string(req.Type), req.Config, req.Devices); err != nil {
		f.mu.Unlock()
		return err
	}
	src, err := f.usedImageLocked(img)
	if err != nil {
		f.mu.Unlock()
		return err
	}
	baseImage := src.Fingerprint
	props := cloneMap(src.Properties)
	f.mu.Unlock()
	if progress != nil && img.Server != "" {
		progress("Downloading image", 50)
	}
	if werr := f.wait(ctx); werr != nil {
		f.mu.Lock()
		if f.partialOnCancel && f.insts[req.Name] == nil {
			// Incus had made the instance when the cancel arrived, and says
			// only that the operation was cancelled.
			f.insertLocked(req, baseImage, props)
		}
		f.mu.Unlock()
		return werr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.insts[req.Name] != nil {
		return incus.Errorf(http.StatusConflict, "Instance %q already exists", req.Name)
	}
	f.insertLocked(req, baseImage, props)
	if fl := f.files[imageFilesKey(baseImage)]; fl != nil {
		f.files[req.Name] = cloneFiles(fl)
	}
	return nil
}

// SetPartialCreateOnCancel makes a cancelled CreateInstance leave the new
// instance behind, as Incus can when the cancel arrives late.
func (f *Fake) SetPartialCreateOnCancel(v bool) { f.mu.Lock(); f.partialOnCancel = v; f.mu.Unlock() }

func (f *Fake) insertLocked(req api.InstancesPost, baseImage string, props map[string]string) {
	typ := string(req.Type)
	if typ == "" {
		typ = string(api.InstanceTypeContainer)
	}
	cfg := cloneMap(req.Config)
	// Like Incus: the full fingerprint of the image the instance was made from.
	cfg["volatile.base_image"] = baseImage
	// Like Incus: an id of the instance that stays through stops, starts and restores, and is another
	// for an instance made anew under the same name.
	id := uuid.NewString()
	cfg["volatile.uuid"] = id
	cfg["volatile.uuid.generation"] = id
	// Like Incus: the image's properties are copied into the instance's
	// configuration as image.*, and what Incus decides by them (the system of
	// the image, its requirements) is read from there.
	for k, v := range props {
		cfg["image."+k] = v
	}
	dev := cloneDevices(req.Devices)
	// Like Incus: no profiles named means the default one; an empty list means none (no root disk, no card: what a machine
	// that is to have no network at all, and brings its own disk, is made with).
	profiles := []string{"default"}
	if req.Profiles != nil {
		profiles = append([]string{}, req.Profiles...)
	}
	f.etag++
	f.insts[req.Name] = &finst{etag: f.etag, inst: api.Instance{
		Name: req.Name, Type: typ, Status: "Stopped", StatusCode: api.Stopped, CreatedAt: time.Now().UTC(),
		InstancePut: api.InstancePut{Config: cfg, Devices: dev, Profiles: profiles, Architecture: "x86_64"},
	}}
	f.emitLocked(req.Name, "instance-created")
}

func cloneMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// UpdateInstance implements incus.API.
func (f *Fake) UpdateInstance(ctx context.Context, name string, put api.InstancePut, etag string) error {
	if err := f.begin("UpdateInstance", name); err != nil {
		return err
	}
	if err := f.wait(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil {
		return notFound("Instance", name)
	}
	if etag != "" && etag != strconv.Itoa(fi.etag) {
		return incus.Errorf(http.StatusPreconditionFailed, "ETag doesn't match: %s vs %d", etag, fi.etag)
	}
	if err := f.validateDevicesLocked(put.Devices); err != nil {
		return err
	}
	if err := checkStatefulLocked(fi.inst.Type, put.Config, put.Devices); err != nil {
		return err
	}
	if old, nw := fi.inst.Devices["root"]["pool"], put.Devices["root"]["pool"]; old != "" && nw != "" && old != nw {
		return incus.Errorf(http.StatusBadRequest, "Failed to update instance: the root disk device's storage pool can't be changed (%s to %s)", old, nw)
	}
	if fi.inst.StatusCode == api.Running {
		// ASSUMPTION: Incus lets a running instance take any config change (some
		// apply only at the next start); a hot-added proxy conflicts as at start.
		if err := f.checkProxiesLocked(name, put.Devices); err != nil {
			return err
		}
		if err := f.checkVolumeStartLocked(fi.inst.Type, put.Devices); err != nil {
			return err
		}
	}
	fi.inst.Config, fi.inst.Devices = cloneMap(put.Config), cloneDevices(put.Devices)
	f.etag++
	fi.etag = f.etag
	f.emitLocked(name, "instance-updated")
	return nil
}

// checkImageRequirementsLocked is what Incus checks at the start of a VM about
// what its image requires (driver_qemu.go): an agent:config disk for an image
// that needs the agent drive, and secure boot off for one that can't use it.
func (f *Fake) checkImageRequirementsLocked(fi *finst) error {
	if fi.inst.Type != "virtual-machine" {
		return nil
	}
	cfg := fi.inst.Config
	secure := cfg["security.secureboot"]
	if strings.EqualFold(cfg["image.requirements.secureboot"], "false") && (secure == "" || strings.EqualFold(secure, "true")) {
		return incus.Errorf(http.StatusInternalServerError, "The image used by this instance is incompatible with secureboot. Please set security.secureboot=false on the instance")
	}
	if strings.EqualFold(cfg["image.requirements.cdrom_agent"], "true") {
		for _, d := range fi.inst.Devices {
			if d["type"] == "disk" && d["source"] == "agent:config" {
				return nil
			}
		}
		return incus.Errorf(http.StatusInternalServerError, "This virtual machine image requires an agent:config disk be added")
	}
	return nil
}

func (f *Fake) checkProxiesLocked(self string, dev map[string]map[string]string) error {
	for dn, d := range dev {
		if d["type"] != "proxy" {
			continue
		}
		l := d["listen"]
		if f.hostBusy[l] {
			return incus.Errorf(http.StatusInternalServerError, "Error occurred when starting proxy device %q: Failed to listen on %s: address already in use", dn, l)
		}
		for other, o := range f.insts {
			if other == self || o.inst.StatusCode != api.Running {
				continue
			}
			for _, od := range o.inst.Devices {
				if od["type"] == "proxy" && od["listen"] == l {
					return incus.Errorf(http.StatusInternalServerError, "Error occurred when starting proxy device %q: Failed to listen on %s: address already in use", dn, l)
				}
			}
		}
	}
	return nil
}

// DeleteInstance implements incus.API.
func (f *Fake) DeleteInstance(ctx context.Context, name string) error {
	if err := f.begin("DeleteInstance", name); err != nil {
		return err
	}
	if err := f.wait(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil {
		return notFound("Instance", name)
	}
	if err := fi.busyErr(); err != nil {
		return err
	}
	if fi.inst.StatusCode != api.Stopped {
		return incus.Errorf(http.StatusBadRequest, "The instance is currently running, stop it first or pass --force")
	}
	delete(f.insts, name)
	delete(f.files, name)
	for k := range f.files {
		if strings.HasPrefix(k, "__snapfiles__"+name+"/") {
			delete(f.files, k)
		}
	}
	f.emitLocked(name, "instance-deleted")
	return nil
}

// SetState implements incus.API.
func (f *Fake) SetState(ctx context.Context, name string, put api.InstanceStatePut) error {
	if err := f.begin("SetState "+put.Action, name); err != nil {
		return err
	}
	f.mu.Lock()
	fi := f.insts[name]
	if fi == nil {
		f.mu.Unlock()
		return notFound("Instance", name)
	}
	if err := fi.busyErr(); err != nil {
		f.mu.Unlock()
		return err
	}
	var during, final api.StatusCode
	var action string
	switch put.Action {
	case "start":
		if fi.inst.StatusCode == api.Running {
			f.mu.Unlock()
			return incus.Errorf(http.StatusBadRequest, "The instance is already running")
		}
		if fi.inst.StatusCode == api.Frozen {
			f.mu.Unlock()
			return incus.Errorf(http.StatusBadRequest, "The instance is frozen")
		}
		if err := f.checkProxiesLocked(name, fi.inst.Devices); err != nil {
			f.mu.Unlock()
			return err
		}
		if err := f.checkImageRequirementsLocked(fi); err != nil {
			f.mu.Unlock()
			return err
		}
		if err := f.checkVolumeStartLocked(fi.inst.Type, fi.inst.Devices); err != nil {
			f.mu.Unlock()
			return err
		}
		if err := f.checkVolumeIdmapLocked(name, fi); err != nil {
			f.mu.Unlock()
			return err
		}
		if err := f.checkUSBStartLocked(fi.inst.Devices); err != nil {
			f.mu.Unlock()
			return err
		}
		if err := f.checkNICStartLocked(name, fi.inst.Devices); err != nil {
			f.mu.Unlock()
			return err
		}
		during, final, action = api.Starting, api.Running, "instance-started"
	case "stop":
		switch fi.inst.StatusCode {
		case api.Stopped:
			f.mu.Unlock()
			return incus.Errorf(http.StatusBadRequest, "The instance is already stopped")
		case api.Frozen:
			if !put.Force {
				f.mu.Unlock()
				return incus.Errorf(http.StatusBadRequest, "The instance is frozen; unfreeze it or force the stop")
			}
		}
		if put.Stateful && fi.inst.Config["migration.stateful"] != "true" {
			f.mu.Unlock()
			return incus.Errorf(http.StatusBadRequest, "Stateful stop requires migration.stateful to be set to true")
		}
		if put.Stateful {
			mem := machine.DefaultVMMemoryMiB
			if v := parseMiB(fi.inst.Config["limits.memory"]); v > 0 {
				mem = v
			}
			if have := stateSizeMiB(fi.inst.Config, fi.inst.Devices); have < mem {
				f.mu.Unlock()
				return incus.Errorf(http.StatusBadRequest, "Stateful stop needs the root disk's size.state (%dMiB) to be at least limits.memory (%dMiB)", have, mem)
			}
		}
		if f.ignoreClean[name] && !put.Force {
			f.mu.Unlock()
			t := time.Duration(put.Timeout) * time.Second
			if put.Timeout <= 0 {
				t = 20 * time.Millisecond
			}
			select {
			case <-time.After(min(t, 50*time.Millisecond)):
			case <-ctx.Done():
				return ctx.Err()
			}
			return incus.Errorf(http.StatusInternalServerError, "Failed shutting down instance, timed out waiting for instance to stop")
		}
		during, final, action = api.Stopping, api.Stopped, "instance-stopped"
	case "freeze":
		if fi.inst.StatusCode != api.Running {
			f.mu.Unlock()
			return incus.Errorf(http.StatusBadRequest, "The instance isn't running")
		}
		during, final, action = api.Freezing, api.Frozen, "instance-paused"
	case "unfreeze":
		if fi.inst.StatusCode != api.Frozen {
			f.mu.Unlock()
			return incus.Errorf(http.StatusBadRequest, "The instance isn't frozen")
		}
		during, final, action = api.Thawed, api.Running, "instance-resumed"
	default:
		f.mu.Unlock()
		return incus.Errorf(http.StatusBadRequest, "Unknown action %q", put.Action)
	}
	f.setStatusLocked(fi, during)
	f.mu.Unlock()

	complete := func() error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.insts[name] != fi {
			return notFound("Instance", name)
		}
		f.setStatusLocked(fi, final)
		switch put.Action {
		case "start":
			fi.started, fi.saved = time.Now(), false
			fi.boots++
			f.bootLocked(name)
			if fi.inst.Type == string(api.InstanceTypeVM) && f.fbRun >= 0 && !fi.firstBooted && !put.Stateful {
				// The image's first boot ends by rebooting the guest.
				fi.firstBooted, fi.firstBoot = true, true
				run, stop, gen := f.fbRun, f.fbStop, fi.boots
				go func() {
					time.Sleep(run)
					f.mu.Lock()
					defer f.mu.Unlock()
					if f.insts[name] == fi && fi.boots == gen && fi.inst.StatusCode == api.Running {
						f.rebootLocked(fi, stop)
					}
				}()
			}
		case "stop":
			fi.firstBoot = false
			fi.saved = put.Stateful
		}
		f.emitLocked(name, action)
		return nil
	}
	if err := f.wait(ctx); err != nil {
		if incus.Detaches(ctx) {
			// The caller went away to be continued after a restart; Incus
			// finishes what it was asked.
			f.mu.Lock()
			d := f.latency
			f.mu.Unlock()
			go func() { time.Sleep(d); _ = complete() }()
			return err
		}
		// A cancelled operation leaves the instance as it was.
		f.mu.Lock()
		if fi2 := f.insts[name]; fi2 == fi {
			f.setStatusLocked(fi, map[string]api.StatusCode{"start": api.Stopped, "stop": api.Running, "freeze": api.Running, "unfreeze": api.Frozen}[put.Action])
		}
		f.mu.Unlock()
		return err
	}
	return complete()
}

// --- Snapshots ---------------------------------------------------------------------------------

// ListSnapshots implements incus.API.
func (f *Fake) ListSnapshots(ctx context.Context, name string) ([]api.InstanceSnapshot, error) {
	if err := f.begin("ListSnapshots", name); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil {
		return nil, notFound("Instance", name)
	}
	return append([]api.InstanceSnapshot(nil), fi.snaps...), nil
}

// CreateSnapshot implements incus.API.
func (f *Fake) CreateSnapshot(ctx context.Context, name string, post api.InstanceSnapshotsPost) error {
	if err := f.begin("CreateSnapshot", name); err != nil {
		return err
	}
	f.mu.Lock()
	d, late := f.latency, f.snapLate
	f.mu.Unlock()
	if err := f.wait(ctx); err != nil {
		if late {
			// Incus doesn't stop a copy it has begun: the snapshot appears
			// when it is done, though the caller has long gone.
			go func() {
				time.Sleep(d)
				if f.makeSnapshot(name, post) == nil {
					f.mu.Lock()
					f.calls = append(f.calls, "LateSnapshot "+name)
					f.mu.Unlock()
				}
			}()
		}
		return err
	}
	return f.makeSnapshot(name, post)
}

// SetSnapshotsOutliveCancel makes a cancelled CreateSnapshot still produce its
// snapshot, when the latency has passed.
func (f *Fake) SetSnapshotsOutliveCancel(v bool) { f.mu.Lock(); f.snapLate = v; f.mu.Unlock() }

func (f *Fake) makeSnapshot(name string, post api.InstanceSnapshotsPost) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil {
		return notFound("Instance", name)
	}
	if err := fi.busyErr(); err != nil {
		return err
	}
	if strings.ContainsAny(post.Name, "/ ") || post.Name == "" {
		return incus.Errorf(http.StatusBadRequest, "Invalid snapshot name %q", post.Name)
	}
	for _, s := range fi.snaps {
		if s.Name == post.Name {
			return incus.Errorf(http.StatusConflict, "Snapshot %q already exists", post.Name)
		}
	}
	if post.Stateful && (fi.inst.StatusCode != api.Running || fi.inst.Config["migration.stateful"] != "true") {
		return incus.Errorf(http.StatusBadRequest, "Stateful snapshots need a running instance with migration.stateful")
	}
	fi.snaps = append(fi.snaps, api.InstanceSnapshot{
		Name: post.Name, CreatedAt: time.Now().UTC(), Stateful: post.Stateful,
		Config: cloneMap(fi.inst.Config), Devices: cloneDevices(fi.inst.Devices),
	})
	if fl := f.files[name]; fl != nil {
		f.files[snapFilesKey(name, post.Name)] = cloneFiles(fl)
	}
	f.emitLocked(name, "instance-snapshot-created")
	return nil
}

// DeleteSnapshot implements incus.API.
func (f *Fake) DeleteSnapshot(ctx context.Context, name, snap string) error {
	if err := f.begin("DeleteSnapshot", name); err != nil {
		return err
	}
	if err := f.wait(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil {
		return notFound("Instance", name)
	}
	if err := fi.busyErr(); err != nil {
		return err
	}
	for i, s := range fi.snaps {
		if s.Name == snap {
			fi.snaps = append(fi.snaps[:i], fi.snaps[i+1:]...)
			delete(f.files, snapFilesKey(name, snap))
			f.emitLocked(name, "instance-snapshot-deleted")
			return nil
		}
	}
	return notFound("Snapshot", snap)
}

// RenameSnapshot implements incus.API. Like Incus it works whatever the
// instance is doing, and refuses a name that is taken.
func (f *Fake) RenameSnapshot(ctx context.Context, name, snap, newName string) error {
	if err := f.begin("RenameSnapshot", name); err != nil {
		return err
	}
	if err := f.wait(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil {
		return notFound("Instance", name)
	}
	if err := fi.busyErr(); err != nil {
		return err
	}
	if strings.ContainsAny(newName, "/ ") || newName == "" {
		return incus.Errorf(http.StatusBadRequest, "Invalid snapshot name %q", newName)
	}
	idx := -1
	for i, s := range fi.snaps {
		if s.Name == newName {
			return incus.Errorf(http.StatusConflict, "Name '%s/%s' already in use", name, newName)
		}
		if s.Name == snap {
			idx = i
		}
	}
	if idx < 0 {
		return notFound("Snapshot", snap)
	}
	fi.snaps[idx].Name = newName
	f.emitLocked(name, "instance-snapshot-renamed")
	return nil
}

// RestoreSnapshot implements incus.API.
func (f *Fake) RestoreSnapshot(ctx context.Context, name, snap string, stateful bool) error {
	if err := f.begin("RestoreSnapshot", name); err != nil {
		return err
	}
	if err := f.wait(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil {
		return notFound("Instance", name)
	}
	if err := fi.busyErr(); err != nil {
		return err
	}
	for _, s := range fi.snaps {
		if s.Name != snap {
			continue
		}
		// Restoring brings back config and devices as they were, and leaves a
		// running instance stopped unless the snapshot holds memory.
		// Like Incus: the instance stays the same one (volatile.uuid is not rolled back) and its generation id changes,
		// which is how a guest is told that it was restored.
		id := fi.inst.Config["volatile.uuid"]
		fi.inst.Config, fi.inst.Devices = cloneMap(s.Config), cloneDevices(s.Devices)
		if id != "" {
			fi.inst.Config["volatile.uuid"] = id
			fi.inst.Config["volatile.uuid.generation"] = uuid.NewString()
		}
		if (fi.inst.StatusCode == api.Running || fi.inst.StatusCode == api.Frozen) && !s.Stateful {
			f.setStatusLocked(fi, api.Stopped)
		}
		f.etag++
		fi.etag = f.etag
		f.emitLocked(name, "instance-restored")
		return nil
	}
	return notFound("Snapshot", snap)
}

var _ = fmt.Sprint

// validHostIfName is what the kernel takes as the name of an interface: 1 to 15 bytes, no "/", no white space, no ":", not "." or "..".
func validHostIfName(n string) bool {
	if n == "" || len(n) > 15 || n == "." || n == ".." {
		return false
	}
	return !strings.ContainsAny(n, "/: \t\n")
}

// checkNICStartLocked is the check that Incus makes when it creates the host's end of a card: an interface of that name must not exist,
// and one made for another running instance does (Incus: "Failed to create the host interface ... file exists").
func (f *Fake) checkNICStartLocked(self string, dev map[string]map[string]string) error {
	for dn, d := range dev {
		h := d["host_name"]
		if d["type"] != "nic" || h == "" {
			continue
		}
		for other, oi := range f.insts {
			if other == self || oi.inst.StatusCode != api.Running {
				continue
			}
			for _, od := range oi.inst.Devices {
				if od["type"] == "nic" && od["host_name"] == h {
					return incus.Errorf(http.StatusBadRequest, "Failed to start device %q: Failed to create the host interface %q: file exists (instance %q has it)", dn, h, other)
				}
			}
		}
	}
	return nil
}
