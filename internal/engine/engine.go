// Package engine defines what the REST layer needs from the machinery that
// actually manages machines: one method per contract capability, taking
// validated api types. The Incus-backed implementation is a later task; the
// in-memory fake in enginetest stands in for it.
//
// Shape of the interface:
//
//   - Reads return data directly.
//   - Slow actions return the api.Operation they started (the engine owns an
//     operation.Manager and chooses the machines to lock, since only it knows
//     what "every machine" means). A busy machine surfaces as
//     *operation.BusyError, which the REST layer maps to 409.
//   - Everything the caller did wrong is an *Error, so the REST layer needs no
//     knowledge of the implementation's own errors.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// Engine is the REST layer's view of the supervisor.
type Engine interface {
	// Server describes this server and its host.
	Server(ctx context.Context) (api.Server, error)

	// ListEnvironments returns every environment with live machine state.
	ListEnvironments(ctx context.Context) ([]api.Environment, error)
	// GetEnvironment returns one environment, or a NotFound error.
	GetEnvironment(ctx context.Context, env string) (api.Environment, error)
	// PutEnvironment stores a validated spec. It never changes machines.
	PutEnvironment(ctx context.Context, env string, spec api.EnvironmentSpec) (api.Environment, error)
	// GetEnvironmentSpec returns the stored spec, unredacted: the REST layer
	// redacts it.
	GetEnvironmentSpec(ctx context.Context, env string) (api.EnvironmentSpec, error)
	// DeleteEnvironment forgets an environment; Conflict while machines exist.
	DeleteEnvironment(ctx context.Context, env string) error

	// Up, Reload, Provision, Halt, Suspend, Resume and Destroy start an
	// operation on the selected machines.
	Up(ctx context.Context, env string, req api.ProvisioningRequest) (api.Operation, error)
	Reload(ctx context.Context, env string, req api.ProvisioningRequest) (api.Operation, error)
	Provision(ctx context.Context, env string, req api.ProvisionRequest) (api.Operation, error)
	Halt(ctx context.Context, env string, req api.StoppingRequest) (api.Operation, error)
	Suspend(ctx context.Context, env string, req api.SelectionRequest) (api.Operation, error)
	Resume(ctx context.Context, env string, req api.SelectionRequest) (api.Operation, error)
	Destroy(ctx context.Context, env string, req api.StoppingRequest) (api.Operation, error)

	// GetMachine returns a machine's details, including live ports.
	GetMachine(ctx context.Context, env, machine string) (api.Machine, error)
	// GetSSHConfig returns connection details, without the key; Conflict unless running with an SSH server.
	GetSSHConfig(ctx context.Context, env, machine string) (api.SSHConfig, error)
	// GetSSHKey returns the machine's private key, under the same conditions as GetSSHConfig.
	GetSSHKey(ctx context.Context, env, machine string) (api.SSHKey, error)
	// Upload copies a stored upload into a running machine.
	Upload(ctx context.Context, env, machine string, req api.UploadRequest) (api.Operation, error)
	// RestartApp restarts the application that the machine's box launches and waits until it answers again, as the operation `app_restart`.
	// Conflict, naming /machine/lifecycle/launcher, when the machine is not running, has no launcher, or its guest agent can't.
	RestartApp(ctx context.Context, env, machine string, req api.RestartAppRequest) (api.Operation, error)
	// Package turns a halted machine into a box.
	Package(ctx context.Context, env, machine string, req api.PackageRequest) (api.Operation, error)

	ListSnapshots(ctx context.Context, env, machine string) ([]api.Snapshot, error)
	SaveSnapshot(ctx context.Context, env, machine, name string, req api.SnapshotSaveRequest) (api.Operation, error)
	RestoreSnapshot(ctx context.Context, env, machine, name string, req api.SnapshotRestoreRequest) (api.Operation, error)
	DeleteSnapshot(ctx context.Context, env, machine, name string) (api.Operation, error)

	// Environment snapshots are snapshots of one name on several machines;
	// nothing is stored for them beyond the machines' own snapshots.
	//
	// ListEnvironmentSnapshots groups the snapshots of the machines that exist.
	ListEnvironmentSnapshots(ctx context.Context, env string) ([]api.EnvironmentSnapshot, error)
	// SaveEnvironmentSnapshot is all or nothing. Conflict when no machine
	// exists, a named one doesn't, or a machine has the name and Force is off.
	SaveEnvironmentSnapshot(ctx context.Context, env, name string, req api.EnvSnapshotSaveRequest) (api.Operation, error)
	// RestoreEnvironmentSnapshot stops, restores, then starts the machines.
	// Conflict, before anything changes, if a selected machine lacks it.
	RestoreEnvironmentSnapshot(ctx context.Context, env, name string, req api.EnvSnapshotRestoreRequest) (api.Operation, error)
	// DeleteEnvironmentSnapshot removes it from every machine that has it;
	// NotFound if none does.
	DeleteEnvironmentSnapshot(ctx context.Context, env, name string) (api.Operation, error)

	ListBoxes(ctx context.Context) ([]api.Box, error)
	AddBox(ctx context.Context, req api.BoxAdd) (api.Operation, error)
	RemoveBox(ctx context.Context, id string) (api.Operation, error)
	// SetBoxSuggestedPlugins replaces the plugins the box with this ID suggests (api.Box.SuggestedPlugins), kept for the box's name, and returns the
	// box as ListBoxes shows it. NotFound for an unknown box. The names are the REST layer's to check against the plugins the daemon has.
	SetBoxSuggestedPlugins(ctx context.Context, id string, plugins []string) (api.Box, error)
	// LaunchBox makes an environment named req.Name with one machine from the
	// box with this ID, and starts that environment's `up`, as one step for
	// the caller: if it fails, no environment is left behind. NotFound for an
	// unknown box, Conflict when the environment name is taken (also when two
	// launches race for it). The environment records the box
	// (Environment.LaunchedFrom), and is forgotten when its machine is
	// destroyed; if the first `up` fails, it stays.
	LaunchBox(ctx context.Context, id string, req api.BoxLaunch) (api.Operation, error)
	// AddMachine adds a machine made from the box req.Box to an environment that a box launch made, and brings that machine up (the operation
	// is `up` for that machine only; the others are not touched). NotFound for an unknown environment or box; Invalid, naming the field, for a
	// name that a machine of the environment has and for what a launch would refuse; Conflict (api.CodeMachinesFromVagrantfile,
	// api.CodeNotLaunched) for an environment whose machines are its Vagrantfile's or its put spec's. The machine stays in the spec when its `up`
	// fails, as a launch's does. The environment keeps LaunchedFrom, and is forgotten when its last machine is destroyed (unless KeepsLaunched).
	// A hook in ctx (WithAddMachineHook) runs after the machine is stored and before the `up`.
	AddMachine(ctx context.Context, env string, req api.MachineAdd) (api.Operation, error)
	// CreateWindowsBox builds a box from an uploaded Windows installation ISO
	// as the operation `box_create`. disc is what the daemon found in the
	// upload (the REST layer asked for it), and the request is checked against
	// it again: the edition, the licence hash, the product key. Unsupported
	// when the engine can't build Windows boxes; Invalid for a request that
	// doesn't fit the disc; Conflict for a box name that is taken and while
	// another Windows box is being made. The key is used for the installation
	// and appears in no log, event, error or stored record.
	CreateWindowsBox(ctx context.Context, req api.WindowsBoxCreate, disc api.WindowsISO) (api.Operation, error)
	// ListCatalog lists the entries of the catalog of ready-made boxes with what is built of each (GET /box-catalog). With
	// checkBase the image server is asked for the base image of every built box, and one built on an older image is outdated.
	ListCatalog(ctx context.Context, checkBase bool) ([]api.CatalogEntry, error)
	// CatalogProblems lists the entries of the administrator's catalog directory that were left out when it was read, with the file and
	// the field (GET /box-catalog/problems). Empty when all loaded.
	CatalogProblems() []api.CatalogProblem
	// CreateCatalogBox builds a box of the catalog as the operation `box_create`. Invalid names the field (/catalog/name,
	// /catalog/version, /catalog/type) for an entry, version or type the catalog doesn't have; Conflict while another build of
	// the catalog runs; Unsupported when the engine has no way to isolate the build machine. A box that is built already, from
	// this recipe and base image, is not built again (the operation ends at once and says so) unless req.Force.
	CreateCatalogBox(ctx context.Context, req api.CatalogBoxCreate) (api.Operation, error)

	// Terminal runs a login shell in a running machine, wired to stream (the
	// terminal's bytes both ways). Resizes arrive on resize until the shell
	// ends. It returns the shell's exit code. The caller has already checked
	// that the machine exists and is running, so errors here are mid-session
	// failures. Terminal must return when ctx is cancelled.
	Terminal(ctx context.Context, env, machine string, size api.TerminalSize, stream io.ReadWriter, resize <-chan api.TerminalSize) (exitCode int, err error)

	// ScreenInfos says which graphical screens the machine can show now, and
	// why a screen can't be shown. It starts nothing.
	ScreenInfos(ctx context.Context, env, machine string) ([]api.ScreenInfo, error)
	// OpenScreen attaches to a screen of a running machine: the console of a
	// virtual machine, or its desktop, which it starts if needed. It returns a
	// *Error of kind Conflict with Code api.CodeScreenInUse when the console is
	// open elsewhere (unless req.TakeOver), and api.CodeScreenUnavailable when
	// the machine's state or settings forbid it, with a reason a person can
	// read. The screen lives until Close, whatever happens to ctx.
	OpenScreen(ctx context.Context, env, machine string, req api.ScreenRequest) (Screen, error)
	// DesktopApps lists what a running desktop can launch.
	DesktopApps(ctx context.Context, env, machine string) ([]api.DesktopApp, error)
	// LaunchDesktopApp starts an application on the desktop; Conflict if the
	// desktop isn't running.
	LaunchDesktopApp(ctx context.Context, env, machine string, req api.DesktopLaunch) error
	// DesktopWindows lists the windows of a running desktop, the lowest
	// first. Titles and application ids come from the guest.
	DesktopWindows(ctx context.Context, env, machine string) (*agentapi.DesktopWindows, error)
	// CaptureDesktop takes a picture of a running desktop, a region of it, or
	// one window (which is found even when other windows cover it): a
	// *Error of kind NotFound when the window is gone, Conflict when no
	// desktop runs.
	CaptureDesktop(ctx context.Context, env, machine string, req agentapi.DesktopCaptureRequest) (*agentapi.DesktopCapture, error)
	// StopDesktop stops the desktop, if it runs. Its screens end.
	StopDesktop(ctx context.Context, env, machine string) error
	// InstallDesktopDeps installs what the desktop is missing (ScreenInfo's
	// Missing), as an operation. Only when asked: nothing else installs.
	InstallDesktopDeps(ctx context.Context, env, machine string) (api.Operation, error)
	// ArrangeDesktopWindow resizes, moves, maximizes or restores a window of
	// the machine's desktop, waits until the application has drawn at its new
	// size and returns the window as it really is then (Pending when the
	// application did not answer in time). ErrWindowFixed and ErrWindowBusy
	// say why not; a window that is gone is NotFound.
	ArrangeDesktopWindow(ctx context.Context, env, machine string, req agentapi.WindowArrange) (*agentapi.DesktopWindow, error)
	// DesktopClipboard reads, sets or clears the clipboard (or the primary
	// selection) of the machine's screen, in the guest; see
	// agentapi.ClipboardRequest. What it reads is the guest's, untrusted. A
	// guest whose agent can't is ErrClipboardUnsupported; the answers that are
	// not text (private, no reply, a picture) are replies, not errors.
	DesktopClipboard(ctx context.Context, env, machine string, req agentapi.ClipboardRequest) (*agentapi.ClipboardReply, error)
	// GuardDesktopClipboard is for the time an AI client holds the machine's
	// screen. With bar, it removes the text that a person's computer put on the
	// clipboard and keeps a person's text from getting onto it for lease (the
	// caller renews it). Without bar it lifts that. supported is false when
	// the agent can't (then nothing was done and a person's text may still be
	// there). A Windows machine's agent can't tell where a text came from: it is
	// asked to clear the clipboard only when personMayHaveOffered says that a
	// person's viewer may have put text on it since it was last cleared.
	GuardDesktopClipboard(ctx context.Context, env, machine string, bar bool, lease time.Duration, personMayHaveOffered bool) (supported, cleared bool, err error)
	// FindDesktopApps lists the applications of the desktop's menu and the
	// programs that have windows, searched in the guest (an empty query lists
	// them all), with the windows of each. A guest agent that can't search is
	// a Conflict with CodeScreenUnavailable when a query was given.
	FindDesktopApps(ctx context.Context, env, machine string, q agentapi.DesktopAppsQuery) (*agentapi.DesktopApps, error)
	// WatchDesktopWindows lists the windows with their application and order
	// of use. With w.After set it holds the call until the list changes (see
	// agentapi.WindowsWatch); an agent that can't answers at once.
	WatchDesktopWindows(ctx context.Context, env, machine string, w agentapi.WindowsWatch) (*agentapi.DesktopWindows, error)
	// OpenDesktopApp starts an application by ID, or a command, and waits for
	// its window. Which of the answers it is, is DesktopOpened.Outcome.
	OpenDesktopApp(ctx context.Context, env, machine string, req agentapi.DesktopOpen) (*agentapi.DesktopOpened, error)
	// SwitchDesktopWindow raises a window with its dialogs and gives it the
	// keyboard. A window that is gone is NotFound; a person dragging a window
	// is a Conflict with CodeUserBusy.
	SwitchDesktopWindow(ctx context.Context, env, machine string, req agentapi.WindowSwitch) (*agentapi.DesktopSwitched, error)
	// CloseDesktopWindow asks a window to close, as its close button does.
	CloseDesktopWindow(ctx context.Context, env, machine string, req agentapi.WindowClose) (*agentapi.DesktopClosed, error)
	// SetDesktopKeymap applies a keyboard layout to the desktop that runs now,
	// without ending its screen sessions, and returns the desktop's info. A
	// desktop that doesn't run is a screen_unavailable conflict.
	SetDesktopKeymap(ctx context.Context, env, machine, keymap string) (api.ScreenInfo, error)

	// WatchState follows state changes. The first event is always a
	// `snapshot`, and no change after that snapshot is missed.
	WatchState(ctx context.Context) (StateStream, error)
}

