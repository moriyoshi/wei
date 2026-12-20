package guest

import (
	"context"
	"errors"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/vdagent"
)

// deskCaller is what the Windows backend of the SPICE agent needs of the
// service's desktop manager: a request to the helper in the signed-in session.
type deskCaller interface {
	call(req helperReq, out any, wait time.Duration) error
}

// clipper is the desktop manager's clipboard.
type clipper interface {
	clipboard(ctx context.Context, req api.ClipboardRequest) (*api.ClipboardReply, error)
}

// sessionBackend is the screen and the clipboard of the signed-in user, as the
// console's SPICE agent (internal/agent/vdagent) reaches them: through the
// helper that runs in that user's session. Nobody signed in, or the lock screen
// up, are errors ("not now"); the agent tells the viewer so.
type sessionBackend struct {
	d deskCaller
	c clipper
	p pointerer
}

// pointerer is the input process's manager (pointer_input.go): the pointer is not the user helper's to move, because
// that one can't send input to an elevated window or to the lock screen.
type pointerer interface {
	Pointer(x, y int, buttons uint32) error
}

var _ vdagent.Backend = (*sessionBackend)(nil)

func (b *sessionBackend) SetScreen(w, h int) (int, int, error) {
	var r displayResult
	if err := b.d.call(helperReq{Op: "display", Display: &displayReq{W: w, H: h}}, &r, 20*time.Second); err != nil {
		return 0, 0, err
	}
	return r.W, r.H, nil
}

func (b *sessionBackend) Pointer(x, y int, buttons uint32) error {
	return b.p.Pointer(x, y, buttons)
}

func (b *sessionBackend) ClipSeq() (uint32, error) {
	var r clipSeqResult
	if err := b.d.call(helperReq{Op: "clipseq"}, &r, 5*time.Second); err != nil {
		return 0, err
	}
	return r.Seq, nil
}

func (b *sessionBackend) ClipRead() (string, vdagent.ClipState, error) {
	r, err := b.c.clipboard(context.Background(), api.ClipboardRequest{Action: api.ClipRead})
	if err != nil {
		return "", vdagent.ClipEmpty, err
	}
	switch r.Outcome {
	case api.ClipText:
		if r.Cut || r.Unbounded {
			return "", vdagent.ClipOther, nil // text too long to share is not shared in pieces
		}
		return r.Text, vdagent.ClipText, nil
	case api.ClipEmpty:
		return "", vdagent.ClipEmpty, nil
	case api.ClipPrivate:
		return "", vdagent.ClipPrivate, nil
	}
	return "", vdagent.ClipOther, nil
}

func (b *sessionBackend) ClipWrite(text string) error {
	r, err := b.c.clipboard(context.Background(), api.ClipboardRequest{Action: api.ClipSet, Text: &text})
	if err != nil {
		return err
	}
	if r.Outcome != api.ClipDone {
		return errors.New("the clipboard was not set")
	}
	return nil
}
