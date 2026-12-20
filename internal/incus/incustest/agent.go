package incustest

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lxc/incus/v7/shared/api"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/journal/journaltest"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

// World is the inside of the machines: what the guest agents hold. It lives
// apart from the daemon so a test can restart the daemon (a new engine on the
// same World) and find jobs still running, as they would be in real guests.
//
// Jobs run a tiny script language, one command per line:
//
//	echo TEXT       write TEXT and a newline to stdout
//	err TEXT        the same to stderr
//	chunks TEXT     write TEXT to stdout one byte per event
//	env NAME        write the value of an environment variable
//	sleep DURATION  wait
//	wait GATE       wait until the test calls Open(GATE)
//	fail TEXT       end as a job the agent could not run, with TEXT as the error
//	exit N          end with status N
type World struct {
	oldKeymaps bool
	oldLaunch  bool // the agents predate programs started on the console
	// oldWinCommand: the Windows agents don't check whose session a command starts in.
	oldWinCommand bool
	// oldWinArrange: the Windows agents can't move or resize windows.
	oldWinArrange bool
	// licenses: per instance, what a Windows guest says of its licence.
	licenses map[string]*agentapi.License
	// oldClipboard: the agents (Linux, Windows) can't do the clipboard.
	oldClipboard, oldWinClipboard bool
	// oldHosts: the Linux agents don't write the names of peers (net-hosts/1).
	oldHosts bool
	// oldGateway: the agents don't set a default route or resolvers (net-gateway/1).
	oldGateway bool
	// oldPeersRouted: the agents take no peer route (net-peers-routed/1).
	oldPeersRouted bool
	// oldEgress: the agents have no proxy (egress/1).
	oldEgress bool
	// oldEgressListen: the agents don't know the listen-only proxy a plugin's container has (egress-listen/1).
	oldEgressListen bool
	// oldEgressCA: the agents don't put a CA in the trust store (egress-ca/1).
	oldEgressCA bool
	// oldSSHAgent: the agents make no ssh-agent sockets (ssh-agent/1).
	oldSSHAgent bool
	// oldRelay: the agents make no relays (relay/1).
	oldRelay bool
	// oldVolumes: the agents project no volumes (volumes/1).
	oldVolumes bool
	// oldResolver: the agents have no resolver (resolver/1).
	oldResolver bool
	// elevated: per instance, the application ids whose windows belong to a
	// program with more rights than the agent (a Windows agent refuses them).
	elevated     map[string][]string
	seats        map[string]screentest.ConsoleSeat
	launched     map[string][]agentapi.DesktopOpen
	desktopOpens map[string][]agentapi.DesktopOpen // what the agents were asked on their desktops
	inc          *Fake

	mu     sync.Mutex
	guests map[string]*guest
	shells []*fakeShell
	// journals are the machines' fake journals (logs.go); logStreams the streams of logs.
	journals   map[string]*journaltest.Journal
	logStreams []*fakeLogs
	// OTLP (otlp.go)
	otlpStreams   []*fakeOTLP
	oldOTLP       bool
	otlpPortTaken map[string]bool
	// OBI (obi.go)
	obiStreams []*fakeOBI
	oldOBI     bool
	obiScripts map[string]OBIScript
	obiHeld    map[string]string // instance -> the SHA-256 of the program the agent keeps (its cache)
	obiOpens   map[string][]agentapi.OBIOpen
	obiBytes   map[string]int64 // instance -> bytes of program received, in all
	// the SSH watch (sshwatch.go)
	sshStreams  []*fakeSSHWatch
	sshServers  map[string]agentapi.SSHState
	oldSSHWatch bool
	// the service target (lifecycle.go)
	services       map[string]*svcInstance
	serviceStreams []*fakeService
	oldService     bool
	// oldApply: the agents have lifecycle/1 and not lifecycle-apply/1 (they can't restart an application or say what is pending).
	oldApply  bool
	noJournal map[string]bool
	oldLogs   bool
	gates     map[string]chan struct{}
	noSSH     bool
	staleNet  bool
	taken     map[int]string // uid -> user, ids the image already uses
	moved     map[string]int
	movable   map[int]bool // of those, the ones an ordinary account has and nothing runs as
	notRdy    string
	// noFolderDriver: Windows agents find no virtiofs.exe.
	noFolderDriver bool
	starts         map[string]int
	files          map[string][]PutFile
	paths          map[string]map[string]string // instance -> path -> "file" or "dir": what uploads made
	ensures        map[string]int
	rollbacks      map[string]int
	ensureErr      error
	release        string // the Linux agent this daemon carries, when it isn't the first
	deskConns      atomic.Int64
}

// PutFile records one PutFiles call.
type PutFile struct {
	Query agentapi.FilesQuery
	Tar   []byte
}

type guest struct {
	installed bool
	// hash is the SHA-256 of the agent that runs (the file and the process
	// are one thing here; the real agent's upgrade makes them one too).
	hash string
	// file is the hash of the file at the install path when somebody replaced
	// it under the running agent ("" while it is the running program).
	file string
	// installs counts the times Ensure put the daemon's agent in place.
	installs int
	boots    int
	users    map[string]*agentapi.UserStatus
	network  agentapi.NetworkConfig
	shares   []agentapi.Share
	jobs     map[string]*job
	nextUID  int
	// staleNet: the agent holds network settings for an interface this
	// machine doesn't have, until the machine's own are set.
	staleNet bool
	// desktop is the running desktop, which a reboot ends.
	desktop *desktopState
	// deskOn is "enabled": the first start sets it, stopping clears it, and
	// while it is set the agent starts the desktop again (as at boot) with
	// the last parameters. noDBus: the image has no D-Bus daemon.
	deskOn bool
	last   desktopState
	noDBus bool
	// lastKeymap is the layout the desktop had when it last ran.
	lastKeymap string
	// signin is the password and automatic sign-in of a Windows machine's account (signin.go).
	signin *signInState
	// signedIn: somebody is signed in on a Windows machine's console: automatic sign-in was on at its last boot.
	signedIn bool
	// egress is the proxy the agent was told to run, and the guest end of its control session (egress.go).
	egress *egressState
	// resolver is the configuration the agent's resolver was given (resolver.go).
	resolver *resolverState
	// egressCA is the inspection CA certificate the agent put in the trust store, egressEnvCA the environment CA's (egress_ca.go).
	egressCA    *agentapi.EgressCAConfig
	egressEnvCA *agentapi.EgressCAConfig
	// sshAgent is what the agent holds of ssh-agent forwarding: its sockets and the guest end of the control session (sshagent.go).
	sshAgent *sshAgentState
	// relays is what the agent holds of each relay: whether its socket was asked for and the guest end of the control session (relay.go).
	relays map[string]*relayState
	// vol is what the agent holds of volumes: the projections and the guest end of the control session (volagent.go).
	vol *volAgentState
}

