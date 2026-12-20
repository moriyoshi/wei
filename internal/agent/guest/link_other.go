//go:build !linux

package guest

import (
	"log"
	"net"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// A machine that is not Linux has no link. Windows would need the Wintun
// driver (wintun.net) next to the agent, which is a file of another project to
// be installed and signed; that is not offered.
type linkManager struct{}

func newLinkManager(string, *log.Logger) *linkManager { return &linkManager{} }

var errLinkOS = errLinkUnsupported{"the link is not offered on this system: a Windows machine would need the Wintun driver (wintun.net), which this agent does not install"}

func (m *linkManager) set(api.LinkConfig) (*api.LinkStatus, error) { return nil, errLinkOS }
func (m *linkManager) status() *api.LinkStatus                     { return &api.LinkStatus{} }
func (m *linkManager) remove() error                               { return nil }
func (m *linkManager) enabled() bool                               { return false }
func (m *linkManager) attach(c net.Conn)                           { c.Close() }
func (m *linkManager) restore()                                    {}
func (m *linkManager) close()                                      {}
