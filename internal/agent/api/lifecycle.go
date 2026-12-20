package api

import "slices"

// The lifecycle of a machine made from a box that knows its application (the target "lifecycle", capability CapLifecycle;
// docs/catalog.md, .agents/docs/design/box-lifecycle.md). It replaces the first-boot stream of service/1 and its publishing of
// files: one stream carries one request, and the host opens one with one JSON line (LifecycleOpen) that says what for:
//
//   - LifecycleModeHook: run a hook of the box once for this machine, and say how it ended. The hook is a script that the BOX ships, at
//     HooksDir/NAME in the machine's own file system: the request names it and carries no script text (a catalog entry's build copies
//     its scripts there; the host never sends text to run). The agent opens that file itself, refuses a name that leaves the directory
//     or a file that is not a regular file, and runs it as root with sh. The agent sends the output as it comes (LifecycleEvent.Out) and
//     ends with LifecycleEvent.Done. The hook reads what the machine has from files, never from arguments or the environment: the
//     credentials volume (WEI_CREDENTIALS_DIR) and the parameters volume (WEI_PARAMETERS_DIR) are directories of the projected secret
//     volumes, so no secret is in a request, in an argument or in the environment of the hook.
//     Exit status 0 is done; 3 is "refused, nothing was changed" (the first line the hook writes to standard error is the reason, and
//     the machine's state is not failed); any other status, a signal or the timeout is a failure. The first start (HookFirstStart) leaves
//     a mark in the state directory: a second request, a reboot or a re-run of `up` finds it and says "done" without running anything.
//
//   - LifecycleModeWatch: tell the state of the application until the host closes the stream: at once, again when it changed, and
//     again every LifecycleRefreshSeconds. The agent decides "ready" from what the box says (LifecycleReady): a TCP port that listens
//     (read from the kernel's table of listening sockets, so that the check makes no connection and the application logs nothing)
//     and/or a command that has succeeded since (run only while the port listens and the command has not yet succeeded). It never
//     starts or stops the application.
//
//   - LifecycleModeRestart: restart the application's launcher (a systemd unit of the box), wait until the application answers again
//     (the box's ready check, up to the box's restart timeout), and say how it ended. The output lines are progress. It is not the
//     machine's own restart. An application that is restarted by anyone else (systemctl restart, a crash, a reboot) is noticed by the
//     agent in the same way, from the unit's start time, and clears what was pending.
//
//   - LifecycleModeState: record that the parameters in the machine are the ones the application's next launch will read, as a hook
//     does when it ends, and say what is pending (a box that has parameters of "restart" and no configure hook).
//
// A parameter whose `apply` is "restart" is **pending** when its file differs from what the running application was launched with. The agent
// decides it from the parameter files and the launcher's start time (see lifecycle_pending.go in the guest package) and says the NAMES, never
// a value or a hash, in the watch, in a hook's end and in a restart's end.
//
// Linux and other Unix-like guests only: a Windows agent does not say the capability. An agent without CapLifecycle (older than this,
// which had service/1) is refused by the host with the text that tells to update it: nothing is run for it.
//
// What the agent says is the guest's word: the host checks the state and the lengths, limits how often it acts, and never uses a
// path, a command or an address from it.
const (
	MuxTargetLifecycle = "lifecycle"
	// CapLifecycle: the target "lifecycle" runs the hooks of a box and reports the application's readiness.
	CapLifecycle = "lifecycle/1"
	// CapLifecycleApply: the target also restarts the launcher, decides what is pending a restart and runs the configure hook of a
	// machine that was set up (box-lifecycle.md, phase 2). A daemon never applies a changed parameter whose `apply` needs this to an agent
	// that lacks it.
	CapLifecycleApply = "lifecycle-apply/1"

	// LifecycleProto is the version of this protocol.
	LifecycleProto = 1

	LifecycleModeHook    = "hook"
	LifecycleModeWatch   = "watch"
	LifecycleModeRestart = "restart"
	LifecycleModeState   = "state"

	// The hooks a box may ship. HookFirstStart and HookConfigure are what this agent runs; the others are declared by a box and
	// refused here until the phases that run them.
	HookFirstStart = "first_start"
	HookConfigure  = "configure"
	HookBackup     = "backup"
	HookRestore    = "restore"
	HookUpgrade    = "upgrade"

	// HooksDir is where a box keeps its hook scripts, in the machine: HooksDir/NAME.
	HooksDir = "/usr/lib/wei/hooks"
	// HookRefused is the exit status of a hook that looked first and says no, with nothing changed.
	HookRefused = 3

	// MaxLifecycleOpen bounds the host's request, and MaxLifecycleLine a line of the agent's.
	MaxLifecycleOpen = 1 << 20
	MaxLifecycleLine = 64 << 10
	// LifecycleEverySeconds is how often the agent looks at an application that is not ready yet or is, and LifecycleRefreshSeconds how
	// often it says the same state again.
	LifecycleEverySeconds   = 5
	LifecycleRefreshSeconds = 300

	// LifecycleStateDir is where the agent keeps its marks, under StateDir.
	LifecycleStateDir = StateDir + "/lifecycle"
	// LifecyclePublishDir is where a hook leaves the files it publishes ($WEI_PUBLISH_DIR), in the state directory (root only).
	LifecyclePublishDir = LifecycleStateDir + "/publish"
	// MaxPublishedFile bounds one published file, and MaxPublishedFiles the files of one hook, MaxPublishedTotal all of them:
	// they are text that goes into a secret volume (a kubeconfig is about 3 KiB), and a line of the agent is at most MaxLifecycleLine.
	MaxPublishedFile  = 8 << 10
	MaxPublishedFiles = 4
	MaxPublishedTotal = 24 << 10

	// The longest a hook may run, by hook: the host clamps the declared time to these and the agent clamps it again.
	MaxFirstStartSeconds = 3600
	MaxConfigureSeconds  = 600
	MaxHookSeconds       = 7200

	// The states a watch reports.
	LifecycleStateReady    = "ready"
	LifecycleStateStarting = "starting"
	LifecycleStateFailed   = "failed"
)

