//go:build !windows

package guest

import (
	"context"
	"sync"
)

// The SPICE agent of the console is done for Windows machines. On Linux the
// agent does not open the console's agent port: a graphical Linux machine runs
// spice-vdagent (or its compositor's own agent), and resizing and the clipboard
// of an X11 or Wayland session need that session's own protocol, which is not
// done here. See .agents/docs/design/vdagent.md.
func (s *Server) startSpiceAgent(context.Context, *sync.WaitGroup) {}
