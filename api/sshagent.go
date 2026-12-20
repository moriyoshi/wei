package api

import "time"

// The objects of the ssh-agent feature (a machine's programs use the person's SSH agent through the guest agent and the daemon:
// docs/ssh-agent.md). Every field is described in openapi.yaml, and api/sshagent_contract_test.go compares the two.

// SSH agent confirmation and source values.
const (
	SSHAgentConfirmEach  = "each"
	SSHAgentConfirmNever = "never"
	SSHAgentSourceAny    = "any"
	SSHAgentSourceCLI    = "cli"
	SSHAgentSourceDaemon = "daemon"
)

// SSHAgentSpec is the policy of a machine's forwarded agent as a spec says it (the Vagrantfile's `ssh_agent`). It applies when
// the spec's ssh.forward_agent is true.
type SSHAgentSpec struct {
	// Keys are the fingerprints (SHA256:...) of the keys the machine may list and sign with; none means every key the agent offers.
	Keys []string `json:"keys,omitempty" api:"elemmaxlen=64,elempattern=oneline"`
	// Hosts restricts signing to named hosts: lines in the shape of known_hosts ("github.com SHA256:..." or "github.com ssh-ed25519 AAAA...") or a bare
	// name that the known_hosts files of the daemon (or of the command line) resolve. None means no restriction.
	Hosts []string `json:"hosts,omitempty" api:"elemminlen=1,elemmaxlen=2048,elempattern=oneline"`
	// Confirm is each (the default: a person decides every signature) or never.
	Confirm string `json:"confirm,omitempty" api:"enum=each|never"`
	// Source is any (the default: the session's own agent, else the daemon's), cli (only the agent a command line offers) or daemon.
	Source string `json:"source,omitempty" api:"enum=any|cli|daemon"`
}

// SSHAgentPolicy is a machine's effective policy, and the body of PUT .../ssh-agent.
type SSHAgentPolicy struct {
	Enabled bool     `json:"enabled"`
	Keys    []string `json:"keys,omitempty" api:"elemmaxlen=64,elempattern=oneline"`
	Hosts   []string `json:"hosts,omitempty" api:"elemminlen=1,elemmaxlen=2048,elempattern=oneline"`
	Confirm string   `json:"confirm,omitempty" api:"enum=each|never"`
	Source  string   `json:"source,omitempty" api:"enum=any|cli|daemon"`
}

// SSHAgentCounters are what a machine's connections did since the daemon started.
type SSHAgentCounters struct {
	Listed  uint64 `json:"listed"`
	Signed  uint64 `json:"signed"`
	Refused uint64 `json:"refused"`
	Asked   uint64 `json:"asked"`
	Denied  uint64 `json:"denied"`
}

// SSHAgentMachine is one machine's agent forwarding.
type SSHAgentMachine struct {
	Environment string `json:"environment"`
	Machine     string `json:"machine"`
	// Enabled says that the machine's sessions get an agent socket.
	Enabled bool `json:"enabled"`
	// Origin says whose policy it is: off (nobody has turned it on), vagrantfile or person.
	Origin string         `json:"origin" api:"enum=off|vagrantfile|person"`
	Policy SSHAgentPolicy `json:"policy"`
	// Problems are the entries of the policy that could not be used (a name no known_hosts file resolves): what they would have
	// allowed is refused.
	Problems []string `json:"problems,omitempty"`
	// Hosts are the host entries as resolved: names and fingerprints.
	Hosts []SSHAgentHost `json:"hosts,omitempty"`
	// Sessions are the agent sockets open in the machine now; Leases the command-line agents offered for it.
	Sessions int              `json:"sessions"`
	Leases   int              `json:"leases"`
	Counters SSHAgentCounters `json:"counters"`
	// Source says what the machine's sessions can reach: the daemon's global agent (ok, absent, down) and whether any lease exists.
	Global string `json:"global" api:"enum=ok|absent|down"`
	// LastSession is how the last attempt to give one of the machine's sessions a socket went; absent until there was one.
	LastSession *SSHAgentLastSession `json:"last_session,omitempty"`
}

// Why a session has no agent socket, or an agent that does not answer (SSHAgentLastSession.Why).
const (
	// SSHAgentWhyNoAgent: the session carries no command-line agent (web terminals and provisioners never do) and the daemon has none.
	SSHAgentWhyNoAgent = "no_agent"
	// SSHAgentWhyNoLease: the machine's source is cli and the session carries no command-line agent.
	SSHAgentWhyNoLease = "no_lease"
	// SSHAgentWhyNoDaemonAgent: the machine's source is daemon and the daemon has none.
	SSHAgentWhyNoDaemonAgent = "no_daemon_agent"
	// SSHAgentWhyMachineFailed: the machine's guest agent could not make the socket.
	SSHAgentWhyMachineFailed = "machine_failed"
	// SSHAgentWhyAgentDown: the session has a socket, and the daemon's agent behind it does not answer.
	SSHAgentWhyAgentDown = "agent_down"
)

// SSHAgentLastSession is how the daemon's last attempt to give a session of a machine an agent socket went, so that a machine that forwards
// and whose shell has no SSH_AUTH_SOCK can say why.
type SSHAgentLastSession struct {
	At time.Time `json:"at"`
	// Socket says that the session got a socket.
	Socket bool `json:"socket"`
	// Why is absent when all is well; see the SSHAgentWhy constants.
	Why string `json:"why,omitempty" api:"enum=no_agent|no_lease|no_daemon_agent|machine_failed|agent_down"`
	// Message is a short reason in the daemon's own words, never the machine's.
	Message string `json:"message,omitempty"`
}

