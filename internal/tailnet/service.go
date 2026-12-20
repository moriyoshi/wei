// Package tailnet is what the daemon knows about the machines that a person
// made members of a Tailscale network: which they are, with the person's
// choices, and how their devices are doing as the host program says.
//
// The list is the daemon's own file (tailnet.json in its state directory). It
// is not part of a machine's spec, so a Vagrantfile can't turn a machine on
// and `up` can't turn one off. The narrow socket's policy is made from it in
// memory; no file of the policy exists.
package tailnet

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/narrow"
)

// Machines is what the service asks of the engine.
type Machines interface {
	GetMachine(ctx context.Context, env, machine string) (api.Machine, error)
	// GetEnvironment is a NotFound error for an environment that does not exist.
	GetEnvironment(ctx context.Context, env string) (api.Environment, error)
	// MachineID is what the machine is apart from its name (Incus's volatile.uuid).
	MachineID(ctx context.Context, env, machine string) (string, error)
}

// ProgramTimeout is how long after its last question the program still counts as there.
const ProgramTimeout = 15 * time.Second

// Options configure a Service.
type Options struct {
	// Path is the file of the list (tailnet.json).
	Path string
	// Engine answers for the machines.
	Engine Machines
	// AuthKeyFile is where the host program's auth key is expected; only used to say that it is missing.
	AuthKeyFile string
	Log         *slog.Logger
	// FunnelForbidden: the daemon's configuration forbids Funnel (tailscale.funnel: forbid). No rule is opened or served, and the rules that were
	// kept are closed when the service starts.
	FunnelForbidden bool
	// Changes is the change log: a person's Funnel acts and the ends that the daemon gives rules go in it (funnelLog). May be nil.
	Changes *changelog.Log
	// Now is the clock (tests).
	Now func() time.Time
}

// Service holds the list and the program's reports.
type Service struct {
	o Options

	mu      sync.Mutex
	list    []Entry
	seen    time.Time
	wasUp   bool // what the last change event said about the program
	reports map[[2]string]narrow.MachineStatus
	tailnet string
	subs    map[chan struct{}]struct{}

	keyTries []time.Time // when the auth key was last tried (authkey.go)

	defaults []EnvDefault           // the environments whose later machines join by themselves (defaults.go)
	envKeys  []EnvKey               // the environments that have a key of their own (envkey.go)
	pending  map[string]*pendingKey // keys on their way to the program, by environment (memory only)
	held     map[string]bool        // what the program says it keeps; nil until it has said

	asks     map[[2]string][]api.TailnetFunnelSpec // what the Vagrantfiles ask of Funnel, by environment and machine (memory only: the specs are the record)
	declines []FunnelDecline                       // the asks that a person said no to
	rev      int64                                 // the last revision given to a Funnel rule (funnel.go)
}

// Open reads the list.
func Open(o Options) (*Service, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	f, err := loadAll(o.Path)
	if err != nil {
		return nil, err
	}
	list := f.Machines
	labelAll(list)
	s := &Service{o: o, list: list, envKeys: f.EnvKeys, defaults: f.EnvDefaults, declines: f.FunnelDeclines, asks: map[[2]string][]api.TailnetFunnelSpec{},
		pending: map[string]*pendingKey{}, reports: map[[2]string]narrow.MachineStatus{}, subs: map[chan struct{}]struct{}{}}
	if o.FunnelForbidden {
		// A daemon that forbids Funnel starts with no rule public, whatever the file held.
		n := 0
		var closed []closedRule
		for i := range s.list {
			n += len(s.list[i].Funnel)
			for _, r := range s.list[i].Funnel {
				closed = append(closed, closedRule{s.list[i].Env, s.list[i].Machine, r})
			}
			s.list[i].Funnel = nil
		}
		if n > 0 {
			if err := s.persist(s.list, s.envKeys, s.defaults); err != nil {
				return nil, fmt.Errorf("%s: %w", o.Path, err)
			}
			o.Log.Info("funnel rules closed: tailscale.funnel forbids Funnel", "rules", n)
			s.funnelEnded(closed, "tailscale.funnel forbids Funnel in the daemon's configuration")
		}
	}
	return s, nil
}

