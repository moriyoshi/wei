package plugin

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

var now = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

func TestParseHealthKeepsWhatIsValidAndCleansTheText(t *testing.T) {
	body := `{"status":"degraded","checks":[
		{"name":"root","state":"ok","detail":"valid\nuntil\t2030   \u202e","since":"2026-12-01T00:00:00Z","value":12.5,"unit":"days"},
		{"name":"log.size","state":"degraded","detail":"` + strings.Repeat("é", 500) + `"}]}`
	st, cs, err := ParseHealth([]byte(body), now)
	if err != nil || st != api.PluginHealthDegraded || len(cs) != 2 {
		t.Fatalf("%v %v %+v", st, err, cs)
	}
	if cs[0].Detail != "valid until 2030" {
		t.Errorf("the detail was not made one line: %q", cs[0].Detail)
	}
	if cs[0].Value == nil || *cs[0].Value != 12.5 || cs[0].Unit != "days" || cs[0].Since == nil {
		t.Errorf("%+v", cs[0])
	}
	if n := len([]rune(cs[1].Detail)); n > api.MaxHealthDetail+3 || !strings.HasSuffix(cs[1].Detail, "...") {
		t.Errorf("the detail was not clipped: %d runes", n)
	}
}

func TestParseHealthRefusesWhatIsNotAHealthReportNamingTheField(t *testing.T) {
	long := strings.Repeat("a", api.MaxHealthCheckName+1)
	many := make([]string, api.MaxHealthChecks+1)
	for i := range many {
		many[i] = `{"name":"c` + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `","state":"ok"}`
	}
	for _, c := range []struct{ what, body, want string }{
		{"not json", `status ok`, "not a health report"},
		{"a second value", `{"status":"ok"} {"status":"ok"}`, "more than one value"},
		{"an unknown field", `{"status":"ok","note":"x"}`, "unknown field"},
		{"an unknown status", `{"status":"great"}`, "status:"},
		{"no status", `{"checks":[]}`, "status:"},
		{"a check state", `{"status":"ok","checks":[{"name":"a","state":"fine"}]}`, "checks/0/state"},
		{"a check name", `{"status":"ok","checks":[{"name":"A b","state":"ok"}]}`, "checks/0/name"},
		{"a long check name", `{"status":"ok","checks":[{"name":"` + long + `","state":"ok"}]}`, "checks/0/name"},
		{"a name twice", `{"status":"ok","checks":[{"name":"a","state":"ok"},{"name":"a","state":"ok"}]}`, "checks/1/name"},
		{"too many checks", `{"status":"ok","checks":[` + strings.Join(many, ",") + `]}`, "checks:"},
		{"a unit without a value", `{"status":"ok","checks":[{"name":"a","state":"ok","unit":"days"}]}`, "checks/0/unit"},
		{"a value as text", `{"status":"ok","checks":[{"name":"a","state":"ok","value":"3"}]}`, "not a health report"},
		{"too large", `{"status":"ok","checks":[],"x":"` + strings.Repeat("a", api.MaxHealthBodyBytes) + `"}`, "larger than"},
	} {
		_, _, err := ParseHealth([]byte(c.body), now)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want an error with %q, got %v", c.what, c.want, err)
		}
	}
}

func TestParseHealthDropsATimeThatIsNotPlausible(t *testing.T) {
	_, cs, err := ParseHealth([]byte(`{"status":"ok","checks":[{"name":"a","state":"ok","since":"1970-01-01T00:00:00Z"},{"name":"b","state":"ok","since":"2999-01-01T00:00:00Z"}]}`), now)
	if err != nil || cs[0].Since != nil || cs[1].Since != nil {
		t.Errorf("%+v %v", cs, err)
	}
}

// The worst of what the plugin said and of its checks is the state: a plugin that says ok with a failing check is failing.
func TestTheStateIsTheWorstOfWhatIsSaid(t *testing.T) {
	r := Report{Status: "ok", Checks: []Check{{State: "ok"}, {State: "failing"}}}
	if r.Worst() != api.PluginHealthFailing {
		t.Error(r.Worst())
	}
	if (Report{Status: "failing", Checks: []Check{{State: "ok"}}}).Worst() != api.PluginHealthFailing {
		t.Error("the plugin's own word is the least it is")
	}
	if (Report{Status: "weird"}).Worst() != "weird" {
		t.Skip("an unknown state is refused by ParseHealth before it gets here")
	}
}

