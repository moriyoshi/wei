package jobs

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/moriyoshi/wei/api"
)

// Config is what the arbiter hands out: slots of each kind, and the memory the jobs that name one may hold in all (0: no budget).
type Config struct {
	SlotsHeavy, SlotsLight int
	BudgetMiB              int64
	// HostMiB and BudgetSource are only for the listing: where the budget came from.
	HostMiB      int64
	BudgetSource string
}

func (c Config) slots(kind string) int {
	if kind == api.JobKindLight {
		return c.SlotsLight
	}
	return c.SlotsHeavy
}

// Refusal is a request the arbiter does not grant, with the HTTP status the handler answers and the field it names.
type Refusal struct {
	Status int
	Field  string
	Msg    string
}

func (r *Refusal) Error() string {
	if r.Field != "" {
		return r.Field + ": " + r.Msg
	}
	return r.Msg
}

func refuse(status int, field, format string, a ...any) *Refusal {
	return &Refusal{Status: status, Field: field, Msg: fmt.Sprintf(format, a...)}
}

// job is one entry: queued, or running (it holds a lease and a slot).
type job struct {
	ID       string    `json:"id"`
	Machine  string    `json:"machine"`
	Name     string    `json:"name,omitempty"`
	Kind     string    `json:"kind"`
	MemMiB   int64     `json:"memory_mib,omitempty"`
	CPUs     int       `json:"cpus,omitempty"`
	Source   string    `json:"source"`
	Running  bool      `json:"running,omitempty"`
	Moved    bool      `json:"moved,omitempty"`
	Queued   time.Time `json:"queued_at"`
	Started  time.Time `json:"started_at,omitempty"`
	Expires  time.Time `json:"expires_at"`
	HoldSecs int       `json:"hold_seconds,omitempty"`
}

// ended is a job that a person cancelled, kept for a while so that its holder's next heartbeat can be told.
type ended struct {
	ID      string    `json:"id"`
	Machine string    `json:"machine"`
	Reason  string    `json:"reason"`
	Until   time.Time `json:"until"`
}

// Queue is the arbiter: the slots, the memory budget, the queue and the leases. Everything it knows is in memory, and Save is told after each change that
// a restart must not forget (not after a heartbeat: a restart gives every lease a whole new period to be heard from).
type Queue struct {
	mu     sync.Mutex
	now    func() time.Time
	cfg    Config
	beat   time.Duration
	missed int
	jobs   []*job // queue order for the queued ones; running ones keep the order they started in
	ended  []ended
	served map[string]uint64 // the sequence number of each machine's last grant: the least recently served machine goes first
	seq    uint64
	// Save is called with the state after a change; Log, with one line of what happened.
	Save func(State)
	Log  func(string)
}

// State is what is kept across a restart.
type State struct {
	Version int               `json:"version"`
	Seq     uint64            `json:"seq"`
	Served  map[string]uint64 `json:"served,omitempty"`
	Jobs    []*job            `json:"jobs"`
	Ended   []ended           `json:"ended,omitempty"`
}

// NewQueue makes an arbiter. now is the clock; beat is how often a running job heartbeats and missed how many beats it may miss.
func NewQueue(cfg Config, now func() time.Time, beat time.Duration, missed int) *Queue {
	if now == nil {
		now = time.Now
	}
	if beat <= 0 {
		beat = api.JobHeartbeatSeconds * time.Second
	}
	if missed <= 0 {
		missed = api.JobMissedHeartbeats
	}
	return &Queue{now: now, cfg: cfg, beat: beat, missed: missed, served: map[string]uint64{}}
}

func (q *Queue) lease() time.Duration { return q.beat * time.Duration(q.missed) }

// queuedLife is how long a queued job of a machine that heartbeats may go unheard: as long as a lease.
func (q *Queue) logf(format string, a ...any) {
	if q.Log != nil {
		q.Log(fmt.Sprintf(format, a...))
	}
}

// Restore loads what Save kept. Every lease and every queued job gets a whole new period to be heard from, because the plugin was down and its holders
// could not heartbeat; a job of an AI agent keeps the end of its hold time.
func (q *Queue) Restore(s State) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	q.jobs, q.ended, q.served, q.seq = nil, nil, map[string]uint64{}, s.Seq
	for k, v := range s.Served {
		q.served[k] = v
	}
	for _, j := range s.Jobs {
		if j == nil || api.CheckJobID(j.ID) != nil || !validMachine(j.Machine) || (j.Kind != api.JobKindHeavy && j.Kind != api.JobKindLight) {
			continue
		}
		switch {
		case j.Source == api.JobSourceMCP && j.Running:
			// keeps its own end
		case j.Source == api.JobSourceMCP:
			j.Expires = now.Add(api.JobMCPQueueSeconds * time.Second)
		default:
			j.Expires = now.Add(q.lease())
		}
		q.jobs = append(q.jobs, j)
	}
	for _, e := range s.Ended {
		if e.Until.After(now) {
			q.ended = append(q.ended, e)
		}
	}
	q.schedule(now)
}

