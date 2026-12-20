// Package incuscfg decides which of the Incus options a Vagrantfile sets on a machine (`incus_config`) are applied.
//
// The daemon keeps a list of options that are safe (api.CheckIncusKey, and what the daemon's configuration adds) and applies those. Any
// other key is held: the machine is made without it, a person is told why, and the key applies once a person allows that key with that
// value for that machine. The daemon's own keys, and the keys that could undo the isolation of an isolated machine, are never applied and
// never allowable. The design and the reasons for each class are in .agents/docs/design/incus-config-allowlist.md.
package incuscfg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/service"
)

// Specs reads the stored specs (the engine implements it).
type Specs interface {
	GetEnvironmentSpec(ctx context.Context, env string) (api.EnvironmentSpec, error)
}

// Options configures a Service.
type Options struct {
	// Dir is the daemon's state directory ("" keeps nothing on disk).
	Dir string
	// Extra is what the daemon's configuration adds to the list (incus_config.allow): exact keys, or name.* prefixes.
	Extra []string
	// Force is the weakest isolation the daemon gives a machine (egress.force_isolation).
	Force api.Isolation
	// Specs reads a machine's spec, for the state and the decisions. Nil: they answer that no machine is known.
	Specs Specs
	// Refresh is told when what a machine gets changed, so that the machine's view (and its spec_pending) is built again. Nil: nobody.
	Refresh func(env string)
	// Changes is the change log. Nil writes nothing.
	Changes *changelog.Log
	Log     *slog.Logger
	Now     func() time.Time
}

// Errors the routes answer.
var (
	// ErrNoMachine: the environment or the machine is not in a spec.
	ErrNoMachine = errors.New("no such machine in the environment's spec")
)

// ChangedError says that a decision names a key that the machine's spec does not hold with that value now.
type ChangedError struct {
	Key, Value string
	What       string
}

func (e *ChangedError) Error() string {
	return fmt.Sprintf("incus_config %s=%q is not %s now (the Vagrantfile changed since it was shown): nothing was changed", e.Key, e.Value, e.What)
}

type kv struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type stored struct {
	kv
	By string    `json:"by,omitempty"`
	At time.Time `json:"at,omitzero"`
}

type record struct {
	Allowed  []stored `json:"allowed,omitempty"`
	Declined []kv     `json:"declined,omitempty"`
}

type fileFormat struct {
	Version  int                `json:"version"`
	Machines map[string]*record `json:"machines"`
}

const storeFile = "incus-config.json"

// Service is the list and the allowances. It implements service.Service and engine.IncusConfigGate.
type Service struct {
	service.Nop
	o   Options
	log *slog.Logger

	mu   sync.RWMutex
	recs map[string]*record // by "env/machine"
}

var (
	_ service.Service        = (*Service)(nil)
	_ engine.IncusConfigGate = (*Service)(nil)
)

// New opens the service and reads what was kept.
func New(o Options) (*Service, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	for _, p := range o.Extra {
		if err := api.CheckIncusPattern(p); err != nil {
			return nil, fmt.Errorf("incus_config.allow: %w", err)
		}
	}
	s := &Service{o: o, log: o.Log, recs: map[string]*record{}}
	if o.Dir != "" {
		b, err := os.ReadFile(filepath.Join(o.Dir, storeFile))
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return nil, err
		default:
			var f fileFormat
			if err := json.Unmarshal(b, &f); err != nil {
				return nil, fmt.Errorf("%s: %w", storeFile, err)
			}
			for k, r := range f.Machines {
				if r != nil {
					s.recs[k] = r
				}
			}
		}
	}
	return s, nil
}

// Bind gives the service the engine's specs and the way to build a machine's view again. The service exists before the engine (the engine
// asks it what to apply, also for an operation that it resumes at start), so it is bound after.
func (s *Service) Bind(specs Specs, refresh func(env string)) {
	s.mu.Lock()
	s.o.Specs, s.o.Refresh = specs, refresh
	s.mu.Unlock()
}

// Name implements service.Service.
func (*Service) Name() string { return "incus-config" }

func recKey(env, machine string) string { return env + "/" + machine }

func (s *Service) saveLocked() error {
	if s.o.Dir == "" {
		return nil
	}
	f := fileFormat{Version: 1, Machines: map[string]*record{}}
	for k, r := range s.recs {
		if len(r.Allowed) > 0 || len(r.Declined) > 0 {
			f.Machines[k] = r
		}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.o.Dir, storeFile+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(s.o.Dir, storeFile))
}

func (s *Service) extra(key string) bool {
	for _, p := range s.o.Extra {
		if api.MatchIncusPattern(p, key) {
			return true
		}
	}
	return false
}

// Isolated says whether a machine of this spec is isolated, with what the daemon forces.
func (s *Service) isolated(m api.MachineSpec) bool {
	return max(m.EffectiveIsolation().Rank(), s.o.Force.Rank()) > 0
}

