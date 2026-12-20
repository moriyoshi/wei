package catalog

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/moriyoshi/wei/api"
)

const goodEntry = `
name: demo
title: Demo
description: A demonstration entry.
licence: MIT
upstream: https://example.org/
versions:
  - version: "2"
    default: true
  - version: "1"
type: container
base: images:debian/13/cloud
arch: [amd64, arm64]
egress:
  - deb.debian.org:80,443
  - host: github.com
    ports: [443]
build:
  - name: install
    run: |
      #!/bin/sh
      echo hi
    env:
      V: "{{version}}"
`

func mustParse(t *testing.T, text, name string) *Entry {
	t.Helper()
	e, ps := Parse([]byte(text), name)
	if e == nil {
		t.Fatalf("refused: %v", ps)
	}
	e.scripts = map[string][]byte{}
	if e.Lifecycle != nil {
		for _, h := range e.Lifecycle.Hooks {
			e.scripts[h.Script] = []byte(serviceHook)
		}
	}
	return e
}

func TestTheBuiltinCatalogLoadsAndHasBase(t *testing.T) {
	s := Builtin()
	if len(s.Problems()) > 0 {
		t.Fatalf("the built-in entries have problems: %v", s.Problems())
	}
	e, ok := s.Get("base")
	if !ok {
		t.Fatalf("no base entry; the catalog has %v", s.Names())
	}
	if e.BoxName() != "wei/base" || e.Default().Version != "13" || !e.HasType(api.MachineContainer) || !e.HasType(api.MachineVM) || !e.BuildsFor("arm64") {
		t.Fatalf("base is not what it should be: %+v", e)
	}
	if e.Base != "images:debian/13/cloud" || len(e.Egress) != 1 || e.Egress[0].Host != "deb.debian.org" {
		t.Fatalf("base: %+v %+v", e.Base, e.Egress)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		for _, typ := range []api.MachineType{api.MachineContainer, api.MachineVM} {
			p, err := e.Plan("", typ, arch)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Steps) != 1 || !strings.Contains(string(p.Steps[0].Script), "openssh-server") {
				t.Fatalf("steps: %+v", p.Steps)
			}
			if len(p.RecipeHash) != 64 {
				t.Fatalf("hash %q", p.RecipeHash)
			}
		}
	}
}

func TestAnEntryThatIsGoodLoads(t *testing.T) {
	e := mustParse(t, goodEntry, "demo")
	if e.Default().Version != "2" || e.Types[0] != api.MachineContainer || len(e.Egress) != 2 || e.Egress[0].Ports[1] != 443 {
		t.Fatalf("%+v", e)
	}
	p, err := e.Plan("1", "", "arm64")
	if err != nil {
		t.Fatal(err)
	}
	if p.Steps[0].Env["V"] != "1" || p.Steps[0].Name != "install" {
		t.Fatalf("%+v", p.Steps[0])
	}
	env := p.Env(p.Steps[0])
	if env["WEI_ARCH"] != "arm64" || env["WEI_CATALOG_VERSION"] != "1" || env["V"] != "1" {
		t.Fatalf("%v", env)
	}
}

