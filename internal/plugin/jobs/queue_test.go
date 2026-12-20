package jobs

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time             { return c.t }
func (c *clock) add(d time.Duration)        { c.t = c.t.Add(d) }
func newClock() *clock                      { return &clock{t: time.Unix(1_800_000_000, 0).UTC()} }
func testQueue(c *clock, cfg Config) *Queue { return NewQueue(cfg, c.now, 15*time.Second, 3) }

func acq(t *testing.T, q *Queue, machine string, r api.JobAcquireRequest) api.JobTicket {
	t.Helper()
	tk, ref := q.Acquire(machine, api.JobSourceAgent, r)
	if ref != nil {
		t.Fatalf("acquire for %s: %v", machine, ref)
	}
	return tk
}

func heavy(name string) api.JobAcquireRequest { return api.JobAcquireRequest{Name: name} }

func TestTheFirstJobRunsAndTheSecondWaitsForTheSlot(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 4})
	a := acq(t, q, "web", heavy("build"))
	b := acq(t, q, "db", heavy("tests"))
	if a.State != api.JobRunning || a.Position != 0 {
		t.Fatalf("the first: %+v", a)
	}
	if b.State != api.JobQueued || b.Position != 1 {
		t.Fatalf("the second: %+v", b)
	}
	if rel, ref := q.Release("web", a.ID); ref != nil || !rel.Released {
		t.Fatalf("%v %v", rel, ref)
	}
	if tk, _ := q.Touch("db", b.ID); tk.State != api.JobRunning {
		t.Fatalf("the second did not get the slot: %+v", tk)
	}
}

func TestKindsHaveTheirOwnSlots(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 2})
	acq(t, q, "web", heavy("a"))
	l1 := acq(t, q, "web", api.JobAcquireRequest{Slot: api.JobKindLight})
	l2 := acq(t, q, "db", api.JobAcquireRequest{Slot: api.JobKindLight})
	l3 := acq(t, q, "db", api.JobAcquireRequest{Slot: api.JobKindLight})
	if l1.State != api.JobRunning || l2.State != api.JobRunning || l3.State != api.JobQueued || l3.Position != 1 {
		t.Fatalf("%+v %+v %+v", l1, l2, l3)
	}
	st := q.List("")
	if st.Slots[0].Used != 1 || st.Slots[1].Used != 2 || st.Slots[1].Total != 2 {
		t.Fatalf("%+v", st.Slots)
	}
}

// A machine with a long list does not keep the others waiting: the machine that was served least recently goes next.
func TestMachinesTakeTurns(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	first := acq(t, q, "web", heavy("w1"))
	w2 := acq(t, q, "web", heavy("w2"))
	w3 := acq(t, q, "web", heavy("w3"))
	d1 := acq(t, q, "db", heavy("d1"))
	e1 := acq(t, q, "cache", heavy("c1"))
	// web holds the slot and was served last: db and cache (never served) go before web's w2, in the order they came.
	order := func() string {
		var ids []string
		for _, j := range q.List("").Jobs {
			if j.State == api.JobQueued {
				ids = append(ids, j.Name)
			}
		}
		return strings.Join(ids, " ")
	}
	if got := order(); got != "d1 c1 w2 w3" {
		t.Fatalf("the queue is %q", got)
	}
	var ran []string
	cur := first
	machine := "web"
	for i := 0; i < 4; i++ {
		_, _ = q.Release(machine, cur.ID)
		var next *api.Job
		for _, j := range q.List("").Jobs {
			if j.State == api.JobRunning {
				jj := j
				next = &jj
			}
		}
		if next == nil {
			t.Fatal("nothing runs")
		}
		ran = append(ran, next.Name)
		cur, machine = api.JobTicket{ID: next.ID}, next.Machine
	}
	if got := strings.Join(ran, " "); got != "d1 c1 w2 w3" {
		t.Fatalf("the jobs ran as %q", got)
	}
	_, _, _, _ = w2, w3, d1, e1
}

