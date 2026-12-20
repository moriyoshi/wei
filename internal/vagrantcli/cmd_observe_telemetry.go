package vagrantcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/logtext"
)

// observe telemetry|traces|metrics: what applications in a machine send over OpenTelemetry (step 3 of
// .agents/docs/design/observability.md). Names, attributes and messages are the machine's own text: they are shown with
// their control characters made visible (logtext.Visible), as the logs are.

// ObserveTelemetryCmd is `observe telemetry`.
type ObserveTelemetryCmd struct {
	Args   []string `arg:"" optional:"" name:"machine" help:"The machine (one)."`
	On     bool     `help:"Turn it on: the guest agent listens for OTLP/HTTP on 127.0.0.1:4318 inside the machine."`
	Off    bool     `help:"Turn it off; what was kept stays."`
	Forget bool     `help:"Forget a choice made with --on or --off: the Vagrantfile's value (or off) applies."`
	// eBPF tracing (OBI): its own switch beside --on and --off; it needs telemetry on.
	Ebpf       bool `name:"ebpf" help:"Trace the machine's HTTP and gRPC services with OpenTelemetry eBPF Instrumentation (OBI), without changing them. Needs telemetry on. For a container OBI runs on the host, inside the container's PID namespace; for a virtual machine, the guest agent runs it. It can read the traffic of those services (and, while it runs on the host, much more): read the documentation first."`
	NoEbpf     bool `name:"no-ebpf" help:"Turn eBPF tracing off; what was kept stays."`
	ForgetEbpf bool `name:"forget-ebpf" help:"Forget a choice made with --ebpf or --no-ebpf: the Vagrantfile's telemetry_ebpf (or off) applies."`
}

// Help is the paragraph above the options.
func (ObserveTelemetryCmd) Help() string {
	return "Telemetry is off until turned on (--on, or `telemetry` in the Vagrantfile), because what applications send can hold secrets. While it is on, an application in the machine can send OTLP/HTTP (protobuf or JSON) to 127.0.0.1:4318. Its logs are read with `observe logs`, its traces with `observe traces` and its metrics with `observe metrics`."
}

func (c *ObserveTelemetryCmd) Run(s *session) error { return s.observeTelemetry(c) }

// ObserveTracesCmd is `observe traces`.
type ObserveTracesCmd struct {
	Args        []string `arg:"" optional:"" name:"machine" help:"The machine (one)."`
	Trace       string   `placeholder:"ID" help:"Show this trace (32 hexadecimal digits) as a waterfall, instead of listing."`
	Service     string   `short:"s" placeholder:"NAME" help:"Only traces with a span of this service.name."`
	Name        string   `placeholder:"TEXT" help:"Only traces with a span whose name contains TEXT (not case sensitive)."`
	Errors      bool     `help:"Only traces with an error."`
	MinDuration string   `name:"min-duration" placeholder:"DURATION" help:"Only traces at least this long, like 250ms or 2s."`
	Since       string   `placeholder:"TIME" help:"Only traces that started since: a time like 2026-12-17T10:00:00Z, or how long ago, like 15m, 2h, 3d."`
	Until       string   `placeholder:"TIME" help:"Only traces that started before this time (same forms)."`
	Limit       int      `short:"n" placeholder:"N" help:"At most N traces (default 50, at most 500)."`
	JSON        bool     `name:"json" help:"JSON, with control characters escaped."`
}

// Help is the paragraph above the options.
func (ObserveTracesCmd) Help() string {
	return "Lists the traces the machine's applications sent (newest first), or with --trace shows one trace's spans as a waterfall. The log records written inside a trace are `observe logs --trace ID`. Text from a machine is shown with its control characters made visible."
}

func (c *ObserveTracesCmd) Run(s *session) error { return s.observeTraces(c) }

