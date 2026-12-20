package machine

import "github.com/moriyoshi/wei/api"

// ServiceRecord is what the daemon keeps on the instance of a machine made from a box of the catalog that is a service (KeyService): the
// entry the machine was made from and what the entry said of the service when it was made, so that a machine is followed and shown
// the same whatever the catalog says later. It is in the instance's configuration, which is not a secret's place: there is no password
// in it, and no value of an option that is one.
type ServiceRecord struct {
	Entry   string `json:"entry"`
	Version string `json:"version"`
	// Volume is the machine's credentials volume, Path where the machine has it, Keys the files in it.
	Volume string   `json:"volume"`
	Path   string   `json:"path"`
	Keys   []string `json:"keys"`
	// Host is the name that other machines of the environment reach this one by.
	Host  string            `json:"host"`
	Ports []api.ServicePort `json:"ports"`
	// Connection has no password.
	Connection string `json:"connection"`
	// The health check, as the entry said it.
	TCP  int      `json:"tcp,omitempty"`
	Exec []string `json:"exec,omitempty"`
	Unit string   `json:"unit,omitempty"`
	// ParametersVolume is the machine's parameters volume (`<machine>-parameters`), ParametersPath where the machine has it and ParameterKeys the files
	// in it; empty for an entry that declares no parameter.
	ParametersVolume string   `json:"parameters_volume,omitempty"`
	ParametersPath   string   `json:"parameters_path,omitempty"`
	ParameterKeys    []string `json:"parameter_keys,omitempty"`
	// Parameters are the answers the machine was made with, but the password, which is only said to have been given. A parameter's
	// `apply` says what a different answer later needs; what the entry declares, read when the machine is brought up.
	Parameters    map[string]string `json:"parameters,omitempty"`
	GivenPassword bool              `json:"given_password,omitempty"`
	// FirstBoot: the machine's first boot has run to the end (the agent keeps its own mark in the machine).
	FirstBoot bool `json:"first_boot,omitempty"`
	// RestartTimeout is the seconds a restart of the application may take until it answers again (the box's, when the machine was made).
	RestartTimeout int `json:"restart_timeout,omitempty"`
	// PendingConfigure are the names of the parameters whose answer was changed (apply: configure or restart) and that the box's configure
	// hook has not run for yet: the next `up` runs it, also when the Vagrantfile says nothing new (a hook that failed, a machine that was halted).
	PendingConfigure []string `json:"pending_configure,omitempty"`
}
