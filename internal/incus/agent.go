package incus

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/embedded"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// Agent is the guest agent as the engine uses it. *host.Client implements it;
// tests use an in-memory one.
type Agent interface {
	Info(ctx context.Context) (*api.Info, error)
	Ready(ctx context.Context, q api.ReadyQuery) (*api.Ready, error)
	SetNetwork(ctx context.Context, cfg api.NetworkConfig) (*api.NetworkStatus, error)
	SetUser(ctx context.Context, req api.UserRequest) (*api.UserStatus, error)
	PutFiles(ctx context.Context, q api.FilesQuery, tarStream io.Reader) (*api.FilesResult, error)
	StartJob(ctx context.Context, id string, spec api.JobSpec) (*api.Job, error)
	Job(ctx context.Context, id string) (*api.Job, error)
	Jobs(ctx context.Context) ([]api.Job, error)
	CancelJob(ctx context.Context, id string, grace, wait time.Duration) (*api.Job, error)
	RemoveJob(ctx context.Context, id string) error
	FollowJob(ctx context.Context, id string, opts host.FollowOptions, fn func(api.JobEvent) error) (*api.Job, error)
}

// ShareAgent is what the engine needs of the agent of a machine that mounts the
// host's folders itself (Windows). *host.Client implements it; the agent of
// another system refuses the call.
type ShareAgent interface {
	SetShares(ctx context.Context, cfg api.ShareConfig) (*api.ShareStatus, error)
	Shares(ctx context.Context) (*api.ShareStatus, error)
}

// SignInAgent is what the engine needs of the agent of a Windows machine to set its user's password and the
// console's automatic sign-in. *host.Client implements it; an agent that has no such call answers with an error.
type SignInAgent interface {
	SetSignIn(ctx context.Context, req api.SignInRequest) (*api.SignInStatus, error)
}

// DesktopAgent is what the engine needs of an agent to run a desktop in the
// machine. *host.Client implements it; the agent of a guest that is too old
// to have a desktop answers host.ErrAgentTooOld.
type DesktopAgent interface {
	Desktop(ctx context.Context) (*api.DesktopStatus, error)
	StartDesktop(ctx context.Context, req api.DesktopRequest) (*api.DesktopStatus, error)
	StopDesktop(ctx context.Context) error
	// InstallDesktopDeps installs what the desktop is missing, with the
	// guest's package manager. Only when a person asked for it.
	InstallDesktopDeps(ctx context.Context) (*api.DesktopInstall, error)
	DesktopApps(ctx context.Context) ([]api.DesktopApp, error)
	LaunchDesktopApp(ctx context.Context, l api.DesktopLaunch) error
	// DesktopWindows lists the windows, the lowest first.
	DesktopWindows(ctx context.Context) (*api.DesktopWindows, error)
	// ArrangeWindow resizes, moves, maximizes or restores a window and waits
	// for the application to draw at the new size; the window it returns is
	// as it really is then.
	ArrangeWindow(ctx context.Context, req api.WindowArrange) (*api.DesktopWindow, error)
	// CaptureDesktop takes a picture of the desktop, a region of it, or a
	// window.
	CaptureDesktop(ctx context.Context, req api.DesktopCaptureRequest) (*api.DesktopCapture, error)
	// DialDesktop opens one SPICE connection to the desktop: call it once per
	// channel.
	DialDesktop(ctx context.Context) (net.Conn, error)
}

// ShellAgent is an agent that opens a terminal over the machine's long
// session (no exec of its own). host.ErrShellUnsupported means it can't, and
// the caller uses Incus.Exec; any other error is the answer (a stalled Incus
// agent, a user that doesn't exist): an exec would not fix it.
type ShellAgent interface {
	OpenShell(ctx context.Context, spec host.ShellSpec) (host.ShellConn, error)
}

// LogsAgent is an agent that follows the machine's journal over the machine's
// session: the stream ends when the machine stops or the session is replaced, and
// the caller opens another from its stored position. host.ErrLogsUnsupported
// means this machine can't (an agent without logs, or Windows until it has an
// event log reader); the error says why.
type LogsAgent interface {
	OpenLogs(ctx context.Context, open api.LogsOpen) (host.LogsStream, error)
}