// NewWorld returns an empty world over fake Incus inc.
func NewWorld(inc *Fake) *World {
	return &World{inc: inc, guests: map[string]*guest{}, gates: map[string]chan struct{}{}, taken: map[int]string{}, movable: map[int]bool{}, moved: map[string]int{},
		starts: map[string]int{}, files: map[string][]PutFile{}, paths: map[string]map[string]string{}, ensures: map[string]int{}}
}

// StaleNetwork makes the guests created from now on start with network
// settings for an interface that isn't there, as a machine made from a
// packaged box does.
func (w *World) StaleNetwork(v bool) { w.mu.Lock(); w.staleNet = v; w.mu.Unlock() }

// OldKeymaps makes the agents the ones before the keyboard layouts: they know
// us and jp only and don't say CapKeymaps.
func (w *World) OldKeymaps(v bool) { w.mu.Lock(); w.oldKeymaps = v; w.mu.Unlock() }

// OldConsoleLaunch makes the agents the ones before programs could be started
// on the machine's screen: they don't say CapConsoleLaunch.
func (w *World) OldConsoleLaunch(v bool) { w.mu.Lock(); w.oldLaunch = v; w.mu.Unlock() }

// OldWindowsCommandUser makes the Windows agents the ones that predate the
// check of whose session a command starts in: they don't say CapCommandUser.
func (w *World) OldWindowsCommandUser(v bool) { w.mu.Lock(); w.oldWinCommand = v; w.mu.Unlock() }

// OldWindowsArrange makes the Windows agents the ones that can't move or
// resize windows: they don't say CapWindowArrange.
func (w *World) OldWindowsArrange(v bool) { w.mu.Lock(); w.oldWinArrange = v; w.mu.Unlock() }

// OldClipboard makes the Linux agents the ones before the clipboard tool: they
// don't say CapClipboard.
func (w *World) OldClipboard(v bool) { w.mu.Lock(); w.oldClipboard = v; w.mu.Unlock() }

// OldHosts makes the Linux agents lack net-hosts/1: they answer a request with hosts or isolated as an agent that doesn't know
// the fields would, by ignoring them, which the host must have seen coming from the capabilities.
func (w *World) OldHosts(v bool) { w.mu.Lock(); w.oldHosts = v; w.mu.Unlock() }

// OldGateway makes the agents (Linux and Windows) lack net-gateway/1: they answer a request with a gateway or dns as an agent
// that doesn't know the fields would, by ignoring them, which the host must have seen coming from the capabilities.
func (w *World) OldGateway(v bool) { w.mu.Lock(); w.oldGateway = v; w.mu.Unlock() }

// OldPeersRouted makes the agents (Linux and Windows) lack net-peers-routed/1: they answer a request with a peer route as an agent that
// doesn't know the field would, by ignoring it, which the host must have seen coming from the capabilities.
func (w *World) OldPeersRouted(v bool) { w.mu.Lock(); w.oldPeersRouted = v; w.mu.Unlock() }

// SetOldGateway is OldGateway.
func (w *World) SetOldGateway(v bool) { w.OldGateway(v) }

// OldEgressCA makes the agents of this world ones that can't put a CA in a trust store.
func (w *World) OldEgressCA(v bool) { w.mu.Lock(); w.oldEgressCA = v; w.mu.Unlock() }

// OldEgressListen makes the Linux agents of this world ones that do not know the listen-only proxy of a plugin's container.
func (w *World) OldEgressListen(v bool) { w.mu.Lock(); w.oldEgressListen = v; w.mu.Unlock() }

// OldEgress makes the Linux agents of this world ones that have no proxy.
func (w *World) OldEgress(v bool) { w.mu.Lock(); w.oldEgress = v; w.mu.Unlock() }

// OldWindowsClipboard makes the Windows agents the ones that can't do the
// clipboard: they don't say CapClipboardWindows.
func (w *World) OldWindowsClipboard(v bool) { w.mu.Lock(); w.oldWinClipboard = v; w.mu.Unlock() }

// ElevateWindows makes the windows of the given application ids on a Windows
// instance belong to elevated programs, which its agent refuses to arrange
// (as the system refuses a program of lower integrity).
func (w *World) ElevateWindows(instance string, appIDs ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.elevated == nil {
		w.elevated = map[string][]string{}
	}
	w.elevated[instance] = appIDs
}

// SetConsoleSeat says who is signed in on a machine's console and whether a
// program can start there (see screentest.ConsoleSeat).
func (w *World) SetConsoleSeat(instance string, seat screentest.ConsoleSeat) {
	w.mu.Lock()
	if w.seats == nil {
		w.seats = map[string]screentest.ConsoleSeat{}
	}
	w.seats[instance] = seat
	w.mu.Unlock()
}

// DesktopOpens is what a machine's agent was asked to open on its desktop (the
// requests as it received them), in order.
func (w *World) DesktopOpens(instance string) []agentapi.DesktopOpen {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]agentapi.DesktopOpen(nil), w.desktopOpens[instance]...)
}

// ConsoleLaunched is what was started on a machine's console, in order.
func (w *World) ConsoleLaunched(instance string) []agentapi.DesktopOpen {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]agentapi.DesktopOpen(nil), w.launched[instance]...)
}

// TakeUID marks a uid as used by an existing account in every image.
func (w *World) TakeUID(uid int, user string) { w.mu.Lock(); w.taken[uid] = user; w.mu.Unlock() }

// TakeMovableUID marks a uid as used by an ordinary account of the image that
// nothing runs as, which a request with TakeIDs may move to another uid, as the
// real agent does.
func (w *World) TakeMovableUID(uid int, user string) {
	w.mu.Lock()
	w.taken[uid], w.movable[uid] = user, true
	w.mu.Unlock()
}

