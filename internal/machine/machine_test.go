package machine

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	provapi "github.com/moriyoshi/wei/api"
)

func TestInstanceNameIsValidStableAndDistinct(t *testing.T) {
	cases := [][2]string{
		{"shop", "web"}, {"Shop", "Web"}, {"shop", "web.db"}, {"shop", "web_db"}, {"shop", "web-db"},
		{"9lives", "7up"}, {"a.b", "c"}, {"a", "b.c"}, {"_x_", "..y.."}, {strings.Repeat("e", 63), strings.Repeat("m", 63)},
		{"----", "----"}, {"é", "ü"}, {"my.project", "default"},
	}
	seen := map[string][2]string{}
	for _, c := range cases {
		n := InstanceName(c[0], c[1])
		if !ValidInstanceName(n) {
			t.Errorf("InstanceName(%q,%q) = %q is not a valid Incus name", c[0], c[1], n)
		}
		if len(n) > 63 {
			t.Errorf("%q is %d characters", n, len(n))
		}
		if n != InstanceName(c[0], c[1]) {
			t.Errorf("not stable for %v", c)
		}
		if prev, dup := seen[n]; dup {
			t.Errorf("%v and %v collide on %q", prev, c, n)
		}
		seen[n] = c
	}
	// Names that fold to the same text still differ.
	if InstanceName("a", "web.db") == InstanceName("a", "web_db") {
		t.Error("web.db and web_db collide")
	}
}

func TestValidInstanceName(t *testing.T) {
	for n, want := range map[string]bool{"a": true, "a-b": true, "A1": true, "": false, "1a": false, "-a": false, "a-": false, "a.b": false, "a_b": false, strings.Repeat("a", 64): false, strings.Repeat("a", 63): true} {
		if got := ValidInstanceName(n); got != want {
			t.Errorf("ValidInstanceName(%q) = %v", n, got)
		}
	}
}

func TestIdentityRequiresEveryMarker(t *testing.T) {
	name := InstanceName("shop", "web")
	good := map[string]string{KeyManaged: "true", KeyEnv: "shop", KeyMachine: "web"}
	if e, m, ok := Identity(good, name); !ok || e != "shop" || m != "web" {
		t.Fatalf("good identity rejected: %v %v %v", e, m, ok)
	}
	for desc, cfg := range map[string]map[string]string{
		"no managed":    {KeyEnv: "shop", KeyMachine: "web"},
		"no env":        {KeyManaged: "true", KeyMachine: "web"},
		"no machine":    {KeyManaged: "true", KeyEnv: "shop"},
		"managed false": {KeyManaged: "false", KeyEnv: "shop", KeyMachine: "web"},
		"other pair":    {KeyManaged: "true", KeyEnv: "shop", KeyMachine: "db"},
	} {
		if _, _, ok := Identity(cfg, name); ok {
			t.Errorf("%s: accepted", desc)
		}
	}
	// An instance copied from ours under a new name carries our keys but not our name.
	if _, _, ok := Identity(good, "copy-of-web"); ok {
		t.Error("a renamed copy is treated as ours")
	}
}

func TestGuestHostname(t *testing.T) {
	for _, c := range []struct{ spec, machine, want string }{
		{"box.example.com", "web", "box.example.com"}, {"", "web", "web"}, {"", "Web_1", "web-1"}, {"", "..", ""},
	} {
		if got := GuestHostname(c.spec, c.machine); got != c.want {
			t.Errorf("GuestHostname(%q,%q) = %q, want %q", c.spec, c.machine, got, c.want)
		}
	}
}

func plan(t *testing.T, reqs []PortRequest, inUse func(string, int, string) bool, reserved ...int) ([]PlannedPort, error) {
	t.Helper()
	return PlanPorts(reqs, PortProbe{InUse: inUse, Reserved: func(_ string, p int, _ string) bool {
		for _, r := range reserved {
			if r == p {
				return true
			}
		}
		return false
	}})
}