// OTLPAgent is an agent that receives OpenTelemetry from the machine's applications and hands it over the
// machine's session (see agent/api/otlp.go): the stream ends when the machine stops or the session is replaced,
// and the caller opens another. host.ErrOTLPUnsupported means this machine can't.
type OTLPAgent interface {
	OpenOTLP(ctx context.Context, open api.OTLPOpen) (host.OTLPStream, error)
}

// OBIAgent is an agent that runs OpenTelemetry eBPF Instrumentation (OBI) in the machine, for as long as the stream is open (see agent/api/obi.go
// and .agents/docs/design/obi.md). OpenOBI returns when the program is in the machine and the agent says it is ready; program gives the bytes
// when the agent asks for them (exactly open.Size, and they are checked against open.SHA256 by the agent). *host.OBIUnsupportedError means the
// machine can't run OBI (the reason is in words), *host.OBIFailedError that the agent could not set it up, host.ErrOBIUnsupported that the agent
// can't at all (a session turned off, or an agent older than this). The stream ends when the machine stops or the session is replaced, and the
// caller opens another.
type OBIAgent interface {
	OpenOBI(ctx context.Context, open api.OBIOpen, program func() (io.ReadCloser, error)) (host.OBIStream, error)
}

// SSHWatchAgent is an agent that tells of the machine's SSH server over the machine's session (see agent/api/sshwatch.go): the
// stream ends when the machine stops or the session is replaced, and the caller opens another. host.ErrSSHWatchUnsupported means
// this machine can't (an agent older than this, or a Windows machine).
type SSHWatchAgent interface {
	OpenSSHWatch(ctx context.Context) (host.SSHWatchStream, error)
}

// LifecycleAgent is an agent that runs the hooks of a box (the script is in the box: the request names it) and tells the readiness of
// its application over the machine's session (see agent/api/lifecycle.go). host.ErrLifecycleUnsupported means this machine can't (an
// agent older than this, or a Windows machine).
type LifecycleAgent interface {
	OpenLifecycleWatch(ctx context.Context, ready api.LifecycleReady) (host.LifecycleStream, error)
	RunHook(ctx context.Context, h api.LifecycleHook, out func(line string)) (api.LifecycleDone, error)
	// LifecycleApply says whether the agent can restart the application, say what is pending a restart and run the configure hook of a machine
	// that was set up (lifecycle-apply/1). RestartApp restarts the launcher and waits for the application; RecordParameters tells the agent the
	// parameter files are in place (a box with no configure hook).
	LifecycleApply(ctx context.Context) (bool, error)
	RestartApp(ctx context.Context, r api.LifecycleRestart, out func(line string)) (api.LifecycleDone, error)
	RecordParameters(ctx context.Context, r api.LifecycleRestart) (api.LifecycleDone, error)
}

// DesktopClipboardAgent is an agent that can read, set and clear the clipboard
// of the desktop and guard it against a person's text (api.ClipboardRequest).
// It is separate from DesktopAgent so that an agent without it is told apart.
type DesktopClipboardAgent interface {
	Clipboard(ctx context.Context, req api.ClipboardRequest) (*api.ClipboardReply, error)
}

// DesktopWindowAgent is what the engine needs of an agent that finds
// applications, opens them and switches between windows. It is separate from
// DesktopAgent so that an agent without it is told apart (the engine says the
// guest agent is too old) rather than failing to compile everywhere.
type DesktopWindowAgent interface {
	FindApps(ctx context.Context, q api.DesktopAppsQuery) (*api.DesktopApps, error)
	WatchWindows(ctx context.Context, w api.WindowsWatch) (*api.DesktopWindows, error)
	OpenDesktopApp(ctx context.Context, req api.DesktopOpen) (*api.DesktopOpened, error)
	SwitchWindow(ctx context.Context, req api.WindowSwitch) (*api.DesktopSwitched, error)
	CloseWindow(ctx context.Context, req api.WindowClose) (*api.DesktopClosed, error)
}

var _ DesktopAgent = (*host.Client)(nil)
var _ ShellAgent = (*host.Client)(nil)
var _ LogsAgent = (*host.Client)(nil)
var _ OTLPAgent = (*host.Client)(nil)
var _ OBIAgent = (*host.Client)(nil)
var _ SSHWatchAgent = (*host.Client)(nil)
var _ LifecycleAgent = (*host.Client)(nil)
var _ ResolverAgent = (*host.Client)(nil)

