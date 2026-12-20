//go:build windows

package guest

import "net"

// Windows machines have no relays yet: a socket whose owner is the machine's user needs a real Windows to build and test.
const relaySupported = false

var platformRelayListen func(dir, name, user string) (net.Listener, string, func(), error)
