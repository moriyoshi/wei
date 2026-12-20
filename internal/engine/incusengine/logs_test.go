package incusengine

import (
	"context"
	"errors"
	"fmt"
	iapi "github.com/lxc/incus/v7/shared/api"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/journal/journaltest"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
)

func init() {
	logReconcileEvery = 20 * time.Millisecond
	logBackoffMin = 10 * time.Millisecond
	logBackoffMax = 50 * time.Millisecond
}

func withLogStore(s logstore.Store) rigOpt { return func(o *Options) { o.LogStore = s } }

func logsRig(t *testing.T, specs ...api.MachineSpec) (*rig, *memstore.Memory) {
	t.Helper()
	st := memstore.New(logstore.Options{})
	r := newRig(t, withLogStore(st))
	t.Cleanup(func() { _ = st.Close() })
	r.put("shop", specs...)
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	return r, st
}

func logsOn(t *testing.T, r *rig, name string, from bool) api.LogStatus {
	t.Helper()
	on := true
	st, err := r.eng.SetMachineLogs(context.Background(), "shop", name, api.LogSettings{Enabled: &on, FromStart: from})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func texts(t *testing.T, r *rig, name string, f func(logstore.Query) logstore.Query) []api.LogRecord {
	t.Helper()
	q := logstore.Query{Limit: 1000}
	if f != nil {
		q = f(q)
	}
	pg, err := r.eng.QueryLogs(context.Background(), "shop", name, q)
	if err != nil {
		t.Fatal(err)
	}
	return pg.Records
}

func entries(recs []api.LogRecord) []string {
	var out []string
	for _, r := range recs {
		if r.Kind == api.LogKindEntry {
			out = append(out, r.Message)
		}
	}
	return out
}

func waitLogs(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func asc(q logstore.Query) logstore.Query { q.Desc = false; return q }

func jr(r *rig, name string) *journaltest.Journal {
	return r.world.Journal(r.machine("shop", name).Instance)
}

func TestLogsAreOffUntilAPersonOrTheProjectTurnsThemOn(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	st, err := r.eng.MachineLogStatus(context.Background(), "shop", "a")
	if err != nil || st.Enabled || st.State != api.LogsOff || st.Source != api.LogSourceDefault {
		t.Fatalf("%+v %v", st, err)
	}
	jr(r, "a").Add("a secret")
	time.Sleep(100 * time.Millisecond)
	if n := len(texts(t, r, "a", nil)); n != 0 {
		t.Errorf("%d records of a machine whose logs are off", n)
	}
	if n := r.world.LogStreams(r.machine("shop", "a").Instance); n != 0 {
		t.Errorf("%d streams open for a machine whose logs are off", n)
	}
}

func TestTurningLogsOnFollowsFromTheEndAndTurningThemOffKeepsWhatWasKept(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	j := jr(r, "a")
	j.Add("before")
	st := logsOn(t, r, "a", false)
	if !st.Enabled || st.Source != api.LogSourcePerson {
		t.Fatalf("%+v", st)
	}
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	j.Add("one")
	j.Add("two")
	waitLogs(t, "the entries", func() bool { return len(entries(texts(t, r, "a", asc))) == 2 })
	recs := texts(t, r, "a", asc)
	if recs[0].Kind != api.LogKindStarted || !strings.Contains(recs[0].Message, "from its end") {
		t.Errorf("%+v", recs[0])
	}
	if got := entries(recs); strings.Join(got, ",") != "one,two" {
		t.Errorf("%v", got)
	}
	off := false
	st, err := r.eng.SetMachineLogs(context.Background(), "shop", "a", api.LogSettings{Enabled: &off})
	if err != nil || st.State != api.LogsOff || st.Records == 0 {
		t.Fatalf("%+v %v", st, err)
	}
	waitLogs(t, "the stream to end", func() bool { return r.world.LogStreams(r.machine("shop", "a").Instance) == 0 })
	j.Add("while off")
	time.Sleep(100 * time.Millisecond)
	if got := entries(texts(t, r, "a", asc)); len(got) != 2 {
		t.Errorf("kept while off: %v", got)
	}
	// And on again: what was written while it was off is not read (the position
	// is the stored one, so it is: nothing is lost either).
	logsOn(t, r, "a", false)
	waitLogs(t, "the entry written while off", func() bool { return len(entries(texts(t, r, "a", asc))) == 3 })
}

func TestFromStartReadsWhatTheJournalHolds(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	j := jr(r, "a")
	j.Add("old 1")
	j.Add("old 2")
	logsOn(t, r, "a", true)
	waitLogs(t, "the old entries", func() bool { return len(entries(texts(t, r, "a", asc))) == 2 })
	if recs := texts(t, r, "a", asc); recs[0].Kind != api.LogKindStarted || !strings.Contains(recs[0].Message, "from its start") {
		t.Errorf("%+v", recs[0])
	}
}

func TestADaemonRestartNeitherLosesNorDoublesAnEntry(t *testing.T) {
	st := memstore.New(logstore.Options{})
	r := newRig(t, withLogStore(st))
	r.put("shop", machineSpec("a"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	j := jr(r, "a")
	logsOn(t, r, "a", false)
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	for i := 0; i < 20; i++ {
		j.Add(fmt.Sprint("n", i))
	}
	waitLogs(t, "20", func() bool { return len(entries(texts(t, r, "a", asc))) == 20 })
	r.stop()
	for i := 20; i < 40; i++ {
		j.Add(fmt.Sprint("n", i)) // written while the daemon is away
	}
	r.start(withLogStore(st))
	waitLogs(t, "40", func() bool { return len(entries(texts(t, r, "a", asc))) >= 40 })
	time.Sleep(100 * time.Millisecond)
	got := entries(texts(t, r, "a", asc))
	if len(got) != 40 {
		t.Fatalf("%d entries", len(got))
	}
	for i, m := range got {
		if m != fmt.Sprint("n", i) {
			t.Fatalf("entry %d is %q", i, m)
		}
	}
	for _, rec := range texts(t, r, "a", asc) {
		if rec.Kind == api.LogKindGap || rec.Kind == api.LogKindRestored {
			t.Errorf("a gap that is not one: %+v", rec)
		}
	}
}

func TestARebootGivesANewBootAndNoGap(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	j := jr(r, "a")
	logsOn(t, r, "a", false)
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	j.Add("before reboot")
	waitLogs(t, "the first", func() bool { return len(entries(texts(t, r, "a", asc))) == 1 })
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	waitLogs(t, "waiting", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsWaiting && strings.Contains(s.Reason, "not running")
	})
	j.Add("written as it stops") // by the guest, with nobody following
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	j2 := jr(r, "a")
	j2.Add("after reboot")
	waitLogs(t, "all three", func() bool { return len(entries(texts(t, r, "a", asc))) == 3 })
	recs := texts(t, r, "a", asc)
	var boots = map[string]bool{}
	for _, rec := range recs {
		if rec.Kind == api.LogKindEntry {
			boots[rec.Boot] = true
		}
		if rec.Kind == api.LogKindGap {
			t.Errorf("a gap: %+v", rec)
		}
	}
	if len(boots) != 2 {
		t.Errorf("boots %v", boots)
	}
}

func TestAVacuumedJournalIsAGapRecordNotSilence(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	j := jr(r, "a")
	logsOn(t, r, "a", false)
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	j.Add("first")
	waitLogs(t, "first", func() bool { return len(entries(texts(t, r, "a", asc))) == 1 })
	r.world.DropLogs(r.machine("shop", "a").Instance)
	for i := 0; i < 10; i++ {
		j.Add(fmt.Sprint("lost ", i))
	}
	j.Vacuum(j.Seq() - 3) // all but the last three go
	waitLogs(t, "the gap", func() bool {
		for _, rec := range texts(t, r, "a", asc) {
			if rec.Kind == api.LogKindGap {
				return true
			}
		}
		return false
	})
	var gap api.LogRecord
	for _, rec := range texts(t, r, "a", asc) {
		if rec.Kind == api.LogKindGap {
			gap = rec
		}
	}
	if gap.Gap == nil || gap.Gap.Entries != 7 {
		t.Errorf("%+v", gap.Gap)
	}
	st, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
	if st.Gaps != 1 {
		t.Errorf("%+v", st)
	}
}

func TestARestoredMachineIsARestoredRecordAndTheNewBootIsRead(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	j := jr(r, "a")
	logsOn(t, r, "a", false)
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	for i := 0; i < 30; i++ {
		j.Add(fmt.Sprint("before ", i))
	}
	waitLogs(t, "30", func() bool { return len(entries(texts(t, r, "a", asc))) == 30 })
	// What Incus does on a restore: the same instance, another generation id; the machine is stopped, and
	// starts again with a journal that is behind what the daemon kept.
	inst := r.machine("shop", "a").Instance
	ctx := context.Background()
	if err := r.inc.CreateSnapshot(ctx, inst, iapi.InstanceSnapshotsPost{Name: "s"}); err != nil {
		t.Fatal(err)
	}
	if err := r.inc.RestoreSnapshot(ctx, inst, "s", false); err != nil {
		t.Fatal(err)
	}
	// The journal is changed while the machine is down and not followed, as a restore does.
	waitLogs(t, "the machine is not followed while it is down", func() bool {
		s, _ := r.eng.MachineLogStatus(ctx, "shop", "a")
		return s.State != api.LogsFollowing
	})
	j.Restore(10, "cccc3333cccc3333cccc3333cccc3333")
	r.world.DropLogs(inst)
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	waitLogs(t, "following again", func() bool {
		s, _ := r.eng.MachineLogStatus(ctx, "shop", "a")
		return s.State == api.LogsFollowing
	})
	j.Add("after restore")
	waitLogs(t, "the entry after the restore", func() bool {
		for _, m := range entries(texts(t, r, "a", asc)) {
			if m == "after restore" {
				return true
			}
		}
		return false
	})
	restored := 0
	for _, rec := range texts(t, r, "a", asc) {
		if rec.Kind == api.LogKindRestored {
			restored++
		}
	}
	if restored != 1 {
		t.Errorf("%d restored records", restored)
	}
	// Said once: the checkpoint has the new generation, so a later session (a restart of the daemon, say) doesn't say it again.
	j.Add("and later")
	waitLogs(t, "and later", func() bool {
		for _, m := range entries(texts(t, r, "a", asc)) {
			if m == "and later" {
				return true
			}
		}
		return false
	})
	n := 0
	for _, rec := range texts(t, r, "a", asc) {
		if rec.Kind == api.LogKindRestored {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d restored records after more entries", n)
	}
}

func TestHostileTextIsKeptAsFactsAndCounted(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	j := jr(r, "a")
	logsOn(t, r, "a", false)
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	j.Add("\x1b[2J\x1b]0;title\x07 \u202eevil", journaltest.Field{"SYSLOG_IDENTIFIER", "ssh\x1b[1m"}, journaltest.Field{"_SYSTEMD_UNIT", "a\x07b.service"})
	j.Add(strings.Repeat("x", api.LogMaxMessage+500))
	waitLogs(t, "both", func() bool { return len(entries(texts(t, r, "a", asc))) == 2 })
	recs := texts(t, r, "a", asc)
	h := recs[1]
	if h.Control == 0 || !strings.Contains(h.Message, "\x1b[2J") {
		t.Errorf("the facts: %+v", h)
	}
	if strings.ContainsAny(h.Identifier+h.Unit, "\x1b\x07") {
		t.Errorf("a label with control characters: %q %q", h.Identifier, h.Unit)
	}
	big := recs[2]
	if !big.Truncated || len(big.Message) > api.LogMaxMessage {
		t.Errorf("%d truncated %v", len(big.Message), big.Truncated)
	}
	st, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
	if st.Dropped == nil || st.Dropped.Control != 1 || st.Dropped.Truncated != 1 {
		t.Errorf("%+v", st.Dropped)
	}
}

func TestANoisyMachineIsLimitedAndSaysSoWhileAQuietOneIsNotHeldUp(t *testing.T) {
	r, _ := logsRig(t, machineSpec("noisy"), machineSpec("quiet"))
	jn, jq := jr(r, "noisy"), jr(r, "quiet")
	logsOn(t, r, "noisy", false)
	logsOn(t, r, "quiet", false)
	for _, n := range []string{"noisy", "quiet"} {
		n := n
		waitLogs(t, n+" following", func() bool {
			s, _ := r.eng.MachineLogStatus(context.Background(), "shop", n)
			return s.State == api.LogsFollowing
		})
	}
	for i := 0; i < 20000; i++ {
		jn.Add(fmt.Sprint("noise ", i))
	}
	jq.Add("a quiet word")
	waitLogs(t, "the quiet word", func() bool { return len(entries(texts(t, r, "quiet", asc))) == 1 })
	waitLogs(t, "the noisy machine to be dealt with", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "noisy")
		return s.Dropped != nil && s.Dropped.Rate > 0
	})
	s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "noisy")
	var dropRecs int
	var all []api.LogRecord
	for page := ""; ; {
		pg, err := r.eng.QueryLogs(context.Background(), "shop", "noisy", logstore.Query{Limit: 1000, Page: page})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, pg.Records...)
		if pg.Next == "" {
			break
		}
		page = pg.Next
	}
	for _, rec := range all {
		if rec.Kind == api.LogKindDropped && rec.Dropped != nil && rec.Dropped.Rate > 0 {
			dropRecs++
		}
	}
	if dropRecs == 0 {
		t.Error("no record says that records were dropped")
	}
	if s.Records > 20000 {
		t.Errorf("%+v", s)
	}
}