// AgentProvider installs the agent in instances and hands out clients.
type AgentProvider interface {
	// Ensure makes sure the agent embedded in this daemon runs in the
	// instance, installing or upgrading it, and returns a client. It fails if
	// the instance can't be reached (stopped, VM agent not up yet).
	Ensure(ctx context.Context, instance string) (Agent, *host.EnsureResult, error)
	// Client returns a client without checking the install, for reattaching to
	// jobs of an agent that is known to run.
	Client(instance string) Agent
	// Forget drops what is cached for an instance that stopped or was deleted.
	Forget(instance string)
	// EmbeddedHash is the SHA-256 of the Linux agent this daemon would install.
	EmbeddedHash() (string, error)
	// EmbeddedHashFor is the same for the agent of a guest system.
	EmbeddedHashFor(os api.GuestOS) (string, error)
	// Binary is the agent this daemon would install for a guest system, as bytes: the program that `seal` runs from when a machine is made a
	// box (the daemon's own build, never the machine's).
	Binary(os api.GuestOS) ([]byte, error)
}

// NewAgentProvider returns the real provider: the agent travels through Incus
// exec and the file API of api.
func NewAgentProvider(a API, opts ...host.ManagerOption) AgentProvider {
	// What the machine runs is read from Incus's record of its image, never
	// from the guest. It is asked for on use: an instance's image doesn't change.
	which := host.WithGuestOS(func(ctx context.Context, instance string) (api.GuestOS, error) {
		// Light: only the image is wanted, and a full read of a running
		// Windows machine would be a contact with its Incus agent.
		inst, _, err := a.GetInstanceLight(ctx, instance)
		if err != nil {
			return "", err
		}
		return api.GuestOSOfConfig(inst.ExpandedConfig), nil
	})
	return &hostAgents{m: host.NewManager(NewExecutor(a), append([]host.ManagerOption{which}, opts...)...)}
}

type hostAgents struct{ m *host.Manager }

func (h *hostAgents) Ensure(ctx context.Context, instance string) (Agent, *host.EnsureResult, error) {
	c, res, err := h.m.Ensure(ctx, instance)
	if err != nil {
		return nil, nil, err
	}
	return c, res, nil
}

// Shutdown ends the sessions to the guests on purpose, saying why, so that a
// guest's watchdog knows a lost session is no fault (host.Manager.Shutdown).
func (h *hostAgents) Shutdown(reason int, text string) { h.m.Shutdown(reason, text) }

func (h *hostAgents) Client(instance string) Agent { return h.m.Client(instance) }
func (h *hostAgents) Forget(instance string)       { h.m.Forget(instance) }
func (h *hostAgents) EmbeddedHash() (string, error) {
	return embedded.SHA256()
}

func (h *hostAgents) EmbeddedHashFor(os api.GuestOS) (string, error) {
	return embedded.SHA256For(os)
}

func (h *hostAgents) Binary(os api.GuestOS) ([]byte, error) { return h.m.Binary(os) }

// IsTransientAgentError reports whether an Ensure failure means "not up yet"
// and is worth retrying while a machine boots, as opposed to a refusal.
func IsTransientAgentError(err error) bool {
	if err == nil {
		return false
	}
	return !errors.Is(err, host.ErrInvalidReply) && !errors.Is(err, host.ErrCannotRun) && !errors.Is(err, host.ErrRolledBack) && !IsPermanent(err)
}

// NewExecutor adapts an API to the agent host package's Executor.
func NewExecutor(a API) host.Executor { return &executor{a: a} }

type executor struct{ a API }

func (e *executor) Exec(ctx context.Context, instance string, cmd host.Command, io host.IO) (int, error) {
	return e.a.Exec(ctx, instance, ExecSpec{Argv: cmd.Argv, Env: cmd.Env, Dir: cmd.Dir}, ExecIO{Stdin: io.Stdin, Stdout: io.Stdout, Stderr: io.Stderr})
}

func (e *executor) WriteFile(ctx context.Context, instance, path string, r io.Reader, meta host.FileMeta) error {
	return e.a.WriteFile(ctx, instance, path, r, FileMeta{Mode: uint32(meta.Mode.Perm()), UID: int64(meta.UID), GID: int64(meta.GID)})
}

func (e *executor) ReadFile(ctx context.Context, instance, path string, max int64) ([]byte, error) {
	b, err := e.a.ReadFile(ctx, instance, path, max)
	if IsNotFound(err) {
		return nil, errors.Join(host.ErrNotExist, err)
	}
	return b, err
}

