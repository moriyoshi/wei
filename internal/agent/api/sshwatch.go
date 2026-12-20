package api

// The SSH server of the machine, watched over the host's session (the target "ssh-watch", capability CapSSHWatch).
//
// A machine whose box has no SSH server at `up` gets no SSH forward; an `sshd` that is installed or started later used to be found
// only by a `provision`. The host opens one stream per machine, sends one JSON line (SSHWatchOpen), and from then on, until it
// closes the stream, the agent sends one JSON line (SSHWatchEvent) with the SSH server's state: at once, then whenever it changed,
// and again now and then even if it did not (so that a line the host missed, or ignored, is made good). The agent looks every
// SSHWatchEvery seconds with checks that cost nothing to speak of (a stat of the program, a connection to the loopback port, the
// host key files), and runs the dearer ones (`sshd -T`, the init system) only when something changed. It watches; it never starts or
// stops a server (that is `PUT /v1/user` with `ssh`, at `up`). Linux and other Unix-like guests only: a Windows agent does not say
// the capability.
//
// What the agent says is the guest's word: the host checks the port and the host keys again (host.ValidSSHState), limits how often
// it acts on a line, and never uses a path, a command or an address from it.
const (
	MuxTargetSSHWatch = "ssh-watch"
	// CapSSHWatch: the target "ssh-watch" reports the SSH server's state.
	CapSSHWatch = "ssh-watch/1"

	// SSHWatchProto is the version of this protocol.
	SSHWatchProto = 1
	// MaxSSHWatchLine bounds a line of the stream (16 host keys of at most 2048 bytes, with room to spare).
	MaxSSHWatchLine = 64 << 10
	// SSHWatchEverySeconds is how often the agent looks, and SSHWatchRefreshSeconds how often it says the state again when
	// nothing changed. They are the agent's choice; the host does not depend on them.
	SSHWatchEverySeconds   = 15
	SSHWatchRefreshSeconds = 300
)

// SSHWatchOpen is the host's first line.
type SSHWatchOpen struct {
	V int `json:"v"`
}

// SSHWatchEvent is a line of the agent: the SSH server's state now.
type SSHWatchEvent struct {
	SSH SSHState `json:"ssh"`
	// Unsupported is a reason the agent can't watch (the stream ends after it); SSH is then empty.
	Unsupported string `json:"unsupported,omitempty"`
}