func TestPlanPorts(t *testing.T) {
	req := func(guest, host int, auto bool) PortRequest {
		return PortRequest{Guest: guest, Host: host, HostIP: "127.0.0.1", Protocol: "tcp", AutoCorrect: auto}
	}
	free := func(string, int, string) bool { return false }

	p, err := plan(t, []PortRequest{req(80, 8080, false)}, free)
	if err != nil || p[0].Host != 8080 || p[0].Corrected {
		t.Fatalf("free port: %+v %v", p, err)
	}

	busy := func(_ string, port int, _ string) bool { return port == 8080 || port == 8081 }
	if _, err := plan(t, []PortRequest{req(80, 8080, false)}, busy); err == nil || !strings.Contains(err.Error(), "8080") || !strings.Contains(err.Error(), "auto_correct") {
		t.Fatalf("taken port without auto_correct: %v", err)
	}
	p, err = plan(t, []PortRequest{req(80, 8080, true)}, busy)
	if err != nil || p[0].Host != 8082 || !p[0].Corrected || p[0].Requested != 8080 {
		t.Fatalf("auto_correct: %+v %v", p, err)
	}

	// Two requests for the same port: the second moves.
	p, err = plan(t, []PortRequest{req(80, 9000, true), req(81, 9000, true)}, free)
	if err != nil || p[0].Host != 9000 || p[1].Host != 9001 {
		t.Fatalf("same port twice: %+v %v", p, err)
	}
	// ...or fails when it may not.
	if _, err := plan(t, []PortRequest{req(80, 9000, false), req(81, 9000, false)}, free); err == nil {
		t.Fatal("duplicate accepted")
	}
	// The UI and the Incus API port can't be claimed.
	if _, err := plan(t, []PortRequest{req(80, 8460, false)}, free, 8460, 8443); err == nil {
		t.Fatal("reserved port accepted")
	}
	p, err = plan(t, []PortRequest{req(80, 8443, true)}, free, 8460, 8443)
	if err != nil || p[0].Host != 8444 {
		t.Fatalf("reserved port with auto_correct: %+v %v", p, err)
	}
	// Exhaustion is an error, not a loop.
	if _, err := plan(t, []PortRequest{req(80, 65535, true)}, func(string, int, string) bool { return true }); err == nil {
		t.Fatal("exhausted range accepted")
	}
}

func TestHostProbeSeesRealListeners(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no loopback:", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	probe := HostProbe(nil)
	if !probe.InUse("127.0.0.1", port, "tcp") {
		t.Error("a bound port is reported free")
	}
	l.Close()
	if probe.InUse("127.0.0.1", port, "tcp") {
		t.Error("a released port is reported busy")
	}
}

func TestBridgeNameIsShortAndDeterministic(t *testing.T) {
	a := netip.MustParsePrefix("192.168.56.0/24")
	if BridgeName(a) != BridgeName(netip.MustParsePrefix("192.168.56.77/24")) {
		t.Error("the same subnet gives different bridges")
	}
	if BridgeName(a) == BridgeName(netip.MustParsePrefix("192.168.57.0/24")) {
		t.Error("different subnets share a bridge")
	}
	if len(BridgeName(a)) > 15 {
		t.Errorf("%q exceeds the interface name limit", BridgeName(a))
	}
}

func TestPlanNICs(t *testing.T) {
	nics, err := PlanNICs("shop-web-1234", []PrivateRequest{
		{IP: "192.168.56.10", Prefix: 24, AutoConfig: true}, {Prefix: 24, AutoConfig: true}, {IP: "10.0.0.5", Prefix: 16},
	})
	if err != nil {
		t.Fatal(err)
	}
	if nics[0].Subnet.String() != "192.168.56.0/24" || nics[0].IP.String() != "192.168.56.10" {
		t.Errorf("fixed: %+v", nics[0])
	}
	if nics[1].Subnet.String() != "172.28.128.0/24" || nics[1].IP.IsValid() {
		t.Errorf("dhcp: %+v", nics[1])
	}
	if nics[2].Subnet.String() != "10.0.0.0/16" || nics[2].AutoConfig {
		t.Errorf("no autoconfig: %+v", nics[2])
	}
	seen := map[string]bool{}
	for _, n := range nics {
		if !strings.HasPrefix(n.MAC, "00:16:3e:") || seen[n.MAC] {
			t.Errorf("bad or repeated MAC %q", n.MAC)
		}
		seen[n.MAC] = true
	}
	again, _ := PlanNICs("shop-web-1234", []PrivateRequest{{IP: "192.168.56.10", Prefix: 24}})
	if again[0].MAC != nics[0].MAC {
		t.Error("MAC is not stable")
	}
	if _, err := PlanNICs("x", []PrivateRequest{{IP: "not-an-ip", Prefix: 24}}); err == nil {
		t.Error("bad IP accepted")
	}
}