// Moved returns the uid an image account was moved to, or 0.
func (w *World) Moved(user string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.moved[user]
}

// NotReady makes Ready report not ready with the given problem; "" clears it.
func (w *World) NotReady(problem string) { w.mu.Lock(); w.notRdy = problem; w.mu.Unlock() }

// FailEnsure makes Ensure fail with err until cleared with nil.
func (w *World) FailEnsure(err error) { w.mu.Lock(); w.ensureErr = err; w.mu.Unlock() }

// Open releases everything waiting on a gate, now and later.
func (w *World) Open(gate string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.gateLocked(gate)
	select {
	case <-c:
	default:
		close(c)
	}
}

func (w *World) gateLocked(g string) chan struct{} {
	c := w.gates[g]
	if c == nil {
		c = make(chan struct{})
		w.gates[g] = c
	}
	return c
}

// Starts returns how many times a job really ran (not counting idempotent
// repeats of StartJob).
func (w *World) Starts(jobID string) int { w.mu.Lock(); defer w.mu.Unlock(); return w.starts[jobID] }

// AllStarts returns how many times each job ever really ran, including jobs
// the daemon has since removed.
func (w *World) AllStarts() map[string]int {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]int, len(w.starts))
	for k, v := range w.starts {
		out[k] = v
	}
	return out
}

// StartedJobs lists every job id that ran, with its script.
func (w *World) StartedJobs() map[string]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]string{}
	for _, g := range w.guests {
		for id, j := range g.jobs {
			out[id] = j.spec.Script + strings.Join(j.spec.Argv, " ")
		}
	}
	return out
}

// JobSpec returns the spec a job was started with.
func (w *World) JobSpec(instance, id string) (agentapi.JobSpec, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.jobs[id] != nil {
		return g.jobs[id].spec, true
	}
	return agentapi.JobSpec{}, false
}

// Files returns the PutFiles calls of an instance.
func (w *World) Files(instance string) []PutFile {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]PutFile(nil), w.files[instance]...)
}

// FilesTo returns the PutFiles calls of every instance (the ones that are gone too) that put files at dest: what a build put in the image.
func (w *World) FilesTo(dest string) []PutFile {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []PutFile
	for _, fs := range w.files {
		for _, f := range fs {
			if f.Query.Dest == dest {
				out = append(out, f)
			}
		}
	}
	return out
}

// Network returns the last network configuration an instance's agent got.
func (w *World) Network(instance string) agentapi.NetworkConfig {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil {
		return g.network
	}
	return agentapi.NetworkConfig{}
}

// User returns an account the agent created.
func (w *World) User(instance, name string) (agentapi.UserStatus, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil && g.users[name] != nil {
		return *g.users[name], true
	}
	return agentapi.UserStatus{}, false
}

// Ensures counts Ensure calls for an instance.
func (w *World) Ensures(instance string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ensures[instance]
}

// Provider returns the daemon's view of the agents.
func (w *World) Provider() incus.AgentProvider { return &provider{w: w} }

type provider struct{ w *World }

// guestFor returns the guest of a running instance, noticing reboots: jobs
// that were running are lost then, as in a real guest.
func (w *World) guestFor(name string) (*guest, error) {
	inst, ok := w.inc.Instance(name)
	if !ok {
		return nil, incus.Errorf(404, "Instance %q not found", name)
	}
	if inst.StatusCode != api.Running {
		return nil, incus.Errorf(400, "Instance is not running")
	}
	boots := w.inc.Boots(name)
	w.mu.Lock()
	defer w.mu.Unlock()
	g := w.guests[name]
	if g == nil {
		g = &guest{users: map[string]*agentapi.UserStatus{}, jobs: map[string]*job{}, nextUID: 1000, staleNet: w.staleNet}
		w.guests[name] = g
	}
	if g.boots != boots {
		g.boots = boots
		g.signedIn = g.signin != nil && g.signin.autoOn
		for _, j := range g.jobs {
			j.lose()
		}
		g.endDesktop()
		g.endEgressSession()
		g.endSSHAgent()
		g.endRelays()
		g.endVolumes(true)
	}
	return g, nil
}

func (p *provider) Ensure(ctx context.Context, instance string) (incus.Agent, *host.EnsureResult, error) {
	p.w.mu.Lock()
	p.w.ensures[instance]++
	err := p.w.ensureErr
	p.w.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	// A VM that hasn't booted yet fails exec like the real thing.
	if _, err := p.w.inc.Exec(ctx, instance, incus.ExecSpec{Argv: []string{"true"}}, incus.ExecIO{}); err != nil {
		return nil, nil, err
	}
	g, err := p.w.guestFor(instance)
	if err != nil {
		return nil, nil, err
	}
	// What host.Manager.Ensure does: an agent that isn't the daemon's own is
	// replaced, unless jobs run (they would be cut short on some systems), when
	// the replacing is left for later and Deferred says so.
	want, _ := p.EmbeddedHashFor(agentapi.GuestOSOfConfig(p.w.expandedConfig(instance)))
	p.w.mu.Lock()
	defer p.w.mu.Unlock()
	res := &host.EnsureResult{}
	if n := p.w.rollbacks[instance]; n > 0 && g.installed && (g.hash != want || g.file != "" && g.file != want) && p.w.runningJobsLocked(g) == 0 {
		// The new agent was written, did not answer, and the guest put the previous one back.
		p.w.rollbacks[instance] = n - 1
		return nil, nil, fmt.Errorf("%w: the new agent did not answer within the limit", host.ErrRolledBack)
	}
	switch {
	case !g.installed || g.hash != want && p.w.runningJobsLocked(g) == 0 || g.file != "" && g.file != want && p.w.runningJobsLocked(g) == 0:
		res.Installed = true
		g.installed, g.hash, g.file = true, want, ""
		g.installs++
	case g.hash != want || g.file != "" && g.file != want:
		res.Deferred = true
	}
	res.Info = p.w.infoLocked(g, instance)
	return &agentConn{w: p.w, name: instance}, res, nil
}

