package vagrantcli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/mruby"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// These tests run real Vagrantfiles through the real loader, the CLI and the daemon with the fake
// engine. The loader uses the built-in Ruby (or the computer's, with WEI_RUBY=host), so
// they are skipped only where neither exists: a race-detector build with no Ruby installed.
// test/vagrantcli/run.sh runs them in containers, with several Rubies and with none.

func needRuby(t *testing.T) {
	t.Helper()
	if os.Getenv(vagrantfile.EnvInterpreter) == "host" {
		if _, err := exec.LookPath("ruby"); err != nil {
			t.Skip("WEI_RUBY=host, and there is no ruby in PATH")
		}
		return
	}
	if !mruby.Available {
		if _, err := exec.LookPath("ruby"); err != nil {
			t.Skip("no built-in Ruby in this build (race detector) and no ruby in PATH; run test/vagrantcli/run.sh")
		}
	}
}

// realProject writes a Vagrantfile and returns a runner that evaluates it.
func (r *rig) realProject(t *testing.T, text string, files map[string]string) *run {
	t.Helper()
	needRuby(t)
	p := r.project(nil)
	if err := os.WriteFile(filepath.Join(p.dir, "Vagrantfile"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		path := filepath.Join(p.dir, name)
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p.loadFn = vagrantfile.Load
	return p
}

func TestRealVagrantfileUpStatusDestroy(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.realProject(t, `
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.hostname = "shop"
  config.vm.provider "incus" do |i|
    i.cpus = 2
    i.memory = "1GB"
  end
  config.vm.provision "shell", name: "greet", inline: "echo hello-$GREETING", env: { "GREETING" => "world" }
  config.vm.provision "shell", path: "scripts/setup.sh", args: ["a b", "c"]
  config.vm.define "web", primary: true do |web|
    web.vm.network "forwarded_port", guest: 80, host: 8082
  end
  config.vm.define "db", autostart: false do |db|
    db.vm.provision "shell", inline: "echo db-only"
  end
end
`, map[string]string{"scripts/setup.sh": "#!/bin/sh\necho setting-up\n"})
	up := p.must("up")
	contains(t, "up", up.out, "Bringing machine 'web' up", "env GREETING=world", "echo setting-up")
	lacks(t, "up", up.out, "db-only", "Bringing machine 'db'")
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Machines) != 2 || spec.Machines[0].CPUs != 2 || spec.Machines[0].MemoryMiB != 1024 || spec.Machines[0].Hostname != "shop" {
		t.Errorf("spec: %+v", spec.Machines[0])
	}
	sh := spec.Machines[0].Provisioners[1].Shell
	if sh == nil || sh.Name != "shell-1" || strings.Join(sh.Args, "|") != "a b|c" {
		t.Errorf("second provisioner: %+v", sh)
	}
	contains(t, "port", p.must("port").out, "80")
	p.must("up", "db")
	contains(t, "db", p.must("status").out, "db")
	p.must("destroy", "-f")
	contains(t, "gone", p.must("status").out, "not created")
}

func TestRealVagrantfileProblemsAreListedWithLines(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.realProject(t, `Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.network "public_network"
  config.vm.provision "puppet", manifest_file: "x.pp"
  config.vm.synced_folder ".", "/vagrant", type: "smb"
end
`, nil)
	res := p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d\n%s", res.code, res.out)
	}
	contains(t, "problems", res.errOut, "Vagrantfile:3", "public_network", "Vagrantfile:4", "puppet")
	lacks(t, "no machine", res.out, "Bringing")
	envs, _ := r.cl.ListEnvironments(context.Background())
	if len(envs) != 0 {
		t.Errorf("sent something: %+v", envs)
	}
}

func TestRealVagrantfileErrorsAndOutput(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.realProject(t, "puts 'evaluating'\nVagrant.configure('2') do |c|\n  raise 'boom'\nend\n", nil)
	res := p.do("up")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "error", res.errOut, "Vagrantfile:3", "boom")
	// the Vagrantfile's own output stays off stdout for commands whose stdout is data
	p2 := r.realProject(t, "puts 'evaluating'\nVagrant.configure('2') do |c|\n  c.vm.box = 'images:debian/13/cloud'\nend\n", nil)
	p2.must("up")
	cfg := p2.must("ssh-config")
	lacks(t, "ssh-config stdout", cfg.out, "evaluating")
	mr := p2.must("status", "--machine-readable")
	lacks(t, "MR stdout", mr.out, "evaluating")
	contains(t, "MR stderr", mr.errOut, "evaluating")
	// a syntax error
	p3 := r.realProject(t, "Vagrant.configure('2') do |c|\n  c.vm.box = \n", nil)
	res = p3.do("validate")
	if res.code != 1 {
		t.Fatalf("exit %d", res.code)
	}
	contains(t, "syntax", res.errOut, "syntax")
}

