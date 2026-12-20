//go:build !windows

package desktop

import "github.com/moriyoshi/wei/internal/agent/clipboard"

// clipboard does one action of the daemon's clipboard tool on the desktop's
// clipboard.
func (d *state) clipboard(r CtlRequest) CtlReply {
	q := r.Clipboard
	if q == nil {
		return CtlReply{Error: "clipboard: no request"}
	}
	if err := q.Validate(); err != nil {
		return CtlReply{Error: err.Error()}
	}
	rep, err := clipboard.Do(d.comp, *q)
	if err != nil {
		return CtlReply{Error: err.Error()}
	}
	return CtlReply{OK: true, Clipboard: &rep}
}
