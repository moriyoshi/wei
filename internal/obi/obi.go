// Package obi holds what the daemon, the host helper (wei-obi) and the guest agent agree on about OpenTelemetry eBPF Instrumentation (OBI,
// https://opentelemetry.io/docs/zero-code/obi/; .agents/docs/design/obi.md): the pinned version, where the program is, the configuration it is run with,
// and whether a computer can run it. It imports only the standard library, because the guest agent (a program with no C library, in guests of every
// kind) imports it too.
//
// OBI is a separate program and is never linked into any of ours: this package only describes it.
package obi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Version is the release of OBI that the package carries (scripts/obi.versions says the same; a test checks it).
const Version = "1.0.1"

// ProgramPath is where the optional package wei-obi puts OBI. A daemon that runs from a build tree finds `obi` beside its own executable instead.
var ProgramPath = "/usr/libexec/wei/obi"

// The bounds of what the daemon sends to a guest and the guest accepts.
const (
	// MinSize and MaxSize bound the program's size in bytes (the amd64 release is 149 MB, the arm64 one 140 MB).
	MinSize = 1 << 20
	MaxSize = 512 << 20
	// MinKernelMajor and MinKernelMinor are the oldest kernel OBI runs on (5.8: ring buffers, CAP_BPF and CAP_PERFMON).
	MinKernelMajor = 5
	MinKernelMinor = 8
	// BTFPath is the kernel's type information; OBI's programs are CO-RE and need it.
	BTFPath = "/sys/kernel/btf/vmlinux"
)

// ExcludedExe is the glob of executables OBI leaves alone in a machine: the guest agent, whose OTLP receiver would otherwise be traced carrying the traces.
const ExcludedExe = "*/wei-agent"

// ErrNoProgram is what is said when this computer has no OBI.
var ErrNoProgram = errors.New("this computer has no OBI (OpenTelemetry eBPF Instrumentation, /usr/libexec/wei/obi): install the wei-obi package")

// Arch is the architecture name of a Go build or of `uname -m`, in Go's words ("amd64", "arm64"), or "" for one OBI is not built for.
func Arch(s string) string {
	switch s {
	case "amd64", "x86_64":
		return "amd64"
	case "arm64", "aarch64":
		return "arm64"
	}
	return ""
}

// Settings say where OBI exports to and what it does, for one run.
type Settings struct {
	// Endpoint is the OTLP/HTTP endpoint OBI exports to ("http://127.0.0.1:4318"): the guest agent's receiver, or the daemon's loopback listener.
	Endpoint string
	// Token, when set, is sent as `Authorization: Bearer <token>` with every export (the daemon's listener tells the machines apart by it).
	Token string
	// ConfigPath is the file made by ConfigYAML.
	ConfigPath string
}

// ConfigYAML is the file OBI is started with (-config): what the environment variables cannot say.
func ConfigYAML() string {
	return "# Written by wei; do not edit. See .agents/docs/design/obi.md.\n" +
		"discovery:\n" +
		"  exclude_instrument:\n" +
		"    - exe_path: \"" + ExcludedExe + "\"\n"
}

