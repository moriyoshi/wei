package catalog

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/moriyoshi/wei/api"
)

// withParameters is the service entry with its parameters replaced by the text given (a YAML list, indented as the entry's).
func withParameters(t *testing.T, list string) (*Entry, []Problem) {
	t.Helper()
	i := strings.Index(serviceEntry, "parameters:\n")
	// The entry's files use {{database}} and {{user}}, so those two stay (after the ones given).
	return Parse([]byte(serviceEntry[:i]+"parameters:\n"+list+"  - { name: database, default: app, pattern: \"^[a-z]+$\" }\n  - { name: user, default: app, pattern: \"^[a-z]+$\" }\n"), "demo")
}

// Every refusal of a declaration names its pointer, and the reasons of the later phases say "not supported yet" (box-parameters.md).
func TestParameterDeclarationsAreRefusedNamingThePointer(t *testing.T) {
	ok := `pattern: "^[a-z]{1,8}$"`
	cases := []struct {
		name, list      string
		pointer, reason string
	}{
		{"a bad name", `  - { name: Bad, default: a, ` + ok + ` }`, "/parameters/0/name", "not a parameter name"},
		{"a name that is too long", `  - { name: ` + strings.Repeat("a", 33) + `, default: a, ` + ok + ` }`, "/parameters/0/name", "not a parameter name"},
		{"password", `  - { name: password, default: a, ` + ok + ` }`, "/parameters/0/name", "every service"},
		{"a word of the recipe", `  - { name: host, default: a, ` + ok + ` }`, "/parameters/0/name", "something else"},
		{"a name of the daemon", `  - { name: wei_x, default: a, ` + ok + ` }`, "/parameters/0/name", "wei_"},
		{"a name that looks secret", `  - { name: api_token, default: a, ` + ok + ` }`, "/parameters/0/name", "not supported yet"},
		{"a name twice", "  - { name: a, default: a, " + ok + " }\n  - { name: a, default: a, " + ok + " }", "/parameters/1/name", "twice"},
		{"a title with a line break", "  - { name: a, default: a, " + ok + ", title: \"a\\nb\" }", "/parameters/0/title", "control character"},
		{"a long title", "  - { name: a, default: a, " + ok + ", title: " + strings.Repeat("x", 61) + " }", "/parameters/0/title", "at most 60"},
		{"a description with a control character", "  - { name: a, default: a, " + ok + ", description: \"a\\u001bb\" }", "/parameters/0/description", "control character"},
		{"a long description", "  - { name: a, default: a, " + ok + ", description: " + strings.Repeat("x", 301) + " }", "/parameters/0/description", "at most 300"},
		{"a build parameter", `  - { name: a, default: a, ` + ok + `, when: build }`, "/parameters/0/when", "not supported yet"},
		{"an unknown when", `  - { name: a, default: a, ` + ok + `, when: later }`, "/parameters/0/when", "not machine or build"},
		{"a secret", `  - { name: a, default: a, ` + ok + `, secret: true }`, "/parameters/0/secret", "not supported yet"},
		{"apply configure with no configure hook", `  - { name: a, default: a, ` + ok + `, apply: configure }`, "/parameters/0/apply", "configure hook, and this box has none"},
		{"an unknown apply", `  - { name: a, default: a, ` + ok + `, apply: now }`, "/parameters/0/apply", "not refuse"},
		{"no pattern", `  - { name: a, default: a }`, "/parameters/0/pattern", "required"},
		{"an unanchored pattern", `  - { name: a, default: a, pattern: "[a-z]" }`, "/parameters/0/pattern", "starts with ^"},
		{"a pattern that is not RE2", `  - { name: a, default: a, pattern: "^(a)\\1$" }`, "/parameters/0/pattern", "RE2"},
		{"a repeat count over 1000", `  - { name: a, default: a, pattern: "^a{1001}$" }`, "/parameters/0/pattern", "RE2"},
		{"a long pattern", `  - { name: a, default: a, pattern: "^` + strings.Repeat("a", 200) + `$" }`, "/parameters/0/pattern", "at most 200"},
		{"a default that fails its pattern", `  - { name: a, default: UPPER, ` + ok + ` }`, "/parameters/0/default", "does not match"},
		{"no default", `  - { name: a, ` + ok + ` }`, "/parameters/0/default", "required"},
		{"required with a default", `  - { name: a, required: true, default: a, ` + ok + ` }`, "/parameters/0/required", "no default"},
		{"max_length too big", `  - { name: a, default: a, ` + ok + `, max_length: 5465 }`, "/parameters/0/max_length", "from 1 to 5464"},
		{"max_length negative", `  - { name: a, default: a, ` + ok + `, max_length: -1 }`, "/parameters/0/max_length", "from 1 to 5464"},
		{"a default longer than max_length", `  - { name: a, default: abcdef, ` + ok + `, max_length: 3 }`, "/parameters/0/default", "longer than 3"},
		{"a default with a line break", "  - { name: a, default: \"a\\nb\", pattern: \"^[a-z\\\\n]+$\" }", "/parameters/0/default", "more than one line"},
		{"an unknown key", `  - { name: a, default: a, ` + ok + `, reapply: x }`, "/parameters/0/reapply", "unknown field"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, ps := withParameters(t, c.list+"\n")
			if e != nil {
				t.Fatalf("taken: %+v", e.Parameters)
			}
			for _, p := range ps {
				if p.Pointer == c.pointer && strings.Contains(p.Reason, c.reason) {
					return
				}
			}
			t.Fatalf("want %s ~ %q; got %v", c.pointer, c.reason, ps)
		})
	}
}

