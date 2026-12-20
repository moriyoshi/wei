package engine

import (
	"context"
	"io"
	"net"
	"strconv"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
)

// PluginImage is the image a plugin's container is made from (.agents/docs/design/plugins.md, "The image"): a unified tarball (metadata.yaml and a
// rootfs/) that the daemon generates from the binaries it carries, so that the same binaries are the same image. The engine imports it once and
// finds it again by its alias.
type PluginImage struct {
	// Alias is the local alias, with the image's hash in it ("wei-plugin/certs/ab12cd34ef56"): another build is another alias.
	Alias string
	// Digest is the SHA-256 of the tarball in hex: the fingerprint Incus gives the image, so that an image that is in Incus under no alias
	// (its alias was removed) is found again and given its alias, not imported twice.
	Digest string
	// Open returns the tarball.
	Open func() (io.ReadSeeker, error)
}

// PluginBoxRef names the box a plugin's container is made from: the image with this fingerprint (the one the daemon checked and pinned), not
// whatever the alias names by the time the container is made.
type PluginBoxRef struct {
	Fingerprint string
}

// PluginBox is what the engine finds of a box of the built-in catalogue that is a plugin's image.
type PluginBox struct {
	// Built says a box is built for the entry (in the host's store, whatever its recipe).
	Built bool
	// Image describes it: the fingerprint, type, architecture, properties and the profiles it asks for.
	Image imagecheck.Image
}

// PluginDisk is a volume of the environment that is mounted in the plugin's container.
type PluginDisk struct {
	// Device is the disk device's name; Pool and Source name the Incus custom volume; Path is where the container has it.
	Device, Pool, Source, Path string
	// ReadOnly makes the container's disk read-only (the plugin reads a folder that a machine writes in).
	ReadOnly bool
}

// PluginSandbox is what a third-party plugin's container has besides what every plugin's has (.agents/docs/design/third-party-plugins.md, "The
// sandbox"): its own range of ids (an isolated id map of IDMapSize ids), a CPU quota and a limit on processes, a size on its root disk, and a check
// of what Incus made of it.
type PluginSandbox struct {
	// IDMapSize is the size of the isolated id map (security.idmap.size).
	IDMapSize int
	// Processes is the limit on processes and threads of the container (limits.processes).
	Processes int
	// RootDiskMiB is the size asked for the root disk; a pool that can't enforce a size accepts it and enforces nothing.
	RootDiskMiB int
}

// PluginFolders says where, on the computer the daemon runs on, the files of a plugin's container are: the folder of its root disk, and of each volume
// it has. The daemon walks them (internal/plugin/diskwatch) to keep a disk limit that the pool does not (a `dir` pool). Every path is built from
// the pool's own layout and the names the daemon gave; nothing comes from the guest.
type PluginFolders struct {
	// Root is the folder of the container's root file system.
	Root string
	// Volumes are the folders of the volumes, by the volume's name in Incus (PluginDisk.Source).
	Volumes map[string]string
}

// PluginMake is what a plugin's instance is to be.
type PluginMake struct {
	Env, Name string
	// Hash is the hash of the manifest and image the instance is made for, kept on the instance: an instance with another one is made again
	// (its volumes are reattached; nothing in them is touched).
	Hash string
	// Image is an embedded image (made in memory from the program); Box is a box image (the other one, nil for an embedded image): the
	// container is made from the image of that fingerprint, with no profile and no network card, and refused (imagecheck.Problems) when it
	// is not what the requirements say.
	Image PluginImage
	Box   *PluginBoxRef
	Disks []PluginDisk
	// MemoryMiB and CPUs limit the container.
	MemoryMiB, CPUs int
	// Sandbox is set for a third-party plugin.
	Sandbox *PluginSandbox
	// Package is the digest of the package a third-party plugin is made from: a name may have several, and an instance made from another one is made
	// again (what runs in it is another package's).
	Package string
	// Run says whether the container is to run or to be stopped.
	Run bool
}

// PluginInstance is a plugin's container as it stands.
type PluginInstance struct {
	Env, Name, Hash string
	// ID changes when the instance is made again under the same name.
	ID      string
	Running bool
}

// PluginJob is the state of the process that the agent in the container supervises for the plugin.
type PluginJob struct {
	// State is "running", "exited" (it ended, ExitCode says how) or "none" (no such job).
	State    string
	ExitCode int
}