func (w *World) expandedConfig(instance string) map[string]string {
	if inst, ok := w.inc.Instance(instance); ok {
		return inst.ExpandedConfig
	}
	return nil
}

// runningJobsLocked counts the jobs that haven't ended.
func (w *World) runningJobsLocked(g *guest) int {
	n := 0
	for _, j := range g.jobs {
		j.mu.Lock()
		if j.final == nil {
			n++
		}
		j.mu.Unlock()
	}
	return n
}

func (w *World) capsLocked() []string {
	if w.oldKeymaps {
		return []string{agentapi.CapMux}
	}
	if w.oldLaunch {
		return []string{agentapi.CapMux, agentapi.CapKeymaps}
	}
	caps := []string{agentapi.CapMux, agentapi.CapKeymaps, agentapi.CapConsoleLaunch}
	if !w.oldLogs {
		caps = append(caps, agentapi.CapLogs)
	}
	if !w.oldOTLP {
		caps = append(caps, agentapi.CapOTLP)
	}
	if !w.oldOBI {
		caps = append(caps, agentapi.CapOBI)
	}
	if !w.oldClipboard {
		caps = append(caps, agentapi.CapClipboard)
	}
	if !w.oldHosts {
		caps = append(caps, agentapi.CapNetHosts)
	}
	if !w.oldGateway {
		caps = append(caps, agentapi.CapNetGateway)
	}
	if !w.oldPeersRouted {
		caps = append(caps, agentapi.CapNetPeersRouted)
	}
	if !w.oldEgress {
		caps = append(caps, agentapi.CapEgress)
	}
	if !w.oldEgress && !w.oldEgressCA {
		caps = append(caps, agentapi.CapEgressCA, agentapi.CapEgressEnvCA)
	}
	if !w.oldEgress && !w.oldEgressListen {
		caps = append(caps, agentapi.CapEgressListen)
	}
	if !w.oldSSHAgent {
		caps = append(caps, agentapi.CapSSHAgent)
	}
	if !w.oldRelay {
		caps = append(caps, agentapi.CapRelay)
	}
	if !w.oldVolumes {
		caps = append(caps, agentapi.CapVolumes)
	}
	if !w.oldResolver {
		caps = append(caps, agentapi.CapResolver)
	}
	return caps
}

// capsFor is what the agent of an instance says it can do. A Windows agent
// has no console launch of the Linux kind (its console is its desktop), has the
// peers' hosts block and the gateway (net-hosts/1 and net-gateway/1: the hosts file, a default route and netsh), the resolver for an
// isolated machine (resolver/1, phase 5a; resolverRefuses is what it refuses),
// and says CapCommandUser when it checks whose session a
// command starts in; it has the proxy (egress/1: WinHTTP, WinINet and the
// machine's environment instead of files).
func (w *World) capsFor(instance string) []string {
	caps := w.capsLocked()
	if inst, ok := w.inc.Instance(instance); ok && agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows {
		out := make([]string, 0, len(caps)+3)
		for _, c := range caps {
			if c != agentapi.CapConsoleLaunch && c != agentapi.CapClipboard {
				out = append(out, c)
			}
		}
		if !w.oldWinCommand {
			out = append(out, agentapi.CapCommandUser)
		}
		if !w.oldWinArrange {
			out = append(out, agentapi.CapWindowArrange)
		}
		if !w.oldWinClipboard {
			out = append(out, agentapi.CapClipboardWindows)
		}
		return out
	}
	return caps
}

func (w *World) infoLocked(g *guest, instance string) *agentapi.Info {
	installed := g.hash
	if g.file != "" {
		installed = g.file
	}
	return &agentapi.Info{AgentVersion: "fake", APIVersion: agentapi.APIVersion, ExeSHA256: g.hash, InstalledSHA256: installed,
		RunningJobs: w.runningJobsLocked(g), Capabilities: w.capsFor(instance), License: w.licenses[instance]}
}

// SetWindowsLicense makes the Windows guest of an instance report its edition (as ServerStandardEval) and, when expires is not
// nil, when the evaluation ends. An empty edition makes it say nothing again, as an agent that predates the field.
func (w *World) SetWindowsLicense(instance, edition string, expires *time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.licenses == nil {
		w.licenses = map[string]*agentapi.License{}
	}
	if edition == "" {
		delete(w.licenses, instance)
		return
	}
	w.licenses[instance] = &agentapi.License{EditionID: edition, ExpiresAt: expires}
}

// RollBackNextInstalls makes the next n replacements of an instance's agent end as a new agent that never answers does: the guest
// puts the previous agent back and Ensure fails with host.ErrRolledBack. 0 ends it.
func (w *World) RollBackNextInstalls(instance string, n int) {
	w.mu.Lock()
	if w.rollbacks == nil {
		w.rollbacks = map[string]int{}
	}
	w.rollbacks[instance] = n
	w.mu.Unlock()
}

// NewAgentRelease makes the daemon carry another agent, as after an update of
// the daemon: the guests keep running the one they have, which differs now.
// The hash of the Linux agent is "fakeagenthash" until then.
func (w *World) NewAgentRelease(hash string) { w.mu.Lock(); w.release = hash; w.mu.Unlock() }

// RollBackAgent makes the agent of a running instance an older one, with the
// daemon unchanged: how an agent becomes old some other way (a snapshot
// restored, the program replaced in the guest). The record on the instance
// still says it is current.
func (w *World) RollBackAgent(instance, hash string) error {
	g, err := w.guestFor(instance)
	if err != nil {
		return err
	}
	w.mu.Lock()
	g.installed, g.hash = true, hash
	w.mu.Unlock()
	return nil
}

// ReplaceAgentFile replaces the agent's file in the guest while the old
// process keeps running (an upgrade not yet restarted, a person's change): the
// process's hash is unchanged, the file's is the given one, and the next Ensure
// puts the daemon's agent back.
func (w *World) ReplaceAgentFile(instance, hash string) error {
	g, err := w.guestFor(instance)
	if err != nil {
		return err
	}
	w.mu.Lock()
	g.file = hash
	w.mu.Unlock()
	return nil
}

// AgentHash is the hash of the agent that runs in an instance ("" if none).
func (w *World) AgentHash(instance string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil {
		return g.hash
	}
	return ""
}

