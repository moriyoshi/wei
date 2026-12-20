package api

import "time"

// The lifecycle of a box (docs/catalog.md; .agents/docs/design/box-lifecycle.md): what the box knows of the application inside it. A
// catalog entry declares it under `lifecycle:`; every field is described in openapi.yaml. The text is the box's own, and a box may be
// somebody else's: show it as text only.

// LifecycleDecl is the declaration.
type LifecycleDecl struct {
	// Launcher is how the application is launched; absent when the box does not say.
	Launcher *LifecycleLauncherDecl `json:"launcher,omitempty"`
	// Ready is how the agent tells that the application answers.
	Ready *LifecycleReadyDecl `json:"ready,omitempty"`
	// Data is where the application keeps its state in the machine.
	Data string `json:"data,omitempty"`
	// Hooks are the scripts the box ships, by name (first_start, configure, backup, restore, upgrade).
	Hooks map[string]LifecycleHookDecl `json:"hooks,omitempty"`
}

// LifecycleLauncherDecl says how the application is launched.
type LifecycleLauncherDecl struct {
	Unit           string `json:"unit"`
	RestartTimeout int    `json:"restart_timeout"`
}

// LifecycleReadyDecl is the health check.
type LifecycleReadyDecl struct {
	TCP  int      `json:"tcp,omitempty"`
	Exec []string `json:"exec,omitempty"`
}

// LifecycleHookDecl is a script the box ships.
type LifecycleHookDecl struct {
	// Script is the file of the box's hooks directory.
	Script string `json:"script"`
	// Timeout is the seconds the hook may run, as declared; absent: the hook's default.
	Timeout int      `json:"timeout,omitempty"`
	From    []string `json:"from,omitempty"`
}

// What a machine of a box that knows its application says of it (Machine.lifecycle, Machine.parameters; every field is described in
// openapi.yaml). Nothing here is a secret: a name, an apply word, a state, a hook's name and its result, never a value of a hook's
// output.

// The phases of a machine's lifecycle: the action in progress that the daemon runs, which the application's state is read against (a
// restart is not an incident).
const (
	LifecyclePhaseIdle        = "idle"
	LifecyclePhaseFirstStart  = "first_start"
	LifecyclePhaseConfiguring = "configuring"
	LifecyclePhaseRestarting  = "restarting"
)

// MaxMachineParameterValue is the most characters of a parameter's value that Machine.parameters carries (the rest is cut and
// `truncated` says so): a machine's view travels in every state event.
const MaxMachineParameterValue = 1024

// MachineLifecycle is what a machine's box knows of its application and where it stands.
type MachineLifecycle struct {
	// Supported: the machine's guest agent can run the box's hooks, say what is pending and restart the application. False for an
	// agent that is older than that (and a Windows machine); Pending is then not known and is absent.
	Supported bool `json:"supported"`
	// Phase is the action in progress, set by the daemon.
	Phase string `json:"phase"`
	// Launcher is how the application is launched; absent when the box does not say.
	Launcher *MachineLauncher `json:"launcher,omitempty"`
	// Pending are the parameters whose changed answer needs a restart of the application to take effect, in the box's order.
	Pending []PendingParameter `json:"pending,omitempty"`
	// Last is the last hook the daemon ran for the machine (since the daemon started); absent when it has run none.
	Last *LifecycleLast `json:"last,omitempty"`
}

// MachineLauncher is the application's launcher and the state of the application it launches.
type MachineLauncher struct {
	// Kind is "unit": a systemd unit of the box.
	Kind string `json:"kind"`
	// State is the application's state, as Machine.service.state.
	State ServiceState `json:"state"`
	// RestartTimeout is the seconds a restart may take until the application answers again.
	RestartTimeout int `json:"restart_timeout"`
}

// PendingParameter is a parameter that waits for a restart of the application.
type PendingParameter struct {
	Name  string `json:"name"`
	Apply string `json:"apply"`
}

// LifecycleLast is the result of the last hook that ran.
type LifecycleLast struct {
	// Hook is first_start or configure.
	Hook string `json:"hook"`
	OK   bool   `json:"ok"`
	// Refused: the hook said no and changed nothing (exit status 3); OK is false.
	Refused bool `json:"refused,omitempty"`
	// Exit is the hook's exit status when it ended by itself.
	Exit *int      `json:"exit,omitempty"`
	At   time.Time `json:"at"`
}

// MachineParameter is one answer of a machine that is made from a box with parameters: what the machine has now, and what a change of
// it needs.
type MachineParameter struct {
	Name string `json:"name"`
	// Title is the box's label for it; its own text, to be shown as text only.
	Title string `json:"title,omitempty"`
	// Value is the answer (the default when none was given), cut at MaxMachineParameterValue characters. A secret parameter is not
	// listed.
	Value     string `json:"value"`
	Truncated bool   `json:"truncated,omitempty"`
	// Apply is what a change of it needs: refuse, none, configure or restart.
	Apply string `json:"apply"`
}

// Actions of a ChangeLifecycle entry: what the daemon did for a machine's application. The detail is a name or a number, never the
// text of a hook.
const (
	// ChangeLifecycleConfigure: the box's configure hook ran after a change of parameters (the names are the detail).
	ChangeLifecycleConfigure = "configure"
	// ChangeLifecycleRestart: the application was restarted by the daemon's request.
	ChangeLifecycleRestart = "restart"
	// ChangeLifecyclePending: the application is pending a restart for these parameters (the names are the detail).
	ChangeLifecyclePending = "pending"
	// ChangeLifecycleSettled: nothing is pending any more (a restart, by anyone).
	ChangeLifecycleSettled = "settled"
)

// RestartAppRequest is the body of POST .../:restart-app. It has no field yet; a body is optional.
type RestartAppRequest struct{}
