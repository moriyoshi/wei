package vagrantcli

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func TestMaskerAndCleanText(t *testing.T) {
	t.Parallel()
	var m masker
	m.Add("hunter2", "", "line one\nline two")
	got := m.Apply("pw=hunter2; line two; hunter2hunter2")
	if strings.Contains(got, "hunter2") || strings.Contains(got, "line two") {
		t.Errorf("secret left: %q", got)
	}
	if !strings.Contains(got, api.RedactedValue) {
		t.Errorf("no redaction mark: %q", got)
	}
	for in, want := range map[string]string{
		"plain":                 "plain",
		"\x1b[31mred\x1b[0m":    "red",
		"\x1b]0;title\x07ok":    "ok",
		"a\x00b\x07c":           "abc",
		"tab\there":             "tab\there",
		"\u202eevil":            "evil",
		"\x1b[2J\x1b[Hclear":    "clear",
		"\x9b31mraw byte":       "\ufffd31mraw byte",
		"\u009b31mC1 csi":       "31mC1 csi",
		"bell\x1b[?1049hscreen": "bellscreen",
		"link \x1b]8;;http://x\x1b\\text\x1b]8;;\x1b\\": "link text",
	} {
		if g := cleanText(in, false); g != want {
			t.Errorf("cleanText(%q) = %q, want %q", in, g, want)
		}
	}
	if g := cleanText("\x1b[31mred\x1b[0m\x1b[2J", true); g != "\x1b[31mred\x1b[0m" {
		t.Errorf("keep colour: %q", g)
	}
}

func TestMachineReadableFormat(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	u := newUI(&out, &errOut, false, true, false, func() time.Time { return time.Unix(1700000000, 0) })
	u.Record("web", "ssh-config", "a,b\nc")
	u.Record("", "version-installed", "1")
	want := "1700000000,web,ssh-config,a%!(VAGRANT_COMMA)b\\nc\n1700000000,,version-installed,1\n"
	if out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

func TestUIWritesWarningsOnceAndMasks(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	u := newUI(&out, &errOut, false, false, false, time.Now)
	u.mask.Add("s3cret")
	u.WarnOnce("k", "web", "careful with s3cret")
	u.WarnOnce("k", "web", "careful with s3cret")
	u.Info("web", "step s3cret")
	if strings.Count(errOut.String(), "careful") != 1 {
		t.Errorf("warned %d times:\n%s", strings.Count(errOut.String(), "careful"), errOut.String())
	}
	if strings.Contains(out.String()+errOut.String(), "s3cret") {
		t.Errorf("secret printed: %q %q", out.String(), errOut.String())
	}
}

func TestColourOnlyOnTerminal(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	u := newUI(&out, &errOut, true, false, false, time.Now)
	u.Info("web", "hello")
	if !strings.Contains(out.String(), "\x1b[") {
		t.Errorf("no colour with color on: %q", out.String())
	}
	out.Reset()
	u = newUI(&out, &errOut, false, false, false, time.Now)
	u.Info("web", "hello")
	if out.String() != "==> web: hello\n" {
		t.Errorf("plain output %q", out.String())
	}
}

func TestSplitWords(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in      string
		want    []string
		special bool
		err     bool
	}{
		{`a b  c`, []string{"a", "b", "c"}, false, false},
		{`"a b" 'c d' e\ f`, []string{"a b", "c d", "e f"}, false, false},
		{`x "unterminated`, nil, false, true},
		{`$HOME *.txt`, []string{"$HOME", "*.txt"}, true, false},
		{``, nil, false, false},
	}
	for _, c := range cases {
		got, special, err := splitWords(c.in)
		if (err != nil) != c.err || special != c.special || (!c.err && !reflect.DeepEqual(got, c.want)) {
			t.Errorf("splitWords(%q) = %q, %v, %v", c.in, got, special, err)
		}
	}
}

func TestSlugAndEnvNames(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"My Project": "My-Project", "shop": "shop", "..hidden": "hidden", "a/b": "a-b", "ünï": "n", "": "project",
	} {
		g := slug(in)
		if g != want {
			t.Errorf("slug(%q) = %q, want %q", in, g, want)
		}
		if !api.ValidName(g + "-abc123") {
			t.Errorf("%q isn't a valid environment name", g+"-abc123")
		}
	}
	long := slug(strings.Repeat("x", 200))
	if !api.ValidName(long + "-abc123") {
		t.Errorf("a long folder name gives an invalid environment name (%d)", len(long))
	}
}

func TestMachineID(t *testing.T) {
	t.Parallel()
	a, b := machineID("shop-1", "web"), machineID("shop-1", "db")
	if len(a) != 7 || a == b || a != machineID("shop-1", "web") {
		t.Errorf("ids %q %q", a, b)
	}
}

