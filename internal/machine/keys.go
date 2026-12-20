package machine

import (
	"encoding/json"
	"time"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/product"
)

// Instance config keys. Everything the daemon records on an instance lives
// under product.ConfigKeyPrefix, which specs may not use, so a key found here
// is ours.
const (
	KeyManaged = product.ConfigKeyPrefix + "managed" // "true" on every instance, network and image we own
	KeyEnv     = product.ConfigKeyPrefix + "environment"
	KeyMachine = product.ConfigKeyPrefix + "machine"
	KeyType    = product.ConfigKeyPrefix + "type"
	// KeyPlugin is on the instance of a plugin (internal/plugin) and never on a machine's: Identity requires KeyMachine, so every walker of
	// instances that goes by Identity skips a plugin by construction, and PluginIdentity is the one that finds it.
	KeyPlugin = product.ConfigKeyPrefix + "plugin"
	// KeyPluginHash is the hash of the manifest (and image) a plugin instance was made for, so that an update is a visible change.
	KeyPluginHash = product.ConfigKeyPrefix + "plugin-hash"
	KeyBox        = product.ConfigKeyPrefix + "box"
	KeySpecHash   = product.ConfigKeyPrefix + "spec-hash"
	KeyOwner      = product.ConfigKeyPrefix + "owner"   // "uid:gid"
	KeyPorts      = product.ConfigKeyPrefix + "ports"   // JSON []PortRecord
	KeySSH        = product.ConfigKeyPrefix + "ssh"     // JSON SSHRecord
	KeyGuest      = product.ConfigKeyPrefix + "guest"   // JSON GuestRecord
	KeyService    = product.ConfigKeyPrefix + "service" // JSON ServiceRecord: the service of a machine made from a box of the catalog that is one (never a password)
	KeyProvs      = product.ConfigKeyPrefix + "provisioners"
	KeyNotes      = product.ConfigKeyPrefix + "notes"   // JSON []string: what the last setup found worth saying
	KeyAgent      = product.ConfigKeyPrefix + "agent"   // SHA-256 of the installed agent
	KeySignIn     = product.ConfigKeyPrefix + "sign-in" // JSON api.ConsoleSignIn: a Windows machine's automatic console sign-in (never the password)
	KeySuspend    = product.ConfigKeyPrefix + "suspended"
	KeySetup      = product.ConfigKeyPrefix + "setup"             // spec hash the guest was last set up for; cleared at every boot
	KeyUserKeys   = product.ConfigKeyPrefix + "incus-config-keys" // keys set from the spec's incus_config
	KeyBridges    = product.ConfigKeyPrefix + "networks"          // JSON []string of managed bridges used
	KeySubnet     = product.ConfigKeyPrefix + "subnet"            // on managed networks
	// KeyCreating is on an instance from the moment it is requested until
	// the create is known to be complete. One found with it set was cut short
	// by a daemon stop and is made again.
	KeyCreating = product.ConfigKeyPrefix + "creating"
	// KeyPaused holds the ID of the operation that froze the machine for an
	// environment snapshot. It is written before the freeze, so that a daemon
	// that dies meanwhile knows the machine is to be thawed, and it names the
	// operation so that a machine someone else froze never is.
	KeyPaused = product.ConfigKeyPrefix + "paused"
	// KeyBoxTemp is on the temporary copy of a machine that a box is made from (.agents/docs/design/box-from-environment.md), and holds the
	// ID of the operation that made it. The copy is not a machine of ours (it has no managed marker), so nothing that walks the machines
	// sees it; a copy whose operation is gone is removed when the daemon reads the instances again.
	KeyBoxTemp = product.ConfigKeyPrefix + "box-temp"
)

// Prefixes of the device names we create. Devices without them are the
// user's or the profile's and are never touched.
const (
	DevicePrefix = "provision-"
	DevPort      = DevicePrefix + "port-"
	DevFolder    = DevicePrefix + "folder-"
	DevNet       = DevicePrefix + "net-"
	DevSSH       = DevicePrefix + "ssh"
	DevVolume    = DevicePrefix + "vol-"
)

// PortRecord is a forwarded port as it was resolved, kept on the instance so
// a corrected port survives a restart of the daemon.
type PortRecord struct {
	Guest     int    `json:"guest"`
	Host      int    `json:"host"`
	HostIP    string `json:"host_ip"`
	Protocol  string `json:"protocol"`
	Requested int    `json:"requested"`
}

// SSHRecord says where SSH is reachable.
type SSHRecord struct {
	// HostPort is the loopback port forwarded to the guest's SSH server.
	HostPort int `json:"host_port"`
	// GuestPort is the SSH server's port in the guest; 0 until known.
	GuestPort int `json:"guest_port,omitempty"`
	// Server is false when the guest has no SSH server that answers.
	Server bool `json:"server"`
	// Installed says that an SSH server is in the guest, whether it runs or not (Server is false for one that doesn't).
	Installed bool `json:"installed,omitempty"`
	// Detail explains Server == false.
	Detail   string   `json:"detail,omitempty"`
	HostKeys []string `json:"host_keys,omitempty"`
}

// GuestRecord is the SSH user as the guest agent created it.
type GuestRecord struct {
	Name  string `json:"name"`
	UID   int    `json:"uid"`
	GID   int    `json:"gid"`
	Home  string `json:"home"`
	Shell string `json:"shell"`
}

// ProvRecord is one provisioner's last result.
type ProvRecord struct {
	Type       string     `json:"type"`
	Status     string     `json:"status"`
	ExitCode   *int       `json:"exit_code,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Operation  string     `json:"operation,omitempty"`
}

// Identity returns the environment and machine an instance belongs to. It
// reports false unless every marker is present and the name is the one we
// would have derived, so an instance somebody else created, or copied one of
// ours into, is never mistaken for ours.
func Identity(cfg map[string]string, name string) (env, machine string, ok bool) {
	if cfg[KeyManaged] != "true" {
		return "", "", false
	}
	env, machine = cfg[KeyEnv], cfg[KeyMachine]
	if env == "" || machine == "" || InstanceName(env, machine) != name {
		return "", "", false
	}
	return env, machine, true
}

// PluginIdentity returns the environment and the plugin an instance belongs to, the twin of Identity for the instances of plugins
// (.agents/docs/design/plugins.md, "Identity"): the same markers, the plugin's key instead of the machine's, and the name that
// PluginInstanceName derives. An instance that carries a machine key is never a plugin's, whatever else it says.
func PluginIdentity(cfg map[string]string, name string) (env, plugin string, ok bool) {
	if cfg[KeyManaged] != "true" || cfg[KeyMachine] != "" {
		return "", "", false
	}
	env, plugin = cfg[KeyEnv], cfg[KeyPlugin]
	if env == "" || plugin == "" || PluginInstanceName(env, plugin) != name {
		return "", "", false
	}
	return env, plugin, true
}

// IsManaged reports whether an instance is ours.
func IsManaged(inst *api.Instance) bool {
	_, _, ok := Identity(inst.Config, inst.Name)
	return ok
}

// Decode reads a JSON-valued key into v; a missing or damaged key leaves v
// zero, because these records are advisory and rebuilt on the next `up`.
func Decode(cfg map[string]string, key string, v any) bool {
	s, ok := cfg[key]
	if !ok || s == "" {
		return false
	}
	return json.Unmarshal([]byte(s), v) == nil
}

// Encode writes v as a JSON value.
func Encode(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