func TestAMachineHeldFirstIsServedInTheOrderItsJobsCame(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	acq(t, q, "web", heavy("hold"))
	acq(t, q, "db", heavy("d1"))
	acq(t, q, "db", heavy("d2"))
	acq(t, q, "db", heavy("d3"))
	var names []string
	for _, j := range q.List("").Jobs {
		if j.State == api.JobQueued {
			names = append(names, j.Name)
		}
	}
	if strings.Join(names, " ") != "d1 d2 d3" {
		t.Fatalf("%v", names)
	}
}

func TestAHeartbeatKeepsTheLeaseAndMissingThreeEndsIt(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	a := acq(t, q, "web", heavy("a"))
	b := acq(t, q, "db", heavy("b"))
	for i := 0; i < 6; i++ { // 6 x 20 s: longer than the lease, but beaten
		c.add(20 * time.Second)
		if tk, ref := q.Touch("web", a.ID); ref != nil || tk.State != api.JobRunning {
			t.Fatalf("round %d: %+v %v", i, tk, ref)
		}
		if tk, _ := q.Touch("db", b.ID); tk.State != api.JobQueued {
			t.Fatalf("db's job moved: %+v", tk)
		}
	}
	// web stops beating (a stopped machine, a killed process): after three missed beats the slot is free.
	c.add(44 * time.Second)
	if tk, _ := q.Touch("db", b.ID); tk.State != api.JobQueued {
		t.Fatalf("the lease ended early: %+v", tk)
	}
	c.add(2 * time.Second)
	// db is beating too (touch above), so it survived and now runs
	if tk, _ := q.Touch("db", b.ID); tk.State != api.JobRunning {
		t.Fatalf("the slot was not freed after the lease ran out: %+v", tk)
	}
	if tk, ref := q.Touch("web", a.ID); ref == nil || tk.State != api.JobUnknown || ref.Status != http.StatusNotFound {
		t.Fatalf("the expired job is still known: %+v %v", tk, ref)
	}
}

func TestAQueuedJobNobodyAsksAboutExpires(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	acq(t, q, "web", heavy("a"))
	b := acq(t, q, "db", heavy("b"))
	c.add(46 * time.Second)
	q.Tick()
	for _, j := range q.List("").Jobs {
		if j.ID == b.ID {
			t.Fatalf("the abandoned job is still queued")
		}
	}
}

func TestAMachineCannotReleaseOrBeatAnothersJob(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	a := acq(t, q, "web", heavy("a"))
	if _, ref := q.Release("db", a.ID); ref == nil || ref.Status != http.StatusForbidden {
		t.Fatalf("db released web's job: %v", ref)
	}
	if _, ref := q.Touch("db", a.ID); ref == nil || ref.Status != http.StatusForbidden {
		t.Fatalf("db beat web's job: %v", ref)
	}
	if st := q.List(""); st.Slots[0].Used != 1 {
		t.Fatalf("the slot was freed: %+v", st.Slots)
	}
	// Releasing what is not there is no error; it says it did nothing.
	if rel, ref := q.Release("web", "deadbeef"); ref != nil || rel.Released {
		t.Fatalf("%+v %v", rel, ref)
	}
	if rel, ref := q.Release("web", a.ID); ref != nil || !rel.Released {
		t.Fatalf("%+v %v", rel, ref)
	}
}

func TestACancelledJobIsToldOnceAndItsSlotGoesToTheNext(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	a := acq(t, q, "web", heavy("a"))
	b := acq(t, q, "db", heavy("b"))
	if _, ref := q.Cancel(a.ID); ref != nil {
		t.Fatal(ref)
	}
	if tk, _ := q.Touch("db", b.ID); tk.State != api.JobRunning {
		t.Fatalf("the slot was not handed on: %+v", tk)
	}
	tk, ref := q.Touch("web", a.ID)
	if ref != nil || tk.State != api.JobCancelled || tk.Reason == "" {
		t.Fatalf("the holder is not told: %+v %v", tk, ref)
	}
	if tk, _ := q.Touch("web", a.ID); tk.State != api.JobUnknown {
		t.Fatalf("told twice: %+v", tk)
	}
	if _, ref := q.Cancel("0000abcd"); ref == nil || ref.Status != http.StatusNotFound {
		t.Fatalf("%v", ref)
	}
	if _, ref := q.Cancel("zz"); ref == nil || ref.Field != "/id" {
		t.Fatalf("%v", ref)
	}
}

