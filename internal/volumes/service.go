package volumes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/machine"
)

// Sources of a volume or a member.
const (
	SourcePerson      = "person"
	SourceVagrantfile = "vagrantfile"
)

const (
	requestsPerMin = 32
	fileVersion    = 1
	// emptyTicks is how many reconcile passes in a row must find an environment without machines before its volumes go on
	// the strength of the pass alone (a destroy tells the service at once and is trusted after one check).
	emptyTicks = 2
)

// Options configures a Service.
type Options struct {
	// Dir is the daemon's state directory: volumes.json goes there (0600). "" keeps nothing on disk (tests).
	Dir     string
	Storage Storage
	Host    Host
	Log     *slog.Logger
	// Every is the time between reconcile passes (default 15 s).
	Every time.Duration
	// Now is the clock (tests).
	Now func() time.Time
	// Changes is the change log, where every change of a volume is written, whoever makes it (nil: none is kept).
	Changes *changelog.Log
	// Retry is how long after a failed push to a machine's agent the next try is made (default 2 s, doubling to 15 s).
	Retry time.Duration
	// AskNonMembers: a machine's request for a volume it is not a member of becomes a request that a person answers (volumes.ask_nonmembers).
	AskNonMembers bool
	// AskHold is how long such a request waits (default api.VolumeAskHoldSeconds).
	AskHold time.Duration
	// MaxTotalBytes is the most that the sizes of all shared volumes may add up to (volumes.max_total_bytes); 0: no limit.
	MaxTotalBytes int64
	// Building says whether an operation that makes or starts machines (an `up`, a `resume`...) is running in the environment. The pass that
	// removes the volumes of an environment with no machine left waits for it: the machines of an `up` are not instances yet while the volumes
	// they are members of are made (found on a real Incus: two passes in a row removed the volumes under an `up` that was still creating its
	// first instance). Nil: none is.
	Building func(env string) bool
	// PluginActive says whether a plugin is enabled in an environment (internal/plugin). A person can't delete the volume that an enabled
	// plugin keeps its data in. Nil: no plugin is.
	PluginActive func(env, plugin string) bool
	// PluginDataGone is told, with the environment and the volume's name in Incus, after the volume that holds a plugin's data was deleted
	// (by the plugin's disable with delete_data, or with the environment: both go through here). The fake engine keeps the plugin's files in a
	// folder of its own and removes it then, as Incus removes the volume's files; the real engine needs nothing. Nil: nothing.
	PluginDataGone func(env, incusName string)
}

type memberRec struct {
	Machine string `json:"machine"`
	Path    string `json:"path,omitempty"`
	Access  string `json:"access"`
	Mount   string `json:"mount"`
	Owner   string `json:"owner,omitempty"`
	Mode    string `json:"mode,omitempty"`
	Source  string `json:"source"`
	// Boot is, for a member that a person allowed once (Source "request"), which start of the machine it was allowed in, as the machine's agent
	// said it. The grant ends when the machine's agent says another start, also when the daemon was down while the machine stopped and started.
	Boot string `json:"boot,omitempty"`
}

type mountRec struct {
	Machine string    `json:"machine"`
	Path    string    `json:"path,omitempty"`
	At      time.Time `json:"at"`
	By      string    `json:"by"`
}

