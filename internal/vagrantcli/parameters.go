package vagrantcli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// What `up` asks for: the parameters that the boxes of the machines it is about to make declare (.agents/docs/design/box-parameters.md,
// phase 1). Answers come from the Vagrantfile (`i.parameter`) and from `-P MACHINE.NAME=VALUE`; a required parameter that has none is asked
// for on a terminal (and every optional one with --ask-all), and without a terminal the command is refused, naming every missing parameter
// and the line to add. Nothing is asked for a machine that exists: it keeps the answers it was set up with.

// parameterFlags are the options of `up` that are about parameters.
type parameterFlags struct {
	Parameters []string `name:"parameter" short:"P" placeholder:"MACHINE.NAME=VALUE" help:"An answer for a parameter of a machine's box, over the Vagrantfile's (repeatable). A machine that exists is not changed by it: a different answer is refused."`
	AskAll     bool     `name:"ask-all" help:"Ask for the parameters that have a default too, on a terminal."`
}

// parameterAnswer is one -P.
type parameterAnswer struct{ machine, name, value string }

// parseParameterFlags reads the -P options. A bare NAME=VALUE is for a Vagrantfile of one machine.
func parseParameterFlags(list []string, machines []string) ([]parameterAnswer, error) {
	var out []parameterAnswer
	for _, raw := range list {
		left, value, ok := strings.Cut(raw, "=")
		if !ok || left == "" {
			return nil, usagef("-P wants MACHINE.NAME=VALUE; %q has no = or no name", clip(raw, 40))
		}
		machine, name := "", left
		if i := strings.LastIndex(left, "."); i >= 0 {
			machine, name = left[:i], left[i+1:]
		}
		if machine == "" {
			if len(machines) != 1 {
				return nil, usagef("-P %s: say which machine: MACHINE.NAME=VALUE (the Vagrantfile has %d machines)", clip(left, 40), len(machines))
			}
			machine = machines[0]
		}
		if !api.ParameterNameValid(name) {
			return nil, usagef("-P %s: %q is not a parameter name (lowercase letters, digits and underscores)", clip(left, 40), clip(name, 40))
		}
		if i := slices.IndexFunc(out, func(a parameterAnswer) bool { return a.machine == machine && a.name == name }); i >= 0 {
			return nil, usagef("-P %s.%s is given twice", machine, name)
		}
		out = append(out, parameterAnswer{machine, name, value})
	}
	return out, nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// answerParameters puts the -P answers into the spec, and asks for what a machine that is about to be made lacks.
func (s *session) answerParameters(ts *targetSet, m *mapped, flags parameterFlags) error {
	var machines []string
	for _, ms := range m.Spec.Machines {
		machines = append(machines, string(ms.Name))
	}
	given, err := parseParameterFlags(flags.Parameters, machines)
	if err != nil {
		return err
	}
	selected := map[string]machineInfo{}
	for _, mi := range ts.Selected {
		selected[mi.Name] = mi
	}
	for _, a := range given {
		i := slices.IndexFunc(m.Spec.Machines, func(ms api.MachineSpec) bool { return string(ms.Name) == a.machine })
		if i < 0 {
			return failf("-P %s.%s: the Vagrantfile has no machine %q (it has: %s)", a.machine, a.name, a.machine, strings.Join(machines, ", "))
		}
		if _, ok := selected[a.machine]; !ok {
			return failf("-P %s.%s: the machine %q is not one that this command brings up", a.machine, a.name, a.machine)
		}
		ms := &m.Spec.Machines[i]
		if ms.Parameters == nil {
			ms.Parameters = map[string]string{}
		}
		ms.Parameters[a.name] = a.value
		if a.name == api.ParameterPassword && a.value != "" {
			m.Secrets = append(m.Secrets, a.value)
			s.ui.mask.Add(a.value)
		}
	}
	// What a machine that is about to be made is asked for: only a catalog box declares anything in this version.
	var entries []api.CatalogEntry
	fetched := false
	type want struct {
		idx   int
		entry api.CatalogEntry
	}
	var wants []want
	for i, ms := range m.Spec.Machines {
		mi, ok := selected[string(ms.Name)]
		if !ok || mi.created() || !catalog.IsCatalogName(string(ms.Box)) {
			continue
		}
		if !fetched {
			if entries, err = s.cl.ListBoxCatalog(s.ctx, false); err != nil {
				return err
			}
			fetched = true
		}
		for _, e := range entries {
			if e.Box == ms.Box && len(e.Parameters) > 0 {
				wants = append(wants, want{i, e})
			}
		}
	}
	if len(wants) == 0 {
		if flags.AskAll {
			s.ui.Info("", "--ask-all: none of the machines to be made has a box with parameters.")
		}
		return nil
	}
	interactive := s.interactive()
	if flags.AskAll && !interactive {
		return failf("--ask-all asks on a terminal, and there is none here (or --no-tty was given): give the answers with i.parameter in the Vagrantfile or -P MACHINE.NAME=VALUE")
	}
	var problems []string
	in := bufio.NewReader(s.a.Stdin)
	for _, w := range wants {
		ms := &m.Spec.Machines[w.idx]
		plan := m.plan(string(ms.Name))
		var missing, optional []api.Parameter
		for _, p := range w.entry.Parameters {
			if p.Secret {
				continue // the daemon makes the service's password; a person asks for it in a later version
			}
			if _, have := ms.Parameters[p.Name]; have {
				continue
			}
			if p.Required {
				missing = append(missing, p)
			} else if flags.AskAll {
				optional = append(optional, p)
			}
		}
		if len(missing) > 0 && !interactive {
			problems = append(problems, s.missingText(plan, ms, w.entry, missing))
			continue
		}
		for _, p := range append(missing, optional...) {
			v, err := s.askParameter(in, ms, p)
			if err != nil {
				return err
			}
			if ms.Parameters == nil {
				ms.Parameters = map[string]string{}
			}
			ms.Parameters[p.Name] = v
		}
	}
	if len(problems) > 0 {
		return failf("%s", strings.Join(problems, "\n"))
	}
	return nil
}

// missingText is the refusal for the required parameters of one machine that nobody answered, with the line to add for each.
func (s *session) missingText(plan *machinePlan, ms *api.MachineSpec, e api.CatalogEntry, missing []api.Parameter) string {
	where := "the provider block of " + fmt.Sprintf("%q", string(ms.Name))
	if plan != nil && plan.Cfg.Line > 0 && s.proj != nil {
		where += fmt.Sprintf(" (%s:%d)", s.display(s.proj.File), plan.Cfg.Line)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "machine %q (%s): %s no answer:\n", string(ms.Name), e.Box, plural(len(missing), "required parameter has", "required parameters have"))
	w := 0
	for _, p := range missing {
		w = max(w, len(p.Name))
	}
	for _, p := range missing {
		fmt.Fprintf(&b, "  %-*s  add to %s: i.parameter %q, \"VALUE\"   (or: %s up -P %s.%s=VALUE)\n", w, p.Name, where, p.Name, s.a.Prog, ms.Name, p.Name)
	}
	return strings.TrimRight(b.String(), "\n")
}

// askParameter asks for one parameter on the terminal: up to three tries, each checked against the declaration (which the daemon checks
// again). An empty answer takes the default of an optional parameter.
func (s *session) askParameter(in *bufio.Reader, ms *api.MachineSpec, p api.Parameter) (string, error) {
	label := p.Title
	if label == "" {
		label = p.Name
	}
	var tags []string
	if p.Required {
		tags = append(tags, "required")
	} else {
		tags = append(tags, "default "+quoteDefault(p.Default))
	}
	if p.Description != "" {
		s.ui.Prompt("  " + strings.TrimSpace(p.Description) + "\n")
	}
	for try := 0; try < 3; try++ {
		s.ui.Prompt(fmt.Sprintf("%s.%s: %s (%s): ", ms.Name, p.Name, label, strings.Join(tags, ", ")))
		line, err := s.readLine(in)
		if err != nil {
			return "", err
		}
		v := strings.TrimRight(line, "\r\n")
		if v == "" && !p.Required {
			v = p.Default
		}
		if why := p.CheckValue(v, nil); why != "" {
			s.ui.Prompt("  The answer " + why + ".\n")
			continue
		}
		return v, nil
	}
	return "", failf("%s.%s: three answers were refused; nothing was made", ms.Name, p.Name)
}

// readLine reads a line, or stops when the command is interrupted (a read on a terminal does not).
func (s *session) readLine(in *bufio.Reader) (string, error) {
	type res struct {
		line string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		l, err := in.ReadString('\n')
		ch <- res{l, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil && (r.err != io.EOF || r.line == "") {
			s.ui.Prompt("\n")
			return "", failf("no answer was given (the input ended); nothing was made")
		}
		return r.line, nil
	case <-s.ctx.Done():
		s.ui.Prompt("\n")
		return "", context.Cause(s.ctx)
	}
}

// parameterLine is the line of the machine's `parameter` for the name, for describing a daemon refusal at the line that gave it.
func parameterLine(cfg vagrantfile.Machine, name string) (int, bool) {
	for _, p := range cfg.Parameters {
		if p.Name == name {
			return p.Line, true
		}
	}
	return 0, false
}
