// Package obihost is the host side of OBI for containers (.agents/docs/design/obi.md): the protocol between the daemon and the helper program
// wei-obi, the helper's supervisor that starts one OBI for each container inside that container's PID namespace, and the client the daemon uses.
//
// The helper is the only privileged piece. It is told, by the daemon alone (a root-only socket), a set of instances: the name of an Incus instance of
// ours, the PID of its init process as Incus reports it, a token and a port. It never receives a string that a guest wrote.
package obihost

import (
	"fmt"
	"regexp"
	"time"
)

// DefaultSocket is where the helper listens.
const DefaultSocket = "/run/wei-obi/obi.sock"

const (
	// MaxInstances is how many OBIs the helper runs at once (each is about 100 MB of memory, see the design).
	MaxInstances = 16
	// DefaultLease is how long the helper keeps what it was told without hearing from the daemon again. The daemon syncs every few seconds.
	DefaultLease = 20 * time.Second
	// MaxLease bounds a lease a request may ask for.
	MaxLease = 2 * time.Minute
	// DefaultMaxRSSMiB is the resident memory an OBI may hold before the helper stops it.
	DefaultMaxRSSMiB = 1024
)

// Operations of a Request.
const (
	// OpSync replaces the whole set of instances with the one it carries, renews the lease, and answers the status of each.
	OpSync = "sync"
	// OpStatus answers the status of each, changing nothing.
	OpStatus = "status"
	// OpStop stops every OBI now (the daemon is shutting down).
	OpStop = "stop"
	// OpSupport says whether this computer can run OBI for containers, and why not.
	OpSupport = "support"
)

// Instance is one container to trace.
type Instance struct {
	// ID is the daemon's name for the run (letters, digits and dashes): the status is by it.
	ID string `json:"id"`
	// Name is the Incus instance's name, one of ours; the helper checks that PID is in that instance's cgroup before it does anything.
	Name string `json:"name"`
	// Pid is the PID of the instance's init process in the host's PID namespace, as Incus says.
	Pid int64 `json:"pid"`
	// Port and Token are where OBI sends its OTLP: the daemon's listener on 127.0.0.1:Port, with `Authorization: Bearer Token`.
	Port  int    `json:"port"`
	Token string `json:"token"`
	// MaxRSSMiB is the resident memory above which the helper stops it (0: DefaultMaxRSSMiB).
	MaxRSSMiB int `json:"max_rss_mib,omitempty"`
}

var (
	idRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	nameRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	tokenRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// Validate refuses an instance the helper must not act on, naming the field.
func (i Instance) Validate() error {
	switch {
	case !idRe.MatchString(i.ID):
		return fmt.Errorf("id: must be 1 to 32 lowercase letters, digits and dashes")
	case !nameRe.MatchString(i.Name):
		return fmt.Errorf("name: not the name of an instance")
	case i.Pid < 2 || i.Pid > 1<<30:
		return fmt.Errorf("pid: %d is not the init process of a container", i.Pid)
	case i.Port < 1024 || i.Port > 65535:
		return fmt.Errorf("port: %d is not a port the daemon's listener can have", i.Port)
	case !tokenRe.MatchString(i.Token):
		return fmt.Errorf("token: must be 32 lowercase hexadecimal digits")
	case i.MaxRSSMiB < 0 || i.MaxRSSMiB > 16384:
		return fmt.Errorf("max_rss_mib: at most 16384")
	}
	return nil
}

// Request is one line the daemon sends.
type Request struct {
	Op           string     `json:"op"`
	Instances    []Instance `json:"instances,omitempty"`
	LeaseSeconds int        `json:"lease_seconds,omitempty"`
}

// State is how one OBI goes.
type State string

const (
	StateStarting State = "starting"
	StateRunning  State = "running"
	// StateFailing: it exited, or could not be started; the reason says why, and it is tried again after a pause.
	StateFailing State = "failing"
	// StateWaiting: not started, and not a failure of OBI: the instance is not what the daemon said (see Verify), or is gone.
	StateWaiting State = "waiting"
)

// Status is the helper's account of one instance.
type Status struct {
	ID       string    `json:"id"`
	State    State     `json:"state"`
	Reason   string    `json:"reason,omitempty"`
	Restarts int       `json:"restarts,omitempty"`
	Since    time.Time `json:"since,omitempty"`
}

// Response is the helper's answer.
type Response struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Support is why this computer can't run OBI for containers ("" when it can). Version is the OBI the helper would run.
	Support string   `json:"support,omitempty"`
	Version string   `json:"version,omitempty"`
	Status  []Status `json:"status,omitempty"`
}
