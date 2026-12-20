package imagecheck

import (
	"encoding/json"
	"strings"
	"testing"
)

func goodImage() Image {
	return Image{Fingerprint: strings.Repeat("a", 64), Type: "container", Architecture: "x86_64",
		Properties: map[string]string{PropPluginImage: "gossip", PropRecipe: "recipe1"}, Profiles: []string{"default"}} // (a published box names the profile of its build machine)
}

var want = Want{Plugin: "gossip", RecipeHash: "recipe1", Arch: "amd64"}

func TestAGoodImagePasses(t *testing.T) {
	if ps := Check(goodImage(), want); len(ps) != 0 {
		t.Fatal(ps)
	}
	img := goodImage()
	img.Instance = &Instance{Profiles: []string{}, Config: map[string]string{"boot.autostart": "false", "volatile.uuid": "x", "image.os": "debian"},
		Devices: map[string]map[string]string{"root": {"type": "disk"}, "data0": {"type": "disk"}}}
	if ps := Check(img, want); len(ps) != 0 {
		t.Fatal(ps)
	}
}

// Each requirement fails once, and the refusal names it.
func TestEachRequirementFailsOnce(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Image)
		req  string
	}{
		{"not marked", func(i *Image) { delete(i.Properties, PropPluginImage) }, ReqMarked},
		{"the image of another plugin", func(i *Image) { i.Properties[PropPluginImage] = "certs" }, ReqMarked},
		{"another recipe", func(i *Image) { i.Properties[PropRecipe] = "recipe2" }, ReqMarked},
		{"a virtual machine", func(i *Image) { i.Type = "virtual-machine" }, ReqContainer},
		{"another architecture", func(i *Image) { i.Architecture = "aarch64" }, ReqArch},
		{"a profile on the container", func(i *Image) { i.Instance = &Instance{Profiles: []string{"default"}} }, ReqNoProfile},
		{"a network card", func(i *Image) { i.Instance = &Instance{Devices: map[string]map[string]string{"eth0": {"type": "nic"}}} }, ReqNoNetwork},
		{"a device of the image", func(i *Image) { i.Instance = &Instance{Devices: map[string]map[string]string{"gpu": {"type": "gpu"}}} }, ReqNoNetwork},
		{"a disk the daemon did not make", func(i *Image) {
			i.Instance = &Instance{Devices: map[string]map[string]string{"host": {"type": "disk"}}}
		}, ReqNoNetwork},
		{"raw.lxc", func(i *Image) { i.Instance = &Instance{Config: map[string]string{"raw.lxc": "lxc.cap.drop ="}} }, ReqNoRawLXC},
		{"privileged", func(i *Image) { i.Instance = &Instance{Config: map[string]string{"security.privileged": "true"}} }, ReqNoRawLXC},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			img := goodImage()
			c.mod(&img)
			ps := Check(img, want)
			if len(ps) != 1 || ps[0].Requirement != c.req {
				t.Fatalf("want one problem of %s, got %v", c.req, ps)
			}
			if !strings.HasPrefix(ps.Error(), c.req+": ") {
				t.Fatalf("the refusal does not name the requirement: %s", ps.Error())
			}
		})
	}
}

func goodSelftest() Selftest {
	st := Selftest{Schema: SelftestSchema, Plugin: "gossip", Arch: "amd64", Home: true, Loopback: true, NICs: []string{}}
	st.Account.Found, st.Account.Name, st.Account.UID, st.Account.GID = true, Account, AccountUID, AccountGID
	st.Account.Home, st.Account.Shell = AccountHome, "/usr/sbin/nologin"
	st.Init.Name, st.Init.State = "systemd", "running"
	st.Programs = []Found{{Name: "git", Path: "/usr/bin/git", Version: "2.47.3"}}
	return st
}

func needs(t *testing.T, s ...string) []Need {
	var out []Need
	for _, x := range s {
		n, err := ParseNeed(x)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func TestEachFactOfTheSelftestFailsOnce(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Selftest)
		req  string
	}{
		{"no account", func(s *Selftest) { s.Account.Found = false }, ReqAccount},
		{"another uid", func(s *Selftest) { s.Account.UID = 1000 }, ReqAccount},
		{"another home", func(s *Selftest) { s.Account.Home = "/home/wei-plugin" }, ReqAccount},
		{"no home directory", func(s *Selftest) { s.Home = false }, ReqAccount},
		{"a login shell", func(s *Selftest) { s.Account.Shell = "/bin/bash" }, ReqAccount},
		{"systemd still starting", func(s *Selftest) { s.Init.State = "starting" }, ReqInit},
		{"systemd in maintenance", func(s *Selftest) { s.Init.State = "maintenance" }, ReqInit},
		{"no init", func(s *Selftest) { s.Init.Name = "" }, ReqInit},
		{"the loopback down", func(s *Selftest) { s.Loopback = false }, ReqLoopback},
		{"a network interface", func(s *Selftest) { s.NICs = []string{"eth0"} }, ReqNoNetwork},
		{"git missing", func(s *Selftest) { s.Programs = []Found{{Name: "git", Error: "not found"}} }, ReqPrograms},
		{"git not listed", func(s *Selftest) { s.Programs = nil }, ReqPrograms},
		{"git too old", func(s *Selftest) { s.Programs[0].Version = "2.38.9" }, ReqPrograms},
		{"git's version unreadable", func(s *Selftest) { s.Programs[0].Version = "" }, ReqPrograms},
		{"the program of another plugin", func(s *Selftest) { s.Plugin = "certs" }, ReqSelftest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := goodSelftest()
			c.mod(&st)
			ps := Verify(st, "gossip", needs(t, "git>=2.39"))
			if len(ps) != 1 || ps[0].Requirement != c.req {
				t.Fatalf("want one problem of %s, got %v", c.req, ps)
			}
		})
	}
	if ps := Verify(goodSelftest(), "gossip", needs(t, "git>=2.39", "git")); len(ps) != 0 {
		t.Fatal(ps)
	}
	st := goodSelftest()
	st.Init.State = "degraded" // a unit failed: not a reason to refuse
	if ps := Verify(st, "gossip", needs(t, "git")); len(ps) != 0 {
		t.Fatal(ps)
	}
	st = goodSelftest()
	st.Init.Name, st.Init.State = "init", ""
	if ps := Verify(st, "gossip", nil); len(ps) != 0 {
		t.Fatalf("an init that is not systemd: %v", ps)
	}
}