type record struct {
	Name         string      `json:"name"`
	Kind         string      `json:"kind"`
	Source       string      `json:"source"`
	SizeBytes    int64       `json:"size_bytes"`
	SizeEnforced bool        `json:"size_enforced"`
	Pool         string      `json:"pool,omitempty"`
	Incus        string      `json:"incus"`
	Ready        bool        `json:"ready"`
	Reason       string      `json:"reason,omitempty"`
	CreatedAt    time.Time   `json:"created_at"`
	Members      []memberRec `json:"members,omitempty"`
	Mounts       []mountRec  `json:"mounts,omitempty"`
	// Generation counts the changes of a config or secret volume's files; Config holds a config volume's files (a secret's are in
	// volumes-secrets.json and nowhere else). SpecKeys are the keys the Vagrantfile declared last time, so that one it stops declaring goes.
	Generation int64             `json:"generation,omitempty"`
	Config     map[string][]byte `json:"config,omitempty"`
	SpecKeys   []string          `json:"spec_keys,omitempty"`
	// Snaps are a config volume's snapshots (snapshots.go); a shared volume's are Incus's, and SnapCount is how many of them there were
	// when the daemon last looked (each counts at the volume's size in volumes.max_total_bytes).
	Snaps     []snapRec `json:"snaps,omitempty"`
	SnapCount int       `json:"snap_count,omitempty"`
	// InitialMode is the octal mode that Incus gives the volume's root folder when it makes it (a plugin's share: EnsurePluginShare).
	InitialMode string `json:"initial_mode,omitempty"`
	// Skill, for a config volume that holds one skill of a plugin (skills.go), is the skill's name: the plugin is the volume's source. The volume's
	// path in a machine is the skills folder's (api.PluginSkillPath), not a path of a member's.
	Skill    string `json:"skill,omitempty"`
	deleting bool
}

type envRec struct {
	HadMachines bool `json:"had_machines,omitempty"`
	// Kept: the environment was removed and a person chose to keep its volumes. They stay recorded under its name (listed, deleted,
	// and given back to an environment of that name that is made again) and are not removed for want of machines.
	Kept    bool      `json:"kept,omitempty"`
	Volumes []*record `json:"volumes"`
	// Projected is what the agents of the machines hold files of (machine -> volumes), so that a file is taken away again when its
	// member goes, also when the machine was stopped at the time or the daemon was restarted.
	Projected map[string][]projectedRec `json:"projected,omitempty"`
	empty     int
}

// counted is how many of the environment's volumes count against api.MaxVolumesPerEnvironment: the volumes that hold a plugin's skills do not (the
// daemon makes them for a plugin, a person can't make or delete one, and a plugin with several skills would use up the limit).
func (e *envRec) counted() int {
	n := 0
	for _, v := range e.Volumes {
		if v.Skill == "" {
			n++
		}
	}
	return n
}

// projectedRec says that a machine's agent holds the files of a volume at a path.
type projectedRec struct {
	Volume string `json:"volume"`
	Path   string `json:"path"`
}

type fileData struct {
	Version      int                `json:"version"`
	Environments map[string]*envRec `json:"environments"`
}

// Service is the volume service. Create it with New; Start runs its reconcile loop.
type Service struct {
	o   Options
	log *slog.Logger

	// op orders the changes (they call Incus and the engine, which call back into the service for devices, and so must not hold mu).
	op sync.Mutex
	mu sync.Mutex
	d  fileData
	// secrets holds the values of secret volumes' files (files.go).
	secrets *secretStore
	// pj is the host's part that projects files into machines (project.go); nil: config and secret volumes are unsupported.
	pj Projecting
	// ms is what the service knows of each machine's agent, by env|machine (project.go).
	ms map[string]*machState
	// sessEnded: the agent's control session of this machine ("env|machine") ended since a person last allowed it something once. A machine
	// that stops and starts again within one pass of the reconcile loop is never seen stopped; its agent's session is the proof.
	sessEnded map[string]bool
	// subs are the channels that hear of a change (Subscribe).
	subMu sync.Mutex
	subs  map[chan struct{}]struct{}

	// attach is how each volume device stood on each machine at the last apply: env|machine -> device -> state.
	attach map[string]map[string]engine.VolumeAttach
	rate   map[string][]time.Time
	// kick wakes the reconcile loop.
	kick chan struct{}
	// asks are the machines' requests for volumes they are not members of (asks.go); askMu guards them.
	askMu  sync.Mutex
	asks   []*ask
	askSeq int
	denied map[string]time.Time
}

