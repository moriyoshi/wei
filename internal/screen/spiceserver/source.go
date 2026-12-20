package spiceserver

import "github.com/moriyoshi/wei/internal/screen/compositor"

// Source is what a Server serves: a screen to show, and the places where a
// viewer's input, clipboard and text input go. The guest's compositor is one
// (it satisfies Source as it is); the daemon's read-only view of an AI
// client's screen is another, whose input methods do nothing. The server
// calls the input methods only for what a viewer sends, so a Source that
// ignores them is a screen nobody can act on (and a Server with ReadOnly
// does not call them at all).
type Source interface {
	OnClipboard(f func(compositor.ClipboardEvent))
	OnTextInput(f func(compositor.TextInputState))
	SetSink(s compositor.Sink)
	DetachSink(s compositor.Sink)
	SinkReady()

	Key(code uint32, pressed bool)
	ReleaseAllKeys()
	SetLocks(caps, num bool)
	PointerMotion(x, y int)
	PointerButton(code uint32, pressed bool)
	PointerScroll(dx, dy int)
	Resize(w, h int)
	ClipboardOffer(owner any, fetch func() ([]byte, error))
	ClipboardRelease(owner any)
	ClipboardGet(primary bool) (string, error)
	IMEPreedit(text string, cursorBegin, cursorEnd int32)
	IMECommit(text string)
}

var _ Source = (*compositor.Compositor)(nil)
