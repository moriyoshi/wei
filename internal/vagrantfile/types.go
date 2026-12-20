// Package vagrantfile evaluates a Vagrantfile and returns what it configures.
//
// A Vagrantfile is a Ruby program, so a Ruby runs it, with a small library of
// ours (embedded, no gems) that provides the Vagrant configuration objects.
// Ruby only evaluates and reports: defaults, file reading, mapping to the
// provisioning API and all decisions are made in Go, by the CLI.
//
// Everything here was written from Vagrant's public documentation. Don't copy
// code from Vagrant: since version 2.4 its licence doesn't allow this use.
//
// No Ruby has to be installed: the program has one inside it (builtin.go), and that is
// what reads a Vagrantfile. The computer's Ruby (host_ruby.go) is used only when a
// Vagrantfile needs something that the built-in one lacks, or when the user asks for it
// with WEI_RUBY. Load (load.go) decides.
package vagrantfile

// Config is an evaluated Vagrantfile, with the outer configuration already
// merged into each machine in Vagrant's order.
type Config struct {
	Machines []Machine `json:"machines"`
	// Triggers of the outer configuration; each machine also has its own.
	Triggers []Trigger `json:"triggers,omitempty"`
	// Plugins are the names in config.vagrant.plugins. wei installs
	// none of them, so a Warning is reported as well.
	Plugins []string `json:"plugins,omitempty"`
	// Sensitive are the values of config.vagrant.sensitive: text that the CLI
	// should hide from its output.
	Sensitive []string `json:"sensitive,omitempty"`
	// Warnings are for settings that were accepted but have no effect.
	Warnings []Problem `json:"warnings,omitempty"`
	// Problems are settings we can't honour. The CLI refuses to go on.
	Problems []Problem `json:"problems,omitempty"`
}

// Problem points at a line of the Vagrantfile.
type Problem struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Setting string `json:"setting"` // such as "config.vm.network public_network"
	Message string `json:"message"`
}

// Machine is one config.vm.define, or "default" when there is none. Pointers
// are nil for settings the Vagrantfile didn't touch.
type Machine struct {
	Name            string   `json:"name"`
	Line            int      `json:"line,omitempty"` // of the config.vm.define; 0 for "default"
	Primary         bool     `json:"primary"`
	Autostart       bool     `json:"autostart"`
	Box             string   `json:"box"`
	BoxURL          []string `json:"box_url,omitempty"`
	BoxVersion      string   `json:"box_version,omitempty"`
	BoxChecksum     string   `json:"box_checksum,omitempty"`
	BoxChecksumType string   `json:"box_checksum_type,omitempty"`
	BoxCheckUpdate  *bool    `json:"box_check_update,omitempty"`
	Hostname        string   `json:"hostname,omitempty"`
	BootTimeout     *int     `json:"boot_timeout,omitempty"`
	Guest           string   `json:"guest,omitempty"`        // config.vm.guest: "linux" or "windows"
	Communicator    string   `json:"communicator,omitempty"` // "ssh" or "winrm" (accepted, not used)
	PostUpMessage   string   `json:"post_up_message,omitempty"`
	CPUs            *int     `json:"cpus,omitempty"`
	MemoryMiB       *int     `json:"memory_mib,omitempty"`
	DiskGiB         *int     `json:"disk_gib,omitempty"`
	// Logs is `logs` of the provider block: true or false when the Vagrantfile says,
	// nil when it says nothing (a person's choice, or off, stands).
	Logs *bool `json:"logs,omitempty"`
	// Telemetry is `telemetry` of the provider block, with the same meaning as Logs.
	Telemetry *bool `json:"telemetry,omitempty"`
	// AutoSignIn is `auto_sign_in` of the provider block: false turns a Windows machine's console sign-in off.
	AutoSignIn *bool `json:"auto_sign_in,omitempty"`
	// AgentAutoUpdate is `agent_auto_update` of the provider block: false stops the daemon from replacing this machine's old guest agent by itself.
	AgentAutoUpdate *bool             `json:"agent_auto_update,omitempty"`
	VM              *bool             `json:"vm,omitempty"` // provider block: type = "vm" or "container"
	IncusConfig     map[string]string `json:"incus_config,omitempty"`
	SSH             SSH               `json:"ssh"`
	Networks        []Network         `json:"networks,omitempty"`
	Folders         []Folder          `json:"folders,omitempty"`
	Provisioners    []Provisioner     `json:"provisioners,omitempty"`
	Triggers        []Trigger         `json:"triggers,omitempty"`
}

