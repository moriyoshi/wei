package guest

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// A clipboard in memory with the ways a real one fails: held open by another
// program, an owner that never renders its data, a registered format that
// means "do not keep this".

type fakeClip struct {
	fmts      []clipFmt
	dwords    map[uint32]uint32
	text      []uint16
	busy      bool // another program keeps it open
	noReply   bool // the owner never renders
	failEmpty bool

	emptied, textReads int
	sets               [][]uint16
}

func (f *fakeSys) ClipboardDo(do func(c winClip) error) error {
	if f.clip.busy {
		return errClipBusy
	}
	return do(f.clip)
}

func (c *fakeClip) Formats() []clipFmt { return append([]clipFmt(nil), c.fmts...) }
func (c *fakeClip) Dword(id uint32) (uint32, bool) {
	v, ok := c.dwords[id]
	return v, ok
}
func (c *fakeClip) Text(limit int) ([]uint16, int, error) {
	c.textReads++
	if c.noReply {
		return nil, 0, errClipNoReply
	}
	u := c.text
	if len(u) > limit {
		u = u[:limit]
	}
	return append([]uint16(nil), u...), len(c.text), nil
}
func (c *fakeClip) SetText(u []uint16) error {
	c.sets = append(c.sets, append([]uint16(nil), u...))
	c.text, c.fmts, c.dwords = append([]uint16(nil), u...), []clipFmt{{ID: cfUnicodeText}}, nil
	return nil
}
func (c *fakeClip) Empty() error {
	if c.failEmpty {
		return errors.New("EmptyClipboard: error 5")
	}
	c.emptied++
	c.text, c.fmts, c.dwords = nil, nil, nil
	return nil
}

func withText(s string) *fakeClip {
	u := utf16.Encode([]rune(s))
	return &fakeClip{fmts: []clipFmt{{ID: cfUnicodeText}, {ID: cfText}}, text: u}
}

func clipDesk(c *fakeClip) (*deskModel, *fakeSys) {
	f := &fakeSys{clip: c}
	return newDeskModel(f), f
}

func clipReq(action string, mod ...func(*api.ClipboardRequest)) api.ClipboardRequest {
	r := api.ClipboardRequest{Action: action}
	for _, m := range mod {
		m(&r)
	}
	return r
}

