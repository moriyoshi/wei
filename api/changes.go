package api

import (
	"strings"
	"time"
)

// Kinds of a change (ChangeEntry.Kind).
const (
	ChangeOperation  = "operation"
	ChangeVolume     = "volume"
	ChangeEgressRule = "egress-rule"
	ChangeSSHServer  = "ssh-server"
	ChangeService    = "service"
	ChangeUSB        = "usb"
	ChangeLifecycle  = "lifecycle"
	ChangePlugin     = "plugin"
	// ChangeIncusConfig: a person answered about the keys of a machine's incus_config that are not on the daemon's list (allow, decline, revoke).
	ChangeIncusConfig = "incus-config"
	// ChangeFunnel: a Tailscale Funnel rule of a machine (docs/tailscale.md): a person opened it, closed it or declined a Vagrantfile's ask, or the
	// daemon ended it or saw it fail. It names the ports and the public address, never a visitor.
	ChangeFunnel = "funnel"
	// ChangePeerRule: a rule between the machines of an environment (routed peers) or its mode was changed by a person (docs/egress.md, "Between machines").
	ChangePeerRule = "peer-rule"
)

// Actions of a ChangeFunnel entry. close is by a person, or by the daemon when a rule ends by itself (the Detail says why); error is the daemon saying
// that the host program gave up on a rule.
const (
	ChangeFunnelOpen    = "open"
	ChangeFunnelClose   = "close"
	ChangeFunnelDecline = "decline"
	ChangeFunnelError   = "error"
)

// Actions of a ChangeService entry: where a machine's service stands, as its guest agent says it (never a password).
const (
	ChangeServiceFirstBoot = "first_boot"
	ChangeServiceReady     = "ready"
	ChangeServiceNotReady  = "not_ready"
	ChangeServiceFailed    = "failed"
)

// Actions of a ChangeSSHServer entry: the state of a machine's SSH server, as its guest says it.
const (
	ChangeSSHFound      = "found"
	ChangeSSHFoundAgain = "found_again"
	ChangeSSHStopped    = "stopped"
	ChangeSSHAbsent     = "absent"
)

// Classes of who changed something (ChangeEntry.ByClass).
const (
	ByPerson      = "person"
	ByVagrantfile = "vagrantfile"
	ByMachine     = "machine"
	ByDaemon      = "daemon"
)

// Outcomes of a change (ChangeEntry.Outcome).
const (
	OutcomeStarted   = "started"
	OutcomeOK        = "ok"
	OutcomeFailed    = "failed"
	OutcomeRefused   = "refused"
	OutcomeCancelled = "cancelled"
)

// ChangeEntry is one line of the change log (GET /changes). It never has a secret's value, and what a guest wrote in it is cleaned
// and short.
type ChangeEntry struct {
	ID          string    `json:"id"`
	Time        time.Time `json:"time"`
	Environment string    `json:"environment,omitempty"`
	Kind        string    `json:"kind"`
	Action      string    `json:"action"`
	Subject     string    `json:"subject,omitempty"`
	Machines    []string  `json:"machines,omitempty"`
	// By is who: person, web or socket (a person), vagrantfile, machine:<name>, or daemon.
	By      string `json:"by"`
	ByClass string `json:"by_class"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail,omitempty"`
	// Operation is the operation's id, when there is one.
	Operation string `json:"operation,omitempty"`
}

// ChangeList is the answer of GET /changes: newest first.
type ChangeList struct {
	Entries    []ChangeEntry `json:"entries"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

// ByClassOf says which class of actor a `by` belongs to: vagrantfile (or a plugin of the Vagrantfile), machine (machine:<name>, or what a guest asked), daemon, or
// else a person (the web UI, the socket, incusd's proxy, an API client).
func ByClassOf(by string) string {
	switch {
	case by == "vagrantfile" || strings.HasPrefix(by, "plugin:"):
		return ByVagrantfile
	case by == "machine" || strings.HasPrefix(by, "machine:") || by == "guest":
		return ByMachine
	case by == "daemon":
		return ByDaemon
	}
	return ByPerson
}

// ValidChangeByClass says whether s is one of the classes.
func ValidChangeByClass(s string) bool {
	switch s {
	case ByPerson, ByVagrantfile, ByMachine, ByDaemon:
		return true
	}
	return false
}
