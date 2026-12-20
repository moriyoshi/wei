package logintake

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

var t0 = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func pri(n int) *int { return &n }

func TestAnEntryIsCheckedAgainstTheLimitsOfTheAPI(t *testing.T) {
	var d api.LogDropped
	long := strings.Repeat("é", api.LogMaxMessage) // 2 bytes each
	f := map[string]string{"lower": "x", "OK": strings.Repeat("v", 5000)}
	for i := 0; i < 30; i++ {
		f[fmt.Sprintf("F%02d", i)] = "v"
	}
	r := EntryRecord(agentapi.LogsMsg{T: agentapi.LogsEntry, TS: t0.UnixMicro(), Pri: pri(3), Unit: "a\x1b[1m.service", Ident: strings.Repeat("i", 1000), PID: 7, Msg: long, F: f, Boot: "b"}, t0, true, &d)
	if r.Kind != api.LogKindEntry || r.Severity != api.LogErr || !r.ReceivedAt.Equal(t0) || r.PID != 7 {
		t.Errorf("%+v", r)
	}
	if len(r.Message) > api.LogMaxMessage || !utf8.ValidString(r.Message) || !r.Truncated {
		t.Errorf("message %d truncated %v valid %v", len(r.Message), r.Truncated, utf8.ValidString(r.Message))
	}
	if strings.ContainsAny(r.Unit, "\x1b") || len(r.Identifier) > api.LogMaxUnit {
		t.Errorf("%q %q", r.Unit, r.Identifier)
	}
	if len(r.Fields) != api.LogMaxFields {
		t.Errorf("%d fields", len(r.Fields))
	}
	if _, bad := r.Fields["lower"]; bad {
		t.Error("a field name that is not the journal's")
	}
	for k, v := range r.Fields {
		if len(v) > api.LogMaxFieldValue {
			t.Errorf("%s: %d bytes", k, len(v))
		}
	}
	if d.Fields != 1 || d.Truncated != 1 {
		t.Errorf("%+v", d)
	}
}

func TestControlCharactersAreCountedByTheDaemonAndNotTakenFromTheLine(t *testing.T) {
	var d api.LogDropped
	r := EntryRecord(agentapi.LogsMsg{T: agentapi.LogsEntry, Msg: "a\x1b[31mb\u202ec", Ctl: 0}, t0, true, &d)
	if r.Control != 2 || d.Control != 1 || r.Message != "a\x1b[31mb\u202ec" {
		t.Errorf("%+v %+v", r, d)
	}
	r = EntryRecord(agentapi.LogsMsg{T: agentapi.LogsEntry, Msg: "clean", Ctl: 99}, t0, true, &d)
	if r.Control != 0 {
		t.Errorf("a count the guest gave was believed: %d", r.Control)
	}
}

func TestATimeFarFromTheHostsIsMarkedWhenItCannotBeACatchUp(t *testing.T) {
	var d api.LogDropped
	future := EntryRecord(agentapi.LogsMsg{T: agentapi.LogsEntry, TS: t0.Add(time.Hour).UnixMicro()}, t0, false, &d)
	if !future.TimeSkewed || !future.Time.Equal(t0.Add(time.Hour)) {
		t.Errorf("a time in the future: %+v", future)
	}
	old := t0.Add(-time.Hour).UnixMicro()
	if EntryRecord(agentapi.LogsMsg{T: agentapi.LogsEntry, TS: old}, t0, false, &d).TimeSkewed {
		t.Error("an old entry while catching up is not a wrong clock")
	}
	if !EntryRecord(agentapi.LogsMsg{T: agentapi.LogsEntry, TS: old}, t0, true, &d).TimeSkewed {
		t.Error("an old time at the end of the journal is")
	}
	bad := EntryRecord(agentapi.LogsMsg{T: agentapi.LogsEntry, TS: -5}, t0, true, &d)
	if bad.TimeSkewed || !bad.Time.Equal(t0) {
		t.Errorf("a time that is none: %+v", bad)
	}
}

func TestAnOversizeEntryKeepsTheShortLimit(t *testing.T) {
	var d api.LogDropped
	r := EntryRecord(agentapi.LogsMsg{T: agentapi.LogsEntry, Over: true, Msg: strings.Repeat("x", api.LogMaxMessage)}, t0, true, &d)
	if len(r.Message) != api.LogMaxOversize || !r.Truncated || d.Oversize != 1 {
		t.Errorf("%d %v %+v", len(r.Message), r.Truncated, d)
	}
}

func TestAGapOrARestoreIsARecordOfItsOwn(t *testing.T) {
	r := GapRecord(agentapi.LogsMsg{T: agentapi.LogsGap, Kind: "restored", Reason: "the machine was restored\x1b[0m", From: t0.UnixMicro(), To: t0.Add(time.Hour).UnixMicro(), Entries: 5}, t0)
	if r.Kind != api.LogKindRestored || r.Gap == nil || r.Gap.Entries != 5 || r.Gap.From == nil || strings.Contains(r.Gap.Reason, "\x1b") {
		t.Errorf("%+v %+v", r, r.Gap)
	}
	if GapRecord(agentapi.LogsMsg{T: agentapi.LogsGap, Kind: "gap", Entries: -9}, t0).Gap.Entries != 0 {
		t.Error("a negative count")
	}
}

func TestTheBucketAllowsABurstAndThenTheRate(t *testing.T) {
	b := NewBucket(10, 20, t0)
	n := 0
	for b.Take(1, t0) {
		n++
	}
	if n != 20 {
		t.Errorf("burst %d", n)
	}
	if !b.Take(1, t0.Add(time.Second)) {
		t.Error("no refill")
	}
	later := t0.Add(time.Second)
	m := 0
	for b.Take(1, later) {
		m++
	}
	if m != 9 {
		t.Errorf("a second's worth is %d", m)
	}
}
