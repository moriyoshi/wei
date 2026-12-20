package vagrantcli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/vagrantfile"
)

type journalWriter interface {
	WriteJournal(env, machine string, pri int, unit, ident, msg string)
}

func TestObserveLogsOnOffShowDelete(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	p.must("up")
	envs, _ := r.cl.ListEnvironments(t.Context())
	if len(envs) != 1 {
		t.Fatalf("%v", envs)
	}
	env := string(envs[0].Name)
	w := r.d.Fake().(journalWriter)

	off := p.must("observe", "logs", "web")
	contains(t, "off", off.out+off.errOut, "Logs are off", "--on")
	contains(t, "status", p.must("observe", "status").out, "web", "off (default)", "The store holds")

	on := p.must("observe", "logs", "--on", "web")
	contains(t, "on", on.out, "following (person)", "secrets")
	w.WriteJournal(env, "web", 6, "a.service", "a", "first\nsecond line")
	w.WriteJournal(env, "web", 3, "b.service", "b", "bad \x1b[2J \u202e text \x00")
	w.WriteJournal(env, "web", 6, "a.service", "a", "third")

	got := p.must("observe", "logs", "web")
	contains(t, "logs", got.out, "a.service", "first", "    second line", "err", "third")
	for _, raw := range []string{"\x1b", "\u202e", "\x00"} {
		if strings.Contains(got.out, raw) {
			t.Errorf("the output has %q raw: %q", raw, got.out)
		}
	}
	contains(t, "marks", got.out, "␛", "<U+202E>")
	if strings.Index(got.out, "first") > strings.Index(got.out, "third") {
		t.Errorf("not oldest first: %q", got.out)
	}
	one := p.must("observe", "logs", "-n", "1", "web")
	if strings.Contains(one.out, "first") || !strings.Contains(one.out, "third") {
		t.Errorf("-n 1 gives the newest: %q", one.out)
	}
	lacks(t, "grep", p.must("observe", "logs", "-g", "THIRD", "web").out, "first")
	contains(t, "severity", p.must("observe", "logs", "-s", "err", "web").out, "bad")
	lacks(t, "severity", p.must("observe", "logs", "-s", "err", "web").out, "third")

	js := p.must("observe", "logs", "--json", "-n", "all", "web")
	for _, raw := range []string{"\x1b", "\u202e", "\x00"} {
		if strings.Contains(js.out, raw) {
			t.Errorf("the JSON has %q raw", raw)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(js.out), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
	}
	if !strings.Contains(js.out, "\\u202e") {
		t.Errorf("the bidi override is not escaped: %s", js.out)
	}

	// Mistakes are named.
	for _, args := range [][]string{{"observe"}, {"observe", "nope"}, {"observe", "logs", "--on", "--off", "web"}, {"observe", "logs", "--since", "yesterday", "web"},
		{"observe", "logs", "--severity", "loud", "web"}, {"observe", "logs", "--from-start", "web"}} {
		if res := p.do(args...); res.code == 0 {
			t.Errorf("%v succeeded", args)
		}
	}

	// Delete asks, and with no terminal says to use --force.
	res := p.do("observe", "logs", "--delete", "web")
	if res.code == 0 || !strings.Contains(res.errOut+res.out, "--force") {
		t.Errorf("%d %s %s", res.code, res.out, res.errOut)
	}
	contains(t, "delete", p.must("observe", "logs", "--delete", "--force", "web").out, "deleted")
	if res := p.must("observe", "logs", "web"); strings.Contains(res.out, "third") {
		t.Errorf("deleted records are shown: %s", res.out)
	}
	contains(t, "off again", p.must("observe", "logs", "--off", "web").out, "off")
	contains(t, "forget", p.must("observe", "logs", "--forget", "web").out, "(default)")
}

func TestParseWhen(t *testing.T) {
	t.Parallel()
	now, _ := time.Parse(time.RFC3339, "2026-12-17T12:00:00Z")
	for in, want := range map[string]string{"90s": "2026-12-17T11:58:30Z", "15m": "2026-12-17T11:45:00Z", "2h": "2026-12-17T10:00:00Z", "3d": "2026-12-14T12:00:00Z", "2026-01-02T03:04:05Z": "2026-01-02T03:04:05Z"} {
		got, err := parseWhen(in, now)
		if err != nil || got.UTC().Format("2006-01-02T15:04:05Z") != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "yesterday", "-5m", "5x", "m"} {
		if _, err := parseWhen(bad, now); err == nil {
			t.Errorf("%q", bad)
		}
	}
}

func TestEscapeJSONAndSizes(t *testing.T) {
	t.Parallel()
	if got := escapeJSON("a\u202eb\U0001F600"); got != "a\\u202eb\U0001F600" {
		t.Errorf("%q", got)
	}
	if got := escapeJSON("\U000E0041"); got != `󠁁` {
		t.Errorf("%q", got)
	}
	if thousands(1234567) != "1,234,567" || thousands(12) != "12" || thousands(-1234) != "-1,234" {
		t.Error("thousands")
	}
	if byteSize(1536) != "1.5 KiB" || byteSize(12) != "12 B" {
		t.Error("byteSize")
	}
}

// `logs` of the Vagrantfile reaches the daemon at each up, and a Vagrantfile that says nothing leaves a person's choice be.
func TestTheVagrantfilesLogsKeyIsSentAtUp(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	yes, no := true, false
	web, db := machine("web"), machine("db")
	web.Logs = &yes
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}})
	p.must("up")
	envs, _ := r.cl.ListEnvironments(t.Context())
	env := string(envs[0].Name)
	st, err := r.cl.MachineLogStatus(t.Context(), env, "web")
	if err != nil || !st.Enabled || st.Source != "project" {
		t.Fatalf("%+v %v", st, err)
	}
	if st, _ = r.cl.MachineLogStatus(t.Context(), env, "db"); st.Enabled || st.Source != "default" {
		t.Errorf("a Vagrantfile that says nothing: %+v", st)
	}
	// A person turns db on; the next up of a Vagrantfile that says nothing about it leaves that be.
	p.must("observe", "logs", "--on", "db")
	p.must("up")
	if st, _ = r.cl.MachineLogStatus(t.Context(), env, "db"); !st.Enabled || st.Source != "person" {
		t.Errorf("up undid the person's choice: %+v", st)
	}
	// One that says false does undo it, and the project's value stands.
	db.Logs = &no
	p2 := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}})
	p2.dir = p.dir
	p2.must("up")
	if st, _ = r.cl.MachineLogStatus(t.Context(), env, "db"); st.Enabled || st.Source != "project" {
		t.Errorf("the project's false did not apply: %+v", st)
	}
}
