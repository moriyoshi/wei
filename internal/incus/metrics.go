package incus

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	client "github.com/lxc/incus/v7/client"
)

// What Incus says of the machines in a project, from GET /1.0/metrics: the
// text of Prometheus, with one set of samples for each running instance. It is
// the one request that gives every machine's processor time, memory, disk and
// network at once (docs/design/observability.md has what it costs and what it
// has for each kind of machine).

// What a project's metrics may be, because some of the figures come from the
// guests, which are not trusted: a container's root can make interfaces and
// mounts and name them, and a virtual machine's agent says what it likes.
const (
	// MaxMetricsBody is the most text of one read. 100 containers are 352
	// kilobytes (about 3.5 each, measured on Incus 7.7); 8 MiB is what 2000 of
	// them would be. More is an error and the sampler backs off: Incus can't be
	// asked for one instance, so a guest that makes this much stops the figures
	// of every machine of the project until it stops.
	MaxMetricsBody = 8 << 20
	// MaxDevices is the most disks, file systems or network interfaces of one
	// instance that are read. A total over some of them would be wrong, so an
	// instance with more has no figure for that kind (see Problems).
	MaxDevices = 256
	// maxLine is the longest line read; a longer one is not from Incus.
	maxLine = 64 << 10
	// maxPlausible is the most a figure may be (2^60: an exabyte, or 36 billion
	// years of processor time). More, or a negative, NaN or infinite number,
	// is not a measure of anything.
	maxPlausible = 1 << 60
	// maxClock is the latest time (seconds since 1970) taken for a time.
	maxClock = 1e11
	// maxName is how much of a device or mount name is kept.
	maxName = 64
)

// MetricsTooLargeError is a read of more than MaxMetricsBody.
type MetricsTooLargeError struct{ Limit int }

func (e *MetricsTooLargeError) Error() string {
	return fmt.Sprintf("Incus gave more than %d MiB of metrics; one machine of the project may be making them up", e.Limit>>20)
}

// Group says which figures a problem is about.
type Group string

const (
	GroupCPU    Group = "cpu"
	GroupMemory Group = "memory"
	GroupDisk   Group = "disk"
	GroupFS     Group = "filesystem"
	GroupNet    Group = "network"
)

// procStart is the zero of the monotonic clock readings that metrics carry.
var procStart = time.Now()

// MetricsReading is one read of /1.0/metrics, as figures for each instance.
type MetricsReading struct {
	// At is the middle of the request, by the wall clock; Mono the same moment
	// by a clock that only goes forward and does not stop when the host sleeps
	// (never zero). Took is how long Incus took.
	At   time.Time
	Mono time.Duration
	Took time.Duration
	// Instances by name. A stopped instance is not in it.
	Instances map[string]*InstanceMetrics
}

// A reading of figures that is missing has NaN.
var nan = math.NaN()

// InstanceMetrics is what Incus says of one running instance.
type InstanceMetrics struct {
	Name string
	// Type is "container" or "virtual-machine".
	Type string
	// Built is when Incus made these figures (to the second), zero if it
	// didn't say. Incus keeps an answer for 8 seconds; an older Built than the
	// request is a copy from the cache.
	Built time.Time
	// Boot is when the instance started, zero if not said. A virtual machine
	// read from the host (without the agent in it) has none.
	Boot time.Time

	// CPU is seconds of processor time by mode (user, system, idle, ...),
	// added up over the processors. Nil when none was given.
	CPU  map[string]float64
	CPUs float64 // processors, NaN when not given

	MemTotal, MemAvailable, MemFree, MemCached float64 // bytes, NaN when not given
	Procs                                      float64 // NaN when not given

	Disk []DiskIO
	FS   []Filesystem
	Net  []NetIO

	// Problems says, by group of figures, why they can't be taken as they are:
	// too many devices (a total of some of them would be wrong), a figure that
	// came twice, or one that is not a plausible number. The text has no name
	// or other text from the guest.
	Problems map[Group]string

	idx  map[Group]map[string]int      // the place of each device in Disk, FS and Net
	over map[Group]map[string]struct{} // devices past MaxDevices
	seen map[string]struct{}           // the series seen, to refuse one that comes twice
}

