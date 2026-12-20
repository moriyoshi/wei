package vagrantcli

import (
	"sync"
)

// aroundEach runs one command's work for the machines in names, with each
// machine's triggers around that machine's own part of it: the triggers that
// wait before, then the machine's part, then the triggers that wait after.
//
// The daemon does one operation for all machines named in a request, so a
// machine that has a trigger for this action gets a request of its own, and
// the machines with none stay together in one request. A project without
// triggers for the action therefore sends one request, as before. part does the
// work for the machines it is given.
//
// With parallel, the parts of the machines with triggers and the request for
// the others run at the same time, and a failure doesn't stop what already
// runs; the first failure (in the order of names) is returned, the others are
// shown. Without it, the machines go one after another in the order of names,
// the ones with no trigger that follow each other in one request, and the
// first failure ends the command: the machines after it are not started.
func (s *session) aroundEach(ts *targetSet, m *mapped, action string, names []string, parallel bool, part func(names []string) error) error {
	trs := make(map[string][]trigger, len(names))
	waits := map[string]bool{}
	for _, n := range names {
		trs[n] = s.machineTriggers(ts, m, n)
		for i := range trs[n] {
			if trs[n][i].matches("before", action, n) || trs[n][i].matches("after", action, n) {
				waits[n] = true
			}
		}
	}
	if len(waits) == 0 {
		return part(names)
	}
	type unit struct {
		names []string
		own   bool // one machine, with its triggers
	}
	var units []unit
	var plain []string
	flush := func() {
		if len(plain) > 0 {
			units = append(units, unit{names: plain})
			plain = nil
		}
	}
	for _, n := range names {
		if !waits[n] {
			plain = append(plain, n)
			continue
		}
		if !parallel {
			flush()
		}
		units = append(units, unit{names: []string{n}, own: true})
	}
	flush()
	run := func(u unit) error {
		if !u.own {
			return part(u.names)
		}
		n := u.names[0]
		if err := s.fire(s.ctx, trs[n], "before", action, ts, n); err != nil {
			return err
		}
		if err := part(u.names); err != nil {
			return err
		}
		return s.fire(s.ctx, trs[n], "after", action, ts, n)
	}
	if !parallel {
		for _, u := range units {
			if err := run(u); err != nil {
				return err
			}
		}
		return nil
	}
	errs := make([]error, len(units))
	var wg sync.WaitGroup
	for i, u := range units {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = run(u)
		}()
	}
	wg.Wait()
	var first error
	for _, err := range errs {
		switch {
		case err == nil:
		case first == nil:
			first = err
		default:
			s.ui.Error(s.explain(err))
		}
	}
	return first
}