// Env is the whole environment OBI runs with, as KEY=value lines. Nothing is inherited from the process that starts it: a variable not listed here is
// not set. The protocols and the features that are on are the ones of the design (HTTP and gRPC, application metrics); everything that would parse more
// of a guest's bytes, write into the guest or look at a cloud is off.
func Env(s Settings) []string {
	m := map[string]string{
		"OTEL_EBPF_ENFORCE_SYS_CAPS":           "1", // a missing capability is an error at start, not a silent no-op
		"OTEL_EBPF_LOG_LEVEL":                  "info",
		"OTEL_EBPF_OPEN_PORT":                  "1-65535", // every process of the instance that has a listening port
		"OTEL_EBPF_TRACES_INSTRUMENTATIONS":    "http,grpc",
		"OTEL_EBPF_METRICS_INSTRUMENTATIONS":   "http,grpc",
		"OTEL_EBPF_METRICS_FEATURES":           "application",
		"OTEL_EBPF_BPF_CONTEXT_PROPAGATION":    "disabled",
		"OTEL_EBPF_BPF_TRACK_REQUEST_HEADERS":  "false",
		"OTEL_EBPF_HEURISTIC_SQL_DETECT":       "false",
		"OTEL_EBPF_JAVAAGENT_ENABLED":          "false",
		"OTEL_EBPF_NODEJS_ENABLED":             "false",
		"OTEL_EBPF_KUBE_METADATA_ENABLE":       "false",
		"OTEL_EBPF_HOSTNAME_DNS_RESOLUTION":    "false",
		"OTEL_EBPF_SENSITIVE_QUERY_PARAMS_ADD": "token,access_token,id_token,refresh_token,api_key,apikey,key,secret,password,passwd,pwd,auth,authorization,session,sessionid,sig,signature",
		"OTEL_EXPORTER_OTLP_ENDPOINT":          s.Endpoint,
		"OTEL_EXPORTER_OTLP_PROTOCOL":          "http/protobuf",
		"OTEL_EXPORTER_OTLP_COMPRESSION":       "none",
		"OTEL_METRIC_EXPORT_INTERVAL":          "30000",
	}
	if s.Token != "" {
		m["OTEL_EXPORTER_OTLP_HEADERS"] = "Authorization=Bearer " + s.Token
	}
	if s.ConfigPath != "" {
		m["OTEL_EBPF_CONFIG_PATH"] = s.ConfigPath
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}

// Probe is what is known of a computer, for Check. The caller reads it (the helper from the host, the agent from the guest); tests give their own.
type Probe struct {
	// OS is runtime.GOOS of the program that asks.
	OS string
	// Release is the kernel's release ("6.6.87.2-microsoft-standard-WSL2", from uname -r).
	Release string
	// Machine is uname -m ("x86_64", "aarch64").
	Machine string
	// HasBTF says whether BTFPath exists.
	HasBTF bool
	// Root says whether the program runs as root.
	Root bool
}

// Check says why OBI can't run on the computer, in words, or "" when it can. want is the architecture of the program that would be run ("amd64"); "" does not check it.
func Check(p Probe, want string) string {
	switch {
	case p.OS != "linux":
		return "OBI runs on Linux only"
	case !p.Root:
		return "OBI needs the agent to run as root in the machine"
	}
	maj, min, ok := ParseKernel(p.Release)
	switch {
	case !ok:
		return fmt.Sprintf("can't read the kernel's version (%q)", clip(p.Release, 64))
	case maj < MinKernelMajor || (maj == MinKernelMajor && min < MinKernelMinor):
		return fmt.Sprintf("the kernel is %d.%d; OBI needs %d.%d or newer", maj, min, MinKernelMajor, MinKernelMinor)
	case !p.HasBTF:
		return "the kernel has no BTF type information (" + BTFPath + " is missing); OBI needs it"
	}
	if got := Arch(p.Machine); want != "" && got != want {
		return fmt.Sprintf("the machine is %s and this install's OBI is for %s", clip(p.Machine, 32), want)
	}
	return ""
}

// ParseKernel reads "6.6.87.2-microsoft-standard-WSL2" as 6 and 6.
func ParseKernel(release string) (major, minor int, ok bool) {
	parts := strings.SplitN(release, ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	digits := parts[1]
	for i, r := range digits {
		if r < '0' || r > '9' {
			digits = digits[:i]
			break
		}
	}
	minor, err = strconv.Atoi(digits)
	if err != nil {
		return 0, 0, false
	}
	return major, minor, true
}

func clip(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// Program is OBI as the daemon holds it.
type Program struct {
	Path   string
	Size   int64
	SHA256 string
	Arch   string // the architecture of the program: this one's (runtime.GOARCH)
}

var progMu sync.Mutex
var progCache struct {
	path  string
	size  int64
	mtime time.Time
	sum   string
}

// Locate finds the program (ProgramPath, else beside the running executable), checks it is a plain file of a sane size, and computes its SHA-256 (read in blocks;
// kept until the file changes). A computer whose architecture OBI is not built for has none.
func Locate() (Program, error) {
	arch := Arch(runtime.GOARCH)
	if arch == "" {
		return Program{}, fmt.Errorf("OBI is not built for %s", runtime.GOARCH)
	}
	cands := []string{ProgramPath}
	if exe, err := os.Executable(); err == nil {
		cands = append(cands, filepath.Join(filepath.Dir(exe), "obi"))
	}
	for _, c := range cands {
		st, err := os.Stat(c)
		if err != nil || !st.Mode().IsRegular() || st.Size() < MinSize || st.Size() > MaxSize {
			continue
		}
		sum, err := digest(c, st.Size(), st.ModTime())
		if err != nil {
			return Program{}, err
		}
		return Program{Path: c, Size: st.Size(), SHA256: sum, Arch: arch}, nil
	}
	return Program{}, ErrNoProgram
}

func digest(path string, size int64, mtime time.Time) (string, error) {
	progMu.Lock()
	defer progMu.Unlock()
	if progCache.path == path && progCache.size == size && progCache.mtime.Equal(mtime) {
		return progCache.sum, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("OBI: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("OBI: %w", err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	progCache.path, progCache.size, progCache.mtime, progCache.sum = path, size, mtime, sum
	return sum, nil
}

// ValidSHA256 says whether s is 64 lowercase hexadecimal digits.
func ValidSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}