// Screen is an open graphical screen: a source of SPICE connections, one per
// channel. Everything it carries is untrusted bytes.
type Screen interface {
	Kind() api.ScreenKind
	// HasWindows says whether the machine can list the windows of this screen
	// and act on them (windows, window pictures, resizing, switching,
	// applications): a desktop can, and so will the console of a virtual
	// machine whose guest agent says it can. Callers ask this, not the kind.
	HasWindows() bool
	// Password is the SPICE password to hand to the viewer; "" if none.
	Password() string
	// Channel connects one more SPICE connection to rw (raw bytes both ways)
	// and blocks until it ends, closing rw. It returns when rw is closed,
	// when ctx is done, when the source closes it, or when the screen ends.
	Channel(ctx context.Context, rw io.ReadWriteCloser) error
	// Done is closed when the screen is over by itself: the console was taken
	// over, the desktop stopped. Reason then says why, in a few words.
	Done() <-chan struct{}
	Reason() string
	// Close ends the screen and releases what it holds (an Incus console
	// operation). It doesn't stop a desktop. Safe to call more than once.
	Close()
}

// StateStream delivers state events to one subscriber.
type StateStream interface {
	// Next blocks for the next event; it returns ctx's error if ctx ends.
	Next(ctx context.Context) (api.StateEvent, error)
	Close()
}

