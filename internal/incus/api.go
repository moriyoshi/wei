// Package incus is the daemon's thin layer over the Incus API. API is the
// smallest set of operations the engine needs, so that an in-memory fake
// (package incustest) can stand in for Incus in tests and the real
// implementation (Conn) stays a mechanical translation.
//
// Every method that changes something blocks until Incus has finished the
// operation it started, and cancelling ctx cancels that operation. Types from
// the Incus module's shared/api package are used as they are: they are plain
// data, and mirroring them would only add a mapping layer to get wrong.
package incus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/lxc/incus/v7/shared/api"
)

// UnavailableError means Incus can't be used right now: it isn't installed,
// is starting up, or is restarting. It is expected and temporary, so the
// daemon keeps running and reports it instead of failing.
type UnavailableError struct {
	Reason string
}

func (e *UnavailableError) Error() string { return "Incus is not available: " + e.Reason }

// IsUnavailable reports whether err means Incus can't be reached.
func IsUnavailable(err error) bool {
	var u *UnavailableError
	return errors.As(err, &u)
}

// IsNotFound reports whether err is Incus saying an object doesn't exist.
func IsNotFound(err error) bool { return api.StatusErrorCheck(err, http.StatusNotFound) }

// IsConflict reports whether err is Incus refusing a request because the
// object already exists or is in the way.
func IsConflict(err error) bool {
	return api.StatusErrorCheck(err, http.StatusConflict) || api.StatusErrorCheck(err, http.StatusPreconditionFailed)
}

// ServerInfo is what the engine needs to know about Incus and its host.
type ServerInfo struct {
	Version string
	// Addresses are Incus's network listeners ("127.0.0.1:8443"), so machines
	// can be kept off those ports.
	Addresses []string
	// Driver is Incus's instance drivers ("lxc | qemu").
	Driver string
	// VMCapable is true when VMs can run: the qemu driver loaded and /dev/kvm
	// usable.
	VMCapable bool
	OSName    string
	CPUs      int
	MemTotal  uint64
	MemUsed   uint64
}

// PoolInfo describes a storage pool.
type PoolInfo struct {
	Name   string
	Driver string
	Total  uint64
	Used   uint64
}

// ImageRef names an image to create instances from.
type ImageRef struct {
	// Server is the image server URL, empty for the local image store.
	Server string
	// Protocol is "simplestreams" or "incus"; empty means local.
	Protocol string
	// Alias or Fingerprint selects the image.
	Alias       string
	Fingerprint string
	// Type is "container" or "virtual-machine".
	Type string
	// Empty makes an instance with no image (an empty virtual machine whose
	// disks and discs are all in the request's devices).
	Empty bool
}

// ExecSpec describes one command to run in an instance.
type ExecSpec struct {
	Argv []string
	Env  map[string]string
	Dir  string
	// UID and GID are used when UserSet; otherwise the command runs as root.
	UID, GID uint32
	UserSet  bool
	// Interactive allocates a terminal: Stdin and Stdout are the terminal's
	// bytes and Stderr is unused.
	Interactive   bool
	Width, Height int
}

// ExecIO carries a command's standard streams; any field may be nil.
type ExecIO struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Resize delivers terminal sizes for interactive commands.
	Resize <-chan [2]int
	// Signals delivers signal numbers (SIGINT is 2) to send to the process.
	Signals <-chan int
}

// FileMeta is the ownership and mode a pushed file gets.
type FileMeta struct {
	Mode     uint32
	UID, GID int64
}

// ImageImport describes a tarball to import as an image.
type ImageImport struct {
	// Meta is a unified image tarball (metadata.yaml and rootfs/ together).
	Meta       io.ReadSeeker
	Alias      string
	Properties map[string]string
}

// Event says an instance changed. Incus lifecycle events carry more, but the
// engine only needs to know which instance to look at again.
type Event struct {
	// Instance is the instance's name; empty for events about anything else.
	Instance string
	// Action is Incus's lifecycle action, such as "instance-started".
	Action string
}

// EventStream is one connection to Incus's event stream. Next fails once the
// connection is lost, and the caller reconnects and resynchronises.
type EventStream interface {
	Next(ctx context.Context) (Event, error)
	Close()
}

