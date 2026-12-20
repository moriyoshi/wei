package vagrantcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/daemon"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// The Vagrantfile's volumes become the spec's: machines that name a volume make one, and what they disagree on is refused naming the line.
func TestVolumesOfTheVagrantfileMakeOneVolume(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web, db := machine("web"), machine("db")
	web.Volumes = []vagrantfile.Volume{{Name: "data", Size: 64 << 20, Path: "/srv/data", Line: 4}}
	db.Volumes = []vagrantfile.Volume{{Name: "data", Size: 64 << 20, Access: "ro", Line: 9}}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}})
	p.must("up")
	env := envNameOf(t, p)
	vs, err := r.cl.Volumes(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0].Name != "data" || len(vs[0].Members) != 2 || vs[0].Source != "vagrantfile" || vs[0].SizeBytes != 64<<20 {
		t.Fatalf("%+v", vs)
	}

	db.Volumes = []vagrantfile.Volume{{Name: "data", Size: 128 << 20, Line: 9}}
	bad := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}})
	res := bad.do("up")
	if res.code == 0 {
		t.Fatalf("disagreeing sizes were taken:\n%s", res.out)
	}
	contains(t, "the refusal", res.out+res.errOut, "volume data size", "every line that names a volume must say the same size")
}

// `wei volume` makes, shows, changes and deletes volumes, and says what a machine that is not a member is told.
func TestVolumeCommands(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web"), machine("db")}})
	p.must("up")

	res := p.must("volume")
	contains(t, "an empty list", res.out, "No volumes")
	p.must("volume", "create", "data", "--size", "64MiB", "--member", "web")
	p.must("volume", "member", "add", "data", "db", "--ro", "--path", "/srv/data", "--on-demand")
	res = p.must("volume", "show", "data")
	contains(t, "the volume", res.out, "data", "shared", "64.0 MiB", "member web at /mnt/volumes/data (rw)", "member db at /srv/data (ro, on demand)")

	// A member that mounts on demand is mounted when asked; one that is not a member is refused.
	res = p.must("volume", "mount", "data", "--machine", "db")
	contains(t, "the mount", res.out, "/srv/data")
	bad := p.do("volume", "mount", "data", "--machine", "web", "--path", "/etc")
	if bad.code == 0 {
		t.Fatalf("a path in /etc was taken:\n%s", bad.out)
	}
	p.must("volume", "unmount", "data", "--machine", "db")
	res = p.must("volume", "log")
	contains(t, "the log", res.out, "create", "mount", "unmount")

	if bad := p.do("volume", "create", "x", "--size", "lots"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "--size") {
		t.Errorf("a size that is not one: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	// Nothing has asked; an answer to nothing says so.
	res = p.must("volume", "request")
	contains(t, "no requests", res.out, "has asked for a volume")
	if bad := p.do("volume", "request", "allow", "vr_1", "--member"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "vr_1") {
		t.Errorf("an answer to no request: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	if bad := p.do("volume", "request", "deny", "vr_1"); bad.code == 0 {
		t.Errorf("a refusal of no request: %d", bad.code)
	}
	p.must("volume", "member", "remove", "data", "db")
	p.must("volume", "delete", "data")
	res = p.must("volume")
	contains(t, "an empty list again", res.out, "No volumes")
}

func TestParseVolumeSize(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int64{"": 0, "512MiB": 512 << 20, "2GiB": 2 << 30, "1g": 1 << 30, "1048576": 1 << 20, " 3 mb ": 3 << 20} {
		got, err := parseVolumeSize(in)
		if err != nil || got != want {
			t.Errorf("%q: %d %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"lots", "1XB", "-1GiB", "MiB"} {
		if _, err := parseVolumeSize(in); err == nil {
			t.Errorf("%q was taken", in)
		}
	}
}

// A config volume's files come from the project; what leaves the project, is too big or looks like a secret's is refused naming the key.
func TestConfigVolumeFilesComeFromTheProject(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Volumes = []vagrantfile.Volume{{Name: "app", Kind: "config", Path: "/srv/app", Owner: "root", Mode: "0440", Line: 4,
		Files: map[string]string{"app.yml": "config/app.yml", "logo.bin": "config/logo.bin"}}}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	if err := os.MkdirAll(filepath.Join(p.dir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.dir, "config", "app.yml"), []byte("a: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.dir, "config", "logo.bin"), []byte{0, 1, 2, 0xff}, 0o644); err != nil {
		t.Fatal(err)
	}
	p.must("up")
	env := envNameOf(t, p)
	fs, err := r.cl.VolumeFiles(context.Background(), env, "app")
	if err != nil || len(fs.Files) != 2 || fs.Kind != api.VolumeConfig {
		t.Fatalf("%+v %v", fs, err)
	}
	if f := fs.Files[0]; f.Key != "app.yml" || f.Content == nil || *f.Content != "a: 1\n" {
		t.Errorf("a text file: %+v", f)
	}
	if f := fs.Files[1]; f.Key != "logo.bin" || f.ContentBase64 == nil || *f.ContentBase64 != "AAEC/w==" {
		t.Errorf("a binary file: %+v", f)
	}
	v, _ := r.cl.Volume(context.Background(), env, "app")
	if len(v.Members) != 1 || v.Members[0].Owner != "root" || v.Members[0].Mode != "0440" {
		t.Errorf("the member: %+v", v.Members)
	}
	// The project's file changes: the volume follows at the next up, and a key the Vagrantfile drops goes.
	if err := os.WriteFile(filepath.Join(p.dir, "config", "app.yml"), []byte("a: 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.cfg.Machines[0].Volumes[0].Files = map[string]string{"app.yml": "config/app.yml"}
	p.must("up")
	fs, _ = r.cl.VolumeFiles(context.Background(), env, "app")
	if len(fs.Files) != 1 || fs.Files[0].Content == nil || *fs.Files[0].Content != "a: 2\n" || fs.Generation < 2 {
		t.Fatalf("after the edit: %+v", fs)
	}
}

func TestVolumeFilesAreRefusedNamingTheKey(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	write := func(p *run, rel, text string) {
		t.Helper()
		full := filepath.Join(p.dir, rel)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	try := func(kind string, files map[string]string, setup func(*run)) string {
		t.Helper()
		web := machine("web")
		web.Volumes = []vagrantfile.Volume{{Name: "app", Kind: kind, Files: files, Line: 4}}
		p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
		if setup != nil {
			setup(p)
		}
		res := p.do("up")
		if res.code == 0 {
			t.Fatalf("%v was taken:\n%s", files, res.out)
		}
		return res.out + res.errOut
	}
	contains(t, "a secret-like key", try("config", map[string]string{"db_password": "x"}, func(p *run) { write(p, "x", "pw") }), "files db_password", "looks like a secret's")
	contains(t, "a key ending in .key", try("config", map[string]string{"tls.key": "x"}, func(p *run) { write(p, "x", "k") }), "files tls.key")
	contains(t, "a path that leaves the project", try("config", map[string]string{"a": "../outside"}, nil), "files a", "must be inside the project")
	contains(t, "an absolute path", try("config", map[string]string{"a": "/etc/passwd"}, nil), "files a", "must be inside the project")
	contains(t, "a file that is not there", try("config", map[string]string{"a": "nope"}, nil), "files a", "can't be read")
	contains(t, "a file that is too big", try("config", map[string]string{"big": "big"}, func(p *run) { write(p, "big", strings.Repeat("x", api.MaxVolumeFileBytes+1)) }), "files big", "at most")
	contains(t, "a secret volume with files", try("secret", map[string]string{"a": "a"}, func(p *run) { write(p, "a", "x") }), "files", "secret")
	contains(t, "a bad key", try("config", map[string]string{".hidden": "a"}, func(p *run) { write(p, "a", "x") }), "files .hidden", "starts with a dot")
	contains(t, "a key that is a path", try("config", map[string]string{"dir/a": "a"}, func(p *run) { write(p, "a", "x") }), "files dir/a", `contains "/"`)
	contains(t, "a Windows device name", try("config", map[string]string{"aux.txt": "a"}, func(p *run) { write(p, "a", "x") }), "files aux.txt", "Windows device AUX")
	contains(t, "two keys that differ in case", try("config", map[string]string{"App.yml": "a", "app.yml": "a"}, func(p *run) { write(p, "a", "x") }), "apart from case")
	contains(t, "a name too long", try("config", map[string]string{strings.Repeat("あ", 86): "a"}, func(p *run) { write(p, "a", "x") }), "258 bytes")
	contains(t, "a secret-like Japanese key", try("config", map[string]string{"パスワード.txt": "a"}, func(p *run) { write(p, "a", "x") }), "looks like a secret's")
	// A link out of the project is followed and refused.
	contains(t, "a link out of the project", try("config", map[string]string{"l": "link"}, func(p *run) {
		outside := filepath.Join(t.TempDir(), "o")
		_ = os.WriteFile(outside, []byte("o"), 0o644)
		if err := os.Symlink(outside, filepath.Join(p.dir, "link")); err != nil {
			t.Skip("no symlinks")
		}
	}), "files l", "leaves the project")
}

// `wei volume file` and the secret options: a value is never on a command line, and never shown.
func TestVolumeFileCommands(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	cfgFile := filepath.Join(p.dir, "app.yml")
	if err := os.WriteFile(cfgFile, []byte("a: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.must("volume", "create", "app", "--kind", "config", "--member", "web", "--file", "app.yml="+cfgFile)
	res := p.must("volume", "file", "list", "app")
	contains(t, "the files", res.out, "app.yml", "1 file(s)")
	res = p.must("volume", "file", "show", "app", "app.yml")
	if res.out != "a: 1\n" {
		t.Errorf("show: %q", res.out)
	}
	p.must("volume", "file", "set", "app", "other", "--text", "x")
	p.must("volume", "file", "rm", "app", "other")
	// A name in Japanese with a space and parentheses; typed decomposed (as a Mac does) it is the same file.
	const jp = "レコーディング (2).m4a"
	p.must("volume", "file", "set", "app", "e\u0301cole "+jp, "--text", "j")
	contains(t, "the list", p.must("volume", "file", "list", "app").out, "\u00e9cole "+jp, "2 file(s)")
	if got := p.must("volume", "file", "show", "app", "\u00e9cole "+jp).out; got != "j" {
		t.Errorf("show of a name typed in NFC: %q", got)
	}
	p.must("volume", "file", "rm", "app", "e\u0301cole "+jp)
	for _, k := range []string{"a/b", ".x", "x ", "con", "a:b", "evil\u202etxt"} {
		if bad := p.do("volume", "file", "set", "app", k, "--text", "x"); bad.code == 0 {
			t.Errorf("the name %q was taken", k)
		}
	}
	if bad := p.do("volume", "file", "rm", "app", "other"); bad.code == 0 {
		t.Errorf("removing a file that is not there")
	}
	contains(t, "the volume", p.must("volume", "show", "app").out, "config", "1 file(s)")

	const planted = "PLANTED-s3cr3t-4417"
	p.stdin = planted
	p.must("volume", "create", "pw", "--kind", "secret", "--member", "web", "--secret-stdin", "token")
	p.stdin = ""
	for _, args := range [][]string{{"volume", "file", "list", "pw"}, {"volume", "show", "pw"}, {"volume", "file", "show", "pw", "token"}} {
		res := p.do(args...)
		if strings.Contains(res.out+res.errOut, planted) {
			t.Fatalf("%v showed the value:\n%s", args, res.out+res.errOut)
		}
	}
	contains(t, "show of a secret", p.do("volume", "file", "show", "pw", "token").errOut+p.do("volume", "file", "show", "pw", "token").out, "never shown")
	bad := p.do("volume", "file", "set", "pw", "token", "--text", planted)
	if bad.code == 0 || strings.Contains(bad.out+bad.errOut, planted) {
		t.Fatalf("a secret on the command line: %d %s", bad.code, bad.out+bad.errOut)
	}
	contains(t, "the refusal", bad.out+bad.errOut, "command line")
	p.stdin = planted + "-2"
	p.must("volume", "file", "set", "pw", "token", "--stdin")
	if bad := p.do("volume", "create", "x", "--kind", "config", "--secret-stdin", "k"); bad.code == 0 {
		t.Errorf("--secret-stdin for a config volume")
	}
	if bad := p.do("volume", "create", "y", "--kind", "secret", "--file", "k="+cfgFile); bad.code == 0 {
		t.Errorf("--file for a secret volume")
	}
}

// A `config.volume` of the whole Vagrantfile is a volume for the machines it names, by name or pattern; one that names none is a volume
// nobody is a member of, and what a machine's own line says is added to it.
func TestAnEnvironmentLevelVolumeNamesItsMembers(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web, worker, db := machine("web"), machine("worker-1"), machine("db")
	cfg := &vagrantfile.Config{Machines: []vagrantfile.Machine{web, worker, db}, Volumes: []vagrantfile.Volume{
		{Name: "data", Size: 64 << 20, Path: "/srv/data", Access: "ro", Members: []string{"web", "worker-*"}, Line: 3},
		{Name: "spare", Line: 4},
	}}
	p := r.project(cfg)
	p.must("up")
	env := envNameOf(t, p)
	vs, err := r.cl.Volumes(context.Background(), env)
	if err != nil || len(vs) != 2 {
		t.Fatalf("%+v %v", vs, err)
	}
	for _, v := range vs {
		switch v.Name {
		case "data":
			if len(v.Members) != 2 || v.Members[0].Machine != "web" || v.Members[1].Machine != "worker-*" || v.Members[1].Access != api.VolumeRO || v.Members[1].Path != "/srv/data" || v.Source != "vagrantfile" {
				t.Errorf("data: %+v", v)
			}
		case "spare":
			if len(v.Members) != 0 {
				t.Errorf("spare: %+v", v)
			}
		}
	}
	// A machine that is named by a pattern and names the volume too: both lines make one volume; they must agree on its size.
	db.Volumes = []vagrantfile.Volume{{Name: "data", Size: 64 << 20, Line: 9}}
	both := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, worker, db}, Volumes: cfg.Volumes[:1]})
	both.must("up")
	db.Volumes = []vagrantfile.Volume{{Name: "data", Size: 128 << 20, Line: 9}}
	bad := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, worker, db}, Volumes: cfg.Volumes[:1]})
	if res := bad.do("up"); res.code == 0 || !strings.Contains(res.out+res.errOut, "every line that names a volume must say the same size") {
		t.Fatalf("%d %s %s", res.code, res.out, res.errOut)
	}
	// What is not a pattern is refused naming the setting.
	worse := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}, Volumes: []vagrantfile.Volume{{Name: "x", Members: []string{"w/../e", "web"}, Line: 5}}})
	if res := worse.do("up"); res.code == 0 || !strings.Contains(res.out+res.errOut, "config.volume x members") {
		t.Fatalf("%d %s %s", res.code, res.out, res.errOut)
	}
}

// `env remove` asks what becomes of the volumes (or takes it as an option when there is no terminal), refuses while a machine exists, and
// a kept volume is listed and deleted by the environment's name.
func TestEnvRemoveSaysWhatBecomesOfTheVolumes(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	if res := p.do("env", "remove", env); res.code == 0 || !strings.Contains(res.out+res.errOut, "web") {
		t.Fatalf("a machine exists: %d %s %s", res.code, res.out, res.errOut)
	}
	// (The volumes of an environment go with its last machine, so this one is made after it.)
	p.must("destroy", "-f")
	p.must("volume", "create", "data", "--size", "64MiB")
	// The machines are gone and there is no terminal: the choice is an option, and both together are refused.
	if res := p.do("env", "remove", env); res.code == 0 || !strings.Contains(res.out+res.errOut, "--keep-volumes or --delete-volumes") {
		t.Fatalf("no choice: %d %s %s", res.code, res.out, res.errOut)
	}
	if res := p.do("env", "remove", env, "--keep-volumes", "--delete-volumes"); res.code == 0 {
		t.Fatalf("both choices: %s", res.out)
	}
	if vs, _ := r.cl.Volumes(context.Background(), env); len(vs) != 1 {
		t.Fatalf("a refused removal changed the volumes: %+v", vs)
	}
	res := p.must("env", "remove", env, "--keep-volumes")
	contains(t, "removed", res.out, "removed", "egress rules", "kept")
	res = p.must("volume", "list", "--env", env)
	contains(t, "kept volumes", res.out, "data", "shared")
	p.must("volume", "delete", "data", "--env", env)
	res = p.must("volume", "list", "--env", env)
	contains(t, "none left", res.out, "No volumes")
}

func TestEnvRemoveCanDeleteTheVolumesAndNeedsNoOptionWithoutAny(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	p.must("destroy", "-f")
	p.must("env", "remove", env)
	p.must("up")
	p.must("destroy", "-f")
	p.must("volume", "create", "data", "--size", "64MiB")
	p.must("env", "remove", env, "--delete-volumes")
	if vs, err := r.cl.Volumes(context.Background(), env); err == nil && len(vs) != 0 {
		t.Fatalf("%+v", vs)
	}
}

// `wei volume resize` and `wei volume snapshot ...`: a shared volume is resized and snapshotted, a config volume is snapshotted and restored,
// and what can't be done is refused with the reason.
func TestVolumeResizeAndSnapshotCommands(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	p.must("volume", "create", "data", "--size", "64MiB")
	res := p.must("volume", "resize", "data", "128MiB")
	contains(t, "the resize", res.out, "128.0 MiB")
	if bad := p.do("volume", "resize", "data", "lots"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "size") {
		t.Errorf("a size that is not one: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	if bad := p.do("volume", "resize", "nosuch", "1GiB"); bad.code == 0 {
		t.Errorf("a volume that is not there was resized")
	}
	res = p.must("volume", "snapshot", "list", "data")
	contains(t, "no snapshots", res.out, "no snapshots")
	p.must("volume", "snapshot", "save", "data", "clean")
	res = p.must("volume", "snapshot", "list", "data")
	contains(t, "the snapshot", res.out, "clean")
	if bad := p.do("volume", "snapshot", "save", "data", "clean"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "already") {
		t.Errorf("the same name twice: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	if bad := p.do("volume", "snapshot", "save", "data", "bad name"); bad.code == 0 {
		t.Errorf("a bad name was taken")
	}
	res = p.must("volume", "snapshot", "restore", "data", "clean")
	contains(t, "the restore", res.out, "back to snapshot clean")
	p.must("volume", "snapshot", "delete", "data", "clean")
	if bad := p.do("volume", "snapshot", "delete", "data", "clean"); bad.code == 0 {
		t.Errorf("a snapshot deleted twice")
	}

	// A config volume's snapshot lists its files; a secret volume has none.
	p.must("volume", "create", "app", "--kind", "config")
	p.must("volume", "file", "set", "app", "k", "--text", "v")
	p.must("volume", "snapshot", "save", "app", "one")
	res = p.must("volume", "snapshot", "list", "app")
	contains(t, "the config snapshot", res.out, "one", "1 file(s)")
	p.must("volume", "create", "tok", "--kind", "secret")
	bad := p.do("volume", "snapshot", "save", "tok", "x")
	if bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "secret volume") {
		t.Errorf("a snapshot of a secret volume: %d %s %s", bad.code, bad.out, bad.errOut)
	}
}

// `wei volume export` writes an archive (to a file that does not exist, or to standard output) and `wei volume import` makes a volume from
// one; a secret volume is not exported, an archive that is not one is refused, and a half-written file is not left.
func TestVolumeExportAndImportCommands(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	p.must("volume", "create", "data", "--size", "64MiB")
	p.must("volume", "snapshot", "save", "data", "one")
	p.must("volume", "create", "app", "--kind", "config", "--file", "k="+filepath.Join(p.dir, "Vagrantfile"))
	p.must("volume", "create", "tok", "--kind", "secret")

	res := p.must("volume", "export", "data")
	contains(t, "the export", res.out, "written to", "wei-volume-"+env+"-data.tar.gz")
	file := filepath.Join(p.dir, "wei-volume-"+env+"-data.tar.gz")
	raw, err := os.ReadFile(file)
	if err != nil || len(raw) < 20 || raw[0] != 0x1f {
		t.Fatalf("the archive: %v (%d bytes)", err, len(raw))
	}
	if bad := p.do("volume", "export", "data"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "exists") {
		t.Errorf("an export over a file: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	res = p.must("volume", "import", "wei-volume-"+env+"-data.tar.gz", "--name", "copy")
	contains(t, "the import", res.out, "Volume copy made", "1 snapshot", "no members")
	contains(t, "its snapshot", p.must("volume", "snapshot", "list", "copy").out, "one")
	if bad := p.do("volume", "import", "wei-volume-"+env+"-data.tar.gz", "--name", "copy"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "--name") {
		t.Errorf("an import of a name in use: %d %s %s", bad.code, bad.out, bad.errOut)
	}

	// Standard output and standard input.
	res = p.must("volume", "export", "app", "-")
	if len(res.out) < 20 || res.out[0] != 0x1f {
		t.Fatalf("export to standard output: %q", res.out)
	}
	p.stdin = res.out
	res = p.must("volume", "import", "-", "--name", "app2")
	contains(t, "the import of a config volume", res.out, "Volume app2 made", "config")
	p.stdin = ""

	// What is refused.
	bad := p.do("volume", "export", "tok")
	if bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "secret volume") {
		t.Errorf("export of a secret volume: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	if _, err := os.Stat(filepath.Join(p.dir, "wei-volume-"+env+"-tok.tar.gz")); err == nil {
		t.Errorf("a refused export left a file")
	}
	if err := os.WriteFile(filepath.Join(p.dir, "notes.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if bad := p.do("volume", "import", "notes.txt"); bad.code == 0 || !strings.Contains(bad.out+bad.errOut, "archive") {
		t.Errorf("import of a text file: %d %s %s", bad.code, bad.out, bad.errOut)
	}
	if bad := p.do("volume", "import", "nosuch.tar.gz"); bad.code == 0 {
		t.Errorf("import of a file that is not there")
	}
	p.tty = true
	if bad := p.do("volume", "import", "-"); bad.code == 0 {
		t.Errorf("import from a terminal")
	}
	p.tty = false
}

// slowVolumePasses keeps the volume service from removing a person's volume of an environment that has no machine, while a test that
// holds such an environment is still running (the fake engine's passes come every 300 ms, and two in a row find it empty; a loaded
// computer takes longer than that between two commands).
func slowVolumePasses(o *daemon.Options) { o.VolumesEvery = time.Hour }

// The data of a plugin is deleted with the environment whatever is answered: `env remove` says so, asks only about the person's volumes, and
// refuses --keep-volumes when the plugin's data is all there is to keep.
func TestEnvRemoveDeletesThePluginsDataAndAsksOnlyAboutTheirVolumes(t *testing.T) {
	t.Parallel()
	r := startRigWith(t, slowVolumePasses)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	p.must("plugin", "enable", "certs", "--yes", "--env", env)
	p.must("destroy", "-f")
	ctx := context.Background()
	names := func() []string {
		vs, err := r.cl.Volumes(ctx, env)
		if err != nil {
			return nil
		}
		var out []string
		for _, v := range vs {
			out = append(out, string(v.Name))
		}
		return out
	}
	if got := names(); len(got) != 1 || got[0] != "wei-plugin-certs" {
		t.Fatalf("the plugin's data after the last destroy: %v", got)
	}
	// Nothing of theirs to keep: refused, naming the plugin; nothing is removed.
	res := p.do("env", "remove", env, "--keep-volumes")
	if res.code == 0 || !strings.Contains(res.out+res.errOut, "certs") || !strings.Contains(res.out+res.errOut, "--keep-volumes") {
		t.Fatalf("keep: %d %s %s", res.code, res.out, res.errOut)
	}
	if got := names(); len(got) != 1 {
		t.Fatalf("a refusal removed the data: %v", got)
	}
	// With theirs next to it, the question is about theirs; keep leaves theirs and deletes the plugin's.
	p.must("volume", "create", "data", "--size", "64MiB")
	if res := p.do("env", "remove", env); res.code == 0 || !strings.Contains(res.out+res.errOut, "--keep-volumes or --delete-volumes") {
		t.Fatalf("no choice: %d %s %s", res.code, res.out, res.errOut)
	}
	res = p.must("env", "remove", env, "--keep-volumes")
	contains(t, "removed", res.out, "removed", "kept", "data of the plugin certs was deleted")
	if got := names(); len(got) != 1 || got[0] != "data" {
		t.Fatalf("kept: %v", got)
	}
	p.must("volume", "delete", "data", "--env", env)
	// With the plugin's data alone there is nothing to answer.
	p.must("up")
	env = envNameOf(t, p)
	p.must("plugin", "enable", "certs", "--yes", "--env", env)
	p.must("destroy", "-f")
	res = p.must("env", "remove", env)
	contains(t, "removed", res.out, "removed", "data of the plugin certs was deleted")
	if got := names(); len(got) != 0 {
		t.Fatalf("the plugin's data stayed: %v", got)
	}
}

// `global-status --prune` keeps a person's volumes and, as it always did, sends no word when there is none of theirs: a plugin's data is deleted
// with the environment, and the daemon refuses a keep that has nothing to keep (this is the test that fails when prune says keep regardless).
func TestPruneDeletesThePluginsDataAndKeepsThePersonsVolumes(t *testing.T) {
	t.Parallel()
	r := startRigWith(t, slowVolumePasses)
	other := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	other.must("up") // an environment that stays: the prune runs from its folder
	ctx := context.Background()
	gone := func(withVolume bool) string {
		p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
		p.must("up")
		env := envNameOf(t, p)
		p.must("plugin", "enable", "certs", "--yes", "--env", env)
		p.must("destroy", "-f")
		if withVolume {
			p.must("volume", "create", "data", "--size", "64MiB")
		}
		if err := os.RemoveAll(p.dir); err != nil {
			t.Fatal(err)
		}
		return env
	}
	onlyPlugin, both := gone(false), gone(true)
	res := other.must("global-status", "--prune")
	if strings.Contains(res.errOut, "couldn't forget") {
		t.Fatalf("prune: %s %s", res.out, res.errOut)
	}
	contains(t, "prune", res.out+res.errOut, "Forgot the project "+onlyPlugin, "Forgot the project "+both, "data of the plugin certs was deleted")
	if vs, err := r.cl.Volumes(ctx, onlyPlugin); err == nil && len(vs) != 0 {
		t.Errorf("the plugin's data stayed: %+v", vs)
	}
	vs, err := r.cl.Volumes(ctx, both)
	if err != nil || len(vs) != 1 || vs[0].Name != "data" {
		t.Errorf("the person's volume is kept and the plugin's is not: %+v %v", vs, err)
	}
}