// `apply` says what a changed answer needs, and what it needs the box to have is checked where the entry is read: `configure` runs the box's
// hook, `restart` restarts the launcher; none needs nothing. The pointer is the parameter's own place, also when an earlier one is refused.
func TestApplyNeedsWhatItRunsAndNamesThePointer(t *testing.T) {
	withHook := strings.Replace(serviceEntry, "    first_start: { script: first-start.sh }\n", "    first_start: { script: first-start.sh }\n    configure: { script: configure.sh }\n", 1)
	noLauncher := strings.Replace(serviceEntry, "  launcher:\n    unit: demo.service\n", "", 1)
	for _, c := range []struct {
		name, base, apply string
		ptr, reason       string
	}{
		{"none", serviceEntry, "none", "", ""},
		{"restart with a launcher", serviceEntry, "restart", "", ""},
		{"configure with a hook", withHook, "configure", "", ""},
		{"restart with a hook and a launcher", withHook, "restart", "", ""},
		{"configure with no hook", serviceEntry, "configure", "/parameters/0/apply", "configure hook"},
		{"restart with no launcher", noLauncher, "restart", "/parameters/0/apply", "lifecycle.launcher.unit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			i := strings.Index(c.base, "parameters:\n")
			text := c.base[:i] + "parameters:\n  - { name: a, default: a, pattern: \"^[a-z]$\", apply: " + c.apply + " }\n  - { name: database, default: app, pattern: \"^[a-z]+$\" }\n  - { name: user, default: app, pattern: \"^[a-z]+$\" }\n"
			fsys := fstest.MapFS{"demo/entry.yaml": {Data: []byte(text)}, "demo/first-start.sh": {Data: []byte(serviceHook)}, "demo/configure.sh": {Data: []byte(serviceHook)}}
			es, ps := Load(fsys, "test")
			if c.ptr == "" {
				if len(es) != 1 || len(ps) != 0 {
					t.Fatalf("%v", ps)
				}
				if got := es[0].Param("a").Apply; got != c.apply {
					t.Errorf("apply %q", got)
				}
				return
			}
			if len(es) != 0 || len(ps) == 0 || ps[0].Pointer != c.ptr || !strings.Contains(ps[0].Reason, c.reason) {
				t.Fatalf("%v %v", es, ps)
			}
		})
	}
}

func TestTooManyParameters(t *testing.T) {
	var b strings.Builder
	for i := 0; i < api.MaxDeclaredParameters-1; i++ {
		fmt.Fprintf(&b, "  - { name: p%d, default: a, pattern: \"^a$\" }\n", i)
	}
	e, ps := withParameters(t, b.String())
	if e != nil || len(ps) == 0 || ps[0].Pointer != "/parameters" || !strings.Contains(ps[0].Reason, "at most 16") {
		t.Fatalf("%v %v", e, ps)
	}
	b.Reset()
	for i := 0; i < api.MaxDeclaredParameters-2; i++ {
		fmt.Fprintf(&b, "  - { name: p%d, default: a, pattern: \"^a$\" }\n", i)
	}
	if e, ps := withParameters(t, b.String()); e == nil {
		t.Fatalf("16 are the most and are fine: %v", ps)
	}
}

