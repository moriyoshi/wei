package volumes

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// A machine's request for a volume it is not a member of (volumes.ask_nonmembers). The request comes from a program in the machine
// through its guest agent (handleRequest); the machine is the one whose control session carried it, and everything else in it (the
// volume's name, the path, the program) is the machine's word. It becomes a card that a person answers: allow once (until the machine
// is seen stopped), allow as a member (the machine stays one), or deny. Only a person answers (Decide is reached through the REST API,
// which checks the origin as for any change of what machines have); a guest, an MCP token or a Vagrantfile has no way to.

const (
	// askKeep is how long a request that is decided or given up stays in the list, so that a window that was closed sees what became of it.
	askKeep = 10 * time.Minute
	// askDenyFor is how long the same request is refused at once after a person denied it.
	askDenyFor = 30 * time.Second
	// maxAsksKept bounds the list (waiting ones included).
	maxAsksKept = 128
)

type ask struct {
	id, env, machine, volume string
	kind                     api.VolumeKind
	path                     string
	program                  *api.VolumeAskProgram
	state                    string
	attempts                 int
	created, last, expires   time.Time
	decidedBy, scope         string
	access                   api.VolumeAccess
	done                     chan struct{}
	waiters                  int
	timer                    *time.Timer
	ended                    time.Time
}

func (a *ask) view() api.VolumeAsk {
	return api.VolumeAsk{ID: a.id, Environment: api.Name(a.env), Machine: api.Name(a.machine), Volume: api.Name(a.volume), Kind: a.kind, Path: a.path, State: a.state,
		Program: a.program, Attempts: a.attempts, CreatedAt: a.created, LastAt: a.last, ExpiresAt: a.expires, DecidedBy: a.decidedBy, Scope: a.scope, Access: a.access}
}

// Settings is what the daemon's configuration says about volumes, and how much of the cap is used.
func (s *Service) Settings() api.VolumeSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb, sc := s.snapshotsLocked()
	return api.VolumeSettings{AskNonMembers: s.o.AskNonMembers, MaxTotalBytes: s.o.MaxTotalBytes, TotalBytes: s.totalLocked(), SnapshotBytes: sb, SnapshotCount: sc}
}

// --- The cap on the sizes of shared volumes ----------------------------------------------------------------------

// A shared volume counts for its size (its quota) and each of its snapshots for the same again. Incus reports what a volume holds
// but not what a snapshot does (there is no state for one in its API, on any pool), and a snapshot on a pool that copies (dir) is a
// full copy of at most the volume's size; on a copy-on-write pool it is less, so the figure is a ceiling, never an underestimate.

// totalLocked is what the sizes of all shared volumes of all environments, with their snapshots, add up to (mu held). A volume that is
// being deleted still holds its space.
func (s *Service) totalLocked() int64 {
	var n int64
	for _, e := range s.d.Environments {
		for _, v := range e.Volumes {
			if v.Kind == string(api.VolumeShared) {
				n += v.SizeBytes * int64(1+v.SnapCount)
			}
		}
	}
	return n
}

// snapshotsLocked is how many snapshots of shared volumes there are and what they count for (mu held).
func (s *Service) snapshotsLocked() (bytes int64, count int) {
	for _, e := range s.d.Environments {
		for _, v := range e.Volumes {
			if v.Kind == string(api.VolumeShared) {
				bytes += v.SizeBytes * int64(v.SnapCount)
				count += v.SnapCount
			}
		}
	}
	return bytes, count
}

// checkTotalLocked refuses a volume of size bytes (replacing one of old bytes, 0 for a new volume, which has snaps snapshots that count at
// the same size) that would bring the total over volumes.max_total_bytes. The pointer names the field of the request that holds the size.
func (s *Service) checkTotalLocked(pointer string, size, old int64, snaps int) error {
	max := s.o.MaxTotalBytes
	if max <= 0 || size <= old {
		return nil
	}
	total := s.totalLocked()
	mult := int64(1 + snaps)
	if total-old*mult+size*mult <= max {
		return nil
	}
	with := ""
	if snaps > 0 {
		with = fmt.Sprintf(" (its %d snapshot(s) count at its size too)", snaps)
	}
	return invalid(pointer, "%s%s would bring the shared volumes of all environments to %s; this daemon allows %s in all (volumes.max_total_bytes) and they have %s now: make the volume smaller, delete a snapshot or another volume, or ask the administrator to raise the limit",
		humanBytes(size), with, humanBytes(total-old*mult+size*mult), humanBytes(max), humanBytes(total))
}