// ErrorKind classifies an *Error.
type ErrorKind int

const (
	// KindInvalid is a request that can't work (HTTP 400).
	KindInvalid ErrorKind = iota + 1
	// KindNotFound is an unknown object (404).
	KindNotFound
	// KindConflict is a request that conflicts with current state (409).
	KindConflict
	// KindUnsupported is something the server doesn't implement (501).
	KindUnsupported
	// KindUnavailable is an action that needs something that isn't ready,
	// such as Incus (503).
	KindUnavailable
)

// Error is a failure caused by the request, with an HTTP-agnostic kind.
type Error struct {
	Kind    ErrorKind
	Message string
	// Fields locates the problem in the request, for KindInvalid.
	Fields api.FieldErrors
	// Code is a machine-readable reason (api.Code*), for the errors that
	// have one.
	Code string
}

func (e *Error) Error() string { return e.Message }

// Invalid returns a 400-class error.
func Invalid(fields api.FieldErrors, format string, args ...any) *Error {
	return &Error{Kind: KindInvalid, Message: fmt.Sprintf(format, args...), Fields: fields}
}

// NotFound returns a 404-class error.
func NotFound(format string, args ...any) *Error {
	return &Error{Kind: KindNotFound, Message: fmt.Sprintf(format, args...)}
}