// Policy is the narrow socket's policy: the list, as it is now.
func (s *Service) Policy() (narrow.Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := narrow.Policy{Machines: make([]narrow.Rule, 0, len(s.list))}
	for _, e := range s.list {
		p.Machines = append(p.Machines, narrow.Rule{
			Env: e.Env, Machine: e.Machine, Node: e.Label, Instance: e.Instance, FollowRecreate: e.FollowRecreate, SSH: e.SSH,
			Link: &narrow.LinkRule{IncomingOnly: e.IncomingOnly, DNS: e.DNS},
		})
		if !s.forbidden() {
			p.Machines[len(p.Machines)-1].Funnel = narrowFunnel(e.Funnel)
		}
		if k := s.envKeyOf(e.Env); k != nil {
			r := &p.Machines[len(p.Machines)-1]
			r.Key, r.Ephemeral = "environment", k.Ephemeral
		} else {
			p.Machines[len(p.Machines)-1].Key = "host"
		}
	}
	for _, k := range s.envKeys {
		p.EnvKeys = append(p.EnvKeys, narrow.EnvKeyInfo{Env: k.Env, Ephemeral: k.Ephemeral})
	}
	return p, nil
}

// Seen implements narrow.Hooks.
func (s *Service) Seen() {
	s.mu.Lock()
	s.seen = s.o.Now()
	changed := !s.wasUp
	s.wasUp = true
	s.mu.Unlock()
	if changed {
		s.notify()
	}
}

// Report implements narrow.Hooks.
func (s *Service) Report(r narrow.StatusReport) {
	s.mu.Lock()
	changed := s.tailnet != r.Tailnet && r.Tailnet != ""
	if r.Tailnet != "" {
		s.tailnet = r.Tailnet
	}
	next := map[[2]string]narrow.MachineStatus{}
	for _, m := range r.Machines {
		k := [2]string{m.Env, m.Machine}
		next[k] = m
		if old, ok := s.reports[k]; !ok || !reflect.DeepEqual(old, m) {
			changed = true
			s.noteFunnelErrorsLocked(k, old, m)
		}
	}
	if len(next) != len(s.reports) {
		changed = true
	}
	s.reports = next
	if r.HoldsKeys {
		h := map[string]bool{}
		for _, e := range r.HeldKeys {
			h[e] = true
		}
		if !maps.Equal(h, s.held) {
			changed = true
		}
		s.held = h
	}
	s.mu.Unlock()
	if changed {
		s.notify()
	}
}

// Subscribe returns a channel that has a value whenever something changed
// (at most one is pending), and the function that ends the subscription.
func (s *Service) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}
}

func (s *Service) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Run notices that the program has gone away, which nothing else announces.
// It returns when ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(ProgramTimeout / 3)
	defer t.Stop()
	d := time.NewTicker(DefaultsEvery)
	defer d.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.C:
			s.Reconcile(ctx)
		case <-t.C:
			s.mu.Lock()
			gone := s.wasUp && s.o.Now().Sub(s.seen) > ProgramTimeout
			if gone {
				s.wasUp = false
			}
			s.mu.Unlock()
			if gone {
				s.notify()
			}
			s.pruneFunnel(ctx)
		}
	}
}

func (s *Service) connected() (bool, *time.Time) {
	if s.seen.IsZero() {
		return false, nil
	}
	t := s.seen
	return s.o.Now().Sub(t) <= ProgramTimeout, &t
}

func find(list []Entry, env, machine string) int {
	return slices.IndexFunc(list, func(e Entry) bool { return e.Env == env && e.Machine == machine })
}

