package incus

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// A real answer of Incus 7.7: one container, in a podman environment whose
// cgroup has no io controller and whose pool is a directory.
func TestParsingARealAnswerOfIncus(t *testing.T) {
	b, err := os.ReadFile("testdata/metrics-container-7.7.txt")
	if err != nil {
		t.Fatal(err)
	}
	got := ParseMetrics(string(b))
	if len(got) != 1 {
		t.Fatalf("%d instances: %v", len(got), got)
	}
	m := got["o1"]
	if m == nil || m.Type != "container" {
		t.Fatalf("%+v", m)
	}
	if m.Boot.Unix() != 1797472297 || m.Built.IsZero() {
		t.Errorf("boot %v built %v", m.Boot, m.Built)
	}
	if math.Abs(m.CPU["user"]-0.938426) > 1e-9 || math.Abs(m.CPU["system"]-1.17199) > 1e-9 {
		t.Errorf("cpu %v", m.CPU)
	}
	if m.MemTotal != 1.3179068e10 || m.MemAvailable != 1.3156593248e10 || m.MemCached != 5.828608e6 || m.Procs != 14 {
		t.Errorf("memory %+v", m)
	}
	// Two interfaces, as the machine counts them; no disk, no file system.
	if len(m.Net) != 2 || m.Net[1].Device != "eth0" || m.Net[1].Rx != 347 || m.Net[1].Tx != 1586 {
		t.Errorf("net %+v", m.Net)
	}
	if len(m.Disk) != 0 || len(m.FS) != 0 {
		t.Errorf("a figure that was not given: %+v %+v", m.Disk, m.FS)
	}
	if !math.IsNaN(m.CPUs) {
		t.Errorf("cpus %v", m.CPUs)
	}
}

func TestParsingFigures(t *testing.T) {
	text := `# HELP x y
# TYPE incus_cpu_seconds_total counter
incus_cpu_seconds_total{cpu="0",mode="user",name="a b",project="default",type="virtual-machine"} 1.5
incus_cpu_seconds_total{cpu="1",mode="user",name="a b",project="default",type="virtual-machine"} 2.5
incus_cpu_seconds_total{cpu="1",mode="idle",name="a b",project="default",type="virtual-machine"} 100
incus_filesystem_size_bytes{device="/dev/sda2",fstype="ext4",mountpoint="/",name="a b",project="default",type="virtual-machine"} 1e10
incus_filesystem_free_bytes{device="/dev/sda2",fstype="ext4",mountpoint="/",name="a b",project="default",type="virtual-machine"} 4e9
incus_disk_read_bytes_total{device="vda",name="a b",project="default",type="virtual-machine"} 12
incus_disk_written_bytes_total{device="vda",name="a b",project="default",type="virtual-machine"} 34
incus_network_receive_bytes_total{device="e\"th0",name="a b",project="default",type="virtual-machine"} 5 1700000000
incus_go_goroutines 35
incus_uptime_seconds 3.5
a line that is not a sample
incus_cpu_seconds_total{broken 1
incus_cpus{name="a b",type="virtual-machine"} NaN
`
	m := ParseMetrics(text)["a b"]
	if m == nil {
		t.Fatal("no instance")
	}
	if m.CPU["user"] != 4 || m.CPU["idle"] != 100 {
		t.Errorf("cpu %v", m.CPU)
	}
	if len(m.FS) != 1 || m.FS[0].Size != 1e10 || m.FS[0].Free != 4e9 || !math.IsNaN(m.FS[0].Avail) || m.FS[0].Mountpoint != "/" {
		t.Errorf("fs %+v", m.FS)
	}
	if len(m.Disk) != 1 || m.Disk[0].Read != 12 || m.Disk[0].Written != 34 {
		t.Errorf("disk %+v", m.Disk)
	}
	if len(m.Net) != 1 || m.Net[0].Device != `e"th0` || m.Net[0].Rx != 5 || !math.IsNaN(m.Net[0].Tx) {
		t.Errorf("net %+v", m.Net)
	}
	if !math.IsNaN(m.CPUs) {
		t.Errorf("a NaN is not a count: %v", m.CPUs)
	}
}

// A virtual machine that Incus reads from the host has zeros where the agent
// would have said something, and no boot time or process count: the parser
// does not turn them into more than they are (the sampler recognises the
// source by them).
func TestAVirtualMachineReadFromTheHostHasNoBootTime(t *testing.T) {
	text := `incus_boot_time_seconds{name="w",project="default",type="virtual-machine"} 0
incus_time_seconds{name="w",project="default",type="virtual-machine"} 0
incus_procs_total{name="w",project="default",type="virtual-machine"} 0
incus_memory_MemTotal_bytes{name="w",project="default",type="virtual-machine"} 4.294967296e+09
incus_memory_MemAvailable_bytes{name="w",project="default",type="virtual-machine"} 3e+09
incus_memory_Cached_bytes{name="w",project="default",type="virtual-machine"} 0
`
	m := ParseMetrics(text)["w"]
	if !m.Boot.IsZero() || !m.Built.IsZero() || m.Procs != 0 || m.MemCached != 0 {
		t.Errorf("%+v", m)
	}
}

