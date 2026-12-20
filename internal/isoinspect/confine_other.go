//go:build !linux

package isoinspect

import "os/exec"

func confineSelf() error { return nil }

func confineCommand(cmd *exec.Cmd, level int) bool { return false }