// Plugger is what the plugin service (internal/plugin) needs of an engine: the machines of an environment (and, through the embedded Relayer,
// the relays of their agents), and the instances of the plugins. A plugin's instance is never a machine: nothing here lists, starts or
// destroys one as a machine, and nothing that lists machines lists a plugin.
type Plugger interface {
	Introspecter
	// PluginInstances lists the plugin instances that are ours (found by their marker: a daemon that restarts adopts them).
	PluginInstances(ctx context.Context) ([]PluginInstance, error)
	// PluginEnsure makes the instance for a plugin, or finds it: one that exists with the same hash is kept, one with another is made again.
	// It starts it or stops it as the request says, and has its agent installed (a running instance answers on return).
	PluginEnsure(ctx context.Context, m PluginMake) (PluginInstance, error)
	// PluginRemove stops and removes the instance (gone already is no error); its volumes are not touched.
	PluginRemove(ctx context.Context, env, name string) error
	// PluginRun starts the plugin's process as a job of the instance's agent under the id (a job that exists with the id is not started
	// again: the caller gives each start a new id), and PluginJobState says how a job stands.
	// extra is added to the job's environment (the proxy's variables of a plugin that has a way out: PluginProxyEnv); it never holds a secret.
	PluginRun(ctx context.Context, env, name, id string, argv []string, extra map[string]string) error
	PluginJobState(ctx context.Context, env, name, id string) (PluginJob, error)
	// PluginDial opens one connection to a port of the container's loopback (the agent's tcp/1). The container needs no network card.
	PluginDial(ctx context.Context, env, name string, port int) (net.Conn, error)
	// PluginPoolDriver says which storage driver the pool the plugins' containers are made in has ("dir", "btrfs", "zfs", ...): whether it enforces
	// a disk limit is by driver.
	PluginPoolDriver(ctx context.Context) (string, error)
	// PluginFolders says where the files of the plugin's container and of the volumes in disks are on this computer, or why the daemon can't
	// reach them (the pool is not a folder on this computer: Unsupported, or the folder is not visible here: Unavailable).
	PluginFolders(ctx context.Context, env, name string, disks []PluginDisk) (PluginFolders, error)
	// PluginBoxFind looks for the box of the built-in catalogue's entry in the host's store, with no network. A box that is not built is
	// Built false.
	PluginBoxFind(ctx context.Context, entry string) (PluginBox, error)
	// PluginBoxBuild builds the box from the entry's recipe (the entry's own destinations on the network, nothing else, as any build of the
	// catalogue: it is an operation, box_create) and returns when it is built, or why it was not. progress gets a line for each step.
	PluginBoxBuild(ctx context.Context, entry string, progress func(string)) error
	// PluginPush puts the plugin's program into the running container (root, mode 0755, replacing what is there).
	PluginPush(ctx context.Context, env, name, path string, program []byte) error
	// PluginSelftest runs the program with the self-test's arguments as a job of the container's agent, and returns what it printed to its
	// standard output (at most imagecheck.MaxSelftestBytes) or why it failed.
	PluginSelftest(ctx context.Context, env, name string, argv []string) ([]byte, error)
	// PluginRelayAttach and PluginRelayDetach are Relayer's for the instance of a plugin: the callback relay, whose socket is in the container
	// and whose connections the daemon takes.
	PluginRelayAttach(ctx context.Context, env, name, relay string, cfg agentapi.RelayConfig) (*mux.Session, error)
	PluginRelayDetach(ctx context.Context, env, name, relay string) error
}

// PluginProxyPort is the port of a plugin's proxy on the container's loopback: only the plugin's job is there to use it.
const PluginProxyPort = 3128

// PluginProxyEnv is what a plugin that has a way out is given in the environment of its job (.agents/docs/design/plugin-egress.md): the proxy
// of its container's guest agent, which the daemon judges, and the names that never go through it. A plugin that has none gets nothing of it.
func PluginProxyEnv(port int) map[string]string {
	url := "http://127.0.0.1:" + strconv.Itoa(port)
	const noProxy = "localhost,127.0.0.0/8,::1"
	return map[string]string{
		"HTTPS_PROXY": url, "HTTP_PROXY": url, "https_proxy": url, "http_proxy": url,
		"NO_PROXY": noProxy, "no_proxy": noProxy,
		"WEI_PLUGIN_PROXY": url,
	}
}