// problem notes the first reason for a group.
func (m *InstanceMetrics) problem(g Group, why string) {
	if m.Problems == nil {
		m.Problems = map[Group]string{}
	}
	if _, has := m.Problems[g]; !has {
		m.Problems[g] = why
	}
}

// Printable makes text from a guest fit to be shown and logged: what is not a
// printable character (a control, an invalid byte, a bidirectional override)
// becomes "?", and what is past max characters is cut.
func Printable(s string, max int) string {
	if len(s) > 4*max {
		s = s[:4*max]
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n == max {
			b.WriteString("…")
			break
		}
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			r = '?'
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// DiskIO is the bytes a block device has read and written.
type DiskIO struct {
	Device        string
	Read, Written float64
}

// Filesystem is the space of a mounted file system, in bytes.
type Filesystem struct {
	Device, Mountpoint, Type string
	Size, Free, Avail        float64
}

// NetIO is the bytes of a network interface, as the machine sees them.
type NetIO struct {
	Device string
	Rx, Tx float64 // NaN when not given
}

// MetricsError is Incus refusing to give metrics.
type MetricsError struct {
	Status int
	Body   string
}

func (e *MetricsError) Error() string {
	b := strings.TrimSpace(e.Body)
	if len(b) > 200 {
		b = b[:200]
	}
	return fmt.Sprintf("Incus answered %d to a read of the metrics: %s", e.Status, b)
}

// Metrics implements API: one read of the metrics of the connection's project.
// Instances of other projects are not asked for.
func (c *Conn) Metrics(ctx context.Context) (MetricsReading, error) {
	var out MetricsReading
	err := c.call(func(s client.InstanceServer) error {
		hc, err := s.GetHTTPClient()
		if err != nil {
			return err
		}
		info, err := s.GetConnectionInfo()
		if err != nil {
			return err
		}
		base := strings.TrimSuffix(info.URL, "/")
		if base == "" {
			base = "http://unix.socket"
		}
		req, err := http.NewRequestWithContext(ctx, "GET", base+metricsPath(info.Project), nil)
		if err != nil {
			return err
		}
		start := time.Now()
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			// Incus's own message: short.
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
			return &MetricsError{Status: resp.StatusCode, Body: Printable(string(msg), 200)}
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, MaxMetricsBody+1))
		if err != nil {
			return err
		}
		if len(body) > MaxMetricsBody {
			return &MetricsTooLargeError{Limit: MaxMetricsBody}
		}
		took := time.Since(start)
		out = MetricsReading{At: start.Add(took / 2), Mono: time.Since(procStart) - took/2 + time.Second, Took: took, Instances: ParseMetrics(string(body))}
		return nil
	})
	return out, err
}

// metricGroup is the group of figures each metric belongs to, for the metrics
// that are read. "" is a metric that is read but whose trouble is not one of a
// group.
var metricGroup = map[string]Group{
	"time_seconds":                 "",
	"boot_time_seconds":            "",
	"cpus":                         "",
	"procs_total":                  "",
	"cpu_seconds_total":            GroupCPU,
	"memory_MemTotal_bytes":        GroupMemory,
	"memory_MemAvailable_bytes":    GroupMemory,
	"memory_MemFree_bytes":         GroupMemory,
	"memory_Cached_bytes":          GroupMemory,
	"disk_read_bytes_total":        GroupDisk,
	"disk_written_bytes_total":     GroupDisk,
	"filesystem_size_bytes":        GroupFS,
	"filesystem_free_bytes":        GroupFS,
	"filesystem_avail_bytes":       GroupFS,
	"network_receive_bytes_total":  GroupNet,
	"network_transmit_bytes_total": GroupNet,
}

var groupNoun = map[Group]string{GroupDisk: "disks", GroupFS: "file systems", GroupNet: "network interfaces"}

// metricsPath is the request for a project's metrics: the name goes through the
// escaping of a query, whatever characters it has.
func metricsPath(project string) string {
	return "/1.0/metrics?project=" + url.QueryEscape(project)
}