func TestGatewayAvoidsMachineAddresses(t *testing.T) {
	sn := netip.MustParsePrefix("192.168.56.0/24")
	gw, err := GatewayFor(sn, nil)
	if err != nil || gw.String() != "192.168.56.1/24" {
		t.Fatalf("%v %v", gw, err)
	}
	gw, _ = GatewayFor(sn, []netip.Addr{netip.MustParseAddr("192.168.56.1")})
	if gw.String() != "192.168.56.254/24" {
		t.Errorf("gateway = %v", gw)
	}
	if _, err := GatewayFor(netip.MustParsePrefix("10.0.0.0/30"), []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.0.2")}); err == nil {
		t.Error("no room for a gateway but no error")
	}
}

func TestCheckSubnetOverlap(t *testing.T) {
	routes := []HostRoute{
		{Dest: netip.MustParsePrefix("0.0.0.0/0"), Link: "eth0"},
		{Dest: netip.MustParsePrefix("172.17.0.0/16"), Link: "docker0"},
		{Dest: netip.MustParsePrefix("192.168.56.0/24"), Link: BridgeName(netip.MustParsePrefix("192.168.56.0/24"))},
	}
	ours := func(l string) bool { return strings.HasPrefix(l, "prv") }
	if err := CheckSubnet(netip.MustParsePrefix("192.168.56.0/24"), routes, ours); err != nil {
		t.Errorf("sharing our own bridge refused: %v", err)
	}
	if err := CheckSubnet(netip.MustParsePrefix("172.0.0.0/8"), routes, ours); err == nil || !strings.Contains(err.Error(), "docker0") {
		t.Errorf("overlap with docker0 not reported: %v", err)
	}
	if err := CheckSubnet(netip.MustParsePrefix("172.17.5.0/24"), routes, ours); err == nil {
		t.Error("subnet inside a host route accepted")
	}
	if err := CheckSubnet(netip.MustParsePrefix("192.168.99.0/24"), routes, ours); err != nil {
		t.Errorf("free subnet refused: %v", err)
	}
}

func TestBridgeConfig(t *testing.T) {
	sn := netip.MustParsePrefix("192.168.56.0/24")
	gw, _ := GatewayFor(sn, nil)
	cfg := BridgeConfig(Bridge{Name: BridgeName(sn), Subnet: sn, Gateway: gw})
	if cfg["ipv4.address"] != "192.168.56.1/24" || cfg["ipv4.nat"] != "false" || cfg[KeyManaged] != "true" {
		t.Errorf("%v", cfg)
	}
	if !IsOurBridge(cfg, BridgeName(sn)) || IsOurBridge(cfg, "incusbr0") || IsOurBridge(map[string]string{"ipv4.address": "x"}, BridgeName(sn)) {
		t.Error("IsOurBridge")
	}
}

func TestIDMap(t *testing.T) {
	if got := IDMap(1000, 1001, 1002, 1003); got != "uid 1000 1002\ngid 1001 1003" {
		t.Errorf("%q", got)
	}
}