// escape is Incus's own (internal/server/metrics labelValueEscaper in 7.7).
var escape = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func sample(name, dev string, v string) string {
	return fmt.Sprintf("%s{device=\"%s\",name=\"o1\",project=\"default\",type=\"container\"} %s\n", name, escape.Replace(dev), v)
}

// A container's root makes the names of its interfaces and mounts. Incus
// escapes the quote, the backslash and the newline, so a name can't end its
// line, add a label or say it is another machine's.
func TestADeviceNamedToForgeAnotherMachineIsOnlyAName(t *testing.T) {
	evil := "x\",name=\"victim\",type=\"container\"} 1\nincus_cpu_seconds_total{mode=\"user\",name=\"victim\",type=\"container\"} 999\n#"
	text := sample("incus_network_receive_bytes_total", evil, "5") + sample("incus_network_transmit_bytes_total", evil, "6") +
		sample("incus_network_receive_bytes_total", "\\", "1") +
		sample("incus_network_receive_bytes_total", "a\x1b[31m\u202ebc\r\x00", "1")
	got := ParseMetrics(text)
	if len(got) != 1 || got["o1"] == nil {
		t.Fatalf("instances %v", got)
	}
	m := got["o1"]
	if len(m.Net) != 3 {
		t.Fatalf("%+v", m.Net)
	}
	if m.Net[0].Rx != 5 || m.Net[0].Tx != 6 {
		t.Errorf("%+v", m.Net[0])
	}
	if m.CPU != nil || m.Problems != nil {
		t.Errorf("cpu %v problems %v", m.CPU, m.Problems)
	}
	for _, n := range m.Net {
		for _, r := range n.Device {
			if unicode.IsControl(r) || r == 0x202e {
				t.Errorf("%q has a character a person should not be given", n.Device)
			}
		}
	}
}

// The same label twice in a sample is not what Incus writes.
func TestALabelThatComesTwiceIsNotRead(t *testing.T) {
	got := ParseMetrics(`incus_cpus{name="a",name="victim",type="container"} 4` + "\n" + `incus_cpus{name="a",type="container"} 2` + "\n")
	if len(got) != 1 || got["a"].CPUs != 2 {
		t.Fatalf("%+v", got)
	}
}

// 100,000 interfaces are not read in quadratic time, and what is kept is
// bounded; the figure that would be a sum of some of them has a reason.
func TestTooManyDevicesAreCountedAndLeftOut(t *testing.T) {
	var b strings.Builder
	const n = 100000
	for i := 0; i < n; i++ {
		dev := fmt.Sprintf("veth%d", i)
		b.WriteString(sample("incus_network_receive_bytes_total", dev, "1"))
		b.WriteString(sample("incus_network_transmit_bytes_total", dev, "2"))
	}
	for i := 0; i < MaxDevices+3; i++ {
		b.WriteString(sample("incus_disk_read_bytes_total", fmt.Sprintf("d%d", i), "1"))
	}
	b.WriteString(sample("incus_memory_MemTotal_bytes", "", "100"))
	start := time.Now()
	m := ParseMetrics(b.String())["o1"]
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("parsing took %s", d)
	}
	if len(m.Net) != MaxDevices || len(m.Disk) != MaxDevices {
		t.Fatalf("kept %d interfaces and %d disks", len(m.Net), len(m.Disk))
	}
	if why := m.Problems[GroupNet]; !strings.Contains(why, fmt.Sprintf("(%d past", n-MaxDevices)) {
		t.Errorf("network: %q", why)
	}
	if why := m.Problems[GroupDisk]; !strings.Contains(why, "(3 past") {
		t.Errorf("disk: %q", why)
	}
	if _, bad := m.Problems[GroupMemory]; bad || m.MemTotal != 100 {
		t.Errorf("the others are not touched: %v %v", m.Problems, m.MemTotal)
	}
	for _, why := range m.Problems {
		if strings.Contains(why, "veth") {
			t.Errorf("a name from the guest in %q", why)
		}
	}
}

func TestAFigureThatComesTwiceHasNoTrustedTotal(t *testing.T) {
	text := sample("incus_disk_read_bytes_total", "sda", "1") + sample("incus_disk_read_bytes_total", "sda", "2") +
		`incus_cpu_seconds_total{cpu="0",mode="user",name="o1",project="default",type="container"} 1` + "\n" +
		`incus_cpu_seconds_total{cpu="0",mode="user",name="o1",project="default",type="container"} 1` + "\n" +
		`incus_cpu_seconds_total{cpu="1",mode="user",name="o1",project="default",type="container"} 1` + "\n"
	m := ParseMetrics(text)["o1"]
	if m.Problems[GroupDisk] == "" || m.Problems[GroupCPU] == "" {
		t.Fatalf("%v", m.Problems)
	}
	if m.Disk[0].Read != 1 || m.CPU["user"] != 2 {
		t.Errorf("the first is kept: %+v %v", m.Disk, m.CPU)
	}
}

