package volumes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/engine"
)

// The projection of config and secret volumes (docs/volumes.md): the daemon holds the files and pushes them to each member machine's
// guest agent, which writes them with a swap (internal/agent/guest/volumes_project.go). The daemon also serves the agent's control
// stream, through which a program in the machine asks for a mount (`wei-agent volume mount`).

// Projecting is the part of a Host that puts files into machines: the engine's VolumeProjector. A Host without it can't have config or
// secret volumes (their members are `unsupported`).
type Projecting interface {
	// Attach opens the control session of the machine's agent (the host's end).
	Attach(ctx context.Context, env, machine string) (*mux.Session, error)
	// Project has the agent hold the files. Unproject has it remove them.
	Project(ctx context.Context, env, machine, name string, p agentapi.VolumeProjection) (*agentapi.VolumeProjected, error)
	Unproject(ctx context.Context, env, machine, name string) error
	// OS says the machine's system ("" when unknown).
	OS(ctx context.Context, env, machine string) agentapi.GuestOS
	// Changes wakes the service when something about the machines changed (one starts or stops); nil: nothing does.
	Changes(ctx context.Context) <-chan struct{}
}

// volState is how a config or secret volume stands on one machine.
type volState struct {
	State  string
	Reason string
	Path   string
	Gen    int64
	// fp identifies what was pushed (generation, path, owner, mode): the same fingerprint is not pushed again on the same session.
	fp string
}

// machState is what the service knows of one machine's agent.
type machState struct {
	mu sync.Mutex // serializes the pushes to the machine

	ctrl *mux.Session
	// boot is which start of the machine the control session's agent said it was (guarded by the service's mu).
	boot   string
	states map[string]volState
	os     agentapi.GuestOS
	// tooOld: the agent has no volumes/1; it is not asked again before this time.
	tooOld  time.Time
	retries int
}

func (s *Service) machState(env, mach string) *machState {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := env + "|" + mach
	ms := s.ms[k]
	if ms == nil {
		ms = &machState{states: map[string]volState{}}
		s.ms[k] = ms
	}
	return ms
}

func (s *Service) dropMachState(env, mach string) {
	s.mu.Lock()
	ms := s.ms[env+"|"+mach]
	delete(s.ms, env+"|"+mach)
	s.mu.Unlock()
	if ms != nil {
		ms.mu.Lock()
		if ms.ctrl != nil {
			_ = ms.ctrl.Close()
		}
		ms.mu.Unlock()
	}
}

func (s *Service) dropEnvStates(env string) {
	s.mu.Lock()
	var gone []string
	for k := range s.ms {
		if strings.HasPrefix(k, env+"|") {
			gone = append(gone, strings.TrimPrefix(k, env+"|"))
		}
	}
	s.mu.Unlock()
	for _, m := range gone {
		s.dropMachState(env, m)
	}
}

// projStateLocked is how a config or secret volume stands on a machine (mu held).
func (s *Service) projStateLocked(env, mach, vol string) volState {
	if ms := s.ms[env+"|"+mach]; ms != nil {
		// The state map is the pusher's; a reader takes a copy under the service's lock, which the pusher also holds to write it.
		if st, ok := ms.states[vol]; ok {
			return st
		}
	}
	return volState{State: api.AttachPendingRestart, Reason: "not applied yet"}
}

func (s *Service) setState(ms *machState, vol string, st volState) {
	s.mu.Lock()
	ms.states[vol] = st
	s.mu.Unlock()
	s.notify()
}

// pruneSecrets forgets the values of volumes that are gone.
func (s *Service) pruneSecrets() {
	s.mu.Lock()
	keep := map[string]map[string]bool{}
	for env, e := range s.d.Environments {
		for _, v := range e.Volumes {
			if v.Kind == string(api.VolumeSecret) && !v.deleting {
				if keep[env] == nil {
					keep[env] = map[string]bool{}
				}
				keep[env][v.Name] = true
			}
		}
	}
	s.mu.Unlock()
	s.secrets.prune(keep)
}

