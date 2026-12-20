package manifest_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
)

const settingsYAML = `
settings:
  - {name: workers, title: Workers, description: How many, type: int, default: 4, min: 1, max: 16}
  - {name: banner, type: string, default: hello, max_length: 20}
  - {name: verbose, type: bool, default: false}
  - {name: mode, type: enum, default: fast, values: [fast, safe]}
`

func parseOK(t *testing.T, text string) *manifest.Parsed {
	t.Helper()
	p, err := parse(t, text)
	if err != nil {
		var me *manifest.ManifestError
		errors.As(err, &me)
		t.Fatalf("%v (%+v)", err, me)
	}
	return p
}

func TestTypedSettingsAreReadAndTheirValuesChecked(t *testing.T) {
	p := parseOK(t, goodManifest()+settingsYAML)
	m := p.Manifest
	if len(m.SettingDefs) != 4 || strings.Join(m.Settings, ",") != "workers,banner,verbose,mode" {
		t.Fatalf("%+v", m.SettingDefs)
	}
	if m.SettingDefs[0].Default != "4" || m.SettingDefs[2].Default != "false" {
		t.Errorf("a number and a bool default are their text: %+v", m.SettingDefs)
	}
	for what, c := range map[string]struct {
		cfg     map[string]string
		pointer string
	}{
		"an undeclared name": {map[string]string{"nope": "1"}, "/config/nope"},
		"over the bound":     {map[string]string{"workers": "17"}, "/config/workers"},
		"under the bound":    {map[string]string{"workers": "0"}, "/config/workers"},
		"not a number":       {map[string]string{"workers": "four"}, "/config/workers"},
		"too long":           {map[string]string{"banner": strings.Repeat("x", 21)}, "/config/banner"},
		"not a bool":         {map[string]string{"verbose": "1"}, "/config/verbose"},
		"not a choice":       {map[string]string{"mode": "slow"}, "/config/mode"},
	} {
		fe := m.CheckConfig(c.cfg)
		if fe == nil || fe.Pointer != c.pointer {
			t.Errorf("%s: %+v", what, fe)
		}
	}
	if fe := m.CheckConfig(map[string]string{"workers": "16", "banner": "", "verbose": "true", "mode": "safe"}); fe != nil {
		t.Errorf("a good set is refused: %+v", fe)
	}
	eff := m.EffectiveSettings(map[string]string{"workers": "8"})
	if eff["workers"] != "8" || eff["mode"] != "fast" || eff["banner"] != "hello" || len(eff) != 4 {
		t.Errorf("%v", eff)
	}
	kept, dropped := m.KeepSettings(map[string]string{"workers": "99", "gone": "x", "mode": "safe"})
	if len(kept) != 1 || kept["mode"] != "safe" || strings.Join(dropped, ",") != "gone,workers" {
		t.Errorf("%v %v", kept, dropped)
	}
	argv := strings.Join(manifest.SandboxArgv(m, map[string]string{"workers": "8"}), " ")
	for _, want := range []string{"--setting banner=hello", "--setting mode=fast", "--setting verbose=false", "--setting workers=8 -- /opt/pg/bin/pg"} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv %q has no %q", argv, want)
		}
	}
	if manifest.SettingEnv("max-conns") != "WEI_SETTING_MAX_CONNS" {
		t.Error(manifest.SettingEnv("max-conns"))
	}
}

// A setting that is not well declared is refused naming its field; it is never ignored.
func TestASettingThatIsBadlyDeclaredIsRefusedNamingTheField(t *testing.T) {
	for what, c := range map[string]struct{ yaml, pointer string }{
		"no bounds":        {"settings: [{name: w, type: int, default: 1}]", "/settings/0"},
		"inverted bounds":  {"settings: [{name: w, type: int, default: 1, min: 5, max: 2}]", "/settings/0/min"},
		"default outside":  {"settings: [{name: w, type: int, default: 20, min: 1, max: 5}]", "/settings/0/default"},
		"string no length": {"settings: [{name: w, type: string, default: a}]", "/settings/0/max_length"},
		"one choice":       {"settings: [{name: w, type: enum, default: a, values: [a]}]", "/settings/0/values"},
		"a type":           {"settings: [{name: w, type: float, default: a}]", "/settings/0/type"},
		"a name":           {"settings: [{name: W_1, type: bool, default: true}]", "/settings/0/name"},
		"twice":            {"settings: [{name: w, type: bool, default: true}, {name: w, type: bool, default: true}]", "/settings/1/name"},
		"a stray bound":    {"settings: [{name: w, type: bool, default: true, min: 1}]", "/settings/0/min"},
		"unknown field":    {"settings: [{name: w, type: bool, default: true, pattern: x}]", "/settings/0/pattern"},
		"control text":     {"settings: [{name: w, type: bool, default: true, title: \"a\\u202eb\"}]", "/settings/0/title"},
		"too many":         {"settings: [" + strings.Repeat("{name: a, type: bool, default: true},", 17) + "]", ""},
	} {
		_, err := parse(t, goodManifest()+c.yaml+"\n")
		var me *manifest.ManifestError
		if err == nil || !errors.As(err, &me) {
			t.Errorf("%s: not refused (%v)", what, err)
			continue
		}
		if c.pointer != "" && !strings.HasPrefix(me.Pointer, c.pointer) {
			t.Errorf("%s: names %s, want %s (%v)", what, me.Pointer, c.pointer, me.Reason)
		}
	}
}

