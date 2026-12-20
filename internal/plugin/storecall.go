package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
)

// The daemon's reads of a log store that is a plugin (.agents/docs/design/observability-plugins.md, "O2 plan"): the plugin whose manifest says
// `otlp_query` keeps what the sinks' deliveries bring, and the Logs and Telemetry tabs, the command line and the AI tools read it through
// the daemon, as the daemon's calls to its endpoint `store`. A store that is stopped is started by a person's read (`reads_while_stopped`),
// and a destroyed machine's records are forgotten through tombstones that wait for the plugin to be up.

// WakeFor is how long a read holds a stopped store up (the plugin then stops by the rule of every plugin: Options.Grace after it has no reason to run).
const WakeFor = 5 * time.Minute

// wakeWait is how long a read waits for a store it started to answer.
const wakeWait = 20 * time.Second

// noStore is the refusal for an environment that has no store to ask.
func noStore(env, why string) error {
	return &logstore.NoStoreError{Env: env, Reason: why}
}

const turnItOn = "turn on the plugin " + api.LogsPlugin + " (the IMBH log store) for this environment: the Plugins tab of the environment, or `wei plugin enable " + api.LogsPlugin + "`"

// woken says whether a read or a forgetting holds the plugin up.
func (s *Service) woken(r *rt) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now().Before(r.wakeUntil)
}

// storeRT is the plugin of the environment that is its primary store: enabled, with the manifest's `otlp_query`. The first by name, if there are several.
func (s *Service) storeRT(env string) *rt {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best *rt
	for _, r := range s.rts {
		if r.env != env || !r.m.IsQuery() || s.data.Plugins[env][r.m.Name] == nil {
			continue
		}
		if best == nil || r.m.Name < best.m.Name {
			best = r
		}
	}
	return best
}

// HasStore says whether an environment has a plugin that keeps its logs turned on (running or not).
func (s *Service) HasStore(env string) bool { return s.storeRT(env) != nil }

// wake holds the plugin up for WakeFor from now and has the loop look at it.
func (s *Service) wake(ctx context.Context, r *rt) {
	s.mu.Lock()
	r.wakeUntil = s.now().Add(WakeFor)
	if r.state == api.PluginStopped {
		r.idleSince = time.Time{}
	}
	s.mu.Unlock()
	s.reconcileSoon(ctx)
}