func TestPlanFolders(t *testing.T) {
	spec := provapi.NewMachineSpec("web", "images:debian/13")
	spec.SyncedFolders = []provapi.SyncedFolder{{Host: "/home/u/proj/", Guest: "/vagrant/", ReadOnly: true}, {Host: "/data", Guest: "/data", Owner: "vagrant", Group: "vagrant"}}
	f, err := PlanFolders(spec)
	if err != nil || f[0].Host != "/home/u/proj" || f[0].Guest != "/vagrant" || !f[0].ReadOnly || f[1].Device != DevFolder+"1" {
		t.Fatalf("%+v %v", f, err)
	}
	spec.SyncedFolders[1].Owner = "root"
	if _, err := PlanFolders(spec); err == nil || !strings.Contains(err.Error(), "owner") {
		t.Errorf("foreign owner: %v", err)
	}
}

func TestPrepareHostFolder(t *testing.T) {
	dir := t.TempDir()
	owner := provapi.Owner{UID: os.Getuid(), GID: os.Getgid()}
	if err := PrepareHostFolder(provapi.SyncedFolder{Host: provapi.HostPath(dir)}, owner); err != nil {
		t.Errorf("existing dir: %v", err)
	}
	file := filepath.Join(dir, "f")
	os.WriteFile(file, nil, 0o600)
	if err := PrepareHostFolder(provapi.SyncedFolder{Host: provapi.HostPath(file), Create: true}, owner); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("file: %v", err)
	}
	missing := filepath.Join(dir, "a", "b")
	if err := PrepareHostFolder(provapi.SyncedFolder{Host: provapi.HostPath(missing)}, owner); err == nil || !strings.Contains(err.Error(), "create: true") {
		t.Errorf("missing without create: %v", err)
	}
	if err := PrepareHostFolder(provapi.SyncedFolder{Host: provapi.HostPath(missing), Create: true}, owner); err != nil {
		t.Errorf("create: %v", err)
	}
	if st, err := os.Stat(missing); err != nil || !st.IsDir() {
		t.Errorf("not created: %v", err)
	}
}

func baseSpec() provapi.MachineSpec {
	s := provapi.NewMachineSpec("web", "images:debian/13/cloud")
	s.CPUs, s.MemoryMiB, s.DiskGiB = 2, 1024, 20
	s.IncusConfig = map[string]string{"security.nesting": "true"}
	return s
}

func TestBuildContainer(t *testing.T) {
	spec := baseSpec()
	spec.SyncedFolders = []provapi.SyncedFolder{{Host: "/h", Guest: "/vagrant"}}
	in := BuildInput{
		Env: "shop", Spec: spec, Owner: provapi.Owner{UID: 1000, GID: 1001}, RootPool: "local",
		Ports:   []PlannedPort{{Guest: 80, Host: 8080, HostIP: "127.0.0.1", Protocol: "tcp", Requested: 8080}},
		Folders: []FolderPlan{{Device: DevFolder + "0", Host: "/h", Guest: "/vagrant"}},
		Guest:   &GuestRecord{Name: "vagrant", UID: 1002, GID: 1003},
		SSH:     SSHRecord{HostPort: 2222, GuestPort: 22}, SSHHostIP: "127.0.0.1",
	}
	b, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	c := b.Config
	for k, want := range map[string]string{
		"limits.cpu": "2", "limits.memory": "1024MiB", "boot.autostart": "false", "security.nesting": "true",
		"raw.idmap": "uid 1000 1002\ngid 1001 1003", KeyManaged: "true", KeyEnv: "shop", KeyMachine: "web", KeyOwner: "1000:1001",
	} {
		if c[k] != want {
			t.Errorf("config[%s] = %q, want %q", k, c[k], want)
		}
	}
	if c["migration.stateful"] != "" {
		t.Error("container got migration.stateful")
	}
	if got := b.Devices["root"]; got["pool"] != "local" || got["size"] != "20GiB" || got["path"] != "/" {
		t.Errorf("root = %v", got)
	}
	port := b.Devices[DevPort+"0"]
	if port["type"] != "proxy" || port["listen"] != "tcp:127.0.0.1:8080" || port["connect"] != "tcp:127.0.0.1:80" || port["bind"] != "host" || port["nat"] != "" {
		t.Errorf("port device = %v", port)
	}
	if ssh := b.Devices[DevSSH]; ssh["listen"] != "tcp:127.0.0.1:2222" || ssh["connect"] != "tcp:127.0.0.1:22" {
		t.Errorf("ssh device = %v", ssh)
	}
	if d := b.Devices[DevFolder+"0"]; d["type"] != "disk" || d["source"] != "/h" || d["path"] != "/vagrant" {
		t.Errorf("folder = %v", d)
	}
	var recs []PortRecord
	if !Decode(c, KeyPorts, &recs) || len(recs) != 1 || recs[0].Host != 8080 {
		t.Errorf("ports record = %q", c[KeyPorts])
	}
}