func (q *Queue) snapshot() State {
	s := State{Version: 1, Seq: q.seq, Served: map[string]uint64{}, Jobs: slices.Clone(q.jobs), Ended: slices.Clone(q.ended)}
	for k, v := range q.served {
		s.Served[k] = v
	}
	// a machine that has no job is forgotten, or the table would grow with every machine that ever was
	live := map[string]bool{}
	for _, j := range q.jobs {
		live[j.Machine] = true
	}
	for k := range s.Served {
		if !live[k] {
			delete(s.Served, k)
		}
	}
	return s
}

func (q *Queue) changed() {
	if q.Save != nil {
		q.Save(q.snapshot())
	}
}

// SetConfig changes the slots and the budget (a test; the plugin reads its settings once, at its start).
func (q *Queue) SetConfig(c Config) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.cfg = c
	q.schedule(q.now())
	q.changed()
}

func validMachine(m string) bool {
	if m == "" || len(m) > 63 {
		return false
	}
	for i := 0; i < len(m); i++ {
		c := m[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_') {
			return false
		}
	}
	return true
}

// cleanLine is a machine's text as one line the people who read the queue can trust to be only text: no control or direction character.
func cleanLine(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r), r == 0x2028, r == 0x2029, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0xfeff:
			return ' '
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

func newID(taken func(string) bool) string {
	for {
		var b [4]byte
		_, _ = rand.Read(b[:])
		id := hex.EncodeToString(b[:])
		if !taken(id) {
			return id
		}
	}
}