// Installs counts how many times the daemon's agent was put in an instance.
func (w *World) Installs(instance string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil {
		return g.installs
	}
	return 0
}

func (p *provider) Client(instance string) incus.Agent { return &agentConn{w: p.w, name: instance} }
func (p *provider) Forget(string)                      {}
func (p *provider) EmbeddedHash() (string, error)      { return p.EmbeddedHashFor(agentapi.OSLinux) }
func (p *provider) EmbeddedHashFor(os agentapi.GuestOS) (string, error) {
	if os == agentapi.OSWindows {
		return "fakewindowsagenthash", nil
	}
	p.w.mu.Lock()
	defer p.w.mu.Unlock()
	if p.w.release != "" {
		return p.w.release, nil
	}
	return "fakeagenthash", nil
}

// Binary is a stand-in for the agent's program: the fake guests run `seal` themselves (see SetSealHandler in seal.go).
func (p *provider) Binary(os agentapi.GuestOS) ([]byte, error) {
	return []byte("#!fake wei-agent " + string(os) + "\n"), nil
}

type agentConn struct {
	w    *World
	name string
}

func (a *agentConn) guest() (*guest, error) {
	g, err := a.w.guestFor(a.name)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", host.ErrUnreachable, err)
	}
	return g, nil
}

func (a *agentConn) Info(ctx context.Context) (*agentapi.Info, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	info := a.w.infoLocked(g, a.name)
	// What the guest reports of its network is what Incus's record of the
	// instance's state says: the engine takes a Windows machine's addresses from
	// here, because it doesn't ask Incus for that state.
	if inst, ok := a.w.inc.Instance(a.name); ok && inst.State != nil {
		names := make([]string, 0, len(inst.State.Network))
		for n := range inst.State.Network {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			nw := inst.State.Network[n]
			ifc := agentapi.Interface{Name: n, MAC: nw.Hwaddr, Up: true, Loopback: nw.Type == "loopback"}
			for _, ad := range nw.Addresses {
				bits := 24
				if ad.Family == "inet6" {
					bits = 64
				}
				ifc.Addresses = append(ifc.Addresses, ad.Address+"/"+strconv.Itoa(bits))
			}
			info.Interfaces = append(info.Interfaces, ifc)
		}
	}
	return info, nil
}

func (a *agentConn) Ready(ctx context.Context, q agentapi.ReadyQuery) (*agentapi.Ready, error) {
	if _, err := a.guest(); err != nil {
		return nil, err
	}
	g, _ := a.guest()
	a.w.mu.Lock()
	problem := a.w.notRdy
	stale := g != nil && g.staleNet
	a.w.mu.Unlock()
	r := &agentapi.Ready{Ready: problem == "" && !stale, Boot: agentapi.BootState{Done: true, Init: "systemd", State: "running"}}
	if problem != "" {
		r.Problems = []string{problem}
	}
	if stale {
		// What the agent of a machine made from a box reports: its stored
		// network settings are those of the machine the box was packaged from.
		p := "00:16:3e:00:00:99: interface not found"
		r.Network.Pending = []string{p}
		r.Problems = append(r.Problems, "network not ready: "+p)
	}
	windows := a.isWindows()
	for _, m := range q.Mounts {
		ms := agentapi.MountState{Path: m, Mounted: true}
		if windows {
			// What the Windows agent reports: a folder is mounted when one of
			// the host's shares is mounted there, a drive when it exists.
			ms.Mounted = len(m) == 2 || a.shareMounted(m)
			if !ms.Mounted {
				r.Ready = false
				r.Problems = append(r.Problems, m+" is not mounted")
			}
		}
		r.Mounts = append(r.Mounts, ms)
	}
	return r, nil
}

func (a *agentConn) isWindows() bool {
	inst, ok := a.w.inc.Instance(a.name)
	return ok && agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows
}

// shareStates says what the Windows agent would: a share is mounted when the
// machine has a disk device from a host folder whose mount tag is the one asked
// for. That is Incus's rule (agentapi.MountTag), so a fake that names tags
// differently from Incus fails here as the real thing does.
func (a *agentConn) shareStates(shares []agentapi.Share) []agentapi.ShareState {
	var tags = map[string]bool{}
	if inst, ok := a.w.inc.Instance(a.name); ok {
		for name, d := range inst.ExpandedDevices {
			// A host folder, or a custom volume (it has a pool too): Incus attaches either to a VM as a virtiofs device with this tag.
			if d["type"] == "disk" && d["source"] != "" && d["source"] != "agent:config" {
				tags[agentapi.MountTag(name)] = true
			}
		}
	}
	a.w.mu.Lock()
	noDriver := a.w.noFolderDriver
	a.w.mu.Unlock()
	var out []agentapi.ShareState
	for _, s := range shares {
		st := agentapi.ShareState{Tag: s.Tag, MountPoint: s.MountPoint, Mounted: tags[s.Tag] && !noDriver}
		if noDriver {
			// What the real agent says when it can't find the program.
			st.Error = "virtiofs.exe was not found (the service VirtioFsSvc is not registered): install the virtio-win drivers with VirtioFS and WinFsp in the image"
		} else if !st.Mounted {
			st.Error = "virtiofs.exe (tag " + s.Tag + ") stopped: the device was not found"
		}
		out = append(out, st)
	}
	return out
}

func (a *agentConn) shareMounted(mp string) bool {
	a.w.mu.Lock()
	g := a.w.guests[a.name]
	var shares []agentapi.Share
	if g != nil {
		shares = append(shares, g.shares...)
	}
	a.w.mu.Unlock()
	want, err := agentapi.NormalizeWindowsMountPoint(mp)
	if err != nil {
		return false
	}
	for _, s := range a.shareStates(shares) {
		if s.Mounted && strings.EqualFold(s.MountPoint, want) {
			return true
		}
	}
	return false
}