// New opens the service, reading volumes.json when it is there.
func New(o Options) (*Service, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Every <= 0 {
		o.Every = 15 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	s := &Service{o: o, log: o.Log, d: fileData{Version: fileVersion, Environments: map[string]*envRec{}},
		attach: map[string]map[string]engine.VolumeAttach{}, rate: map[string][]time.Time{}, kick: make(chan struct{}, 1),
		ms: map[string]*machState{}, sessEnded: map[string]bool{}, subs: map[chan struct{}]struct{}{}, denied: map[string]time.Time{}}
	if s.o.AskHold <= 0 {
		s.o.AskHold = api.VolumeAskHoldSeconds * time.Second
	}
	s.pj, _ = o.Host.(Projecting)
	sec, err := openSecrets(strings.TrimRight(o.Dir, "/"))
	if err != nil {
		return nil, err
	}
	s.secrets = sec
	if o.Dir != "" {
		// What an import was reading when the daemon stopped is of no use to anybody.
		_ = os.RemoveAll(filepath.Join(o.Dir, "volume-import"))
		b, err := os.ReadFile(s.path())
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return nil, err
		default:
			var f fileData
			if err := json.Unmarshal(b, &f); err != nil {
				_ = os.Rename(s.path(), s.path()+".damaged")
				return nil, fmt.Errorf("%s is damaged and was moved to %s.damaged", s.path(), s.path())
			}
			if f.Version > fileVersion {
				return nil, fmt.Errorf("%s is from a newer version of the daemon (version %d)", s.path(), f.Version)
			}
			if f.Environments != nil {
				s.d.Environments = f.Environments
			}
		}
	}
	return s, nil
}

func (s *Service) path() string { return filepath.Join(s.o.Dir, "volumes.json") }

// saveLocked writes the records (mu held).
func (s *Service) saveLocked() error {
	s.notify()
	if s.o.Dir == "" {
		return nil
	}
	b, err := json.MarshalIndent(s.d, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.o.Dir, 0o700); err != nil {
		return err
	}
	tmp := s.path() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path())
}

// Start runs the reconcile loop until ctx ends.
func (s *Service) Start(ctx context.Context) {
	if s.pj != nil {
		if ch := s.pj.Changes(ctx); ch != nil {
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case _, ok := <-ch:
						if !ok {
							return
						}
						s.wake()
					}
				}
			}()
		}
	}
	go func() {
		t := time.NewTicker(s.o.Every)
		defer t.Stop()
		s.Reconcile(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-s.kick:
			}
			s.Reconcile(ctx)
		}
	}()
}

func (s *Service) wake() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// --- The change log ---------------------------------------------------------------------

// note writes a change to the change log (internal/changelog): the volume, the machine and the path are names, never a secret's value.
// What a guest asked for is cleaned there. A request that came from a machine's agent is the machine's: `machine:<name>`.
func (s *Service) note(env, kind, vol, mach, p, by, outcome, detail string) {
	if by == "guest" {
		by = "machine:" + mach
	}
	var parts []string
	// The data volume of a plugin of the daemon is made and removed by the daemon for the plugin; "plugin:NAME" is the class of the
	// Vagrantfile's plugins in the change log, which a plugin of the daemon is not.
	if IsPluginData(by) {
		parts = append(parts, "for the plugin "+strings.TrimPrefix(by, "plugin:"))
		by = "daemon"
	}
	if p != "" {
		parts = append(parts, "at "+p)
	}
	if detail != "" {
		parts = append(parts, detail)
	}
	e := api.ChangeEntry{Time: s.o.Now().UTC(), Environment: env, Kind: api.ChangeVolume, Action: kind, Subject: vol, By: by, Outcome: outcome, Detail: strings.Join(parts, "; ")}
	if mach != "" {
		e.Machines = []string{mach}
	}
	s.o.Changes.Add(e)
}

// --- Lookups (mu held) ------------------------------------------------------------------------

func (s *Service) envLocked(env string, create bool) *envRec {
	e := s.d.Environments[env]
	if e == nil && create {
		e = &envRec{}
		s.d.Environments[env] = e
	}
	return e
}

