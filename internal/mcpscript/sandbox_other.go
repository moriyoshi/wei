//go:build !linux

package mcpscript

import (
	"os/exec"
	"time"
)

const levels = 1

func confine(cmd *exec.Cmd, level int) string { cmd.Dir = "/"; return "none" }
func limit(pid int, timeout time.Duration)    {}
