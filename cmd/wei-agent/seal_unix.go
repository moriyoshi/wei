//go:build !windows

package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
)

// cmdSeal is `wei-agent seal`: it takes the identity of a machine out of it (guest.Seal), so that an image made from it starts as a new machine.
// The daemon runs it in a temporary copy of the machine that has no network, with its own build of this program: whatever agent the machine has
// of its own, what runs is the one the daemon carries. It takes no option: what it removes is the list in guest.Seal.
func cmdSeal(args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "usage: wei-agent seal (no options)")
		return 2
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "seal: needs root: it removes the machine's keys and its identity")
		return 1
	}
	err := guest.Seal(guest.SealOptions{
		Stop: stopForSeal,
		Log:  func(format string, a ...any) { fmt.Printf(format+"\n", a...) },
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "seal:", err)
		return 1
	}
	// The program the daemon wrote for this is not part of the machine: it goes (a running program's file can be removed on Linux), so that the box does not carry it.
	if exe, err := os.Executable(); err == nil && strings.HasSuffix(exe, api.SealSuffix) {
		_ = os.Remove(exe)
	}
	fmt.Println("seal: done")
	return 0
}

// stopForSeal stops the agent that serves, by the init system that runs here: the sealed machine must not have it write its state again. The
// service is not started again by anything but a boot.
func stopForSeal() error {
	var errs []string
	switch guest.DetectInit() {
	case "systemd":
		if err := run(60*time.Second, "systemctl", "stop", api.ServiceName); err != nil {
			errs = append(errs, err.Error())
		}
	case "openrc":
		if err := run(60*time.Second, "rc-service", api.ServiceName, "stop"); err != nil {
			errs = append(errs, err.Error())
		}
	}
	// A copy that no init system looked after, or one that did not stop: the process that is left (by its pid file) is ended as an upgrade ends one.
	if pid := agentPID(); pid != 0 && pid != os.Getpid() {
		stopAgent(pid)
	}
	if pid := agentPID(); pid != 0 {
		errs = append(errs, "the agent (process "+strconv.Itoa(pid)+") is still running")
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}
