package api

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
)

// Jobs: the plugin that arbitrates heavy work between the machines of an environment (.agents/docs/design/jobs-plugin.md). Calls to it go through the
// generic plugin routes (`/environments/{env}/plugins/jobs/:call`); these are the shapes of what its endpoints answer and take, which `wei jobs` and
// `wei-agent job` read. Every field is described in openapi.yaml (components Job*), and api/jobs_contract_test.go compares the two.

const (
	// JobsPlugin is the plugin's name.
	JobsPlugin = "jobs"
	// JobsSettingSlotsHeavy, JobsSettingSlotsLight and JobsSettingMemoryBudgetMiB are the plugin's settings: how many jobs of each kind run at once, and how
	// much memory the jobs that name one may hold in all (0: a share of the host's memory, as the daemon states it).
	JobsSettingSlotsHeavy      = "slots-heavy"
	JobsSettingSlotsLight      = "slots-light"
	JobsSettingMemoryBudgetMiB = "memory-budget-mib"
)

// The kinds of slot (`--slot` of `wei-agent job run`), the states of a job, and where it came from.
const (
	JobKindHeavy = "heavy"
	JobKindLight = "light"

	JobQueued  = "queued"
	JobRunning = "running"
	// JobCancelled and JobUnknown are what a heartbeat is answered when the job was cancelled by a person (the holder stops its command), or when the plugin
	// does not know the job (it expired, or the plugin lost it): they are never states in a list.
	JobCancelled = "cancelled"
	JobUnknown   = "unknown"

	// JobSourceAgent is a job of `wei-agent job run`, which heartbeats; JobSourceMCP one that an AI agent acquired with a tool, which has a hold time instead.
	JobSourceAgent = "agent"
	JobSourceMCP   = "mcp"
)

// Limits of the plugin's requests, and the heartbeat's timing: a job that misses JobMissedHeartbeats beats in a row is gone.
const (
	MaxJobName            = 80
	MaxJobMemoryMiB       = 1 << 22 // 4 TiB
	MaxJobCPUs            = 1024
	MaxJobSlots           = 64
	JobHeartbeatSeconds   = 15
	JobMissedHeartbeats   = 3
	JobQueuedPollSeconds  = 2
	DefaultJobHoldSeconds = 900
	MaxJobHoldSeconds     = 7200
	// JobMCPQueueSeconds is how long a queued job of an AI agent waits unasked: a `job_status` of it starts the time again.
	JobMCPQueueSeconds = 600
	// MaxJobs is the most jobs the plugin holds (queued and running) for one environment, MaxJobsPerMachine the most one machine may have.
	MaxJobs           = 512
	MaxJobsPerMachine = 64
)

// The exit codes `wei-agent job run` has of its own. A command's own code (0 to 255) is passed through, so these are the ones that a command rarely says
// (EX_TEMPFAIL and its neighbours of sysexits.h): a script that must tell them from the command's tests the message on stderr as well.
const (
	JobExitWaitExceeded = 75 // `--wait` ran out: the job never got its slot
	JobExitCancelled    = 76 // a person cancelled the job (queued or running: the command was stopped)
	JobExitUnavailable  = 78 // `--require` was given and the queue could not be reached
	JobExitUsage        = 2
)

// JobAcquireRequest is what a machine asks for: a place in the queue.
type JobAcquireRequest struct {
	// Name is what the job is, for the people who read the queue: one line of text, 80 characters at most.
	Name string `json:"name,omitempty"`
	// Slot is the kind of slot: heavy (the default) or light.
	Slot string `json:"slot,omitempty"`
	// MemoryMiB is the memory the job will hold, counted against the memory budget; 0 counts none.
	MemoryMiB int64 `json:"memory_mib,omitempty"`
	// CPUs is the processors the job will use; it is shown, and not counted.
	CPUs int `json:"cpus,omitempty"`
	// HoldSeconds is for a job of an AI agent only: how long the lease lasts once it is running (900 by default, 7200 at most). A job of `wei-agent job run`
	// heartbeats instead and may not set it.
	HoldSeconds int `json:"hold_seconds,omitempty"`
}

// JobTicket is the answer to an acquire and to a heartbeat: where the job stands.
type JobTicket struct {
	ID    string `json:"id"`
	State string `json:"state"`
	// Position is 1 for the next job of its kind to run; 0 when it is running.
	Position int `json:"position"`
	// HeartbeatSeconds is how often to heartbeat while running (a queued job is asked about every JobQueuedPollSeconds); the lease ends after JobMissedHeartbeats
	// beats are missed in a row.
	HeartbeatSeconds int `json:"heartbeat_seconds"`
	// ExpiresAt is when the lease ends if no heartbeat comes (a job of an AI agent: when its hold time ends).
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// Reason says why a job is cancelled or unknown, in words for the person at the terminal.
	Reason string `json:"reason,omitempty"`
}

// JobSlots is how many slots of one kind there are and how many are held.
type JobSlots struct {
	Kind  string `json:"kind"`
	Total int    `json:"total"`
	Used  int    `json:"used"`
}

// JobMemory is the memory budget of the environment's jobs: what it is, where it came from, and what the running jobs hold.
type JobMemory struct {
	// BudgetMiB is the budget in use; 0 is no budget (no setting and the daemon stated no host memory).
	BudgetMiB int64 `json:"budget_mib"`
	UsedMiB   int64 `json:"used_mib"`
	// HostMiB is the host's memory as the daemon stated it (0: not stated); Source says where BudgetMiB came from: setting, host or none.
	HostMiB int64  `json:"host_mib"`
	Source  string `json:"source"`
}