// --- Subscribers ---------------------------------------------------------------------------------------------

// Subscribe returns a channel that is sent to (without blocking) whenever a volume or how it stands changes, and a function that ends
// the subscription.
func (s *Service) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.subMu.Lock()
	s.subs[ch] = struct{}{}
	s.subMu.Unlock()
	return ch, func() {
		s.subMu.Lock()
		delete(s.subs, ch)
		s.subMu.Unlock()
	}
}

func (s *Service) notify() {
	s.subMu.Lock()
	for ch := range s.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	s.subMu.Unlock()
}

// Overview is the volumes of every environment that has any: the `volumes` event of the state stream.
func (s *Service) Overview(ctx context.Context) api.VolumesOverview {
	s.mu.Lock()
	var envs []string
	for env, e := range s.d.Environments {
		if len(e.Volumes) > 0 {
			envs = append(envs, env)
		}
	}
	s.mu.Unlock()
	slices.Sort(envs)
	out := api.VolumesOverview{Volumes: []api.Volume{}, Requests: s.allRequests(), Settings: s.Settings()}
	for _, env := range envs {
		vols, err := s.List(ctx, env)
		if err != nil {
			continue // the environment is gone: its volumes go at the next pass
		}
		out.Volumes = append(out.Volumes, vols...)
	}
	return out
}

// --- Pushing ---------------------------------------------------------------------------------------------------

// wantProj is a config or secret volume that a machine is to hold now.
type wantProj struct {
	rec    *record
	ef     effective
	member memberRec
	gen    int64
}

func (s *Service) retrySoon(ms *machState) {
	d := s.o.Retry
	if d <= 0 {
		d = 2 * time.Second
	}
	ms.retries++
	for i := 1; i < ms.retries && d < 15*time.Second; i++ {
		d *= 2
	}
	if d > 15*time.Second {
		d = 15 * time.Second
	}
	time.AfterFunc(d, s.wake)
}