func TestAPersonMovesAQueuedJobFirstOrBeforeAnother(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	acq(t, q, "web", heavy("run"))
	b := acq(t, q, "db", heavy("b"))
	cc := acq(t, q, "cache", heavy("c"))
	d := acq(t, q, "db", heavy("d"))
	names := func() string {
		var out []string
		for _, j := range q.List("").Jobs {
			if j.State == api.JobQueued && j.Slot == api.JobKindHeavy {
				out = append(out, j.Name)
			}
		}
		return strings.Join(out, " ")
	}
	if got := names(); got != "b c d" {
		t.Fatal(got)
	}
	if ref := q.Move(api.JobMoveRequest{ID: d.ID, First: true}); ref != nil {
		t.Fatal(ref)
	}
	// d goes first as a person said; the others go by turns of the machines (db has had its turn with d, so cache's c goes before b).
	if got := names(); got != "d c b" {
		t.Fatalf("after move first: %s", got)
	}
	if ref := q.Move(api.JobMoveRequest{ID: cc.ID, Before: b.ID}); ref != nil {
		t.Fatal(ref)
	}
	if got := names(); got != "d c b" {
		t.Fatalf("after move before: %s", got)
	}
	if !q.List("").Jobs[1].Moved {
		t.Fatal("the moved job is not marked")
	}
	for _, bad := range []struct {
		r     api.JobMoveRequest
		field string
	}{
		{api.JobMoveRequest{ID: d.ID}, "/first"},
		{api.JobMoveRequest{ID: d.ID, First: true, Before: b.ID}, "/first"},
		{api.JobMoveRequest{ID: d.ID, Before: d.ID}, "/before"},
		{api.JobMoveRequest{ID: d.ID, Before: "nothex!!"}, "/before"},
		{api.JobMoveRequest{ID: "00000000", First: true}, "/id"},
	} {
		if ref := q.Move(bad.r); ref == nil || ref.Field != bad.field {
			t.Errorf("%+v: %v", bad.r, ref)
		}
	}
	// A running job can't be moved, and a job of another kind is another queue.
	run := q.List("").Jobs[0]
	if ref := q.Move(api.JobMoveRequest{ID: run.ID, First: true}); ref == nil || ref.Status != http.StatusConflict {
		t.Fatalf("%v", ref)
	}
	l := acq(t, q, "db", api.JobAcquireRequest{Slot: api.JobKindLight})
	l2 := acq(t, q, "cache", api.JobAcquireRequest{Slot: api.JobKindHeavy + ""})
	_ = l
	if ref := q.Move(api.JobMoveRequest{ID: l2.ID, Before: b.ID}); ref != nil {
		t.Fatal(ref)
	}
}

func TestTheMemoryBudgetHoldsBackAJobThatWouldGoOverIt(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 4, SlotsLight: 4, BudgetMiB: 8192})
	a := acq(t, q, "web", api.JobAcquireRequest{MemoryMiB: 6144})
	b := acq(t, q, "db", api.JobAcquireRequest{MemoryMiB: 4096})
	small := acq(t, q, "cache", api.JobAcquireRequest{MemoryMiB: 512})
	if a.State != api.JobRunning || b.State != api.JobQueued {
		t.Fatalf("%+v %+v", a, b)
	}
	// The head waits for memory, and a smaller job behind it does not pass it (a large job is not starved by small ones).
	if small.State != api.JobQueued || small.Position != 2 {
		t.Fatalf("%+v", small)
	}
	// A job that names no memory counts none.
	free := acq(t, q, "cache", api.JobAcquireRequest{})
	if free.State != api.JobQueued {
		t.Fatalf("a job behind a blocked head of its kind passed it: %+v", free)
	}
	_, _ = q.Release("web", a.ID)
	st := q.List("")
	if st.Memory.UsedMiB != 4096+512 || st.Memory.BudgetMiB != 8192 {
		t.Fatalf("%+v", st.Memory)
	}
	// More than the whole budget is refused, naming the field and the setting.
	if _, ref := q.Acquire("web", api.JobSourceAgent, api.JobAcquireRequest{MemoryMiB: 9000}); ref == nil || ref.Field != "/memory_mib" || !strings.Contains(ref.Msg, "memory-budget-mib") {
		t.Fatalf("%v", ref)
	}
}

