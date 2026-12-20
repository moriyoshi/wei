package system

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lxc/incus-os/incus-osd/api"
	incusapi "github.com/lxc/incus/v7/shared/api"
)

// fakeRunner records calls and answers from a table keyed by "name arg arg".
type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
	out   map[string]string
	err   map[string]error
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string{name}, args...))
	key := strings.Join(append([]string{name}, args...), " ")
	for k, v := range f.out {
		if strings.HasPrefix(key, k) {
			return []byte(v), f.err[k]
		}
	}
	return nil, f.err[key]
}

type fakeNet struct {
	ifs      []net.Interface
	addrs    map[string][]net.Addr
	listErr  error
	addrsErr map[string]error
}

func (f fakeNet) Interfaces() ([]net.Interface, error) { return f.ifs, f.listErr }
func (f fakeNet) Addrs(i net.Interface) ([]net.Addr, error) {
	if err := f.addrsErr[i.Name]; err != nil {
		return nil, err
	}
	return f.addrs[i.Name], nil
}

func cidr(s string) net.Addr {
	ip, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	n.IP = ip
	return n
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestParseOSRelease(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want OSRelease
	}{
		{"debian", "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"13\"\nID=debian\n",
			OSRelease{ID: "debian", Name: "Debian GNU/Linux", PrettyName: "Debian GNU/Linux 13 (trixie)", Version: "13"}},
		{"single quotes and comments", "# c\nNAME='Ubuntu'\nVERSION='24.04 LTS'\nID=ubuntu\n\nbroken line\n",
			OSRelease{ID: "ubuntu", Name: "Ubuntu", Version: "24.04 LTS"}},
		{"build id fallback", "ID=arch\nBUILD_ID=rolling\n", OSRelease{ID: "arch", Name: "arch", Version: "rolling"}},
		{"escaped quote", `NAME="A \"b\" c"` + "\n", OSRelease{Name: `A "b" c`}},
		{"empty", "", OSRelease{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseOSRelease(tt.in)
			got.Raw = nil
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestEnvironment(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "etc/os-release", "NAME=\"Debian GNU/Linux\"\nVERSION_ID=\"13\"\nID=debian\n")
	writeFile(t, root, "etc/machine-id", "abcdef\n")
	writeFile(t, root, "proc/sys/kernel/hostname", "box\n")
	writeFile(t, root, "proc/sys/kernel/osrelease", "6.6.87.2-microsoft-standard-WSL2\n")
	writeFile(t, root, "proc/uptime", "1234.56 4321.00\n")
	tests := []struct {
		name  string
		state string
		err   error
		ready bool
	}{
		{"running", "running\n", nil, true},
		{"degraded exits non-zero but is ready", "degraded\n", errors.New("exit 1"), true},
		{"starting", "starting\n", errors.New("exit 1"), false},
		{"systemctl missing", "", errors.New("not found"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeRunner{out: map[string]string{"systemctl": tt.state}, err: map[string]error{"systemctl": tt.err}}
			e := New(Options{Root: root, Runner: r, Version: "1.2"}).Environment(context.Background())
			want := Environment{Hostname: "box", MachineID: "abcdef", OSName: "Debian GNU/Linux", OSVersion: "13",
				Kernel: "6.6.87.2-microsoft-standard-WSL2", Uptime: 1234, SystemIsReady: tt.ready, Product: "wei 1.2"}
			if e != want {
				t.Fatalf("got %+v\nwant %+v", e, want)
			}
			if got := r.calls[0]; !reflect.DeepEqual(got, []string{"systemctl", "is-system-running"}) {
				t.Fatalf("command = %v", got)
			}
		})
	}
}

func TestEnvironmentWithNothingReadable(t *testing.T) {
	e := New(Options{Root: t.TempDir(), Runner: &fakeRunner{}}).Environment(context.Background())
	if e.OSName != "Linux" || e.Uptime != -1 || e.SystemIsReady {
		t.Fatalf("got %+v", e)
	}
}

func TestParseRoutes(t *testing.T) {
	in := `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0100A8C0	0003	0	0	0	00000000	0	0	0
eth0	0000A8C0	00000000	0001	0	0	0	00FFFFFF	0	0	0
docker0	000011AC	00000000	0001	0	0	0	0000FFFF	0	0	0
eth1	0000FEA9	00000000	0000	0	0	0	0000FFFF	0	0	0
bad	zz	00000000	0001	0	0	0	00FFFFFF	0	0	0
short	1
`
	got := parseRoutes(strings.NewReader(in))
	var s []string
	for _, r := range got {
		s = append(s, fmt.Sprintf("%s %s via %s", r.iface, r.dest, r.via))
	}
	want := []string{"eth0 0.0.0.0/0 via 192.168.0.1", "eth0 192.168.0.0/24 via invalid IP", "docker0 172.17.0.0/16 via invalid IP"}
	if !reflect.DeepEqual(s, want) {
		t.Fatalf("got %q\nwant %q", s, want)
	}
}

const routeFile = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0100A8C0	0003	0	0	0	00000000	0	0	0
eth0	0000A8C0	00000000	0001	0	0	0	00FFFFFF	0	0	0
`

func fakeHostNet(t *testing.T) (*Host, string) {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, "proc/net/route", routeFile)
	writeFile(t, root, "proc/sys/kernel/hostname", "box\n")
	writeFile(t, root, "etc/timezone", "Europe/Zurich\n")
	writeFile(t, root, "etc/resolv.conf", "nameserver 10.255.255.254\nsearch lan example.org\n")
	writeFile(t, root, "sys/class/net/eth0/operstate", "up\n")
	writeFile(t, root, "sys/class/net/eth0/statistics/rx_bytes", "1000\n")
	writeFile(t, root, "sys/class/net/eth0/statistics/tx_errors", "2\n")
	writeFile(t, root, "sys/class/net/eth0/speed", "10000\n")
	writeFile(t, root, "sys/class/net/incusbr0/bridge/stp_state", "0\n")
	writeFile(t, root, "sys/class/net/incusbr0/operstate", "down\n")
	n := fakeNet{
		ifs: []net.Interface{
			{Name: "lo", MTU: 65536, Flags: net.FlagUp | net.FlagLoopback},
			{Name: "eth0", MTU: 1500, HardwareAddr: net.HardwareAddr{0, 0x15, 0x5d, 1, 2, 3}, Flags: net.FlagUp},
			{Name: "incusbr0", MTU: 1500, Flags: net.FlagUp},
			{Name: "veth1234", MTU: 1500, Flags: net.FlagUp},
		},
		addrs: map[string][]net.Addr{
			"lo":       {cidr("127.0.0.1/8")},
			"eth0":     {cidr("192.168.0.5/24"), cidr("fe80::1/64")},
			"incusbr0": {cidr("10.4.5.1/24")},
		},
	}
	return New(Options{Root: root, Net: n, Runner: &fakeRunner{}}), root
}

func TestNetwork(t *testing.T) {
	h, _ := fakeHostNet(t)
	n := h.Network()
	if n.Config == nil || n.Config.DNS.Hostname != "box" || n.Config.Time.Timezone != "Europe/Zurich" ||
		!reflect.DeepEqual(n.Config.DNS.Nameservers, []string{"10.255.255.254"}) {
		t.Fatalf("config = %+v %+v %+v", n.Config, n.Config.DNS, n.Config.Time)
	}
	eth := n.State.Interfaces["eth0"]
	if eth.State != "up" || eth.Hwaddr != "00:15:5d:01:02:03" || eth.MTU != 1500 || eth.Speed != "10000Mbit/s" ||
		eth.Stats.RXBytes != 1000 || eth.Stats.TXErrors != 2 || eth.Type != "interface" {
		t.Fatalf("eth0 = %+v", eth)
	}
	if !reflect.DeepEqual(eth.Addresses, []string{"192.168.0.5", "fe80::1"}) {
		t.Fatalf("addresses = %v (no prefix lengths: incusd parses them as IPs)", eth.Addresses)
	}
	if !reflect.DeepEqual(eth.Roles, []string{"instances", "management"}) {
		t.Fatalf("roles = %v", eth.Roles)
	}
	if want := []api.SystemNetworkRoute{{To: "default", Via: "192.168.0.1"}, {To: "192.168.0.0/24"}}; !reflect.DeepEqual(eth.Routes, want) {
		t.Fatalf("routes = %+v", eth.Routes)
	}
	if lo := n.State.Interfaces["lo"]; lo.Type != "loopback" || len(lo.Roles) != 0 || lo.State != "up" {
		t.Fatalf("lo = %+v", lo)
	}
	if br := n.State.Interfaces["incusbr0"]; br.Type != "bridge" || br.State != "down" {
		t.Fatalf("incusbr0 = %+v", br)
	}
	if v := n.State.Interfaces["veth1234"]; len(v.Roles) != 0 {
		t.Fatalf("veth got roles: %v", v.Roles)
	}
	// What incusd does with it:
	if got := n.State.GetInterfaceNamesByRole("instances"); !slices.Contains(got, "eth0") || !slices.Contains(got, "incusbr0") || slices.Contains(got, "lo") {
		t.Fatalf("instances = %v", got)
	}
	if ip := n.State.GetInterfaceAddressByRole("management"); ip == nil || ip.String() != "fe80::1" && ip.String() != "192.168.0.5" {
		t.Fatalf("management address = %v", ip)
	}
}

// system/network must never fail: incusd gives up on `incus network list`
// otherwise.
func TestNetworkNeverFails(t *testing.T) {
	tests := []struct {
		name  string
		mod   func(*fakeNet)
		files bool
		check func(t *testing.T, n api.SystemNetwork)
	}{
		{"interfaces can't be listed", func(f *fakeNet) { f.listErr = errors.New("netlink: permission denied") }, true,
			func(t *testing.T, n api.SystemNetwork) {
				if n.State.Interfaces == nil || len(n.State.Interfaces) != 0 || n.Config == nil {
					t.Fatalf("n = %+v", n)
				}
			}},
		{"one interface's addresses fail", func(f *fakeNet) { f.addrsErr = map[string]error{"eth0": errors.New("boom")} }, true,
			func(t *testing.T, n api.SystemNetwork) {
				if len(n.State.Interfaces) != 4 || len(n.State.Interfaces["eth0"].Addresses) != 0 ||
					!slices.Contains(n.State.Interfaces["eth0"].Roles, "instances") {
					t.Fatalf("interfaces = %+v", n.State.Interfaces)
				}
				if len(n.State.Interfaces["incusbr0"].Addresses) != 1 {
					t.Fatal("other interfaces lost their addresses")
				}
			}},
		{"no /proc or /sys at all", nil, false, func(t *testing.T, n api.SystemNetwork) {
			if len(n.State.Interfaces) != 4 || n.Config.Time.Timezone != "UTC" {
				t.Fatalf("n = %+v", n)
			}
			if r := n.State.Interfaces["eth0"].Roles; !slices.Equal(r, []string{"instances"}) {
				t.Fatalf("roles without routes = %v", r)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, root := fakeHostNet(t)
			fn := h.net.(fakeNet)
			if tt.mod != nil {
				tt.mod(&fn)
			}
			h.net = fn
			if !tt.files {
				h.root = t.TempDir()
			} else {
				_ = root
			}
			tt.check(t, h.Network())
		})
	}
}

func TestUsedIPv4Prefixes(t *testing.T) {
	h, _ := fakeHostNet(t)
	got, err := h.UsedIPv4Prefixes()
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, p := range got {
		s = append(s, p.String())
	}
	slices.Sort(s)
	want := []string{"10.4.5.0/24", "127.0.0.0/8", "192.168.0.0/24", "192.168.0.0/24"}
	if !slices.Equal(s, want) {
		t.Fatalf("got %v want %v (default route must not count)", s, want)
	}
	h.net = fakeNet{listErr: errors.New("x")}
	if _, err := h.UsedIPv4Prefixes(); err == nil {
		t.Fatal("want an error when interfaces can't be listed: guessing a free subnet would be wrong")
	}
	names, _ := (func() (*Host, error) { h2, _ := fakeHostNet(t); return h2, nil })()
	n, err := names.InterfaceNames()
	if err != nil || !slices.Contains(n, "incusbr0") {
		t.Fatalf("names = %v %v", n, err)
	}
}

// A bridge another WSL distribution left behind is DOWN: the kernel keeps its
// address but drops its connected route, so only the address list reveals the
// subnet. Incus's own automatic choice looks at routes (and pings) only.
func TestUsedIPv4PrefixesIncludesDownInterfaces(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "proc/net/route", "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n")
	h := New(Options{Root: root, Net: fakeNet{
		ifs:   []net.Interface{{Name: "incusbr0", Flags: net.FlagBroadcast}},
		addrs: map[string][]net.Addr{"incusbr0": {cidr("10.132.23.1/24")}},
	}})
	got, err := h.UsedIPv4Prefixes()
	if err != nil || len(got) != 1 || got[0].String() != "10.132.23.0/24" {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestSecurityIsTruthful(t *testing.T) {
	sbOn := []byte{6, 0, 0, 0, 1}
	tests := []struct {
		name string
		prep func(root string)
		sb   bool
		tpm  api.TPMStatus
	}{
		{"nothing (WSL)", func(string) {}, false, "none"},
		{"secure boot on, TPM present: still not trusted", func(root string) {
			p := filepath.Join(root, efiSecureBootVar)
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			_ = os.WriteFile(p, sbOn, 0o644)
			_ = os.MkdirAll(filepath.Join(root, "sys/class/tpm/tpm0"), 0o755)
		}, true, "unused"},
		{"secure boot variable says off", func(root string) {
			p := filepath.Join(root, efiSecureBootVar)
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			_ = os.WriteFile(p, []byte{6, 0, 0, 0, 0}, 0o644)
		}, false, "none"},
		{"truncated variable", func(root string) {
			p := filepath.Join(root, efiSecureBootVar)
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			_ = os.WriteFile(p, []byte{6, 0}, 0o644)
		}, false, "none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, root, "etc/os-release", "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\n")
			tt.prep(root)
			s := New(Options{Root: root}).Security()
			st := s.State
			if st.SystemStateIsTrusted || st.SecureBootEnabled != tt.sb || st.TPMStatus != tt.tpm {
				t.Fatalf("state = %+v", st)
			}
			if !strings.Contains(st.SystemStateStatus, "not trusted") || !strings.Contains(st.SystemStateStatus, "Debian GNU/Linux 13") ||
				!strings.Contains(st.SystemStateStatus, "not IncusOS") {
				t.Fatalf("status = %q", st.SystemStateStatus)
			}
			b, _ := json.Marshal(s)
			for _, nullish := range []string{`"encrypted_volumes":null`, `"pool_recovery_keys":null`, `"secure_boot_certificates":null`, `"encryption_recovery_keys":null`} {
				if strings.Contains(string(b), nullish) {
					t.Fatalf("%s in %s", nullish, b)
				}
			}
		})
	}
}

func TestStorage(t *testing.T) {
	root := t.TempDir()
	for name, files := range map[string]map[string]string{
		"sda":   {"size": "2097152\n", "removable": "0\n", "queue/rotational": "1\n", "device/model": "Virtual Disk \n"},
		"sdb":   {"size": "8\n", "removable": "1\n"},
		"loop0": {"size": "100\n"},
		"zram0": {"size": "100\n"},
		"dm-0":  {"size": "100\n"},
	} {
		for f, c := range files {
			writeFile(t, root, "sys/block/"+name+"/"+f, c)
		}
	}
	s := New(Options{Root: root}).Storage()
	if len(s.State.Drives) != 2 || s.State.Drives[0].ID != "sda" || s.State.Drives[1].ID != "sdb" {
		t.Fatalf("drives = %+v", s.State.Drives)
	}
	if d := s.State.Drives[0]; d.CapacityInBytes != 2097152*512 || d.ModelName != "Virtual Disk" || d.Queue == nil || !d.Queue.Rotational || d.Removable {
		t.Fatalf("sda = %+v", d)
	}
	if !s.State.Drives[1].Removable {
		t.Fatal("sdb should be removable")
	}
	if s.State.RootPartition.SizeInBytes <= 0 || s.State.RootPartition.AvailableInBytes < 0 {
		t.Fatalf("root = %+v", s.State.RootPartition)
	}
	if empty := New(Options{Root: t.TempDir()}).Storage(); empty.State.Drives == nil {
		t.Fatal("drives must encode as [], not null")
	}
}

func TestParseJournalQuery(t *testing.T) {
	tests := []struct {
		name                              string
		unit, boot, entries, since, until string
		want                              JournalQuery
		bad                               bool
	}{
		{"what incus admin os info sends", "incus-osd.service", "0", "100", "", "", JournalQuery{Unit: "incus-osd.service", Boot: "0", Entries: 100}, false},
		{"defaults", "", "", "", "", "", JournalQuery{Boot: "0", Entries: DefaultJournalEntries}, false},
		{"previous boot", "", "-1", "5", "", "", JournalQuery{Boot: "-1", Entries: 5}, false},
		{"boot id", "", "0123456789abcdef0123456789ABCDEF", "", "", "", JournalQuery{Boot: "0123456789abcdef0123456789ABCDEF", Entries: DefaultJournalEntries}, false},
		{"times", "", "", "", "2026-12-15 10:00:00", "now", JournalQuery{Boot: "0", Entries: DefaultJournalEntries, Since: "2026-12-15 10:00:00", Until: "now"}, false},
		{"relative time", "", "", "", "-1h", "", JournalQuery{Boot: "0", Entries: DefaultJournalEntries, Since: "-1h"}, false},
		{"templated unit", "getty@tty1.service", "", "", "", "", JournalQuery{Unit: "getty@tty1.service", Boot: "0", Entries: DefaultJournalEntries}, false},
		{"unit option injection", "--vacuum-size=1", "", "", "", "", JournalQuery{}, true},
		{"unit with space", "a b", "", "", "", "", JournalQuery{}, true},
		{"unit with shell", "a;rm -rf /", "", "", "", "", JournalQuery{}, true},
		{"unit with glob", "a*", "", "", "", "", JournalQuery{}, true},
		{"unit too long", strings.Repeat("a", 257), "", "", "", "", JournalQuery{}, true},
		{"boot word", "", "all", "", "", "", JournalQuery{}, true},
		{"boot option", "", "--rotate", "", "", "", JournalQuery{}, true},
		{"entries zero", "", "", "0", "", "", JournalQuery{}, true},
		{"entries huge", "", "", "10001", "", "", JournalQuery{}, true},
		{"entries not a number", "", "", "x", "", "", JournalQuery{}, true},
		{"since option", "", "", "", "--flush", "", JournalQuery{}, true},
		{"until newline", "", "", "", "", "now\n--rotate", JournalQuery{}, true},
		{"since too long", "", "", "", strings.Repeat("1", 41), "", JournalQuery{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseJournalQuery(tt.unit, tt.boot, tt.entries, tt.since, tt.until)
			if (err != nil) != tt.bad {
				t.Fatalf("err = %v", err)
			}
			if !tt.bad && got != tt.want {
				t.Fatalf("got %+v want %+v", got, tt.want)
			}
		})
	}
}

func TestJournalArguments(t *testing.T) {
	r := &fakeRunner{out: map[string]string{"journalctl": `{"MESSAGE":"hello","SYSLOG_IDENTIFIER":"x"}` + "\n"}}
	h := New(Options{Runner: r})
	q, _ := ParseJournalQuery("incus.service", "-1", "7", "yesterday", "now")
	if _, err := h.Journal(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	want := []string{"journalctl", "--output=json", "--no-pager", "--boot=-1", "--lines=7", "--unit=incus.service", "--since=yesterday", "--until=now"}
	if !reflect.DeepEqual(r.calls[0], want) {
		t.Fatalf("argv = %q\nwant   %q", r.calls[0], want)
	}
}

func TestJournalOutput(t *testing.T) {
	lines := []string{
		`{"MESSAGE":"started login link http://127.0.0.1:8460/#token=abcdef123456","SYSLOG_IDENTIFIER":"weid"}`,
		`{"MESSAGE":"Authorization: Bearer abc.def.ghi","PRIORITY":"6","_PID":"12"}`,
		`{"MESSAGE":[104,105],"nested":{"x":"password=hunter2"}}`,
	}
	tests := []struct {
		name    string
		out     string
		err     error
		wantLen int
		wantErr bool
	}{
		{"entries are decoded and redacted", strings.Join(lines, "\n") + "\n", nil, 3, false},
		{"blank lines ignored", "\n\n" + lines[1] + "\n\n", nil, 1, false},
		{"no entries is an empty list, not null", "", nil, 0, false},
		{"truncated output drops the cut line", lines[0] + "\n" + `{"MESSAGE":"cu`, ErrOutputTruncated, 1, false},
		{"truncated inside the first line", `{"MESSAGE":"cu`, ErrOutputTruncated, 0, false},
		{"garbage", "not json\n", nil, 0, true},
		{"command failure", "", &CommandError{Name: "journalctl", ExitCode: 1, Err: errors.New("exit status 1")}, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := New(Options{Runner: &fakeRunner{out: map[string]string{"journalctl": tt.out}, err: map[string]error{"journalctl": tt.err}}})
			got, err := h.Journal(context.Background(), JournalQuery{Boot: "0", Entries: 10})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v", err)
			}
			if err == nil && (got == nil || len(got) != tt.wantLen) {
				t.Fatalf("got %v", got)
			}
			b, _ := json.Marshal(got)
			for _, secret := range []string{"abcdef123456", "abc.def.ghi", "hunter2"} {
				if strings.Contains(string(b), secret) {
					t.Fatalf("secret %q leaked: %s", secret, b)
				}
			}
		})
	}
}

