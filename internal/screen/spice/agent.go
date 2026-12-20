package spice

import (
	"errors"
	"unicode/utf8"
)

// Clipboard and text-input messages of the VD agent protocol, carried in
// AgentMsg* messages of the main channel. The standard layouts follow the
// public spice-protocol header vd_agent.h (BSD-3-Clause). A "selection"
// prefix of four bytes is present only when both sides announced
// AgentCapClipboardSelection.

// ClipboardSel says whether messages carry the 4-byte selection prefix.
type ClipboardSel bool

func (s ClipboardSel) prefix() []byte {
	if s {
		return []byte{0, 0, 0, 0} // selection 0: the clipboard (not primary)
	}
	return nil
}

// EncodeClipboardGrab announces that the sender owns clipboard data of the
// given types.
func EncodeClipboardGrab(sel ClipboardSel, types ...uint32) []byte {
	b := sel.prefix()
	for _, t := range types {
		b = append(b, EncodeU32(t)...)
	}
	return b
}

// DecodeClipboardGrab returns the types of a grab message.
func DecodeClipboardGrab(sel ClipboardSel, b []byte) ([]uint32, error) {
	r := NewReader(b)
	if sel {
		r.Bytes(4)
	}
	var types []uint32
	for r.Remaining() >= 4 && len(types) < 32 {
		types = append(types, r.U32())
	}
	return types, r.Err()
}

// EncodeClipboardRequest asks for data of one type.
func EncodeClipboardRequest(sel ClipboardSel, typ uint32) []byte {
	return append(sel.prefix(), EncodeU32(typ)...)
}

// DecodeClipboardRequest returns the requested type.
func DecodeClipboardRequest(sel ClipboardSel, b []byte) (uint32, error) {
	r := NewReader(b)
	if sel {
		r.Bytes(4)
	}
	t := r.U32()
	return t, r.Err()
}

// EncodeClipboardRelease is the body of a release message.
func EncodeClipboardRelease(sel ClipboardSel) []byte { return sel.prefix() }

// EncodeClipboardData is the body of a clipboard data message.
func EncodeClipboardData(sel ClipboardSel, typ uint32, data []byte) []byte {
	return append(append(sel.prefix(), EncodeU32(typ)...), data...)
}

// DecodeClipboardData returns the type and data (aliasing b).
func DecodeClipboardData(sel ClipboardSel, b []byte) (typ uint32, data []byte, err error) {
	r := NewReader(b)
	if sel {
		r.Bytes(4)
	}
	typ = r.U32()
	if r.Err() != nil {
		return 0, nil, r.Err()
	}
	return typ, r.Rest(), nil
}

// ---- private text input ----

// ErrBadText is returned for text that isn't valid UTF-8 or is too long.
var ErrBadText = errors.New("spice: text must be UTF-8 and at most 4000 bytes")

func checkText(s string) error {
	if len(s) > MaxTextInput || !utf8.ValidString(s) {
		return ErrBadText
	}
	return nil
}

// EncodeTextPreedit encodes AgentMsgTextPreedit. begin and end are byte
// offsets into text of the cursor or selection; -1 hides the cursor.
func EncodeTextPreedit(begin, end int32, text string) ([]byte, error) {
	if err := checkText(text); err != nil {
		return nil, err
	}
	var w Writer
	w.I32(begin)
	w.I32(end)
	w.Bytes([]byte(text))
	return w.B, nil
}

// DecodeTextPreedit is the guest's view of EncodeTextPreedit.
func DecodeTextPreedit(b []byte) (begin, end int32, text string, err error) {
	r := NewReader(b)
	begin, end = r.I32(), r.I32()
	if r.Err() != nil {
		return 0, 0, "", r.Err()
	}
	t := r.Rest()
	if err := checkText(string(t)); err != nil {
		return 0, 0, "", err
	}
	return begin, end, string(t), nil
}

// EncodeTextCommit encodes AgentMsgTextCommit.
func EncodeTextCommit(text string) ([]byte, error) {
	if err := checkText(text); err != nil {
		return nil, err
	}
	return []byte(text), nil
}

// DecodeTextCommit is the guest's view of EncodeTextCommit.
func DecodeTextCommit(b []byte) (string, error) {
	if err := checkText(string(b)); err != nil {
		return "", err
	}
	return string(b), nil
}

// EncodeTextOrdered puts the key count in front of the body of a preedit or a commit (cap 49 was negotiated):
// keys is the number of key events (key down and key up) sent on the inputs channel before this message.
func EncodeTextOrdered(keys uint32, body []byte) []byte {
	var w Writer
	w.U32(keys)
	w.Bytes(body)
	return w.B
}

// DecodeTextOrdered is the guest's view of EncodeTextOrdered: the key count and the body that follows it.
func DecodeTextOrdered(b []byte) (keys uint32, body []byte, err error) {
	r := NewReader(b)
	keys = r.U32()
	if r.Err() != nil {
		return 0, nil, r.Err()
	}
	return keys, r.Rest(), nil
}

// EncodeTextAck encodes AgentMsgTextAck (guest to client): how many preedit and commit messages the guest has
// dealt with in this agent connection, counting the ones it dropped.
func EncodeTextAck(texts uint32) []byte {
	var w Writer
	w.U32(texts)
	return w.B
}

// DecodeTextAck decodes it.
func DecodeTextAck(b []byte) (uint32, error) {
	r := NewReader(b)
	n := r.U32()
	return n, r.Err()
}

// CursorRect is the text cursor of the focused guest text field, in screen
// pixels. Enabled is false when no text field has the focus.
type CursorRect struct {
	Enabled    bool
	X, Y, W, H int32
}

// EncodeCursorRect encodes AgentMsgTextCursorRect (guest to client).
func EncodeCursorRect(c CursorRect) []byte {
	var w Writer
	if c.Enabled {
		w.U32(1)
	} else {
		w.U32(0)
	}
	w.I32(c.X)
	w.I32(c.Y)
	w.I32(c.W)
	w.I32(c.H)
	return w.B
}

// DecodeCursorRect decodes it; sizes are clamped to sane values.
func DecodeCursorRect(b []byte) (CursorRect, error) {
	r := NewReader(b)
	c := CursorRect{Enabled: r.U32() != 0, X: r.I32(), Y: r.I32(), W: r.I32(), H: r.I32()}
	if r.Err() != nil {
		return CursorRect{}, r.Err()
	}
	const lim = 1 << 16
	for _, v := range []*int32{&c.X, &c.Y, &c.W, &c.H} {
		*v = max(-lim, min(lim, *v))
	}
	c.W, c.H = max(c.W, 0), max(c.H, 0)
	return c, nil
}

// ---- private resize hint ----

// EncodeResizeHint encodes AgentMsgResizeHint: the size the viewer wants the guest's screen to have.
func EncodeResizeHint(w, h uint32) []byte {
	var wr Writer
	wr.U32(w)
	wr.U32(h)
	return wr.B
}

// DecodeResizeHint is the guest's view of EncodeResizeHint.
func DecodeResizeHint(b []byte) (w, h uint32, err error) {
	r := NewReader(b)
	w, h = r.U32(), r.U32()
	return w, h, r.Err()
}