func TestAHeadWaitingForMemoryHoldsBackMemoryOfTheOtherKind(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 2, SlotsLight: 2, BudgetMiB: 8192})
	acq(t, q, "web", api.JobAcquireRequest{MemoryMiB: 6144})
	big := acq(t, q, "db", api.JobAcquireRequest{MemoryMiB: 4096})
	light := acq(t, q, "cache", api.JobAcquireRequest{Slot: api.JobKindLight, MemoryMiB: 1024})
	none := acq(t, q, "cache", api.JobAcquireRequest{Slot: api.JobKindLight})
	if big.State != api.JobQueued || light.State != api.JobQueued {
		t.Fatalf("%+v %+v", big, light)
	}
	if none.State != api.JobQueued {
		// the head of the light queue is the 1 GiB job, which waits; the job with no memory is behind it
		t.Fatalf("%+v", none)
	}
}

func TestAnAgentJobHasAHoldTimeAndTheOtherSourceMayNotSetOne(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	tk, ref := q.Acquire("web", api.JobSourceMCP, api.JobAcquireRequest{HoldSeconds: 60})
	if ref != nil || tk.State != api.JobRunning {
		t.Fatal(ref)
	}
	b, _ := q.Acquire("db", api.JobSourceMCP, api.JobAcquireRequest{})
	// Asking about it does not extend a running lease.
	c.add(50 * time.Second)
	_, _ = q.Touch("web", tk.ID)
	c.add(11 * time.Second)
	if got, _ := q.Touch("db", b.ID); got.State != api.JobRunning {
		t.Fatalf("the hold time did not end the lease: %+v", got)
	}
	if _, ref := q.Acquire("web", api.JobSourceAgent, api.JobAcquireRequest{HoldSeconds: 60}); ref == nil || ref.Field != "/hold_seconds" {
		t.Fatalf("%v", ref)
	}
	// A queued job of an AI agent waits ten minutes unasked, and is kept by being asked about.
	q2 := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	q2.Acquire("web", api.JobSourceMCP, api.JobAcquireRequest{HoldSeconds: 7200})
	w, _ := q2.Acquire("db", api.JobSourceMCP, api.JobAcquireRequest{})
	c.add(9 * time.Minute)
	if _, ref := q2.Touch("db", w.ID); ref != nil {
		t.Fatal(ref)
	}
	c.add(9 * time.Minute)
	if tk, _ := q2.Touch("db", w.ID); tk.State != api.JobQueued {
		t.Fatalf("%+v", tk)
	}
	c.add(11 * time.Minute)
	if tk, _ := q2.Touch("db", w.ID); tk.State != api.JobUnknown {
		t.Fatalf("%+v", tk)
	}
}

func TestARequestIsRefusedNamingTheField(t *testing.T) {
	q := testQueue(newClock(), Config{SlotsHeavy: 1, SlotsLight: 1})
	for _, bad := range []struct {
		r     api.JobAcquireRequest
		field string
	}{
		{api.JobAcquireRequest{Slot: "huge"}, "/slot"},
		{api.JobAcquireRequest{Name: strings.Repeat("x", 81)}, "/name"},
		{api.JobAcquireRequest{Name: "a\nb"}, "/name"},
		{api.JobAcquireRequest{MemoryMiB: -1}, "/memory_mib"},
		{api.JobAcquireRequest{CPUs: 5000}, "/cpus"},
	} {
		if _, ref := q.Acquire("web", api.JobSourceAgent, bad.r); ref == nil || ref.Field != bad.field || ref.Status != 400 {
			t.Errorf("%+v: %v", bad.r, ref)
		}
	}
	if _, ref := q.Acquire("", api.JobSourceAgent, api.JobAcquireRequest{}); ref == nil || ref.Status != 400 {
		t.Errorf("an unnamed machine: %v", ref)
	}
}