// projectMachine brings what the machine's agent holds to what the records say: the files of the config and secret volumes it is a
// member of (and has mounted) are pushed when they changed, and those it holds of volumes it is no longer a member of are removed.
// It also keeps the control session of the agent attached while the machine runs and is a member of any volume, for that is where a
// program's request to mount comes in.
func (s *Service) projectMachine(ctx context.Context, env, mach string) {
	if s.pj == nil {
		s.markUnsupported(env, mach, "this daemon's engine can't put files into machines")
		return
	}
	ms := s.machState(env, mach)
	ms.mu.Lock()
	defer ms.mu.Unlock()

	infos, err := s.o.Host.Machines(ctx, env)
	if err != nil {
		return
	}
	running, exists := false, false
	for _, m := range infos {
		if strings.EqualFold(m.Name, mach) {
			running, exists = m.Running, true
		}
	}
	if !exists {
		return
	}

	s.mu.Lock()
	list, _ := s.effectiveAllLocked(env, mach)
	var wants []wantProj
	member := false
	for _, ef := range list {
		member = true
		if !isFilesKind(ef.rec.Kind) {
			continue
		}
		if !ef.mounted {
			ms.states[ef.rec.Name] = volState{State: api.AttachDetached}
			continue
		}
		wants = append(wants, wantProj{rec: ef.rec, ef: ef, member: ef.member, gen: ef.rec.Generation})
	}
	var have []projectedRec
	if e := s.d.Environments[env]; e != nil {
		have = slices.Clone(e.Projected[mach])
	}
	// A machine that is a member of nothing has no use for the control session, unless a program in it may ask for a volume it is not a
	// member of (volumes.ask_nonmembers): then the session is kept for as long as the environment has a volume to ask for.
	asking := false
	if e := s.d.Environments[env]; e != nil && s.o.AskNonMembers {
		asking = slices.ContainsFunc(e.Volumes, func(v *record) bool { return !v.deleting })
	}
	s.mu.Unlock()
	if !member && len(have) == 0 && !asking {
		if ms.ctrl != nil {
			_ = ms.ctrl.Close()
			ms.ctrl = nil
		}
		return
	}

	if !running {
		// The agent goes with the machine; what it holds on a disk stays, and the next start brings it up to date.
		if ms.ctrl != nil {
			_ = ms.ctrl.Close()
			ms.ctrl = nil
		}
		s.mu.Lock()
		ms.states = map[string]volState{}
		s.mu.Unlock()
		for _, w := range wants {
			s.setState(ms, w.rec.Name, volState{State: api.AttachPendingRestart, Reason: "the machine is stopped; it gets the files when it starts"})
		}
		return
	}
	if time.Now().Before(ms.tooOld) {
		for _, w := range wants {
			s.setState(ms, w.rec.Name, volState{State: api.AttachUnsupported, Reason: tooOldReason})
		}
		return
	}

	// The control session first: it is also the proof that the agent is there and new enough.
	if ms.ctrl == nil || isDone(ms.ctrl) {
		sess, err := s.pj.Attach(ctx, env, mach)
		if err != nil {
			s.attachFailed(ms, wants, err)
			return
		}
		if sess.Peer.Boot == "" {
			// An agent that does not say which start of the machine it is can't tell a grant that ended with a stop from one that did
			// not (the daemon could not know whether the machine started again while it was down): it is too old, and is replaced at the
			// next up like any other outdated agent.
			_ = sess.Close()
			ms.tooOld = time.Now().Add(5 * time.Minute)
			for _, w := range wants {
				s.setState(ms, w.rec.Name, volState{State: api.AttachUnsupported, Reason: tooOldNoStartReason})
			}
			return
		}
		ms.ctrl = sess
		ms.retries = 0
		s.mu.Lock()
		ms.states = map[string]volState{} // a new session: the agent may be a new process, so everything is pushed again
		ms.boot = sess.Peer.Boot
		stale := s.staleGrantsLocked(env, mach, ms.boot)
		if stale {
			s.sessEnded[env+"|"+mach] = true // the machine started again since it was allowed something once
		}
		s.mu.Unlock()
		if stale {
			s.wake()
		}
		go s.serveControl(env, mach, ms, sess)
	}
	if ms.os == "" {
		ms.os = s.pj.OS(ctx, env, mach)
	}

	// Push.
	failed := false
	for _, w := range wants {
		if ctx.Err() != nil {
			return
		}
		path, why := projectionPath(w.ef, ms.os)
		if why != "" {
			s.setState(ms, w.rec.Name, volState{State: api.AttachError, Reason: why})
			continue
		}
		fp := fmt.Sprintf("%d|%s|%s|%s", w.gen, path, w.member.Owner, w.member.Mode)
		s.mu.Lock()
		cur, ok := ms.states[w.rec.Name]
		s.mu.Unlock()
		if ok && cur.fp == fp && cur.State == api.AttachAttached {
			continue
		}
		proj := agentapi.VolumeProjection{Kind: w.rec.Kind, Path: path, Version: w.gen, Owner: w.member.Owner, Mode: w.member.Mode}
		s.mu.Lock()
		files := s.filesLocked(env, w.rec)
		s.mu.Unlock()
		keys := make([]string, 0, len(files))
		for k := range files {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			proj.Files = append(proj.Files, agentapi.VolumeProjectionFile{Name: k, Data: files[k]})
		}
		out, err := s.pj.Project(ctx, env, mach, w.rec.Name, proj)
		if err != nil {
			st := volState{State: api.AttachError, Reason: reasonOf(err)}
			switch {
			case errors.Is(err, host.ErrAgentTooOld):
				st = volState{State: api.AttachUnsupported, Reason: tooOldReason}
				ms.tooOld = time.Now().Add(5 * time.Minute)
			case errors.Is(err, host.ErrVolumesUnsupported):
				st = volState{State: api.AttachUnsupported, Reason: reasonOf(err)}
			default:
				failed = true // the next pass tries again
			}
			s.setState(ms, w.rec.Name, st)
			s.note(env, "project", w.rec.Name, mach, path, "daemon", "failed", st.Reason)
			continue
		}
		s.setState(ms, w.rec.Name, volState{State: api.AttachAttached, Path: path, Gen: w.gen, fp: fp})
		s.setProjected(env, mach, w.rec.Name, path, true)
		if out.Changed {
			detail := fmt.Sprintf("%d file(s), generation %d", out.Files, w.gen)
			if out.Protection != "" {
				detail += "; " + out.Protection
			}
			s.note(env, "project", w.rec.Name, mach, path, "daemon", "ok", detail)
		}
	}

	// Take away what the machine is no longer to hold.
	for _, h := range have {
		if slices.ContainsFunc(wants, func(w wantProj) bool { return w.rec.Name == h.Volume }) {
			continue
		}
		if err := s.pj.Unproject(ctx, env, mach, h.Volume); err != nil && !errors.Is(err, host.ErrAgentTooOld) {
			failed = true
			s.note(env, "unproject", h.Volume, mach, h.Path, "daemon", "failed", reasonOf(err))
			continue
		}
		s.setProjected(env, mach, h.Volume, h.Path, false)
		s.mu.Lock()
		delete(ms.states, h.Volume)
		s.mu.Unlock()
		s.note(env, "unproject", h.Volume, mach, h.Path, "daemon", "ok", "the machine is no longer a member; its files were removed")
	}
	if failed {
		s.retrySoon(ms)
	}
}

