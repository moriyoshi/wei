package api

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The Incus options of a machine (`incus_config` in a Vagrantfile) and the list of those that are safe to apply without asking
// (.agents/docs/design/incus-config-allowlist.md, docs/configuration.md). A key that is on the list is applied; one that is not is a
// proposal that waits for a person, and the machine is made without it. A key that is the daemon's own is refused. This file is the one
// place that says which is which: the validation of a spec, the engines and the documents read it.

// The classes of the keys that are on the list (IncusConfigAllowed.Class and the allowlist route).
const (
	IncusClassEnvironment = "environment"
	IncusClassUser        = "user"
	IncusClassCloudInit   = "cloud-init"
	IncusClassLimits      = "limits"
	IncusClassBoot        = "boot"
	IncusClassSnapshots   = "snapshots"
	IncusClassFirmware    = "firmware"
	IncusClassAgent       = "agent"
)

// The classes of the keys that are not on the list, with the reason that is shown for each (IncusConfigHeld.Class).
const (
	// IncusHeldRaw: the raw.* keys, which hand Incus's own configuration to the instance.
	IncusHeldRaw = "raw"
	// IncusHeldPrivilege: keys that raise the privilege of the instance or loosen what confines it.
	IncusHeldPrivilege = "privilege"
	// IncusHeldHost: keys that reach the host's kernel, hardware or pools.
	IncusHeldHost = "host"
	// IncusHeldNetwork: keys that change the instance's network set-up, which isolation and the private networks rely on.
	IncusHeldNetwork = "network"
	// IncusHeldManagement: keys that stop or confuse the daemon's management of the instance.
	IncusHeldManagement = "management"
	// IncusHeldUnchecked: keys that Incus has and that nobody has judged: not known to be harmless.
	IncusHeldUnchecked = "unchecked"
	// IncusHeldUnknown: not a key of Incus's instance options that this daemon knows.
	IncusHeldUnknown = "unknown"
	// IncusHeldValue: a key that is on the list, with a value that is not within the bounds of the list.
	IncusHeldValue = "value"
)

// The states of a held key.
const (
	// IncusHeldPending: nobody has answered; it is on the machine's card.
	IncusHeldPending = "pending"
	// IncusHeldDeclined: a person said no; it stays out of the machine and is not asked about again while the Vagrantfile says the same.
	IncusHeldDeclined = "declined"
)

// The decisions on held keys (IncusConfigDecision.Decision).
const (
	IncusDecisionAllow   = "allow"
	IncusDecisionDecline = "decline"
	IncusDecisionRevoke  = "revoke"
)

// CodeIncusConfigChanged is the code of a decision about a key (or a value) that the machine's spec no longer has or no longer asks pending (409).
const CodeIncusConfigChanged = "incus_config_changed"

// CodeIncusConfigRefused is the code of a field error: a key that is never applied (the daemon's own, or one that would undo the
// isolation of an isolated machine) (400).
const CodeIncusConfigRefused = "incus_config_refused"

// MaxIncusConfigKeys is the most keys in one machine's incus_config.
const MaxIncusConfigKeys = 64

// MaxIncusConfigDecisionKeys bounds a decision.
const MaxIncusConfigDecisionKeys = MaxIncusConfigKeys

// incusRule is a line of the table: the keys it covers (an exact key, or every key that begins with it when prefix), the class, a
// sentence for the bounds the list puts on the value, and the check of the value ("" when it is within them).
type incusRule struct {
	key    string
	prefix bool
	class  string
	bounds string
	check  func(suffix, value string) string
}

// incusHeld is a line of the table of keys that are not on the list, with the reason shown for them.
type incusHeld struct {
	key    string
	prefix bool
	class  string
	why    string
}

func boolValue(_, v string) string {
	switch v {
	case "true", "false", "1", "0", "yes", "no", "on", "off":
		return ""
	}
	return "is true or false"
}

func intRange(lo, hi int) func(string, string) string {
	return func(_, v string) string {
		n, err := strconv.Atoi(v)
		if err != nil || n < lo || n > hi || v != strconv.Itoa(n) {
			return fmt.Sprintf("is a whole number from %d to %d", lo, hi)
		}
		return ""
	}
}

