//go:build windows

package guest

import "os/exec"

// A Windows machine does not gather (Gossip has no Windows guests yet: the command says so before it gets here); these keep the package whole.

func ownerOf(string) (uid, gid uint32, ok bool) { return 0, 0, false }

func asOwner(*exec.Cmd, string) {}

func gatherLock(string) (func(), error) { return func() {}, nil }