const tooOldNoStartReason = "the guest agent in the machine is too old for volumes (it does not say which start of the machine it is): update it (wei agent update; the next up does it), then it gets the files"

const tooOldReason = "the guest agent in the machine is too old for config and secret volumes (it has no volumes/1): update it (wei agent update), then it gets the files"

func isDone(sess *mux.Session) bool {
	select {
	case <-sess.Done():
		return true
	default:
		return false
	}
}

// reasonOf is the sentence for a person about an error: the agent's own words, which never carry a value (the agent has none of the
// text it was sent in its errors).
func reasonOf(err error) string {
	var re *host.RemoteError
	if errors.As(err, &re) {
		return re.Message
	}
	msg := err.Error()
	if i := strings.Index(msg, "\n"); i >= 0 {
		msg = msg[:i]
	}
	return msg
}

func (s *Service) attachFailed(ms *machState, wants []wantProj, err error) {
	st := volState{State: api.AttachPendingRestart, Reason: "the machine's agent can't be reached yet: " + reasonOf(err)}
	switch {
	case errors.Is(err, host.ErrAgentTooOld):
		st = volState{State: api.AttachUnsupported, Reason: tooOldReason}
		ms.tooOld = time.Now().Add(5 * time.Minute)
	default:
		s.retrySoon(ms)
	}
	for _, w := range wants {
		s.setState(ms, w.rec.Name, st)
	}
}

func (s *Service) markUnsupported(env, mach, why string) {
	s.mu.Lock()
	list, _ := s.effectiveAllLocked(env, mach)
	ms := s.ms[env+"|"+mach]
	if ms == nil {
		ms = &machState{states: map[string]volState{}}
		s.ms[env+"|"+mach] = ms
	}
	for _, ef := range list {
		if isFilesKind(ef.rec.Kind) && ef.mounted {
			ms.states[ef.rec.Name] = volState{State: api.AttachUnsupported, Reason: why}
		}
	}
	s.mu.Unlock()
}

// projectionPath is where a config or secret volume appears in a machine of the given system, or what is wrong with the path.
func projectionPath(ef effective, os agentapi.GuestOS) (path, why string) {
	path = ef.path
	explicit := ef.explicit
	windows := os == agentapi.OSWindows
	if ef.rec != nil && ef.rec.Skill != "" {
		// A plugin's skill is at the skills folder of the system the machine has.
		if windows {
			return api.PluginSkillWindowsPath(pluginOwner(ef.rec), ef.rec.Skill), ""
		}
		return api.PluginSkillPath(pluginOwner(ef.rec), ef.rec.Skill), ""
	}
	switch {
	case !explicit && windows:
		return api.DefaultWindowsVolumePath(ef.rec.Name), ""
	case windows && !api.IsWindowsVolumePath(path):
		return "", fmt.Sprintf("the path %s is a Unix path and the machine is a Windows machine: give this member a Windows path (C:\\ProgramData\\app)", path)
	case !windows && api.IsWindowsVolumePath(path):
		return "", fmt.Sprintf("the path %s is a Windows path and the machine is not a Windows machine: give this member a Unix path", path)
	}
	return path, ""
}