// HookTimeout clamps a declared timeout (seconds) for a hook: the default when it is not given, never more than the hook's most.
func HookTimeout(hook string, declared int) int {
	def, most := 1800, MaxHookSeconds
	switch hook {
	case HookFirstStart:
		def, most = 900, MaxFirstStartSeconds
	case HookConfigure:
		def, most = 120, MaxConfigureSeconds
	}
	if declared <= 0 {
		return def
	}
	return min(declared, most)
}

// LifecycleOpen is the host's first line.
type LifecycleOpen struct {
	V    int    `json:"v"`
	Mode string `json:"mode"`

	// The hook.
	Hook *LifecycleHook `json:"hook,omitempty"`
	// The watch.
	Ready *LifecycleReady `json:"ready,omitempty"`
	// The restart of the application, and the recording of the parameters the next launch reads (state).
	Restart *LifecycleRestart `json:"restart,omitempty"`
}

// MaxPending bounds the names an agent says are pending: the box has at most MaxDeclaredParameters of them.
const MaxPending = 16

// LifecycleRestart is a restart of the application's launcher, or (mode state) the recording of what the next launch reads. It names the unit
// and the parameters, never a command.
type LifecycleRestart struct {
	// Unit is the launcher's systemd unit (NAME.service), checked again by the agent.
	Unit string `json:"unit"`
	// TimeoutSeconds is how long the application may take to answer again after the restart; the agent clamps it to MaxRestartSeconds.
	TimeoutSeconds int `json:"timeout_seconds"`
	// Ready is the box's health check, and the watch's. Nothing is waited for without one: the unit being active is the answer.
	Ready LifecycleReady `json:"ready"`
	// Restart are the names of the box's parameters whose answer needs a restart, ParametersDir the volume where their files are: the
	// agent works out what is pending from them after the restart (nothing is) and for the state mode.
	Restart       []string `json:"restart,omitempty"`
	ParametersDir string   `json:"parameters_dir,omitempty"`
}

// MaxRestartSeconds is the longest an application may take to answer after a restart (the box's limit is the same).
const MaxRestartSeconds = 1800

