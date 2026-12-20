// Package product holds every product name and path in one place, so that
// renaming the product means editing this file and the Makefile only.
package product

// Name is the product name. Keep it equal to PRODUCT in the Makefile.
const Name = "wei"

const (
	// CLIName is the Vagrant-compatible command-line client's executable name.
	// Messages that show a command use the name the program was started as,
	// since users may link it as `vagrant`; this is only the default.
	CLIName = "wei"
	// SocketEnv names the environment variable that overrides SocketPath for
	// the command-line client.
	SocketEnv = "WEI_SOCKET"
	// ProjectDir is the folder in a project that holds the client's own state
	// (the environment's name, the SSH keys it fetches). It is the equivalent of
	// Vagrant's .vagrant and has its own .gitignore.
	ProjectDir = ".wei"
)

const (
	// DaemonName is the supervisor's executable and systemd unit name.
	DaemonName = "weid"
	// AgentName is the guest agent's executable name.
	AgentName = "wei-agent"
)

const (
	// SocketPath is the provisioning API socket. Access is by file
	// permissions, so it must never be made world-accessible.
	SocketPath = "/run/wei/api.socket"
	// ConfigPath is the daemon's YAML configuration.
	ConfigPath = "/etc/wei/config.yaml"
	// StateDir holds specs, uploads and operation logs.
	StateDir = "/var/lib/wei"
	// CatalogDir is the directory of an administrator's own catalog entries (docs/catalog.md): one file or folder for each entry. The
	// daemon reads it when it starts.
	CatalogDir = "/etc/wei/catalogs"
	// SocketGroup owns the socket by default. Membership is root-equivalent,
	// the same as for Incus itself.
	SocketGroup = "incus-admin"
	// NarrowSocketPath is the narrow socket for wei-tailscale; it exists only when
	// tailscale.enabled is set.
	NarrowSocketPath = "/run/wei/narrow.sock"
	// TailscaleGroup owns the narrow socket: the host program's own user is in it and
	// nobody else, so it is not incus-admin.
	TailscaleGroup = "wei-tailscale"
	// TailscaleAuthKeyFile is where the host program looks for its auth key.
	TailscaleAuthKeyFile = "/etc/wei/tailscale.authkey"
)

const (
	// ConfigKeyPrefix prefixes every Incus config key the daemon owns on an
	// instance. Specs may not set keys under it.
	ConfigKeyPrefix = "user.wei."
	// DefaultUIPort is the web UI's default loopback port.
	DefaultUIPort = 8460
	// DefaultUIListen is the web UI's default listen address.
	DefaultUIListen = "127.0.0.1:8460"
	// DefaultForwardAddress is where forwarded ports bind by default.
	DefaultForwardAddress = "127.0.0.1"
	// APIPrefix is the provisioning API's path prefix on every listener.
	APIPrefix = "/wei/1.0"
)

// Version is set at build time with
// -ldflags "-X github.com/moriyoshi/wei/internal/product.Version=...".
var Version = "dev"