// checkSnapshotLocked refuses a snapshot of the shared volume r that would bring the total over volumes.max_total_bytes (mu held).
func (s *Service) checkSnapshotLocked(r *record) error {
	max := s.o.MaxTotalBytes
	if max <= 0 {
		return nil
	}
	total := s.totalLocked()
	if total+r.SizeBytes <= max {
		return nil
	}
	return conflict(api.CodeVolumeCapReached, "a snapshot of volume %s counts for its size, %s, which would bring the shared volumes of all environments (with their snapshots) to %s; this daemon allows %s in all (volumes.max_total_bytes) and they have %s now: delete a snapshot or another volume, or ask the administrator to raise the limit",
		r.Name, humanBytes(r.SizeBytes), humanBytes(total+r.SizeBytes), humanBytes(max), humanBytes(total))
}

// CheckSpec says which sizes of a spec would bring the shared volumes over volumes.max_total_bytes, before the spec is accepted, naming
// each (/volumes/N/size_bytes). A volume that exists and that a person made keeps its size (the spec does not change it).
func (s *Service) CheckSpec(env string, specs []api.VolumeSpec) api.FieldErrors {
	var errs api.FieldErrors
	for i, sp := range specs {
		if reservedName(string(sp.Name)) {
			errs = append(errs, api.FieldError{Pointer: fmt.Sprintf("/volumes/%d/name", i), Reason: fmt.Sprintf("%q begins with %q, which is for the volumes that plugins keep their data in", sp.Name, api.PluginVolumePrefix)})
		}
	}
	if s.o.MaxTotalBytes <= 0 {
		return errs
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	total := s.totalLocked()
	for i, sp := range specs {
		if sp.Kind != "" && sp.Kind != api.VolumeShared {
			continue
		}
		size := sp.SizeBytes
		if size == 0 {
			size = api.DefaultVolumeSize
		}
		var old int64
		mult := int64(1) // a volume that is new has no snapshots; one that exists counts them at its size too
		if r := s.volLocked(env, string(sp.Name)); r != nil {
			if r.Source != SourceVagrantfile || sp.SizeBytes == 0 {
				continue
			}
			old, mult = r.SizeBytes, int64(1+r.SnapCount)
		}
		if size <= old {
			continue
		}
		if total+(size-old)*mult > s.o.MaxTotalBytes {
			errs = append(errs, api.FieldError{Pointer: fmt.Sprintf("/volumes/%d/size_bytes", i), Reason: fmt.Sprintf("%s would bring the shared volumes of all environments to %s; this daemon allows %s in all (volumes.max_total_bytes)",
				humanBytes(size), humanBytes(total+(size-old)*mult), humanBytes(s.o.MaxTotalBytes))})
			continue
		}
		total += (size - old) * mult
	}
	return errs
}

func humanBytes(n int64) string {
	f := float64(n)
	switch {
	case n >= 1<<40:
		return trimZero(fmt.Sprintf("%.2f", f/(1<<40))) + " TiB"
	case n >= 1<<30:
		return trimZero(fmt.Sprintf("%.2f", f/(1<<30))) + " GiB"
	case n >= 1<<20:
		return trimZero(fmt.Sprintf("%.2f", f/(1<<20))) + " MiB"
	}
	return fmt.Sprintf("%d bytes", n)
}

func trimZero(s string) string {
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// --- The requests ----------------------------------------------------------------------------------------------

// pruneAsksLocked forgets requests that ended long ago (askMu held).
func (s *Service) pruneAsksLocked(now time.Time) {
	s.asks = slices.DeleteFunc(s.asks, func(a *ask) bool { return a.state != api.VolumeAskWaiting && now.Sub(a.ended) > askKeep })
}

// Requests lists the requests of an environment: those that wait, and those answered or given up in the last ten minutes, oldest first.
func (s *Service) Requests(env string) []api.VolumeAsk {
	s.askMu.Lock()
	defer s.askMu.Unlock()
	s.pruneAsksLocked(s.o.Now())
	out := []api.VolumeAsk{}
	for _, a := range s.asks {
		if a.env == env {
			out = append(out, a.view())
		}
	}
	return out
}

// allRequests lists every environment's (the overview).
func (s *Service) allRequests() []api.VolumeAsk {
	s.askMu.Lock()
	defer s.askMu.Unlock()
	s.pruneAsksLocked(s.o.Now())
	out := []api.VolumeAsk{}
	for _, a := range s.asks {
		out = append(out, a.view())
	}
	return out
}

// GuestMount is a mount that a program in the machine asked for through its agent. A machine that is a member of the volume gets it as
// Mount decides; one that is not is refused, or, when volumes.ask_nonmembers is on, a request waits for a person.
func (s *Service) GuestMount(ctx context.Context, env, mach, volume, p string, prog *api.VolumeAskProgram) (api.MachineVolume, error) {
	if !s.o.AskNonMembers {
		return s.Mount(ctx, env, mach, volume, p, "guest")
	}
	s.mu.Lock()
	r := s.volLocked(env, volume)
	member := false
	if r != nil {
		_, member = r.memberFor(mach)
	}
	s.mu.Unlock()
	if r == nil || member || pluginOwned(r) {
		// A plugin's data is never asked for: the answer is the plain refusal (not a member), and no card waits for a person.
		return s.Mount(ctx, env, mach, volume, p, "guest")
	}
	return s.askMount(ctx, env, mach, r, p, prog)
}

func askKey(env, mach, vol, p string) string {
	return strings.ToLower(env + "|" + mach + "|" + vol + "|" + p)
}

// askMount puts a request in front of a person and waits for the answer (or for the program to give up, or the time to run out).
func (s *Service) askMount(ctx context.Context, env, mach string, r *record, p string, prog *api.VolumeAskProgram) (api.MachineVolume, error) {
	vol := r.Name
	if rf := s.allow(mach); rf != nil {
		s.note(env, "refuse", vol, mach, p, "guest", "refused", rf.Message)
		return api.MachineVolume{}, rf
	}
	ms, err := s.checkEnvironment(ctx, env)
	if err != nil {
		return api.MachineVolume{}, err
	}
	if !slices.ContainsFunc(ms, func(m MachineInfo) bool { return strings.EqualFold(m.Name, mach) }) {
		return api.MachineVolume{}, engine.NotFound("machine %q is not created in environment %q", mach, env)
	}
	kind := api.VolumeKind(r.Kind)
	if p != "" {
		if why := api.CheckVolumePathFor(kind, p); why != "" {
			s.note(env, "refuse", vol, mach, cleanText(p, 255), "guest", "refused", "path "+why)
			return api.MachineVolume{}, invalid("/path", "%q %s", cleanText(p, 255), why)
		}
	}
	now := s.o.Now()
	key := askKey(env, mach, vol, p)
	s.askMu.Lock()
	s.pruneAsksLocked(now)
	if until, ok := s.denied[key]; ok {
		if now.Before(until) {
			s.askMu.Unlock()
			s.note(env, "refuse", vol, mach, p, "guest", "refused", "a person refused this request a moment ago")
			return api.MachineVolume{}, &Refusal{Status: http.StatusForbidden, Code: api.CodeVolumeDenied,
				Message: fmt.Sprintf("a person refused machine %s the volume %s; the same request is refused for %d seconds", mach, vol, int(askDenyFor.Seconds()))}
		}
		delete(s.denied, key)
	}
	var a *ask
	fresh := false
	for _, x := range s.asks {
		if x.state == api.VolumeAskWaiting && x.env == env && strings.EqualFold(x.machine, mach) && strings.EqualFold(x.volume, vol) && x.path == p {
			a = x
			break
		}
	}
	if a != nil {
		a.attempts++
		a.last = now
	} else {
		waitingMach, waitingEnv := 0, 0
		for _, x := range s.asks {
			if x.state != api.VolumeAskWaiting || x.env != env {
				continue
			}
			waitingEnv++
			if strings.EqualFold(x.machine, mach) {
				waitingMach++
			}
		}
		if waitingMach >= api.MaxVolumeAsksPerMachine || waitingEnv >= api.MaxVolumeAsksPerEnvironment {
			s.askMu.Unlock()
			s.note(env, "refuse", vol, mach, p, "guest", "refused", "too many requests wait for a person")
			return api.MachineVolume{}, &Refusal{Status: http.StatusTooManyRequests, Code: api.CodeVolumeRateLimited, RetryAfter: 30 * time.Second,
				Message: fmt.Sprintf("machine %s is not a member of volume %s, and %d requests wait for a person already (the most there are)", mach, vol, waitingMach)}
		}
		if len(s.asks) >= maxAsksKept {
			// The oldest one that has ended goes first; waiting ones are never dropped.
			if i := slices.IndexFunc(s.asks, func(x *ask) bool { return x.state != api.VolumeAskWaiting }); i >= 0 {
				s.asks = slices.Delete(s.asks, i, i+1)
			}
		}
		s.askSeq++
		a = &ask{id: fmt.Sprintf("vr_%x", s.askSeq), env: env, machine: mach, volume: vol, kind: kind, path: p, program: cleanProgram(prog), state: api.VolumeAskWaiting,
			attempts: 1, created: now, last: now, expires: now.Add(s.o.AskHold), done: make(chan struct{})}
		id := a.id
		a.timer = time.AfterFunc(s.o.AskHold, func() { s.endAsk(id, api.VolumeAskExpired, "") })
		s.asks = append(s.asks, a)
		fresh = true
	}
	a.waiters++
	done := a.done
	id := a.id
	s.askMu.Unlock()
	if fresh {
		s.note(env, "ask", vol, mach, p, "guest", "waiting", "a person is asked: "+id)
	}
	s.notify()

	select {
	case <-done:
	case <-ctx.Done():
		// The program stopped waiting (the agent went, or the request was cancelled): when no other attempt waits, the card says so, and goes.
		s.askMu.Lock()
		a.waiters--
		last := a.waiters <= 0
		s.askMu.Unlock()
		if last {
			s.endAsk(id, api.VolumeAskExpired, "")
		}
		return api.MachineVolume{}, &Refusal{Status: http.StatusForbidden, Code: api.CodeVolumeNotMember, Message: fmt.Sprintf("the request for volume %s was given up", vol)}
	}
	s.askMu.Lock()
	state, by := a.state, a.decidedBy
	s.askMu.Unlock()
	switch state {
	case api.VolumeAskAllowed:
		return s.oneVolume(ctx, env, mach, vol)
	case api.VolumeAskDenied:
		return api.MachineVolume{}, &Refusal{Status: http.StatusForbidden, Code: api.CodeVolumeDenied,
			Message: fmt.Sprintf("a person refused machine %s the volume %s (%s)", mach, vol, by)}
	}
	return api.MachineVolume{}, &Refusal{Status: http.StatusForbidden, Code: api.CodeVolumeNotMember,
		Message: fmt.Sprintf("machine %s is not a member of volume %s, and nobody answered the request within %d seconds: a person adds it (wei volume member add), or answers the request (wei volume request allow)", mach, vol, int(s.o.AskHold.Seconds()))}
}

// cleanProgram is what the machine says of the program, without control characters and at a bounded length.
func cleanProgram(p *api.VolumeAskProgram) *api.VolumeAskProgram {
	if p == nil {
		return nil
	}
	q := &api.VolumeAskProgram{Name: cleanText(p.Name, 64), User: cleanText(p.User, 32), PID: p.PID}
	if q.PID < 0 {
		q.PID = 0
	}
	if *q == (api.VolumeAskProgram{}) {
		return nil
	}
	return q
}

// endAsk ends a request that is still waiting with the given state (denied or expired), once.
func (s *Service) endAsk(id, state, by string) {
	s.askMu.Lock()
	var a *ask
	for _, x := range s.asks {
		if x.id == id {
			a = x
		}
	}
	if a == nil || a.state != api.VolumeAskWaiting {
		s.askMu.Unlock()
		return
	}
	a.state, a.decidedBy, a.ended = state, by, s.o.Now()
	if a.timer != nil {
		a.timer.Stop()
	}
	close(a.done)
	env, mach, vol, p := a.env, a.machine, a.volume, a.path
	s.askMu.Unlock()
	if state == api.VolumeAskExpired {
		s.note(env, "decide", vol, mach, p, "daemon", "expired", "nobody answered, or the program stopped waiting")
	}
	s.notify()
}

// Decide is a person's answer to a request. by says where the person answered from (socket, web).
func (s *Service) Decide(ctx context.Context, env, id string, d api.VolumeAskDecision, by string) (api.VolumeAsk, error) {
	scope := d.Scope
	if d.Decision == api.VolumeAskDeny {
		scope = ""
	} else if scope == "" {
		scope = api.VolumeAskScopeOnce
	}
	access := d.Access
	if d.Decision == api.VolumeAskAllow && access == "" {
		access = api.VolumeRO
	}
	if d.Decision == api.VolumeAskDeny && (d.Scope != "" || d.Access != "") {
		return api.VolumeAsk{}, invalid("/scope", "a refusal has no scope or access")
	}
	s.op.Lock()
	defer s.op.Unlock()
	s.askMu.Lock()
	var a *ask
	for _, x := range s.asks {
		if x.id == id && x.env == env {
			a = x
		}
	}
	if a == nil {
		s.askMu.Unlock()
		return api.VolumeAsk{}, engine.NotFound("no request %q in environment %q", id, env)
	}
	state := a.state
	mach, vol, p, kind := a.machine, a.volume, a.path, a.kind
	// An answer that was given already: the same one again is the same answer; the opposite is too late.
	if state == api.VolumeAskAllowed || state == api.VolumeAskDenied {
		same := state == api.VolumeAskDenied && d.Decision == api.VolumeAskDeny ||
			state == api.VolumeAskAllowed && d.Decision == api.VolumeAskAllow && a.scope == scope && a.access == access
		v := a.view()
		s.askMu.Unlock()
		if same {
			return v, nil
		}
		return api.VolumeAsk{}, conflict(api.CodeAlreadyDecided, "the request was answered already (%s)", describeDecision(v))
	}
	s.askMu.Unlock()

	if d.Decision == api.VolumeAskDeny {
		if state == api.VolumeAskExpired {
			return s.askView(id), nil // nobody waits for it: there is nothing to refuse
		}
		s.askMu.Lock()
		s.denied[askKey(env, mach, vol, p)] = s.o.Now().Add(askDenyFor)
		s.askMu.Unlock()
		s.note(env, "decide", vol, mach, p, "person", "denied", "by "+by)
		s.endAsk(id, api.VolumeAskDenied, by)
		return s.askView(id), nil
	}

	if kind != api.VolumeShared && access == api.VolumeRW {
		return api.VolumeAsk{}, invalid("/access", "a %s volume is read-only in every machine", kind)
	}
	if state == api.VolumeAskExpired && scope == api.VolumeAskScopeOnce {
		return api.VolumeAsk{}, conflict(api.CodeVolumeAskExpired, "the program stopped waiting for this request; make the machine a member instead (scope member)")
	}
	if err := s.grant(ctx, env, mach, vol, p, scope, access); err != nil {
		s.note(env, "decide", vol, mach, p, "person", "failed", err.Error())
		return api.VolumeAsk{}, err
	}
	s.note(env, "decide", vol, mach, p, "person", "ok", fmt.Sprintf("allowed %s, %s, by %s", scope, access, by))
	s.askMu.Lock()
	if a.state == api.VolumeAskWaiting || a.state == api.VolumeAskExpired {
		wasWaiting := a.state == api.VolumeAskWaiting
		a.state, a.decidedBy, a.scope, a.access, a.ended = api.VolumeAskAllowed, by, scope, access, s.o.Now()
		if wasWaiting {
			if a.timer != nil {
				a.timer.Stop()
			}
			close(a.done)
		}
	}
	v := a.view()
	s.askMu.Unlock()
	s.notify()
	return v, nil
}

func (s *Service) askView(id string) api.VolumeAsk {
	s.askMu.Lock()
	defer s.askMu.Unlock()
	for _, x := range s.asks {
		if x.id == id {
			return x.view()
		}
	}
	return api.VolumeAsk{}
}

func describeDecision(v api.VolumeAsk) string {
	if v.State == api.VolumeAskDenied {
		return "denied by " + v.DecidedBy
	}
	return fmt.Sprintf("allowed %s, %s, by %s", v.Scope, v.Access, v.DecidedBy)
}

// grant gives the machine the volume as a person decided (the change lock is held): as a member for good, or as a member that lasts until
// the machine is seen stopped.
func (s *Service) grant(ctx context.Context, env, mach, vol, p, scope string, access api.VolumeAccess) error {
	s.mu.Lock()
	r := s.volLocked(env, vol)
	if r == nil {
		s.mu.Unlock()
		return engine.NotFound("no volume named %q in environment %q (it was deleted while the request waited)", vol, env)
	}
	kind := api.VolumeKind(r.Kind)
	_, already := r.memberFor(mach)
	s.mu.Unlock()
	spec := api.VolumeMemberSpec{Machine: mach, Path: p, Access: access}
	if kind != api.VolumeShared {
		spec.Access = "" // always read-only: the member says nothing
	}
	if scope == api.VolumeAskScopeMember {
		spec.Mount = api.MountAuto
		_, err := s.addMemberLocked(ctx, env, vol, spec, SourcePerson)
		return err
	}
	// Once: a member that mounts on demand, whose entry goes when the machine is seen stopped, and the mount.
	if fe := api.ValidateVolumeMembers("/members", kind, []api.VolumeMemberSpec{spec}); len(fe) > 0 {
		return fieldErrs(fe)
	}
	if already {
		// Somebody made the machine a member while the request waited: it only needs mounting.
		_, err := s.mountLocked(ctx, env, mach, vol, p, "guest")
		return err
	}
	s.mu.Lock()
	r = s.volLocked(env, vol)
	if r == nil {
		s.mu.Unlock()
		return engine.NotFound("no volume named %q in environment %q", vol, env)
	}
	if len(r.Members) >= api.MaxVolumeMembers {
		s.mu.Unlock()
		return engine.Conflict("volume %s has %d members, the most there are", vol, len(r.Members))
	}
	if k := env + "|" + mach; s.sessEnded[k] {
		// The machine stopped since it was allowed something once, and the reconcile loop has not ended that yet: what it was allowed then
		// is not what it is allowed now.
		delete(s.sessEnded, k)
		if e := s.d.Environments[env]; e != nil {
			for _, o := range e.Volumes {
				o.Members = slices.DeleteFunc(o.Members, func(m memberRec) bool {
					return m.Source == api.MemberSourceRequest && strings.EqualFold(m.Machine, mach)
				})
				s.pruneMountsLocked(o)
			}
		}
	}
	spec.Mount = api.MountOnDemand
	mem := memberOf(spec, kind, api.MemberSourceRequest)
	if ms := s.ms[env+"|"+mach]; ms != nil {
		mem.Boot = ms.boot // which start of the machine allowed it: it ends with that start, whatever the daemon was doing
	}
	r.Members = append(r.Members, mem)
	s.mu.Unlock()
	if _, err := s.mountLocked(ctx, env, mach, vol, p, "guest"); err != nil {
		s.mu.Lock()
		if r := s.volLocked(env, vol); r != nil {
			r.Members = slices.DeleteFunc(r.Members, func(m memberRec) bool {
				return m.Source == api.MemberSourceRequest && strings.EqualFold(m.Machine, mach)
			})
			s.pruneMountsLocked(r)
			_ = s.saveLocked()
		}
		s.mu.Unlock()
		return err
	}
	return nil
}

// endOnceGrants removes the members that a person allowed once, for machines that are not running (the machine was seen stopped, or is
// gone), and detaches what they had. ms is the machines of the environment now (the change lock is held).
func (s *Service) endOnceGrants(ctx context.Context, env string, ms []MachineInfo) bool {
	running := map[string]bool{}
	type ended struct{ vol, mach string }
	var gone []ended
	s.mu.Lock()
	for _, m := range ms {
		// A machine whose agent's session ended is a machine that stopped, even when it is running again by now.
		running[strings.ToLower(m.Name)] = m.Running && !s.sessEnded[env+"|"+m.Name]
	}
	if e := s.d.Environments[env]; e != nil {
		for _, r := range e.Volumes {
			r.Members = slices.DeleteFunc(r.Members, func(m memberRec) bool {
				if m.Source != api.MemberSourceRequest || running[strings.ToLower(m.Machine)] {
					return false
				}
				gone = append(gone, ended{r.Name, m.Machine})
				return true
			})
			if len(gone) > 0 {
				s.pruneMountsLocked(r)
			}
		}
		if len(gone) > 0 {
			_ = s.saveLocked()
		}
	}
	for _, m := range ms {
		delete(s.sessEnded, env+"|"+m.Name)
	}
	s.mu.Unlock()
	for _, g := range gone {
		s.note(env, "unmount", g.vol, g.mach, "", "daemon", "ok", "the machine stopped: what a person allowed once ends")
	}
	return len(gone) > 0
}

// endEnvAsks gives up the requests of an environment that is gone: nobody is left to answer them.
func (s *Service) endEnvAsks(env string) {
	s.askMu.Lock()
	var ids []string
	for _, a := range s.asks {
		if a.env == env && a.state == api.VolumeAskWaiting {
			ids = append(ids, a.id)
		}
	}
	s.askMu.Unlock()
	for _, id := range ids {
		s.endAsk(id, api.VolumeAskExpired, "daemon")
	}
}