func TestDestroyingAMachineDeletesItsRecordsAndItsChoice(t *testing.T) {
	r, st := logsRig(t, machineSpec("a"))
	j := jr(r, "a")
	logsOn(t, r, "a", false)
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	j.Add("x")
	waitLogs(t, "x", func() bool { return len(entries(texts(t, r, "a", asc))) == 1 })
	r.ok(r.eng.Destroy(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	u, _ := st.MachineUsage(context.Background(), logstore.Key{Env: "shop", Machine: "a"})
	if u.Records != 0 {
		t.Errorf("%d records of a destroyed machine", u.Records)
	}
	if _, ok, _ := st.Checkpoint(context.Background(), logstore.Key{Env: "shop", Machine: "a"}); ok {
		t.Error("a checkpoint of a destroyed machine")
	}
	s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
	if s.Enabled {
		t.Errorf("a new machine of that name has logs on: %+v", s)
	}
}

func TestTheProjectsValueAndAPersonsChoice(t *testing.T) {
	yes, no := true, false
	r, _ := logsRig(t, machineSpec("a", func(m *api.MachineSpec) { m.Logs = &yes }), machineSpec("b"))
	ctx := context.Background()
	// The spec says on: source project.
	st, _ := r.eng.MachineLogStatus(ctx, "shop", "a")
	if !st.Enabled || st.Source != api.LogSourceProject {
		t.Fatalf("%+v", st)
	}
	// A person turns it off; the spec is not rewritten.
	st, err := r.eng.SetMachineLogs(ctx, "shop", "a", api.LogSettings{Enabled: &no})
	if err != nil || st.Enabled || st.Source != api.LogSourcePerson {
		t.Fatalf("%+v %v", st, err)
	}
	got, _ := r.eng.GetEnvironment(ctx, "shop")
	_ = got
	// A Vagrantfile that says nothing leaves a person's choice: b is on by a person, and a new
	// spec for b that says nothing leaves it.
	r.eng.SetMachineLogs(ctx, "shop", "b", api.LogSettings{Enabled: &yes})
	r.put("shop", machineSpec("a", func(m *api.MachineSpec) { m.Logs = &yes }), machineSpec("b"))
	if st, _ := r.eng.MachineLogStatus(ctx, "shop", "b"); !st.Enabled || st.Source != api.LogSourcePerson {
		t.Errorf("a spec that says nothing changed a person's choice: %+v", st)
	}
	if st, _ := r.eng.MachineLogStatus(ctx, "shop", "a"); st.Enabled {
		t.Errorf("a put of the spec changed a person's choice: %+v", st)
	}
	// `up` of an environment whose spec says it: the project's value is in force again.
	r.ok(r.eng.Up(ctx, "shop", upReq()))
	if st, _ := r.eng.MachineLogStatus(ctx, "shop", "a"); !st.Enabled || st.Source != api.LogSourceProject {
		t.Errorf("up did not apply the spec's value: %+v", st)
	}
	if st, _ := r.eng.MachineLogStatus(ctx, "shop", "b"); !st.Enabled || st.Source != api.LogSourcePerson {
		t.Errorf("up changed a person's choice for a machine whose spec says nothing: %+v", st)
	}
	// null forgets the person's choice.
	st, _ = r.eng.SetMachineLogs(ctx, "shop", "b", api.LogSettings{Enabled: nil})
	if st.Enabled || st.Source != api.LogSourceDefault {
		t.Errorf("%+v", st)
	}
	// A reason to refuse is named.
	_, err = r.eng.SetMachineLogs(ctx, "shop", "b", api.LogSettings{Enabled: &no, FromStart: true})
	var ee *engine.Error
	if err == nil || !errors.As(err, &ee) || len(ee.Fields) == 0 || ee.Fields[0].Pointer != "/from_start" {
		t.Errorf("%v", err)
	}
}

func TestADaemonWithoutAStoreSays501(t *testing.T) {
	r := newRig(t)
	r.put("shop", machineSpec("a"))
	_, err := r.eng.MachineLogStatus(context.Background(), "shop", "a")
	var ee *engine.Error
	if err == nil || !errors.As(err, &ee) || ee.Kind != engine.KindUnsupported {
		t.Errorf("%v", err)
	}
}

func TestFollowingGivesWhatCameAfterAnIDAndThenWhatComes(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	j := jr(r, "a")
	logsOn(t, r, "a", false)
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	for i := 0; i < 5; i++ {
		j.Add(fmt.Sprint("m", i))
	}
	waitLogs(t, "5", func() bool { return len(entries(texts(t, r, "a", asc))) == 5 })
	recs := texts(t, r, "a", asc)
	after := recs[2].ID // the third record (the started record is first)
	f, err := r.eng.FollowLogs(context.Background(), "shop", "a", logstore.Filter{After: after})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ev := <-f.Events()
	if ev.Name != api.LogEventStatus || ev.Status == nil {
		t.Fatalf("%+v", ev)
	}
	var got []string
	for len(got) < 3 {
		ev := <-f.Events()
		if ev.Name == api.LogEventRecord && ev.Record.Kind == api.LogKindEntry {
			got = append(got, ev.Record.Message)
		}
	}
	if strings.Join(got, ",") != "m1,m2,m3" && strings.Join(got, ",") != "m2,m3,m4" {
		t.Errorf("replay %v after %s of %d", got, after, len(recs))
	}
	j.Add("live")
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-f.Events():
			if ev.Name == api.LogEventRecord && ev.Record.Message == "live" {
				return
			}
		case <-deadline:
			t.Fatal("the live record did not come")
		}
	}
}