func oneOf(words ...string) func(string, string) string {
	return func(_, v string) string {
		if slices.Contains(words, v) {
			return ""
		}
		return "is " + strings.Join(words, " or ")
	}
}

var (
	cpuAllowancePct = regexp.MustCompile(`^([0-9]{1,3})%$`)
	cpuAllowanceMS  = regexp.MustCompile(`^([0-9]{1,6})ms/([0-9]{1,6})ms$`)
	envSuffix       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	expiryValue     = regexp.MustCompile(`^[0-9SMHdwmy ]{1,40}$`)
	patternValue    = regexp.MustCompile(`^[A-Za-z0-9_.%-]{1,64}$`)
	cronField       = regexp.MustCompile(`^[0-9*/,-]{1,40}$`)
	rlimitValue     = regexp.MustCompile(`^[0-9]{1,10}$`)
	// minuteField: a minute, a short list of minutes, or a step of five or more. Not * and not a range, which are every minute.
	minuteField = regexp.MustCompile(`^([0-9]{1,2}(,[0-9]{1,2}){0,5}|\*/[0-9]{1,2})$`)
)

func checkCPUAllowance(_, v string) string {
	if m := cpuAllowancePct.FindStringSubmatch(v); m != nil {
		if n, _ := strconv.Atoi(m[1]); n >= 1 && n <= 100 {
			return ""
		}
	}
	if m := cpuAllowanceMS.FindStringSubmatch(v); m != nil {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		if a >= 1 && a <= b {
			return ""
		}
	}
	return "is a share from 1% to 100%, or a quota such as 50ms/100ms that is not more than the period"
}

// rlimits that a spec may set: the figures a program meets in ordinary use. The realtime and the memory-locking ones are not here.
var rlimitNames = []string{"nofile", "nproc", "core", "stack", "sigpending", "locks", "fsize"}

func checkRlimit(name, v string) string {
	if !slices.Contains(rlimitNames, name) {
		return "is limits.kernel." + strings.Join(rlimitNames, ", limits.kernel.")
	}
	if v == "unlimited" && name == "core" {
		return ""
	}
	if !rlimitValue.MatchString(v) {
		return "is a whole number (or unlimited, for core)"
	}
	if n, _ := strconv.ParseInt(v, 10, 64); n > 1<<31-1 {
		return "is at most 2147483647"
	}
	return ""
}

func checkEnvVar(name, v string) string {
	if !envSuffix.MatchString(name) {
		return "has a name that is not an environment variable's (letters, digits and underscores, not beginning with a digit)"
	}
	if strings.ContainsRune(v, 0) {
		return "has a value with a NUL character"
	}
	return ""
}

// checkSchedule judges snapshots.schedule: aliases, or five-field cron expressions that do not run more often than every five minutes
// (a snapshot a minute fills the pool).
func checkSchedule(_, v string) string {
	if v == "" {
		return ""
	}
	for _, expr := range strings.Split(v, ",") {
		expr = strings.TrimSpace(expr)
		switch expr {
		case "@hourly", "@daily", "@midnight", "@weekly", "@monthly", "@annually", "@yearly":
			continue
		}
		f := strings.Fields(expr)
		if len(f) != 5 {
			return "is a cron expression of five fields, or @hourly, @daily, @weekly, @monthly or @yearly, separated by commas"
		}
		for _, x := range f {
			if !cronField.MatchString(x) {
				return "is a cron expression of five fields"
			}
		}
		if !minuteField.MatchString(f[0]) || strings.HasPrefix(f[0], "*/") && atoiOr(f[0][2:], 0) < 5 {
			return "runs more often than every five minutes"
		}
	}
	return ""
}

func atoiOr(s string, def int) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

