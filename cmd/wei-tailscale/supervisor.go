package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/narrow"
)

type supervisorOptions struct {
	Socket, StateDir, ControlURL, AuthKey string
	Poll, LogoutRetry, LogoutTimeout      time.Duration
	Ephemeral, Debug                      bool
	Log                                   *slog.Logger
	// Funnel are the limits of a Funnel rule (zero values: the defaults).
	Funnel funnelLimits
}

// supervisor keeps one node per enabled machine.
type supervisor struct {
	o      supervisorOptions
	client *narrow.Client
	mu     sync.Mutex
	nodes  map[string]*node
	// removing are the directories of devices that are being removed now; reconciled says that the
	// list of machines was read at least once (before it, nothing is known about leftovers).
	removing   map[string]bool
	reconciled bool
	// keys are the auth keys of environments (envkeys.go); waiting are the devices that can't be made until a key is kept
	// again, with what people are told about them.
	keys    *keyStore
	waiting map[string]narrow.MachineStatus
}

func newSupervisor(o supervisorOptions) *supervisor {
	return &supervisor{o: o, client: narrow.NewClient(o.Socket), nodes: map[string]*node{}, removing: map[string]bool{},
		keys: newKeyStore(o.StateDir), waiting: map[string]narrow.MachineStatus{}}
}

// run follows the daemon's list until ctx ends. A daemon that is away (its
// socket refuses) leaves the devices as they are: they keep answering, and
// their sessions fail with the daemon's absence until it is back.
func (s *supervisor) run(ctx context.Context) error {
	defer s.closeAll()
	t := time.NewTicker(s.o.Poll)
	defer t.Stop()
	warned := false
	retry := time.NewTicker(max(s.o.LogoutRetry, time.Second))
	defer retry.Stop()
	var retrying atomic.Bool
	for {
		listing, err := s.client.Listing(ctx)
		list := listing.Machines
		if err != nil {
			if ctx.Err() == nil && !warned {
				s.o.Log.Warn("can't read the machines from the daemon; keeping the devices as they are", "error", err)
			}
			warned = true
		} else {
			if warned {
				s.o.Log.Info("the daemon is back")
			}
			warned = false
			s.syncKeys(ctx, listing.EnvKeys)
			s.reconcile(ctx, list)
		}
		s.report(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retry.C:
			if retrying.CompareAndSwap(false, true) {
				go func() { defer retrying.Store(false); s.retryLogouts(ctx) }()
			}
		case <-t.C:
		}
	}
}

