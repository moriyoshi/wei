//go:build !linux

package guest

import (
	"context"
	"os"
	"os/exec"
)

// Only Linux machines have the cap; the command is not offered elsewhere (jobsSupported), and this is what the other builds link.
func (r *jobRunner) command(ctx context.Context) (*exec.Cmd, func(), []string) {
	cmd := exec.Command(r.opts.cmd[0], r.opts.cmd[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd, func() {}, []string{"no cap is applied on this system"}
}
