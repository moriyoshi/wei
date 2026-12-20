package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

func writeTeam(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func named(name string) string { return strings.Replace(goodEntry, "name: demo", "name: "+name, 1) }

func TestTeamEntriesLoadUnderTheirOwnPrefixNextToTheBuiltInOnes(t *testing.T) {
	dir := writeTeam(t, map[string]string{
		"shop.yaml":        named("shop"),
		"tools/entry.yaml": strings.Replace(named("tools"), "    run: |\n      #!/bin/sh\n      echo hi\n", "    script: build.sh\n", 1),
		"tools/build.sh":   "#!/bin/sh\necho tools\n",
		// A name that the built-in catalog has: it is its own entry as catalog/postgres, and doesn't touch wei/postgres.
		"postgres.yaml": named("postgres"),
	})
	s := WithTeam(dir)
	if len(s.APIProblems()) != 0 {
		t.Fatalf("%v", s.APIProblems())
	}
	var boxes []string
	for _, e := range s.Entries() {
		boxes = append(boxes, e.BoxName())
	}
	for _, want := range []string{"catalog/shop", "catalog/tools", "catalog/postgres", "wei/postgres", "wei/base"} {
		if !contains(boxes, want) {
			t.Errorf("%s is not in %v", want, boxes)
		}
	}
	e, ok := s.Get("catalog/shop")
	if !ok || !e.Team || e.Key() != "catalog/shop" || e.BoxName() != "catalog/shop" {
		t.Fatalf("%+v", e)
	}
	if _, ok := s.Get("shop"); ok {
		t.Error("a team entry is not found by its bare name: that is the built-in name space")
	}
	b, _ := s.Get("postgres")
	if b.Team || b.BoxName() != "wei/postgres" {
		t.Errorf("the built-in postgres is untouched: %+v", b)
	}
	// Resolving by box name works for both prefixes, with and without a version.
	for _, c := range []struct{ box, ver, want string }{
		{"catalog/shop", "", "catalog/shop"}, {"catalog/shop-2", "", "catalog/shop"}, {"catalog/shop", "1", "catalog/shop"}, {"wei/postgres", "", "wei/postgres"},
	} {
		ref, err := s.Resolve(c.box, c.ver)
		if err != nil || ref.Entry.BoxName() != c.want {
			t.Errorf("%+v: %v %v", c, ref, err)
		}
	}
	if !IsCatalogName("catalog/shop") || IsCatalogName("team") {
		t.Error("IsCatalogName for catalog/")
	}
	if p, err := e.Plan("2", "", "amd64"); err != nil || len(p.RecipeHash) != 64 {
		t.Errorf("a team entry builds like a built-in one: %v", err)
	}
	// The same recipe built from another scope is another box: the hash covers the name, which is the same, but the key isn't it.
	if e.Origin != dir {
		t.Errorf("origin %q", e.Origin)
	}
}

func TestABrokenTeamEntryIsRefusedWithItsPathAndFieldAndTheOthersLoad(t *testing.T) {
	dir := writeTeam(t, map[string]string{
		"good.yaml": named("good"),
		// An unknown key, a bad download, a grant that does not exist, and a name that differs from the file's.
		"typo.yaml":         named("typo") + "\negres: []\n",
		"grant.yaml":        named("grant") + "\ngrants: [privileged]\n",
		"renamed.yaml":      named("other"),
		"notes.txt":         "not an entry",
		"folder/entry.yaml": named("folder") + "\nbuild_typo: 1\n",
		".hidden.yaml":      "ignored",
	})
	s := WithTeam(dir)
	if _, ok := s.Get("catalog/good"); !ok {
		t.Fatal("the good entry loads next to the broken ones")
	}
	if _, ok := s.Get("postgres"); !ok {
		t.Fatal("the built-in entries are not affected")
	}
	ps := s.APIProblems()
	byEntry := map[string]string{}
	for _, p := range ps {
		if p.Origin != dir {
			t.Errorf("origin of %+v", p)
		}
		byEntry[p.Path] = p.Pointer + ": " + p.Reason
	}
	for path, want := range map[string]string{
		"typo.yaml":         "egres",
		"grant.yaml":        "/grants/0",
		"renamed.yaml":      "",
		"notes.txt":         "not an entry",
		"folder/entry.yaml": "build_typo",
	} {
		got, ok := byEntry[path]
		if !ok || !strings.Contains(got, want) {
			t.Errorf("%s: %q (all: %v)", path, got, byEntry)
		}
	}
	// The text that a person sees names the file in the directory and the field.
	for _, p := range s.Problems() {
		if p.Path == "grant.yaml" {
			if got := p.Error(); !strings.HasPrefix(got, dir+"/grant.yaml /grants/0: ") {
				t.Errorf("%s", got)
			}
		}
	}
}

func TestATeamDirectoryThatIsMissingOrNotADirectory(t *testing.T) {
	if len(WithTeam(filepath.Join(t.TempDir(), "nothing")).APIProblems()) != 0 {
		t.Error("a missing directory is no problem: most machines have none")
	}
	if len(WithTeam("").APIProblems()) != 0 {
		t.Error("no directory is the built-in catalog")
	}
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ps := WithTeam(f).APIProblems()
	if len(ps) != 1 || !strings.Contains(ps[0].Reason, "not a directory") {
		t.Errorf("%v", ps)
	}
}

func TestATeamEntryMayNotTakeTheBuiltInPrefix(t *testing.T) {
	for _, name := range []string{"wei/shop", "catalog/shop"} {
		_, ps := Parse([]byte(strings.Replace(goodEntry, "name: demo", "name: "+name, 1)), "shop")
		if len(ps) == 0 || ps[0].Pointer != "/name" {
			t.Errorf("%s: %v", name, ps)
		}
	}
}

func TestGrantsAreNamedValidatedAndRefusedForAnythingElse(t *testing.T) {
	ok, ps := Parse([]byte(named("k")+"\ngrants: [nesting]\n"), "k")
	if ok == nil {
		t.Fatalf("%v", ps)
	}
	if !ok.HasGrant(GrantNesting) || ok.Settings()["security.nesting"] != "true" || len(ok.Settings()) != 1 {
		t.Errorf("%v", ok.Settings())
	}
	if (&Entry{}).Settings()["security.nesting"] != "" {
		t.Error("an entry that asks for nothing gets nothing")
	}
	for _, c := range []struct{ yaml, ptr string }{
		{"\ngrants: [privileged]\n", "/grants/0"},
		{"\ngrants: [security.privileged]\n", "/grants/0"},
		{"\ngrants: [nesting, nesting]\n", "/grants/1"},
		{"\ngrants: [nesting]\n", "/grants/0"}, // with type: both below
	} {
		text := named("k") + c.yaml
		if c.yaml == "\ngrants: [nesting]\n" {
			text = strings.Replace(text, "type: container", "type: [container, vm]", 1)
		}
		e, ps := Parse([]byte(text), "k")
		if e != nil || len(ps) == 0 || ps[0].Pointer != c.ptr {
			t.Errorf("%q: %v %v", c.yaml, e, ps)
		}
	}
	// Whether a machine's own settings may change the setting is the spec's business (GrantErrors).
}

func TestAPublishedCredentialIsNamedAndBounded(t *testing.T) {
	svc := `
lifecycle:
  launcher: {unit: x.service}
  ready: {tcp: 1234}
  hooks:
    first_start: {script: first-start.sh}
service:
  ports: [{name: p, guest: 1234}]
  credentials:
    files: {password: "{{password}}"}
    published: PUB
  connection: "x://{{host}}:{{port}}"
`
	good, ps := Parse([]byte(named("p")+strings.Replace(svc, "PUB", "[kubeconfig]", 1)), "p")
	if good == nil {
		t.Fatalf("%v", ps)
	}
	if got := good.PublishedKeys(); len(got) != 1 || got[0] != "kubeconfig" {
		t.Errorf("%v", got)
	}
	if got := strings.Join(good.CredentialKeys(), ","); got != "password" {
		t.Errorf("only the files that are made at the start are waited for: %s", got)
	}
	for _, c := range []struct{ pub, ptr string }{
		{"[password]", "/service/credentials/published/0"},    // clashes with a file
		{"[a/b]", "/service/credentials/published/0"},         // not a file name
		{"[a, a]", "/service/credentials/published/1"},        // twice
		{"[a, b, c, d, e]", "/service/credentials/published"}, // too many
	} {
		e, ps := Parse([]byte(named("p")+strings.Replace(svc, "PUB", c.pub, 1)), "p")
		if e != nil || len(ps) == 0 || !strings.HasPrefix(ps[0].Pointer, c.ptr) {
			t.Errorf("%s: %v %v", c.pub, e, ps)
		}
	}
}

// An entry may suggest plugins for a machine of its box: names only, each once, at most 8, none for the image of a plugin. A suggestion of a
// plugin the daemon doesn't ship is not the catalog's to refuse (it doesn't know the daemon's plugins).
func TestAnEntryMaySuggestPluginsAndTheFileNamesTheBadOne(t *testing.T) {
	e, ps := Parse([]byte(named("k")+"\nsuggested_plugins: [certs, gossip, some-plugin]\n"), "k")
	if e == nil {
		t.Fatalf("%v", ps)
	}
	if got := strings.Join(e.SuggestedPlugins, ","); got != "certs,gossip,some-plugin" {
		t.Errorf("%q", got)
	}
	if e, _ := Parse([]byte(named("k")), "k"); e == nil || len(e.SuggestedPlugins) != 0 {
		t.Errorf("an entry that says nothing suggests nothing: %+v", e)
	}
	many := "[a, b, c, d, e, f, g, h, i]"
	for _, c := range []struct{ yaml, ptr string }{
		{"\nsuggested_plugins: [certs, Certs]\n", "/suggested_plugins/1"},
		{"\nsuggested_plugins: [certs, certs]\n", "/suggested_plugins/1"},
		{"\nsuggested_plugins: [\"\"]\n", "/suggested_plugins/0"},
		{"\nsuggested_plugins: " + many + "\n", "/suggested_plugins"},
	} {
		e, ps := Parse([]byte(named("k")+c.yaml), "k")
		if e != nil || len(ps) == 0 || ps[0].Pointer != c.ptr {
			t.Errorf("%q: %v %v", c.yaml, e, ps)
		}
	}
}

// The built-in entries may suggest; each one that does names plugins of the right shape (the catalog's own test of every entry loads them all).
func TestBuiltInSuggestionsAreOfTheRightShape(t *testing.T) {
	for _, e := range Builtin().Entries() {
		for _, n := range e.SuggestedPlugins {
			if err := api.CheckPluginName(n); err != nil {
				t.Errorf("%s suggests %q: %v", e.BoxName(), n, err)
			}
		}
	}
}
