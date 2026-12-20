package api

import (
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// One row for each kind of key the list judges: the verdict, and the class that says why.
func TestCheckIncusKeyTable(t *testing.T) {
	for _, c := range []struct {
		key, value string
		safe       bool
		class      string
	}{
		// Safe, by class.
		{"environment.HTTP_PROXY", "http://x:3128", true, IncusClassEnvironment},
		{"environment.A_1", "", true, IncusClassEnvironment},
		{"user.note", "anything", true, IncusClassUser},
		{"user.team.owner", "x", true, IncusClassUser},
		{"user.user-data", "#cloud-config\n", true, IncusClassCloudInit},
		{"cloud-init.vendor-data", "#cloud-config\n", true, IncusClassCloudInit},
		{"limits.cpu.allowance", "50%", true, IncusClassLimits},
		{"limits.cpu.allowance", "25ms/100ms", true, IncusClassLimits},
		{"limits.cpu.priority", "3", true, IncusClassLimits},
		{"limits.memory.swap", "false", true, IncusClassLimits},
		{"limits.memory.oom_priority", "-500", true, IncusClassLimits},
		{"limits.processes", "4096", true, IncusClassLimits},
		{"limits.kernel.nofile", "65536", true, IncusClassLimits},
		{"limits.kernel.core", "unlimited", true, IncusClassLimits},
		{"boot.host_shutdown_timeout", "60", true, IncusClassBoot},
		{"boot.host_shutdown_action", "force-stop", true, IncusClassBoot},
		{"snapshots.schedule", "@daily", true, IncusClassSnapshots},
		{"snapshots.schedule", "0 3 * * *", true, IncusClassSnapshots},
		{"snapshots.schedule", "*/15 * * * *", true, IncusClassSnapshots},
		{"snapshots.expiry", "2w", true, IncusClassSnapshots},
		{"snapshots.pattern", "nightly-%d", true, IncusClassSnapshots},
		{"security.secureboot", "false", true, IncusClassFirmware},
		{"security.csm", "true", true, IncusClassFirmware},
		{"security.agent.metrics", "false", true, IncusClassAgent},

		// On the list, the value outside the bounds: held, as a value.
		{"limits.cpu.priority", "11", false, IncusHeldValue},
		{"limits.cpu.allowance", "150%", false, IncusHeldValue},
		{"limits.cpu.allowance", "200ms/100ms", false, IncusHeldValue},
		{"limits.processes", "0", false, IncusHeldValue},
		{"limits.kernel.rtprio", "99", false, IncusHeldValue},
		{"limits.kernel.nofile", "unlimited", false, IncusHeldValue},
		{"limits.kernel.nofile", "99999999999", false, IncusHeldValue},
		{"boot.host_shutdown_action", "stateful-stop", false, IncusHeldValue},
		{"snapshots.schedule", "* * * * *", false, IncusHeldValue},
		{"snapshots.schedule", "*/1 * * * *", false, IncusHeldValue},
		{"snapshots.schedule", "0-59 * * * *", false, IncusHeldValue},
		{"snapshots.schedule", "whenever", false, IncusHeldValue},
		{"snapshots.pattern", "{{ creation_date|date:'x' }}", false, IncusHeldValue},
		{"security.secureboot", "maybe", false, IncusHeldValue},
		{"environment.1BAD", "x", false, IncusHeldValue},

		// Not on the list, by class.
		{"raw.lxc", "lxc.net.1.type=phys", false, IncusHeldRaw},
		{"raw.qemu", "-device x", false, IncusHeldRaw},
		{"raw.apparmor", "x", false, IncusHeldRaw},
		{"raw.seccomp", "x", false, IncusHeldRaw},
		{"security.privileged", "true", false, IncusHeldPrivilege},
		{"security.nesting", "true", false, IncusHeldPrivilege},
		{"security.syscalls.intercept.mount", "true", false, IncusHeldPrivilege},
		{"security.idmap.isolated", "true", false, IncusHeldPrivilege},
		{"security.protection.delete", "true", false, IncusHeldManagement},
		{"security.guestapi", "false", false, IncusHeldManagement},
		{"security.sev", "true", false, IncusHeldHost},
		{"linux.kernel_modules", "br_netfilter", false, IncusHeldHost},
		{"linux.sysctl.net.ipv4.ip_forward", "1", false, IncusHeldHost},
		{"nvidia.runtime", "true", false, IncusHeldHost},
		{"limits.hugepages.2MB", "1GiB", false, IncusHeldHost},
		{"limits.cpu.nodes", "0", false, IncusHeldHost},
		{"boot.autorestart", "true", false, IncusHeldManagement},
		{"boot.autostart.priority", "5", false, IncusHeldManagement},
		{"migration.incremental.memory", "true", false, IncusHeldManagement},
		{"user.network-config", "version: 2", false, IncusHeldNetwork},
		{"cloud-init.network-config", "version: 2", false, IncusHeldNetwork},
		{"agent.nic_config", "true", false, IncusHeldNetwork},
		{"systemd.credential.x", "y", false, IncusHeldUnchecked},
		{"security.something.new", "x", false, IncusHeldUnchecked},
		{"limits.something.new", "x", false, IncusHeldUnchecked},
		{"nonsense", "x", false, IncusHeldUnknown},
		{"zfs.thing", "x", false, IncusHeldUnknown},
	} {
		v := CheckIncusKey(c.key, c.value)
		if v.Safe != c.safe || v.Class != c.class {
			t.Errorf("%s=%q: safe %v class %q, want %v %q (%s)", c.key, c.value, v.Safe, v.Class, c.safe, c.class, v.Reason)
		}
		if !v.Safe && v.Reason == "" {
			t.Errorf("%s=%q is held with no reason to show", c.key, c.value)
		}
	}
}

// Nothing the list calls safe can be a key that the isolation rule or the daemon's own list names: the three tables never overlap.
func TestIncusTablesDoNotOverlap(t *testing.T) {
	for _, r := range IncusAllowRules() {
		probe := r.Key
		if strings.HasSuffix(r.Key, "*") {
			probe = strings.TrimSuffix(r.Key, "*") + "x"
		}
		if ReservedIncusKey(probe) {
			t.Errorf("the list has %s, which is the daemon's own", r.Key)
		}
		if IncusKeyEscapesIsolation(probe) {
			t.Errorf("the list has %s, which could undo isolation", r.Key)
		}
	}
	for _, h := range IncusHeldRules() {
		if h.Reason == "" || h.Class == "" {
			t.Errorf("held rule %s has no class or reason", h.Key)
		}
	}
	// Whatever escapes isolation is not on the list, whatever the value.
	for _, k := range []string{"raw.lxc", "raw.qemu", "raw.qemu.conf", "raw.qemu.qmp.early", "raw.qemu.scriptlet", "raw.apparmor", "raw.seccomp", "security.privileged",
		"security.syscalls.deny", "security.bpffs.path", "initial.secureboot.pk", "initial.nvram.x.y", "linux.kernel_modules", "agent.nic_config"} {
		if !IncusKeyEscapesIsolation(k) {
			t.Errorf("%s should be refused on an isolated machine", k)
		}
		if CheckIncusKey(k, "x").Safe {
			t.Errorf("%s must not be on the list", k)
		}
	}
	// The values in the table of the daemon's own keys are the daemon's own.
	for _, k := range []string{"user.wei.managed", "volatile.eth0.hwaddr", "image.os", "raw.idmap", "limits.cpu", "limits.memory", "boot.autostart", "migration.stateful"} {
		if !ReservedIncusKey(k) {
			t.Errorf("%s should be the daemon's own", k)
		}
	}
}

func TestCheckIncusPattern(t *testing.T) {
	for _, p := range []string{"limits.hugepages.2MB", "linux.sysctl.*", "raw.lxc", "user.x", "security.nesting"} {
		if err := CheckIncusPattern(p); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}
	for _, p := range []string{"", "*", "a*b", "user.wei.*", "user.wei.managed", "volatile.*", "volatile.eth0.hwaddr", "image.*", "raw.idmap", "limits.cpu", "boot.autostart", "bad key", "migration.stateful", "-x"} {
		if err := CheckIncusPattern(p); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
	if !MatchIncusPattern("linux.sysctl.*", "linux.sysctl.vm.x") || MatchIncusPattern("linux.sysctl.*", "linux.sysctl") || MatchIncusPattern("limits.x", "limits.xy") {
		t.Error("MatchIncusPattern is wrong")
	}
}

func machineWith(iso Isolation, cfg map[string]string) MachineSpec {
	m := MachineSpec{Name: "a", Box: "ubuntu", IncusConfig: cfg}
	if iso != IsolationNone {
		m.Egress = &EgressSpec{Isolation: iso}
	}
	return m
}

func specErrs(t *testing.T, m MachineSpec, force Isolation) FieldErrors {
	t.Helper()
	data, err := json.Marshal(EnvironmentSpec{Machines: []MachineSpec{m}})
	if err != nil {
		t.Fatal(err)
	}
	_, errs := DecodeEnvironmentSpec(data, SpecOptions{ForceIsolation: force})
	return errs
}

// A hostile Vagrantfile: the daemon's own labels, and raw.lxc on an isolated machine, are refused naming the field; raw.lxc on a machine that is
// not isolated is accepted (it becomes a proposal), and so is any key that is merely not on the list.
func TestSpecRefusesWhatCanNeverBeApplied(t *testing.T) {
	has := func(errs FieldErrors, ptr string) bool {
		for _, e := range errs {
			if e.Pointer == ptr {
				return true
			}
		}
		return false
	}
	for _, k := range []string{"user.wei.managed", "user.wei.environment", "volatile.eth0.hwaddr", "image.os", "raw.idmap", "limits.cpu", "boot.autostart"} {
		if errs := specErrs(t, machineWith(IsolationNone, map[string]string{k: "x"}), IsolationNone); !has(errs, "/machines/0/incus_config/"+k) {
			t.Errorf("%s: not refused naming the field: %v", k, errs)
		}
	}
	for _, iso := range []Isolation{IsolationPeers, IsolationAlone} {
		for _, k := range []string{"raw.lxc", "raw.qemu", "security.privileged", "security.syscalls.allow", "linux.kernel_modules", "initial.secureboot.pk", "agent.nic_config"} {
			errs := specErrs(t, machineWith(iso, map[string]string{k: "x"}), IsolationNone)
			if !has(errs, "/machines/0/incus_config/"+k) {
				t.Errorf("%s on %s: not refused: %v", k, iso, errs)
			}
			for _, e := range errs {
				if e.Pointer == "/machines/0/incus_config/"+k && e.Code != CodeIncusConfigRefused {
					t.Errorf("%s: code %q", k, e.Code)
				}
			}
		}
	}
	// The daemon's egress.force_isolation makes a machine that says nothing isolated, and its keys are judged as an isolated machine's.
	if errs := specErrs(t, machineWith(IsolationNone, map[string]string{"raw.lxc": "x"}), IsolationPeers); !has(errs, "/machines/0/incus_config/raw.lxc") {
		t.Errorf("raw.lxc under force_isolation is not refused: %v", errs)
	}
	// Not isolated: not on the list is not an error. It is a proposal.
	if errs := specErrs(t, machineWith(IsolationNone, map[string]string{"raw.lxc": "x", "security.nesting": "true", "linux.sysctl.a": "1", "nonsense": "1", "limits.cpu.priority": "99"}), IsolationNone); len(errs) != 0 {
		t.Errorf("keys that are only not on the list were refused: %v", errs)
	}
	// An isolated machine can have a key that is only not on the list.
	if errs := specErrs(t, machineWith(IsolationPeers, map[string]string{"security.nesting": "true"}), IsolationNone); len(errs) != 0 {
		t.Errorf("security.nesting on an isolated machine is refused: %v", errs)
	}
	big := map[string]string{}
	for i := 0; i <= MaxIncusConfigKeys; i++ {
		big["user.k"+strings.Repeat("a", i%5)+string(rune('a'+i%26))+string(rune('a'+i/26))] = "x"
	}
	if errs := specErrs(t, machineWith(IsolationNone, big), IsolationNone); !has(errs, "/machines/0/incus_config") {
		t.Errorf("65 keys accepted: %v", errs)
	}
}

func TestIncusConfigDecisionIsChecked(t *testing.T) {
	for _, c := range []struct {
		what    string
		d       IncusConfigDecision
		pointer string
	}{
		{"no keys", IncusConfigDecision{Decision: "allow"}, "/keys"},
		{"a key twice", IncusConfigDecision{Decision: "allow", Keys: []IncusConfigKV{{Key: "a", Value: "1"}, {Key: "a", Value: "2"}}}, "/keys/1/key"},
		{"a daemon key", IncusConfigDecision{Decision: "allow", Keys: []IncusConfigKV{{Key: "user.wei.x", Value: "1"}}}, "/keys/0/key"},
		{"a volatile key", IncusConfigDecision{Decision: "allow", Keys: []IncusConfigKV{{Key: "volatile.x", Value: "1"}}}, "/keys/0/key"},
	} {
		if errs := c.d.Validate(); len(errs) == 0 || errs[0].Pointer != c.pointer {
			t.Errorf("%s: want %s, got %v", c.what, c.pointer, errs)
		}
	}
	if errs := (IncusConfigDecision{Decision: "allow", Keys: []IncusConfigKV{{Key: "raw.lxc", Value: "x"}}}).Validate(); len(errs) != 0 {
		t.Errorf("a plain decision refused: %v", errs)
	}
	// The decoder knows the enum.
	var d IncusConfigDecision
	if errs := DecodeRequest([]byte(`{"decision":"yes","keys":[{"key":"a","value":"b"}]}`), &d); len(errs) == 0 || errs[0].Pointer != "/decision" {
		t.Errorf("an unknown decision: %v", errs)
	}
}

// What the daemon sends for incus_config is what api/openapi.yaml says.
func TestIncusConfigJSONMatchesTheContract(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string                  `yaml:"required"`
				Properties map[string]map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	held := IncusConfigHeld{Key: "k", Value: "v", Class: IncusHeldRaw, Reason: "r", State: IncusHeldPending}
	allowed := IncusConfigAllowed{Key: "k", Value: "v", By: "web", At: time.Unix(0, 0)}
	kv := IncusConfigKV{Key: "k", Value: "v"}
	for _, c := range []struct {
		schema     string
		full, zero any
	}{
		{"IncusConfigKV", kv, IncusConfigKV{}},
		{"IncusConfigHeld", held, IncusConfigHeld{}},
		{"IncusConfigAllowed", allowed, IncusConfigAllowed{}},
		{"MachineIncusConfig", MachineIncusConfig{Held: []IncusConfigHeld{held}, Allowed: []IncusConfigAllowed{allowed}}, MachineIncusConfig{}},
		{"IncusConfigState", IncusConfigState{Environment: "e", Machine: "m", Isolated: true, Applied: []IncusConfigKV{kv}, Held: []IncusConfigHeld{held}, Allowed: []IncusConfigAllowed{allowed}, Refused: []IncusConfigKV{kv}}, IncusConfigState{}},
		{"IncusConfigDecision", IncusConfigDecision{Decision: "allow", Keys: []IncusConfigKV{kv}}, IncusConfigDecision{}},
		{"IncusAllowRule", IncusAllowRule{Key: "k", Class: "user", Bounds: "b"}, IncusAllowRule{}},
		{"IncusHeldRule", IncusHeldRule{Key: "k", Class: "raw", Reason: "r"}, IncusHeldRule{}},
		{"IncusConfigAllowlist", IncusConfigAllowlist{Safe: []IncusAllowRule{}, Extra: []string{}, Held: []IncusHeldRule{}, Never: []string{}, IsolatedNever: []string{}}, IncusConfigAllowlist{}},
	} {
		sch, ok := doc.Components.Schemas[c.schema]
		if !ok {
			t.Fatalf("the contract has no schema %s", c.schema)
		}
		keys := func(v any) []string {
			b, _ := json.Marshal(v)
			var m map[string]json.RawMessage
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			var ks []string
			for k := range m {
				ks = append(ks, k)
			}
			sort.Strings(ks)
			return ks
		}
		zero := keys(c.zero)
		for _, r := range sch.Required {
			if !slices.Contains(zero, r) {
				t.Errorf("%s: the contract requires %q but a zero value does not send it: sent %v", c.schema, r, zero)
			}
		}
		for _, k := range keys(c.full) {
			if _, ok := sch.Properties[k]; !ok {
				t.Errorf("%s: %q is sent but the contract does not describe it", c.schema, k)
			}
		}
		for p := range sch.Properties {
			if !slices.Contains(keys(c.full), p) {
				t.Errorf("%s: the contract describes %q but a full value never sends it", c.schema, p)
			}
		}
	}
	// The machine's view has the field.
	if _, ok := doc.Components.Schemas["Machine"].Properties["incus_config"]; !ok {
		t.Error("the contract's Machine has no incus_config")
	}
}