// LifecycleHook is a hook to run. It names the script; it never carries one.
type LifecycleHook struct {
	// Name is the hook (HookFirstStart ...), and Script the file of the box's HooksDir that is the hook's script.
	Name   string `json:"name"`
	Script string `json:"script"`
	// CredentialsDir is where the credentials volume is in the machine, and Keys the files that must be there before the hook runs
	// (the agent waits for them, up to WaitSeconds).
	CredentialsDir string   `json:"credentials_dir"`
	Keys           []string `json:"keys"`
	// ParametersDir is where the machine's parameters volume is, with the files ParameterKeys (one for each parameter of the box); the
	// hook finds it as $WEI_PARAMETERS_DIR. Empty for a box with no parameters.
	ParametersDir string   `json:"parameters_dir,omitempty"`
	ParameterKeys []string `json:"parameter_keys,omitempty"`
	WaitSeconds   int      `json:"wait_seconds"`
	// SecretKeys are the files of the credentials volume whose content is a secret, and ParameterSecretKeys the same for the parameters
	// volume: the agent reads them and takes their values out of the output before it sends a line (the host cleans again).
	SecretKeys          []string `json:"secret_keys,omitempty"`
	ParameterSecretKeys []string `json:"parameter_secret_keys,omitempty"`
	// TimeoutSeconds bounds the hook; the agent clamps it (HookTimeout).
	TimeoutSeconds int `json:"timeout_seconds"`
	// Version is the box's version ($WEI_VERSION): the catalog version the machine was made from.
	Version string `json:"version,omitempty"`
	// Changed are the names of the parameters that changed since the application was last configured ($WEI_CHANGED; at the first start,
	// every answered one). Running says the application's launcher is active now ($WEI_RUNNING=1).
	Changed []string `json:"changed,omitempty"`
	Running bool     `json:"running,omitempty"`
	// Unit is the application's launcher, so that the agent can say whether the application runs ($WEI_RUNNING) and work out what is pending
	// when the hook ends; Restart are the names of the box's parameters whose answer needs a restart (see LifecycleRestart).
	Unit    string   `json:"unit,omitempty"`
	Restart []string `json:"restart,omitempty"`
	// Publish are the files that the hook leaves in $WEI_PUBLISH_DIR for the credentials volume (a server's own kubeconfig, which it
	// writes only once it runs). The agent sends their text in LifecycleDone.Files when the hook has succeeded; a file that is not there
	// fails the hook. It is the box's list, not the guest's: the host takes no other file from the guest.
	Publish []string `json:"publish,omitempty"`
}

// LifecycleReady is the health check of an application: ready when it listens on TCP (when TCP is not 0) and the command has succeeded
// since (when Exec is not empty). Unit, when given, is asked whether it failed while the application does not answer.
type LifecycleReady struct {
	TCP            int      `json:"tcp,omitempty"`
	Exec           []string `json:"exec,omitempty"`
	Unit           string   `json:"unit,omitempty"`
	CredentialsDir string   `json:"credentials_dir,omitempty"`
	// Restart and ParametersDir make the watch say what is pending a restart (see LifecycleRestart); absent: it says nothing.
	Restart       []string `json:"restart,omitempty"`
	ParametersDir string   `json:"parameters_dir,omitempty"`
}

// LifecycleEvent is a line of the agent.
type LifecycleEvent struct {
	// Out is a line of a hook's output.
	Out string `json:"out,omitempty"`
	// Done ends a hook.
	Done *LifecycleDone `json:"done,omitempty"`
	// State is the state of a watch.
	State *LifecycleReport `json:"state,omitempty"`
	// Unsupported is a reason the agent can't serve this request (the stream ends after it).
	Unsupported string `json:"unsupported,omitempty"`
}

// LifecycleDone says how a hook ended.
type LifecycleDone struct {
	OK bool `json:"ok"`
	// Skipped: it had run already, so nothing ran now (the first start).
	Skipped bool `json:"skipped,omitempty"`
	// Refused: the hook exited with HookRefused: it changed nothing; Error is the first line it wrote to standard error.
	Refused bool `json:"refused,omitempty"`
	// Exit is the hook's exit status when it ended by itself (absent: it was killed, timed out, or never ran).
	Exit *int `json:"exit,omitempty"`
	// Error says what went wrong, in a sentence.
	Error string `json:"error,omitempty"`
	// Files are the published files of the hook, by name (LifecycleHook.Publish). A first start that was done before says them again.
	Files map[string]string `json:"files,omitempty"`
	// Pending are the names of the parameters that wait for a restart of the application once the hook ended, a restart ended or the
	// parameters were recorded (a name, never a value). Absent when the request did not name the box's restart parameters.
	Pending []string `json:"pending,omitempty"`
}

// LifecycleReport is where an application stands, as the agent sees it.
type LifecycleReport struct {
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	// Pending are the names of the parameters that wait for a restart (see LifecycleRestart); absent when none or when the watch was not asked.
	Pending []string `json:"pending,omitempty"`
}

// Same says whether two reports tell the same: the watch sends a report when it changes, and the daemon applies one when it does.
func (r LifecycleReport) Same(o LifecycleReport) bool {
	return r.State == o.State && r.Detail == o.Detail && slices.Equal(r.Pending, o.Pending)
}