func TestBuildStatefulVM(t *testing.T) {
	for _, mem := range []int{0, 512, 4096} {
		spec := baseSpec()
		spec.Type = provapi.MachineVM
		spec.DiskGiB, spec.MemoryMiB = 0, mem
		b, err := Build(BuildInput{Env: "shop", Spec: spec, RootPool: "local", SSHHostIP: "127.0.0.1"})
		if err != nil {
			t.Fatal(err)
		}
		if b.Config["migration.stateful"] != "true" {
			t.Errorf("memory %d: a VM without folders can save its memory, but migration.stateful is %q", mem, b.Config["migration.stateful"])
		}
		want := mem
		if mem == 0 {
			want = 1024 // Incus's default VM memory
		}
		var got int
		if _, err := fmt.Sscanf(b.Devices["root"]["size.state"], "%dMiB", &got); err != nil || got < want {
			t.Errorf("memory %d: size.state = %q, want at least %dMiB", mem, b.Devices["root"]["size.state"], want)
		}
	}
	// With a folder it isn't stateful, so no state volume either.
	spec := baseSpec()
	spec.Type = provapi.MachineVM
	b, err := Build(BuildInput{Env: "shop", Spec: spec, RootPool: "local", Folders: []FolderPlan{{Device: DevFolder + "0", Host: "/h", Guest: "/v"}}})
	if err != nil {
		t.Fatal(err)
	}
	if b.Config["migration.stateful"] != "" || b.Devices["root"]["size.state"] != "" {
		t.Errorf("stateful settings on a VM with folders: %v %v", b.Config["migration.stateful"], b.Devices["root"])
	}
}

