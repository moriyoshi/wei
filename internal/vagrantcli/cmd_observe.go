package vagrantcli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/logtext"
)

// observe: what the daemon knows about the machines beyond their state. Today the
// logs (step 2 of .agents/docs/design/observability.md): whether they are on, and
// a search and a live follow of what was kept.
//
// What a machine wrote is shown as text: the control characters in it and the
// characters that change the direction of text are made visible
// (logtext.Visible), never passed to the terminal, which a program in a machine could
// otherwise write on.

// ObserveCmd is `observe`: what the daemon knows of the machines beyond their state.
type ObserveCmd struct {
	Logs   ObserveLogsCmd   `cmd:"" help:"Searches and follows what a machine wrote to its journal; --on and --off turn it on and off."`
	Status ObserveStatusCmd `cmd:"" help:"Shows whether logs are on, how it goes and what is kept."`

	Telemetry ObserveTelemetryCmd `cmd:"" help:"Shows, or turns on and off, what applications in a machine send over OpenTelemetry (logs, traces, metrics)."`
	Traces    ObserveTracesCmd    `cmd:"" help:"Lists the traces a machine's applications sent, or shows one as a waterfall."`
	Metrics   ObserveMetricsCmd   `cmd:"" help:"Lists the metrics a machine's applications sent, or reads one."`
}

// Help is the paragraph above the subcommands.
func (ObserveCmd) Help() string {
	return "Logs are off until turned on, because they contain secrets."
}

// ObserveStatusCmd is `observe status`.
type ObserveStatusCmd struct {
	Args []string `arg:"" optional:"" name:"machine" help:"Machines to show; without one, every machine of the project."`
}

func (c *ObserveStatusCmd) Run(s *session) error { return s.observeStatus(c.Args) }

// ObserveLogsCmd is `observe logs`.
type ObserveLogsCmd struct {
	Args      []string `arg:"" optional:"" name:"machine" help:"The machine (one)."`
	Follow    bool     `short:"f" help:"Go on showing records as they are kept, until interrupted."`
	Lines     string   `short:"n" placeholder:"N" help:"Show the last N records (default 100; all for every one kept)."`
	Since     string   `placeholder:"TIME" help:"Only records received since: a time like 2026-12-17T10:00:00Z, or how long ago, like 90s, 15m, 2h, 3d."`
	Until     string   `placeholder:"TIME" help:"Only records received before this time (same forms)."`
	Grep      string   `short:"g" placeholder:"TEXT" help:"Only records whose message contains TEXT (not case sensitive, no patterns)."`
	Severity  string   `short:"s" placeholder:"LEVEL" help:"This severity and the more severe ones: emerg, alert, crit, err, warning, notice, info, debug."`
	Unit      string   `short:"u" placeholder:"UNIT" help:"Only this systemd unit (or program name, for a record that has no unit)."`
	Boot      string   `placeholder:"ID" help:"Only this start of the machine (the boot id of a record)."`
	Trace     string   `placeholder:"ID" help:"Only the records an application wrote inside this trace (32 hexadecimal digits; see observe traces)."`
	Source    string   `placeholder:"journal|otlp" help:"Only the records of the journal, or only those applications sent over OpenTelemetry. Default: both."`
	JSON      bool     `name:"json" help:"One JSON record per line: the facts, with control characters escaped."`
	On        bool     `help:"Turn logs on for the machine (they are off until then: logs contain secrets)."`
	Off       bool     `help:"Turn logs off for the machine; what was kept stays."`
	Forget    bool     `help:"Forget a choice made with --on or --off: the Vagrantfile's value (or off) applies."`
	FromStart bool     `name:"from-start" help:"With --on: also read what the machine's journal already holds."`
	Delete    bool     `help:"Delete every record kept for the machine."`
	Force     bool     `help:"With --delete: do not ask."`
}