// incusSafe is the list: what a Vagrantfile may set without anybody being asked. Each class is argued in
// .agents/docs/design/incus-config-allowlist.md; the short version is that the key changes only the guest, or only lowers or shapes
// what the instance may use, or only labels it, and cannot give it a device, a path, a network, a privilege or the host's attention.
var incusSafe = []incusRule{
	{key: "environment.", prefix: true, class: IncusClassEnvironment, bounds: "a variable name and a value", check: checkEnvVar},
	{key: "user.user-data", class: IncusClassCloudInit},
	{key: "user.vendor-data", class: IncusClassCloudInit},
	{key: "cloud-init.user-data", class: IncusClassCloudInit},
	{key: "cloud-init.vendor-data", class: IncusClassCloudInit},
	{key: "limits.cpu.allowance", class: IncusClassLimits, bounds: "1% to 100%, or a quota not above its period", check: checkCPUAllowance},
	{key: "limits.cpu.priority", class: IncusClassLimits, bounds: "0 to 10", check: intRange(0, 10)},
	{key: "limits.disk.priority", class: IncusClassLimits, bounds: "0 to 10", check: intRange(0, 10)},
	{key: "limits.memory.enforce", class: IncusClassLimits, bounds: "hard or soft", check: oneOf("hard", "soft")},
	{key: "limits.memory.oom_priority", class: IncusClassLimits, bounds: "-1000 to 1000", check: intRange(-1000, 1000)},
	{key: "limits.memory.swap", class: IncusClassLimits, bounds: "true or false", check: boolValue},
	{key: "limits.memory.swap.priority", class: IncusClassLimits, bounds: "0 to 10", check: intRange(0, 10)},
	{key: "limits.processes", class: IncusClassLimits, bounds: "1 to 4194304", check: intRange(1, 4194304)},
	{key: "limits.kernel.", prefix: true, class: IncusClassLimits, bounds: "nofile, nproc, core, stack, sigpending, locks or fsize, up to 2147483647", check: checkRlimit},
	{key: "boot.host_shutdown_action", class: IncusClassBoot, bounds: "stop or force-stop", check: oneOf("stop", "force-stop")},
	{key: "boot.host_shutdown_timeout", class: IncusClassBoot, bounds: "1 to 3600 seconds", check: intRange(1, 3600)},
	{key: "boot.stop.priority", class: IncusClassBoot, bounds: "-1000 to 1000", check: intRange(-1000, 1000)},
	{key: "snapshots.schedule", class: IncusClassSnapshots, bounds: "no oftener than every five minutes", check: checkSchedule},
	{key: "snapshots.schedule.stopped", class: IncusClassSnapshots, bounds: "true or false", check: boolValue},
	{key: "snapshots.expiry", class: IncusClassSnapshots, bounds: "a duration such as 1d or 2w", check: func(_, v string) string {
		if v == "" || expiryValue.MatchString(v) {
			return ""
		}
		return "is a duration such as 1d, 2w or 1M 2d"
	}},
	{key: "snapshots.expiry.manual", class: IncusClassSnapshots, bounds: "a duration such as 1d or 2w", check: func(_, v string) string {
		if v == "" || expiryValue.MatchString(v) {
			return ""
		}
		return "is a duration such as 1d, 2w or 1M 2d"
	}},
	{key: "snapshots.pattern", class: IncusClassSnapshots, bounds: "letters, digits and _ . % -, no template", check: func(_, v string) string {
		if patternValue.MatchString(v) {
			return ""
		}
		return "is letters, digits and _ . % - (a template with {{ }} is not on the list)"
	}},
	{key: "security.secureboot", class: IncusClassFirmware, bounds: "true or false", check: boolValue},
	{key: "security.csm", class: IncusClassFirmware, bounds: "true or false", check: boolValue},
	{key: "security.agent.metrics", class: IncusClassAgent, bounds: "true or false", check: boolValue},
}

// incusUserSafe: user.* is the one open class (Incus keeps it for what the person wants to store; it does nothing). The exceptions are
// the cloud-init network seed, which re-addresses the guest, and the daemon's own prefixes (ReservedIncusKey, refused before this).
const incusUserClass = IncusClassUser