func TestRealVagrantfileSensitiveAndTriggers(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.realProject(t, `
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vagrant.sensitive = ["s3cr3t-value"]
  config.vm.provision "shell", inline: "echo token=s3cr3t-value"
  config.trigger.before :up do |t|
    t.name = "outer"
    t.run = { inline: "echo outer-ran >> order.txt" }
  end
  config.vm.define "web" do |web|
    web.trigger.after :up do |t|
      t.name = "own"
      t.run = { inline: "echo own-ran >> order.txt" }
    end
  end
  if Vagrant.has_plugin?("vagrant-vbguest")
    config.vbguest.auto_update = true
  end
end
`, nil)
	up := p.must("up")
	lacks(t, "output", up.out+up.errOut, "s3cr3t-value")
	contains(t, "output", up.out, api.RedactedValue)
	if got := string(mustRead(t, filepath.Join(p.dir, "order.txt"))); got != "outer-ran\nown-ran\n" {
		t.Errorf("triggers ran as %q", got)
	}
}

func TestRealVagrantfileOrderedProvisionersAndAnsible(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.realProject(t, `
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.provision "shell", name: "one", inline: "echo ONE"
  config.vm.provision "ansible", name: "site", playbook: "site.yml"
  config.vm.provision "shell", name: "three", inline: "echo THREE"
  config.vm.provision "shell", name: "zero", inline: "echo ZERO", before: "one"
end
`, map[string]string{"site.yml": "- hosts: all\n"})
	p.tweak = fakeBin(t, map[string]string{"ansible-playbook": `echo ANSIBLE-RAN`})
	up := p.must("up")
	indexOfAll(t, up.out, "echo ZERO", "echo ONE", "ANSIBLE-RAN", "echo THREE")
}

func TestRealInitTemplateIsReadByTheLoader(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	for _, args := range [][]string{{"init"}, {"init", "-m", "images:ubuntu/24.04/cloud"}, {"init", "--box-version", "1.2", "mine/box", "https://example.com/x.box"}} {
		p := r.realProject(t, "", nil)
		os.Remove(filepath.Join(p.dir, "Vagrantfile"))
		p.must(args...)
		res := p.must("validate")
		contains(t, strings.Join(args, " "), res.out, "is valid")
		lacks(t, "warnings", res.errOut, "Warning")
	}
	// and the commented lines of the default template work when uncommented
	p := r.realProject(t, "", nil)
	os.Remove(filepath.Join(p.dir, "Vagrantfile"))
	p.must("init")
	text := string(mustRead(t, filepath.Join(p.dir, "Vagrantfile")))
	text = strings.NewReplacer("# incus.", "incus.", "# config.vm.hostname", "config.vm.hostname", "# config.vm.network", "config.vm.network").Replace(text)
	if err := os.WriteFile(filepath.Join(p.dir, "Vagrantfile"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	p.must("up")
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if m := spec.Machines[0]; m.CPUs != 2 || m.MemoryMiB != 2048 || m.DiskGiB != 20 || m.Hostname != "dev" || m.IncusConfig["security.nesting"] != "true" {
		t.Errorf("the template's settings didn't arrive: %+v", m)
	}
}

func TestRealVagrantfileManySettings(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.realProject(t, `
ports = [8101, 8102]
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.ssh.username = "dev"
  config.ssh.forward_agent = true
  config.vm.provider "incus" do |i|
    i.type = "vm"
    i.disk = 30
    i.config = { "security.nesting" => "true" }
  end
  ports.each_with_index do |port, n|
    config.vm.define "node#{n}" do |node|
      node.vm.hostname = "node#{n}.test"
      node.vm.network "forwarded_port", guest: 80, host: port
      node.vm.network "private_network", ip: "192.168.50.#{10 + n}"
      node.vm.synced_folder "data", "/srv/data", create: true
      node.vm.provision "file", source: "payload", destination: "/tmp/payload"
    end
  end
end
`, map[string]string{"payload/a.txt": "a"})
	p.must("up")
	spec, err := r.cl.GetEnvironmentSpec(context.Background(), envNameOf(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Machines) != 2 {
		t.Fatalf("%d machines", len(spec.Machines))
	}
	m := spec.Machines[1]
	if m.Type != api.MachineVM || m.DiskGiB != 30 || m.Hostname != "node1.test" || m.SSH.User != "dev" || !m.SSH.ForwardAgent {
		t.Errorf("machine: %+v", m)
	}
	if len(m.Networks) != 2 || len(m.SyncedFolders) == 0 || len(m.Provisioners) != 1 || m.Provisioners[0].File == nil {
		t.Errorf("machine: %+v", m)
	}
	if _, err := os.Stat(filepath.Join(p.dir, "data")); err != nil && !os.IsNotExist(err) {
		t.Error(err)
	}
	contains(t, "ports", p.must("port", "node1").out, "8102")
}