// ParseMetrics reads the text format of Prometheus and keeps the samples of
// instances (those with a name and a type label). It skips what it doesn't
// understand: a line it can't read is not a reason to give up on the others.
//
// What a guest can say is bounded (see MaxDevices): a device past the limit is
// counted and left out, a series that comes twice or a number that is not
// plausible is refused, and in each case the group of figures has a Problem
// instead of a wrong total. Incus escapes the quote, the backslash and the
// newline in a label's value (internal/server/metrics, labelValueEscaper), and
// sets name, project and type itself after the sample's own labels, so a
// device or mount named to look like more labels or lines can't end its line or
// take another machine's name.
func ParseMetrics(text string) map[string]*InstanceMetrics {
	out := map[string]*InstanceMetrics{}
	for len(text) > 0 {
		var line string
		if i := strings.IndexByte(text, '\n'); i >= 0 {
			line, text = text[:i], text[i+1:]
		} else {
			line, text = text, ""
		}
		if len(line) > maxLine {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		name, labels, val, ok := parseSample(line)
		if !ok {
			continue
		}
		inst := labels["name"]
		typ := labels["type"]
		if inst == "" || typ == "" || !strings.HasPrefix(name, "incus_") {
			continue
		}
		short := strings.TrimPrefix(name, "incus_")
		g, known := metricGroup[short]
		if !known {
			continue
		}
		m := out[inst]
		if m == nil {
			m = &InstanceMetrics{Name: inst, Type: typ, CPUs: nan, MemTotal: nan, MemAvailable: nan, MemFree: nan, MemCached: nan, Procs: nan}
			out[inst] = m
		}
		m.add(short, g, labels, val)
	}
	for _, m := range out {
		m.finish()
	}
	return out
}

// seriesKey names a series by what tells it from the others of its instance.
func seriesKey(name string, l map[string]string) string {
	keys := make([]string, 0, len(l))
	for k := range l {
		if k != "name" && k != "type" && k != "project" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(name)
	for _, k := range keys {
		b.WriteByte(0)
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(l[k])
	}
	return b.String()
}

func (m *InstanceMetrics) add(name string, g Group, l map[string]string, v float64) {
	key := seriesKey(name, l)
	if m.seen == nil {
		m.seen = map[string]struct{}{}
	}
	if _, twice := m.seen[key]; twice {
		if g != "" {
			m.problem(g, "the same series came twice, so which one is right is not known")
		}
		return
	}
	m.seen[key] = struct{}{}
	limit := float64(maxPlausible)
	if name == "time_seconds" || name == "boot_time_seconds" {
		limit = maxClock
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > limit {
		if g != "" {
			m.problem(g, "a figure was not a plausible number (negative, infinite, or enormous)")
		}
		return
	}
	switch name {
	case "time_seconds":
		if v > 0 {
			m.Built = time.Unix(int64(v), 0)
		}
	case "boot_time_seconds":
		if v > 0 {
			m.Boot = time.Unix(int64(v), 0)
		}
	case "cpu_seconds_total":
		if m.CPU == nil {
			m.CPU = map[string]float64{}
		}
		m.CPU[l["mode"]] += v
	case "cpus":
		m.CPUs = v
	case "memory_MemTotal_bytes":
		m.MemTotal = v
	case "memory_MemAvailable_bytes":
		m.MemAvailable = v
	case "memory_MemFree_bytes":
		m.MemFree = v
	case "memory_Cached_bytes":
		m.MemCached = v
	case "procs_total":
		m.Procs = v
	case "disk_read_bytes_total":
		if d := m.disk(l["device"]); d != nil {
			d.Read = v
		}
	case "disk_written_bytes_total":
		if d := m.disk(l["device"]); d != nil {
			d.Written = v
		}
	case "filesystem_size_bytes":
		if f := m.fs(l); f != nil {
			f.Size = v
		}
	case "filesystem_free_bytes":
		if f := m.fs(l); f != nil {
			f.Free = v
		}
	case "filesystem_avail_bytes":
		if f := m.fs(l); f != nil {
			f.Avail = v
		}
	case "network_receive_bytes_total":
		if n := m.net(l["device"]); n != nil {
			n.Rx = v
		}
	case "network_transmit_bytes_total":
		if n := m.net(l["device"]); n != nil {
			n.Tx = v
		}
	}
}

// place returns the index of a device of a kind, with whether it is new; -1
// when it is one past MaxDevices, which is counted and left out.
func (m *InstanceMetrics) place(g Group, key string, have int) (int, bool) {
	if m.idx == nil {
		m.idx = map[Group]map[string]int{}
		m.over = map[Group]map[string]struct{}{}
	}
	if m.idx[g] == nil {
		m.idx[g] = map[string]int{}
		m.over[g] = map[string]struct{}{}
	}
	if i, ok := m.idx[g][key]; ok {
		return i, false
	}
	if _, ok := m.over[g][key]; ok {
		return -1, false
	}
	if have >= MaxDevices {
		m.over[g][key] = struct{}{}
		return -1, false
	}
	m.idx[g][key] = have
	return have, true
}

func (m *InstanceMetrics) disk(dev string) *DiskIO {
	i, isNew := m.place(GroupDisk, dev, len(m.Disk))
	if i < 0 {
		return nil
	}
	if isNew {
		m.Disk = append(m.Disk, DiskIO{Device: Printable(dev, maxName), Read: nan, Written: nan})
	}
	return &m.Disk[i]
}

func (m *InstanceMetrics) net(dev string) *NetIO {
	i, isNew := m.place(GroupNet, dev, len(m.Net))
	if i < 0 {
		return nil
	}
	if isNew {
		m.Net = append(m.Net, NetIO{Device: Printable(dev, maxName), Rx: nan, Tx: nan})
	}
	return &m.Net[i]
}

func (m *InstanceMetrics) fs(l map[string]string) *Filesystem {
	dev, mp := l["device"], l["mountpoint"]
	i, isNew := m.place(GroupFS, dev+"\x00"+mp, len(m.FS))
	if i < 0 {
		return nil
	}
	if isNew {
		m.FS = append(m.FS, Filesystem{Device: Printable(dev, maxName), Mountpoint: Printable(mp, maxName), Type: Printable(l["fstype"], maxName), Size: nan, Free: nan, Avail: nan})
	}
	return &m.FS[i]
}

// finish says what was left out.
func (m *InstanceMetrics) finish() {
	for g, set := range m.over {
		if len(set) > 0 {
			m.problem(g, fmt.Sprintf("it has more than %d %s (%d past the first %d were left out), and a total of only some of them would be wrong", MaxDevices, groupNoun[g], len(set), MaxDevices))
		}
	}
	m.idx, m.over, m.seen = nil, nil, nil
}

// parseSample reads `name{a="b",c="d"} value [timestamp]`.
func parseSample(line string) (name string, labels map[string]string, v float64, ok bool) {
	i := strings.IndexAny(line, "{ \t")
	if i <= 0 {
		return "", nil, 0, false
	}
	name = line[:i]
	rest := line[i:]
	labels = map[string]string{}
	if rest[0] == '{' {
		end, ls, ok := parseLabels(rest)
		if !ok {
			return "", nil, 0, false
		}
		labels, rest = ls, rest[end:]
	}
	f := strings.Fields(rest)
	if len(f) == 0 {
		return "", nil, 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return "", nil, 0, false
	}
	return name, labels, v, true
}

// parseLabels reads `{a="b",c="d"}` at the start of s and returns the index
// after the closing brace. A label named twice is not a line Incus writes, and
// is refused rather than read as one of its values.
func parseLabels(s string) (int, map[string]string, bool) {
	out := map[string]string{}
	i := 1
	for {
		for i < len(s) && (s[i] == ' ' || s[i] == ',') {
			i++
		}
		if i >= len(s) {
			return 0, nil, false
		}
		if s[i] == '}' {
			return i + 1, out, true
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq <= 0 || i+eq+1 >= len(s) || s[i+eq+1] != '"' {
			return 0, nil, false
		}
		key := strings.TrimSpace(s[i : i+eq])
		i += eq + 2
		var b strings.Builder
		for {
			if i >= len(s) {
				return 0, nil, false
			}
			c := s[i]
			if c == '\\' && i+1 < len(s) {
				switch s[i+1] {
				case 'n':
					b.WriteByte('\n')
				default:
					b.WriteByte(s[i+1])
				}
				i += 2
				continue
			}
			if c == '"' {
				i++
				break
			}
			b.WriteByte(c)
			i++
		}
		if _, twice := out[key]; twice {
			return 0, nil, false
		}
		out[key] = b.String()
	}
}