// API is everything the engine asks of Incus. All names are in the default
// project.
type API interface {
	// Info returns server details, or an *UnavailableError.
	Info(ctx context.Context) (ServerInfo, error)
	// DefaultPool returns the storage pool of the default profile's root disk.
	DefaultPool(ctx context.Context) (string, error)
	Pool(ctx context.Context, name string) (PoolInfo, error)

	// ListInstances returns every instance with its live state.
	ListInstances(ctx context.Context) ([]api.InstanceFull, error)
	// GetInstance returns one instance and its ETag.
	GetInstance(ctx context.Context, name string) (*api.InstanceFull, string, error)
	// The three that follow read without the live state (recursion 1): Incus
	// then does not contact the guest's own Incus agent, which a running
	// Windows machine's agent doesn't survive for long (see quiet.go in this package).
	// ListInstancesLight lists every instance, GetInstanceLight reads one, and
	// ListInstancesFullExcept is ListInstances without the named instances.
	ListInstancesLight(ctx context.Context) ([]api.Instance, error)
	GetInstanceLight(ctx context.Context, name string) (*api.Instance, string, error)
	ListInstancesFullExcept(ctx context.Context, names []string) ([]api.InstanceFull, error)
	// CreateInstance creates a stopped instance. progress reports download or
	// unpack progress as a message and a percentage (negative if unknown).
	CreateInstance(ctx context.Context, req api.InstancesPost, img ImageRef, progress func(msg string, percent int)) error
	// UpdateInstance replaces an instance's config and devices. A stale ETag
	// fails with a conflict.
	UpdateInstance(ctx context.Context, name string, put api.InstancePut, etag string) error
	DeleteInstance(ctx context.Context, name string) error
	// SetState starts, stops, freezes or unfreezes an instance.
	SetState(ctx context.Context, name string, put api.InstanceStatePut) error

	// Metrics reads the figures of every running instance of the connection's
	// project at once (GET /1.0/metrics). It fails with a *MetricsError when
	// Incus refuses, and with an *UnavailableError when it can't be reached.
	Metrics(ctx context.Context) (MetricsReading, error)

	// VMDiskUsage is the bytes the root volume of a virtual machine uses in
	// its pool, read from the storage pool and not from the guest (0 when the
	// pool can't say).
	VMDiskUsage(ctx context.Context, pool, name string) (int64, error)

	ListSnapshots(ctx context.Context, name string) ([]api.InstanceSnapshot, error)
	CreateSnapshot(ctx context.Context, name string, post api.InstanceSnapshotsPost) error
	DeleteSnapshot(ctx context.Context, name, snapshot string) error
	// RenameSnapshot gives a snapshot another name. Incus allows it while the
	// instance runs or is frozen (a snapshot is never itself running), and
	// fails with a conflict if the new name is taken.
	RenameSnapshot(ctx context.Context, name, snapshot, newName string) error
	// RestoreSnapshot rolls the instance back to snapshot.
	RestoreSnapshot(ctx context.Context, name, snapshot string, stateful bool) error

	// Exec runs a command and returns its exit status. A non-zero status is
	// not an error. It returns once the process has exited even if io.Stdin
	// never returns.
	Exec(ctx context.Context, name string, spec ExecSpec, io ExecIO) (int, error)
	WriteFile(ctx context.Context, name, path string, r io.Reader, meta FileMeta) error
	// ReadFile returns at most max bytes, or an error for which IsNotFound is
	// true.
	ReadFile(ctx context.Context, name, path string, max int64) ([]byte, error)

	ListNetworks(ctx context.Context) ([]api.Network, error)
	GetNetwork(ctx context.Context, name string) (*api.Network, error)
	// GetNetworkLeases lists the DHCP leases of a managed network (read only).
	GetNetworkLeases(ctx context.Context, name string) ([]api.NetworkLease, error)
	CreateNetwork(ctx context.Context, post api.NetworksPost) error
	// UpdateNetworkConfig reads a network with its ETag, passes its config to
	// edit and writes what edit returns under that ETag (a change made in
	// between fails with a conflict). edit is not called twice.
	UpdateNetworkConfig(ctx context.Context, name string, edit func(cfg map[string]string) map[string]string) error
	DeleteNetwork(ctx context.Context, name string) error

	ListImages(ctx context.Context) ([]api.Image, error)
	// FindImage resolves a local alias, or fails with a not-found error.
	FindImage(ctx context.Context, alias, imageType string) (*api.Image, error)
	// GetImage returns a local image by fingerprint, or a not-found error.
	GetImage(ctx context.Context, fingerprint string) (*api.Image, error)
	// RemoteFingerprint is the fingerprint of the image ref names on its image
	// server, so the caller can tell whether it is already local.
	RemoteFingerprint(ctx context.Context, ref ImageRef) (string, error)
	ListAliases(ctx context.Context) ([]api.ImageAliasesEntry, error)
	CreateAlias(ctx context.Context, alias, fingerprint, imageType, description string) error
	DeleteAlias(ctx context.Context, alias string) error
	// CopyImage downloads an image into the local store under alias with
	// extra properties. An image that is already local is left as it is: only
	// the alias is added.
	CopyImage(ctx context.Context, ref ImageRef, alias string, props map[string]string, progress func(msg string, percent int)) (fingerprint string, err error)
	ImportImage(ctx context.Context, imp ImageImport) (fingerprint string, err error)
	// PublishInstance turns a stopped instance into a local image.
	PublishInstance(ctx context.Context, name, alias string, props map[string]string) (fingerprint string, err error)
	DeleteImage(ctx context.Context, fingerprint string) error

	// Events opens the lifecycle event stream.
	Events(ctx context.Context) (EventStream, error)

	// OpenVGAConsole attaches to a running virtual machine's graphical
	// console (Incus's `vga` type). Incus allows one such session per
	// instance: while another console session is open the call fails with an
	// error for which IsConsoleInUse is true, unless force is set, which ends
	// the other session first. The session lives until Close, or until
	// Incus ends it (Done).
	OpenVGAConsole(ctx context.Context, name string, force bool) (Console, error)
}

// Console is an open vga console. It carries the SPICE stream of the virtual
// machine, a connection per SPICE channel.
type Console interface {
	// Channel connects one more connection of the console to rw (raw SPICE
	// bytes both ways) and blocks until it ends. It ends when rw is closed,
	// when ctx is done, or when Incus closes the connection. It closes rw.
	Channel(ctx context.Context, rw io.ReadWriteCloser) error
	// Done is closed when the console session is over: Incus ended it (the
	// machine stopped, another client took it over) or Close was called.
	Done() <-chan struct{}
	// Close ends the session and everything attached to it. It is safe to
	// call more than once.
	Close()
}

// IsConsoleInUse reports whether err is Incus refusing a console because
// another session has it. Incus gives that no status of its own: it is a plain
// message ("This console is already connected. Force is required to take it
// over.").
func IsConsoleInUse(err error) bool {
	return err != nil && strings.Contains(err.Error(), "console is already connected")
}

// Errorf builds an Incus-style status error, for fakes and tests.
func Errorf(code int, format string, args ...any) error {
	return api.StatusErrorf(code, "%s", fmt.Sprintf(format, args...))
}