func TestADeleteOfTheRecordsKeepsFollowingWithoutRepeating(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	j := jr(r, "a")
	logsOn(t, r, "a", false)
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	j.Add("one")
	waitLogs(t, "one", func() bool { return len(entries(texts(t, r, "a", asc))) == 1 })
	d, err := r.eng.DeleteMachineLogs(context.Background(), "shop", "a")
	if err != nil || d.Records == 0 {
		t.Fatalf("%+v %v", d, err)
	}
	j.Add("two")
	waitLogs(t, "two", func() bool { return len(entries(texts(t, r, "a", asc))) == 1 })
	if got := entries(texts(t, r, "a", asc)); got[0] != "two" {
		t.Errorf("%v", got)
	}
}

// flakyStore is a store whose program can be stopped: everything answers ErrUnavailable while it is.
type flakyStore struct {
	logstore.Store
	down atomic.Bool
}

func (f *flakyStore) err() error {
	if f.down.Load() {
		return logstore.ErrUnavailable
	}
	return nil
}

// Reason makes it a logstore.Describer, as the client of the store program is.
func (f *flakyStore) Reason() string {
	if f.down.Load() {
		return "dial unix /run/x/logd.sock: connect: no such file or directory"
	}
	return ""
}
func (f *flakyStore) Append(ctx context.Context, k logstore.Key, r []api.LogRecord, cp *logstore.Checkpoint) ([]api.LogRecord, int, error) {
	if err := f.err(); err != nil {
		return nil, 0, err
	}
	return f.Store.Append(ctx, k, r, cp)
}
func (f *flakyStore) Query(ctx context.Context, k logstore.Key, q logstore.Query) (logstore.Page, error) {
	if err := f.err(); err != nil {
		return logstore.Page{}, err
	}
	return f.Store.Query(ctx, k, q)
}
func (f *flakyStore) DeleteMachine(ctx context.Context, k logstore.Key) (logstore.Deleted, error) {
	if err := f.err(); err != nil {
		return logstore.Deleted{}, err
	}
	return f.Store.DeleteMachine(ctx, k)
}
func (f *flakyStore) MachineUsage(ctx context.Context, k logstore.Key) (logstore.MachineUsage, error) {
	if err := f.err(); err != nil {
		return logstore.MachineUsage{}, err
	}
	return f.Store.MachineUsage(ctx, k)
}
func (f *flakyStore) Usage(ctx context.Context) (api.LogStoreUsage, error) {
	if err := f.err(); err != nil {
		return api.LogStoreUsage{}, err
	}
	return f.Store.Usage(ctx)
}

