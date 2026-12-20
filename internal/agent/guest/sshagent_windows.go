//go:build windows

package guest

import "net"

// Windows machines have no agent socket yet: the design is a named pipe for each session (.agents/docs/design/ssh-agent.md), which
// needs a real Windows to build and test.
const sshAgentSupported = false

const defaultSSHAgentDir = ""

var platformSSHAgentListen func(dir, id, user string) (net.Listener, string, func(), error)