// incusNotSafe says why a key that is not on the list is not. The order matters: the first line that matches is the reason.
var incusNotSafe = []incusHeld{
	{"raw.", true, IncusHeldRaw, "hands Incus's own configuration to the instance (LXC lines, QEMU arguments, AppArmor or seccomp profiles, QMP commands): it can add devices, networks and mounts that the daemon and its isolation never saw, or take the confinement away"},
	{"security.privileged", false, IncusHeldPrivilege, "runs the container's root as the host's root: a break out of the container is a break into the host"},
	{"security.nesting", false, IncusHeldPrivilege, "lets the instance run containers and VMs of its own and loosens the confinement it runs under (a box of the catalog that needs it asks for it by name)"},
	{"security.syscalls.", true, IncusHeldPrivilege, "changes which system calls the container may make, or makes the host carry some out for it"},
	{"security.bpffs.", true, IncusHeldPrivilege, "lends the instance parts of the host's BPF subsystem"},
	{"security.idmap.", true, IncusHeldPrivilege, "changes which host user ids the instance's users are, and with them what they can touch"},
	{"security.selinux.", true, IncusHeldPrivilege, "changes the SELinux label the instance runs under"},
	{"security.tags", false, IncusHeldPrivilege, "is read by Incus's authorization: a tag can give a person or a client access to the instance"},
	{"security.guestapi", true, IncusHeldManagement, "changes what the instance may ask Incus through /dev/incus, which the daemon's own set-up uses"},
	{"security.protection.", true, IncusHeldManagement, "makes Incus refuse to start, delete or shift the instance, so that the daemon's own operations on it fail"},
	{"security.sev", true, IncusHeldHost, "needs the host's AMD SEV hardware and changes the machine's memory encryption"},
	{"security.iommu", false, IncusHeldHost, "adds a virtual IOMMU, which needs the host's support and changes how the VM sees devices"},
	{"initial.", true, IncusHeldHost, "writes the VM's firmware variables (Secure Boot keys, NVRAM): it changes what the machine trusts when it boots"},
	{"linux.kernel_modules", false, IncusHeldHost, "loads kernel modules into the host's kernel"},
	{"linux.sysctl.", true, IncusHeldHost, "sets a sysctl for the container, and a sysctl that is not namespaced is the host's"},
	{"nvidia.", true, IncusHeldHost, "passes the host's NVIDIA and CUDA libraries into the container"},
	{"limits.hugepages.", true, IncusHeldHost, "takes memory from the host's pool of huge pages, which is shared and outside the memory limit"},
	{"limits.memory.hugepages", false, IncusHeldHost, "backs the VM with the host's huge pages, which are shared and outside the memory limit"},
	{"limits.memory.hotplug", false, IncusHeldHost, "lets the VM's memory grow past what the machine's memory says"},
	{"limits.cpu.nodes", false, IncusHeldHost, "pins the instance to NUMA nodes of the host, which it may not have"},
	{"boot.autostart", true, IncusHeldManagement, "is the daemon's: it decides what runs after the host restarts"},
	{"boot.autorestart", false, IncusHeldManagement, "makes Incus restart the instance behind the daemon's back, which it then takes for a crash"},
	{"boot.pxe", false, IncusHeldManagement, "makes the VM boot from the network, which the daemon's set-up does not expect"},
	{"boot.kernel.cmdline", false, IncusHeldManagement, "replaces the kernel command line of a direct kernel boot"},
	{"migration.", true, IncusHeldManagement, "is about stateful stops and migration, which the daemon uses for suspend and decides itself"},
	{"cluster.", true, IncusHeldManagement, "is about how a cluster moves the instance"},
	{"oci.", true, IncusHeldManagement, "changes what an application container runs (entry point, user, directory)"},
	{"agent.nic_config", false, IncusHeldNetwork, "renames the guest's network cards and sets their MTU after the instance's devices, which the private networks and isolation set up"},
	{"user.network-config", false, IncusHeldNetwork, "is the cloud-init network seed: it re-addresses the guest, which private networks and isolation do from outside"},
	{"cloud-init.network-config", false, IncusHeldNetwork, "is the cloud-init network seed: it re-addresses the guest, which private networks and isolation do from outside"},
	{"smbios11.", true, IncusHeldUnchecked, "passes data into the VM's firmware tables (nobody has checked what a guest does with it)"},
	{"systemd.credential", true, IncusHeldUnchecked, "passes credentials to systemd in the guest (they can grant logins, and are stored in the instance's configuration)"},
}