// Conflict returns a 409-class error.
func Conflict(format string, args ...any) *Error {
	return &Error{Kind: KindConflict, Message: fmt.Sprintf(format, args...)}
}

// ConflictCode is Conflict with a machine-readable code (api.Code*).
func ConflictCode(code, format string, args ...any) *Error {
	return &Error{Kind: KindConflict, Message: fmt.Sprintf(format, args...), Code: code}
}

// Unsupported returns a 501-class error.
func Unsupported(format string, args ...any) *Error {
	return &Error{Kind: KindUnsupported, Message: fmt.Sprintf(format, args...)}
}

// Unavailable returns a 503-class error.
func Unavailable(format string, args ...any) *Error {
	return &Error{Kind: KindUnavailable, Message: fmt.Sprintf(format, args...)}
}

// AsError returns err as an *Error if it is one.
func AsError(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}

// Candidate is a machine that a selection can pick.
type Candidate struct {
	Name      string
	Autostart bool
}

// SelectMachines resolves a request's machine list. An empty list means every
// candidate, except that for `:up` machines with autostart: false are left
// out. Named machines must exist and are returned in the order given, without
// duplicates; an unknown name is a 404 whose field points at it.
func SelectMachines(all []Candidate, names []api.Name, forUp bool) ([]string, error) {
	if len(names) == 0 {
		var out []string
		for _, c := range all {
			if !forUp || c.Autostart {
				out = append(out, c.Name)
			}
		}
		return out, nil
	}
	known := make(map[string]bool, len(all))
	for _, c := range all {
		known[c.Name] = true
	}
	var out []string
	seen := map[string]bool{}
	for i, n := range names {
		if !known[string(n)] {
			e := NotFound("no machine named %q", n)
			e.Fields = api.FieldErrors{{Pointer: fmt.Sprintf("/machines/%d", i), Reason: "no such machine"}}
			return nil, e
		}
		if !seen[string(n)] {
			seen[string(n)] = true
			out = append(out, string(n))
		}
	}
	return out, nil
}

// What ArrangeDesktopWindow refuses for a reason that has no API code.
var (
	// ErrWindowFixed: the window's application allows no other size.
	ErrWindowFixed = errors.New("the window has a fixed size")
	// ErrWindowBusy: a person is moving or resizing the window with the pointer.
	ErrWindowBusy = errors.New("a person is moving or resizing the window")
	// ErrWindowElevated: the window belongs to a program that runs with more
	// rights than the agent's user (Windows): it cannot be moved from here.
	ErrWindowElevated = errors.New("the window belongs to a program with more rights")
	// ErrClipboardUnsupported: the machine's agent can't read or set the clipboard.
	ErrClipboardUnsupported = errors.New("the machine's agent cannot read or set the clipboard")
	// ErrArrangeUnsupported: the machine's agent cannot move or resize windows
	// (a Windows agent from before it could).
	ErrArrangeUnsupported = errors.New("the machine's agent cannot move or resize windows")
)