func TestParametersBelongToAService(t *testing.T) {
	_, ps := Parse([]byte(goodEntry+"parameters:\n  - { name: a, default: a, pattern: \"^a$\" }\n"), "demo")
	if len(ps) != 1 || ps[0].Pointer != "/parameters" || !strings.Contains(ps[0].Reason, "belong to a service") {
		t.Fatalf("%v", ps)
	}
}

// A declaration keeps the author's order, defaults and caps; a parameter that says nothing about the later phases gets what this version has.
func TestAParameterDeclarationIsKept(t *testing.T) {
	e, ps := withParameters(t, `  - { name: zone, title: Zone, description: Where it runs, required: true, pattern: "^[a-z]{2,8}$", max_length: 8 }
  - { name: motd, default: "", pattern: "^.{0,40}$", multiline: false }
  - { name: cert, default: x, pattern: "^[\\s\\S]{1,64}$", multiline: true, max_length: 64 }
`)
	if e == nil {
		t.Fatal(ps)
	}
	if len(e.Parameters) != 5 || e.Parameters[0].Name != "zone" || e.Parameters[1].Name != "motd" || e.Parameters[2].Name != "cert" {
		t.Fatalf("%+v", e.Parameters)
	}
	z := e.Parameters[0]
	if !z.Required || z.Default != "" || z.MaxLength != 8 || z.When != api.ParameterWhenMachine || z.Apply != api.ParameterApplyRefuse || z.Title != "Zone" {
		t.Fatalf("%+v", z)
	}
	if m := e.Parameters[1]; m.Default != "" || m.Required || m.MaxLength != api.DefaultParameterLength {
		t.Fatalf("an empty default is a default: %+v", m)
	}
	d := e.DescribeParameters()
	if len(d) != 6 || d[0].Name != "password" || d[1].Name != "zone" || !d[3].Multiline {
		t.Fatalf("%+v", d)
	}
}

func TestParameterValuesAreChecked(t *testing.T) {
	e, ps := withParameters(t, `  - { name: zone, required: true, pattern: "^[a-z]{2,8}$", max_length: 8 }
  - { name: note, default: hi, pattern: "^[^\\n]*$" }
  - { name: cert, default: x, pattern: "^[\\s\\S]{1,64}$", multiline: true, max_length: 64 }
`)
	if e == nil {
		t.Fatal(ps)
	}
	check := func(name, v, want string) {
		t.Helper()
		_, errs := e.ResolveParameters(map[string]string{name: v})
		switch {
		case want == "" && len(errs) != 0:
			t.Errorf("%s=%q: %v", name, v, errs)
		case want != "" && (len(errs) != 1 || errs[0].Key != name || !strings.Contains(errs[0].Reason, want)):
			t.Errorf("%s=%q: want %q, got %v", name, v, want, errs)
		case want != "" && v != "" && strings.Contains(errs[0].Reason, v):
			t.Errorf("%s: the refusal repeats the value: %s", name, errs[0].Reason)
		}
	}
	check("zone", "abc", "")
	check("zone", "ABC", "does not match")
	check("zone", "abcdefghi", "longer than 8")
	check("zone", "ab\nc", "more than one line")
	check("note", "line one\nline two", "more than one line")
	check("note", "a\x00b", "control character")
	check("note", "tab\there", "control character")
	check("note", "\xff\xfe", "UTF-8")
	check("note", "日本語の注釈", "")
	check("cert", "-----BEGIN-----\nabc\n-----END-----", "")
	check("cert", "a\tb", "")
	check("cert", "a\rb", "control character")
	check("cert", "a\x1bb", "control character")
	check("cert", strings.Repeat("x", 65), "longer than 64")
	// The length is in characters, not bytes.
	check("zone", strings.Repeat("あ", 3), "does not match")
	// A required parameter with no answer has no value, and the missing ones are listed.
	r, errs := e.ResolveParameters(nil)
	if len(errs) != 0 || len(r.Values) != 4 || r.Values["note"] != "hi" {
		t.Fatalf("%+v %v", r, errs)
	}
	if m := e.MissingParameters(nil); len(m) != 1 || m[0].Name != "zone" {
		t.Fatalf("%v", m)
	}
	if m := e.MissingParameters(map[string]string{"zone": ""}); len(m) != 0 {
		t.Fatalf("an empty answer is an answer: %v", m)
	}
}