// ObserveMetricsCmd is `observe metrics`.
type ObserveMetricsCmd struct {
	Args  []string `arg:"" optional:"" name:"machine" help:"The machine (one)."`
	Name  string   `placeholder:"METRIC" help:"Read this metric; without it, list the metrics."`
	Since string   `placeholder:"TIME" help:"From this time (a time, or how long ago like 15m; default 1h)."`
	Until string   `placeholder:"TIME" help:"Until this time (same forms; default now)."`
	Step  string   `placeholder:"DURATION" help:"One point for each step, like 15s or 5m (default: about 300 points)."`
	Label []string `short:"l" placeholder:"KEY=VALUE" help:"Only series that have this label. May be repeated."`
	JSON  bool     `name:"json" help:"JSON, with control characters escaped."`
}

// Help is the paragraph above the options.
func (ObserveMetricsCmd) Help() string {
	return "Lists the metrics the machine's applications sent, or with --name reads one: the last value of each step, for each series. These are the applications' own metrics; the machine's processors, memory, disk and network are in the web UI's Usage section."
}

func (c *ObserveMetricsCmd) Run(s *session) error { return s.observeMetrics(c) }

func (s *session) telemetryErr(err error) error {
	var e *client.Error
	if errors.As(err, &e) && e.StatusCode == 501 {
		return failf("This daemon does not take telemetry (%s). It needs logs.store set to plugin (the default) and the plugin imbh turned on (see telemetry.md).", logtext.Visible(e.Message))
	}
	return s.logsErr(err)
}

func (s *session) oneMachineTarget(args []string, what string) (string, string, error) {
	ts, err := s.targets(targetSpec{mode: oneMachine}, args)
	if err != nil {
		return "", "", err
	}
	if len(ts.Selected) != 1 {
		return "", "", usagef("%s takes one machine; name it", what)
	}
	return ts.Env, ts.Selected[0].Name, nil
}

func describeTelemetryStatus(m api.TelemetryStatus, now time.Time) string {
	var b strings.Builder
	b.WriteString(string(m.State))
	fmt.Fprintf(&b, " (%s)", m.Source)
	if m.Reason != "" {
		b.WriteString(": " + logtext.Visible(m.Reason))
	}
	if len(m.Listen) > 0 {
		b.WriteString("; listening on " + strings.Join(m.Listen, ", ") + " in the machine")
	}
	t := m.Taken
	if t.Requests > 0 {
		fmt.Fprintf(&b, "; since the daemon began: %s requests, %s logs, %s spans, %s metric points", thousands(t.Requests), thousands(t.Logs), thousands(t.Spans), thousands(t.Points))
		if m.LastAt != nil {
			fmt.Fprintf(&b, ", the last %s ago", ago(now.Sub(*m.LastAt)))
		}
	}
	if d := m.Dropped; d != nil {
		var parts []string
		add := func(n int64, what string) {
			if n > 0 {
				parts = append(parts, fmt.Sprintf("%s %s", thousands(n), what))
			}
		}
		add(d.Rate, "requests over the rate limit")
		add(d.Queue, "requests refused (the daemon was behind)")
		add(d.Busy, "requests refused (too many at once)")
		add(d.Size, "requests too large")
		add(d.Format, "requests of an unsupported kind")
		add(d.Invalid, "items that were not valid")
		add(d.Attributes, "attributes left out")
		add(d.Items, "items over the limits")
		add(d.Series, "points of series beyond the limit")
		add(d.Store, "not kept by the store")
		add(d.Limited, "requests not passed to the sinks (over the daemon's caps)")
		add(d.Skewed, "with a time far from the host's (given the arrival time)")
		if len(parts) > 0 {
			b.WriteString("; " + strings.Join(parts, ", "))
		}
	}
	// What the router did for each sink plugin (the daemon reads no payload: these are requests, as the application made them).
	for _, c := range m.Sinks {
		fmt.Fprintf(&b, "\n  sink %s, %s: %s sent (%s bytes)", logtext.Visible(c.Plugin), logtext.Visible(c.Signal), thousands(c.Sent), thousands(c.Bytes))
		for _, x := range []struct {
			n    int64
			what string
		}{{c.Retries, "retried"}, {c.Failed, "refused or failed"}, {c.Dropped, "dropped (queue full)"}, {c.Expired, "expired"}, {c.Queued, "waiting"}} {
			if x.n > 0 {
				fmt.Fprintf(&b, ", %s %s", thousands(x.n), x.what)
			}
		}
		if c.LastError != "" {
			b.WriteString("; last problem: " + logtext.Visible(c.LastError))
		}
	}
	if e := m.Ebpf; e != nil && (e.Enabled || e.State != api.TelemetryEbpfOff || e.Source == api.LogSourcePerson) {
		fmt.Fprintf(&b, "\n  eBPF tracing (OBI): %s (%s)", e.State, e.Source)
		if e.Mode != "" {
			b.WriteString(", in the " + string(e.Mode))
		}
		if e.Version != "" {
			b.WriteString(", OBI " + logtext.Visible(e.Version))
		}
		if e.Reason != "" {
			b.WriteString(": " + logtext.Visible(e.Reason))
		}
		if e.Restarts > 0 {
			fmt.Fprintf(&b, "; started again %d times", e.Restarts)
		}
	}
	return b.String()
}