func (a *agentConn) SetShares(ctx context.Context, cfg agentapi.ShareConfig) (*agentapi.ShareStatus, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	bad := func(format string, args ...any) error {
		return &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: fmt.Sprintf(format, args...)}
	}
	if !a.isWindows() {
		return nil, bad("shares: the agent of this machine doesn't mount folders (Incus's agent does)")
	}
	seen := map[string]bool{}
	for i := range cfg.Shares {
		s := &cfg.Shares[i]
		mp, err := agentapi.NormalizeWindowsMountPoint(s.MountPoint)
		switch {
		case !agentapi.ValidMountTag(s.Tag):
			return nil, bad("shares[%d].tag: %q is not the tag of a device of Incus", i, s.Tag)
		case err != nil:
			return nil, bad("shares[%d].mount_point: %v", i, err)
		case s.UID < 0 || s.GID < 0:
			return nil, bad("shares[%d]: uid and gid must not be negative", i)
		case seen[s.Tag] || seen[strings.ToLower(mp)]:
			return nil, bad("shares[%d]: tag or mount point used twice", i)
		}
		seen[s.Tag], seen[strings.ToLower(mp)] = true, true
		s.MountPoint = mp
	}
	a.w.mu.Lock()
	g.shares = append([]agentapi.Share(nil), cfg.Shares...)
	a.w.mu.Unlock()
	return &agentapi.ShareStatus{Shares: append([]agentapi.ShareState{}, a.shareStates(cfg.Shares)...)}, nil
}

func (a *agentConn) Shares(ctx context.Context) (*agentapi.ShareStatus, error) {
	if _, err := a.guest(); err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	g := a.w.guests[a.name]
	var shares []agentapi.Share
	if g != nil {
		shares = append(shares, g.shares...)
	}
	a.w.mu.Unlock()
	return &agentapi.ShareStatus{Shares: append([]agentapi.ShareState{}, a.shareStates(shares)...)}, nil
}

// NoFolderDriver makes the Windows agents behave like those of an image that has
// no virtio-win folder driver or no WinFsp: no share can be mounted.
func (w *World) NoFolderDriver(on bool) { w.mu.Lock(); w.noFolderDriver = on; w.mu.Unlock() }

// Shares returns what the Windows agent of an instance was told to mount.
func (w *World) Shares(instance string) []agentapi.Share {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g := w.guests[instance]; g != nil {
		return append([]agentapi.Share(nil), g.shares...)
	}
	return nil
}

func (a *agentConn) SetNetwork(ctx context.Context, cfg agentapi.NetworkConfig) (*agentapi.NetworkStatus, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	if len(cfg.OpenPorts) > 0 && !a.isWindows() {
		return nil, &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: "open_ports: the agent of this machine doesn't manage a firewall"}
	}
	a.w.mu.Lock()
	if a.w.oldHosts {
		cfg.Hosts, cfg.Isolated = nil, false // an agent of before the fields ignores them
	}
	if a.w.oldGateway {
		cfg.DNS = nil
		cfg.Interfaces = append([]agentapi.InterfaceConfig(nil), cfg.Interfaces...)
		for i := range cfg.Interfaces {
			cfg.Interfaces[i].Gateway = "" // the same
		}
	}
	if a.w.oldPeersRouted {
		cfg.Interfaces = append([]agentapi.InterfaceConfig(nil), cfg.Interfaces...)
		for i := range cfg.Interfaces {
			cfg.Interfaces[i].PeerRoute = nil // the same
		}
	}
	g.network = cfg
	g.staleNet = false
	a.w.mu.Unlock()
	st := &agentapi.NetworkStatus{Hostname: cfg.Hostname}
	for _, i := range cfg.Interfaces {
		st.Interfaces = append(st.Interfaces, agentapi.InterfaceStatus{MAC: i.MAC, Found: true, Up: true, Applied: true, Addresses: i.Addresses, Mode: agentapi.ModeStatic, Routed: i.Gateway != ""})
	}
	if len(cfg.DNS) > 0 {
		st.DNS = "resolv.conf"
	}
	return st, nil
}

