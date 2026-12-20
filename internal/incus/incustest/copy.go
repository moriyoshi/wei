package incustest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
)

// What a machine is made a box from: a copy of it (CopyInstance), which is then started, sealed and published (.agents/docs/design/box-from-environment.md).
// The fake models what the engine depends on:
//
//   - a copy is made as Incus makes one (instances_post.go, createFromCopy, found by reading the server's code): the source's local config and
//     local devices are merged into the request, and what the request has wins key by key, so a key or a device the request does not name is
//     kept; keys that begin with `volatile.` are not copied (the copy gets its own); the snapshots are not copied;
//   - the guest's files (files.go: what WriteFile put, and what a test gave with SetGuestFiles) travel with a snapshot, a copy, an image
//     published from an instance and the instance made from that image, as the disks do;
//   - a machine that starts with an empty /etc/machine-id has a new one made, as systemd does;
//   - `seal` (the agent's command) runs the real guest.Seal over the files of the instance (seal_unix.go).

// guestFilesKey is where the files of a snapshot or of an image are kept in Fake.files, next to the instances'.
func snapFilesKey(instance, snapshot string) string {
	return "__snapfiles__" + instance + "/" + snapshot
}
func imageFilesKey(fp string) string { return "__imagefiles__" + fp }

func cloneFiles(m map[string][]byte) map[string][]byte {
	if m == nil {
		return nil
	}
	out := make(map[string][]byte, len(m))
	for k, v := range m {
		out[k] = append([]byte(nil), v...)
	}
	return out
}

// SetGuestFiles puts files (path to content) in an instance's file system, as a guest that was set up would have them.
func (f *Fake) SetGuestFiles(instance string, files map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.files[instance] == nil {
		f.files[instance] = map[string][]byte{}
	}
	for p, c := range files {
		f.files[instance][p] = []byte(c)
	}
}

// GuestFiles is what an instance's file system holds, path to content (a copy).
func (f *Fake) GuestFiles(instance string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for p, c := range f.files[instance] {
		out[p] = string(c)
	}
	return out
}

// CopyInstance implements incus.API.
func (f *Fake) CopyInstance(ctx context.Context, name, source string, put api.InstancePut) error {
	if err := f.begin("CopyInstance", name); err != nil {
		return err
	}
	if !machine.ValidInstanceName(name) {
		return incus.Errorf(http.StatusBadRequest, "Invalid instance name %q", name)
	}
	parent, snap, _ := strings.Cut(source, "/")
	f.mu.Lock()
	if f.insts[name] != nil {
		f.mu.Unlock()
		return incus.Errorf(http.StatusConflict, "Instance %q already exists", name)
	}
	src := f.insts[parent]
	if src == nil {
		f.mu.Unlock()
		return notFound("Instance", parent)
	}
	srcCfg, srcDev, files := src.inst.Config, src.inst.Devices, f.files[parent]
	if snap != "" {
		var found *api.InstanceSnapshot
		for i := range src.snaps {
			if src.snaps[i].Name == snap {
				found = &src.snaps[i]
			}
		}
		if found == nil {
			f.mu.Unlock()
			return notFound("Snapshot", snap)
		}
		srcCfg, srcDev, files = found.Config, found.Devices, f.files[snapFilesKey(parent, snap)]
	} else if src.inst.StatusCode != api.Stopped {
		// ASSUMPTION: Incus copies a running container (it takes a snapshot of its own) but not a running virtual machine; the engine never
		// copies a running instance, only a snapshot or a stopped one, so the fake says no to the case that is not known.
		f.mu.Unlock()
		return incus.Errorf(http.StatusBadRequest, "Cannot copy a running instance; use a snapshot of it or stop it")
	}
	cfg := map[string]string{}
	for k, v := range srcCfg {
		if strings.HasPrefix(k, "volatile.") && k != "volatile.base_image" {
			continue
		}
		cfg[k] = v
	}
	for k, v := range put.Config {
		cfg[k] = v
	}
	dev := cloneDevices(srcDev)
	for k, v := range put.Devices {
		dev[k] = cloneMap(v)
	}
	if err := f.validateDevicesLocked(dev); err != nil {
		f.mu.Unlock()
		return err
	}
	profiles := append([]string{}, src.inst.Profiles...)
	if put.Profiles != nil {
		profiles = append([]string{}, put.Profiles...)
	}
	typ, booted := src.inst.Type, src.firstBooted
	copied := cloneFiles(files)
	f.mu.Unlock()
	if err := f.wait(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.insts[name] != nil {
		return incus.Errorf(http.StatusConflict, "Instance %q already exists", name)
	}
	id := uuid.NewString()
	cfg["volatile.uuid"], cfg["volatile.uuid.generation"] = id, id
	f.etag++
	f.insts[name] = &finst{etag: f.etag, firstBooted: booted, inst: api.Instance{
		Name: name, Type: typ, Status: "Stopped", StatusCode: api.Stopped, CreatedAt: time.Now().UTC(),
		InstancePut: api.InstancePut{Config: cfg, Devices: dev, Profiles: profiles, Architecture: "x86_64"},
	}}
	if copied != nil {
		f.files[name] = copied
	}
	f.emitLocked(name, "instance-created")
	return nil
}

// bootLocked is what a start does to the guest's files: an empty /etc/machine-id gets a new id (as systemd's first boot does). The fake does
// not make the SSH host keys or cloud-init's data: what makes those at a boot is the image's, and the fake has no image to ask.
func (f *Fake) bootLocked(name string) {
	fl := f.files[name]
	if fl == nil {
		return
	}
	if b, ok := fl["/etc/machine-id"]; ok && strings.TrimSpace(string(b)) == "" {
		raw := make([]byte, 16)
		_, _ = rand.Read(raw)
		fl["/etc/machine-id"] = []byte(hex.EncodeToString(raw) + "\n")
	}
}

// sortedPaths lists a file map's paths in order.
func sortedPaths(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for p := range m {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// ImageFiles is what the guest's file system holds in an image that was published from an instance: path to content (a copy), nil for an image
// that was not.
func (f *Fake) ImageFiles(fp string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl, ok := f.files[imageFilesKey(fp)]
	if !ok {
		return nil
	}
	out := map[string]string{}
	for p, c := range fl {
		out[p] = string(c)
	}
	return out
}