// setProjected records that the machine's agent holds (on) or no longer holds (off) the files of a volume.
func (s *Service) setProjected(env, mach, vol, path string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.envLocked(env, true)
	cur := e.Projected[mach]
	i := slices.IndexFunc(cur, func(p projectedRec) bool { return p.Volume == vol })
	switch {
	case on && i < 0:
		cur = append(cur, projectedRec{Volume: vol, Path: path})
	case on && cur[i].Path != path:
		cur[i].Path = path
	case !on && i >= 0:
		cur = slices.Delete(cur, i, i+1)
	default:
		return
	}
	if e.Projected == nil {
		e.Projected = map[string][]projectedRec{}
	}
	if len(cur) == 0 {
		delete(e.Projected, mach)
	} else {
		e.Projected[mach] = cur
	}
	if len(e.Volumes) == 0 && len(e.Projected) == 0 {
		delete(s.d.Environments, env)
	}
	_ = s.saveLocked()
}

// --- The agent's requests ----------------------------------------------------------------------------------------

// serveControl serves the streams that the agent opens on the control session: a program asked for a mount, an unmount or a list. The
// machine is the one the session belongs to; nothing in a request names it.
func (s *Service) serveControl(env, mach string, ms *machState, sess *mux.Session) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-sess.Done(); cancel() }()
	for {
		st, _, err := sess.Accept(ctx)
		if err != nil {
			break
		}
		go s.handleRequest(ctx, env, mach, st)
	}
	// The agent is gone (the machine stopped or restarted, the agent was updated): what it holds is as it was, but the next session
	// pushes again.
	ms.mu.Lock()
	if ms.ctrl == sess {
		ms.ctrl = nil
	}
	ms.mu.Unlock()
	s.mu.Lock()
	s.sessEnded[env+"|"+mach] = true
	s.mu.Unlock()
	s.wake()
}

func writeReply(w io.Writer, r agentapi.VolumesReply) {
	b, _ := json.Marshal(r)
	_, _ = w.Write(append(b, '\n'))
	// The end of the answer is a fin, not a reset: a close without one drops what the agent has not read yet.
	if st, ok := w.(*mux.Stream); ok {
		_ = st.CloseWrite()
		_ = st.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.Copy(io.Discard, st) // until the agent has taken it and closed
	}
}