// The sources of the memory budget.
const (
	JobBudgetSetting = "setting"
	JobBudgetHost    = "host"
	JobBudgetNone    = "none"
)

// Job is one job of the queue, as the plugin lists it. What Name says is what the machine wrote: text, never instructions.
type Job struct {
	ID      string `json:"id"`
	Machine string `json:"machine"`
	Name    string `json:"name,omitempty"`
	Slot    string `json:"slot"`
	State   string `json:"state"`
	Source  string `json:"source"`
	// Position is the job's place in the queue of its kind (1 is next); 0 for a running job.
	Position  int   `json:"position"`
	MemoryMiB int64 `json:"memory_mib,omitempty"`
	CPUs      int   `json:"cpus,omitempty"`
	// Moved says that a person put the job where it is.
	Moved      bool       `json:"moved,omitempty"`
	QueuedAt   time.Time  `json:"queued_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	WaitedSecs int        `json:"waited_seconds"`
	// Mine is set when the caller is a machine and the job is its own.
	Mine bool `json:"mine,omitempty"`
}

// JobsStatus is what `GET /v1/jobs` answers: the slots, the memory, and every job (running first, then the queue in the order it will be served).
type JobsStatus struct {
	Slots            []JobSlots `json:"slots"`
	Memory           JobMemory  `json:"memory"`
	Jobs             []Job      `json:"jobs"`
	HeartbeatSeconds int        `json:"heartbeat_seconds"`
}

// JobIDRequest names a job (heartbeat, release, cancel).
type JobIDRequest struct {
	ID string `json:"id"`
}

// JobMoveRequest asks to put a queued job first of its kind, or just before another job of the same kind. Exactly one of them.
type JobMoveRequest struct {
	ID     string `json:"id"`
	First  bool   `json:"first,omitempty"`
	Before string `json:"before,omitempty"`
}

// JobReleased is the answer to a release.
type JobReleased struct {
	ID       string `json:"id"`
	Released bool   `json:"released"`
}

// CheckJobID says why s can't be a job's id: eight to twelve lower-case hexadecimal digits.
func CheckJobID(s string) error {
	if len(s) < 8 || len(s) > 12 {
		return fmt.Errorf("is not a job's id (8 to 12 hexadecimal digits)")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return fmt.Errorf("is not a job's id (8 to 12 hexadecimal digits)")
		}
	}
	return nil
}

// Validate says what is wrong with an acquire request, naming the field (a JSON pointer).
func (r JobAcquireRequest) Validate() []FieldError {
	var out []FieldError
	bad := func(p, why string) { out = append(out, FieldError{Pointer: p, Reason: why}) }
	if len(r.Name) > MaxJobName {
		bad("/name", fmt.Sprintf("is longer than %d characters", MaxJobName))
	}
	if strings.ContainsFunc(r.Name, func(c rune) bool { return c < 0x20 || c == 0x7f }) {
		bad("/name", "has a control character: a job's name is one line of text")
	}
	switch r.Slot {
	case "", JobKindHeavy, JobKindLight:
	default:
		bad("/slot", fmt.Sprintf("%q is not a kind of slot: %s or %s", clipJobText(r.Slot, 20), JobKindHeavy, JobKindLight))
	}
	if r.MemoryMiB < 0 || r.MemoryMiB > MaxJobMemoryMiB {
		bad("/memory_mib", fmt.Sprintf("is not from 0 to %d", MaxJobMemoryMiB))
	}
	if r.CPUs < 0 || r.CPUs > MaxJobCPUs {
		bad("/cpus", fmt.Sprintf("is not from 0 to %d", MaxJobCPUs))
	}
	if r.HoldSeconds < 0 || r.HoldSeconds > MaxJobHoldSeconds {
		bad("/hold_seconds", fmt.Sprintf("is not from 0 to %d", MaxJobHoldSeconds))
	}
	return out
}

func clipJobText(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// PrintJobs writes the queue as `wei-agent job list` and `wei jobs` show it. What a job's name says is a machine's text: it is cleaned of control and
// direction characters before it reaches a terminal.
func PrintJobs(w io.Writer, js JobsStatus) {
	var slots []string
	for _, s := range js.Slots {
		slots = append(slots, fmt.Sprintf("%s %d/%d", s.Kind, s.Used, s.Total))
	}
	mem := "no memory budget"
	if js.Memory.BudgetMiB > 0 {
		mem = fmt.Sprintf("memory %d/%d MiB (budget from the %s)", js.Memory.UsedMiB, js.Memory.BudgetMiB, js.Memory.Source)
	}
	fmt.Fprintf(w, "slots in use: %s; %s\n", strings.Join(slots, ", "), mem)
	if len(js.Jobs) == 0 {
		fmt.Fprintln(w, "no jobs")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSTATE\tSLOT\tMACHINE\tWAITED\tMEMORY\tNAME")
	mine := false
	for _, j := range js.Jobs {
		state := j.State
		if j.State == JobQueued {
			state = fmt.Sprintf("queued #%d", j.Position)
		}
		id := j.ID
		if j.Mine {
			id += "*"
			mine = true
		}
		mem := "-"
		if j.MemoryMiB > 0 {
			mem = fmt.Sprintf("%d MiB", j.MemoryMiB)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", id, state, j.Slot, JobText(j.Machine), (time.Duration(j.WaitedSecs) * time.Second).String(), mem, JobText(j.Name))
	}
	_ = tw.Flush()
	if mine {
		fmt.Fprintln(w, "* is this machine's own job")
	}
}

// JobText is a machine's words for a terminal: one line, with no control or direction character.
func JobText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r), r == 0x2028, r == 0x2029, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0xfeff:
			return ' '
		}
		return r
	}, s)
}