func TestBuildVM(t *testing.T) {
	spec := baseSpec()
	spec.Type = provapi.MachineVM
	spec.DiskGiB = 0
	b, err := Build(BuildInput{
		Env: "shop", Spec: spec, Ports: []PlannedPort{{Guest: 80, Host: 8080, HostIP: "127.0.0.1", Protocol: "tcp"}},
		NICs:    []NICPlan{{Device: DevNet + "0", IfName: "eth1", Bridge: "prvabc", MAC: "00:16:3e:01:02:03", IP: netip.MustParseAddr("192.168.56.10"), AutoConfig: true}},
		Folders: []FolderPlan{{Device: DevFolder + "0", Host: "/h", Guest: "/vagrant", ReadOnly: true}},
		Guest:   &GuestRecord{UID: 1, GID: 1}, Owner: provapi.Owner{UID: 1000, GID: 1000}, SSH: SSHRecord{HostPort: 2222, GuestPort: 22}, SSHHostIP: "127.0.0.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Incus refuses a stateful VM that has a host-path disk, and this VM has
	// a synced folder: it is suspended by freezing.
	if b.Config["migration.stateful"] != "" {
		t.Error("a VM with synced folders got migration.stateful, which Incus rejects")
	}
	if b.Config["raw.idmap"] != "" {
		t.Error("VM got raw.idmap")
	}
	for name, d := range b.Devices {
		if d["type"] == "proxy" {
			t.Errorf("VM got a proxy device %s: the daemon forwards VM ports", name)
		}
	}
	if _, has := b.Devices["root"]; has {
		t.Error("no pool and no size, yet a root device was set")
	}
	nic := b.Devices[DevNet+"0"]
	if nic["network"] != "prvabc" || nic["hwaddr"] != "00:16:3e:01:02:03" || nic["ipv4.address"] != "192.168.56.10" || nic["name"] != "" {
		t.Errorf("nic = %v", nic)
	}
	if b.Devices[DevFolder+"0"]["readonly"] != "true" {
		t.Error("read-only folder lost")
	}
}

func TestBuildRefusesReservedKeys(t *testing.T) {
	for _, k := range []string{"raw.idmap", "limits.cpu", "limits.memory", "boot.autostart", "migration.stateful", "user.wei.managed", "volatile.base_image"} {
		spec := baseSpec()
		spec.IncusConfig = map[string]string{k: "x"}
		if _, err := Build(BuildInput{Env: "e", Spec: spec}); err == nil {
			t.Errorf("%s accepted", k)
		}
	}
}

func TestDiskSizeNeedsPool(t *testing.T) {
	spec := baseSpec()
	if _, err := Build(BuildInput{Env: "e", Spec: spec}); err == nil {
		t.Error("disk_gib without a pool accepted")
	}
}

func TestMergeKeepsForeignThingsAndDropsStaleOnes(t *testing.T) {
	spec := baseSpec()
	first, _ := Build(BuildInput{Env: "e", Spec: spec, RootPool: "local"})
	cfg, dev := Merge(map[string]string{"user.mine": "1", "limits.cpu": "9"}, map[string]map[string]string{
		"eth0": {"type": "nic"}, "usbdev": {"type": "usb"},
	}, first)
	if cfg["user.mine"] != "1" || dev["eth0"] == nil || dev["usbdev"] == nil {
		t.Fatalf("foreign entries lost: %v %v", cfg, dev)
	}
	if cfg["limits.cpu"] != "2" || cfg["security.nesting"] != "true" || dev["root"]["size"] != "20GiB" {
		t.Fatalf("managed entries not applied: %v %v", cfg, dev)
	}

	// The next spec has no incus_config, no cpu limit, no disk size and no ports.
	next := baseSpec()
	next.IncusConfig, next.CPUs, next.DiskGiB = nil, 0, 0
	second, _ := Build(BuildInput{Env: "e", Spec: next})
	cfg2, dev2 := Merge(cfg, dev, second)
	if _, has := cfg2["security.nesting"]; has {
		t.Error("stale incus_config key kept")
	}
	if _, has := cfg2["limits.cpu"]; has {
		t.Error("stale cpu limit kept")
	}
	if _, has := dev2["root"]; has {
		t.Error("our root device kept after the spec dropped the size")
	}
	if cfg2["user.mine"] != "1" || dev2["usbdev"] == nil || dev2["eth0"] == nil {
		t.Error("foreign entries lost on second merge")
	}
}

func TestMergeNeverTouchesAForeignRootDevice(t *testing.T) {
	spec := baseSpec()
	spec.DiskGiB = 0
	b, _ := Build(BuildInput{Env: "e", Spec: spec})
	_, dev := Merge(map[string]string{}, map[string]map[string]string{"root": {"type": "disk", "pool": "theirs", "path": "/"}}, b)
	if dev["root"]["pool"] != "theirs" {
		t.Error("a root device we didn't create was replaced")
	}
}

func TestSpecHashIgnoresProvisioners(t *testing.T) {
	o := provapi.Owner{UID: 1, GID: 1}
	a := baseSpec()
	b := baseSpec()
	sh := provapi.NewShellProvisioner("p", "echo hi")
	b.Provisioners = []provapi.ProvisionerSpec{{Shell: &sh}}
	b.Autostart = false
	// A proposal for certificates is no part of what the machine is made of.
	b.Certificates = &provapi.CertificatesSpec{Names: []string{"api"}}
	// So is an ask for Funnel: it is held until a person allows it, and asking changes nothing about the machine.
	b.Tailnet = &provapi.TailnetSpec{Funnel: []provapi.TailnetFunnelSpec{{PublicPort: 443, MachinePort: 8080}}}
	if SpecHash(a, o) != SpecHash(b, o) {
		t.Error("provisioners, the certificates request or the Funnel ask changed the infrastructure hash")
	}
	b.MemoryMiB++
	if SpecHash(a, o) == SpecHash(b, o) {
		t.Error("memory change not detected")
	}
	if SpecHash(a, o) == SpecHash(a, provapi.Owner{UID: 2, GID: 1}) {
		t.Error("owner change not detected")
	}
}

var _ = api.InstanceTypeVM

func TestHostRoutesReadsTheRealHost(t *testing.T) {
	routes, err := HostRoutes()
	if err != nil {
		t.Fatal(err)
	}
	// Loopback is always there, and every entry is a valid IPv4 prefix.
	var lo bool
	for _, r := range routes {
		if !r.Dest.IsValid() || !r.Dest.Addr().Is4() {
			t.Errorf("bad route %+v", r)
		}
		lo = lo || r.Dest.Contains(netip.MustParseAddr("127.0.0.1"))
	}
	if !lo {
		t.Errorf("no loopback in %v", routes)
	}
}

func TestMergeKeepsARawIDMapItDidNotWrite(t *testing.T) {
	own := IDMap(1000, 1000, 1001, 1001)
	for _, tc := range []struct {
		name  string
		cur   map[string]string
		built map[string]string
		want  string
	}{
		{"someone else's mapping, none wanted", map[string]string{"raw.idmap": "uid 5 6"}, map[string]string{"raw.idmap": "", KeyIDMap: ""}, "uid 5 6"},
		{"ours, none wanted any more", map[string]string{"raw.idmap": own, KeyIDMap: own}, map[string]string{"raw.idmap": "", KeyIDMap: ""}, ""},
		{"ours, a new one wanted", map[string]string{"raw.idmap": own, KeyIDMap: own}, map[string]string{"raw.idmap": "uid 1 2", KeyIDMap: "uid 1 2"}, "uid 1 2"},
		{"someone edited ours", map[string]string{"raw.idmap": "uid 7 8", KeyIDMap: own}, map[string]string{"raw.idmap": "", KeyIDMap: ""}, "uid 7 8"},
	} {
		cfg, _ := Merge(tc.cur, nil, Built{Config: tc.built})
		if cfg["raw.idmap"] != tc.want {
			t.Errorf("%s: raw.idmap = %q, want %q", tc.name, cfg["raw.idmap"], tc.want)
		}
	}
}

// A container whose ids aren't mapped (privileged, possibly by a profile) gets
// no raw.idmap, which would do nothing there; a VM never does either.
func TestIDsUnmappedAndRawIDMap(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  provapi.MachineType
		cfg  map[string]string
		want bool
	}{
		{"container", provapi.MachineContainer, nil, false},
		{"explicitly unprivileged", provapi.MachineContainer, map[string]string{"security.privileged": "false"}, false},
		{"privileged", provapi.MachineContainer, map[string]string{"security.privileged": "true"}, true},
		{"privileged, spelled differently", provapi.MachineContainer, map[string]string{"security.privileged": " Yes"}, true},
		{"vm", provapi.MachineVM, nil, true},
	} {
		if got := IDsUnmapped(tc.typ, tc.cfg); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	spec := baseSpec()
	spec.SyncedFolders = []provapi.SyncedFolder{{Host: "/h", Guest: "/vagrant"}}
	in := BuildInput{
		Env: "shop", Spec: spec, Owner: provapi.Owner{UID: 1000, GID: 1000}, RootPool: "local",
		Folders: []FolderPlan{{Device: DevFolder + "0", Host: "/h", Guest: "/vagrant"}},
		Guest:   &GuestRecord{Name: "vagrant", UID: 1000, GID: 1000}, SSH: SSHRecord{HostPort: 2222, GuestPort: 22}, SSHHostIP: "127.0.0.1",
	}
	if b, err := Build(in); err != nil || b.Config["raw.idmap"] == "" {
		t.Fatalf("mapped container: %v %q", err, b.Config["raw.idmap"])
	}
	in.Unmapped = true
	if b, err := Build(in); err != nil || b.Config["raw.idmap"] != "" || b.Config[KeyIDMap] != "" {
		t.Errorf("privileged container: %v %q", err, b.Config["raw.idmap"])
	}
}
