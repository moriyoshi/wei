package engine

import (
	"context"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// VolumeAttach says how a volume stands on one machine after the engine applied the member list.
type VolumeAttach struct {
	// Device is the device's name (machine.VolumeDeviceName).
	Device string
	// State is api.AttachAttached, api.AttachPendingRestart, api.AttachDetached, api.AttachUnsupported or api.AttachError.
	State  string
	Reason string
}

// Volumer is what the volume service (internal/volumes) needs of an engine: to bring the volume devices of a machine's instance
// to what the member list says, while the machine exists.
type Volumer interface {
	// VolumeApply makes the volume devices of the machine's instance the ones the provider returns now, as far as Incus lets it
	// while the machine is in the state it is in: a container takes them at once (running or not); a VM only while it is stopped,
	// and then at its next build, so that a running VM's answer is pending_restart; a Windows machine is unsupported. A machine
	// that is not created yields no attachments and no error. The answer says each volume's state, by the device name.
	VolumeApply(ctx context.Context, env, machine string) ([]VolumeAttach, error)
	// VolumeSupport says why the machine can't be a member of a shared volume ("" when it can, or when it does not exist).
	VolumeSupport(ctx context.Context, env, machine string) string
}

// VolumeProjector is what the volume service needs of an engine to put the files of config and secret volumes into machines: the
// guest agent's projection (api/volumes.go in the agent's package) and its control stream.
type VolumeProjector interface {
	// VolumeAttach opens the control session of the machine's agent (the host's end): the agent opens a stream in it for each request
	// that a program makes. host.ErrAgentTooOld is the error of an agent that has no volumes/1.
	VolumeAttach(ctx context.Context, env, machine string) (*mux.Session, error)
	// VolumeProject has the agent hold the files at the projection's path. The machine must be running.
	VolumeProject(ctx context.Context, env, machine, name string, p agentapi.VolumeProjection) (*agentapi.VolumeProjected, error)
	// VolumeUnproject has the agent remove a volume's files (gone already is no error).
	VolumeUnproject(ctx context.Context, env, machine, name string) error
	// VolumeOS says the machine's system (windows or linux; "" when it is not known): it decides what a path looks like.
	VolumeOS(ctx context.Context, env, machine string) agentapi.GuestOS
}

// ServiceCredentials is what a service machine's `up` needs of the volume service (docs/catalog.md): to make the secret volume that
// holds the service's credentials, and to know when the machine's agent has the files. The values are given to the service and
// never come back out of it.
type ServiceCredentials interface {
	// EnsureCredentials makes the secret volume Volume in the environment (a volume of that name that the Vagrantfile declared as a
	// secret volume is used as it is), puts the machine in as a member at the default path, and sets the files. Files that the
	// volume has already are kept, so that a password that exists is never replaced by the next `up`; only Replace (a password the
	// person gave) sets them again. It says whether the files were set now.
	EnsureCredentials(ctx context.Context, req CredentialsRequest) (changed bool, err error)
	// CredentialsProjected says whether the machine's agent holds the volume's files (keys) now, and why not when it does not.
	CredentialsProjected(ctx context.Context, env, machine, volume string, keys []string) (ok bool, why string, path string)
	// PublishCredentials puts files that the first boot made (a server's own kubeconfig) into the credentials volume, which the machine and
	// the other members then hold like the other files. Only the names the entry listed reach it; a file that is there with the same
	// content makes no new version.
	PublishCredentials(ctx context.Context, env, volume string, files map[string][]byte) error
	// CredentialValues are the secret values in the volume (the password), so that what a first boot prints can be cleaned of them. The caller never logs,
	// stores or returns them.
	CredentialValues(env, volume string) []string
	// EnsureParameters makes the machine's parameters volume (a secret volume with the machine as its only member) and sets the file of
	// each answer, replacing what was there: the files follow the latest answers. It says whether any file changed. The volume is deleted
	// with its machine (MachineGone), not with its environment.
	EnsureParameters(ctx context.Context, req ParametersRequest) (changed bool, err error)
	// DropParameters deletes a machine's parameters volume now that the machine is gone. The real engine does not call it: it tells the volume
	// service that the machine is gone (machine.VolumeProvider), which does this and more. An engine that has no such word (the fake) does.
	DropParameters(ctx context.Context, env, machine string)
}

// ParametersRequest is EnsureParameters's request. Files are one file for each parameter of the machine, named by the parameter, holding the
// value exactly (no newline added).
type ParametersRequest struct {
	Environment, Machine, Volume string
	Files                        map[string][]byte
}

// String is what a request looks like in a log: no value.
func (r ParametersRequest) String() string {
	return "parameters " + r.Volume + " of " + r.Environment + "/" + r.Machine
}

// CredentialsRequest is EnsureCredentials's request. Files hold the password: nothing that holds one is logged.
type CredentialsRequest struct {
	Environment, Machine, Volume string
	Files                        map[string][]byte
	Replace                      bool
}

// String is what a request looks like in a log: no value.
func (r CredentialsRequest) String() string {
	return "credentials " + r.Volume + " of " + r.Environment + "/" + r.Machine
}