func TestRefusalsNameTheField(t *testing.T) {
	cases := []struct {
		name, from, to  string
		pointer, reason string
	}{
		{"unknown key", "licence: MIT", "licence: MIT\nlicense: MIT", "/license", "unknown field"},
		{"unknown nested key", "    default: true", "    default: true\n    latest: true", "/versions/0/latest", "unknown field"},
		{"a misplaced key", "arch: [amd64, arm64]", "arch: [amd64, arm64]\ncredentials: {}", "/credentials", "go under `service:`"},
		{"a service with nothing", "arch: [amd64, arm64]", "arch: [amd64, arm64]\nservice:\n  connection: x", "/service/ports", "required"},
		{"a lifecycle without a service", "arch: [amd64, arm64]", "arch: [amd64, arm64]\nlifecycle:\n  ready: {tcp: 1}", "/lifecycle", "belongs to a service"},
		{"name is not the file", "name: demo", "name: other", "/name", "must agree"},
		{"bad name", "name: demo", "name: Demo", "/name", "not a name"},
		{"no title", "title: Demo\n", "", "/title", "required"},
		{"upstream is http", "https://example.org/", "http://example.org/", "/upstream", "https"},
		{"duplicate version", `  - version: "1"`, `  - version: "2"`, "/versions/1/version", "twice"},
		{"two defaults", `  - version: "1"`, "  - version: \"1\"\n    default: true", "/versions", "exactly one"},
		{"a dash in a version", `  - version: "1"`, `  - version: "1-rc"`, "/versions/1/version", "not a version"},
		{"bad type", "type: container", "type: lxc", "/type", "not container or vm"},
		{"a local base", "images:debian/13/cloud", "mybox", "/base", "not an image of an image server"},
		{"an unknown image server", "images:debian/13/cloud", "nowhere:debian", "/base", "known"},
		{"bad arch", "arch: [amd64, arm64]", "arch: [amd64, riscv64]", "/arch/1", "not amd64 or arm64"},
		{"a destination with no port", "  - host: github.com\n    ports: [443]", "  - github.com", "/egress/1", "name the ports"},
		{"a private destination", "  - deb.debian.org:80,443", "  - 10.0.0.0/8:80", "/egress/0/host", "never"},
		{"a step with neither", "    run: |\n      #!/bin/sh\n      echo hi\n", "", "/build/0", "script"},
		{"an env name of ours", `      V: "{{version}}"`, `      WEI_X: "1"`, "/build/0/env/WEI_X", "not a variable name"},
		{"an unknown template", `{{version}}`, `{{release}}`, "/build/0/env/V", "not known"},
		{"a script outside", "    run: |\n      #!/bin/sh\n      echo hi\n", "    script: ../x.sh\n", "/build/0/script", "not a path inside"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			text := strings.Replace(goodEntry, c.from, c.to, 1)
			if text == goodEntry {
				t.Fatalf("the case changes nothing: %q", c.from)
			}
			e, ps := Parse([]byte(text), "demo")
			if e != nil {
				t.Fatalf("taken")
			}
			for _, p := range ps {
				if p.Pointer == c.pointer && strings.Contains(p.Reason, c.reason) {
					if !strings.HasPrefix(p.Error(), "demo"+c.pointer) {
						t.Fatalf("the message doesn't name the field: %s", p)
					}
					return
				}
			}
			t.Fatalf("want %s ~ %q; got %v", c.pointer, c.reason, ps)
		})
	}
}

func TestADownloadIsPinnedForEveryArchitectureAndReachable(t *testing.T) {
	sum := strings.Repeat("a", 64)
	with := func(dl string) string {
		return strings.Replace(goodEntry, "build:", "downloads:\n"+dl+"\nbuild:", 1)
	}
	good := with(`  - name: tool
    url: https://github.com/x/tool/releases/download/v{{version}}/tool-{{arch}}.tgz
    sha256: { amd64: ` + sum + `, arm64: ` + sum + ` }`)
	e := mustParse(t, good, "demo")
	p, err := e.Plan("", "", "arm64")
	if err != nil {
		t.Fatal(err)
	}
	if p.Downloads[0].URL != "https://github.com/x/tool/releases/download/v2/tool-arm64.tgz" || p.Downloads[0].SHA256 != sum {
		t.Fatalf("%+v", p.Downloads)
	}
	if env := p.Env(p.Steps[0]); env["WEI_DOWNLOAD_TOOL"] != FetchDir+"/tool" {
		t.Fatalf("%v", env)
	}
	if s := p.DownloadScript(); !strings.Contains(s, "fetch 'tool' 'https://github.com/x/tool/releases/download/v2/tool-arm64.tgz' '"+sum+"'") {
		t.Fatalf("%s", s)
	}
	for name, c := range map[string]struct{ dl, pointer, reason string }{
		"no arm64 sum":  {"  - name: tool\n    url: https://github.com/x/t\n    sha256: { amd64: " + sum + " }", "/downloads/0/sha256/arm64", "required"},
		"a short sum":   {"  - name: tool\n    url: https://github.com/x/t\n    sha256: { amd64: abc, arm64: " + sum + " }", "/downloads/0/sha256/amd64", "not a SHA-256"},
		"another host":  {"  - name: tool\n    url: https://elsewhere.example/t\n    sha256: { amd64: " + sum + ", arm64: " + sum + " }", "/downloads/0/url", "not one of the egress"},
		"http":          {"  - name: tool\n    url: http://github.com/t\n    sha256: { amd64: " + sum + ", arm64: " + sum + " }", "/downloads/0/url", "https"},
		"a quote":       {"  - name: tool\n    url: \"https://github.com/t'x\"\n    sha256: { amd64: " + sum + ", arm64: " + sum + " }", "/downloads/0/url", "shell"},
		"an extra arch": {"  - name: tool\n    url: https://github.com/t\n    sha256: { amd64: " + sum + ", arm64: " + sum + ", s390x: " + sum + " }", "/downloads/0/sha256/s390x", "doesn't build"},
	} {
		t.Run(name, func(t *testing.T) {
			_, ps := Parse([]byte(with(c.dl)), "demo")
			for _, p := range ps {
				if p.Pointer == c.pointer && strings.Contains(p.Reason, c.reason) {
					return
				}
			}
			t.Fatalf("want %s ~ %q; got %v", c.pointer, c.reason, ps)
		})
	}
}