// IncusKeyVerdict is what the list says of a key and a value.
type IncusKeyVerdict struct {
	// Safe: it is on the list, and the value is within its bounds.
	Safe bool
	// Class is the class of a safe key, or the class of the reason a key is held (IncusHeld...).
	Class string
	// Reason says why a key that is not safe is held, in a sentence that continues "KEY ...".
	Reason string
}

// CheckIncusKey judges one key and value against the built-in list. It does not know the daemon's own keys (ReservedIncusKey: refused
// before this is asked) nor the daemon's additions to the list (the service adds them).
func CheckIncusKey(key, value string) IncusKeyVerdict {
	for _, r := range incusSafe {
		if r.prefix && strings.HasPrefix(key, r.key) || !r.prefix && key == r.key {
			if r.check != nil {
				suffix := strings.TrimPrefix(key, r.key)
				if why := r.check(suffix, value); why != "" {
					return IncusKeyVerdict{Class: IncusHeldValue, Reason: "has a value that is not within the bounds of the list: it " + why}
				}
			}
			return IncusKeyVerdict{Safe: true, Class: r.class}
		}
	}
	for _, h := range incusNotSafe {
		if h.prefix && strings.HasPrefix(key, h.key) || !h.prefix && key == h.key {
			return IncusKeyVerdict{Class: h.class, Reason: h.why}
		}
	}
	if strings.HasPrefix(key, "user.") {
		return IncusKeyVerdict{Safe: true, Class: incusUserClass}
	}
	if strings.HasPrefix(key, "limits.") || strings.HasPrefix(key, "security.") || strings.HasPrefix(key, "boot.") || strings.HasPrefix(key, "snapshots.") || strings.HasPrefix(key, "linux.") {
		return IncusKeyVerdict{Class: IncusHeldUnchecked, Reason: "is an option of Incus that nobody has judged yet: it is not known to be harmless"}
	}
	return IncusKeyVerdict{Class: IncusHeldUnknown, Reason: "is not an instance option that this daemon knows (a typing mistake, or an option newer than the daemon)"}
}

// IncusKeyEscapesIsolation says that a key, applied, could undo the isolation of a machine (egress.isolation peers or alone, or the daemon's
// egress.force_isolation): it is refused for such a machine whatever a person would say, because isolation is the daemon's promise and
// not the Vagrantfile's. These keys change what confines the instance or give it devices, so a machine that has them can have a way out the
// bridge's rules never see.
func IncusKeyEscapesIsolation(key string) bool {
	switch {
	case strings.HasPrefix(key, "raw."), strings.HasPrefix(key, "security.syscalls."), strings.HasPrefix(key, "security.bpffs."),
		strings.HasPrefix(key, "initial."), key == "security.privileged", key == "linux.kernel_modules", key == "agent.nic_config":
		return true
	}
	return false
}

// IncusAllowRule is a line of the list as the route and the documents show it.
type IncusAllowRule struct {
	Key    string `json:"key"`
	Class  string `json:"class"`
	Bounds string `json:"bounds,omitempty"`
}

// IncusAllowRules is the built-in list in a stable order.
func IncusAllowRules() []IncusAllowRule {
	out := make([]IncusAllowRule, 0, len(incusSafe)+1)
	for _, r := range incusSafe {
		k := r.key
		if r.prefix {
			k += "*"
		}
		out = append(out, IncusAllowRule{Key: k, Class: r.class, Bounds: r.bounds})
	}
	out = append(out, IncusAllowRule{Key: "user.*", Class: incusUserClass, Bounds: "except the daemon's own user.wei.*, and user.network-config"})
	return out
}

// IncusHeldRule is a line of the table of keys that are not on the list.
type IncusHeldRule struct {
	Key    string `json:"key"`
	Class  string `json:"class"`
	Reason string `json:"reason"`
}

// IncusHeldRules is the table of keys that are not on the list, with the reason of each.
func IncusHeldRules() []IncusHeldRule {
	out := make([]IncusHeldRule, 0, len(incusNotSafe))
	for _, h := range incusNotSafe {
		k := h.key
		if h.prefix {
			k += "*"
		}
		out = append(out, IncusHeldRule{Key: k, Class: h.class, Reason: h.why})
	}
	return out
}