func meta(version, publisher, image string) manifest.Meta {
	return manifest.Meta{Version: version, Publisher: publisher, ImageSHA: image}
}

func lines(d manifest.Diffed) string {
	var b strings.Builder
	for _, l := range d.Lines {
		w := " "
		if l.Widens {
			w = "!"
		}
		b.WriteString(w + " " + l.Field + " " + l.Change + " | " + l.Summary + "\n")
	}
	return b.String()
}

func TestADiffShowsWhatWidensFirstAndSaysWhenNothingDoes(t *testing.T) {
	base := parseOK(t, goodManifest()).Manifest
	// Nothing it may do changes: one line says so, and nothing widens.
	same := manifest.Compare(base, base, meta("1.2.0", "Acme Ltd", "aa"), meta("1.2.1", "Acme Ltd", "bb"))
	if same.Widens || len(same.Blocked) != 0 || !strings.Contains(lines(same), "No change in what it may do") {
		t.Fatalf("%s", lines(same))
	}
	// More: a permission, a limit, a volume, a machine endpoint, another publisher, a lower version.
	wide := parseOK(t, strings.NewReplacer(
		"callbacks: [machines.list]", "callbacks: []",
		"permissions: [volume:data, callback:machines.list, serves-machines:status]", "permissions: [volume:data, serves-machines:status, serves-machines:extra]",
		"resources: {memory_mib: 256", "resources: {memory_mib: 512",
		"quota_bytes: 536870912", "quota_bytes: 1073741824",
		"  - {name: health,", "  - {name: extra, kind: http, callers: [machine], methods: [GET], path: /v1/extra, listener: {kind: socket}}\n  - {name: health,",
		"callers: [machine, person], methods: [GET], path: /v1/status, listener: {kind: socket}", "callers: [machine, person], methods: [GET], path: /v1/status, listener: {kind: socket}, concurrent: 16",
	).Replace(goodManifest())).Manifest
	d := manifest.Compare(base, wide, meta("1.2.0", "Acme Ltd", "aa"), meta("1.1.0", "Other Ltd", "bb"))
	if !d.Widens {
		t.Fatalf("%s", lines(d))
	}
	out := lines(d)
	for _, want := range []string{"/permissions/serves-machines:extra added", "/permissions/callback:machines.list removed", "/limits/memory_mib changed", "/volumes/data/quota_bytes changed",
		"/endpoints/status changed", "/endpoints/extra added", "/publisher/name changed", "/version changed"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	// The widening lines come first.
	seenPlain := false
	for _, l := range d.Lines {
		if !l.Widens {
			seenPlain = true
		} else if seenPlain {
			t.Errorf("a widening line after a plain one:\n%s", out)
		}
	}
	codes := map[string]string{}
	for _, b := range d.Blocked {
		codes[b.Code] = b.Pointer + " " + b.Override
	}
	if codes[api.CodeVersionLower] != "/version allow_downgrade" || codes[api.CodePublisherChanged] != "/publisher/name allow_publisher_change" {
		t.Errorf("%v", codes)
	}
	// Narrowing is not widening, and an elevated permission that is new says so.
	narrow := manifest.Compare(wide, base, meta("1.1.0", "Acme Ltd", "bb"), meta("1.2.0", "Acme Ltd", "bb"))
	if !narrow.Widens {
		// base asks for machines.list, which wide did not: that is more.
		t.Fatalf("%s", lines(narrow))
	}
	if !narrow.Elevated {
		t.Errorf("a new elevated permission is not said to be elevated:\n%s", lines(narrow))
	}
	less := manifest.Compare(base, parseOK(t, strings.NewReplacer("callbacks: [machines.list]", "callbacks: []",
		"permissions: [volume:data, callback:machines.list, serves-machines:status]", "permissions: [volume:data, serves-machines:status]").Replace(goodManifest())).Manifest,
		meta("1.2.0", "Acme Ltd", "aa"), meta("1.3.0", "Acme Ltd", "aa"))
	if less.Widens || less.Elevated || len(less.Blocked) != 0 {
		t.Errorf("a plugin that asks for less is more:\n%s", lines(less))
	}
}

func TestVersionsAreOrderedBySemver(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"1.2.0", "1.10.0", -1}, {"1.0.0", "1.0.0", 0}, {"2.0.0", "1.9.9", 1}, {"1.0.0-rc.1", "1.0.0", -1}, {"1.0.0-rc.2", "1.0.0-rc.10", -1}, {"1.0.0-alpha", "1.0.0-alpha.1", -1},
		{"1.0.0+a", "1.0.0+b", 0}, {"1.0.0-1", "1.0.0-a", -1}} {
		if got := manifest.CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("%s vs %s: %d, want %d", c.a, c.b, got, c.want)
		}
		if got := manifest.CompareVersions(c.b, c.a); got != -c.want {
			t.Errorf("%s vs %s: %d, want %d", c.b, c.a, got, -c.want)
		}
	}
}