func (s *Service) volLocked(env, name string) *record {
	e := s.d.Environments[env]
	if e == nil {
		return nil
	}
	for _, v := range e.Volumes {
		if strings.EqualFold(v.Name, name) && !v.deleting {
			return v
		}
	}
	return nil
}

// memberFor is the member that covers a machine: an exact name beats a pattern, and a pattern with more letters in it beats one with fewer.
func (r *record) memberFor(machine string) (memberRec, bool) {
	var best memberRec
	score := -1
	for _, m := range r.Members {
		if !api.MachinePatternMatch(m.Machine, machine) {
			continue
		}
		sc := 0
		if !api.IsMachinePattern(m.Machine) {
			sc = 1000
		} else {
			sc = len(strings.NewReplacer("*", "", "?", "").Replace(m.Machine))
		}
		if sc > score || sc == score && m.Machine < best.Machine {
			best, score = m, sc
		}
	}
	return best, score >= 0
}

func (r *record) mountFor(machine string) (mountRec, bool) {
	for _, m := range r.Mounts {
		if strings.EqualFold(m.Machine, machine) {
			return m, true
		}
	}
	return mountRec{}, false
}

// effective is how a volume stands on a machine by the records: whether it is mounted (member entry or dynamic mount), where, and how.
type effective struct {
	rec     *record
	member  memberRec
	path    string
	access  string
	mounted bool
	dynamic bool
	// explicit: the path was named (by the member or by a mount request), not the default.
	explicit bool
}

func (r *record) effectiveFor(machine string) (effective, bool) {
	m, ok := r.memberFor(machine)
	if !ok {
		return effective{}, false
	}
	e := effective{rec: r, member: m, path: m.Path, access: m.Access, mounted: m.Mount != string(api.MountOnDemand), explicit: m.Path != ""}
	if e.path == "" {
		e.path = api.DefaultVolumePath(r.Name)
	}
	if r.Skill != "" {
		e.path, e.explicit = api.PluginSkillPath(pluginOwner(r), r.Skill), true
	}
	if mr, ok := r.mountFor(machine); ok {
		e.mounted, e.dynamic = true, m.Mount == string(api.MountOnDemand)
		if mr.Path != "" {
			e.path, e.explicit = mr.Path, true
		}
	}
	return e, true
}

// effectiveAllLocked lists what an environment's volumes are on a machine, mounted or not, by volume name; two volumes at one path
// leave the later one out of the mounted ones (the answer says why in conflicts).
func (s *Service) effectiveAllLocked(env, machine string) (list []effective, dropped map[string]string) {
	e := s.d.Environments[env]
	if e == nil {
		return nil, nil
	}
	vols := slices.Clone(e.Volumes)
	slices.SortFunc(vols, func(a, b *record) int { return strings.Compare(a.Name, b.Name) })
	paths := map[string]string{}
	for _, v := range vols {
		if v.deleting {
			continue
		}
		ef, ok := v.effectiveFor(machine)
		if !ok {
			continue
		}
		if ef.mounted {
			if other, dup := paths[ef.path]; dup {
				if dropped == nil {
					dropped = map[string]string{}
				}
				dropped[v.Name] = fmt.Sprintf("it would be at %s, where volume %s is", ef.path, other)
				ef.mounted = false
			} else if len(paths) >= api.MaxMountsPerMachine {
				if dropped == nil {
					dropped = map[string]string{}
				}
				dropped[v.Name] = fmt.Sprintf("the machine has %d mounts already, the most there are", api.MaxMountsPerMachine)
				ef.mounted = false
			} else {
				paths[ef.path] = v.Name
			}
		}
		list = append(list, ef)
	}
	return list, dropped
}

// --- The engine's side (machine.VolumeProvider) -------------------------------------------------------------

var _ machine.VolumeProvider = (*Service)(nil)

