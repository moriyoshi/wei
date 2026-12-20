package main

import (
	"context"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
	"github.com/moriyoshi/wei/internal/agent/update"
)

// The agent's update over the network (internal/agent/update): once the agent has served for a little while, and then every ten
// minutes, it asks the gateway of its default route (the bridge of the daemon that made the machine) for the signed manifest of
// the agents. Everything it takes is checked with the key that was built into it; `install` then keeps the previous program and
// puts it back if the new one does not answer (rollback.go). With no key (a build that did not make one) it does nothing.

const (
	netUpdateFirst = 45 * time.Second
	netUpdateEvery = 10 * time.Minute
)

// startNetUpdate runs the loop until ctx ends.
//
// skip says that this is not the time to look (see update.Updater.Skip): the machine is isolated.
func startNetUpdate(ctx context.Context, logf func(string, ...any), skip func() bool) {
	key, err := update.Key()
	if err != nil {
		return // no key: no update over the network (the host's own way still works)
	}
	lay := api.LayoutFor(api.GuestOS(runtime.GOOS))
	u := &update.Updater{
		Key: key, OS: runtime.GOOS, Arch: runtime.GOARCH,
		Self: func() (string, error) {
			exe, err := os.Executable()
			if err != nil {
				return "", err
			}
			return guest.SelfHash(strings.TrimSuffix(exe, " (deleted)"))
		},
		Gateway: guest.DefaultGateway,
		Dir:     lay.InstallDir,
		Install: startInstall,
		Skip:    skip,
	}
	go u.Run(ctx, netUpdateFirst, netUpdateEvery, logf)
}