type SSH struct {
	Username     string   `json:"username,omitempty"`
	ForwardAgent bool     `json:"forward_agent,omitempty"`
	ForwardX11   bool     `json:"forward_x11,omitempty"`
	Shell        string   `json:"shell,omitempty"`
	ExtraArgs    []string `json:"extra_args,omitempty"`
}

// Network has Kind "forwarded_port" or "private_network".
type Network struct {
	Kind        string `json:"kind"`
	ID          string `json:"id,omitempty"`
	Guest       int    `json:"guest,omitempty"`
	Host        int    `json:"host,omitempty"`
	HostIP      string `json:"host_ip,omitempty"`
	GuestIP     string `json:"guest_ip,omitempty"`
	Protocol    string `json:"protocol,omitempty"`
	AutoCorrect bool   `json:"auto_correct,omitempty"`
	IP          string `json:"ip,omitempty"` // empty: DHCP
	Netmask     string `json:"netmask,omitempty"`
	AutoConfig  *bool  `json:"auto_config,omitempty"`
	Line        int    `json:"line"`
}

// Folder is a synced folder. The default "." on "/vagrant" is listed like any
// other, and disabled folders are listed with Disabled set.
type Folder struct {
	Host         string   `json:"host"` // as written: may be relative or start with ~
	Guest        string   `json:"guest"`
	ID           string   `json:"id,omitempty"`
	Type         string   `json:"type,omitempty"` // "", "rsync", "nfs", ...
	Create       bool     `json:"create,omitempty"`
	Disabled     bool     `json:"disabled,omitempty"`
	Owner        string   `json:"owner,omitempty"`
	Group        string   `json:"group,omitempty"`
	MountOptions []string `json:"mount_options,omitempty"`
	// Options are the settings of a synced folder type that have no field here,
	// as written: rsync__exclude, nfs_version, smb_username and so on.
	Options map[string]any `json:"options,omitempty"`
	Line    int            `json:"line"`
}

// Provisioner keeps its options as written in Options; Type is "shell",
// "file", "ansible_local", "ansible" or another name that the CLI refuses.
type Provisioner struct {
	Type    string         `json:"type"`
	Name    string         `json:"name,omitempty"` // empty when unnamed
	Run     string         `json:"run,omitempty"`  // "once", "always", "never"
	Before  string         `json:"before,omitempty"`
	After   string         `json:"after,omitempty"`
	Options map[string]any `json:"options,omitempty"`
	Line    int            `json:"line"`
}

// Trigger is a config.trigger block. Its Ruby blocks can't be run later, when
// the Ruby process is gone, so those are reported as Problems.
type Trigger struct {
	When    string   `json:"when"` // "before" or "after"
	Actions []string `json:"actions"`
	Name    string   `json:"name,omitempty"`
	Info    string   `json:"info,omitempty"`
	Warn    string   `json:"warn,omitempty"`
	Type    string   `json:"type,omitempty"`     // "action", "command" or "hook"; "" is a machine trigger
	OnError string   `json:"on_error,omitempty"` // "halt" (default) or "continue"
	// OnlyOn has machine names; a regular expression of the Vagrantfile is
	// already expanded to the names of the machines that it matches.
	OnlyOn    []string       `json:"only_on,omitempty"`
	Ignore    []string       `json:"ignore,omitempty"`
	ExitCodes []int          `json:"exit_codes,omitempty"`
	Abort     *int           `json:"abort,omitempty"`
	Run       map[string]any `json:"run,omitempty"`        // on the host: inline or path, args, env
	RunRemote map[string]any `json:"run_remote,omitempty"` // in the guest: shell provisioner options
	Line      int            `json:"line"`
}
