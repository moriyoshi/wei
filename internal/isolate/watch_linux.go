package isolate

import (
	"context"
	"time"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// WatchLinks sends on the channel whenever an interface may have been made, removed or changed: a subscription to the kernel's link
// events, and a slow tick as the net under it (an event can be lost when the socket's buffer is full). It is the Watch of the program.
func WatchLinks(ctx context.Context) <-chan struct{} {
	out := make(chan struct{}, 1)
	poke := func() {
		select {
		case out <- struct{}{}:
		default: // one is waiting already
		}
	}
	updates := make(chan netlink.LinkUpdate, 64)
	done := make(chan struct{})
	if err := netlink.LinkSubscribeWithOptions(updates, done, netlink.LinkSubscribeOptions{ErrorCallback: func(error) { poke() }}); err != nil {
		updates = nil // the tick alone
	}
	go func() {
		defer close(done)
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-updates:
				poke()
			case <-t.C:
				poke()
			}
		}
	}()
	return out
}

// WatchTables sends on the channel whenever the firewall's rule set may have been changed (by this program or another tool): a subscription to
// the kernel's nftables events, which arrive within milliseconds. The heal's own tick is the net under it (an event can be lost when the socket's
// buffer is full, which is also poked). It is the Tables of the program.
func WatchTables(ctx context.Context) <-chan struct{} {
	out := make(chan struct{}, 1)
	poke := func() {
		select {
		case out <- struct{}{}:
		default:
		}
	}
	sock, err := nl.Subscribe(unix.NETLINK_NETFILTER, unix.NFNLGRP_NFTABLES)
	if err != nil {
		return out // the heal alone
	}
	go func() {
		<-ctx.Done()
		sock.Close()
	}()
	go func() {
		for {
			if _, _, err := sock.Receive(); err != nil {
				if ctx.Err() != nil {
					return
				}
				poke() // a lost event (the buffer was full) is a change that may have been missed
				time.Sleep(100 * time.Millisecond)
				continue
			}
			poke()
		}
	}()
	return out
}
