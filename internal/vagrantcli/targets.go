package vagrantcli

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"regexp"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// targetMode says which machines a command takes when none is named.
type targetMode int

const (
	// allMachines: every machine (halt, destroy, status...).
	allMachines targetMode = iota
	// autostartMachines: the machines that start with a plain `up`.
	autostartMachines
	// oneMachine: the primary machine, or the only one; several need a name.
	oneMachine
)

// targetSpec is what a command asks of target resolution.
type targetSpec struct {
	mode targetMode
	// sendsSpec: the command sends the spec to the daemon, so the Vagrantfile
	// must be good. Other commands go on with what the daemon knows when it
	// isn't.
	sendsSpec bool
	// creates: the command may make the environment (up).
	creates bool
	// needsIncus: the command changes things, so Incus must be ready.
	needsIncus bool
	// noMachines: the command takes no machine names.
	noMachines bool
}

// machineInfo is one machine, from the Vagrantfile and the daemon.
type machineInfo struct {
	Name      string
	Primary   bool
	Autostart bool
	InConfig  bool
	State     api.MachineState
	Server    *api.Machine // nil when the daemon doesn't know it
}

func (m machineInfo) created() bool { return m.State != api.StateNotCreated && m.State != "" }

// targetSet is the result of resolving a command's machine arguments.
type targetSet struct {
	Env      string
	EnvKnown bool
	Proj     *project
	Cfg      *vagrantfile.Config // nil when not available (or by ID)
	ByID     bool
	All      []machineInfo
	Selected []machineInfo
	Explicit bool // the user named machines
}

// windows says whether the Vagrantfile declares the machine a Windows guest
// (config.vm.guest = :windows). The daemon decides what it really is from its
// image; this only picks what the CLI says and does for it.
func (t *targetSet) windows(name string) bool {
	if t.Cfg == nil {
		return false
	}
	for _, m := range t.Cfg.Machines {
		if m.Name == name {
			return m.Guest == "windows"
		}
	}
	return false
}

func (t *targetSet) names() []string {
	out := make([]string, len(t.Selected))
	for i, m := range t.Selected {
		out[i] = m.Name
	}
	return out
}

func (t *targetSet) find(name string) *machineInfo {
	for i := range t.All {
		if t.All[i].Name == name {
			return &t.All[i]
		}
	}
	return nil
}

// machineID is the short ID that global-status shows for a machine.
func machineID(env, machine string) string {
	sum := sha1.Sum([]byte(env + "\x00" + machine))
	return hex.EncodeToString(sum[:])[:7]
}

type globalEntry struct {
	Env     api.Environment
	Machine api.Machine
	ID      string
}

// globalIndex lists every machine the daemon knows, with its ID.
func (s *session) globalIndex(ctx context.Context) ([]globalEntry, error) {
	envs, err := s.cl.ListEnvironments(ctx)
	if err != nil {
		return nil, err
	}
	var out []globalEntry
	for _, e := range envs {
		for _, m := range e.Machines {
			out = append(out, globalEntry{Env: e, Machine: m, ID: machineID(string(e.Name), string(m.Name))})
		}
	}
	return out, nil
}

func (s *session) noProjectError() error {
	return failf("No Vagrantfile was found here or in the folders above, and no machine ID was given. Run `%s init` to make one, or take an ID from `%s global-status`.", s.a.Prog, s.a.Prog)
}

// targets resolves the machine arguments of a command.
func (s *session) targets(spec targetSpec, args []string) (*targetSet, error) {
	if spec.noMachines && len(args) > 0 {
		return nil, usagef("this command takes no machine names")
	}
	if err := s.daemon(spec.needsIncus); err != nil {
		return nil, err
	}
	ctx := s.ctx
	ts := &targetSet{Explicit: len(args) > 0}

	proj, perr := s.project()
	if perr != nil && !errors.Is(perr, errNoVagrantfile) {
		return nil, perr
	}
	if proj != nil {
		ts.Proj = proj
		cfg, err := s.config(spec.sendsSpec)
		if err != nil {
			if spec.sendsSpec {
				return nil, err
			}
			s.ui.Warn("", s.explain(err)+"\nGoing on with what the daemon knows.")
			cfg = nil
		}
		ts.Cfg = cfg
		if spec.creates {
			if ts.Env, ts.EnvKnown, err = s.ensureEnv(ctx, proj); err != nil {
				return nil, err
			}
		} else if ts.Env, ts.EnvKnown, err = s.lookupEnv(ctx, proj); err != nil {
			return nil, err
		}
	}

	var env api.Environment
	if ts.EnvKnown {
		var err error
		if env, err = s.cl.GetEnvironment(ctx, ts.Env); err != nil {
			return nil, err
		}
	}
	ts.All = mergeMachines(ts.Cfg, env)

	names, byID, err := s.resolveNames(ts, args)
	if err != nil {
		return nil, err
	}
	if byID != nil {
		// A machine ID reaches machines of any folder: the daemon's own record
		// of that environment is all there is.
		e, err := s.cl.GetEnvironment(ctx, string(byID.Env.Name))
		if err != nil {
			return nil, err
		}
		ts.ByID, ts.Env, ts.EnvKnown, ts.Cfg, ts.Proj = true, string(e.Name), true, nil, nil
		ts.All = mergeMachines(nil, e)
		names = []string{string(byID.Machine.Name)}
	}
	if ts.Proj == nil && !ts.ByID {
		return nil, s.noProjectError()
	}
	if err := s.pick(ts, names, spec); err != nil {
		return nil, err
	}
	return ts, nil
}