// The hash holds what decides which answers a machine takes, and not the words for people.
func TestParametersAreInTheRecipeHash(t *testing.T) {
	hash := func(old, new string) string {
		e := mustParse(t, strings.Replace(serviceEntry, old, new, 1), "demo")
		p, err := e.Plan("", "", "amd64")
		if err != nil {
			t.Fatal(err)
		}
		return p.RecipeHash
	}
	base := hash("x", "x")
	if got := hash("description: The database.", "description: Another sentence."); got != base {
		t.Error("a description is in the hash")
	}
	if got := hash("{ name: user, default: app, pattern: \"^[a-z][a-z0-9_]{0,30}$\" }", "{ name: user, default: web, pattern: \"^[a-z][a-z0-9_]{0,30}$\" }"); got == base {
		t.Error("a default is not in the hash")
	}
	if got := hash("{ name: user, default: app, pattern: \"^[a-z][a-z0-9_]{0,30}$\" }", "{ name: user, default: app, pattern: \"^[a-z][a-z0-9_]{0,31}$\" }"); got == base {
		t.Error("a pattern is not in the hash")
	}
}

func TestSpecParameterErrors(t *testing.T) {
	s := Builtin()
	m := api.MachineSpec{Name: "db", Box: "wei/postgres", Parameters: map[string]string{"database": "Shop; drop", "colour": "red", "password": "short"}}
	errs := s.ParameterErrors("/machines/0", m)
	got := map[string]bool{}
	for _, e := range errs {
		got[e.Pointer] = true
		if strings.Contains(e.Reason, "short") && e.Pointer == "/machines/0/parameters/password" {
			t.Errorf("a refusal repeats the password: %s", e.Reason)
		}
	}
	for _, p := range []string{"/machines/0/parameters/database", "/machines/0/parameters/colour", "/machines/0/parameters/password"} {
		if !got[p] {
			t.Errorf("no refusal at %s: %v", p, errs)
		}
	}
	for _, box := range []api.BoxName{"images:debian/13/cloud", "wei/base"} {
		errs := s.ParameterErrors("/machines/0", api.MachineSpec{Name: "db", Box: box, Parameters: map[string]string{"database": "x"}})
		if len(errs) != 1 || errs[0].Pointer != "/machines/0/parameters" {
			t.Errorf("%s: %v", box, errs)
		}
	}
	if errs := s.ParameterErrors("/machines/0", api.MachineSpec{Name: "db", Box: "wei/postgres"}); len(errs) != 0 {
		t.Errorf("%v", errs)
	}
}

func TestSpecMissingParameterErrors(t *testing.T) {
	e, ps := withParameters(t, `  - { name: zone, required: true, pattern: "^[a-z]+$" }
  - { name: team, required: true, pattern: "^[a-z]+$" }
  - { name: size, default: s, pattern: "^[a-z]+$" }
`)
	if e == nil {
		t.Fatal(ps)
	}
	s := &Set{byName: map[string]*Entry{"demo": e}}
	errs := s.MissingParameterErrors("/machines/2", api.MachineSpec{Name: "db", Box: "wei/demo", Parameters: map[string]string{"team": "x"}})
	if len(errs) != 1 || errs[0].Pointer != "/machines/2/parameters/zone" || !strings.Contains(errs[0].Reason, "required") {
		t.Fatalf("%v", errs)
	}
	errs = s.MissingParameterErrors("/machines/0", api.MachineSpec{Name: "db", Box: "wei/demo"})
	if len(errs) != 2 || errs[0].Pointer != "/machines/0/parameters/zone" || errs[1].Pointer != "/machines/0/parameters/team" {
		t.Fatalf("every missing name is listed, in the author's order: %v", errs)
	}
	if errs := s.MissingParameterErrors("", api.MachineSpec{Name: "db", Box: "wei/demo", Parameters: map[string]string{"zone": "a", "team": "b"}}); len(errs) != 0 {
		t.Fatal(errs)
	}
	if errs := s.MissingParameterErrors("", api.MachineSpec{Name: "db", Box: "images:debian/13/cloud"}); len(errs) != 0 {
		t.Fatal(errs)
	}
}
