package guest

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Shared folders of a Windows machine. Incus attaches each folder to the VM as a
// virtiofs device but its agent mounts nothing there, so ours does: for each
// share it runs virtiofs.exe of the virtio-win drivers (which needs WinFsp) and
// keeps it running. The parts that need no Windows are here, so that a test on
// any system covers them.

// maxShares is more than a machine will ever have.
const maxShares = 64

// validateShares checks the host's list and puts every mount point in its one
// form. The host is not a guest (it is the one that decides), but a wrong list
// should fail loudly here and not as a strange mount error.
func validateShares(cfg *api.ShareConfig) error {
	if len(cfg.Shares) > maxShares {
		return fmt.Errorf("shares: at most %d", maxShares)
	}
	tags := map[string]bool{}
	points := map[string]bool{}
	for i := range cfg.Shares {
		s := &cfg.Shares[i]
		if !api.ValidMountTag(s.Tag) {
			return fmt.Errorf("shares[%d].tag: %q is not the tag of a device of Incus", i, s.Tag)
		}
		mp, err := api.NormalizeWindowsMountPoint(s.MountPoint)
		if err != nil {
			return fmt.Errorf("shares[%d].mount_point: %v", i, err)
		}
		if s.UID < 0 || s.GID < 0 || s.UID > 1<<31-1 || s.GID > 1<<31-1 {
			return fmt.Errorf("shares[%d]: uid and gid must be from 0 to 2147483647", i)
		}
		key := strings.ToLower(mp)
		if tags[s.Tag] {
			return fmt.Errorf("shares[%d].tag: %q is listed twice", i, s.Tag)
		}
		if points[key] {
			return fmt.Errorf("shares[%d].mount_point: %q is used twice", i, mp)
		}
		tags[s.Tag], points[key] = true, true
		s.MountPoint = mp
	}
	return nil
}

// virtiofsArgs is the command line of virtiofs.exe for a share: the tag of the
// device, the mount point, and the ids the files are shown with.
// UNPROVEN: the options are those of the virtio-win documentation as they were
// given to us; the first run on a real VM shows whether this is how it is called.
func virtiofsArgs(s api.Share) []string {
	return []string{"-t", s.Tag, "-m", s.MountPoint, "-o", strconv.Itoa(s.UID) + ":" + strconv.Itoa(s.GID)}
}

// virtiofsServiceName is the service the virtio-win installer registers for the
// folder driver; its binary path is where virtiofs.exe is.
const virtiofsServiceName = "VirtioFsSvc"

// virtiofsDefaultPath is where the virtio-win installer puts virtiofs.exe.
const virtiofsDefaultPath = `C:\Program Files\Virtio-Win\VioFS\virtiofs.exe`

// parseServiceBinary takes the program out of a service's command line
// (BinaryPathName). It accepts only an absolute path on a drive to a file
// named virtiofs.exe; anything else is refused, whatever the registry says.
func parseServiceBinary(cmdline string) (string, bool) {
	cmdline = strings.TrimSpace(cmdline)
	var p string
	if strings.HasPrefix(cmdline, `"`) {
		end := strings.Index(cmdline[1:], `"`)
		if end < 0 {
			return "", false
		}
		p = cmdline[1 : 1+end]
	} else if i := indexExe(cmdline); i >= 0 {
		p = cmdline[:i+4]
	} else {
		return "", false
	}
	if len(p) < 4 || p[1] != ':' || p[2] != '\\' || strings.ContainsAny(p, "/\x00") {
		return "", false
	}
	if i := strings.LastIndexByte(p, '\\'); !strings.EqualFold(p[i+1:], "virtiofs.exe") {
		return "", false
	}
	return p, true
}

// indexExe is the index of the first ".exe" in any case. It looks at bytes:
// lower-casing the string first can change its length (any byte that is not
// valid UTF-8 becomes three), and the index would no longer fit the original.
func indexExe(s string) int {
	for i := 0; i+4 <= len(s); i++ {
		if s[i] == '.' && strings.EqualFold(s[i:i+4], ".exe") {
			return i
		}
	}
	return -1
}

// findVirtiofs says where virtiofs.exe is: first the registration of the
// service (a person or the installer chose it), else the folder the installer
// uses. It is never looked for on PATH. exists says whether a file is there;
// binary is the service's command line, "" when it isn't registered.
func findVirtiofs(binary string, exists func(string) bool) (string, error) {
	if p, ok := parseServiceBinary(binary); ok && exists(p) {
		return p, nil
	}
	if exists(virtiofsDefaultPath) {
		return virtiofsDefaultPath, nil
	}
	return "", fmt.Errorf("virtiofs.exe was not found (the service %s is not registered and %s doesn't exist): "+
		"install the virtio-win drivers with VirtioFS and WinFsp in the image", virtiofsServiceName, virtiofsDefaultPath)
}

// tailBuffer keeps the last bytes written to it: what a program said before it
// stopped, for the message about why a share is not mounted.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}

// backoff is how long to wait before starting a share's program again after it
// has stopped n times in a row without running for a minute.
func backoff(n int) int {
	switch {
	case n <= 0:
		return 1
	case n >= 5:
		return 30
	}
	return 1 << n // 2, 4, 8, 16 seconds
}

// mountAttempt prepares for the n-th try to mount a folder: what WinFsp wants
// of a directory mount point is not known without a Windows to try it on (the
// documentation of virtiofs.exe only shows drive letters), so the tries differ:
// 0 leaves the folder alone and makes sure its parent exists, 1 removes it when
// it is empty, 2 makes it. It returns the steps as (op, path) pairs for the
// caller to do, so that the rule is tested without a file system.
//
// A mount point that is left over from a mount that was cut off (the machine
// was stopped hard while the share was mounted) is a reparse point to a volume
// that is gone: it can't be opened, so it looks neither present nor empty, and
// virtiofs.exe stops with "path not found" for as long as it is there. It is
// removed before every try (stale tells), never only on some of them.
func mountAttempt(mountPoint string, n int, exists, empty, stale func(string) bool) []string {
	if len(mountPoint) <= 2 { // a drive letter has no folder
		return nil
	}
	parent := mountPoint[:strings.LastIndexByte(mountPoint, '\\')]
	var ops []string
	if len(parent) > 2 && !exists(parent) { // a bare drive is always there
		ops = append(ops, "mkdirall "+parent)
	}
	if stale(mountPoint) {
		return append(ops, "remove "+mountPoint)
	}
	switch n % 3 {
	case 1:
		if exists(mountPoint) && empty(mountPoint) {
			ops = append(ops, "remove "+mountPoint)
		}
	case 2:
		if !exists(mountPoint) {
			ops = append(ops, "mkdir "+mountPoint)
		}
	}
	return ops
}