// CheckIncusPattern judges an entry of the daemon's incus_config.allow: an exact key, or a prefix written name.*. The daemon's own keys
// are not entries. (A key that would undo the isolation of an isolated machine may be one: it stays refused for such a machine.)
func CheckIncusPattern(p string) error {
	if !patternKey.MatchString(p) || strings.Contains(strings.TrimSuffix(p, ".*"), "*") {
		return fmt.Errorf("%q is not an Incus config key, or a prefix of keys written name.*", p)
	}
	probe := p
	if base, ok := strings.CutSuffix(p, ".*"); ok {
		probe = base + ".x"
		if ReservedIncusKey(base) {
			return fmt.Errorf("%q is the daemon's own and can't be allowed", p)
		}
	}
	if ReservedIncusKey(probe) {
		return fmt.Errorf("%q is the daemon's own and can't be allowed", p)
	}
	return nil
}

var patternKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.*-]{0,127}$`)

// MatchIncusPattern says whether a key is covered by an entry of incus_config.allow.
func MatchIncusPattern(pattern, key string) bool {
	if base, ok := strings.CutSuffix(pattern, ".*"); ok {
		return strings.HasPrefix(key, base+".")
	}
	return pattern == key
}

// IncusConfigKV is a key and the value a Vagrantfile gives it.
type IncusConfigKV struct {
	Key   string `json:"key" api:"required,keypattern=incuskey,maxlen=128"`
	Value string `json:"value" api:"maxlen=8192"`
}

// IncusConfigHeld is a key of a machine's incus_config that is not applied: it is not on the list, or its value is not within the
// list's bounds.
type IncusConfigHeld struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Class says what kind of reason it is (raw, privilege, host, network, management, unchecked, unknown, value).
	Class string `json:"class"`
	// Reason is the sentence that goes after the key: why it is not on the list.
	Reason string `json:"reason"`
	// State is pending (nobody has answered) or declined.
	State string `json:"state"`
}

// IncusConfigAllowed is a key that a person allowed for the machine, with the value they allowed.
type IncusConfigAllowed struct {
	Key   string    `json:"key"`
	Value string    `json:"value"`
	By    string    `json:"by,omitempty"`
	At    time.Time `json:"at,omitzero"`
}

// MachineIncusConfig is what a machine's view says of the keys of its incus_config that are not on the list: those that wait or were
// declined, and those a person allowed. The machine has none of the first, and has the second. It is absent when there is none of either.
type MachineIncusConfig struct {
	Held    []IncusConfigHeld    `json:"held,omitempty"`
	Allowed []IncusConfigAllowed `json:"allowed,omitempty"`
}

// Empty says there is nothing to show.
func (c *MachineIncusConfig) Empty() bool { return c == nil || len(c.Held) == 0 && len(c.Allowed) == 0 }

// Pending counts the held keys that nobody has answered.
func (c *MachineIncusConfig) Pending() int {
	n := 0
	if c != nil {
		for _, h := range c.Held {
			if h.State == IncusHeldPending {
				n++
			}
		}
	}
	return n
}

// IncusConfigState is GET .../machines/{machine}/incus-config.
type IncusConfigState struct {
	Environment Name                 `json:"environment"`
	Machine     Name                 `json:"machine"`
	Isolated    bool                 `json:"isolated"`
	Applied     []IncusConfigKV      `json:"applied"`
	Held        []IncusConfigHeld    `json:"held"`
	Allowed     []IncusConfigAllowed `json:"allowed"`
	// Refused are the keys that the spec has and that are never applied to this machine (it cannot have been accepted with them: this is what
	// the stored spec says when the daemon's rules changed since).
	Refused []IncusConfigKV `json:"refused,omitempty"`
}

// IncusConfigDecision is the body of POST .../machines/{machine}/incus-config/:decide.
type IncusConfigDecision struct {
	Decision string          `json:"decision" api:"required,enum=allow|decline|revoke"`
	Keys     []IncusConfigKV `json:"keys" api:"required"`
}

// Validate checks a decision.
func (d IncusConfigDecision) Validate() FieldErrors {
	var errs FieldErrors
	if len(d.Keys) == 0 {
		errs = append(errs, FieldError{Pointer: "/keys", Reason: "names at least one key (as shown, with its value)"})
	}
	if len(d.Keys) > MaxIncusConfigDecisionKeys {
		errs = append(errs, FieldError{Pointer: "/keys", Reason: fmt.Sprintf("at most %d keys", MaxIncusConfigDecisionKeys)})
	}
	seen := map[string]bool{}
	for i, k := range d.Keys {
		p := fmt.Sprintf("/keys/%d", i)
		if k.Key == "" {
			errs = append(errs, FieldError{Pointer: p + "/key", Reason: "is empty"})
			continue
		}
		if seen[k.Key] {
			errs = append(errs, FieldError{Pointer: p + "/key", Reason: fmt.Sprintf("%q is named twice", k.Key)})
		}
		seen[k.Key] = true
		if ReservedIncusKey(k.Key) {
			errs = append(errs, FieldError{Pointer: p + "/key", Code: CodeIncusConfigRefused, Reason: fmt.Sprintf("%q is managed by the daemon and can't be allowed", k.Key)})
		}
	}
	return errs
}

// IncusConfigAllowlist is GET /incus-config/allowlist: what the daemon applies without asking, and what it asks about.
type IncusConfigAllowlist struct {
	// Safe is the built-in list.
	Safe []IncusAllowRule `json:"safe"`
	// Extra is what the daemon's configuration adds (incus_config.allow): the administrator's choice, each entry an exact key or name.*.
	Extra []string `json:"extra"`
	// Held is the table of what is not on the list, with the reason of each; a key that is in neither is unknown.
	Held []IncusHeldRule `json:"held"`
	// Never are the keys that are the daemon's own (refused, naming the field) and those that an isolated machine can't have.
	Never []string `json:"never"`
	// IsolatedNever are the keys that an isolated machine can't have, allowed or not.
	IsolatedNever []string `json:"isolated_never"`
}

// IncusNeverKeys describes the keys that are the daemon's own, as patterns.
func IncusNeverKeys() []string {
	return []string{"user.wei.*", "volatile.*", "image.*", "raw.idmap", "limits.cpu", "limits.memory", "boot.autostart", "migration.stateful"}
}

// IncusIsolatedNeverKeys describes, as patterns, the keys that IncusKeyEscapesIsolation says.
func IncusIsolatedNeverKeys() []string {
	return []string{"raw.*", "security.privileged", "security.syscalls.*", "security.bpffs.*", "initial.*", "linux.kernel_modules", "agent.nic_config"}
}

// validateIncusConfig is the spec-time part: the keys that are never applied are refused naming the field. The keys that are merely not
// on the list are not: they are proposals (the daemon asks a person, and the machine is made without them).
func (m *MachineSpec) validateIncusConfig(c *collector, mp string) {
	if len(m.IncusConfig) > MaxIncusConfigKeys {
		c.add(mp+"/incus_config", "at most %d keys", MaxIncusConfigKeys)
	}
	iso := m.EffectiveIsolation()
	if f := c.opts.ForceIsolation; f.Rank() > iso.Rank() {
		iso = f
	}
	for _, k := range sortedStringKeys(m.IncusConfig) {
		switch {
		case ReservedIncusKey(k):
			c.addCode(mp+"/incus_config/"+esc(k), CodeIncusConfigRefused, "%q is managed by the daemon and can't be set", k)
		case iso != IsolationNone && IncusKeyEscapesIsolation(k):
			why := "egress.isolation " + string(iso)
			if m.EffectiveIsolation().Rank() < iso.Rank() {
				why = "the daemon's configuration (egress.force_isolation)"
			}
			c.addCode(mp+"/incus_config/"+esc(k), CodeIncusConfigRefused, "%q could undo the isolation of the machine (%s), and no allowance changes that: remove the key, or the isolation", k, why)
		}
	}
}

func sortedStringKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