// VolumeDevices implements machine.VolumeProvider.
func (s *Service) VolumeDevices(ctx context.Context, env, mach string) ([]machine.VolumeDevice, error) {
	s.mu.Lock()
	// The machine is being built (or looked at by the engine): how its volumes stand is read afresh next time.
	delete(s.attach, env+"|"+mach)
	list, _ := s.effectiveAllLocked(env, mach)
	var todo []*record
	var out []machine.VolumeDevice
	for _, ef := range list {
		if !ef.mounted || ef.rec.Kind != string(api.VolumeShared) {
			continue // config and secret volumes are no Incus objects: the agent projects them (project.go)
		}
		todo = append(todo, ef.rec)
	}
	s.mu.Unlock()
	for _, r := range todo {
		if err := s.ensure(ctx, env, r); err != nil {
			return nil, fmt.Errorf("volume %s: %w", r.Name, err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(todo) > 0 {
		if e := s.d.Environments[env]; e != nil && !e.HadMachines {
			e.HadMachines = true
			_ = s.saveLocked()
		}
	}
	list, _ = s.effectiveAllLocked(env, mach)
	for _, ef := range list {
		if ef.mounted && ef.rec.Ready && ef.rec.Kind == string(api.VolumeShared) {
			out = append(out, machine.VolumeDevice{Device: machine.VolumeDeviceName(ef.rec.Name), Volume: ef.rec.Name, Pool: ef.rec.Pool, Source: ef.rec.Incus,
				Path: ef.path, ReadOnly: ef.access == string(api.VolumeRO), Explicit: ef.explicit})
		}
	}
	return out, nil
}

// MachineGone implements machine.VolumeProvider.
func (s *Service) MachineGone(ctx context.Context, env, mach string) {
	s.mu.Lock()
	changed := false
	if e := s.d.Environments[env]; e != nil {
		for _, v := range e.Volumes {
			n := len(v.Mounts)
			v.Mounts = slices.DeleteFunc(v.Mounts, func(m mountRec) bool { return strings.EqualFold(m.Machine, mach) })
			changed = changed || len(v.Mounts) != n
		}
		if _, ok := e.Projected[mach]; ok {
			delete(e.Projected, mach) // the machine and its files are gone
			changed = true
		}
	}
	delete(s.attach, env+"|"+mach)
	if changed {
		_ = s.saveLocked()
	}
	s.mu.Unlock()
	s.dropMachState(env, mach)
	s.dropParameters(ctx, env, mach)
	s.wake()
	s.dropIfEmpty(ctx, env, 1)
}

// dropIfEmpty removes an environment's volumes when machines had been made in it and none exists now. ticks is how many
// consecutive observations of that it takes.
func (s *Service) dropIfEmpty(ctx context.Context, env string, ticks int) {
	s.mu.Lock()
	e := s.d.Environments[env]
	// A plugin's data does not go with the machines (plugins.md, decision 4): an environment that has only such volumes has nothing to remove.
	had := e != nil && e.HadMachines && slices.ContainsFunc(e.Volumes, func(v *record) bool { return !IsPluginData(v.Source) })
	s.mu.Unlock()
	if !had {
		return
	}
	ms, err := s.o.Host.Machines(ctx, env)
	if err != nil && !errors.Is(err, ErrNoEnvironment) {
		return // can't tell: nothing is concluded
	}
	s.mu.Lock()
	if e = s.d.Environments[env]; e == nil {
		s.mu.Unlock()
		return
	}
	if len(ms) > 0 {
		e.empty = 0
		s.mu.Unlock()
		return
	}
	e.empty++
	n := e.empty
	s.mu.Unlock()
	if n < ticks {
		return
	}
	if ticks > 1 && s.o.Building != nil && s.o.Building(env) {
		// the passes see no machine because the operation has not made one yet; a destroy (ticks 1) says so itself and is not held
		s.mu.Lock()
		if e = s.d.Environments[env]; e != nil {
			e.empty = 0
		}
		s.mu.Unlock()
		return
	}
	s.op.Lock()
	defer s.op.Unlock()
	s.removeEnvironment(ctx, env, "no machine of the environment is left", true)
}

// removeEnvironment deletes the volumes of an environment (op held). keepPlugin leaves the volumes that plugins keep their data in: the last
// machine going is no reason to remove them, and only the removal of the environment is.
func (s *Service) removeEnvironment(ctx context.Context, env, why string, keepPlugin bool) {
	s.removeVolumes(ctx, env, why, func(v *record) bool { return !(keepPlugin && IsPluginData(v.Source)) })
	s.mu.Lock()
	if e := s.d.Environments[env]; e != nil && len(e.Volumes) == 0 {
		delete(s.d.Environments, env)
	}
	for k := range s.attach {
		if strings.HasPrefix(k, env+"|") {
			delete(s.attach, k)
		}
	}
	_ = s.saveLocked()
	s.mu.Unlock()
	s.dropEnvStates(env)
	s.pruneSecrets()
}

// removeVolumes deletes the environment's volumes that pick selects, with their data (op held), and writes each to the change log. A plugin's
// data is logged as the plugin's (the entry says "for the plugin NAME"), so that the log of the removal of an environment shows what
// became of it. A volume that Incus can't delete stays recorded, and the log says why.
func (s *Service) removeVolumes(ctx context.Context, env, why string, pick func(*record) bool) {
	s.mu.Lock()
	e := s.d.Environments[env]
	var vols []*record
	if e != nil {
		for _, v := range e.Volumes {
			if pick(v) {
				vols = append(vols, v)
			}
		}
	}
	s.mu.Unlock()
	for _, v := range vols {
		by := "daemon"
		if IsPluginData(v.Source) {
			by = v.Source
		}
		if err := s.removeStorage(ctx, v); err != nil {
			s.note(env, "delete", v.Name, "", "", by, "failed", why+": "+err.Error())
			continue
		}
		s.mu.Lock()
		if e := s.d.Environments[env]; e != nil {
			e.Volumes = slices.DeleteFunc(e.Volumes, func(x *record) bool { return x == v })
		}
		s.mu.Unlock()
		s.pluginDataGone(env, v)
		s.note(env, "delete", v.Name, "", "", by, "ok", why)
	}
}

// ForgetEnvironment removes everything of an environment that was deleted.
func (s *Service) ForgetEnvironment(ctx context.Context, env string) {
	s.op.Lock()
	defer s.op.Unlock()
	s.endEnvAsks(env)
	s.removeEnvironment(ctx, env, "the environment was deleted", false)
}

// KeepEnvironment is told that an environment was deleted and its volumes are to stay: they remain under the environment's name, are
// not removed for want of machines, and belong to the environment of that name again when one is made. Dynamic mounts and what the
// machines held are gone with the machines; members stay, so that a machine of the same name has them again. What plugins keep in their
// volumes is not kept: it is deleted first, whatever the person said about their own volumes.
func (s *Service) KeepEnvironment(ctx context.Context, env string) {
	s.op.Lock()
	defer s.op.Unlock()
	s.endEnvAsks(env)
	// What a plugin keeps in its volume is not the person's to keep (the owner, 2026-12-27): it goes with the environment, whatever the person
	// said about their own volumes. The plugin's container is gone by now (the handler removes it first), so Incus lets the volume go.
	s.removeVolumes(ctx, env, "the environment was removed: the plugin's data was deleted with it", func(v *record) bool { return IsPluginData(v.Source) })
	s.mu.Lock()
	e := s.d.Environments[env]
	if e == nil {
		s.mu.Unlock()
		return
	}
	if len(e.Volumes) == 0 {
		delete(s.d.Environments, env) // nothing of the person's was left to keep
		_ = s.saveLocked()
		s.mu.Unlock()
		s.dropEnvStates(env)
		return
	}
	e.Kept, e.HadMachines, e.empty = true, false, 0
	e.Projected = nil
	n := len(e.Volumes)
	for _, v := range e.Volumes {
		v.Mounts = nil
	}
	for k := range s.attach {
		if strings.HasPrefix(k, env+"|") {
			delete(s.attach, k)
		}
	}
	_ = s.saveLocked()
	s.mu.Unlock()
	s.dropEnvStates(env)
	s.note(env, "keep", "", "", "", SourcePerson, "ok", fmt.Sprintf("the environment was removed; %d volume(s) kept", n))
	s.wake()
}

// checkKept is checkEnvironment for the calls that only look at a volume or delete it: an environment that was removed with its
// volumes kept still has them, with no machines.
func (s *Service) checkKept(ctx context.Context, env string) ([]MachineInfo, error) {
	ms, err := s.checkEnvironment(ctx, env)
	if err == nil {
		s.unkeep(env)
		return ms, nil
	}
	s.mu.Lock()
	kept := false
	if e := s.d.Environments[env]; e != nil && e.Kept {
		kept = true
	}
	s.mu.Unlock()
	var ee *engine.Error
	if kept && errors.As(err, &ee) && ee.Kind == engine.KindNotFound {
		return nil, nil
	}
	return ms, err
}

// unkeep ends the kept state of an environment that exists again.
func (s *Service) unkeep(env string) {
	s.mu.Lock()
	if e := s.d.Environments[env]; e != nil && e.Kept {
		e.Kept = false
		_ = s.saveLocked()
	}
	s.mu.Unlock()
}

// --- Incus objects ----------------------------------------------------------------------------------

// ensure makes the Incus volume of a record when it is not there, and marks the record ready.
func (s *Service) ensure(ctx context.Context, env string, r *record) error {
	s.mu.Lock()
	if r.Kind != string(api.VolumeShared) {
		r.Ready, r.SizeEnforced = true, true // files the daemon holds: there is no Incus object to make
		s.mu.Unlock()
		return nil
	}
	if r.Ready && r.Pool != "" {
		s.mu.Unlock()
		return nil
	}
	size, name, pool := r.SizeBytes, r.Incus, r.Pool
	s.mu.Unlock()
	if pool == "" {
		var err error
		if pool, err = s.o.Storage.Pool(ctx); err != nil {
			return s.pending(r, err)
		}
	}
	labels := map[string]string{LabelManaged: "true", LabelEnvironment: env, LabelVolume: r.Name}
	if r.InitialMode != "" {
		labels[LabelInitialMode] = r.InitialMode
	}
	enforced, err := s.o.Storage.Ensure(ctx, pool, name, size, labels)
	if err != nil {
		if errors.Is(err, ErrForeign) {
			return conflict(api.CodeVolumeForeign, "an Incus volume named %s exists that this daemon did not make; it is left alone", name)
		}
		return s.pending(r, err)
	}
	s.mu.Lock()
	r.Pool, r.Ready, r.Reason, r.SizeEnforced = pool, true, "", enforced
	_ = s.saveLocked()
	s.mu.Unlock()
	return nil
}

func (s *Service) pending(r *record, err error) error {
	s.mu.Lock()
	r.Ready, r.Reason = false, err.Error()
	s.mu.Unlock()
	return engine.Unavailable("%s", err.Error())
}

// removeStorage removes the Incus volume of a record (ours, by its labels, which Storage.Remove checks).
func (s *Service) removeStorage(ctx context.Context, r *record) error {
	s.mu.Lock()
	pool, name := r.Pool, r.Incus
	s.mu.Unlock()
	if pool == "" {
		return nil // never made
	}
	if err := s.o.Storage.Remove(ctx, pool, name); err != nil {
		switch {
		case errors.Is(err, ErrInUse):
			return conflict(api.CodeVolumeInUse, "an instance that this daemon does not manage has volume %s; detach it there first", name)
		case errors.Is(err, ErrForeign):
			return nil // not ours: it is not ours to remove, and the record goes
		}
		return err
	}
	return nil
}
