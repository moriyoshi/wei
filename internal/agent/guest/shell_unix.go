//go:build !windows

package guest

import (
	"fmt"
	"io"
)

// ShellMain exists for the shared command; Linux terminals run the user's
// shell directly through Incus.
func ShellMain(_ []string, _ io.Reader, _, stderr io.Writer) int {
	fmt.Fprintln(stderr, "shell: only on Windows guests")
	return 2
}