// Help is the paragraph above the options. Text from a machine is shown with its
// control characters made visible, never passed to the terminal.
func (ObserveLogsCmd) Help() string {
	return "Shows what a machine wrote to its journal and the daemon kept. Logs are off for every machine until --on (or `logs` in the Vagrantfile). Text from a machine is shown with its control characters made visible."
}

func (c *ObserveLogsCmd) Run(s *session) error { return s.observeLogs(c) }

// --- status ---------------------------------------------------------------

func (s *session) observeStatus(args []string) error {
	ts, err := s.targets(targetSpec{mode: allMachines}, args)
	if err != nil {
		return err
	}
	var names []string
	for _, m := range ts.Selected {
		names = append(names, m.Name)
	}
	if !ts.Explicit {
		names = nil
		for _, m := range ts.All {
			names = append(names, m.Name)
		}
	}
	st, err := s.cl.EnvironmentLogStatus(s.ctx, ts.Env, namesIfAny(ts.Explicit, names)...)
	if err != nil {
		return s.logsErr(err)
	}
	if s.ui.mr {
		for _, m := range st.Machines {
			s.ui.Record(string(m.Machine), "logs", string(m.State), string(m.Source), strconv.FormatInt(m.Records, 10), strconv.FormatInt(m.Bytes, 10))
		}
		return nil
	}
	if len(st.Machines) == 0 {
		s.ui.Say("No machine of this project is known to the daemon.")
		return nil
	}
	w := 0
	for _, m := range st.Machines {
		w = max(w, len(m.Machine))
	}
	for _, m := range st.Machines {
		s.ui.Say(fmt.Sprintf("%-*s  %s", max(w, 12), m.Machine, describeLogStatus(m, s.a.Now())))
	}
	s.ui.Say("")
	s.ui.Say(fmt.Sprintf("The store holds %s of %s, %s records%s.", byteSize(st.Store.Bytes), byteSize(st.Store.LimitBytes), thousands(st.Store.Records), oldestNote(st.Store.Oldest, s.a.Now())))
	for _, m := range st.Machines {
		if m.State == api.LogsOff && m.Records > 0 {
			s.ui.Say(fmt.Sprintf("%s: logs are off; the %s records kept stay until the retention removes them or `%s observe logs --delete %s` does.", m.Machine, thousands(m.Records), s.a.Prog, m.Machine))
		}
	}
	return nil
}

func namesIfAny(explicit bool, names []string) []string {
	if explicit {
		return names
	}
	return nil
}

func describeLogStatus(m api.LogStatus, now time.Time) string {
	var b strings.Builder
	switch m.State {
	case api.LogsOff:
		b.WriteString("off")
	default:
		b.WriteString(string(m.State))
	}
	fmt.Fprintf(&b, " (%s)", m.Source)
	if m.Reason != "" {
		b.WriteString(": " + logtext.Visible(m.Reason))
	}
	if m.BehindSeconds > 0 {
		fmt.Fprintf(&b, ", %s behind", (time.Duration(m.BehindSeconds) * time.Second).String())
	}
	if m.Records > 0 || m.Enabled {
		fmt.Fprintf(&b, "; %s records, %s", thousands(m.Records), byteSize(m.Bytes))
	}
	if m.LastRecordAt != nil {
		fmt.Fprintf(&b, ", newest %s ago", ago(now.Sub(*m.LastRecordAt)))
	}
	if d := m.Dropped; d != nil {
		var parts []string
		add := func(n int64, what string) {
			if n > 0 {
				parts = append(parts, fmt.Sprintf("%s %s", thousands(n), what))
			}
		}
		add(d.Rate, "over the rate limit")
		add(d.Oversize, "oversize")
		add(d.Truncated, "cut")
		add(d.Fields, "with fields left out")
		add(d.Control, "with control characters")
		add(d.Binary, "binary")
		add(d.Store, "not kept by the store")
		if len(parts) > 0 {
			b.WriteString("; since the daemon began following: " + strings.Join(parts, ", "))
		}
	}
	if m.Gaps > 0 {
		fmt.Fprintf(&b, "; %d gaps", m.Gaps)
	}
	return b.String()
}