// SSHAgentHost is a resolved entry of `hosts`.
type SSHAgentHost struct {
	Names        []string `json:"names"`
	Fingerprints []string `json:"fingerprints"`
}

// SSHAgentGlobal says what the daemon's own agent is.
type SSHAgentGlobal struct {
	Configured bool `json:"configured"`
	// Kind is socket or command.
	Kind string `json:"kind,omitempty" api:"enum=socket|command"`
	// State is ok (the agent answers), absent (none configured) or down.
	State   string `json:"state" api:"enum=ok|absent|down"`
	Message string `json:"message,omitempty"`
}

// SSHAgentOverview is GET /ssh-agent and the payload of the ssh_agent event.
type SSHAgentOverview struct {
	// Enabled says that the feature is on in the daemon (ssh_agent.enabled).
	Enabled        bool            `json:"enabled"`
	Global         SSHAgentGlobal  `json:"global"`
	ConfirmSeconds int             `json:"confirm_seconds"`
	MaxGrantMin    int             `json:"max_grant_minutes"`
	Pending        []SSHAgentAsked `json:"pending"`
}

// SSHAgentKey is a key as a person is shown it.
type SSHAgentKey struct {
	Fingerprint string `json:"fingerprint"`
	Type        string `json:"type,omitempty"`
	// Comment is what the person's agent calls the key; it is never sent to a machine.
	Comment string `json:"comment,omitempty"`
}

// SSHAgentPurpose is what a signature is for, as far as the daemon could tell from the data the machine sent.
type SSHAgentPurpose struct {
	// Kind is userauth (an SSH login to Host), sshsig (a signed message: git, ssh-keygen -Y sign) or other.
	Kind string `json:"kind" api:"enum=userauth|sshsig|other"`
	// User is the account the machine says it logs in as (userauth); the machine's word.
	User string `json:"user,omitempty"`
	// HostFingerprint and HostType are the host key the connection was bound to (session-bind); HostNames are the names that
	// the policy's entries give that key.
	HostFingerprint string   `json:"host_fingerprint,omitempty"`
	HostType        string   `json:"host_type,omitempty"`
	HostNames       []string `json:"host_names,omitempty"`
	// Namespace is the SSHSIG namespace ("git").
	Namespace string `json:"namespace,omitempty"`
	// Digest is the SHA-256 of the data, in hex.
	Digest string `json:"digest,omitempty"`
}

// SSHAgentProgram is the program in the machine that asked: the machine's word, shown to a person and never decided on.
type SSHAgentProgram struct {
	Name string `json:"name,omitempty"`
	PID  int    `json:"pid,omitempty"`
	User string `json:"user,omitempty"`
}

// SSHAgentAsked is a signature that waits for a person, or did.
type SSHAgentAsked struct {
	ID          string `json:"id"`
	Environment string `json:"environment"`
	Machine     string `json:"machine"`
	// State is waiting, allowed, denied or expired.
	State     string           `json:"state" api:"enum=waiting|allowed|denied|expired"`
	Key       SSHAgentKey      `json:"key"`
	Purpose   SSHAgentPurpose  `json:"purpose"`
	Program   *SSHAgentProgram `json:"program,omitempty"`
	Attempts  int              `json:"attempts"`
	CreatedAt time.Time        `json:"created_at"`
	LastAt    time.Time        `json:"last_at"`
	ExpiresAt time.Time        `json:"expires_at"`
	// DecidedBy and Scope say how it ended: "socket" or "web:<label>", once or minutes.
	DecidedBy string `json:"decided_by,omitempty"`
	Scope     string `json:"scope,omitempty"`
}

// SSHAgentDecision is the body of POST .../ssh-agent/pending/{id}.
type SSHAgentDecision struct {
	Decision string `json:"decision" api:"required,enum=allow|deny"`
	// Scope is once (this signature) or minutes (a grant for the machine, the key and the purpose: the same host, the same
	// namespace); only allow has minutes.
	Scope string `json:"scope,omitempty" api:"enum=once|minutes"`
	// Minutes is the length of a grant; the daemon's ssh_agent.max_grant_minutes caps it.
	Minutes int `json:"minutes,omitempty" api:"min=1,max=1440"`
}

// SSHAgentLogEntry is one line of the audit kept in memory.
type SSHAgentLogEntry struct {
	Time    time.Time `json:"time"`
	Machine string    `json:"machine"`
	// Kind is sign, refuse, ask, decide, grant, list, bind or lease.
	Kind    string          `json:"kind"`
	Outcome string          `json:"outcome,omitempty"`
	Reason  string          `json:"reason,omitempty"`
	Key     string          `json:"key,omitempty"`
	Purpose SSHAgentPurpose `json:"purpose,omitzero"`
	By      string          `json:"by,omitempty"`
}

// SSHAgentLog is GET .../ssh-agent/log.
type SSHAgentLog struct {
	Entries []SSHAgentLogEntry `json:"entries"`
}

// Error codes of the ssh-agent routes.
const (
	// CodeSSHAgentOff: the daemon's ssh-agent feature is switched off (409).
	CodeSSHAgentOff = "ssh_agent_off"
	// CodeSSHAgentNotEnabled: the machine's agent forwarding is not on (409).
	CodeSSHAgentNotEnabled = "ssh_agent_not_enabled"
	// CodeSSHAgentUnsupported: the machine's agent can't serve an agent socket (a Windows machine, an agent without ssh-agent/1) (409).
	CodeSSHAgentUnsupported = "ssh_agent_unsupported"
)