// A store that is not running is not "this daemon keeps no logs": reads and deletes answer 503 with their own code,
// the status says failing and why, the setting still works, and when the store is back nothing the machine wrote
// meanwhile is missing or doubled (the daemon acknowledged nothing it had not stored).
func TestAStoreThatIsNotRunningIsToldApartAndNothingIsLostWhenItReturns(t *testing.T) {
	fs := &flakyStore{Store: memstore.New(logstore.Options{})}
	r := newRig(t, withLogStore(fs))
	t.Cleanup(func() { _ = fs.Store.Close() })
	r.put("shop", machineSpec("a"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	j := jr(r, "a")
	logsOn(t, r, "a", false)
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	j.Add("one")
	waitLogs(t, "one", func() bool { return len(entries(texts(t, r, "a", asc))) == 1 })

	fs.down.Store(true)
	j.Add("two")
	j.Add("three")
	waitLogs(t, "failing", func() bool {
		s, err := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return err == nil && s.State == api.LogsFailing && strings.Contains(s.Reason, "not running") && strings.Contains(s.Reason, "not installed")
	})
	var ee *engine.Error
	_, err := r.eng.QueryLogs(context.Background(), "shop", "a", logstore.Query{Limit: 10})
	if !errors.As(err, &ee) || ee.Kind != engine.KindUnavailable || ee.Code != api.CodeLogStoreUnavailable {
		t.Errorf("a query: %v", err)
	}
	if _, err := r.eng.DeleteMachineLogs(context.Background(), "shop", "a"); !errors.As(err, &ee) || ee.Code != api.CodeLogStoreUnavailable {
		t.Errorf("a delete: %v", err)
	}
	if _, err := r.eng.FollowLogs(context.Background(), "shop", "a", logstore.Filter{}); !errors.As(err, &ee) || ee.Code != api.CodeLogStoreUnavailable {
		t.Errorf("a follow: %v", err)
	}
	es, err := r.eng.EnvironmentLogStatus(context.Background(), "shop", nil)
	if err != nil || len(es.Machines) == 0 {
		t.Errorf("the status of the environment must answer: %+v %v", es, err)
	}
	off := false
	if st, err := r.eng.SetMachineLogs(context.Background(), "shop", "a", api.LogSettings{Enabled: &off}); err != nil || st.Enabled {
		t.Errorf("the setting must work: %+v %v", st, err)
	}
	logsOn(t, r, "a", false)

	fs.down.Store(false)
	waitLogs(t, "all three", func() bool { return len(entries(texts(t, r, "a", asc))) >= 3 })
	time.Sleep(100 * time.Millisecond)
	got := entries(texts(t, r, "a", asc))
	if strings.Join(got, ",") != "one,two,three" {
		t.Errorf("%v", got)
	}
}

// The checkpoint carries Incus's own id of the instance, so that a machine made anew under the same name is told from
// the one before it (the store removes the old records); the same machine keeps it through a stop and a start.
func TestTheCheckpointCarriesTheIdOfTheInstance(t *testing.T) {
	r, st := logsRig(t, machineSpec("a"))
	j := jr(r, "a")
	logsOn(t, r, "a", false)
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	j.Add("one")
	k := logstore.Key{Env: "shop", Machine: "a"}
	var first string
	waitLogs(t, "a checkpoint", func() bool {
		cp, ok, _ := st.Checkpoint(context.Background(), k)
		first = cp.Guest
		return ok && cp.Guest != ""
	})
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	j.Add("two")
	waitLogs(t, "two", func() bool { return len(entries(texts(t, r, "a", asc))) == 2 })
	if cp, _, _ := st.Checkpoint(context.Background(), k); cp.Guest != first {
		t.Errorf("a stop and a start changed the id: %q then %q", first, cp.Guest)
	}
}

// A position that belongs to another machine that had this name is not followed (it would make a gap of what it can't find):
// the machine is read from its own end, and the next checkpoint is of this one.
func TestAPositionOfAnotherMachineWithTheSameNameIsNotFollowed(t *testing.T) {
	r, st := logsRig(t, machineSpec("a"))
	j := jr(r, "a")
	k := logstore.Key{Env: "shop", Machine: "a"}
	if _, _, err := st.Append(context.Background(), k, nil, &logstore.Checkpoint{Cursor: "s=gone;i=1", Boot: "bbbb2222bbbb2222bbbb2222bbbb2222", Time: time.Now(), Guest: "an-older-machine"}); err != nil {
		t.Fatal(err)
	}
	logsOn(t, r, "a", false)
	waitLogs(t, "following", func() bool {
		s, _ := r.eng.MachineLogStatus(context.Background(), "shop", "a")
		return s.State == api.LogsFollowing
	})
	j.Add("one")
	waitLogs(t, "one", func() bool { return len(entries(texts(t, r, "a", asc))) >= 1 })
	for _, rec := range texts(t, r, "a", asc) {
		if rec.Kind == api.LogKindGap || rec.Kind == api.LogKindRestored {
			t.Errorf("a position of another machine was followed: %+v", rec)
		}
	}
	waitLogs(t, "a checkpoint of this machine", func() bool {
		cp, _, _ := st.Checkpoint(context.Background(), k)
		return cp.Guest != "" && cp.Guest != "an-older-machine"
	})
}