func (s *session) observeTelemetry(c *ObserveTelemetryCmd) error {
	env, name, err := s.oneMachineTarget(c.Args, "telemetry")
	if err != nil {
		return err
	}
	acts, ebpfActs := 0, 0
	for _, on := range []bool{c.On, c.Off, c.Forget} {
		if on {
			acts++
		}
	}
	for _, on := range []bool{c.Ebpf, c.NoEbpf, c.ForgetEbpf} {
		if on {
			ebpfActs++
		}
	}
	if acts > 1 {
		return usagef("use one of --on, --off and --forget")
	}
	if ebpfActs > 1 {
		return usagef("use one of --ebpf, --no-ebpf and --forget-ebpf")
	}
	if acts == 0 && ebpfActs == 0 {
		st, err := s.cl.MachineTelemetryStatus(s.ctx, env, name)
		if err != nil {
			return s.telemetryErr(err)
		}
		s.ui.Say(fmt.Sprintf("%s: %s", name, describeTelemetryStatus(st, s.a.Now())))
		return nil
	}
	var st api.TelemetryStatus
	if acts > 0 {
		var set api.TelemetrySettings
		switch {
		case c.On:
			on := true
			set.Enabled = &on
		case c.Off:
			off := false
			set.Enabled = &off
		}
		if st, err = s.cl.SetMachineTelemetry(s.ctx, env, name, set); err != nil {
			return s.telemetryErr(err)
		}
	}
	if ebpfActs > 0 {
		var set api.TelemetrySettings
		switch {
		case c.Ebpf:
			on := true
			set.Enabled = &on
		case c.NoEbpf:
			off := false
			set.Enabled = &off
		}
		if st, err = s.cl.SetMachineTelemetryEbpf(s.ctx, env, name, set); err != nil {
			return s.telemetryErr(err)
		}
	}
	s.ui.Say(fmt.Sprintf("%s: %s", name, describeTelemetryStatus(st, s.a.Now())))
	if c.On {
		s.ui.Say("What applications send can contain secrets. It is kept on this computer by the daemon, for 7 days by default.")
	}
	if c.Ebpf {
		s.ui.Say("eBPF tracing reads the traffic of the machine's HTTP and gRPC services, and what it records (URLs, with query strings) can contain secrets. See telemetry.md, \"Tracing a machine's services with eBPF\".")
	}
	return nil
}

func (s *session) telemetryHint(env, name string) {
	st, err := s.cl.MachineTelemetryStatus(s.ctx, env, name)
	if err != nil {
		return
	}
	if !st.Enabled {
		s.ui.Warn("", fmt.Sprintf("Telemetry is off for %s. `%s observe telemetry --on %s` turns it on (what applications send can hold secrets); this is what was kept before.", name, s.a.Prog, name))
	}
}

