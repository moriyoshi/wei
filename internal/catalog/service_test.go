package catalog

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/moriyoshi/wei/api"
)

const serviceEntry = goodEntry + `
lifecycle:
  launcher:
    unit: demo.service
  ready:
    tcp: 5432
    exec: [demo-ping, -q]
  data: /var/lib/demo
  hooks:
    first_start: { script: first-start.sh }
service:
  ports:
    - { guest: 5432, name: demo }
  credentials:
    volume: "{{machine}}-credentials"
    files:
      user: "{{user}}"
      password: "{{password}}"
      database: "{{database}}"
      host: "{{host}}"
      port: "{{port}}"
      url: "demo://{{user}}:{{password}}@{{host}}:{{port}}/{{database}}"
  connection: "demo://{{user}}@{{host}}:{{port}}/{{database}}"
parameters:
  - { name: database, default: app, pattern: "^[a-z][a-z0-9_]{0,30}$", description: The database. }
  - { name: user, default: app, pattern: "^[a-z][a-z0-9_]{0,30}$" }
`

// serviceHook is the text of the demo entry's first_start hook.
const serviceHook = "#!/bin/sh\necho setting up\n"

// loadFolder loads an entry the way the daemon does, from a folder with its scripts.
func loadFolder(t *testing.T, name, text string, scripts map[string]string) *Entry {
	t.Helper()
	fsys := fstest.MapFS{name + "/entry.yaml": {Data: []byte(text)}}
	for k, v := range scripts {
		fsys[name+"/"+k] = &fstest.MapFile{Data: []byte(v)}
	}
	es, ps := Load(fsys, "test")
	if len(ps) > 0 || len(es) != 1 {
		t.Fatalf("refused: %v", ps)
	}
	return es[0]
}

func TestAServiceEntryLoads(t *testing.T) {
	e := mustParse(t, serviceEntry, "demo")
	if e.Service == nil || e.Lifecycle == nil || len(e.Lifecycle.Hooks) != 1 || len(e.Parameters) != 2 {
		t.Fatalf("%+v", e)
	}
	if got := e.CredentialsVolumeName("db"); got != "db-credentials" {
		t.Fatalf("volume %q", got)
	}
	if got := e.CredentialKeys(); strings.Join(got, ",") != "database,host,password,port,url,user" {
		t.Fatalf("keys %v", got)
	}
	if d := e.Describe(); d == nil || len(d.Ports) != 1 {
		t.Fatalf("describe: %+v", d)
	}
	ps := e.DescribeParameters()
	if len(ps) != 3 || ps[0].Name != "password" || !ps[0].Secret || ps[1].Name != "database" || ps[2].Name != "user" {
		t.Fatalf("parameters: %+v", ps)
	}
}

func TestAServiceChangesTheRecipeHashAndABaseEntryDoesNot(t *testing.T) {
	plain := mustParse(t, goodEntry, "demo")
	svc := mustParse(t, serviceEntry, "demo")
	pp, _ := plain.Plan("", "", "amd64")
	ps, err := svc.Plan("", "", "amd64")
	if err != nil || pp.RecipeHash == ps.RecipeHash {
		t.Fatalf("a service's parts are in the hash: %v", err)
	}
}

// What a box holds and does is in the recipe hash: a changed hook script, hook timeout, unit, health check or data path is another recipe
// (so `outdated` says the built box is not what the entry now says), and so is a hook that is added.
func TestTheLifecycleIsInTheRecipeHash(t *testing.T) {
	hash := func(yaml, hook string) string {
		e := loadFolder(t, "demo", yaml, map[string]string{"first-start.sh": hook})
		p, err := e.Plan("", "", "amd64")
		if err != nil {
			t.Fatal(err)
		}
		return p.RecipeHash
	}
	base := hash(serviceEntry, serviceHook)
	if hash(serviceEntry, serviceHook) != base {
		t.Fatal("the hash is not stable")
	}
	if hash(serviceEntry, serviceHook+"echo again\n") == base {
		t.Error("a changed script did not change the hash")
	}
	for from, to := range map[string]string{
		"exec: [demo-ping, -q]":                   "exec: [demo-ping, -q, -x]",
		"unit: demo.service":                      "unit: other.service",
		"data: /var/lib/demo":                     "data: /var/lib/other",
		"{ script: first-start.sh }":              "{ script: first-start.sh, timeout: 60 }",
		"first_start: { script: first-start.sh }": "first_start: { script: first-start.sh }\n    configure: { script: configure.sh }",
	} {
		scripts := map[string]string{"first-start.sh": serviceHook, "configure.sh": "#!/bin/sh\ntrue\n"}
		e := loadFolder(t, "demo", strings.Replace(serviceEntry, from, to, 1), scripts)
		po, err := e.Plan("", "", "amd64")
		if err != nil || po.RecipeHash == base {
			t.Errorf("%q: the hash did not change (%v)", from, err)
		}
	}
}

