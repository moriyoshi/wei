package system

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/lxc/incus-os/incus-osd/api"
	"golang.org/x/sys/unix"
)

// skipBlock lists virtual block devices that aren't drives.
var skipBlock = []string{"loop", "ram", "zram", "nbd", "dm-", "md", "sr", "fd"}

// Storage reports root-filesystem usage and the block devices the kernel
// lists. Storage pools are Incus's own and are not repeated here: this isn't
// IncusOS's disk manager and offers none of its actions.
func (h *Host) Storage() api.SystemStorage {
	ret := api.SystemStorage{State: api.SystemStorageState{Drives: []api.SystemStorageDrive{}}}

	var st unix.Statfs_t
	if err := unix.Statfs(h.path("/"), &st); err == nil {
		ret.State.RootPartition = api.SystemStorageRootPartition{
			SizeInBytes:      int(st.Blocks) * int(st.Bsize),
			AvailableInBytes: int(st.Bavail) * int(st.Bsize),
		}
	} else {
		h.log.Warn("statfs of the root filesystem failed", "error", err)
	}

	entries, err := os.ReadDir(h.path("sys/block"))
	if err != nil {
		return ret
	}
	for _, e := range entries {
		name := e.Name()
		skip := false
		for _, p := range skipBlock {
			if strings.HasPrefix(name, p) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		read := func(parts ...string) string {
			b, _ := os.ReadFile(filepath.Join(append([]string{h.path("sys/block"), name}, parts...)...))
			return strings.TrimSpace(string(b))
		}
		sectors, _ := strconv.ParseInt(read("size"), 10, 64)
		d := api.SystemStorageDrive{
			ID:              name,
			ModelName:       read("device", "model"),
			SerialNumber:    read("device", "serial"),
			CapacityInBytes: int(sectors) * 512, // sysfs counts 512-byte sectors regardless of the device
			Removable:       read("removable") == "1",
		}
		if rot := read("queue", "rotational"); rot != "" {
			d.Queue = &api.SystemStorageDriveQueue{Rotational: rot == "1"}
		}
		ret.State.Drives = append(ret.State.Drives, d)
	}
	sort.Slice(ret.State.Drives, func(i, j int) bool { return ret.State.Drives[i].ID < ret.State.Drives[j].ID })
	return ret
}