// waitRunning waits for the plugin to answer, for at most wakeWait.
func (s *Service) waitRunning(ctx context.Context, r *rt) (string, string) {
	deadline := time.Now().Add(wakeWait)
	for {
		st, why := s.stateOf(r)
		if st == api.PluginRunning || st == api.PluginError || time.Now().After(deadline) {
			return st, why
		}
		select {
		case <-ctx.Done():
			return st, why
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// StoreCall carries one request of the store protocol (internal/logstore/remote) to the environment's store plugin and returns the answer's body. machine
// is the machine the call is about ("" for a call about the whole store): a plugin that the person turned on for other machines refuses to keep this one's.
// With wake, a stopped store that has `reads_while_stopped` is started and waited for; without it a stopped store is a refusal (the journal's follower
// writes only while a machine runs, so a stopped store is a machine that has nothing to write).
//
// The errors that mean "there is no store to ask now" are *logstore.NoStoreError, which are logstore.ErrUnavailable: the API says 503 log_store_unavailable.
func (s *Service) StoreCall(ctx context.Context, env, machine string, wake bool, body []byte) ([]byte, error) {
	r := s.storeRT(env)
	if r == nil {
		return nil, noStore(env, "no log store is turned on for this environment: "+turnItOn)
	}
	s.mu.Lock()
	inScope := machine == "" || s.machineInScopeLocked(r, machine)
	s.mu.Unlock()
	if !inScope {
		return nil, noStore(env, "the log store of this environment was turned on for other machines, not "+clip(machine)+" (its machines are in the Plugins tab)")
	}
	st, why := s.stateOf(r)
	if st != api.PluginRunning && wake && r.m.ReadsWhileStopped && st != api.PluginError {
		s.wake(ctx, r)
		st, why = s.waitRunning(ctx, r)
	} else if st == api.PluginRunning && wake && r.m.ReadsWhileStopped {
		// A store that was started by a read stays up while it is read (WakeFor after the last read); one that runs because a machine does is not held up
		// by reads: it stops its grace after the last machine.
		s.mu.Lock()
		if s.now().Before(r.wakeUntil) {
			r.wakeUntil = s.now().Add(WakeFor)
		}
		s.mu.Unlock()
	}
	if st != api.PluginRunning {
		text := "the log store (the plugin " + r.m.Name + ") is " + st
		if why != "" {
			text += ": " + oneLine(why, 200)
		}
		if st == api.PluginStarting {
			text = "the log store is starting (" + oneLine(why, 160) + "); try again in a few seconds"
			if why == "" {
				text = "the log store is starting; try again in a few seconds"
			}
		}
		ns := noStore(env, text).(*logstore.NoStoreError)
		ns.Asleep = st == api.PluginStopped
		return nil, ns
	}
	ep, ok := r.m.EndpointNamed(r.m.OTLPQuery.Store)
	if !ok {
		return nil, noStore(env, "the plugin "+r.m.Name+" has no store endpoint")
	}
	a, err := s.daemonCall(ctx, r, ep, body)
	if err != nil {
		return nil, err
	}
	return a, nil
}

// daemonCall makes one POST of the daemon's to an endpoint of the plugin, through the dispatcher (the manifest's method, path and limits, the rate, the
// permission and the plugin's state all apply), and returns the body of a 200 answer.
func (s *Service) daemonCall(ctx context.Context, r *rt, ep Endpoint, body []byte) ([]byte, error) {
	u, _ := url.ParseRequestURI(ep.Path)
	req := &http.Request{Method: http.MethodPost, URL: u, Header: http.Header{"Content-Type": {"application/json"}}, ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}
	a, ref := s.dispatch(ctx, r, r.m.Endpoints, Caller{Kind: api.PluginCallerDaemon}, req)
	s.count(r, a, ref)
	switch {
	case ref != nil && ref.Code == api.CodePluginDown:
		return nil, noStore(r.env, "the log store is not answering: "+oneLine(ref.Message, 200))
	case ref != nil && ref.Status == http.StatusForbidden:
		return nil, noStore(r.env, "the log store may not be used: "+oneLine(ref.Message, 240))
	case ref != nil:
		return nil, &Refusal{Status: ref.Status, Code: ref.Code, Message: ref.Message}
	case a.Status != http.StatusOK:
		return nil, noStore(r.env, "the log store answered "+http.StatusText(a.Status)+": "+oneLine(string(a.Body), 200))
	}
	return a.Body, nil
}

// ---- forgetting a machine ----

// forgetRec is a machine whose records the daemon has asked the store to delete and has not seen it done.
type forgetRec struct {
	Machine string    `json:"machine"`
	At      time.Time `json:"at"`
}

// Forget implements logstore.Forgetter's part: the machine is gone (destroyed), and every store plugin of the environment is to delete what it holds of it. It writes
// a tombstone and returns: the daemon never waits for a plugin that sleeps, and never fails because it does. The loop wakes the plugin and calls its `forget` endpoint;
// the tombstone is removed when the plugin answers.
func (s *Service) Forget(env, machine string) {
	s.mu.Lock()
	added := false
	for _, r := range s.rts {
		if r.env != env || !r.m.IsQuery() || s.data.Plugins[env][r.m.Name] == nil || r.m.OTLPQuery.Forget == "" {
			continue
		}
		if s.data.Forgets == nil {
			s.data.Forgets = map[string]map[string][]forgetRec{}
		}
		if s.data.Forgets[env] == nil {
			s.data.Forgets[env] = map[string][]forgetRec{}
		}
		recs := s.data.Forgets[env][r.m.Name]
		if !slices.ContainsFunc(recs, func(f forgetRec) bool { return f.Machine == machine }) {
			s.data.Forgets[env][r.m.Name] = append(recs, forgetRec{Machine: machine, At: s.now().UTC()})
			added = true
		}
	}
	if added {
		_ = s.data.save(s.o.Dir)
	}
	s.mu.Unlock()
	if added {
		s.reconcileSoon(context.Background())
	}
}

// Tombstones says how many machines each store plugin of the environment still has to forget (tests, and the card).
func (s *Service) Tombstones(env string) map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for name, recs := range s.data.Forgets[env] {
		out[name] = len(recs)
	}
	return out
}

// dropForgets removes the tombstones of an environment (name "": every plugin's) with its data.
func (s *Service) dropForgetsLocked(env, name string) {
	if name == "" {
		delete(s.data.Forgets, env)
		return
	}
	if m := s.data.Forgets[env]; m != nil {
		delete(m, name)
		if len(m) == 0 {
			delete(s.data.Forgets, env)
		}
	}
}

// pumpForgets is run by the loop: for each store plugin that has tombstones it holds the plugin up, and when it answers, sends the forgets one by one and removes
// the ones that were taken. At most one pump runs for a plugin.
func (s *Service) pumpForgets(ctx context.Context) {
	type job struct {
		r    *rt
		recs []forgetRec
	}
	var jobs []job
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	for env, byPlugin := range s.data.Forgets {
		for name, recs := range byPlugin {
			r := s.rts[key(env, name)]
			if r == nil || len(recs) == 0 || r.forgetting {
				continue
			}
			if r.state == api.PluginError {
				continue // a plugin that is in error is not started for this; the tombstone waits for the person to turn it on again
			}
			if r.state != api.PluginRunning {
				// Hold it up for the minutes it takes (the loop starts it); the next turn finds it running.
				if !s.now().Before(r.wakeUntil) || r.state == api.PluginStopped {
					r.wakeUntil = s.now().Add(WakeFor)
				}
				continue
			}
			r.forgetting = true
			r.wakeUntil = s.now().Add(WakeFor)
			jobs = append(jobs, job{r, slices.Clone(recs)})
		}
	}
	s.mu.Unlock()
	for _, j := range jobs {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				j.r.forgetting = false
				s.mu.Unlock()
			}()
			ep, ok := j.r.m.EndpointNamed(j.r.m.OTLPQuery.Forget)
			if !ok {
				return
			}
			for _, f := range j.recs {
				body, _ := json.Marshal(map[string]string{"machine": f.Machine})
				if _, err := s.daemonCall(ctx, j.r, ep, body); err != nil {
					if ctx.Err() == nil {
						s.log.Debug("plugins: the store could not forget a machine yet", "environment", j.r.env, "plugin", j.r.m.Name, "machine", f.Machine, "error", err)
					}
					return
				}
				s.mu.Lock()
				recs := s.data.Forgets[j.r.env][j.r.m.Name]
				recs = slices.DeleteFunc(slices.Clone(recs), func(x forgetRec) bool { return x.Machine == f.Machine })
				if s.data.Forgets[j.r.env] != nil {
					if len(recs) == 0 {
						delete(s.data.Forgets[j.r.env], j.r.m.Name)
						if len(s.data.Forgets[j.r.env]) == 0 {
							delete(s.data.Forgets, j.r.env)
						}
					} else {
						s.data.Forgets[j.r.env][j.r.m.Name] = recs
					}
				}
				_ = s.data.save(s.o.Dir)
				s.mu.Unlock()
				s.note(j.r.env, "forget", j.r.m.Name, "daemon", api.OutcomeOK, "the records of the machine "+clip(f.Machine)+" were deleted")
			}
		}()
	}
}

// jobEnvOf is the environment of a plugin's process beyond the container's own: the proxy's variables, and for a built-in plugin with typed settings the
// values it is given as WEI_SETTING_<NAME> (a third party's come in its argv, through the shim).
func (s *Service) jobEnvOf(r *rt) map[string]string {
	env := s.proxyEnvOf(r)
	if r.p.Package != nil {
		return env
	}
	out := map[string]string{}
	for k, v := range env {
		out[k] = v
	}
	if s.o.HostMiB != nil {
		if n := s.o.HostMiB(); n > 0 {
			out["WEI_HOST_MEMORY_MIB"] = strconv.FormatInt(n, 10)
		}
	}
	if len(r.m.SettingDefs) == 0 {
		return out
	}
	for k, v := range r.m.EffectiveSettings(s.settingsOf(r.env, r.m.Name)) {
		out[manifest.SettingEnv(k)] = strings.TrimSpace(v)
	}
	return out
}