// Enable makes a machine a member, or changes how. The machine must exist and
// be made already: the membership is for the machine as it is now.
func (s *Service) Enable(ctx context.Context, env, machine string, req api.TailnetRequest) (api.TailnetMachine, error) {
	m, err := s.o.Engine.GetMachine(ctx, env, machine)
	if err != nil {
		return api.TailnetMachine{}, err
	}
	if m.State == api.StateNotCreated {
		return api.TailnetMachine{}, engine.ConflictCode(api.CodeMachineNotCreated, "machine %q of environment %q has not been made yet; run `up` first", machine, env)
	}
	id, err := s.o.Engine.MachineID(ctx, env, machine)
	if err != nil {
		return api.TailnetMachine{}, err
	}
	e := Entry{Env: env, Machine: machine, Instance: id, IncomingOnly: req.IncomingOnly, DNS: req.WantsDNS(), SSH: req.SSH,
		FollowRecreate: req.FollowRecreate, EnabledAt: s.o.Now().UTC().Truncate(time.Second)}
	s.mu.Lock()
	next := slices.Clone(s.list)
	e.Label = chooseLabel(next, env, machine)
	if i := find(next, env, machine); i >= 0 {
		if next[i].Instance == id {
			e.EnabledAt = next[i].EnabledAt // changing the choices is not joining again
		}
		e.Funnel = next[i].Funnel // the choices are not the rules; a rule of another machine is closed by its own identity
		next[i] = e
	} else {
		next = append(next, e)
	}
	if err := s.persist(next, s.envKeys, s.defaults); err != nil {
		s.mu.Unlock()
		return api.TailnetMachine{}, fmt.Errorf("the choice could not be kept: %w", err)
	}
	s.list = next
	delete(s.reports, [2]string{env, machine})
	s.mu.Unlock()
	s.o.Log.Info("machine made a member of the tailnet", "environment", env, "machine", machine,
		"incoming_only", e.IncomingOnly, "dns", e.DNS, "ssh", e.SSH, "follow_recreate", e.FollowRecreate)
	s.notify()
	return s.view(ctx, e), nil
}

// Disable takes a machine off the list; the program logs its device out. It
// is not an error if the machine was not a member.
func (s *Service) Disable(ctx context.Context, env, machine string) error {
	s.mu.Lock()
	i := find(s.list, env, machine)
	if i < 0 {
		s.mu.Unlock()
		return nil
	}
	rules := len(s.list[i].Funnel)
	var closed []closedRule
	for _, r := range s.list[i].Funnel {
		closed = append(closed, closedRule{env, machine, r})
	}
	next := slices.Delete(slices.Clone(s.list), i, i+1)
	if err := s.persist(next, s.envKeys, s.defaults); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("the choice could not be kept: %w", err)
	}
	s.list = next
	delete(s.reports, [2]string{env, machine})
	s.mu.Unlock()
	if rules > 0 {
		s.o.Log.Info("funnel rules closed: the machine was taken off the tailnet", "environment", env, "machine", machine, "rules", rules)
		s.funnelEnded(closed, "the machine was taken off the tailnet")
	}
	s.o.Log.Info("machine taken off the tailnet", "environment", env, "machine", machine)
	s.notify()
	return nil
}

// Machine is one machine's membership. A machine that is not one is off.
func (s *Service) Machine(ctx context.Context, env, machine string) (api.TailnetMachine, error) {
	// The machine must exist: the same 404 as everywhere else.
	if _, err := s.o.Engine.GetMachine(ctx, env, machine); err != nil {
		return api.TailnetMachine{}, err
	}
	s.mu.Lock()
	var e *Entry
	if i := find(s.list, env, machine); i >= 0 {
		c := s.list[i]
		e = &c
	}
	s.mu.Unlock()
	if e == nil {
		return api.TailnetMachine{Environment: api.Name(env), Machine: api.Name(machine), State: api.TailnetOff}, nil
	}
	return s.view(ctx, *e), nil
}