func TestNeedsAndVersions(t *testing.T) {
	for in, ok := range map[string]bool{"git": true, "git>=2.39": true, "git>=2": true, "a+b>=1.2.3.4": true, "": false, "Git": false, "git>=": false, "git>=2.x": false, "git>2": false, "git>=1.2.3.4.5": false, "../git": false, "git>=2 ": false} {
		if _, err := ParseNeed(in); (err == nil) != ok {
			t.Errorf("ParseNeed(%q): err=%v, want ok=%v", in, err, ok)
		}
	}
	for _, c := range []struct {
		a, b string
		want int
	}{{"2.39", "2.39.0", 0}, {"2.47.3", "2.39", 1}, {"2.9", "2.39", -1}, {"10.0", "9.9.9", 1}, {"1", "1.0.1", -1}} {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestParseSelftestIsStrict(t *testing.T) {
	good, _ := json.Marshal(goodSelftest())
	if _, err := ParseSelftest(good); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]string{
		"an unknown field":  strings.Replace(string(good), `"schema":1`, `"schema":1,"extra":true`, 1),
		"text after":        string(good) + ` {}`,
		"another schema":    strings.Replace(string(good), `"schema":1`, `"schema":2`, 1),
		"not an object":     `[]`,
		"empty":             ``,
		"too long":          `{"schema":1,"plugin":"` + strings.Repeat("x", MaxSelftestBytes) + `"}`,
		"too many programs": `{"schema":1,"programs":[` + strings.Repeat(`{"name":"a"},`, 70) + `{"name":"a"}]}`,
	} {
		if _, err := ParseSelftest([]byte(in)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// What the box says is cleaned: a line of it never carries a control or direction character.
	dirty := goodSelftest()
	dirty.Programs[0].Version = "2.47\u202e.3\n"
	b, _ := json.Marshal(dirty)
	st, err := ParseSelftest(b)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Programs[0].Version; got != "2.47.3" {
		t.Fatalf("the text was not cleaned: %q", got)
	}
}

// The program says what it finds and decides nothing: on this computer it answers, and the answer is understood by the parser.
func TestRunAnswersAndIsUnderstood(t *testing.T) {
	st := Run("probe", needsOf(t, "sh"))
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSelftest(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Plugin != "probe" || len(got.Programs) != 1 || got.Programs[0].Name != "sh" || got.Programs[0].Path == "" {
		t.Fatalf("%+v", got)
	}
}

func needsOf(t *testing.T, s ...string) []Need { return needs(t, s...) }

func FuzzParseSelftest(f *testing.F) {
	good, _ := json.Marshal(goodSelftest())
	f.Add(good)
	f.Add([]byte(`{"schema":1,"plugin":"x","nics":null,"programs":[{"name":"git","version":"2.\u202e"}]}`))
	f.Add([]byte(`{"schema":1} {"schema":1}`))
	f.Add([]byte(`{"schema":"1"}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		st, err := ParseSelftest(b)
		if err != nil {
			return
		}
		// Whatever it accepted, verifying it does not panic and the text it kept is on one line.
		_ = Verify(st, "gossip", []Need{{Name: "git", Min: "2.39"}})
		for _, s := range []string{st.Plugin, st.Arch, st.Account.Name, st.Account.Home, st.Account.Shell, st.Init.Name, st.Init.State} {
			if strings.ContainsAny(s, "\r\n\x00\u202e") {
				t.Fatalf("text that was not cleaned: %q", s)
			}
		}
	})
}

func FuzzParseNeed(f *testing.F) {
	for _, s := range []string{"git", "git>=2.39", "", ">=", "a>=1.", "git>=2.39>=1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		n, err := ParseNeed(s)
		if err != nil {
			return
		}
		if n.String() != s {
			t.Fatalf("%q reads as %+v and writes as %q", s, n, n.String())
		}
	})
}