// mergeMachines lists the Vagrantfile's machines in order with the daemon's
// state, then the machines only the daemon has (no longer in the Vagrantfile).
func mergeMachines(cfg *vagrantfile.Config, env api.Environment) []machineInfo {
	have := map[string]*api.Machine{}
	for i := range env.Machines {
		have[string(env.Machines[i].Name)] = &env.Machines[i]
	}
	var out []machineInfo
	seen := map[string]bool{}
	if cfg != nil {
		for _, m := range cfg.Machines {
			mi := machineInfo{Name: m.Name, Primary: m.Primary, Autostart: m.Autostart, InConfig: true, State: api.StateNotCreated}
			if sm := have[m.Name]; sm != nil {
				mi.State, mi.Server = sm.State, sm
			}
			out = append(out, mi)
			seen[m.Name] = true
		}
	}
	for _, m := range env.Machines {
		if seen[string(m.Name)] {
			continue
		}
		sm := m
		out = append(out, machineInfo{Name: string(m.Name), Autostart: m.Autostart, InConfig: cfg == nil && !m.Orphaned, State: m.State, Server: &sm})
	}
	return out
}

var regexArg = regexp.MustCompile(`^/(.+)/$`)

// resolveNames turns the arguments into machine names. An argument can be a
// name, a /regular expression/ matched against the names, or a machine ID
// from global-status (or the start of one). A name wins over an ID.
func (s *session) resolveNames(ts *targetSet, args []string) (names []string, byID *globalEntry, err error) {
	var idx []globalEntry
	for _, a := range args {
		if m := ts.find(a); m != nil {
			names = append(names, a)
			continue
		}
		if m := regexArg.FindStringSubmatch(a); m != nil {
			re, rerr := regexp.Compile(m[1])
			if rerr != nil {
				return nil, nil, usagef("the pattern %s isn't a valid regular expression: %v", a, rerr)
			}
			n := 0
			for _, mi := range ts.All {
				if re.MatchString(mi.Name) {
					names = append(names, mi.Name)
					n++
				}
			}
			if n == 0 {
				return nil, nil, failf("No machine matches %s. Machines here: %s.", a, s.nameList(ts))
			}
			continue
		}
		if idx == nil {
			if idx, err = s.globalIndex(s.ctx); err != nil {
				return nil, nil, err
			}
		}
		var hits []globalEntry
		for _, g := range idx {
			if strings.HasPrefix(g.ID, strings.ToLower(a)) && len(a) >= 3 {
				hits = append(hits, g)
			}
		}
		switch {
		case len(hits) == 1:
			if byID != nil && byID.ID != hits[0].ID {
				return nil, nil, failf("Give one machine ID at a time, or machine names of one folder.")
			}
			if len(names) > 0 && byID == nil {
				return nil, nil, failf("Machine IDs and names can't be mixed.")
			}
			byID = &hits[0]
		case len(hits) > 1:
			return nil, nil, failf("The ID %q matches several machines; give more of it. See `%s global-status`.", a, s.a.Prog)
		default:
			if len(ts.All) == 0 && ts.Proj == nil {
				return nil, nil, failf("No machine has the ID %q. See `%s global-status`.", a, s.a.Prog)
			}
			return nil, nil, failf("There is no machine named %q here, and no machine has that ID. Machines here: %s.", a, s.nameList(ts))
		}
	}
	if byID != nil && len(names) > 0 {
		return nil, nil, failf("Machine IDs and names can't be mixed.")
	}
	return dedupe(names), byID, nil
}

func (s *session) nameList(ts *targetSet) string {
	if len(ts.All) == 0 {
		return "(none)"
	}
	var n []string
	for _, m := range ts.All {
		n = append(n, m.Name)
	}
	return strings.Join(n, ", ")
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// pick chooses the machines: the named ones, or the default for the mode.
func (s *session) pick(ts *targetSet, names []string, spec targetSpec) error {
	if len(names) > 0 {
		for _, n := range names {
			ts.Selected = append(ts.Selected, *ts.find(n))
		}
		if spec.mode == oneMachine && len(ts.Selected) > 1 {
			return failf("This command works on one machine; %d were named.", len(ts.Selected))
		}
		return nil
	}
	switch spec.mode {
	case oneMachine:
		var primary []machineInfo
		for _, m := range ts.All {
			if m.Primary {
				primary = append(primary, m)
			}
		}
		switch {
		case len(ts.All) == 1:
			ts.Selected = ts.All
		case len(primary) == 1:
			ts.Selected = primary
		case len(ts.All) == 0:
			return failf("This environment has no machines.")
		default:
			return failf("This environment has several machines and none is marked primary, so name one: %s.", s.nameList(ts))
		}
	case autostartMachines:
		for _, m := range ts.All {
			if m.InConfig && m.Autostart {
				ts.Selected = append(ts.Selected, m)
			}
		}
	default:
		ts.Selected = ts.All
		if spec.sendsSpec {
			ts.Selected = nil
			for _, m := range ts.All {
				if m.InConfig {
					ts.Selected = append(ts.Selected, m)
				}
			}
		}
	}
	return nil
}

// sortedKeys returns a map's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
