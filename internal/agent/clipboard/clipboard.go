//go:build !windows

// Package clipboard does the actions of the daemon's clipboard tool on a
// compositor's clipboard. The agent's desktop and the test displays share it,
// so that a fake answers as the real one does.
//
// Nothing of the text goes into an error or a log.
package clipboard

import (
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor"
)

// Do runs one request (already validated) and says what came of it. When the
// desktop has ended the error is compositor.ErrEnded: that is not an empty
// clipboard, nor a guard that found nothing.
func Do(comp *compositor.Compositor, q api.ClipboardRequest) (api.ClipboardReply, error) {
	primary := q.Selection == api.SelPrimary
	switch q.Action {
	case api.ClipSet:
		if err := comp.ClipboardPut(*q.Text, primary); err != nil {
			return api.ClipboardReply{}, err
		}
		return api.ClipboardReply{Outcome: api.ClipDone}, nil
	case api.ClipClear:
		if err := comp.ClipboardDrop(primary); err != nil {
			return api.ClipboardReply{}, err
		}
		return api.ClipboardReply{Outcome: api.ClipDone}, nil
	case api.ClipGuard:
		cleared, err := comp.ClipboardGuard(q.Bar, time.Duration(q.LeaseS)*time.Second)
		if err != nil {
			return api.ClipboardReply{}, err
		}
		return api.ClipboardReply{Outcome: api.ClipDone, Cleared: cleared}, nil
	}
	l, err := comp.ClipboardLook(primary, q.Max)
	if err != nil {
		return api.ClipboardReply{}, err
	}
	return api.ClipboardReply{Outcome: l.Found, Text: l.Text, Size: l.Size, Cut: l.Cut, Unbounded: l.Unbounded}, nil
}