func (a *agentConn) SetUser(ctx context.Context, req agentapi.UserRequest) (*agentapi.UserStatus, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	if inst, ok := a.w.inc.Instance(a.name); ok && agentapi.GuestOSOfConfig(inst.ExpandedConfig) == agentapi.OSWindows {
		return a.setWindowsUser(g, req)
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	u := g.users[req.Name]
	var notes []string
	if u == nil && req.TakeIDs && req.UID != nil {
		switch other, clash := a.w.taken[*req.UID]; {
		case *req.UID == 0:
			req.UID = nil
			notes = append(notes, "uid 0 is root's; the SSH user never takes it")
		case clash && a.w.movable[*req.UID]:
			to := 1001
			for _, used := a.w.taken[to]; used; _, used = a.w.taken[to] {
				to++
			}
			delete(a.w.taken, *req.UID)
			delete(a.w.movable, *req.UID)
			a.w.taken[to], a.w.moved[other] = other, to
			notes = append(notes, fmt.Sprintf("moved %s (uid %d to %d) out of the way", other, *req.UID, to))
		case clash:
			notes = append(notes, fmt.Sprintf("uid %d belongs to the account %s, which was left alone", *req.UID, other))
			req.UID = nil
		}
	}
	if u == nil {
		uid := g.nextUID
		if req.UID != nil {
			uid = *req.UID
			if other, clash := a.w.taken[uid]; clash {
				return nil, &host.RemoteError{Status: 409, Code: "conflict", Message: fmt.Sprintf("uid %d is already used by %s", uid, other)}
			}
		} else {
			for {
				if _, clash := a.w.taken[uid]; !clash {
					break
				}
				uid++
			}
		}
		g.nextUID = max(g.nextUID, uid) + 1
		gid := uid
		if req.GID != nil {
			gid = *req.GID
		}
		u = &agentapi.UserStatus{Name: req.Name, UID: uid, GID: gid, Home: "/home/" + req.Name, Shell: "/bin/bash", Created: true}
		g.users[req.Name] = u
	}
	st := *u
	st.Created = false
	st.Notes = notes
	st.SSH = a.w.sshStateLocked(a.name)
	return &st, nil
}

// setWindowsUser is what the Windows agent does with a user request: it takes
// a name and sudo, and refuses what has no meaning there (ids, keys, SSH),
// naming the field, the way guest.ValidateWinUserRequest does.
func (a *agentConn) setWindowsUser(g *guest, req agentapi.UserRequest) (*agentapi.UserStatus, error) {
	bad := func(format string, args ...any) error {
		return &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: fmt.Sprintf(format, args...)}
	}
	switch {
	case !agentapi.ValidWindowsUserName(req.Name):
		return nil, bad("name: %q is not a valid local account name", req.Name)
	case req.UID != nil:
		return nil, bad("uid: ids don't exist on Windows")
	case req.GID != nil:
		return nil, bad("gid: ids don't exist on Windows")
	case req.TakeIDs:
		return nil, bad("take_ids: ids don't exist on Windows")
	case req.Home != "":
		return nil, bad("home: the profile folder of a Windows account is chosen by Windows")
	case req.Shell != "":
		return nil, bad("shell: not supported on Windows")
	case len(req.AuthorizedKeys) > 0:
		return nil, bad("authorized_keys: SSH keys are not installed on Windows")
	case req.SSH:
		return nil, bad("ssh: the agent does not start an SSH server on Windows")
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	u := g.users[req.Name]
	created := u == nil
	if created {
		u = &agentapi.UserStatus{Name: req.Name, Home: `C:\Users\` + req.Name, Shell: "powershell"}
		g.users[req.Name] = u
	}
	u.Sudo = agentapi.SudoState{Available: true, Configured: req.Sudo}
	st := *u
	st.Created = created
	return &st, nil
}

func (a *agentConn) PutFiles(ctx context.Context, q agentapi.FilesQuery, r io.Reader) (*agentapi.FilesResult, error) {
	if _, err := a.guest(); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	a.w.files[a.name] = append(a.w.files[a.name], PutFile{Query: q, Tar: b})
	if err := a.w.placeLocked(a.name, q, b); err != nil {
		return nil, &host.RemoteError{Status: 400, Code: agentapi.CodeBadRequest, Message: err.Error()}
	}
	return &agentapi.FilesResult{Dest: q.Dest, Files: 1, Bytes: int64(len(b))}, nil
}

// PutPath says that a path of an instance is a file or a directory ("file" or
// "dir"), as something that was there before (a file an earlier run left).
func (w *World) PutPath(instance, p, kind string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pathsLocked(instance)[path.Clean(p)] = kind
}

// Path says what an upload made of a path of an instance: "file", "dir" or "".
func (w *World) Path(instance, p string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pathsLocked(instance)[path.Clean(p)]
}

func (w *World) pathsLocked(instance string) map[string]string {
	if w.paths[instance] == nil {
		w.paths[instance] = map[string]string{}
	}
	return w.paths[instance]
}

// placeLocked puts an upload where the agent's unpacker puts it (files.go of
// the guest package): a lone file lands at dest, or inside dest when that
// ends in a slash or is a directory; a tree with contents goes
// inside dest. What it keeps is only which paths are files and which are
// directories, which is what makes a job's directory or a later upload fail.
func (w *World) placeLocked(inst string, q agentapi.FilesQuery, data []byte) error {
	fs := w.pathsLocked(inst)
	dest := path.Clean(q.Dest)
	slash := strings.HasSuffix(q.Dest, "/")
	needDir := func(p string) error {
		// Every part of p that exists must be a directory.
		for d := p; d != "/" && d != "."; d = path.Dir(d) {
			if fs[d] == "file" {
				return fmt.Errorf("%s exists and is a file, not a directory: remove it or choose another destination", d)
			}
		}
		for d := p; d != "/" && d != "."; d = path.Dir(d) {
			fs[d] = "dir"
		}
		return nil
	}
	tr := tar.NewReader(bytes.NewReader(data))
	switch q.Kind {
	case agentapi.KindFile:
		h, err := tr.Next()
		if err != nil {
			return err
		}
		dir, name := path.Dir(dest), path.Base(dest)
		if slash || fs[dest] == "dir" {
			dir, name = dest, path.Base(path.Clean("/"+h.Name))
		}
		if err := needDir(dir); err != nil {
			return err
		}
		if fs[path.Join(dir, name)] == "dir" {
			return fmt.Errorf("%s exists and is a directory", path.Join(dir, name))
		}
		fs[path.Join(dir, name)] = "file"
	case agentapi.KindDir:
		strip := !q.Contents && !(fs[dest] == "dir" || slash)
		if err := needDir(dest); err != nil {
			return err
		}
		for {
			h, err := tr.Next()
			if err != nil {
				break
			}
			rel := path.Clean(strings.TrimPrefix(h.Name, "./"))
			if strip {
				_, rest, _ := strings.Cut(rel, "/")
				if rest == "" {
					rest = "."
				}
				rel = rest
			}
			if rel == "." {
				continue
			}
			p := path.Join(dest, rel)
			if h.Typeflag == tar.TypeDir {
				if err := needDir(p); err != nil {
					return err
				}
				continue
			}
			if err := needDir(path.Dir(p)); err != nil {
				return err
			}
			fs[p] = "file"
		}
	}
	return nil
}

func (a *agentConn) StartJob(ctx context.Context, id string, spec agentapi.JobSpec) (*agentapi.Job, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if j := g.jobs[id]; j != nil {
		if fmt.Sprint(j.spec) != fmt.Sprint(spec) {
			return nil, &host.RemoteError{Status: 409, Code: agentapi.CodeConflict, Message: "job exists with a different spec"}
		}
		return j.status(), nil
	}
	j := newJob(a.w, id, spec)
	g.jobs[id] = j
	a.w.starts[id]++
	if spec.Dir != "" && a.w.pathsLocked(a.name)[path.Clean(spec.Dir)] == "file" {
		// As the guest's agent says it, naming the directory and not the program.
		j.finish(agentapi.JobFailed, nil, "start: the working directory "+spec.Dir+" is a file, not a directory")
		return j.status(), nil
	}
	go j.run()
	return j.status(), nil
}

func (a *agentConn) Job(ctx context.Context, id string) (*agentapi.Job, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	j := g.jobs[id]
	if j == nil {
		return nil, host.ErrJobNotFound
	}
	return j.status(), nil
}

func (a *agentConn) Jobs(ctx context.Context) ([]agentapi.Job, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	var out []agentapi.Job
	for _, j := range g.jobs {
		out = append(out, *j.status())
	}
	sort.Slice(out, func(i, k int) bool { return out[i].ID < out[k].ID })
	return out, nil
}

func (a *agentConn) CancelJob(ctx context.Context, id string, grace, wait time.Duration) (*agentapi.Job, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	j := g.jobs[id]
	a.w.mu.Unlock()
	if j == nil {
		return nil, host.ErrJobNotFound
	}
	j.cancelJob()
	select {
	case <-j.done:
	case <-time.After(wait):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	return j.status(), nil
}

func (a *agentConn) RemoveJob(ctx context.Context, id string) error {
	g, err := a.guest()
	if err != nil {
		return err
	}
	a.w.mu.Lock()
	defer a.w.mu.Unlock()
	if g.jobs[id] == nil {
		return host.ErrJobNotFound
	}
	delete(g.jobs, id)
	return nil
}

func (a *agentConn) FollowJob(ctx context.Context, id string, opts host.FollowOptions, fn func(agentapi.JobEvent) error) (*agentapi.Job, error) {
	g, err := a.guest()
	if err != nil {
		return nil, err
	}
	a.w.mu.Lock()
	j := g.jobs[id]
	a.w.mu.Unlock()
	if j == nil {
		return nil, host.ErrJobNotFound
	}
	next := opts.From
	for {
		j.mu.Lock()
		var batch []agentapi.JobEvent
		for _, ev := range j.events {
			if ev.ID > next {
				batch = append(batch, ev)
			}
		}
		final := j.final
		wake := j.wake
		j.mu.Unlock()
		for _, ev := range batch {
			if err := fn(ev); err != nil {
				return nil, err
			}
			next = ev.ID
		}
		if final != nil {
			a.w.mu.Lock()
			defer a.w.mu.Unlock()
			return j.status(), nil
		}
		// The real client keeps following across a reboot of the guest (its
		// stream breaks and it asks again); asking again is what notices that
		// the guest started anew and lost the job.
		tick := time.NewTimer(5 * time.Millisecond)
		select {
		case <-wake:
		case <-tick.C:
			_, _ = a.guest()
		case <-ctx.Done():
			tick.Stop()
			return nil, ctx.Err()
		}
		tick.Stop()
	}
}

// --- Jobs -----------------------------------------------------------------------------

type job struct {
	w    *World
	id   string
	spec agentapi.JobSpec

	mu     sync.Mutex
	events []agentapi.JobEvent
	wake   chan struct{}
	final  *agentapi.Job
	exit   *int
	state  agentapi.JobState
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

func newJob(w *World, id string, spec agentapi.JobSpec) *job {
	ctx, cancel := context.WithCancel(context.Background())
	return &job{w: w, id: id, spec: spec, wake: make(chan struct{}), ctx: ctx, cancel: cancel, done: make(chan struct{}), state: agentapi.JobRunning}
}

// status returns the job's status. Callers hold w.mu or not; job fields have their own lock.
func (j *job) status() *agentapi.Job {
	j.mu.Lock()
	defer j.mu.Unlock()
	st := &agentapi.Job{ID: j.id, State: j.state, User: j.spec.User, Created: time.Now(), ExitCode: j.exit}
	if j.final != nil {
		st = j.final
	}
	return st
}

func (j *job) emit(stream string, data []byte) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.events = append(j.events, agentapi.JobEvent{ID: uint64(len(j.events) + 1), Stream: stream, Data: append([]byte(nil), data...)})
	close(j.wake)
	j.wake = make(chan struct{})
}

func (j *job) finish(state agentapi.JobState, exit *int, msg string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.final != nil {
		return
	}
	last := uint64(len(j.events))
	j.state, j.exit = state, exit
	j.final = &agentapi.Job{ID: j.id, State: state, ExitCode: exit, Error: msg, LastEventID: last, Finished: time.Now(), Created: time.Now()}
	j.events = append(j.events, agentapi.JobEvent{ID: last + 1, Stream: agentapi.StreamEnd, Job: j.final})
	close(j.wake)
	j.wake = make(chan struct{})
	select {
	case <-j.done:
	default:
		close(j.done)
	}
}

func (j *job) lose() {
	j.mu.Lock()
	running := j.final == nil
	j.mu.Unlock()
	if running {
		j.cancel()
		j.finish(agentapi.JobLost, nil, "the machine restarted")
	}
}

func (j *job) cancelJob() {
	j.cancel()
	j.finish(agentapi.JobCanceled, nil, "")
}

func (j *job) run() {
	script := j.spec.Script
	if script == "" {
		script = strings.Join(j.spec.Argv, " ")
	}
	if strings.HasPrefix(script, "set -e") {
		// A real shell script, not the test language: pretend it worked.
		j.finishExit(0)
		return
	}
	for _, line := range strings.Split(script, "\n") {
		if j.ctx.Err() != nil {
			return
		}
		line = strings.TrimSpace(line)
		cmd, arg, _ := strings.Cut(line, " ")
		switch cmd {
		case "echo":
			j.emit(agentapi.StreamStdout, []byte(arg+"\n"))
		case "fail":
			// The job ends as the agent reports a job it couldn't run.
			j.finish(agentapi.JobFailed, nil, arg)
			return
		case "err":
			j.emit(agentapi.StreamStderr, []byte(arg+"\n"))
		case "env":
			j.emit(agentapi.StreamStdout, []byte(j.spec.Env[arg]+"\n"))
		case "chunks":
			for _, b := range []byte(arg + "\n") {
				j.emit(agentapi.StreamStdout, []byte{b})
			}
		case "sleep":
			d, _ := time.ParseDuration(arg)
			select {
			case <-time.After(d):
			case <-j.ctx.Done():
				return
			}
		case "wait":
			j.w.mu.Lock()
			g := j.w.gateLocked(arg)
			j.w.mu.Unlock()
			select {
			case <-g:
			case <-j.ctx.Done():
				return
			}
		case "exit":
			n, _ := strconv.Atoi(arg)
			j.finishExit(n)
			return
		}
	}
	j.finishExit(0)
}

func (j *job) finishExit(n int) {
	state := agentapi.JobSucceeded
	if n != 0 {
		state = agentapi.JobFailed
	}
	j.finish(state, &n, "")
}

var (
	_ incus.Agent         = (*agentConn)(nil)
	_ incus.ShareAgent    = (*agentConn)(nil)
	_ incus.AgentProvider = (*provider)(nil)
	_                     = bytes.NewReader
	_                     = errors.New
)