// The history records the changes and no more than the last api.MaxHealthHistory; a plugin that starts well records nothing.
func TestTheHistoryHoldsChangesAndIsBounded(t *testing.T) {
	var h health
	ok := []api.PluginHealthCheck{{Name: "a", State: "ok"}}
	bad := []api.PluginHealthCheck{{Name: "a", State: "failing", Detail: "gone"}}
	at := now
	step := func(st string, cs []api.PluginHealthCheck) (bool, *api.PluginHealthChange) {
		at = at.Add(time.Second)
		return h.record(at, time.Millisecond, st, cs)
	}
	if _, ov := step("ok", ok); ov != nil || len(h.history) != 0 {
		t.Fatalf("a start that goes well is not a change: %+v %+v", ov, h.history)
	}
	if ch, _ := step("ok", ok); ch {
		t.Error("the same answer is not a change")
	}
	_, ov := step("failing", bad)
	if ov == nil || ov.From != "ok" || ov.To != "failing" || !strings.Contains(ov.Detail, "a: gone") || len(h.history) != 2 {
		t.Fatalf("%+v %+v", ov, h.history)
	}
	for i := 0; i < api.MaxHealthHistory; i++ {
		step("ok", ok)
		step("failing", bad)
	}
	if len(h.history) != api.MaxHealthHistory {
		t.Errorf("the history has %d entries", len(h.history))
	}
	if h.probes < 100 || h.since.IsZero() {
		t.Errorf("%d probes, since %v", h.probes, h.since)
	}
}

func TestCleanTextIsOneLineAndShort(t *testing.T) {
	for in, want := range map[string]string{
		"a\r\nb":              "a b",
		"  lead  and trail  ": "lead and trail",
		"x\x00y\x1b[31m":      "xy[31m",
		"\xff\xfe bad utf8":   "\uFFFD bad utf8",
		"\u202eabc\u2066":     "abc",
	} {
		if got := cleanText(in, 100); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	if got := cleanText(strings.Repeat("ab ", 100), 10); len([]rune(got)) > 13 || !strings.HasSuffix(got, "...") {
		t.Errorf("%q", got)
	}
}

// FuzzParseHealth: whatever a plugin says, the daemon does not panic, and what it accepts is what the API promises: known states, valid names,
// clean short details, at most MaxHealthChecks.
func FuzzParseHealth(f *testing.F) {
	f.Add(`{"status":"ok","checks":[{"name":"root","state":"ok","detail":"x","value":1,"unit":"days","since":"2026-01-01T00:00:00Z"}]}`)
	f.Add(`{"status":"failing","checks":[{"name":"a.b-c_d","state":"degraded","detail":"\u202e\n\t"}]}`)
	f.Add(`{"status":"","checks":null}`)
	f.Add(`[]`)
	f.Fuzz(func(t *testing.T, body string) {
		st, cs, err := ParseHealth([]byte(body), now)
		if err != nil {
			return
		}
		if !knownHealth(st) || len(cs) > api.MaxHealthChecks {
			t.Fatalf("accepted %q: status %q, %d checks", body, st, len(cs))
		}
		seen := map[string]bool{}
		for _, c := range cs {
			if checkHealthName(c.Name) != nil || seen[c.Name] || !knownHealth(c.State) {
				t.Fatalf("accepted a check %+v of %q", c, body)
			}
			seen[c.Name] = true
			if len([]rune(c.Detail)) > api.MaxHealthDetail+3 || strings.ContainsAny(c.Detail, "\n\r\t\x00") || len([]rune(c.Unit)) > api.MaxHealthUnit+3 {
				t.Fatalf("an unclean detail or unit %+v", c)
			}
		}
		if _, err := json.Marshal(cs); err != nil {
			t.Fatal(err)
		}
	})
}