func (s *Service) evaluate(env, machine string, cfg map[string]string, isolated bool) engine.IncusConfigVerdict {
	v := engine.IncusConfigVerdict{Applied: map[string]string{}}
	if len(cfg) == 0 {
		return v
	}
	// The record is read under the lock for the whole judgement: a decision changes its slices in place.
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec := s.recs[recKey(env, machine)]
	var view api.MachineIncusConfig
	for _, k := range slices.Sorted(maps.Keys(cfg)) {
		val := cfg[k]
		switch {
		case api.ReservedIncusKey(k), isolated && api.IncusKeyEscapesIsolation(k):
			v.Refused = append(v.Refused, api.IncusConfigKV{Key: k, Value: val})
			continue
		}
		verdict := api.CheckIncusKey(k, val)
		if verdict.Safe || s.extra(k) {
			v.Applied[k] = val
			continue
		}
		if rec != nil {
			if a, ok := findAllowed(rec, k, val); ok {
				v.Applied[k] = val
				view.Allowed = append(view.Allowed, api.IncusConfigAllowed{Key: k, Value: val, By: a.By, At: a.At})
				continue
			}
		}
		state := api.IncusHeldPending
		if rec != nil && slices.Contains(rec.Declined, kv{k, val}) {
			state = api.IncusHeldDeclined
		}
		view.Held = append(view.Held, api.IncusConfigHeld{Key: k, Value: val, Class: verdict.Class, Reason: verdict.Reason, State: state})
	}
	if !view.Empty() {
		v.View = &view
	}
	return v
}

func findAllowed(r *record, k, val string) (stored, bool) {
	for _, a := range r.Allowed {
		if a.Key == k && a.Value == val {
			return a, true
		}
	}
	return stored{}, false
}

// IncusConfig implements engine.IncusConfigGate: the keys of cfg that the machine's instance gets, and what is held back.
func (s *Service) IncusConfig(env, machine string, cfg map[string]string, isolated bool) engine.IncusConfigVerdict {
	return s.evaluate(env, machine, cfg, isolated)
}

func (s *Service) machineSpec(ctx context.Context, env, machine string) (api.MachineSpec, error) {
	s.mu.RLock()
	specs := s.o.Specs
	s.mu.RUnlock()
	if specs == nil {
		return api.MachineSpec{}, ErrNoMachine
	}
	spec, err := specs.GetEnvironmentSpec(ctx, env)
	if err != nil {
		return api.MachineSpec{}, err
	}
	for _, m := range spec.Machines {
		if string(m.Name) == machine {
			return m, nil
		}
	}
	return api.MachineSpec{}, ErrNoMachine
}

// State is what the routes show for a machine.
func (s *Service) State(ctx context.Context, env, machine string) (api.IncusConfigState, error) {
	m, err := s.machineSpec(ctx, env, machine)
	if err != nil {
		return api.IncusConfigState{}, err
	}
	return s.stateOf(env, machine, m), nil
}

func (s *Service) stateOf(env, machine string, m api.MachineSpec) api.IncusConfigState {
	iso := s.isolated(m)
	v := s.evaluate(env, machine, m.IncusConfig, iso)
	st := api.IncusConfigState{Environment: api.Name(env), Machine: api.Name(machine), Isolated: iso,
		Applied: []api.IncusConfigKV{}, Held: []api.IncusConfigHeld{}, Allowed: []api.IncusConfigAllowed{}, Refused: v.Refused}
	for _, k := range slices.Sorted(maps.Keys(v.Applied)) {
		st.Applied = append(st.Applied, api.IncusConfigKV{Key: k, Value: v.Applied[k]})
	}
	if v.View != nil {
		st.Held = append(st.Held, v.View.Held...)
		st.Allowed = append(st.Allowed, v.View.Allowed...)
	}
	return st
}

func (s *Service) note(env, machine, action, by, outcome, detail string) {
	if s.o.Changes == nil {
		return
	}
	s.o.Changes.Add(api.ChangeEntry{Time: s.o.Now().UTC(), Environment: env, Kind: api.ChangeIncusConfig, Action: action, Subject: machine, Machines: []string{machine}, By: by, Outcome: outcome, Detail: detail})
}

func (s *Service) refresh(env string) {
	s.mu.RLock()
	f := s.o.Refresh
	s.mu.RUnlock()
	if f != nil {
		f(env)
	}
}