// A project folder: the record lives in .wei with its own .gitignore.
func TestStateFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := &project{Dir: dir, File: filepath.Join(dir, "Vagrantfile"), State: filepath.Join(dir, ".wei")}
	if err := p.writeRecord("shop-abc123"); err != nil {
		t.Fatal(err)
	}
	g, err := os.ReadFile(filepath.Join(p.State, ".gitignore"))
	if err != nil || !strings.Contains(string(g), "*") {
		t.Errorf("gitignore: %q %v", g, err)
	}
	st, _ := os.Stat(p.State)
	if st.Mode().Perm() != 0o700 {
		t.Errorf("state folder mode %v", st.Mode().Perm())
	}
	rec, ok, err := readRecord(dir)
	if err != nil || !ok || rec.Name != "shop-abc123" || rec.ProjectPath != dir {
		t.Errorf("record %+v %v %v", rec, ok, err)
	}
}

func TestChooseEnv(t *testing.T) {
	t.Parallel()
	mk := func(t *testing.T) *project {
		d := t.TempDir()
		d, _ = filepath.EvalSymlinks(d)
		return &project{Dir: d, File: filepath.Join(d, "Vagrantfile"), State: filepath.Join(d, ".wei")}
	}
	env := func(name, path string) api.Environment {
		return api.Environment{Name: api.Name(name), ProjectPath: api.HostPath(path)}
	}
	t.Run("no record and nothing on the daemon is new", func(t *testing.T) {
		p := mk(t)
		if c := chooseEnv(p, nil); c.Exists || c.Name != "" {
			t.Errorf("%+v", c)
		}
	})
	t.Run("record and the same path", func(t *testing.T) {
		p := mk(t)
		_ = p.writeRecord("shop-1")
		c := chooseEnv(p, []api.Environment{env("shop-1", p.Dir)})
		if c.Name != "shop-1" || !c.Exists {
			t.Errorf("%+v", c)
		}
	})
	t.Run("a copy must not take over the original's environment", func(t *testing.T) {
		orig, cp := mk(t), mk(t)
		_ = orig.writeRecord("shop-1")
		data, _ := os.ReadFile(orig.recordPath())
		_ = cp.stateDir()
		_ = os.WriteFile(cp.recordPath(), data, 0o600)
		c := chooseEnv(cp, []api.Environment{env("shop-1", orig.Dir)})
		if c.Exists || c.Name == "shop-1" || c.Note == "" {
			t.Errorf("a copy took the original's environment: %+v", c)
		}
	})
	t.Run("a moved folder keeps its environment", func(t *testing.T) {
		p := mk(t)
		_ = p.writeRecord("shop-1")
		gone := filepath.Join(t.TempDir(), "old-place")
		c := chooseEnv(p, []api.Environment{env("shop-1", gone)})
		if c.Name != "shop-1" || !c.Exists || c.Note == "" {
			t.Errorf("%+v", c)
		}
	})
	t.Run("a record whose environment the daemon forgot keeps the name", func(t *testing.T) {
		p := mk(t)
		_ = p.writeRecord("shop-1")
		if c := chooseEnv(p, nil); c.Name != "shop-1" || c.Exists {
			t.Errorf("%+v", c)
		}
	})
	t.Run("a lost record finds the environment by path", func(t *testing.T) {
		p := mk(t)
		c := chooseEnv(p, []api.Environment{env("other-1", "/elsewhere"), env("shop-2", p.Dir)})
		if c.Name != "shop-2" || !c.Exists {
			t.Errorf("%+v", c)
		}
	})
	t.Run("an environment without a folder is never taken", func(t *testing.T) {
		p := mk(t)
		_ = p.writeRecord("launched-1")
		launched := api.Environment{Name: "launched-1", LaunchedFrom: "images:debian/13"}
		c := chooseEnv(p, []api.Environment{launched})
		if c.Exists {
			t.Errorf("took an environment that has no project folder: %+v", c)
		}
		p2 := mk(t)
		if c := chooseEnv(p2, []api.Environment{launched}); c.Exists {
			t.Errorf("an empty project_path matched %q", p2.Dir)
		}
		if samePath("", "") || samePath("", p.Dir) {
			t.Error("an empty path is the same as a folder")
		}
	})
}

func TestFindProject(t *testing.T) {
	t.Parallel()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(root, "Vagrantfile"), []byte("x"), 0o644)
	mk := func(env map[string]string, wd string) *session {
		a := New("vagrant")
		a.Getenv = func(k string) string { return env[k] }
		a.Getwd = func() (string, error) { return wd, nil }
		return &session{a: a}
	}
	p, err := mk(nil, sub).findProject()
	if err != nil || p.Dir != root {
		t.Fatalf("parents: %+v %v", p, err)
	}
	p, err = mk(map[string]string{"VAGRANT_CWD": root}, os.TempDir()).findProject()
	if err != nil || p.Dir != root {
		t.Fatalf("VAGRANT_CWD: %+v %v", p, err)
	}
	_ = os.WriteFile(filepath.Join(sub, "Other.rb"), []byte("x"), 0o644)
	p, err = mk(map[string]string{"VAGRANT_VAGRANTFILE": "Other.rb"}, sub).findProject()
	if err != nil || p.File != filepath.Join(sub, "Other.rb") {
		t.Fatalf("VAGRANT_VAGRANTFILE: %+v %v", p, err)
	}
	empty := t.TempDir()
	if _, err := mk(nil, empty).findProject(); err == nil {
		t.Skip("a Vagrantfile exists above the temporary folder")
	}
}
