package e2e

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SuiteOptions selects and judges a run.
type SuiteOptions struct {
	// Filters select scenarios by name: an exact name, a substring, or a glob
	// (path.Match). Empty selects all.
	Filters []string
	Repeat  int
	// RequireNoSkip turns skips into failures: all of them when Caps is empty,
	// otherwise the skips caused by a missing capability named in Caps.
	RequireNoSkip   bool
	RequireNoSkipOn []string
}

// Report is everything a run found out.
type Report struct {
	Target     string    `json:"target"`
	Started    time.Time `json:"started"`
	Finished   time.Time `json:"finished"`
	Results    []Result  `json:"results"`
	Violations []string  `json:"violations,omitempty"`
}

// Counts returns how many results ended each way.
func (r *Report) Counts() (pass, fail, skip, notrun int) {
	for _, x := range r.Results {
		switch x.Status {
		case Pass:
			pass++
		case Fail:
			fail++
		case Skip:
			skip++
		case NotRun:
			if x.Iteration <= 1 { // once, however often the run was repeated
				notrun++
			}
		}
	}
	return
}

// OK reports whether the run counts as a success.
func (r *Report) OK() bool {
	_, fail, _, _ := r.Counts()
	return fail == 0 && len(r.Violations) == 0
}

// Select applies the filters, in the order of all. A filter that is exactly a
// scenario's name selects that scenario alone; otherwise it selects every
// scenario whose name contains it or matches it as a glob. A filter that
// selects nothing is an error: an empty green run is not what was asked for.
func Select(all []*Scenario, filters []string) ([]*Scenario, error) {
	if len(filters) == 0 {
		return all, nil
	}
	names := map[string]bool{}
	for _, sc := range all {
		names[sc.Name] = true
	}
	var out []*Scenario
	used := make([]bool, len(filters))
	for _, sc := range all {
		picked := false
		for i, f := range filters {
			ok := sc.Name == f
			if !ok && !names[f] {
				ok = strings.Contains(sc.Name, f)
				if !ok {
					m, err := path.Match(f, sc.Name)
					ok = err == nil && m
				}
			}
			if ok {
				used[i] = true
				picked = true
			}
		}
		if picked {
			out = append(out, sc)
		}
	}
	for i, u := range used {
		if !u {
			return nil, fmt.Errorf("no scenario matches %q", filters[i])
		}
	}
	return out, nil
}

// RunSuite runs the scenarios in order, Repeat times, and judges the result.
func RunSuite(ctx context.Context, cfg *Config, scenarios []*Scenario, o SuiteOptions) *Report {
	rep := &Report{Target: cfg.Target.Name(), Started: time.Now()}
	if o.Repeat < 1 {
		o.Repeat = 1
	}
	out := cfg.Out
	if out == nil {
		out = io.Discard
	}
	for it := 1; it <= o.Repeat; it++ {
		if o.Repeat > 1 {
			fmt.Fprintf(out, "== iteration %d of %d\n", it, o.Repeat)
		}
		for _, sc := range scenarios {
			if ctx.Err() != nil {
				break
			}
			res := RunScenario(ctx, cfg, sc)
			res.Iteration = it
			if o.Repeat > 1 && res.LogFile != "" {
				// Keep each iteration's log.
				renamed := strings.TrimSuffix(res.LogFile, ".log") + fmt.Sprintf(".%d.log", it)
				if os.Rename(res.LogFile, renamed) == nil {
					res.LogFile = renamed
				}
			}
			if res.Status == Skip && skipForbidden(res, o) {
				rep.Violations = append(rep.Violations, fmt.Sprintf("%s was skipped (%s), and skips are not allowed here (--require-no-skip)", sc.Name, res.Reason))
			}
			rep.Results = append(rep.Results, res)
			printResult(out, res)
		}
	}
	rep.Finished = time.Now()
	return rep
}

func skipForbidden(r Result, o SuiteOptions) bool {
	if !o.RequireNoSkip {
		return false
	}
	if len(o.RequireNoSkipOn) == 0 {
		return true
	}
	for _, c := range r.SkipCaps {
		if contains(o.RequireNoSkipOn, c) {
			return true
		}
	}
	return false
}

func printResult(w io.Writer, r Result) {
	switch r.Status {
	case Pass:
		fmt.Fprintf(w, "PASS    %-34s %s\n", r.Scenario, r.Duration.Round(10*time.Millisecond))
	case Fail:
		fmt.Fprintf(w, "FAIL    %-34s %s\n%s\n", r.Scenario, r.Duration.Round(10*time.Millisecond), r.Detail)
		if r.LogFile != "" {
			fmt.Fprintf(w, "  log: %s\n", r.LogFile)
		}
	case Skip:
		fmt.Fprintf(w, "SKIP    %-34s %s\n", r.Scenario, r.Reason)
	case NotRun:
		// Not printed one by one: the summary counts them.
	}
}