func (q *Queue) find(id string) *job {
	for _, j := range q.jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

func (q *Queue) running(kind string) (n int, mem int64) {
	for _, j := range q.jobs {
		if j.Running {
			if j.Kind == kind {
				n++
			}
			mem += j.MemMiB
		}
	}
	return n, mem
}

func (q *Queue) memoryUsed() int64 {
	var m int64
	for _, j := range q.jobs {
		if j.Running {
			m += j.MemMiB
		}
	}
	return m
}

// Acquire puts a job in the queue for a machine, and grants it at once when a slot and the memory are free and nobody is ahead of it. source is
// api.JobSourceAgent or api.JobSourceMCP.
func (q *Queue) Acquire(machine, source string, r api.JobAcquireRequest) (api.JobTicket, *Refusal) {
	if !validMachine(machine) {
		return api.JobTicket{}, refuse(http.StatusBadRequest, "", "the daemon did not say which machine asks")
	}
	if errs := r.Validate(); len(errs) > 0 {
		return api.JobTicket{}, refuse(http.StatusBadRequest, errs[0].Pointer, "%s", errs[0].Reason)
	}
	if source == api.JobSourceAgent && r.HoldSeconds != 0 {
		return api.JobTicket{}, refuse(http.StatusBadRequest, "/hold_seconds", "is for the jobs of AI agents: a job of wei-agent job run heartbeats and holds its slot as long as it does")
	}
	kind := r.Slot
	if kind == "" {
		kind = api.JobKindHeavy
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	q.expire(now)
	if q.cfg.BudgetMiB > 0 && r.MemoryMiB > q.cfg.BudgetMiB {
		return api.JobTicket{}, refuse(http.StatusConflict, "/memory_mib", "%d MiB is more than the whole memory budget of this environment's jobs (%d MiB): it could never run; raise the setting %s or ask for less",
			r.MemoryMiB, q.cfg.BudgetMiB, api.JobsSettingMemoryBudgetMiB)
	}
	if len(q.jobs) >= api.MaxJobs {
		return api.JobTicket{}, refuse(http.StatusTooManyRequests, "", "the queue holds %d jobs, the most it takes", api.MaxJobs)
	}
	mine := 0
	for _, j := range q.jobs {
		if j.Machine == machine {
			mine++
		}
	}
	if mine >= api.MaxJobsPerMachine {
		return api.JobTicket{}, refuse(http.StatusTooManyRequests, "", "the machine %s has %d jobs in the queue, the most one machine may have", machine, mine)
	}
	hold := r.HoldSeconds
	if source == api.JobSourceMCP && hold == 0 {
		hold = api.DefaultJobHoldSeconds
	}
	j := &job{ID: newID(func(id string) bool { return q.find(id) != nil }), Machine: machine, Name: cleanLine(r.Name), Kind: kind, MemMiB: r.MemoryMiB, CPUs: r.CPUs,
		Source: source, Queued: now, HoldSecs: hold}
	if source == api.JobSourceMCP {
		j.Expires = now.Add(api.JobMCPQueueSeconds * time.Second)
	} else {
		j.Expires = now.Add(q.lease())
	}
	q.jobs = append(q.jobs, j)
	q.logf("%s: %s queued a %s job%s", j.ID, machine, kind, nameSuffix(j))
	q.schedule(now)
	q.changed()
	return q.ticket(j, now), nil
}

func nameSuffix(j *job) string {
	if j.Name == "" {
		return ""
	}
	return " (" + j.Name + ")"
}

// order is the queued jobs of one kind in the order they will be granted. A job that a person moved goes first, in the order of the queue; the rest go
// by machine: the machine that was served least recently (never, before any) takes its oldest job next, so one machine with a long list does not keep the
// others waiting.
func (q *Queue) order(kind string) []*job {
	var rest []*job
	for _, j := range q.jobs {
		if !j.Running && j.Kind == kind {
			rest = append(rest, j)
		}
	}
	served := make(map[string]uint64, len(q.served))
	for k, v := range q.served {
		served[k] = v
	}
	next := q.seq
	var out []*job
	for len(rest) > 0 {
		pick := -1
		for i, j := range rest {
			if j.Moved {
				pick = i
				break
			}
		}
		if pick < 0 {
			seen := map[string]bool{}
			var best uint64
			for i, j := range rest {
				if seen[j.Machine] {
					continue // a machine's own jobs go in the order they came
				}
				seen[j.Machine] = true
				if s := served[j.Machine]; pick < 0 || s < best {
					pick, best = i, s
				}
			}
		}
		j := rest[pick]
		rest = slices.Delete(rest, pick, pick+1)
		out = append(out, j)
		next++
		served[j.Machine] = next
	}
	return out
}

// schedule grants what can be granted. It looks at one kind at a time (the heavy first) and never lets a job behind the head of its kind pass it, so a large
// job is not starved by small ones. A head that waits for memory also holds back the jobs of the other kind that would take memory.
func (q *Queue) schedule(now time.Time) {
	memBlocked := false
	for _, kind := range []string{api.JobKindHeavy, api.JobKindLight} {
		for {
			if used, _ := q.running(kind); used >= q.cfg.slots(kind) {
				break
			}
			ord := q.order(kind)
			if len(ord) == 0 {
				break
			}
			head := ord[0]
			if head.MemMiB > 0 && q.cfg.BudgetMiB > 0 {
				if memBlocked || q.memoryUsed()+head.MemMiB > q.cfg.BudgetMiB {
					memBlocked = true
					break
				}
			}
			q.grant(head, now)
		}
	}
}

func (q *Queue) grant(j *job, now time.Time) {
	j.Running, j.Moved, j.Started = true, false, now
	if j.Source == api.JobSourceMCP {
		j.Expires = now.Add(time.Duration(j.HoldSecs) * time.Second)
	} else {
		j.Expires = now.Add(q.lease())
	}
	q.seq++
	q.served[j.Machine] = q.seq
	// running jobs come first in the list, in the order they started
	i := slices.Index(q.jobs, j)
	q.jobs = slices.Delete(q.jobs, i, i+1)
	n := 0
	for n < len(q.jobs) && q.jobs[n].Running {
		n++
	}
	q.jobs = slices.Insert(q.jobs, n, j)
	q.logf("%s: %s's job runs after %s", j.ID, j.Machine, now.Sub(j.Queued).Round(time.Second))
}

// expire drops the jobs whose lease ran out: a machine that stopped, a command that was killed, a queued job nobody asks about any more.
func (q *Queue) expire(now time.Time) bool {
	changed := false
	q.jobs = slices.DeleteFunc(q.jobs, func(j *job) bool {
		if now.Before(j.Expires) {
			return false
		}
		state := "queued"
		if j.Running {
			state = "running"
		}
		q.logf("%s: %s's %s job expired (no heartbeat, or the hold time ended)", j.ID, j.Machine, state)
		changed = true
		return true
	})
	if n := len(q.ended); n > 0 {
		q.ended = slices.DeleteFunc(q.ended, func(e ended) bool { return !now.Before(e.Until) })
		if len(q.ended) != n {
			changed = true
		}
	}
	if changed {
		q.schedule(now)
	}
	return changed
}

// Tick expires what is due; the plugin calls it every second.
func (q *Queue) Tick() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.expire(q.now()) {
		q.changed()
	}
}

func (q *Queue) positionOf(j *job) int {
	if j.Running {
		return 0
	}
	for i, o := range q.order(j.Kind) {
		if o == j {
			return i + 1
		}
	}
	return 0
}

func (q *Queue) ticket(j *job, now time.Time) api.JobTicket {
	t := api.JobTicket{ID: j.ID, State: api.JobQueued, Position: q.positionOf(j), HeartbeatSeconds: int(q.beat / time.Second)}
	if j.Running {
		t.State = api.JobRunning
	}
	exp := j.Expires
	t.ExpiresAt = &exp
	return t
}

// Touch is a heartbeat, and a question: where does the job stand? A machine that is not the job's own is refused. A job of wei-agent that runs, or that waits,
// gets a whole new lease; a job of an AI agent that waits has its waiting time started again, and one that runs keeps the end of its hold time. A job that
// a person cancelled is answered `cancelled` once, and one that is not known (it expired) `unknown`.
func (q *Queue) Touch(machine, id string) (api.JobTicket, *Refusal) {
	if err := api.CheckJobID(id); err != nil {
		return api.JobTicket{}, refuse(http.StatusBadRequest, "/id", "%s", err)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	if q.expire(now) {
		defer q.changed()
	}
	if j := q.find(id); j != nil {
		if j.Machine != machine {
			return api.JobTicket{}, refuse(http.StatusForbidden, "/id", "the job belongs to another machine")
		}
		switch {
		case j.Source == api.JobSourceMCP && !j.Running:
			j.Expires = now.Add(api.JobMCPQueueSeconds * time.Second)
		case j.Source != api.JobSourceMCP:
			j.Expires = now.Add(q.lease())
		}
		return q.ticket(j, now), nil
	}
	for i, e := range q.ended {
		if e.ID == id && e.Machine == machine {
			q.ended = slices.Delete(q.ended, i, i+1)
			q.changed()
			return api.JobTicket{ID: id, State: api.JobCancelled, HeartbeatSeconds: int(q.beat / time.Second), Reason: e.Reason}, nil
		}
	}
	return api.JobTicket{ID: id, State: api.JobUnknown, HeartbeatSeconds: int(q.beat / time.Second),
		Reason: "the queue does not know this job: it expired (no heartbeat for " + q.lease().String() + "), was released, or the plugin was reset"}, &Refusal{Status: http.StatusNotFound, Field: "/id", Msg: "no such job"}
}

// Release ends the job of a machine and frees its slot. A machine can release only its own: another's is refused. A job that is not there (it expired, or
// was released) is answered as not released, and is no error.
func (q *Queue) Release(machine, id string) (api.JobReleased, *Refusal) {
	if err := api.CheckJobID(id); err != nil {
		return api.JobReleased{}, refuse(http.StatusBadRequest, "/id", "%s", err)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	q.expire(now)
	j := q.find(id)
	if j == nil {
		q.ended = slices.DeleteFunc(q.ended, func(e ended) bool { return e.ID == id && e.Machine == machine })
		q.changed()
		return api.JobReleased{ID: id}, nil
	}
	if j.Machine != machine {
		return api.JobReleased{}, refuse(http.StatusForbidden, "/id", "the job belongs to another machine: a machine releases only its own")
	}
	q.remove(j)
	q.logf("%s: %s released its job", id, machine)
	q.schedule(now)
	q.changed()
	return api.JobReleased{ID: id, Released: true}, nil
}

func (q *Queue) remove(j *job) {
	i := slices.Index(q.jobs, j)
	q.jobs = slices.Delete(q.jobs, i, i+1)
}

// Cancel is a person's: the job is taken out of the queue, or, if it runs, its lease ends and its holder is told at its next heartbeat to stop its command.
func (q *Queue) Cancel(id string) (api.JobReleased, *Refusal) {
	if err := api.CheckJobID(id); err != nil {
		return api.JobReleased{}, refuse(http.StatusBadRequest, "/id", "%s", err)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	q.expire(now)
	j := q.find(id)
	if j == nil {
		return api.JobReleased{}, refuse(http.StatusNotFound, "/id", "no such job: it ended, or the id is not one of this environment's")
	}
	q.remove(j)
	q.ended = append(q.ended, ended{ID: j.ID, Machine: j.Machine, Reason: "a person cancelled this job", Until: now.Add(2 * time.Minute)})
	if len(q.ended) > 256 {
		q.ended = q.ended[len(q.ended)-256:]
	}
	q.logf("%s: a person cancelled %s's job", id, j.Machine)
	q.schedule(now)
	q.changed()
	return api.JobReleased{ID: id, Released: true}, nil
}

// Move is a person's: a queued job goes first of its kind, or just before another queued job of the same kind. A running job can't be moved.
func (q *Queue) Move(r api.JobMoveRequest) *Refusal {
	if err := api.CheckJobID(r.ID); err != nil {
		return refuse(http.StatusBadRequest, "/id", "%s", err)
	}
	if r.First == (r.Before != "") {
		return refuse(http.StatusBadRequest, "/first", "say where to move the job: first, or before another job (exactly one of first and before)")
	}
	if r.Before != "" {
		if err := api.CheckJobID(r.Before); err != nil {
			return refuse(http.StatusBadRequest, "/before", "%s", err)
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	q.expire(now)
	j := q.find(r.ID)
	if j == nil {
		return refuse(http.StatusNotFound, "/id", "no such job")
	}
	if j.Running {
		return refuse(http.StatusConflict, "/id", "the job is running: only a queued job can be moved (cancel it to stop it)")
	}
	var target *job
	if r.Before != "" {
		if target = q.find(r.Before); target == nil {
			return refuse(http.StatusNotFound, "/before", "no such job")
		}
		if target == j {
			return refuse(http.StatusBadRequest, "/before", "is the job itself")
		}
		if target.Running {
			return refuse(http.StatusConflict, "/before", "the job is running: move before a queued job")
		}
		if target.Kind != j.Kind {
			return refuse(http.StatusConflict, "/before", "the job waits for another kind of slot (%s, not %s): they are different queues", target.Kind, j.Kind)
		}
	}
	q.remove(j)
	if target != nil {
		q.jobs = slices.Insert(q.jobs, slices.Index(q.jobs, target), j)
	} else {
		// first of the queued jobs: just after the running ones
		n := 0
		for n < len(q.jobs) && q.jobs[n].Running {
			n++
		}
		q.jobs = slices.Insert(q.jobs, n, j)
	}
	j.Moved = true
	q.logf("%s: a person moved %s's job", j.ID, j.Machine)
	q.schedule(now)
	q.changed()
	return nil
}

// List is the state of the queue. viewer is the machine that asks ("" for a person).
func (q *Queue) List(viewer string) api.JobsStatus {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.now()
	if q.expire(now) {
		defer q.changed()
	}
	st := api.JobsStatus{HeartbeatSeconds: int(q.beat / time.Second), Jobs: []api.Job{}}
	for _, kind := range []string{api.JobKindHeavy, api.JobKindLight} {
		n, _ := q.running(kind)
		st.Slots = append(st.Slots, api.JobSlots{Kind: kind, Total: q.cfg.slots(kind), Used: n})
	}
	st.Memory = api.JobMemory{BudgetMiB: q.cfg.BudgetMiB, UsedMiB: q.memoryUsed(), HostMiB: q.cfg.HostMiB, Source: q.cfg.BudgetSource}
	if st.Memory.Source == "" {
		st.Memory.Source = api.JobBudgetNone
	}
	view := func(j *job, pos int) api.Job {
		v := api.Job{ID: j.ID, Machine: j.Machine, Name: j.Name, Slot: j.Kind, State: api.JobQueued, Source: j.Source, Position: pos, MemoryMiB: j.MemMiB, CPUs: j.CPUs,
			Moved: j.Moved, QueuedAt: j.Queued, Mine: viewer != "" && viewer == j.Machine}
		exp := j.Expires
		v.ExpiresAt = &exp
		end := now
		if j.Running {
			v.State = api.JobRunning
			st := j.Started
			v.StartedAt = &st
			end = st
		}
		if w := end.Sub(j.Queued); w > 0 {
			v.WaitedSecs = int(w / time.Second)
		}
		return v
	}
	for _, j := range q.jobs {
		if j.Running {
			st.Jobs = append(st.Jobs, view(j, 0))
		}
	}
	for _, kind := range []string{api.JobKindHeavy, api.JobKindLight} {
		for i, j := range q.order(kind) {
			st.Jobs = append(st.Jobs, view(j, i+1))
		}
	}
	return st
}

// One is a single job as List shows it, for a machine that asks about its own.
func (q *Queue) One(machine, id string) (api.Job, *Refusal) {
	if err := api.CheckJobID(id); err != nil {
		return api.Job{}, refuse(http.StatusBadRequest, "/id", "%s", err)
	}
	for _, j := range q.List(machine).Jobs {
		if j.ID == id {
			return j, nil
		}
	}
	return api.Job{}, refuse(http.StatusNotFound, "/id", "no such job")
}