func TestServiceRefusalsNameTheField(t *testing.T) {
	cases := []struct {
		name, from, to  string
		pointer, reason string
	}{
		{"no ready", "  ready:\n    tcp: 5432\n    exec: [demo-ping, -q]\n", "", "/lifecycle/ready", "required"},
		{"ready on a port the service lacks", "tcp: 5432", "tcp: 5433", "/lifecycle/ready/tcp", "not one of the service's ports"},
		{"bad unit", "unit: demo.service", "unit: demo", "/lifecycle/launcher/unit", "systemd service unit"},
		{"bad port", "guest: 5432", "guest: 0", "/service/ports/0/guest", "not a port"},
		{"no password file", "      password: \"{{password}}\"\n", "", "/service/credentials/files/password", "required"},
		{"a password with more", "password: \"{{password}}\"", "password: \"x{{password}}\"", "/service/credentials/files/password", "exactly"},
		{"an unknown word in a file", "user: \"{{user}}\"", "user: \"{{nope}}\"", "/service/credentials/files/user", "not known here"},
		{"the password in the connection", "demo://{{user}}@{{host}}", "demo://{{user}}:{{password}}@{{host}}", "/service/connection", "never has the password"},
		{"the password as a parameter", "  - { name: user,", "  - { name: password, default: abcdefgh, pattern: \"^[a-z]{8}$\" }\n  - { name: user,", "/parameters/1/name", "every service"},
		{"a parameter with no pattern", "  - { name: user, default: app, pattern: \"^[a-z][a-z0-9_]{0,30}$\" }", "  - { name: user, default: app }", "/parameters/1/pattern", "required"},
		{"a default that fails its pattern", "{ name: user, default: app,", "{ name: user, default: APP,", "/parameters/1/default", "does not match"},
		{"an unanchored pattern", "pattern: \"^[a-z][a-z0-9_]{0,30}$\", description", "pattern: \"[a-z]\", description", "/parameters/0/pattern", "starts with ^"},
		{"the old name of the list", "parameters:\n", "options:\n", "/options", "`parameters`"},
		{"an unknown key of the service", "  credentials:\n", "  owner: root\n  credentials:\n", "/service/owner", "unknown field"},
		{"an unknown key of the lifecycle", "  data: /var/lib/demo", "  data: /var/lib/demo\n  owner: root", "/lifecycle/owner", "unknown field"},
		{"a relative data path", "data: /var/lib/demo", "data: var/lib", "/lifecycle/data", "absolute"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			text := strings.Replace(serviceEntry, c.from, c.to, 1)
			if text == serviceEntry {
				t.Fatalf("the case changes nothing: %q", c.from)
			}
			e, ps := Parse([]byte(text), "demo")
			if e != nil {
				t.Fatal("taken")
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

func TestParametersAreChecked(t *testing.T) {
	e := mustParse(t, serviceEntry, "demo")
	r, errs := e.ResolveParameters(nil)
	if len(errs) > 0 || r.Values["database"] != "app" || r.Password != "" {
		t.Fatalf("defaults: %+v %v", r, errs)
	}
	r, errs = e.ResolveParameters(map[string]string{"database": "shop", "password": "correct-horse-1"})
	if len(errs) > 0 || r.Values["database"] != "shop" || r.Password != "correct-horse-1" {
		t.Fatalf("given: %+v %v", r, errs)
	}
	for given, key := range map[string]string{
		"color":    "color", // the entry has no such parameter
		"database": "database",
		"password": "password",
	} {
		v := map[string]string{"color": "red", "database": "Shop!", "password": "short"}[key]
		_, errs := e.ResolveParameters(map[string]string{given: v})
		if len(errs) != 1 || errs[0].Key != key {
			t.Errorf("%s: %v", given, errs)
		}
		for _, er := range errs {
			if strings.Contains(er.Error(), v) && key == "password" {
				t.Errorf("a refusal repeats the password: %s", er)
			}
		}
	}
	if _, errs := e.ResolveParameters(map[string]string{"password": "***"}); len(errs) != 1 {
		t.Errorf("the redacted form of a password is refused: %v", errs)
	}
	// An entry that is not a service has no parameters, not even a password.
	plain := mustParse(t, goodEntry, "demo")
	if _, errs := plain.ResolveParameters(map[string]string{"password": "abcdefgh12"}); len(errs) != 1 {
		t.Errorf("%v", errs)
	}
}

func TestCredentialsAreMadeFromTheEntry(t *testing.T) {
	e := mustParse(t, serviceEntry, "demo")
	o, _ := e.ResolveParameters(map[string]string{"database": "shop"})
	w := Where{Machine: "db", Environment: "e", Host: "e-db-1234.incus", Version: "2"}
	files, err := e.Credentials(w, o, "PASSWORD123")
	if err != nil {
		t.Fatal(err)
	}
	if string(files["url"]) != "demo://app:PASSWORD123@e-db-1234.incus:5432/shop" || string(files["password"]) != "PASSWORD123" || string(files["port"]) != "5432" {
		t.Fatalf("%q", files)
	}
	conn := e.Connection(w, o)
	if conn != "demo://app@e-db-1234.incus:5432/shop" || strings.Contains(conn, "PASSWORD") {
		t.Fatalf("connection %q", conn)
	}
}

func TestAGeneratedPasswordIsRandomAndPlain(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		p, err := GeneratePassword()
		if err != nil {
			t.Fatal(err)
		}
		if len(p) != passwordLength || !PasswordPattern.MatchString(p) || strings.Trim(p, passwordAlphabet) != "" {
			t.Fatalf("%q", p)
		}
		if seen[p] {
			t.Fatal("the same password twice")
		}
		seen[p] = true
	}
}

func TestTheDescriptionHasNoPassword(t *testing.T) {
	e := mustParse(t, serviceEntry, "demo")
	d := e.Describe()
	if d == nil {
		t.Fatal("no description")
	}
	for _, o := range e.DescribeParameters() {
		if o.Name == "password" && (o.Default != "" || !o.Secret) {
			t.Fatalf("%+v", o)
		}
	}
	_ = api.ServicePort{}
}

// The services that come with the daemon: each loads, builds for both architectures, hands a password and nothing secret to its
// connection string, and keeps to the rules that its own egress list and pins make.
func TestTheBuiltinServicesAreWhatTheyShouldBe(t *testing.T) {
	s := Builtin()
	if len(s.Problems()) > 0 {
		t.Fatalf("%v", s.Problems())
	}
	want := map[string]struct {
		versions []string // newest first; the default is named in the field below, and is not always the first
		def      string
		port     int
		files    []string
	}{
		"postgres":  {[]string{"19", "18", "17", "16", "15"}, "17", 5432, []string{"database", "host", "password", "port", "url", "user"}},
		"mariadb":   {[]string{"11.8"}, "11.8", 3306, []string{"database", "host", "password", "port", "url", "user"}},
		"rustfs":    {[]string{"1.1.0"}, "1.1.0", 9000, []string{"access_key", "endpoint", "host", "password", "port", "region", "secret_key", "url"}},
		"seaweedfs": {[]string{"4.59"}, "4.59", 8333, []string{"access_key", "endpoint", "host", "password", "port", "region", "secret_key", "url"}},
		"k3s":       {[]string{"1.37.4"}, "1.37.4", 6443, []string{"host", "password", "port", "server", "token"}},
		"valkey":    {[]string{"8.1"}, "8.1", 6379, []string{"host", "password", "port", "url"}},
		"nats":      {[]string{"2.15.4"}, "2.15.4", 4222, []string{"host", "password", "port", "url", "user"}},
	}
	for name, w := range want {
		e, ok := s.Get(name)
		if !ok {
			t.Errorf("no entry %s", name)
			continue
		}
		hooks := 1
		if name == "k3s" || name == "valkey" {
			hooks = 2 // first_start and configure
		}
		if e.Service == nil || e.Lifecycle == nil || len(e.Lifecycle.Hooks) != hooks || e.Lifecycle.Ready.TCP != w.port || e.Service.Ports[0].Port != w.port {
			t.Errorf("%s: %+v", name, e.Service)
			continue
		}
		var vs []string
		for _, v := range e.Versions {
			vs = append(vs, v.Version)
		}
		if strings.Join(vs, ",") != strings.Join(w.versions, ",") || e.Default().Version != w.def {
			t.Errorf("%s versions: %v", name, vs)
		}
		if got := strings.Join(e.CredentialKeys(), ","); got != strings.Join(w.files, ",") {
			t.Errorf("%s credential files: %s", name, got)
		}
		for _, arch := range []string{"amd64", "arm64"} {
			for _, v := range vs {
				p, err := e.Plan(v, "", arch)
				if err != nil {
					t.Errorf("%s %s %s: %v", name, v, arch, err)
					continue
				}
				if len(p.Steps) != 1 || len(p.Hooks) != hooks || p.Hooks[0].Script != "first-start.sh" || len(p.RecipeHash) != 64 {
					t.Errorf("%s: %+v", name, p)
				}
			}
		}
		// The connection string has no password, the url has one, and a made password goes in every file that has {{password}}.
		pw, _ := GeneratePassword()
		opts, errs := e.ResolveParameters(nil)
		if len(errs) > 0 {
			t.Fatalf("%s: %v", name, errs)
		}
		where := Where{Machine: "db", Environment: "shop", Host: "shop-db.incus", Version: e.Default().Version}
		if c := e.Connection(where, opts); strings.Contains(c, pw) || strings.Contains(c, "@") && strings.Contains(c, ":"+pw) || !strings.Contains(c, "shop-db.incus") {
			t.Errorf("%s connection: %s", name, c)
		}
		files, err := e.Credentials(where, opts, pw)
		if err != nil || string(files["password"]) != pw || (files["url"] != nil && !strings.Contains(string(files["url"]), pw)) {
			t.Errorf("%s files: %v", name, err)
		}
	}
	pg, _ := s.Get("postgres")
	if o, errs := pg.ResolveParameters(map[string]string{"database": "shop", "user": "web"}); len(errs) != 0 || o.Values["database"] != "shop" {
		t.Errorf("%v %v", o, errs)
	}
	if _, errs := pg.ResolveParameters(map[string]string{"database": "Shop; drop"}); len(errs) != 1 || errs[0].Key != "database" {
		t.Errorf("%v", errs)
	}
}

// k3s's two parameters for the kubeconfig (write-kubeconfig-mode and -group): the default is what k3s did before they were parameters, a mode that
// lets another user write or execute is refused naming the parameter, a group is a plain name, and the first boot gets them as files.
func TestK3sKubeconfigParameters(t *testing.T) {
	k, ok := Builtin().Get("k3s")
	if !ok {
		t.Fatal("no k3s")
	}
	def, errs := k.ResolveParameters(nil)
	if len(errs) > 0 || def.Values["kubeconfig_mode"] != "0600" || def.Values["kubeconfig_group"] != "root" {
		t.Fatalf("defaults: %v %v", def.Values, errs)
	}
	for _, c := range []struct {
		key, val string
		ok       bool
	}{
		{"kubeconfig_mode", "0600", true}, {"kubeconfig_mode", "600", true}, {"kubeconfig_mode", "0640", true}, {"kubeconfig_mode", "0644", true},
		{"kubeconfig_mode", "0400", true}, {"kubeconfig_mode", "0440", true},
		{"kubeconfig_mode", "0660", false}, {"kubeconfig_mode", "0666", false}, {"kubeconfig_mode", "0602", false}, {"kubeconfig_mode", "0601", false},
		{"kubeconfig_mode", "0700", false}, {"kubeconfig_mode", "0000", false}, {"kubeconfig_mode", "0200", false}, {"kubeconfig_mode", "00644", false},
		{"kubeconfig_mode", "u=rw", false}, {"kubeconfig_mode", "0689", false}, {"kubeconfig_mode", "", false}, {"kubeconfig_mode", "0644\n", false},
		{"kubeconfig_group", "vagrant", true}, {"kubeconfig_group", "k8s-admins", true}, {"kubeconfig_group", "_ssh", true}, {"kubeconfig_group", "root", true},
		{"kubeconfig_group", "", false}, {"kubeconfig_group", "Admins", false}, {"kubeconfig_group", "1000", false}, {"kubeconfig_group", "a b", false},
		{"kubeconfig_group", "a:b", false}, {"kubeconfig_group", "../etc", false}, {"kubeconfig_group", "x\ny: z", false}, {"kubeconfig_group", "a$(id)", false},
		{"kubeconfig_group", strings.Repeat("a", 33), false},
	} {
		_, errs := k.ResolveParameters(map[string]string{c.key: c.val})
		switch {
		case c.ok && len(errs) > 0:
			t.Errorf("%s=%q is refused: %v", c.key, c.val, errs)
		case !c.ok && (len(errs) != 1 || errs[0].Key != c.key):
			t.Errorf("%s=%q is taken, or refused without naming the parameter: %v", c.key, c.val, errs)
		}
	}
	// The first boot and the configure step read them from the machine's parameters volume ($WEI_PARAMETERS_DIR), not the credentials volume.
	o, _ := k.ResolveParameters(map[string]string{"kubeconfig_mode": "0640", "kubeconfig_group": "vagrant"})
	files, err := k.Credentials(Where{Machine: "kube", Environment: "e", Host: "e-kube.incus", Version: "1.37.4"}, o, "pw-pw-pw-pw")
	if err != nil || files["kubeconfig_mode"] != nil || files["kubeconfig_group"] != nil {
		t.Fatalf("the credentials carry the parameters: %v %v", err, files)
	}
	for _, n := range []string{"kubeconfig_mode", "kubeconfig_group"} {
		if pr := k.Param(n); pr == nil || pr.Apply != "configure" {
			t.Errorf("%s: %+v", n, pr)
		}
	}
	// The scripts write them into k3s's settings, and do not make the group.
	p, err := k.Plan("", "", "amd64")
	if err != nil || len(p.Hooks) != 2 {
		t.Fatal(err, len(p.Hooks))
	}
	texts := map[string]string{}
	for _, h := range p.Hooks {
		texts[h.Name] = string(h.Text)
	}
	sc := texts["first_start"]
	for _, want := range []string{`write-kubeconfig-mode: "$kmode"`, `write-kubeconfig-group: "$kgroup"`, `getent group "$kgroup"`, "parameters/kubeconfig_group", "WEI_PARAMETERS_DIR"} {
		if !strings.Contains(sc, want) {
			t.Errorf("the first boot lacks %q", want)
		}
	}
	cf := texts["configure"]
	for _, want := range []string{"WEI_PARAMETERS_DIR", `getent group "$kgroup"`, "exit 3", "chgrp", "chmod", "write-kubeconfig-mode", "/etc/rancher/k3s/k3s.yaml"} {
		if !strings.Contains(cf, want) {
			t.Errorf("the configure step lacks %q", want)
		}
	}
	if strings.Contains(cf, "systemctl") {
		t.Error("the configure step restarts or touches the unit")
	}
	sc += cf
	if strings.Contains(sc, "groupadd") || strings.Contains(sc, "addgroup") {
		t.Error("the first boot makes a group")
	}
}

// A service's parameters are applied at its first boot only (`apply: refuse`): a changed value is found (naming the parameter), a missing
// one in the machine's record is the entry's default, and the password is not a parameter of this check.
func TestParametersChanged(t *testing.T) {
	e := mustParse(t, serviceEntry, "demo")
	resolve := func(m map[string]string) Resolved {
		r, errs := e.ResolveParameters(m)
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		return r
	}
	was := resolve(map[string]string{"database": "shop"}).Values
	if ch := e.ParametersChanged(was, resolve(map[string]string{"database": "shop", "password": "dev-password-1"})); len(ch) != 0 {
		t.Errorf("%v changed", ch)
	}
	ch := e.ParametersChanged(was, resolve(map[string]string{"database": "other"}))
	if len(ch) != 1 || ch[0].Name != "database" || ch[0].Before != "shop" || ch[0].After != "other" || ch[0].Apply != api.ParameterApplyRefuse {
		t.Errorf("%+v", ch)
	}
	// A record from before the parameter existed was set up with its default.
	if ch := e.ParametersChanged(map[string]string{"database": "shop"}, resolve(map[string]string{"database": "shop", "user": "app"})); len(ch) != 0 {
		t.Error("the default is a change")
	}
	if ch := e.ParametersChanged(map[string]string{"database": "shop"}, resolve(map[string]string{"database": "shop", "user": "web"})); len(ch) != 1 || ch[0].Name != "user" {
		t.Errorf("%+v", ch)
	}
	// Every changed name is listed, in alphabetical order.
	if ch := e.ParametersChanged(was, resolve(map[string]string{"database": "x", "user": "y"})); len(ch) != 2 || ch[0].Name != "database" || ch[1].Name != "user" {
		t.Errorf("%+v", ch)
	}
	if r := ParameterChangeReason("a", "b"); !strings.Contains(r, `"a"`) || !strings.Contains(r, `"b"`) {
		t.Error(r)
	}
}