func oldestNote(t *time.Time, now time.Time) string {
	if t == nil {
		return ""
	}
	return ", the oldest " + ago(now.Sub(*t)) + " old"
}

func ago(d time.Duration) string {
	switch {
	case d < 0:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func byteSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// logsErr names what a refusal of the logs API means.
func (s *session) logsErr(err error) error {
	var e *client.Error
	if errors.As(err, &e) && e.StatusCode == 501 {
		return failf("This daemon does not keep logs: logs.store is off in its configuration. Set it to plugin (the default) and turn on the plugin imbh in the environment (see logs.md).")
	}
	return err
}

// --- logs -----------------------------------------------------------------

func (s *session) observeLogs(c *ObserveLogsCmd) error {
	ts, err := s.targets(targetSpec{mode: oneMachine}, c.Args)
	if err != nil {
		return err
	}
	if len(ts.Selected) != 1 {
		return usagef("logs takes one machine; name it")
	}
	name := ts.Selected[0].Name
	if !ts.Selected[0].created() && !c.On && !c.Off && !c.Forget {
		return failf("The machine %s isn't created, so it has no logs. Run `%s up` first.", name, s.a.Prog)
	}
	acts := 0
	for _, on := range []bool{c.On, c.Off, c.Forget, c.Delete} {
		if on {
			acts++
		}
	}
	if acts > 1 {
		return usagef("use one of --on, --off, --forget and --delete")
	}
	if c.FromStart && !c.On {
		return usagef("--from-start goes with --on")
	}
	switch {
	case c.On, c.Off, c.Forget:
		var st api.LogSettings
		switch {
		case c.On:
			on := true
			st = api.LogSettings{Enabled: &on, FromStart: c.FromStart}
		case c.Off:
			off := false
			st = api.LogSettings{Enabled: &off}
		}
		out, err := s.cl.SetMachineLogs(s.ctx, ts.Env, name, st)
		if err != nil {
			return s.logsErr(err)
		}
		s.ui.Say(fmt.Sprintf("%s: %s", name, describeLogStatus(out, s.a.Now())))
		if c.On {
			s.ui.Say("Logs can contain secrets. They are kept on this computer by the daemon, for 7 days by default.")
		}
		return nil
	case c.Delete:
		return s.observeDelete(ts.Env, name, c.Force)
	}
	return s.logsShow(ts.Env, name, c)
}

func (s *session) observeDelete(env, name string, force bool) error {
	st, err := s.cl.MachineLogStatus(s.ctx, env, name)
	if err != nil {
		return s.logsErr(err)
	}
	if st.Records == 0 {
		s.ui.Say(name + ": there are no records to delete.")
		return nil
	}
	if !force {
		if !s.interactive() {
			return failf("Deleting needs a confirmation, and there is no terminal to ask on. Use --force to delete without asking.")
		}
		ok, err := s.confirm(bufio.NewReader(s.a.Stdin), fmt.Sprintf("    %s: Delete its %s log records (%s)? [y/N] ", name, thousands(st.Records), byteSize(st.Bytes)))
		if err != nil {
			return err
		}
		if !ok {
			return &exitError{Code: 1}
		}
	}
	d, err := s.cl.DeleteMachineLogs(s.ctx, env, name)
	if err != nil {
		return s.logsErr(err)
	}
	s.ui.Say(fmt.Sprintf("%s: deleted %s records (%s).", name, thousands(d.Records), byteSize(d.Bytes)))
	return nil
}

// parseWhen reads a time given as RFC 3339 or as how long ago.
func parseWhen(v string, now time.Time) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	if n := len(v); n > 1 {
		unit := map[byte]time.Duration{'s': time.Second, 'm': time.Minute, 'h': time.Hour, 'd': 24 * time.Hour}[v[n-1]]
		if k, err := strconv.Atoi(v[:n-1]); err == nil && unit > 0 && k >= 0 {
			return now.Add(-time.Duration(k) * unit), nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a time (like 2026-12-17T10:00:00Z) or a time ago (like 90s, 15m, 2h, 3d)", v)
}

func (s *session) logsShow(env, name string, c *ObserveLogsCmd) error {
	q := client.LogsQuery{Text: c.Grep, Unit: c.Unit, Boot: c.Boot, Trace: strings.ToLower(c.Trace), Source: api.LogRecordSource(c.Source)}
	if c.Source != "" && c.Source != "journal" && c.Source != "otlp" {
		return usagef("--source is journal or otlp")
	}
	if c.Trace != "" && (len(c.Trace) != 32 || strings.Trim(strings.ToLower(c.Trace), "0123456789abcdef") != "") {
		return usagef("--trace is a trace id: 32 hexadecimal digits")
	}
	if v := c.Severity; v != "" {
		q.Severity = api.LogSeverity(v)
		if q.Severity.Rank() < 0 {
			return usagef("--severity is one of emerg, alert, crit, err, warning, notice, info, debug")
		}
	}
	now := s.a.Now()
	var err error
	if v := c.Since; v != "" {
		if q.Since, err = parseWhen(v, now); err != nil {
			return usagef("--since: %v", err)
		}
	}
	if v := c.Until; v != "" {
		if q.Until, err = parseWhen(v, now); err != nil {
			return usagef("--until: %v", err)
		}
	}
	want := 100
	if v := c.Lines; v != "" {
		if v == "all" {
			want = -1
		} else if n, err := strconv.Atoi(v); err != nil || n < 0 {
			return usagef("--lines is a number, or all")
		} else {
			want = n
		}
	}
	follow := c.Follow
	if follow && !q.Until.IsZero() {
		return usagef("--follow and --until don't go together")
	}
	p := &logPrinter{s: s, json: c.JSON, now: s.a.Now}
	// What is there: the newest `want` records, oldest first.
	var recs []api.LogRecord
	var status *api.LogStatus
	q.Limit = 1000
	if want > 0 && want < 1000 {
		q.Limit = want
	}
	for page := ""; ; {
		q.Page = page
		pg, err := s.cl.QueryLogs(s.ctx, env, name, q)
		if err != nil {
			return s.logsErr(err)
		}
		status = pg.Status
		recs = append(recs, pg.Records...)
		if pg.Next == "" || want >= 0 && len(recs) >= want {
			break
		}
		page = pg.Next
	}
	if want >= 0 && len(recs) > want {
		recs = recs[:want]
	}
	last := ""
	if len(recs) > 0 {
		last = recs[0].ID // newest first
	}
	for i := len(recs) - 1; i >= 0; i-- {
		p.record(recs[i])
	}
	if status != nil && !p.json {
		if hint := logsHint(s.a.Prog, name, *status, len(recs)); hint != "" {
			s.ui.Warn("", hint)
		}
	}
	if !follow {
		return nil
	}
	err = s.cl.FollowLogs(s.ctx, env, name, q, last, func(ev client.LogEvent) error {
		switch {
		case ev.Record != nil:
			p.record(*ev.Record)
		case ev.Status != nil && !p.json:
			p.status(*ev.Status)
		}
		return nil
	})
	if err != nil && (errors.Is(err, context.Canceled) || s.ctx.Err() != nil) {
		return nil
	}
	return s.logsErr(err)
}

// logsHint says why there is nothing, or little, to see.
func logsHint(prog, name string, st api.LogStatus, shown int) string {
	switch {
	case !st.Enabled && st.Records == 0:
		return fmt.Sprintf("Logs are off for %s. `%s observe logs --on %s` turns them on (they can contain secrets).", name, prog, name)
	case !st.Enabled:
		return fmt.Sprintf("Logs are off for %s: this is what was kept before.", name)
	case st.State == api.LogsNoJournal || st.State == api.LogsUnsupported || st.State == api.LogsFailing:
		return fmt.Sprintf("%s: %s: %s", name, st.State, logtext.Visible(st.Reason))
	case st.State == api.LogsWaiting && shown == 0:
		return fmt.Sprintf("%s: not followed now: %s", name, logtext.Visible(st.Reason))
	}
	return ""
}

// logPrinter writes records for a person, or as JSON.
type logPrinter struct {
	s    *session
	json bool
	now  func() time.Time
}

func (p *logPrinter) status(st api.LogStatus) {
	p.s.ui.Raw(fmt.Sprintf("-- %s --\n", describeLogStatus(st, p.now())))
}

func (p *logPrinter) record(r api.LogRecord) {
	if p.json {
		b, err := json.Marshal(r)
		if err != nil {
			return
		}
		p.s.ui.Raw(escapeJSON(string(b)) + "\n")
		return
	}
	p.s.ui.Raw(formatLogRecord(r))
}

// escapeJSON writes the characters that would be hidden as \u escapes, so that
// a JSON line is safe to show on a terminal too.
func escapeJSON(s string) string {
	if logtext.Count(s) == 0 {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if logtext.Hidden(r) {
			if r > 0xFFFF {
				r1, r2 := utf16Pair(r)
				fmt.Fprintf(&b, `\u%04x\u%04x`, r1, r2)
			} else {
				fmt.Fprintf(&b, `\u%04x`, r)
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func utf16Pair(r rune) (rune, rune) {
	r -= 0x10000
	return 0xD800 + (r>>10)&0x3FF, 0xDC00 + r&0x3FF
}

// formatLogRecord is one record as text: when, how severe, who, what. Text of
// the machine is visible (control characters made marks), and the lines of a
// message that has several are indented, so that one cannot look like a record.
func formatLogRecord(r api.LogRecord) string {
	when := r.ReceivedAt.Local().Format("2006-01-02 15:04:05")
	switch r.Kind {
	case api.LogKindEntry:
	default:
		text := r.Message
		if r.Gap != nil {
			text = gapText(r)
		}
		return fmt.Sprintf("%s -- %s: %s --\n", when, r.Kind, logtext.Visible(text))
	}
	var b strings.Builder
	sev := string(r.Severity)
	if sev == "" {
		sev = "-"
	}
	who := r.Unit
	if who == "" {
		who = r.Identifier
	}
	if r.PID > 0 {
		who += "[" + strconv.Itoa(r.PID) + "]"
	}
	fmt.Fprintf(&b, "%s %-7s %s:", when, sev, logtext.Visible(who))
	if r.TimeSkewed {
		fmt.Fprintf(&b, " (the machine's clock says %s)", r.Time.UTC().Format("2006-01-02 15:04:05Z"))
	}
	msg := logtext.Visible(r.Message)
	lines := strings.Split(strings.TrimRight(msg, "\n"), "\n")
	b.WriteString(" " + lines[0] + "\n")
	for _, l := range lines[1:] {
		b.WriteString("    " + l + "\n")
	}
	if r.Truncated {
		b.WriteString("    (cut: the machine wrote more)\n")
	}
	return b.String()
}

func gapText(r api.LogRecord) string {
	g := r.Gap
	var parts []string
	if g.Reason != "" {
		parts = append(parts, g.Reason)
	}
	if g.Entries > 0 {
		parts = append(parts, fmt.Sprintf("%s entries are missing", thousands(g.Entries)))
	}
	if g.From != nil && g.To != nil {
		parts = append(parts, fmt.Sprintf("from %s to %s", g.From.Local().Format("15:04:05"), g.To.Local().Format("15:04:05")))
	}
	if len(parts) == 0 {
		return r.Message
	}
	return strings.Join(parts, "; ")
}

// logsNote is what a destroy says about the machine's kept logs, which go with it
// ("" when there are none, or the daemon keeps no logs).
func (s *session) logsNote(env, name string) string {
	if s.cl == nil {
		return ""
	}
	st, err := s.cl.MachineLogStatus(s.ctx, env, name)
	if err != nil || st.Records == 0 {
		return ""
	}
	return fmt.Sprintf(" (its %s log records, %s, are deleted with it)", thousands(st.Records), byteSize(st.Bytes))
}
