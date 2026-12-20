package guest

import (
	"context"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/vdagent"
)

// helperLoop is the service's end wired to a helper's model in memory: the
// requests go through the same JSON as on a pipe.
type helperLoop struct{ m *deskModel }

func (h helperLoop) call(req helperReq, out any, _ time.Duration) error {
	res, err := helperDo(h.m, req)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return roundTrip(res, out)
}

func (h helperLoop) clipboard(_ context.Context, req api.ClipboardRequest) (*api.ClipboardReply, error) {
	r, err := h.m.clipboard(req)
	return r, err
}

func TestSessionBackendThroughTheHelper(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 1024, h: 768, listed: viogpuList}, clip: &fakeClip{}}
	h := helperLoop{newDeskModel(f)}
	b := &sessionBackend{d: h, c: h, p: &recordingPointer{}}
	w, hh, err := b.SetScreen(1300, 800)
	if err != nil || w != 1280 || hh != 720 {
		t.Fatalf("%d %d %v: the closest listed size that fits", w, hh, err)
	}
	if err := b.ClipWrite("grüße\nzwei"); err != nil {
		t.Fatal(err)
	}
	s, st, err := b.ClipRead()
	if err != nil || st != vdagent.ClipText || s != "grüße\nzwei" {
		t.Fatalf("%q %v %v", s, st, err)
	}
	if _, err := b.ClipSeq(); err != nil {
		t.Fatal(err)
	}
	f.secure = true
	if _, _, err := b.SetScreen(800, 600); err == nil {
		t.Fatal("the lock screen is up and the screen was set")
	}
}