func (s *session) observeTraces(c *ObserveTracesCmd) error {
	env, name, err := s.oneMachineTarget(c.Args, "traces")
	if err != nil {
		return err
	}
	if c.Trace != "" {
		id := strings.ToLower(c.Trace)
		if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
			return usagef("--trace is a trace id: 32 hexadecimal digits")
		}
		tr, err := s.cl.GetTrace(s.ctx, env, name, id)
		if err != nil {
			return s.telemetryErr(err)
		}
		if c.JSON {
			s.ui.Raw(escapeJSON(mustJSON(tr)) + "\n")
			return nil
		}
		s.ui.Raw(formatTrace(tr))
		return nil
	}
	q := client.TracesQuery{Service: c.Service, Name: c.Name, Errors: c.Errors, Limit: c.Limit}
	now := s.a.Now()
	if c.MinDuration != "" {
		d, err := time.ParseDuration(c.MinDuration)
		if err != nil || d < 0 {
			return usagef("--min-duration is a duration like 250ms or 2s")
		}
		q.MinDuration = d
	}
	if c.Since != "" {
		if q.Since, err = parseWhen(c.Since, now); err != nil {
			return usagef("--since: %v", err)
		}
	}
	if c.Until != "" {
		if q.Until, err = parseWhen(c.Until, now); err != nil {
			return usagef("--until: %v", err)
		}
	}
	page, err := s.cl.SearchTraces(s.ctx, env, name, q)
	if err != nil {
		return s.telemetryErr(err)
	}
	if c.JSON {
		s.ui.Raw(escapeJSON(mustJSON(page)) + "\n")
		return nil
	}
	for _, t := range page.Traces {
		errs := ""
		if t.Errors > 0 {
			errs = fmt.Sprintf("  %d errors", t.Errors)
		}
		root := t.RootName
		if root == "" {
			root = "(no root span)"
		}
		s.ui.Raw(fmt.Sprintf("%s  %s  %8s  %3d spans%s  %s %s\n", t.TraceID, t.Start.Local().Format("2006-01-02 15:04:05"), nsText(t.DurationNs), t.Spans, errs,
			logtext.Visible(t.Service), logtext.Visible(root)))
	}
	if page.Truncated {
		s.ui.Raw("(more traces than shown: narrow the search, or raise --limit)\n")
	}
	if len(page.Traces) == 0 {
		s.telemetryHint(env, name)
		s.ui.Say("No trace matches.")
	}
	return nil
}