func (s *supervisor) reconcile(ctx context.Context, list []narrow.MachineInfo) {
	want := map[string]narrow.MachineInfo{}
	for _, m := range list {
		switch m.State {
		case "missing", "not_created", "replaced", "unbound", "unidentified":
			// The rule stays in the policy but the machine is gone (destroyed: its environment still
			// names it, in the state not_created), is another machine
			// that has the name now, or was never bound to one: its device leaves the network.
			continue
		}
		want[m.Node] = m
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reconciled = true
	s.waiting = map[string]narrow.MachineStatus{}
	for name, n := range s.nodes {
		if _, ok := want[name]; !ok {
			// Switched off or destroyed: the device leaves the network, and
			// its registration is ended so that it doesn't linger as offline.
			s.o.Log.Info("machine is no longer enabled; removing its device", "node", name)
			s.removing[n.dir] = true
			go s.removeNode(n)
			delete(s.nodes, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		m := want[name]
		n, ok := s.nodes[name]
		if !ok {
			if m.Key == "environment" && !s.keys.has(m.Env) && !registered(s.stateDir(m)) {
				// The environment has a key of its own that this program does not have (it was lost): the device can't join
				// with another one; it joins when the key is set again.
				s.waiting[name] = narrow.MachineStatus{Env: m.Env, Machine: m.Machine, ID: m.ID, State: narrow.StatusError,
					Message: fmt.Sprintf("the auth key of environment %s is not kept by the host program (it was lost): set it again with `wei tailnet key set --env %s`", m.Env, m.Env)}
				continue
			}
			n = newNode(s, m, s.stateDir(m))
			s.nodes[name] = n
			go n.start(ctx)
			continue
		}
		if n.identity() != m.ID {
			// Another machine has the name now (the rule follows a re-creation): it is another device,
			// with its own keys, and the old one leaves the network.
			s.o.Log.Info("the machine was made again; its old device is removed and a new one made", "node", name)
			s.removing[n.dir] = true
			go s.removeNode(n)
			n = newNode(s, m, s.stateDir(m))
			s.nodes[name] = n
			go n.start(ctx)
			continue
		}
		n.update(m)
	}
}

// report tells the daemon how the devices are doing, so that people can be told.
// It is said at every poll; the daemon keeps only what changed. A daemon that
// can't be reached is the same case as for the list.
func (s *supervisor) report(ctx context.Context) {
	s.mu.Lock()
	nodes := make([]*node, 0, len(s.nodes))
	for _, n := range s.nodes {
		nodes = append(nodes, n)
	}
	s.mu.Unlock()
	s.mu.Lock()
	waiting := make([]narrow.MachineStatus, 0, len(s.waiting))
	for _, w := range s.waiting {
		waiting = append(waiting, w)
	}
	s.mu.Unlock()
	rep := narrow.StatusReport{Machines: append(make([]narrow.MachineStatus, 0, len(nodes)+len(waiting)), waiting...), HoldsKeys: true, HeldKeys: s.keys.held()}
	for _, n := range nodes {
		rep.Machines = append(rep.Machines, n.status())
		n.mu.Lock()
		if n.suffix != "" {
			rep.Tailnet = n.suffix
		}
		n.mu.Unlock()
	}
	if err := s.client.PutStatus(ctx, rep); err != nil && ctx.Err() == nil {
		s.o.Log.Debug("the status could not be told to the daemon", "error", err)
	}
}

// stateDir is where a machine's device keeps its keys: one directory per
// machine as it is (name and identity), so that a machine made again under the
// same name never finds the keys of the one before it.
func (s *supervisor) stateDir(m narrow.MachineInfo) string {
	if m.ID == "" {
		return filepath.Join(s.o.StateDir, m.Node)
	}
	h := sha256.Sum256([]byte(m.ID))
	return filepath.Join(s.o.StateDir, m.Node+"."+hex.EncodeToString(h[:6]))
}

func (s *supervisor) closeAll() {
	s.mu.Lock()
	nodes := s.nodes
	s.nodes = map[string]*node{}
	s.mu.Unlock()
	var wg sync.WaitGroup
	for _, n := range nodes {
		wg.Add(1)
		go func() { defer wg.Done(); n.close() }()
	}
	wg.Wait()
}

// Count returns how many devices there are (tests).
func (s *supervisor) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.nodes)
}

// logStats writes what each machine's link carried and dropped.
func (s *supervisor) logStats() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, n := range s.nodes {
		n.mu.Lock()
		dev := n.dev
		n.mu.Unlock()
		if dev == nil {
			continue
		}
		st := &dev.Stats
		s.o.Log.Info("link stats", "node", name, "attached", dev.Attached(),
			"from_guest", st.FromGuestPackets.Load(), "to_guest", st.ToGuestPackets.Load(),
			"unreachable", st.Unreachable.Load(), "dropped", fmt.Sprint(st.DroppedAll()))
	}
}

// removeNode removes a device and remembers, while it is being done, that its
// directory is not a leftover.
func (s *supervisor) removeNode(n *node) {
	s.mu.Lock()
	s.removing[n.dir] = true
	s.mu.Unlock()
	n.remove()
	s.mu.Lock()
	delete(s.removing, n.dir)
	s.mu.Unlock()
}