// Summary prints the totals, and lists what was not a pass.
func (r *Report) Summary(w io.Writer) {
	pass, fail, skip, notrun := r.Counts()
	fmt.Fprintf(w, "\n== %s: %d passed, %d failed, %d skipped", r.Target, pass, fail, skip)
	if notrun > 0 {
		fmt.Fprintf(w, "   (%d not meant for this target, left out)", notrun)
	}
	fmt.Fprintf(w, "   in %s\n", r.Finished.Sub(r.Started).Round(100*time.Millisecond))
	var left []string
	for _, x := range r.Results {
		if x.Status == NotRun && x.Iteration <= 1 {
			left = append(left, x.Scenario)
		}
	}
	if len(left) > 0 {
		fmt.Fprintf(w, "   not meant for this target: %s\n", strings.Join(left, ", "))
	}
	for _, x := range r.Results {
		switch x.Status {
		case Skip:
			fmt.Fprintf(w, "   skipped %-30s %s\n", x.Scenario, x.Reason)
		case Fail:
			fmt.Fprintf(w, "   FAILED  %-30s %s\n", x.Scenario, firstLine(x.Reason))
		}
	}
	for _, v := range r.Violations {
		fmt.Fprintf(w, "   NOT ALLOWED: %s\n", v)
	}
	if skip > 0 && len(r.Violations) == 0 {
		fmt.Fprintf(w, "   A skipped scenario checked nothing. Use --require-no-skip to make skips fail the run.\n")
	}
}

// WriteReports writes report.json and junit.xml into dir.
func (r *Report) WriteReports(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), b, 0o644); err != nil {
		return err
	}
	x, err := r.junit()
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "junit.xml"), x, 0o644)
}

type junitSuite struct {
	XMLName  xml.Name    `xml:"testsuite"`
	Name     string      `xml:"name,attr"`
	Tests    int         `xml:"tests,attr"`
	Failures int         `xml:"failures,attr"`
	Skipped  int         `xml:"skipped,attr"`
	Time     string      `xml:"time,attr"`
	Cases    []junitCase `xml:"testcase"`
}

type junitCase struct {
	Name    string    `xml:"name,attr"`
	Class   string    `xml:"classname,attr"`
	Time    string    `xml:"time,attr"`
	Failure *junitMsg `xml:"failure,omitempty"`
	Skipped *junitMsg `xml:"skipped,omitempty"`
}

type junitMsg struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

func (r *Report) junit() ([]byte, error) {
	s := junitSuite{Name: "wei-e2e." + r.Target}
	for _, x := range r.Results {
		if x.Status == NotRun {
			continue
		}
		name := x.Scenario
		if x.Iteration > 1 {
			name += fmt.Sprintf("#%d", x.Iteration)
		}
		c := junitCase{Name: name, Class: s.Name, Time: fmt.Sprintf("%.3f", x.Duration.Seconds())}
		switch x.Status {
		case Fail:
			c.Failure = &junitMsg{Message: firstLine(x.Reason), Text: x.Detail}
			s.Failures++
		case Skip:
			c.Skipped = &junitMsg{Message: x.Reason}
			s.Skipped++
		}
		s.Tests++
		s.Cases = append(s.Cases, c)
	}
	for _, v := range r.Violations {
		s.Cases = append(s.Cases, junitCase{Name: "require-no-skip", Class: s.Name, Failure: &junitMsg{Message: v}})
		s.Tests++
		s.Failures++
	}
	s.Time = fmt.Sprintf("%.3f", r.Finished.Sub(r.Started).Seconds())
	b, err := xml.MarshalIndent(s, "", "  ")
	return append([]byte(xml.Header), b...), err
}

// CheckAll loads every scenario file: parse, resolve, declarations, loads.
// It is what `make e2e-check` and the unit test run.
func CheckAll(files []string) ([]*Scenario, []error) {
	var out []*Scenario
	var errs []error
	names := map[string]string{}
	for _, f := range files {
		sc, err := Load(f)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if prev, dup := names[sc.Name]; dup {
			errs = append(errs, fmt.Errorf("%s and %s have the same name", prev, f))
			continue
		}
		names[sc.Name] = f
		out = append(out, sc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, errs
}