// cleanText shortens text from the machine for the audit and removes control characters: it is the machine's word, never a decision.
func cleanText(s string, n int) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= n {
			break
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			r = ' '
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (s *Service) handleRequest(ctx context.Context, env, mach string, st *mux.Stream) {
	defer func() { _ = st.Close() }()
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := agentapi.ReadVolumesLine(st)
	if err != nil {
		return
	}
	_ = st.SetReadDeadline(time.Time{})
	var req agentapi.VolumesRequest
	if json.Unmarshal(line, &req) != nil {
		writeReply(st, agentapi.VolumesReply{Code: agentapi.CodeBadRequest, Reason: "the request is not understood"})
		return
	}
	prog := ""
	if p := req.Program; p != nil {
		prog = fmt.Sprintf("%s (user %s, pid %d)", cleanText(p.Name, 64), cleanText(p.User, 32), p.PID)
	}
	if err := req.Check(); err != nil {
		s.note(env, "refuse", cleanText(req.Volume, 63), mach, cleanText(req.Path, 255), "guest", "refused", cleanText(err.Error(), 200)+"; asked by "+prog)
		writeReply(st, agentapi.VolumesReply{Code: agentapi.CodeBadRequest, Reason: err.Error()})
		return
	}
	// A request that waits for a person has its own limit (AskHold); the context is only a backstop for the others.
	rctx, cancel := context.WithTimeout(ctx, s.o.AskHold+time.Minute)
	defer cancel()
	s.note(env, "request", req.Volume, mach, req.Path, "guest", "ok", req.Op+", asked by "+prog)
	var rep agentapi.VolumesReply
	switch req.Op {
	case agentapi.VolumesOpMount:
		var asker *api.VolumeAskProgram
		if p := req.Program; p != nil {
			asker = &api.VolumeAskProgram{Name: p.Name, PID: p.PID, User: p.User}
		}
		mv, err := s.GuestMount(rctx, env, mach, req.Volume, req.Path, asker)
		if err != nil {
			rep = replyFor(err)
		} else {
			e := entryOf(mv)
			rep = agentapi.VolumesReply{OK: true, Volume: &e}
		}
	case agentapi.VolumesOpUnmount:
		mv, err := s.Unmount(rctx, env, mach, req.Volume, "guest")
		if err != nil {
			rep = replyFor(err)
		} else {
			e := entryOf(mv)
			rep = agentapi.VolumesReply{OK: true, Volume: &e}
		}
	default:
		mvs, err := s.MachineVolumes(rctx, env, mach)
		if err != nil {
			rep = replyFor(err)
		} else {
			rep = agentapi.VolumesReply{OK: true}
			for _, v := range mvs.Volumes {
				rep.Volumes = append(rep.Volumes, entryOf(v))
			}
		}
	}
	writeReply(st, rep)
}

func entryOf(v api.MachineVolume) agentapi.VolumesEntry {
	return agentapi.VolumesEntry{Volume: string(v.Volume), Kind: string(v.Kind), Path: v.Path, Access: string(v.Access), State: v.State, Reason: v.Reason}
}

// replyFor turns an error of the service into the sentence and code the machine's program gets.
func replyFor(err error) agentapi.VolumesReply {
	var ref *Refusal
	if errors.As(err, &ref) {
		return agentapi.VolumesReply{Code: ref.Code, Reason: ref.Message}
	}
	var ee *engine.Error
	if errors.As(err, &ee) {
		code := ee.Code
		if code == "" {
			switch ee.Kind {
			case engine.KindNotFound:
				code = agentapi.CodeNotFound
			case engine.KindInvalid:
				code = agentapi.CodeBadRequest
			case engine.KindConflict:
				code = agentapi.CodeConflict
			default:
				code = agentapi.CodeUnavailable
			}
		}
		return agentapi.VolumesReply{Code: code, Reason: ee.Message}
	}
	return agentapi.VolumesReply{Code: agentapi.CodeUnavailable, Reason: err.Error()}
}

// bootsDiffer says whether two starts of a machine, as the agent names them, are different. Windows says the instant it started, in
// seconds, which differs by a second or two between calls; any other name must be the same.
func bootsDiffer(a, b string) bool {
	x, err1 := strconv.ParseInt(a, 10, 64)
	y, err2 := strconv.ParseInt(b, 10, 64)
	if err1 == nil && err2 == nil {
		d := x - y
		return d > 15 || d < -15
	}
	return a != b
}

// staleGrantsLocked says whether a machine has a member that a person allowed once in another start of the machine than the one that is
// running (mu held). A grant recorded with no start (the daemon of an earlier build did not keep one) can't be shown to be of this start,
// so it is stale; a session that says no start is not accepted at all (see tooOldNoStartReason).
func (s *Service) staleGrantsLocked(env, mach, boot string) bool {
	e := s.d.Environments[env]
	if e == nil {
		return false
	}
	for _, r := range e.Volumes {
		for _, m := range r.Members {
			if m.Source == api.MemberSourceRequest && strings.EqualFold(m.Machine, mach) && bootsDiffer(m.Boot, boot) {
				return true
			}
		}
	}
	return false
}
