//go:build windows

package guest

import (
	"golang.org/x/sys/windows/registry"
	"os"
)

// keepOwner does nothing: a replacement file inherits the permissions of its
// folder, which is what the old one had unless someone set them on the file.
func keepOwner(*os.File, os.FileInfo) {}

// renameInPlace is false: Windows replaces a file by renaming over it, or
// refuses because it is open, and writing in place would not be atomic.
func renameInPlace(error) bool { return false }

// machineID is a stable name of this machine, for the session's hello.
func machineID() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err == nil {
		defer k.Close()
		if v, _, err := k.GetStringValue("MachineGuid"); err == nil && v != "" {
			return v
		}
	}
	h, _ := os.Hostname()
	return h
}
