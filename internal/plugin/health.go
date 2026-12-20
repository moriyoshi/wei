package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/moriyoshi/wei/api"
)

// The health probe (.agents/docs/design/plugins.md, "As built: phase 1b"). Every plugin's manifest names a health endpoint: a GET that only the
// daemon (and a person, through the API) may call. The plugin answers with a detailed status, the daemon parses it as it parses anything it
// did not make, keeps the last answer and the changes it has seen, and shows them. Health is for diagnosis: it does not stop or restart a
// plugin and does not change what inspection does; the timers of supervision (the grace, the wait for the plugin to answer, the back-off, the
// breaker) stay as they are.

// Report is what a plugin's health endpoint answers (the plugin's side of the wire).
type Report struct {
	// Status is the plugin's own view of itself: ok, degraded or failing.
	Status string  `json:"status"`
	Checks []Check `json:"checks"`
}

// Check is one thing a plugin checks about itself.
type Check struct {
	Name   string     `json:"name"`
	State  string     `json:"state"`
	Detail string     `json:"detail,omitempty"`
	Since  *time.Time `json:"since,omitempty"`
	Value  *float64   `json:"value,omitempty"`
	Unit   string     `json:"unit,omitempty"`
}

// Worst returns the report's overall state: the worst of Status and of the checks (a plugin that says ok with a failing check is failing).
func (r Report) Worst() string {
	w := r.Status
	for _, c := range r.Checks {
		if api.PluginHealthRank(c.State) > api.PluginHealthRank(w) {
			w = c.State
		}
	}
	if w == "" {
		return api.PluginHealthOK
	}
	return w
}

// A Probe check is the one the daemon adds itself when the plugin did not answer in a way it could use.
const probeCheck = "probe"

// ParseHealth parses a health answer from a plugin. The text is the plugin's word: names are checked, details are cleaned of what a line of a
// log or a page should not carry (control and format characters, invalid UTF-8) and clipped, numbers must be finite, times must be plausible,
// and a field the daemon does not know is refused, naming it. An answer that is refused here is a probe that failed.
func ParseHealth(body []byte, now time.Time) (status string, checks []api.PluginHealthCheck, err error) {
	if len(body) > api.MaxHealthBodyBytes {
		return "", nil, fmt.Errorf("the answer is larger than %d bytes", api.MaxHealthBodyBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var rep Report
	if err := dec.Decode(&rep); err != nil {
		return "", nil, fmt.Errorf("it is not a health report: %s", cleanText(err.Error(), 120))
	}
	if dec.More() {
		return "", nil, errors.New("it has more than one value")
	}
	if !knownHealth(rep.Status) {
		return "", nil, fmt.Errorf("status: %s is not ok, degraded or failing", quoteClip(rep.Status))
	}
	if len(rep.Checks) > api.MaxHealthChecks {
		return "", nil, fmt.Errorf("checks: %d checks, at most %d", len(rep.Checks), api.MaxHealthChecks)
	}
	seen := map[string]bool{}
	checks = []api.PluginHealthCheck{}
	for i, c := range rep.Checks {
		at := fmt.Sprintf("checks/%d", i)
		if err := checkHealthName(c.Name); err != nil {
			return "", nil, fmt.Errorf("%s/name: %w", at, err)
		}
		if seen[c.Name] {
			return "", nil, fmt.Errorf("%s/name: %q is used twice", at, c.Name)
		}
		seen[c.Name] = true
		if !knownHealth(c.State) {
			return "", nil, fmt.Errorf("%s/state: %s is not ok, degraded or failing", at, quoteClip(c.State))
		}
		out := api.PluginHealthCheck{Name: c.Name, State: c.State, Detail: cleanText(c.Detail, api.MaxHealthDetail)}
		if c.Value != nil {
			if math.IsNaN(*c.Value) || math.IsInf(*c.Value, 0) {
				return "", nil, fmt.Errorf("%s/value: is not a finite number", at)
			}
			v := *c.Value
			out.Value = &v
			out.Unit = cleanText(c.Unit, api.MaxHealthUnit)
		} else if c.Unit != "" {
			return "", nil, fmt.Errorf("%s/unit: a unit without a value", at)
		}
		// A time the plugin gives is shown as it is only when it is plausible: after 2000 and not more than a day ahead of the daemon.
		if c.Since != nil && c.Since.Year() >= 2000 && c.Since.Before(now.Add(24*time.Hour)) {
			t := c.Since.UTC()
			out.Since = &t
		}
		checks = append(checks, out)
	}
	return rep.Status, checks, nil
}

func knownHealth(s string) bool {
	return s == api.PluginHealthOK || s == api.PluginHealthDegraded || s == api.PluginHealthFailing
}

func checkHealthName(s string) error {
	if s == "" || len(s) > api.MaxHealthCheckName {
		return fmt.Errorf("%s is not 1 to %d characters", quoteClip(s), api.MaxHealthCheckName)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || (c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') && i > 0) {
			return fmt.Errorf("%s is not lower-case letters, digits, '.', '_' and '-', a letter first", quoteClip(s))
		}
	}
	return nil
}

func quoteClip(s string) string { return fmt.Sprintf("%q", cleanText(s, 40)) }

// cleanText makes text of a plugin fit for one line of a log or a page: invalid UTF-8 is replaced, control, format (such as the characters
// that turn text around) and private-use characters are dropped, runs of blanks become one space, and what is longer than max runes is cut with
// an ellipsis.
func cleanText(s string, max int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	rs := make([]rune, 0, min(len(s), max+1))
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			space = len(rs) > 0
			continue
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Co, r), r == 0xFFFE || r == 0xFFFF:
			continue
		}
		if space {
			rs = append(rs, ' ')
			space = false
		}
		rs = append(rs, r)
		if len(rs) > max+1 {
			break
		}
	}
	if len(rs) > max {
		return strings.TrimRight(string(rs[:max]), " ") + "..."
	}
	return string(rs)
}