// Where a package is signed, who the publisher is, is the key: a signed update from the same key is a one-line diff, whatever name it claims; another
// key, or none, is refused unless said to be meant; where nothing is signed the claimed name is checked as it was.
func TestUpdateContinuityIsByKeyWhereASignatureExists(t *testing.T) {
	m := parseOK(t, goodManifest()).Manifest
	signed := func(version, publisher, fp, name string) manifest.Meta {
		x := meta(version, publisher, "i1")
		x.Signer, x.SignerName = fp, name
		return x
	}
	const k1, k2 = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	blocks := func(d manifest.Diffed) string {
		var out []string
		for _, b := range d.Blocked {
			out = append(out, b.Code+" "+b.Pointer+" "+b.Override)
		}
		return strings.Join(out, ";")
	}
	for _, c := range []struct {
		name         string
		cur, next    manifest.Meta
		lines        int    // how many lines the diff has (the one that says nothing more is allowed is one of them when nothing widens)
		wantField    string // a line that must be there ("" none)
		wantBlocked  string
		wantWidening bool
	}{
		{"the same key: the version, and the line that says nothing it may do changed", signed("1.0.0", "Acme", k1, "acme"), signed("1.1.0", "Acme", k1, "acme"), 2, "/version", "", false},
		{"the same key and another claimed name is a note, not a block", signed("1.0.0", "Acme", k1, "acme"), signed("1.1.0", "Acme Ltd", k1, "acme"), 3, "/publisher/name", "", false},
		{"another key", signed("1.0.0", "Acme", k1, "acme"), signed("1.1.0", "Acme", k2, ""), 2, "/plugin.sig", "publisher_changed /plugin.sig allow_publisher_change", true},
		{"another key that is listed is still a change of key", signed("1.0.0", "Acme", k1, "acme"), signed("1.1.0", "Acme", k2, "acme-2"), 2, "/plugin.sig", "publisher_changed /plugin.sig allow_publisher_change", true},
		{"the signature dropped", signed("1.0.0", "Acme", k1, "acme"), signed("1.1.0", "Acme", "", ""), 2, "/plugin.sig", "publisher_changed /plugin.sig allow_publisher_change", true},
		{"signed where the one that is on was not", signed("1.0.0", "Acme", "", ""), signed("1.1.0", "Acme", k1, ""), 3, "/plugin.sig", "", false},
		{"signed where the one that is on was not, another claim", signed("1.0.0", "Acme", "", ""), signed("1.1.0", "Other", k1, ""), 3, "/publisher/name", "publisher_changed /publisher/name allow_publisher_change", true},
		{"nothing signed, the claim is checked", signed("1.0.0", "Acme", "", ""), signed("1.1.0", "Other", "", ""), 2, "/publisher/name", "publisher_changed /publisher/name allow_publisher_change", true},
		{"nothing signed, the same claim", signed("1.0.0", "Acme", "", ""), signed("1.1.0", "Acme", "", ""), 2, "/version", "", false},
	} {
		d := manifest.Compare(m, m, c.cur, c.next)
		if len(d.Lines) != c.lines || d.Widens != c.wantWidening || blocks(d) != c.wantBlocked || !strings.Contains(lines(d), c.wantField+" ") {
			t.Errorf("%s: %d lines, widens %v, blocked %q\n%s", c.name, len(d.Lines), d.Widens, blocks(d), lines(d))
		}
	}
	// The sentence names the key, and what the person called it when the trust list has it.
	d := manifest.Compare(m, m, signed("1.0.0", "Acme", k1, "acme"), signed("1.1.0", "Acme", k2, ""))
	text := lines(d)
	if !strings.Contains(text, k1) || !strings.Contains(text, k2) || !strings.Contains(text, `"acme"`) || !strings.Contains(text, "not on your trust list") {
		t.Errorf("the keys are not named:\n%s", text)
	}
}