// LoopbackAgent is an agent that connects to a port on its machine's loopback
// over the machine's session. host.ErrConnectionRefused means nothing listens.
type LoopbackAgent interface {
	DialLoopback(ctx context.Context, port int) (net.Conn, error)
}

// LinkAgent is an agent that can give its machine a network link (an
// interface whose packets the host carries; api/link.go).
type LinkAgent interface {
	SetLink(ctx context.Context, cfg api.LinkConfig) (*api.LinkStatus, error)
	LinkStatus(ctx context.Context) (*api.LinkStatus, error)
	RemoveLink(ctx context.Context) error
	DialLink(ctx context.Context) (net.Conn, error)
}

// EgressAgent is an agent that runs a proxy on its machine's loopback and opens a control stream for the host's decisions
// (api/egress.go). host.ErrAgentTooOld means it has none; host.ErrEgressUnsupported means the machine can't have it.
type EgressAgent interface {
	SetEgress(ctx context.Context, cfg api.EgressConfig) (*api.EgressStatus, error)
	EgressStatus(ctx context.Context) (*api.EgressStatus, error)
	RemoveEgress(ctx context.Context) error
	DialEgressControl(ctx context.Context, cfg mux.Config) (*mux.Session, error)
	// SetEgressCA and RemoveEgressCA put a CA of the environment in the machine's trust store and take it out: kind is api.EgressCAInspection (HTTPS
	// inspection: egress-ca/1) or api.EgressCAEnvironment (the environment's own names: egress-env-ca/1).
	SetEgressCA(ctx context.Context, kind string, cfg api.EgressCAConfig) (*api.EgressCAStatus, error)
	RemoveEgressCA(ctx context.Context, kind string) error
}

// ResolverAgent is an agent that answers the names of its machine's environment from records the host pushes, and points the machine's
// resolution at itself (api/resolver.go). host.ErrAgentTooOld means it has none; host.ErrResolverUnsupported means the machine can't have it.
type ResolverAgent interface {
	SetResolver(ctx context.Context, cfg api.ResolverConfig) (*api.ResolverStatus, error)
	ResolverStatus(ctx context.Context) (*api.ResolverStatus, error)
	RemoveResolver(ctx context.Context) error
	// DialResolverControl opens the resolver's control session (the host's end): the agent opens a stream for every question about a name outside the zone.
	DialResolverControl(ctx context.Context, cfg mux.Config) (*mux.Session, error)
}

// SSHAgentAgent is an agent that can make per-session ssh-agent sockets in its machine and open a control stream for the daemon
// (api/sshagent.go). host.ErrAgentTooOld means it has none; host.ErrSSHAgentUnsupported means the machine can't have one.
type SSHAgentAgent interface {
	PutSSHAgentSession(ctx context.Context, id, user string) (*api.SSHAgentSession, error)
	DeleteSSHAgentSession(ctx context.Context, id string) error
	DialSSHAgentControl(ctx context.Context, cfg mux.Config) (*mux.Session, error)
}

// RelayAgent is an agent that makes relay sockets in its machine and opens a control stream for each, over which the daemon takes the
// connections (api/relay.go). host.ErrAgentTooOld means it has none; host.ErrRelayUnsupported means the machine can't have one.
type RelayAgent interface {
	PutRelay(ctx context.Context, name string, cfg api.RelayConfig) (*api.RelayStatus, error)
	DeleteRelay(ctx context.Context, name string) error
	DialRelayControl(ctx context.Context, name string, cfg mux.Config) (*mux.Session, error)
}

// VolumeAgent is an agent that projects the files of config and secret volumes into its machine and opens a control stream for the
// requests that programs there make (api/volumes.go). host.ErrAgentTooOld means it has none; host.ErrVolumesUnsupported means the
// machine can't hold the volume (a secret with no tmpfs to put it on).
type VolumeAgent interface {
	PutVolumeProjection(ctx context.Context, name string, p api.VolumeProjection) (*api.VolumeProjected, error)
	DeleteVolumeProjection(ctx context.Context, name string) error
	VolumeProjections(ctx context.Context) (*api.VolumeProjections, error)
	DialVolumesControl(ctx context.Context, cfg mux.Config) (*mux.Session, error)
}