func TestClipboardReadTextTurnsCRLFIntoLF(t *testing.T) {
	m, _ := clipDesk(withText("one\r\ntwo\r\nthree\rfour"))
	r, err := m.clipboard(clipReq(api.ClipRead))
	if err != nil || r.Outcome != api.ClipText || r.Text != "one\ntwo\nthree\rfour" || r.Cut || r.Size != 0 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestClipboardReadCutsAtACharacter(t *testing.T) {
	m, _ := clipDesk(withText("héllo")) // h, e-acute (2 bytes), llo: 6 bytes
	r, err := m.clipboard(clipReq(api.ClipRead, func(q *api.ClipboardRequest) { q.Max = 2 }))
	if err != nil || r.Text != "h" || !r.Cut || r.Size != 6 || r.Unbounded {
		t.Fatalf("%+v %v", r, err)
	}
	r, _ = m.clipboard(clipReq(api.ClipRead, func(q *api.ClipboardRequest) { q.Max = 3 }))
	if r.Text != "hé" || !r.Cut {
		t.Fatalf("%+v", r)
	}
	// An astral character is not cut in the middle either.
	m, _ = clipDesk(withText("a\U0001F600b")) // 1 + 4 + 1
	r, _ = m.clipboard(clipReq(api.ClipRead, func(q *api.ClipboardRequest) { q.Max = 4 }))
	if r.Text != "a" || !r.Cut || r.Size != 6 {
		t.Fatalf("%+v", r)
	}
}

func TestClipboardReadMoreThanTheLimitIsUnbounded(t *testing.T) {
	for name, text := range map[string]string{
		"units": strings.Repeat("a", api.MaxClipboardText+10),
		"bytes": strings.Repeat("中", api.MaxClipboardText/3+10), // fewer units than the limit, more bytes
	} {
		m, _ := clipDesk(withText(text))
		r, err := m.clipboard(clipReq(api.ClipRead, func(q *api.ClipboardRequest) { q.Max = 100 }))
		if err != nil || r.Outcome != api.ClipText || !r.Unbounded || r.Size != 0 || !r.Cut || len(r.Text) > 100 || len(r.Text) < 98 {
			t.Errorf("%s: outcome %q unbounded %v size %d cut %v len %d %v", name, r.Outcome, r.Unbounded, r.Size, r.Cut, len(r.Text), err)
		}
	}
}

func TestClipboardReadWhatIsNotText(t *testing.T) {
	png := &fakeClip{fmts: []clipFmt{{ID: 0xC123, Name: "PNG"}}}
	for _, c := range []struct {
		name    string
		clip    *fakeClip
		outcome string
	}{
		{"nothing", &fakeClip{}, api.ClipEmpty},
		{"dib", &fakeClip{fmts: []clipFmt{{ID: cfDIB}}}, api.ClipPicture},
		{"dibv5", &fakeClip{fmts: []clipFmt{{ID: cfDIBV5}}}, api.ClipPicture},
		{"bitmap", &fakeClip{fmts: []clipFmt{{ID: cfBitmap}}}, api.ClipPicture},
		{"png", png, api.ClipPicture},
		{"files", &fakeClip{fmts: []clipFmt{{ID: cfHDrop}, {ID: 0xC200, Name: "Shell IDList Array"}}}, api.ClipFiles},
		{"other", &fakeClip{fmts: []clipFmt{{ID: 0xC300, Name: "Rich Text Format"}}}, api.ClipOther},
	} {
		m, _ := clipDesk(c.clip)
		r, err := m.clipboard(clipReq(api.ClipRead))
		if err != nil || r.Outcome != c.outcome || r.Text != "" {
			t.Errorf("%s: %+v %v", c.name, r, err)
		}
		if c.clip.textReads != 0 {
			t.Errorf("%s: text was read", c.name)
		}
	}
	// A picture with text beside it is text.
	c := withText("caption")
	c.fmts = append(c.fmts, clipFmt{ID: cfDIB})
	m, _ := clipDesk(c)
	if r, _ := m.clipboard(clipReq(api.ClipRead)); r.Outcome != api.ClipText || r.Text != "caption" {
		t.Fatalf("%+v", r)
	}
}

// What a program that puts a secret there marks it with: never read, whatever
// else is on it.
func TestClipboardPrivateByEachMarkAndNeverRead(t *testing.T) {
	for _, c := range []struct {
		name string
		fmts []clipFmt
		dw   map[uint32]uint32
		priv bool
	}{
		{"exclude from monitoring", []clipFmt{{ID: 0xC001, Name: "ExcludeClipboardContentFromMonitorProcessing"}}, nil, true},
		{"viewer ignore", []clipFmt{{ID: 0xC002, Name: "Clipboard Viewer Ignore"}}, nil, true},
		{"history off", []clipFmt{{ID: 0xC003, Name: "CanIncludeInClipboardHistory"}}, map[uint32]uint32{0xC003: 0}, true},
		{"cloud off", []clipFmt{{ID: 0xC004, Name: "CanUploadToCloudClipboard"}}, map[uint32]uint32{0xC004: 0}, true},
		{"history on is not private", []clipFmt{{ID: 0xC003, Name: "CanIncludeInClipboardHistory"}}, map[uint32]uint32{0xC003: 1}, false},
		{"cloud on is not private", []clipFmt{{ID: 0xC004, Name: "CanUploadToCloudClipboard"}}, map[uint32]uint32{0xC004: 1}, false},
		{"a mark that can't be read is a yes", []clipFmt{{ID: 0xC003, Name: "CanIncludeInClipboardHistory"}}, nil, true},
		{"the name's case does not matter", []clipFmt{{ID: 0xC005, Name: "clipboard viewer ignore"}}, nil, true},
	} {
		clip := withText("hunter2")
		clip.fmts = append(clip.fmts, c.fmts...)
		clip.dwords = c.dw
		m, _ := clipDesk(clip)
		r, err := m.clipboard(clipReq(api.ClipRead))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.priv {
			if r.Outcome != api.ClipPrivate || r.Text != "" || clip.textReads != 0 {
				t.Errorf("%s: %+v (text read %d times)", c.name, r, clip.textReads)
			}
		} else if r.Outcome != api.ClipText || r.Text != "hunter2" {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

func TestClipboardNoReplyWhenHeldOpenOrTheOwnerNeverRenders(t *testing.T) {
	clip := withText("x")
	clip.busy = true
	m, _ := clipDesk(clip)
	if r, err := m.clipboard(clipReq(api.ClipRead)); err != nil || r.Outcome != api.ClipNoReply {
		t.Fatalf("held open: %+v %v", r, err)
	}
	clip = withText("x")
	clip.noReply = true
	m, _ = clipDesk(clip)
	if r, err := m.clipboard(clipReq(api.ClipRead)); err != nil || r.Outcome != api.ClipNoReply || r.Text != "" {
		t.Fatalf("never renders: %+v %v", r, err)
	}
}

func TestClipboardBadTextIsTold(t *testing.T) {
	clip := &fakeClip{fmts: []clipFmt{{ID: cfUnicodeText}}, text: []uint16{'a', 0xD800, 'b'}}
	m, _ := clipDesk(clip)
	if r, err := m.clipboard(clipReq(api.ClipRead)); err != nil || r.Outcome != api.ClipBadText || r.Text != "" {
		t.Fatalf("%+v %v", r, err)
	}
	clip.text = []uint16{'a', 0xDC00}
	if r, _ := m.clipboard(clipReq(api.ClipRead)); r.Outcome != api.ClipBadText {
		t.Fatalf("a lone low surrogate: %+v", r)
	}
}

func TestClipboardSetReplacesEverythingWithCRLFAndAstralCharacters(t *testing.T) {
	clip := &fakeClip{fmts: []clipFmt{{ID: cfDIB}, {ID: cfHDrop}}}
	m, _ := clipDesk(clip)
	text := "a\nb\r\nc \U0001F600"
	r, err := m.clipboard(clipReq(api.ClipSet, func(q *api.ClipboardRequest) { q.Text = &text }))
	if err != nil || r.Outcome != api.ClipDone {
		t.Fatalf("%+v %v", r, err)
	}
	if len(clip.sets) != 1 || string(utf16.Decode(clip.sets[0])) != "a\r\nb\r\nc \U0001F600" {
		t.Fatalf("set %q", utf16.Decode(clip.sets[0]))
	}
	if len(clip.fmts) != 1 || clip.fmts[0].ID != cfUnicodeText {
		t.Fatalf("what was there stayed: %+v", clip.fmts)
	}
	// And reading it back gives what was set, with \n.
	back, _ := m.clipboard(clipReq(api.ClipRead))
	if back.Text != "a\nb\nc \U0001F600" {
		t.Fatalf("%q", back.Text)
	}
}

func TestClipboardClearAndGuard(t *testing.T) {
	clip := withText("a person's text")
	m, _ := clipDesk(clip)
	if r, err := m.clipboard(clipReq(api.ClipClear)); err != nil || r.Outcome != api.ClipDone || clip.emptied != 1 {
		t.Fatalf("clear: %+v %v", r, err)
	}
	// Guard with text: cleared, and it says so.
	clip = withText("a person's text")
	m, _ = clipDesk(clip)
	bar := func(q *api.ClipboardRequest) { q.Bar, q.LeaseS = true, 60 }
	if r, err := m.clipboard(clipReq(api.ClipGuard, bar)); err != nil || r.Outcome != api.ClipDone || !r.Cleared || clip.emptied != 1 {
		t.Fatalf("guard with text: %+v %v", r, err)
	}
	// Guard with only a picture: emptied all the same, but there was no text.
	clip = &fakeClip{fmts: []clipFmt{{ID: cfDIB}}}
	m, _ = clipDesk(clip)
	if r, err := m.clipboard(clipReq(api.ClipGuard, bar)); err != nil || r.Cleared || clip.emptied != 1 {
		t.Fatalf("guard with a picture: %+v %v", r, err)
	}
	// Guard on an empty clipboard, and the end of a bar, change nothing.
	clip = &fakeClip{}
	m, _ = clipDesk(clip)
	if r, err := m.clipboard(clipReq(api.ClipGuard, bar)); err != nil || r.Cleared || clip.emptied != 0 {
		t.Fatalf("guard on nothing: %+v %v", r, err)
	}
	clip = withText("x")
	m, _ = clipDesk(clip)
	if r, err := m.clipboard(clipReq(api.ClipGuard)); err != nil || r.Outcome != api.ClipDone || clip.emptied != 0 || r.Cleared {
		t.Fatalf("end of a bar: %+v %v", r, err)
	}
	// A clipboard that can't be emptied is an error: the daemon does not hand
	// the screen out then.
	clip = withText("x")
	clip.failEmpty = true
	m, _ = clipDesk(clip)
	if _, err := m.clipboard(clipReq(api.ClipGuard, bar)); arrCode(err) != api.CodeConflict {
		t.Fatalf("a failed clear: %v", err)
	}
	clip.busy = true
	if _, err := m.clipboard(clipReq(api.ClipGuard, bar)); arrCode(err) != api.CodeConflict {
		t.Fatalf("held open: %v", err)
	}
}

func TestClipboardRefusals(t *testing.T) {
	m, f := clipDesk(withText("x"))
	_, err := m.clipboard(clipReq(api.ClipRead, func(q *api.ClipboardRequest) { q.Selection = api.SelPrimary }))
	var bad badInput
	if !errors.As(err, &bad) || !strings.Contains(err.Error(), "selection") {
		t.Fatalf("primary: %v", err)
	}
	f.secure = true
	if _, err := m.clipboard(clipReq(api.ClipRead)); arrCode(err) != api.CodeSecureDesktop {
		t.Fatalf("secure desktop: %v", err)
	}
}

// What is on the clipboard, and what is set, is never in what is said about a
// failure.
func TestClipboardErrorsCarryNoText(t *testing.T) {
	const secret = "correct-horse-battery-staple"
	for name, mk := range map[string]func() *fakeClip{
		"held open":     func() *fakeClip { c := withText(secret); c.busy = true; return c },
		"cannot empty":  func() *fakeClip { c := withText(secret); c.failEmpty = true; return c },
		"owner silent":  func() *fakeClip { c := withText(secret); c.noReply = true; return c },
		"bad text read": func() *fakeClip { c := withText(secret); c.text = append(c.text, 0xD800); return c },
	} {
		m, _ := clipDesk(mk())
		for _, req := range []api.ClipboardRequest{
			clipReq(api.ClipRead), clipReq(api.ClipClear),
			clipReq(api.ClipGuard, func(q *api.ClipboardRequest) { q.Bar, q.LeaseS = true, 5 }),
		} {
			r, err := m.clipboard(req)
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Errorf("%s %s: the error has the text: %v", name, req.Action, err)
			}
			if r != nil && r.Outcome != api.ClipText && strings.Contains(r.Text, secret) {
				t.Errorf("%s %s: the reply has the text", name, req.Action)
			}
		}
		set := secret
		if _, err := m.clipboard(clipReq(api.ClipSet, func(q *api.ClipboardRequest) { q.Text = &set })); err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%s set: the error has the text: %v", name, err)
		}
	}
}

func TestClipboardThroughTheHelperProtocolValidates(t *testing.T) {
	clip := withText("x")
	m, _ := clipDesk(clip)
	if _, err := helperDo(m, helperReq{Op: "clipboard"}); err == nil {
		t.Error("missing body accepted")
	}
	if _, err := helperDo(m, helperReq{Op: "clipboard", Clipboard: &api.ClipboardRequest{Action: "burn"}}); err == nil {
		t.Error("a bad action accepted")
	}
	res, err := helperDo(m, helperReq{Op: "clipboard", Clipboard: &api.ClipboardRequest{Action: api.ClipRead}})
	if err != nil || res.(*api.ClipboardReply).Text != "x" {
		t.Fatalf("%+v %v", res, err)
	}
}