func TestFiguresThatAreNotPlausibleAreRefused(t *testing.T) {
	for _, v := range []string{"-1", "NaN", "+Inf", "-Inf", "1e308", "1e19", "1.2e18"} {
		text := sample("incus_memory_MemTotal_bytes", "", v) + sample("incus_cpu_seconds_total", "", v) +
			sample("incus_disk_read_bytes_total", "sda", v) + sample("incus_network_receive_bytes_total", "eth0", v) +
			sample("incus_filesystem_size_bytes", "sda", v) + sample("incus_boot_time_seconds", "", v) + sample("incus_cpus", "", v)
		m := ParseMetrics(text)["o1"]
		for _, g := range []Group{GroupMemory, GroupCPU, GroupDisk, GroupNet, GroupFS} {
			if m.Problems[g] == "" {
				t.Errorf("%s: no problem for the group %s", v, g)
			}
		}
		if !math.IsNaN(m.MemTotal) || m.CPU != nil || !m.Boot.IsZero() || !math.IsNaN(m.CPUs) {
			t.Errorf("%s: a figure was kept: %+v", v, m)
		}
		for _, d := range m.Disk {
			if !math.IsNaN(d.Read) {
				t.Errorf("%s: %+v", v, d)
			}
		}
	}
	// What is large but is a measure is kept: a petabyte, a decade of processor time.
	m := ParseMetrics(sample("incus_memory_MemTotal_bytes", "", "1e15") + sample("incus_cpu_seconds_total", "", "3e8"))["o1"]
	if m.Problems != nil || m.MemTotal != 1e15 || m.CPU[""] != 3e8 {
		t.Errorf("%+v", m)
	}
}

func TestMetricsPathEscapesTheProject(t *testing.T) {
	if got := metricsPath("a b&name=c"); got != "/1.0/metrics?project=a+b%26name%3Dc" {
		t.Error(got)
	}
}

func TestReadingMetricsOfIncusHasABound(t *testing.T) {
	f := newFakeIncus(t)
	c := NewConn(f.sock)
	f.metricsBody = sample("incus_memory_MemTotal_bytes", "", "100")
	rd, err := c.Metrics(context.Background())
	if err != nil || rd.Instances["o1"] == nil || rd.Instances["o1"].MemTotal != 100 {
		t.Fatalf("%+v %v", rd, err)
	}
	if len(f.metricsQuery) != 1 || f.metricsQuery[0] != "project=default" {
		t.Errorf("query %q", f.metricsQuery)
	}

	// More than the bound is an error, not a part of the figures.
	f.metricsBody = strings.Repeat(sample("incus_network_receive_bytes_total", "eth0", "1"), MaxMetricsBody/90)
	_, err = c.Metrics(context.Background())
	var big *MetricsTooLargeError
	if !errors.As(err, &big) {
		t.Fatalf("%v", err)
	}

	// An error of Incus keeps a short, printable message.
	f.metricsStatus = 403
	f.metricsBody = "no\x1b[2J" + strings.Repeat("x", 1<<20)
	_, err = c.Metrics(context.Background())
	var me *MetricsError
	if !errors.As(err, &me) || me.Status != 403 || len(me.Body) > 1000 || strings.ContainsRune(me.Body, 0x1b) {
		t.Fatalf("%v", err)
	}
}

func FuzzParseMetrics(f *testing.F) {
	b, _ := os.ReadFile("testdata/metrics-container-7.7.txt")
	f.Add(string(b))
	f.Add(`incus_cpu_seconds_total{cpu="0",mode="user",name="a",type="container"} 1e999`)
	f.Add(strings.Repeat("{", 100))
	f.Add(sample("incus_network_receive_bytes_total", "x\"\n\x00\xff", "-1"))
	f.Fuzz(func(t *testing.T, s string) {
		good := func(v float64) bool { return math.IsNaN(v) || (v >= 0 && v <= maxPlausible) }
		clean := func(s string) bool {
			if !utf8.ValidString(s) {
				return false
			}
			for _, r := range s {
				if !unicode.IsPrint(r) {
					return false
				}
			}
			return true
		}
		for _, m := range ParseMetrics(s) {
			if len(m.Disk) > MaxDevices || len(m.FS) > MaxDevices || len(m.Net) > MaxDevices {
				t.Fatalf("too many devices")
			}
			vals := []float64{m.CPUs, m.MemTotal, m.MemAvailable, m.MemFree, m.MemCached, m.Procs}
			for _, v := range m.CPU {
				vals = append(vals, v)
			}
			for _, d := range m.Disk {
				vals = append(vals, d.Read, d.Written)
				if !clean(d.Device) {
					t.Fatalf("%q", d.Device)
				}
			}
			for _, d := range m.FS {
				vals = append(vals, d.Size, d.Free, d.Avail)
				if !clean(d.Device) || !clean(d.Mountpoint) || !clean(d.Type) {
					t.Fatalf("%+v", d)
				}
			}
			for _, d := range m.Net {
				vals = append(vals, d.Rx, d.Tx)
				if !clean(d.Device) {
					t.Fatalf("%q", d.Device)
				}
			}
			for _, v := range vals {
				if !good(v) {
					t.Fatalf("%v", v)
				}
			}
		}
	})
}