// ---- what the service keeps ----

// health is what the service keeps of one plugin's health, under Service.mu.
type health struct {
	have      bool
	state     string
	checkedAt time.Time
	took      time.Duration
	since     time.Time
	probes    uint64
	checks    []api.PluginHealthCheck
	history   []api.PluginHealthChange
	nextProbe time.Time
	probing   bool
	lastEnd   time.Time
}

// healthView is the API's view of what is kept, with stale true when the plugin is not running.
func (h *health) view(stale bool) *api.PluginHealth {
	if !h.have {
		return nil
	}
	return &api.PluginHealth{State: h.state, CheckedAt: h.checkedAt, DurationMS: h.took.Milliseconds(), Since: h.since, Stale: stale, Probes: h.probes,
		Checks: append([]api.PluginHealthCheck{}, h.checks...), History: append([]api.PluginHealthChange{}, h.history...)}
}

// record folds one probe's answer in: the changes since the last answer are added to the history (the last api.MaxHealthHistory are kept) and,
// when the state or any check changed, it says so. The change log gets the overall changes (the history of checks is the plugin's own, and
// is in memory).
func (h *health) record(now time.Time, took time.Duration, status string, checks []api.PluginHealthCheck) (changed bool, overall *api.PluginHealthChange) {
	rep := Report{Status: status}
	for _, c := range checks {
		rep.Checks = append(rep.Checks, Check{State: c.State})
	}
	state := rep.Worst()
	var add []api.PluginHealthChange
	prev := map[string]api.PluginHealthCheck{}
	for _, c := range h.checks {
		prev[c.Name] = c
	}
	seen := map[string]bool{}
	for _, c := range checks {
		seen[c.Name] = true
		p, had := prev[c.Name]
		switch {
		case !had && c.State != api.PluginHealthOK:
			add = append(add, api.PluginHealthChange{At: now, Check: c.Name, To: c.State, Detail: c.Detail})
		case had && p.State != c.State:
			add = append(add, api.PluginHealthChange{At: now, Check: c.Name, From: p.State, To: c.State, Detail: c.Detail})
		}
	}
	for _, p := range h.checks {
		if !seen[p.Name] && p.State != api.PluginHealthOK {
			add = append(add, api.PluginHealthChange{At: now, Check: p.Name, From: p.State, To: api.PluginHealthOK, Detail: "no longer reported"})
		}
	}
	if !h.have || h.state != state {
		ch := api.PluginHealthChange{At: now, From: h.state, To: state, Detail: summaryOf(checks)}
		if !h.have {
			ch.From = ""
		}
		// The first answer is a change only when it is not ok: a plugin that starts well says nothing about it.
		if h.have || state != api.PluginHealthOK {
			add = append([]api.PluginHealthChange{ch}, add...)
			overall = &ch
		}
		h.since = now
	}
	if len(add) > 0 {
		h.history = append(h.history, add...)
		if over := len(h.history) - api.MaxHealthHistory; over > 0 {
			h.history = slices.Clone(h.history[over:])
		}
	}
	changed = !h.have || h.state != state || len(add) > 0 || !sameChecks(h.checks, checks)
	h.have, h.state, h.checkedAt, h.took, h.checks = true, state, now, took, checks
	h.probes++
	return changed, overall
}

func sameChecks(a, b []api.PluginHealthCheck) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].State != b[i].State || a[i].Detail != b[i].Detail {
			return false
		}
	}
	return true
}

// summaryOf names what is not ok, for one line: "root: expires in 12 days; log: the file is not writable".
func summaryOf(checks []api.PluginHealthCheck) string {
	var parts []string
	for _, c := range checks {
		if c.State != api.PluginHealthOK {
			if c.Detail != "" {
				parts = append(parts, c.Name+": "+c.Detail)
			} else {
				parts = append(parts, c.Name+" is "+c.State)
			}
		}
	}
	return cleanText(strings.Join(parts, "; "), api.MaxHealthDetail)
}