func nsText(ns int64) string {
	d := time.Duration(ns)
	switch {
	case d < time.Microsecond:
		return fmt.Sprintf("%dns", ns)
	case d < time.Millisecond:
		return fmt.Sprintf("%.0fus", float64(d)/float64(time.Microsecond))
	case d < time.Second:
		return fmt.Sprintf("%.1fms", float64(d)/float64(time.Millisecond))
	case d < time.Minute:
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}

// formatTrace draws the spans of a trace as a tree with a bar for each: when it began and how long it took, against the
// trace. A span whose parent is not there (a part of a trace) is a root of its own.
func formatTrace(tr api.Trace) string {
	spans := tr.Spans
	if len(spans) == 0 {
		return "(no spans)\n"
	}
	byID := map[string]int{}
	for i, sp := range spans {
		byID[sp.SpanID] = i
	}
	kids := map[int][]int{}
	var roots []int
	for i, sp := range spans {
		if p, ok := byID[sp.ParentSpanID]; ok && sp.ParentSpanID != "" && p != i {
			kids[p] = append(kids[p], i)
		} else {
			roots = append(roots, i)
		}
	}
	start, end := spans[0].Start, spans[0].Start
	for _, sp := range spans {
		if sp.Start.Before(start) {
			start = sp.Start
		}
		if e := sp.Start.Add(time.Duration(sp.DurationNs)); e.After(end) {
			end = e
		}
	}
	total := end.Sub(start)
	if total <= 0 {
		total = 1
	}
	const width = 40
	var b strings.Builder
	fmt.Fprintf(&b, "trace %s: %d spans, %s, from %s\n", tr.TraceID, len(spans), nsText(total.Nanoseconds()), start.Local().Format("2006-01-02 15:04:05.000"))
	seen := map[int]bool{}
	var walk func(i, depth int)
	walk = func(i, depth int) {
		if seen[i] || depth > 64 {
			return
		}
		seen[i] = true
		sp := spans[i]
		off := int(float64(sp.Start.Sub(start)) / float64(total) * width)
		n := max(1, int(float64(sp.DurationNs)/float64(total)*width))
		off = min(max(off, 0), width-1)
		n = min(n, width-off)
		bar := strings.Repeat(" ", off) + strings.Repeat("#", n) + strings.Repeat(" ", width-off-n)
		label := strings.Repeat("  ", depth) + logtext.Visible(sp.Name)
		flag := ""
		if sp.StatusCode == "ERROR" {
			flag = "  ERROR"
			if sp.StatusMessage != "" {
				flag += ": " + logtext.Visible(sp.StatusMessage)
			}
		}
		if sp.TimeSkewed {
			flag += "  (the application's clock was far off; shown at arrival)"
		}
		svc := ""
		if sp.Service != "" {
			svc = " [" + logtext.Visible(sp.Service) + "]"
		}
		fmt.Fprintf(&b, "|%s| %8s  %s%s%s\n", bar, nsText(sp.DurationNs), label, svc, flag)
		for _, c := range kids[i] {
			walk(c, depth+1)
		}
	}
	for _, r := range roots {
		walk(r, 0)
	}
	for i := range spans { // a cycle that a guest made up is shown, not looped over
		if !seen[i] {
			walk(i, 0)
		}
	}
	if tr.Truncated {
		b.WriteString("(the trace has more spans than are shown)\n")
	}
	return b.String()
}

func (s *session) observeMetrics(c *ObserveMetricsCmd) error {
	env, name, err := s.oneMachineTarget(c.Args, "metrics")
	if err != nil {
		return err
	}
	if c.Name == "" {
		l, err := s.cl.ListAppMetrics(s.ctx, env, name)
		if err != nil {
			return s.telemetryErr(err)
		}
		if c.JSON {
			s.ui.Raw(escapeJSON(mustJSON(l)) + "\n")
			return nil
		}
		for _, m := range l.Metrics {
			unit := m.Unit
			if unit == "" {
				unit = "-"
			}
			s.ui.Raw(fmt.Sprintf("%-9s %-8s %3d series  %s\n", m.Kind, logtext.Visible(unit), m.Series, logtext.Visible(m.Name)))
		}
		if len(l.Metrics) == 0 {
			s.telemetryHint(env, name)
			s.ui.Say("No metric was sent.")
		}
		return nil
	}
	q := client.AppMetricQuery{Name: c.Name, Labels: c.Label}
	now := s.a.Now()
	if c.Since != "" {
		if q.Since, err = parseWhen(c.Since, now); err != nil {
			return usagef("--since: %v", err)
		}
	}
	if c.Until != "" {
		if q.Until, err = parseWhen(c.Until, now); err != nil {
			return usagef("--until: %v", err)
		}
	}
	if c.Step != "" {
		d, err := time.ParseDuration(c.Step)
		if err != nil || d < time.Second {
			return usagef("--step is a duration of at least a second, like 15s or 5m")
		}
		q.Step = d
	}
	r, err := s.cl.QueryAppMetric(s.ctx, env, name, q)
	if err != nil {
		return s.telemetryErr(err)
	}
	if c.JSON {
		s.ui.Raw(escapeJSON(mustJSON(r)) + "\n")
		return nil
	}
	if len(r.Series) == 0 {
		s.ui.Say(fmt.Sprintf("No point of %s in that time.", logtext.Visible(c.Name)))
		return nil
	}
	unit := ""
	if r.Unit != "" {
		unit = " " + logtext.Visible(r.Unit)
	}
	for _, se := range r.Series {
		keys := make([]string, 0, len(se.Labels))
		for k := range se.Labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, logtext.Visible(k)+"="+logtext.Visible(se.Labels[k]))
		}
		s.ui.Raw(fmt.Sprintf("%s{%s}  (%s)\n", logtext.Visible(r.Name), strings.Join(parts, ","), r.Kind))
		for _, p := range se.Points {
			cnt := ""
			if p.Count != nil {
				cnt = fmt.Sprintf("  (%d observations)", *p.Count)
			}
			s.ui.Raw(fmt.Sprintf("  %s  %g%s%s\n", p.Time.Local().Format("15:04:05"), p.Value, unit, cnt))
		}
	}
	if r.Truncated {
		s.ui.Raw("(more than is shown: narrow it with --label or --since)\n")
	}
	return nil
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}
