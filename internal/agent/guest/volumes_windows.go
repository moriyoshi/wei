//go:build windows

package guest

import (
	"fmt"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// platformProjectorOps: plain files in the folder, swapped by two renames, and a folder that only SYSTEM and the Administrators open
// (lockDown, as for the agent's own state). Windows has no memory-only folder, so a secret is on the disk, and says so
// (VolumeProjected.Protection).
func platformProjectorOps() projectorOps {
	return projectorOps{
		windows: true,
		lookup:  func(owner string) (int, int, error) { return 0, 0, fmt.Errorf("a Windows machine takes no owner") },
		protect: lockDown,
	}
}

const defaultVolumesDir = api.WindowsRunDir

const volumesSupported = true