func TestRedact(t *testing.T) {
	tests := []struct{ in, want string }{
		{"nothing to see", "nothing to see"},
		{"", ""},
		{"Authorization: Bearer abcdefghij", "Authorization: Bearer [redacted]"},
		{"curl -H 'Authorization: Basic dXNlcjpwYXNz'", "curl -H 'Authorization: Basic [redacted]'"},
		{"http://127.0.0.1:8460/#token=AbC_dEf-123 done", "http://127.0.0.1:8460/#token=[redacted] done"},
		{`{"token":"abc123","other":"x"}`, `{"token":"[redacted]","other":"x"}`},
		{`{"session_token": "abc123"}`, `{"session_token": "[redacted]"}`},
		{"password=hunter2 user=bob", "password=[redacted] user=bob"},
		{"login_token=zzz", "login_token=[redacted]"},
		{"ticket=abc&x=1", "ticket=[redacted]&x=1"},
		{"-----BEGIN EC PRIVATE KEY-----\nMHcCAQ\n-----END EC PRIVATE KEY-----", "[redacted private key]"},
		{"-----BEGIN PRIVATE KEY-----\ntruncated", "[redacted private key]"},
		{"token of the day is nice", "token of the day is nice"},
		{"a bearer of bad news", "a bearer of bad news"},
	}
	for _, tt := range tests {
		if got := Redact(tt.in); got != tt.want {
			t.Errorf("Redact(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestProcesses(t *testing.T) {
	r := &fakeRunner{out: map[string]string{"ps": "root 1 /sbin/init\nroot 22 weid --token=SECRET123 --x\n"}}
	out, err := New(Options{Runner: r}).Processes(context.Background())
	if err != nil || strings.Contains(out, "SECRET123") || !strings.Contains(out, "/sbin/init") {
		t.Fatalf("out = %q err = %v", out, err)
	}
	if !reflect.DeepEqual(r.calls[0], []string{"ps", "fauxww"}) {
		t.Fatalf("argv = %q", r.calls[0])
	}
	r = &fakeRunner{err: map[string]error{"ps fauxww": errors.New("boom")}}
	if _, err := New(Options{Runner: r}).Processes(context.Background()); err == nil {
		t.Fatal("want error")
	}
}

func TestExecRunner(t *testing.T) {
	ctx := context.Background()
	r := ExecRunner{}
	t.Run("output", func(t *testing.T) {
		out, err := r.Run(ctx, "echo", "a b", ";", "id")
		if err != nil || string(out) != "a b ; id\n" {
			t.Fatalf("out=%q err=%v: arguments must not be interpreted", out, err)
		}
	})
	t.Run("paths are refused", func(t *testing.T) {
		for _, n := range []string{"/bin/echo", "../bin/echo", "", "a/b"} {
			if _, err := r.Run(ctx, n); err == nil {
				t.Errorf("%q was run", n)
			}
		}
	})
	t.Run("not found", func(t *testing.T) {
		if _, err := r.Run(ctx, "definitely-not-a-program"); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("exit status", func(t *testing.T) {
		_, err := r.Run(ctx, "false")
		var ce *CommandError
		if !errors.As(err, &ce) || ce.ExitCode != 1 {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("stdout survives a failing exit", func(t *testing.T) {
		out, err := r.Run(ctx, "ls", "/definitely/not/here")
		if err == nil || len(out) != 0 {
			t.Fatalf("out=%q err=%v", out, err)
		}
		var ce *CommandError
		if !errors.As(err, &ce) || !strings.Contains(ce.Stderr, "No such file") {
			t.Fatalf("stderr missing from %v", err)
		}
	})
	t.Run("output cap drains the pipe", func(t *testing.T) {
		out, err := ExecRunner{MaxOutput: 100}.Run(ctx, "seq", "1", "200000")
		if !errors.Is(err, ErrOutputTruncated) || len(out) != 100 {
			t.Fatalf("len=%d err=%v", len(out), err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		start := time.Now()
		_, err := ExecRunner{Timeout: 50 * time.Millisecond}.Run(ctx, "sleep", "5")
		if err == nil || time.Since(start) > 3*time.Second {
			t.Fatalf("err=%v after %s", err, time.Since(start))
		}
	})
	t.Run("environment is fixed", func(t *testing.T) {
		t.Setenv("PATH", "/nonexistent")
		t.Setenv("SECRET_FOR_TEST", "x")
		out, err := r.Run(ctx, "env")
		if err != nil || strings.Contains(string(out), "SECRET_FOR_TEST") || !strings.Contains(string(out), "PATH=/usr/local/sbin") {
			t.Fatalf("out=%q err=%v", out, err)
		}
	})
}

func TestLicenses(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "usr/share/doc/incus/copyright", "Apache-2.0 text\xff")
	l := NewLicenses(root, []string{"incus", "missing", "../etc", "Bad Name"},
		api.License{Name: "wei", Type: api.LicenseTypeLocal, Content: "ours"})
	if got := l.Names(); !slices.Equal(got, []string{"debian:incus", "local:wei"}) {
		t.Fatalf("names = %v", got)
	}
	tests := []struct {
		name string
		want string
		ok   bool
	}{
		{"debian:incus", "Apache-2.0 text�", true},
		{"local:wei", "ours", true},
		{"debian:missing", "", false},
		{"debian:../etc", "", false},
		{"license:incus", "", false},
		{"incus", "", false},
	}
	for _, tt := range tests {
		got, ok := l.Get(tt.name)
		if ok != tt.ok || got.Content != tt.want {
			t.Errorf("Get(%q) = %+v, %v", tt.name, got, ok)
		}
	}
}

func TestResourcesAreInjectable(t *testing.T) {
	h := New(Options{Resources: func() (*incusapi.Resources, error) { return nil, errors.New("no sysfs") }})
	if _, err := h.Resources(); err == nil || !strings.Contains(err.Error(), "no sysfs") {
		t.Fatalf("err = %v", err)
	}
	h = New(Options{Resources: func() (*incusapi.Resources, error) { return &incusapi.Resources{}, nil }})
	if r, err := h.Resources(); err != nil || r == nil {
		t.Fatalf("r=%v err=%v", r, err)
	}
}

// The default reader is Incus's own; this only proves it runs here, without
// cgo, and returns something plausible for the machine the tests run on.
func TestDefaultResourcesReader(t *testing.T) {
	r, err := New(Options{}).Resources()
	if err != nil {
		t.Skipf("host resources unreadable in this environment: %v", err)
	}
	if r.CPU.Total == 0 && r.Memory.Total == 0 {
		t.Fatalf("empty resources: %+v", r)
	}
}

func TestNeedsReboot(t *testing.T) {
	root := t.TempDir()
	h := New(Options{Root: root})
	if h.NeedsReboot() {
		t.Fatal("no marker, no reboot")
	}
	writeFile(t, root, "run/reboot-required", "")
	if !h.NeedsReboot() {
		t.Fatal("marker ignored")
	}
}