func TestTheDownloadScriptRefusesAFileThatIsNotTheOnePinned(t *testing.T) {
	for _, tool := range []string{"sh", "curl", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s here", tool)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("hello\n")) }))
	defer srv.Close()
	right := "5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03" // sha256 of "hello\n"
	dir := t.TempDir()
	run := func(sum string) (string, error) {
		p := &Plan{Downloads: []PlanDownload{{Name: "tool", URL: srv.URL + "/tool", SHA256: sum}}}
		script := strings.ReplaceAll(p.DownloadScript(), FetchDir, dir)
		out, err := exec.Command("sh", "-c", script).CombinedOutput()
		return string(out), err
	}
	if out, err := run(right); err != nil {
		t.Fatalf("the right sum: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(dir + "/tool"); err != nil || string(b) != "hello\n" {
		t.Fatalf("the file: %q %v", b, err)
	}
	out, err := run(strings.Repeat("0", 64))
	if err == nil || !strings.Contains(out, "download tool") || !strings.Contains(out, "refused") {
		t.Fatalf("a wrong sum was taken: %v\n%s", err, out)
	}
	if _, err := os.Stat(dir + "/tool"); !os.IsNotExist(err) {
		t.Fatalf("the refused file is still there: %v", err)
	}
}

// A real Incus found that a download did not use the proxy of the build machine: the settings that the agent writes are in the files of the
// login shells, not in the environment of the step. The script reads them.
func TestTheDownloadScriptUsesTheProxyTheAgentWrote(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh here")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// A curl that works only when it is told the proxy, as the build machine's does.
	stub := "#!/bin/sh\nif [ \"${https_proxy:-}\" != http://127.0.0.1:3128 ]; then echo 'curl: (6) Could not resolve host' >&2; exit 6; fi\nwhile [ $# -gt 0 ]; do [ \"$1\" = -o ] && out=$2; shift; done\nprintf 'hello\\n' >\"$out\"\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(dir, "wei-egress.sh")
	if err := os.WriteFile(settings, []byte("export https_proxy=http://127.0.0.1:3128\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	right := "5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03"
	p := &Plan{Downloads: []PlanDownload{{Name: "tool", URL: "https://example.org/tool", SHA256: right}}}
	script := strings.ReplaceAll(p.DownloadScript(), FetchDir, filepath.Join(dir, "fetch"))
	run := func(settingsFile string) (string, error) {
		cmd := exec.Command("sh", "-c", script)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "WEI_EGRESS_ENV="+settingsFile, "https_proxy=")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(settings); err != nil {
		t.Fatalf("with the agent's settings: %v\n%s", err, out)
	}
	if out, err := run(filepath.Join(dir, "no-such-file")); err == nil || !strings.Contains(out, "Could not resolve") {
		t.Fatalf("without them the stub curl must fail: %v\n%s", err, out)
	}
}

func TestTheRecipeHashChangesWithWhatTheBuildDoesAndOnlyThen(t *testing.T) {
	hash := func(text string, arch string) string {
		e := mustParse(t, text, "demo")
		p, err := e.Plan("", "", arch)
		if err != nil {
			t.Fatal(err)
		}
		return p.RecipeHash
	}
	base := hash(goodEntry, "amd64")
	if base != hash(goodEntry, "amd64") {
		t.Fatal("the hash is not stable")
	}
	same := map[string]string{
		"a new title":       strings.Replace(goodEntry, "title: Demo", "title: Demo, better", 1),
		"a new description": strings.Replace(goodEntry, "A demonstration entry.", "More.", 1),
		"a new licence":     strings.Replace(goodEntry, "licence: MIT", "licence: Apache-2.0", 1),
		"a comment":         "# hello\n" + goodEntry,
	}
	for name, text := range same {
		if hash(text, "amd64") != base {
			t.Errorf("%s changed the hash", name)
		}
	}
	changed := map[string]string{
		"a script":      strings.Replace(goodEntry, "echo hi", "echo hello", 1),
		"an env value":  strings.Replace(goodEntry, "V: \"{{version}}\"", "V: \"x{{version}}\"", 1),
		"a destination": strings.Replace(goodEntry, "github.com\n    ports: [443]", "github.com\n    ports: [443, 80]", 1),
		"the base":      strings.Replace(goodEntry, "13/cloud", "12/cloud", 1),
		"the default":   strings.Replace(goodEntry, "    default: true\n  - version: \"1\"", "  - version: \"1\"\n    default: true", 1),
	}
	// the default is the version built when none is asked for: the hash is of what is built
	for name, text := range changed {
		if hash(text, "amd64") == base {
			t.Errorf("%s didn't change the hash", name)
		}
	}
	if hash(goodEntry, "arm64") == base {
		t.Error("the architecture is not in the hash")
	}
}

func TestTheHashOfAScriptIsTheHashOfItsBytesNotItsName(t *testing.T) {
	mk := func(script string) string {
		fsys := fstest.MapFS{"demo/entry.yaml": {Data: []byte(strings.Replace(goodEntry, "    run: |\n      #!/bin/sh\n      echo hi\n", "    script: "+"s.sh\n", 1))},
			"demo/s.sh": {Data: []byte(script)}}
		es, ps := Load(fsys, "test")
		if len(ps) > 0 {
			t.Fatal(ps)
		}
		p, err := es[0].Plan("", "", "amd64")
		if err != nil {
			t.Fatal(err)
		}
		return p.RecipeHash
	}
	a1, a2, b1 := mk("#!/bin/sh\necho a\n"), mk("#!/bin/sh\necho a\n"), mk("#!/bin/sh\necho b\n")
	if a1 == b1 || a1 != a2 {
		t.Fatal("the script's bytes decide")
	}
}

func TestBuildHashFollowsTheBaseImage(t *testing.T) {
	h1, h1again := BuildHash("r", "f1"), BuildHash("r", "f1")
	if h1 == BuildHash("r", "f2") || h1 != h1again || BuildHash("r1", "f") == BuildHash("r2", "f") {
		t.Fatal("the build hash is of the recipe and of the base")
	}
	if Short(strings.Repeat("ab", 32)) != strings.Repeat("ab", 6) || Short("abc") != "abc" {
		t.Fatal("short")
	}
}

func TestPlanRefusesWhatTheEntryDoesNot(t *testing.T) {
	e := mustParse(t, goodEntry, "demo")
	for _, c := range []struct {
		version string
		typ     api.MachineType
		arch    string
		pointer string
	}{{"3", "", "amd64", "/catalog/version"}, {"", api.MachineVM, "amd64", "/catalog/type"}, {"", "", "riscv64", "/arch"}} {
		_, err := e.Plan(c.version, c.typ, c.arch)
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Pointer != c.pointer {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestResolve(t *testing.T) {
	s := NewSet(mustParse(t, goodEntry, "demo"), mustParse(t, strings.ReplaceAll(goodEntry, "demo", "other"), "other"))
	for _, c := range []struct {
		box, version, want, wantVersion string
		given                           bool
	}{
		{"wei/demo", "", "demo", "2", false},
		{"wei/demo-1", "", "demo", "1", true},
		{"wei/demo", "1", "demo", "1", true},
		{"wei/other-2", "2", "other", "2", true},
	} {
		r, err := s.Resolve(c.box, c.version)
		if err != nil || r.Entry.Name != c.want || r.Version != c.wantVersion || r.VersionGiven != c.given {
			t.Errorf("%+v: %+v %v", c, r, err)
		}
	}
	var unknown *UnknownError
	_, err := s.Resolve("wei/nothing", "")
	if !errors.As(err, &unknown) || !strings.Contains(err.Error(), "wei/demo, wei/other") {
		t.Errorf("an unknown name lists the known ones: %v", err)
	}
	for _, c := range []struct{ box, version, want string }{
		{"wei/demo-9", "", `has no version "9" (it has: 2, 1)`},
		{"wei/demo", "9", `has no version "9"`},
		{"wei/demo-1", "2", "names version 1 and the version asked for is 2"},
		{"demo", "", "not a catalog name"},
	} {
		if _, err := s.Resolve(c.box, c.version); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if !IsCatalogName("wei/x") || IsCatalogName("weird/x") || IsCatalogName("images:debian/13") {
		t.Error("IsCatalogName")
	}
}

func TestASetKeepsEntryNamesApart(t *testing.T) {
	a := mustParse(t, goodEntry, "demo")
	b := mustParse(t, goodEntry, "demo")
	b.Origin = "elsewhere"
	s := NewSet(a, b)
	if len(s.Entries()) != 1 || len(s.Problems()) != 1 || s.Problems()[0].Origin != "elsewhere" || !strings.Contains(s.Problems()[0].Error(), "elsewhere") {
		t.Fatalf("a second entry of the same name is left out: %v", s.Problems())
	}
}

func TestLoadReadsFilesAndFoldersAndRefusesTheRest(t *testing.T) {
	file := strings.Replace(goodEntry, "name: demo", "name: flat", 1)
	folder := strings.Replace(strings.Replace(goodEntry, "name: demo", "name: tree", 1), "    run: |\n      #!/bin/sh\n      echo hi\n", "    script: sub/run.sh\n", 1)
	fsys := fstest.MapFS{
		"flat.yaml":          {Data: []byte(file)},
		"tree/entry.yaml":    {Data: []byte(folder)},
		"tree/sub/run.sh":    {Data: []byte("#!/bin/sh\necho tree\n")},
		"lost/entry.yaml":    {Data: []byte(strings.Replace(folder, "name: tree", "name: lost", 1))},
		"flatscript.yaml":    {Data: []byte(strings.Replace(folder, "name: tree", "name: flatscript", 1))},
		"notes.txt":          {Data: []byte("x")},
		".hidden.yaml":       {Data: []byte("x")},
		"wrong/entry.yaml":   {Data: []byte(file)},
		"empty/entry.yaml":   {Data: []byte("")},
		"twodocs/entry.yaml": {Data: []byte("a: b\n---\nc: d\n")},
		"notyaml/entry.yaml": {Data: []byte("a: [b")},
	}
	es, ps := Load(fsys, "test")
	got := map[string]*Entry{}
	for _, e := range es {
		got[e.Name] = e
	}
	if len(got) != 2 || got["flat"] == nil || got["tree"] == nil {
		t.Fatalf("entries: %v\nproblems: %v", got, ps)
	}
	b, err := got["tree"].Script(got["tree"].Build[0])
	if err != nil || string(b) != "#!/bin/sh\necho tree\n" || got["tree"].Origin != "test" {
		t.Fatalf("%q %v", b, err)
	}
	want := map[string]string{"lost": "can't read", "flatscript": "needs a folder", "notes.txt": "not an entry", "wrong": "must agree", "empty": "mapping", "twodocs": "one YAML document", "notyaml": "not valid YAML"}
	for entry, reason := range want {
		found := false
		for _, p := range ps {
			found = found || p.Entry == entry && strings.Contains(p.Reason, reason)
		}
		if !found {
			t.Errorf("no problem for %s ~ %q in %v", entry, reason, ps)
		}
	}
	if len(ps) != len(want) {
		t.Errorf("problems: %v", ps)
	}
}

func TestANameThatIsAnotherEntrysNameAndVersionIsRefused(t *testing.T) {
	a := mustParse(t, strings.Replace(goodEntry, "name: demo", "name: pg", 1), "pg")
	b := &Entry{Name: "pg-2", Versions: []Version{{Version: "1", Default: true}}, Types: []api.MachineType{api.MachineContainer}, Origin: "test"}
	s := NewSet(a, b)
	if _, ok := s.Get("pg-2"); ok || len(s.Problems()) != 1 || !strings.Contains(s.Problems()[0].Reason, "also entry pg at version 2") {
		t.Fatalf("%v", s.Problems())
	}
}
