package vagrantcli

import (
	"fmt"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// JobsCmd is `jobs`: the environment's job queue, a plugin (docs/plugins.md, "jobs"). The machines ask for their turns with `wei-agent job run`; these are for
// the person who looks at the queue and, when it is stuck or unfair, cancels or moves a job.
type JobsCmd struct {
	List   JobsListCmd   `cmd:"" default:"withargs" help:"Shows the queue: the slots, the memory, who runs and who waits."`
	Cancel JobsCancelCmd `cmd:"" help:"Takes a job out of the queue; a job that runs is stopped by its machine's agent."`
	Move   JobsMoveCmd   `cmd:"" help:"Puts a waiting job first of its kind, or just before another."`
}

type JobsListCmd struct {
	EnvName string `arg:"" optional:"" name:"env" help:"The environment (default: the project's)."`
	Env     string `name:"env" help:"The environment (default: the project's)."`
}

type JobsCancelCmd struct {
	ID string `arg:"" help:"The job's id, as the list shows it."`
	pluginEnvFlag
}

type JobsMoveCmd struct {
	ID     string `arg:"" help:"The job's id, as the list shows it."`
	First  bool   `name:"first" help:"Put the job first of its kind."`
	Before string `name:"before" help:"Put the job just before this one (the same kind of slot)."`
	pluginEnvFlag
}

func (c *JobsListCmd) Run(s *session) error {
	flag := c.Env
	if flag == "" {
		flag = c.EnvName
	}
	env, err := s.pluginEnv(flag)
	if err != nil {
		return err
	}
	st, err := s.cl.Jobs(s.ctx, env)
	if err != nil {
		return jobsErr(s, err)
	}
	if s.ui.mr {
		recordJobs(s, st)
		return nil
	}
	var b strings.Builder
	api.PrintJobs(&b, st)
	s.ui.Say(strings.TrimRight(b.String(), "\n"))
	return nil
}

func recordJobs(s *session, st api.JobsStatus) {
	for _, sl := range st.Slots {
		s.ui.Record("jobs", "jobs-slots", sl.Kind, fmt.Sprint(sl.Used), fmt.Sprint(sl.Total))
	}
	s.ui.Record("jobs", "jobs-memory", fmt.Sprint(st.Memory.BudgetMiB), fmt.Sprint(st.Memory.UsedMiB), st.Memory.Source)
	for _, j := range st.Jobs {
		s.ui.Record(j.Machine, "jobs-job", j.ID, j.State, j.Slot, fmt.Sprint(j.Position), fmt.Sprint(j.MemoryMiB), api.JobText(j.Name))
	}
}

func (c *JobsCancelCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	if err := api.CheckJobID(c.ID); err != nil {
		return failf("The job id %q %v.", c.ID, err)
	}
	if _, err := s.cl.CancelJob(s.ctx, env, c.ID); err != nil {
		return jobsErr(s, err)
	}
	s.ui.Info(c.ID, "Cancelled. A job that was running is stopped by its machine's agent at its next heartbeat (a few seconds).")
	return nil
}

func (c *JobsMoveCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	if c.First == (c.Before != "") {
		return failf("Say where to move the job: --first, or --before ID (exactly one).")
	}
	if err := api.CheckJobID(c.ID); err != nil {
		return failf("The job id %q %v.", c.ID, err)
	}
	st, err := s.cl.MoveJob(s.ctx, env, api.JobMoveRequest{ID: c.ID, First: c.First, Before: c.Before})
	if err != nil {
		return jobsErr(s, err)
	}
	for _, j := range st.Jobs {
		if j.ID == c.ID {
			s.ui.Info(c.ID, fmt.Sprintf("Moved: it is now number %d in the %s queue.", j.Position, j.Slot))
			return nil
		}
	}
	s.ui.Info(c.ID, "Moved.")
	return nil
}

// jobsErr says how to turn the plugin on when it is off.
func jobsErr(s *session, err error) error {
	if strings.Contains(err.Error(), "not enabled") {
		return failf("The job queue (the jobs plugin) is not turned on in this environment: `%s plugin enable jobs` turns it on.", s.a.Prog)
	}
	return err
}