// Decide answers a card: allow, decline or revoke keys, each with the value that was shown. It changes nothing unless every key is as
// shown (ChangedError). A person decides; by says through which way in.
func (s *Service) Decide(ctx context.Context, env, machine string, d api.IncusConfigDecision, by string) (api.IncusConfigState, error) {
	m, err := s.machineSpec(ctx, env, machine)
	if err != nil {
		return api.IncusConfigState{}, err
	}
	cur := s.stateOf(env, machine, m)
	held := map[kv]string{}
	for _, h := range cur.Held {
		held[kv{h.Key, h.Value}] = h.State
	}
	allowed := map[kv]bool{}
	for _, a := range cur.Allowed {
		allowed[kv{a.Key, a.Value}] = true
	}
	for _, k := range d.Keys {
		p := kv{k.Key, k.Value}
		switch d.Decision {
		case api.IncusDecisionAllow:
			if _, ok := held[p]; !ok {
				if allowed[p] {
					continue // allowed already: the same answer again is not an error
				}
				return api.IncusConfigState{}, &ChangedError{Key: k.Key, Value: k.Value, What: "waiting for an answer"}
			}
		case api.IncusDecisionDecline:
			if _, ok := held[p]; !ok {
				return api.IncusConfigState{}, &ChangedError{Key: k.Key, Value: k.Value, What: "waiting for an answer"}
			}
		case api.IncusDecisionRevoke:
			if !allowed[p] {
				return api.IncusConfigState{}, &ChangedError{Key: k.Key, Value: k.Value, What: "allowed"}
			}
		default:
			return api.IncusConfigState{}, fmt.Errorf("decision %q is not allow, decline or revoke", d.Decision)
		}
	}
	s.mu.Lock()
	rk := recKey(env, machine)
	r := s.recs[rk]
	if r == nil {
		r = &record{}
		s.recs[rk] = r
	}
	for _, k := range d.Keys {
		p := kv{k.Key, k.Value}
		switch d.Decision {
		case api.IncusDecisionAllow:
			r.Declined = slices.DeleteFunc(r.Declined, func(x kv) bool { return x.Key == p.Key })
			if _, ok := findAllowed(r, p.Key, p.Value); !ok {
				r.Allowed = slices.DeleteFunc(r.Allowed, func(x stored) bool { return x.Key == p.Key })
				r.Allowed = append(r.Allowed, stored{kv: p, By: by, At: s.o.Now().UTC()})
			}
		case api.IncusDecisionDecline:
			if !slices.Contains(r.Declined, p) {
				r.Declined = append(r.Declined, p)
			}
		case api.IncusDecisionRevoke:
			r.Allowed = slices.DeleteFunc(r.Allowed, func(x stored) bool { return x.Key == p.Key && x.Value == p.Value })
		}
	}
	err = s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return api.IncusConfigState{}, err
	}
	names := make([]string, len(d.Keys))
	for i, k := range d.Keys {
		names[i] = k.Key
	}
	slices.Sort(names)
	s.note(env, machine, d.Decision, by, api.OutcomeOK, strings.Join(names, ", "))
	s.refresh(env)
	return s.stateOf(env, machine, m), nil
}

// SyncSpec implements service.Service: an allowance or a decline whose key the machine's spec no longer has with that value is dropped,
// so that the key asks again when it comes back.
func (s *Service) SyncSpec(_ context.Context, env string, spec *api.EnvironmentSpec) {
	if spec == nil {
		return
	}
	cfgs := map[string]map[string]string{}
	for _, m := range spec.Machines {
		cfgs[string(m.Name)] = m.IncusConfig
	}
	prefix := env + "/"
	changed := false
	s.mu.Lock()
	for k, r := range s.recs {
		machine, ok := strings.CutPrefix(k, prefix)
		if !ok {
			continue
		}
		cfg, in := cfgs[machine]
		na, nd := len(r.Allowed), len(r.Declined)
		same := func(p kv) bool { v, has := cfg[p.Key]; return in && has && v == p.Value }
		r.Allowed = slices.DeleteFunc(r.Allowed, func(x stored) bool { return !same(x.kv) })
		r.Declined = slices.DeleteFunc(r.Declined, func(x kv) bool { return !same(x) })
		if len(r.Allowed) != na || len(r.Declined) != nd {
			changed = true
		}
		if len(r.Allowed) == 0 && len(r.Declined) == 0 {
			delete(s.recs, k)
		}
	}
	var err error
	if changed {
		err = s.saveLocked()
	}
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("incus-config: the allowances could not be saved", "environment", env, "error", err)
	}
	if changed {
		s.refresh(env)
	}
}

// MachineGone implements service.Service: what a person allowed does not outlive the machine (a machine made again under the name asks again).
func (s *Service) MachineGone(env, machine string) {
	s.mu.Lock()
	_, had := s.recs[recKey(env, machine)]
	delete(s.recs, recKey(env, machine))
	var err error
	if had {
		err = s.saveLocked()
	}
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("incus-config: the allowances could not be saved", "environment", env, "error", err)
	}
}

// EnvironmentGone implements service.Service.
func (s *Service) EnvironmentGone(env string) {
	s.mu.Lock()
	had := false
	for k := range s.recs {
		if strings.HasPrefix(k, env+"/") {
			delete(s.recs, k)
			had = true
		}
	}
	var err error
	if had {
		err = s.saveLocked()
	}
	s.mu.Unlock()
	if err != nil {
		s.log.Warn("incus-config: the allowances could not be saved", "environment", env, "error", err)
	}
}

// Allowlist is what the route shows.
func (s *Service) Allowlist() api.IncusConfigAllowlist {
	return api.IncusConfigAllowlist{Safe: api.IncusAllowRules(), Extra: append([]string{}, s.o.Extra...), Held: api.IncusHeldRules(),
		Never: api.IncusNeverKeys(), IsolatedNever: api.IncusIsolatedNeverKeys()}
}