// Overview is the whole picture.
func (s *Service) Overview(ctx context.Context) api.TailnetOverview {
	s.mu.Lock()
	list := slices.Clone(s.list)
	conn, last := s.connected()
	name := s.tailnet
	s.mu.Unlock()
	o := api.TailnetOverview{EnvironmentKeys: []api.TailnetEnvKey{}, EnvironmentDefaults: []api.TailnetEnvDefault{}, Configured: true, Program: api.TailnetProgram{Connected: conn, LastSeen: last}, Tailnet: name,
		AuthKeySet: s.AuthKeySet(), Problems: []string{}, Machines: []api.TailnetMachine{}}
	if !conn {
		o.Problems = append(o.Problems, "The host program (wei-tailscale) is not running or can't reach the daemon: install the package and start its service (see docs/tailscale.md).")
	}
	if f := s.o.AuthKeyFile; f != "" {
		if st, err := os.Stat(f); err != nil {
			o.Problems = append(o.Problems, fmt.Sprintf("There is no auth key at %s: make one in the tailnet's admin console and put it there (see docs/tailscale.md).", f))
		} else if st.Mode().Perm()&0o077 != 0 {
			o.Problems = append(o.Problems, fmt.Sprintf("The auth key file %s can be read by other users: make it readable by root only (chmod 600).", f))
		}
	}
	slices.SortFunc(list, func(a, b Entry) int {
		if a.Env != b.Env {
			return compare(a.Env, b.Env)
		}
		return compare(a.Machine, b.Machine)
	})
	for _, e := range list {
		o.Machines = append(o.Machines, s.view(ctx, e))
	}
	o.EnvironmentKeys = s.envKeyViews(o.Machines)
	o.EnvironmentDefaults = s.defaultViews()
	o.FunnelRequests = s.funnelAsks(ctx)
	o.FunnelForbidden = s.forbidden()
	for _, k := range o.EnvironmentKeys {
		if conn && !k.Held && s.knowsHeld() {
			o.Problems = append(o.Problems, fmt.Sprintf("The host program does not have the auth key of environment %s (it was lost, or the state of the program was cleared): set it again with `wei tailnet key set --env %s`.", k.Environment, k.Environment))
		}
	}
	return o
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Message texts of states the daemon works out itself.
const (
	msgUnavailable = "Incus is not ready yet; the membership is looked at again when it is."
	msgMissing     = "The machine does not exist. Its device is removed from the tailnet. If it is made again it joins by itself only when the choice follows the name (follow_recreate); otherwise a person enables it again. To forget this entry now, take the machine off the tailnet (tailnet disable)."
	msgReplaced    = "The machine under this name is not the one that was enabled (it was made again, or is a copy). It is not a member and has no device; enable it again if it should be."
	msgHalted      = "The machine is not running. Its device stays on the tailnet but nothing answers until the machine runs again."
	msgAway        = "The host program (wei-tailscale) is not running or can't reach the daemon."
)

// view works out one entry's state from what the daemon knows and what the program said, and shows its open Funnel rules.
func (s *Service) view(ctx context.Context, e Entry) api.TailnetMachine {
	tm := s.viewMembership(ctx, e)
	s.attachFunnel(ctx, &tm, e)
	return tm
}

func (s *Service) viewMembership(ctx context.Context, e Entry) api.TailnetMachine {
	tm := api.TailnetMachine{
		Environment: api.Name(e.Env), Machine: api.Name(e.Machine), Enabled: true, Node: e.Label,
		IncomingOnly: e.IncomingOnly, DNS: e.DNS, SSH: e.SSH, FollowRecreate: e.FollowRecreate,
	}
	if !e.EnabledAt.IsZero() {
		t := e.EnabledAt
		tm.EnabledAt = &t
	}
	id, err := s.o.Engine.MachineID(ctx, e.Env, e.Machine)
	if err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) && ee.Kind == engine.KindUnavailable {
			tm.State, tm.Message = api.TailnetPending, msgUnavailable
			return tm
		}
		tm.State, tm.Message = api.TailnetMissing, msgMissing
		return tm
	}
	if !e.FollowRecreate && id != e.Instance {
		tm.State, tm.Message = api.TailnetReplaced, msgReplaced
		return tm
	}
	if m, err := s.o.Engine.GetMachine(ctx, e.Env, e.Machine); err == nil && m.State != api.StateRunning {
		tm.State, tm.Message = api.TailnetHalted, msgHalted
		return tm
	}
	s.mu.Lock()
	conn, _ := s.connected()
	rep, have := s.reports[[2]string{e.Env, e.Machine}]
	s.mu.Unlock()
	if !conn {
		tm.State, tm.Message = api.TailnetProgramAway, msgAway
		return tm
	}
	if !have || rep.ID != id {
		tm.State, tm.Message = api.TailnetPending, "Waiting for the host program to bring the device up."
		return tm
	}
	tm.State = api.TailnetState(rep.State)
	tm.IP4, tm.IP6, tm.DNSStatus, tm.Message, tm.Assigned = rep.IP4, rep.IP6, rep.DNS, rep.Message, rep.Assigned
	tm.Key, tm.Tailnet = rep.Key, rep.Tailnet
	return tm
}
