package machine

import (
	"strings"
	"testing"

	provapi "github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

var windowsProps = map[string]string{"os": "windows", "requirements.cdrom_agent": "true", "requirements.secureboot": "false"}

func TestTraitsOfProps(t *testing.T) {
	got := TraitsOfProps(windowsProps)
	if got.OS != agentapi.OSWindows || !got.CDROMAgent || !got.NoSecureBoot {
		t.Errorf("%+v", got)
	}
	// The same answer from an instance's own configuration, where Incus copies them.
	cfg := map[string]string{"image.os": "Windows Server 2025", "image.requirements.cdrom_agent": "TRUE", "image.requirements.secureboot": "False"}
	if got := TraitsOfConfig(cfg); got.OS != agentapi.OSWindows || !got.CDROMAgent || !got.NoSecureBoot {
		t.Errorf("%+v", got)
	}
	if got := TraitsOfProps(map[string]string{"os": "Debian", "requirements.secureboot": "true"}); got.OS != agentapi.OSLinux || got.CDROMAgent || got.NoSecureBoot {
		t.Errorf("%+v", got)
	}
}

func TestBuildAddsWhatTheImageNeeds(t *testing.T) {
	spec := baseSpec()
	spec.Type = provapi.MachineVM
	b, err := Build(BuildInput{Env: "shop", Spec: spec, RootPool: "local", SSHHostIP: "127.0.0.1", Image: TraitsOfProps(windowsProps)})
	if err != nil {
		t.Fatal(err)
	}
	if d := b.Devices[DevAgent]; d["type"] != "disk" || d["source"] != "agent:config" || len(d) != 2 {
		t.Errorf("agent device %v", b.Devices)
	}
	if b.Config["security.secureboot"] != "false" {
		t.Errorf("secureboot %q", b.Config["security.secureboot"])
	}
	// The agent device is ours (provision- prefix): a merge replaces it, and
	// drops it when the image no longer needs it.
	cfg, dev := Merge(b.Config, b.Devices, Built{Config: map[string]string{}, Devices: map[string]map[string]string{}})
	if _, has := dev[DevAgent]; has {
		t.Errorf("stale agent device kept: %v", dev)
	}
	_ = cfg

	// The user's own secure boot setting stays.
	spec.IncusConfig = map[string]string{"security.secureboot": "true"}
	b, err = Build(BuildInput{Env: "shop", Spec: spec, RootPool: "local", SSHHostIP: "127.0.0.1", Image: TraitsOfProps(windowsProps)})
	if err != nil {
		t.Fatal(err)
	}
	if b.Config["security.secureboot"] != "true" {
		t.Errorf("the user's setting was overwritten: %q", b.Config["security.secureboot"])
	}

	// Containers and plain images get nothing of it.
	b, _ = Build(BuildInput{Env: "shop", Spec: baseSpec(), RootPool: "local", SSHHostIP: "127.0.0.1", Image: TraitsOfProps(windowsProps)})
	if _, has := b.Devices[DevAgent]; has || b.Config["security.secureboot"] != "" {
		t.Errorf("a container got VM settings: %v %v", b.Devices, b.Config)
	}
}

func TestCheckSpecFor(t *testing.T) {
	sh := func(interp string) provapi.ProvisionerSpec {
		p := provapi.NewShellProvisioner("s", "x")
		p.Interpreter = interp
		return provapi.ProvisionerSpec{Shell: &p}
	}
	file := func(dest string) provapi.ProvisionerSpec {
		return provapi.ProvisionerSpec{File: &provapi.FileProvisioner{Type: provapi.ProvFile, Name: "f", Destination: provapi.GuestPath(dest)}}
	}
	cases := []struct {
		name string
		os   agentapi.GuestOS
		mut  func(*provapi.MachineSpec)
		want string // "" = accepted
	}{
		{"linux plain", agentapi.OSLinux, func(*provapi.MachineSpec) {}, ""},
		{"linux interpreter", agentapi.OSLinux, func(m *provapi.MachineSpec) { m.Provisioners = []provapi.ProvisionerSpec{sh("cmd")} }, "provisioners/0/interpreter"},
		{"linux drive path", agentapi.OSLinux, func(m *provapi.MachineSpec) { m.Provisioners = []provapi.ProvisionerSpec{sh(""), file("C:/x")} }, "provisioners/1/destination"},
		{"linux drive folder", agentapi.OSLinux, func(m *provapi.MachineSpec) {
			m.SyncedFolders = []provapi.SyncedFolder{{Host: "/h", Guest: `C:\x`}}
		}, "synced_folders/0/guest"},
		{"optional folder on linux", agentapi.OSLinux, func(m *provapi.MachineSpec) {
			m.SyncedFolders = []provapi.SyncedFolder{{Host: "/h", Guest: "/x", Optional: true}}
		}, "synced_folders/0/optional"},
		{"windows vm", agentapi.OSWindows, func(m *provapi.MachineSpec) {
			m.Type = provapi.MachineVM
			m.Provisioners = []provapi.ProvisionerSpec{sh("cmd"), file("C:/x"), file("/x")}
		}, ""},
		{"windows container", agentapi.OSWindows, func(*provapi.MachineSpec) {}, "type"},
		{"windows keys", agentapi.OSWindows, func(m *provapi.MachineSpec) {
			m.Type = provapi.MachineVM
			m.SSH.AuthorizedKeys = []string{"ssh-ed25519 AAAA"}
		}, "ssh.authorized_keys"},
		{"windows alone", agentapi.OSWindows, func(m *provapi.MachineSpec) {
			m.Type = provapi.MachineVM
			m.Egress = &provapi.EgressSpec{Isolation: provapi.IsolationAlone}
		}, ""},
		{"windows peers", agentapi.OSWindows, func(m *provapi.MachineSpec) {
			m.Type = provapi.MachineVM
			m.Egress = &provapi.EgressSpec{Isolation: provapi.IsolationPeers}
		}, ""},
		{"windows proxy", agentapi.OSWindows, func(m *provapi.MachineSpec) {
			m.Type = provapi.MachineVM
			m.Egress = &provapi.EgressSpec{Isolation: provapi.IsolationAlone, Via: provapi.EgressProxy}
		}, ""},
		{"windows transparent", agentapi.OSWindows, func(m *provapi.MachineSpec) {
			m.Type = provapi.MachineVM
			m.Egress = &provapi.EgressSpec{Isolation: provapi.IsolationPeers, Via: provapi.EgressTransparent}
		}, ""},
		{"linux proxy", agentapi.OSLinux, func(m *provapi.MachineSpec) {
			m.Egress = &provapi.EgressSpec{Isolation: provapi.IsolationAlone, Via: provapi.EgressProxy}
		}, ""},
		{"windows ansible", agentapi.OSWindows, func(m *provapi.MachineSpec) {
			m.Type = provapi.MachineVM
			m.Provisioners = []provapi.ProvisionerSpec{{Ansible: &provapi.AnsibleLocalProvisioner{Type: provapi.ProvAnsibleLocal, Name: "a", Playbook: "p.yml"}}}
		}, "provisioners/0"},
	}
	for _, c := range cases {
		spec := baseSpec()
		c.mut(&spec)
		err := CheckSpecFor(spec, c.os)
		if (c.want == "") != (err == nil) || (err != nil && !strings.HasPrefix(err.Error(), c.want)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// A folder of a Windows machine is planned with no path of Incus's agent and a
// mount point in Windows form; a path that means nothing there is refused,
// naming the field.
func TestPlanFoldersForWindows(t *testing.T) {
	spec := baseSpec()
	spec.SyncedFolders = []provapi.SyncedFolder{{Host: "/h", Guest: "c:/Data/", ReadOnly: true, Optional: true}, {Host: "/g", Guest: `Z:\`}}
	f, err := PlanFoldersFor(spec, agentapi.OSWindows)
	if err != nil || len(f) != 2 {
		t.Fatalf("%v %v", f, err)
	}
	if f[0].Guest != "/wei/provision-folder-0" || f[0].Mount != `C:\Data` || f[0].MountPoint() != `C:\Data` || !f[0].ReadOnly || !f[0].Optional || f[1].Optional ||
		f[0].Tag() != "incus_provision-folder-0" || f[1].Mount != "Z:" || f[1].Tag() != "incus_provision-folder-1" {
		t.Errorf("%+v", f)
	}
	for guest, want := range map[string]string{
		"/vagrant": "synced_folders/0/guest", "/data": "synced_folders/0/guest", `\\srv\share`: "synced_folders/0/guest",
		"C:data": "synced_folders/0/guest", `C:\..\x`: "synced_folders/0/guest", `C:\a\NUL`: "synced_folders/0/guest",
		`C:\x*`: "synced_folders/0/guest", `C:\Windows`: "synced_folders/0/guest", `C:\`: "synced_folders/0/guest",
	} {
		s := baseSpec()
		s.SyncedFolders = []provapi.SyncedFolder{{Host: "/h", Guest: provapi.GuestPath(guest)}}
		if _, err := PlanFoldersFor(s, agentapi.OSWindows); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%q: %v", guest, err)
		}
	}
	dup := baseSpec()
	dup.SyncedFolders = []provapi.SyncedFolder{{Host: "/h", Guest: "C:/a"}, {Host: "/g", Guest: `c:\A\`}}
	if _, err := PlanFoldersFor(dup, agentapi.OSWindows); err == nil || !strings.HasPrefix(err.Error(), "synced_folders/1/guest") {
		t.Errorf("two folders in one place: %v", err)
	}
	own := baseSpec()
	own.SyncedFolders = []provapi.SyncedFolder{{Host: "/h", Guest: "C:/a", Owner: "vagrant"}}
	if _, err := PlanFoldersFor(own, agentapi.OSWindows); err == nil || !strings.HasPrefix(err.Error(), "synced_folders/0/owner") {
		t.Errorf("%v", err)
	}
	if f, err := PlanFoldersFor(baseSpec(), agentapi.OSWindows); err != nil || len(f) != 0 {
		t.Errorf("%v %v", f, err)
	}
	spec.SyncedFolders = []provapi.SyncedFolder{{Host: "/h", Guest: "/data"}}
	if f, err := PlanFoldersFor(spec, agentapi.OSLinux); err != nil || len(f) != 1 || f[0].MountPoint() != "/data" {
		t.Errorf("%v %v", f, err)
	}
}

// security.agent.metrics is a default for a Windows machine: it is set where the
// instance has none (a machine made before, or by hand), and a value that is
// there, a person's, is kept. The spec's own incus_config is never overridden.
func TestAWindowsMachinesAgentMetricsIsADefaultAndNotAnOverride(t *testing.T) {
	win := ImageTraits{OS: agentapi.OSWindows}
	mk := func(spec provapi.MachineSpec, t ImageTraits) Built {
		b := Built{Config: map[string]string{}, Devices: map[string]map[string]string{}}
		applyTraits(&b, spec, t)
		return b
	}
	vm := baseSpec()
	vm.Type = provapi.MachineVM
	b := mk(vm, win)
	if b.Config[KeyAgentMetrics] != "false" {
		t.Fatalf("%v", b.Config)
	}
	for _, c := range []struct {
		have map[string]string
		want string
	}{
		{map[string]string{}, "false"},
		{map[string]string{KeyAgentMetrics: "true"}, "true"},
		{map[string]string{KeyAgentMetrics: "false"}, "false"},
	} {
		cfg, _ := Merge(c.have, nil, b)
		if cfg[KeyAgentMetrics] != c.want {
			t.Errorf("%v: %q, want %q", c.have, cfg[KeyAgentMetrics], c.want)
		}
	}
	// What the spec says is the spec's, as before.
	own := vm
	own.IncusConfig = map[string]string{KeyAgentMetrics: "true"}
	if b := mk(own, win); b.Config[KeyAgentMetrics] != "" || b.Defaults[KeyAgentMetrics] {
		t.Errorf("the spec's own value: %v %v", b.Config, b.Defaults)
	}
	// Only Windows.
	if b := mk(vm, ImageTraits{OS: agentapi.OSLinux}); b.Config[KeyAgentMetrics] != "" {
		t.Errorf("%v", b.Config)
	}
}

// A Linux path on a Windows box says what to do: the CLI kept /vagrant because the
// Vagrantfile didn't say config.vm.guest = :windows.
func TestWindowsBoxWithLinuxFolderPathNamesConfigVMGuest(t *testing.T) {
	s := baseSpec()
	s.SyncedFolders = []provapi.SyncedFolder{{Host: "/h", Guest: "/vagrant"}}
	_, err := PlanFoldersFor(s, agentapi.OSWindows)
	if err == nil || !strings.HasPrefix(err.Error(), "synced_folders/0/guest") || !strings.Contains(err.Error(), "config.vm.guest = :windows") {
		t.Errorf("%v", err)
	}
}