// ---- the probe ----

// probeOnce asks the plugin for its health, once, and keeps the answer. A plugin that is not running is not probed. The caller has set
// h.probing, and probeOnce clears it.
func (s *Service) probeOnce(ctx context.Context, r *rt) {
	defer func() {
		s.mu.Lock()
		r.h.probing = false
		s.mu.Unlock()
	}()
	if st, _ := s.stateOf(r); st != api.PluginRunning {
		return
	}
	ep, _ := r.m.EndpointNamed(r.m.Health)
	start := s.now()
	pctx, cancel := context.WithTimeout(ctx, s.o.HealthTimeout)
	req := &http.Request{Method: "GET", URL: &url.URL{Path: ep.Path}, Header: http.Header{}}
	a, ref := s.dispatch(pctx, r, r.m.Endpoints, Caller{Kind: api.PluginCallerDaemon}, req)
	cancel()
	took := s.now().Sub(start)
	var status string
	var checks []api.PluginHealthCheck
	fail := func(why string) {
		status = api.PluginHealthFailing
		checks = []api.PluginHealthCheck{{Name: probeCheck, State: api.PluginHealthFailing, Detail: cleanText(why, api.MaxHealthDetail)}}
	}
	switch {
	case ref != nil:
		if st, _ := s.stateOf(r); st != api.PluginRunning {
			return // it stopped while it was asked: that is not a failure of its health
		}
		fail("the health endpoint was not reached: " + ref.Message)
	case a.Status != http.StatusOK:
		fail(fmt.Sprintf("the health endpoint answered HTTP %d", a.Status))
	default:
		var err error
		if status, checks, err = ParseHealth(a.Body, s.now()); err != nil {
			fail("the health report is not understood: " + err.Error())
		} else if r.m.Image.IsBox() {
			// The check `image` is the daemon's, about the box the container is made from; a plugin does not report one.
			if slices.ContainsFunc(checks, func(c api.PluginHealthCheck) bool { return c.Name == imageCheckName }) {
				fail("the health report has a check named image, which is the daemon's")
			} else {
				s.refreshImage(ctx, r)
				checks = append(checks, s.imageCheck(r))
				for _, c := range checks {
					if api.PluginHealthRank(c.State) > api.PluginHealthRank(status) {
						status = c.State
					}
				}
			}
		}
	}
	if status != api.PluginHealthFailing || len(checks) > 0 {
		if slices.ContainsFunc(checks, func(c api.PluginHealthCheck) bool { return c.Name == egressCheckName }) {
			status = api.PluginHealthFailing
			checks = []api.PluginHealthCheck{{Name: probeCheck, State: api.PluginHealthFailing, Detail: "the health report has a check named egress, which is the daemon's"}}
		} else if c, ok := s.egressCheck(r); ok {
			checks = append(checks, c)
			if api.PluginHealthRank(c.State) > api.PluginHealthRank(status) {
				status = c.State
			}
		}
	}
	s.mu.Lock()
	changed, overall := r.h.record(s.now(), took, status, checks)
	r.h.lastEnd = s.now()
	r.h.nextProbe = s.now().Add(s.o.HealthEvery)
	s.mu.Unlock()
	if overall != nil {
		out := api.OutcomeOK
		if overall.To != api.PluginHealthOK {
			out = api.OutcomeFailed
		}
		s.note(r.env, "health", r.m.Name, "daemon", out, cleanText(overall.To+": "+overall.Detail, api.MaxHealthDetail))
	}
	if changed {
		s.notify()
	}
}

// kickProbe starts a probe in the background unless one is running (right after the plugin starts, and when the interval has passed). s.mu is
// not held.
func (s *Service) kickProbe(ctx context.Context, r *rt) {
	s.mu.Lock()
	if r.h.probing || s.closed {
		s.mu.Unlock()
		return
	}
	r.h.probing = true
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		s.probeOnce(context.WithoutCancel(ctx), r)
	}()
}

// Probe asks a running plugin for its health now (on demand: `POST .../:probe`) and returns the plugin as it stands. A plugin that is not
// running is not asked; one that was probed less than a second ago, or is being probed, is not asked again.
func (s *Service) Probe(ctx context.Context, env, name string) (api.Plugin, error) {
	p := s.o.Registry.Get(name)
	if p == nil {
		return api.Plugin{}, ErrUnknown
	}
	s.mu.Lock()
	r := s.rts[key(env, name)]
	if s.data.Plugins[env][name] == nil || r == nil {
		s.mu.Unlock()
		return api.Plugin{}, ErrNotEnabled
	}
	run := r.state == api.PluginRunning && !r.h.probing && s.now().Sub(r.h.lastEnd) >= time.Second
	if run {
		r.h.probing = true
	}
	s.mu.Unlock()
	if run {
		s.probeOnce(ctx, r) // (looks at the box too)
	} else {
		s.refreshImage(ctx, r)
	}
	return s.view(env, p), nil
}