func TestANameIsCleanedAndOneMachineCannotFillTheQueue(t *testing.T) {
	q := testQueue(newClock(), Config{SlotsHeavy: 1, SlotsLight: 1})
	tk := acq(t, q, "web", api.JobAcquireRequest{Name: "  ‮evil‬ "})
	if j := q.List("").Jobs[0]; j.ID != tk.ID || strings.ContainsRune(j.Name, 0x202e) {
		t.Fatalf("%q", j.Name)
	}
	for i := 1; i < api.MaxJobsPerMachine; i++ {
		acq(t, q, "web", heavy("x"))
	}
	if _, ref := q.Acquire("web", api.JobSourceAgent, heavy("x")); ref == nil || ref.Status != http.StatusTooManyRequests {
		t.Fatalf("%v", ref)
	}
	if _, ref := q.Acquire("db", api.JobSourceAgent, heavy("x")); ref != nil {
		t.Fatalf("another machine is held back too: %v", ref)
	}
}

// A restart keeps the leases: what was held is held after it (no slot is handed out twice), the queue keeps its order, and everything gets a whole new period
// to be heard from.
func TestARestartDoesNotHandOutAHeldSlotTwice(t *testing.T) {
	c := newClock()
	var saved State
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	q.Save = func(s State) { saved = s }
	a := acq(t, q, "web", heavy("a"))
	b := acq(t, q, "db", heavy("b"))
	d := acq(t, q, "cache", heavy("d"))
	if ref := q.Move(api.JobMoveRequest{ID: d.ID, First: true}); ref != nil {
		t.Fatal(ref)
	}
	c.add(40 * time.Second) // nearly expired when the plugin went down
	q2 := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	q2.Restore(saved)
	c.add(30 * time.Second) // it was down for a while
	if tk, ref := q2.Touch("web", a.ID); ref != nil || tk.State != api.JobRunning {
		t.Fatalf("the held lease was lost: %+v %v", tk, ref)
	}
	if tk, _ := q2.Touch("db", b.ID); tk.State != api.JobQueued || tk.Position != 2 {
		t.Fatalf("db: %+v", tk)
	}
	if tk, _ := q2.Touch("cache", d.ID); tk.State != api.JobQueued || tk.Position != 1 {
		t.Fatalf("the moved job lost its place: %+v", tk)
	}
	if st := q2.List(""); st.Slots[0].Used != 1 {
		t.Fatalf("%+v", st.Slots)
	}
	// What a restart brings back is still held to its heartbeat: a holder that does not come back loses the slot.
	c.add(30 * time.Second)
	q2.Touch("cache", d.ID)
	q2.Touch("db", b.ID)
	c.add(20 * time.Second)
	if tk, _ := q2.Touch("cache", d.ID); tk.State != api.JobRunning {
		t.Fatalf("the slot of a holder that never came back was not freed: %+v", tk)
	}
}

func TestACancelledJobIsToldAfterARestart(t *testing.T) {
	c := newClock()
	var saved State
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	q.Save = func(s State) { saved = s }
	a := acq(t, q, "web", heavy("a"))
	_, _ = q.Cancel(a.ID)
	q2 := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1})
	q2.Restore(saved)
	if tk, _ := q2.Touch("web", a.ID); tk.State != api.JobCancelled {
		t.Fatalf("%+v", tk)
	}
}

func TestListShowsWhoseJobIsWhoseAndTheWait(t *testing.T) {
	c := newClock()
	q := testQueue(c, Config{SlotsHeavy: 1, SlotsLight: 1, HostMiB: 16384, BudgetMiB: 12288, BudgetSource: api.JobBudgetHost})
	acq(t, q, "web", heavy("a"))
	acq(t, q, "db", heavy("b"))
	c.add(10 * time.Second)
	st := q.List("db")
	if len(st.Jobs) != 2 || st.Jobs[0].Mine || !st.Jobs[1].Mine || st.Jobs[1].WaitedSecs != 10 || st.Jobs[1].Position != 1 {
		t.Fatalf("%+v", st.Jobs)
	}
	if st.Memory.Source != api.JobBudgetHost || st.Memory.HostMiB != 16384 {
		t.Fatalf("%+v", st.Memory)
	}
	if q.List("").Jobs[1].Mine {
		t.Fatal("a person's view marks a job as its own")
	}
}
