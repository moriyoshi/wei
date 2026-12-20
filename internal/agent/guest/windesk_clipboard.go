package guest

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The clipboard of a Windows machine (POST /v1/desktop/clipboard), served by
// the helper in the signed-in user's session. What the clipboard holds is a
// person's and, for a password manager, secret: it is never put in an error,
// a log or a journal here. UNPROVEN: it has only run against the fake in
// windesk_clipboard_test.go.

// Clipboard formats of the system by number.
const (
	cfText        = 1
	cfBitmap      = 2
	cfMetafile    = 3
	cfOEMText     = 7
	cfDIB         = 8
	cfUnicodeText = 13
	cfEnhMetafile = 14
	cfHDrop       = 15
	cfDIBV5       = 17
)

// clipFmt is a format on the clipboard; Name is that of a registered one.
type clipFmt struct {
	ID   uint32
	Name string
}

// winClip is the open clipboard.
type winClip interface {
	// Formats lists what is on the clipboard (the system adds the ones it
	// can convert to).
	Formats() []clipFmt
	// Dword is the value of a format that holds a number, false when it can't
	// be read.
	Dword(id uint32) (uint32, bool)
	// Text is the CF_UNICODETEXT at most limit units of (without the end
	// mark), and how many units there are in all. errClipNoReply when the owner
	// does not render it in time.
	Text(limit int) (units []uint16, total int, err error)
	// SetText replaces everything with the text (rendered now, kept after
	// the clipboard is closed).
	SetText(u []uint16) error
	// Empty empties the clipboard.
	Empty() error
}

var (
	// errClipBusy: another program kept the clipboard open for the whole wait.
	errClipBusy = errors.New("the clipboard is held open by another program")
	// errClipNoReply: the program that owns the data did not give it in time.
	errClipNoReply = errors.New("the owner of the clipboard did not answer")

	errClipConflict = errCoded{http.StatusConflict, api.CodeConflict, "the clipboard could not be changed: another program holds it, or its owner does not answer"}
)

// Formats that mean "do not keep this": a program that puts a secret on the
// clipboard sets them. The ones that hold a number say so by value 0.
var (
	clipPrivateByName = []string{"ExcludeClipboardContentFromMonitorProcessing", "Clipboard Viewer Ignore"}
	clipPrivateIfZero = []string{"CanIncludeInClipboardHistory", "CanUploadToCloudClipboard"}
)

func isPrivate(c winClip, fs []clipFmt) bool {
	for _, f := range fs {
		if f.Name == "" {
			continue
		}
		for _, n := range clipPrivateByName {
			if strings.EqualFold(f.Name, n) {
				return true
			}
		}
		for _, n := range clipPrivateIfZero {
			if strings.EqualFold(f.Name, n) {
				// A number that can't be read is not taken as a yes.
				if v, ok := c.Dword(f.ID); !ok || v == 0 {
					return true
				}
			}
		}
	}
	return false
}

func hasText(fs []clipFmt) bool {
	for _, f := range fs {
		if f.ID == cfUnicodeText || f.ID == cfText || f.ID == cfOEMText {
			return true
		}
	}
	return false
}

// kindOf says what is on a clipboard with no text: the outcome is the kind.
func kindOf(fs []clipFmt) string {
	pic, files := false, false
	for _, f := range fs {
		switch f.ID {
		case cfHDrop:
			files = true
		case cfDIB, cfDIBV5, cfBitmap, cfMetafile, cfEnhMetafile:
			pic = true
		default:
			if strings.EqualFold(f.Name, "PNG") || strings.EqualFold(f.Name, "image/png") {
				pic = true
			}
		}
	}
	switch {
	case files:
		return api.ClipFiles
	case pic:
		return api.ClipPicture
	}
	return api.ClipOther
}

// fromUTF16 turns clipboard text into UTF-8 with \n for line ends. ok is false
// for text that has an unpaired surrogate.
func fromUTF16(u []uint16) (string, bool) {
	for i := 0; i < len(u); i++ {
		switch {
		case u[i] >= 0xD800 && u[i] < 0xDC00:
			if i+1 >= len(u) || u[i+1] < 0xDC00 || u[i+1] >= 0xE000 {
				return "", false
			}
			i++
		case u[i] >= 0xDC00 && u[i] < 0xE000:
			return "", false
		}
	}
	return strings.ReplaceAll(string(utf16.Decode(u)), "\r\n", "\n"), true
}

// toUTF16 turns UTF-8 text (valid: the request was validated) into clipboard
// text with \r\n for line ends.
func toUTF16(s string) []uint16 {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
	return utf16.Encode([]rune(s))
}

// cutUTF8 cuts s to at most n bytes at a character boundary.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// clipboard does what req says. Errors never carry text.
func (m *deskModel) clipboard(req api.ClipboardRequest) (*api.ClipboardReply, error) {
	if req.Selection == api.SelPrimary {
		return nil, badf("selection: %q does not exist on Windows (only %q)", req.Selection, api.SelClipboard)
	}
	if m.sys.SecureDesktop() {
		return nil, errSecure
	}
	var reply *api.ClipboardReply
	err := m.sys.ClipboardDo(func(c winClip) error {
		var err error
		reply, err = clipboardOn(c, req)
		return err
	})
	switch {
	case err == nil:
		return reply, nil
	case req.Action == api.ClipRead && (errors.Is(err, errClipBusy) || errors.Is(err, errClipNoReply)):
		return &api.ClipboardReply{Outcome: api.ClipNoReply}, nil
	case errors.Is(err, errClipBusy), errors.Is(err, errClipNoReply):
		return nil, errClipConflict
	}
	var coded errCoded
	if errors.As(err, &coded) {
		return nil, err
	}
	// What the system says is a number and a name of a call, not data.
	return nil, errClipConflict
}

func clipboardOn(c winClip, req api.ClipboardRequest) (*api.ClipboardReply, error) {
	switch req.Action {
	case api.ClipSet:
		if err := c.SetText(toUTF16(*req.Text)); err != nil {
			return nil, err
		}
		return &api.ClipboardReply{Outcome: api.ClipDone}, nil
	case api.ClipClear:
		if err := c.Empty(); err != nil {
			return nil, err
		}
		return &api.ClipboardReply{Outcome: api.ClipDone}, nil
	case api.ClipGuard:
		if !req.Bar {
			return &api.ClipboardReply{Outcome: api.ClipDone}, nil
		}
		fs := c.Formats()
		if len(fs) == 0 {
			return &api.ClipboardReply{Outcome: api.ClipDone}, nil
		}
		// Windows can't tell where it came from: anything on it goes.
		if err := c.Empty(); err != nil {
			return nil, err
		}
		return &api.ClipboardReply{Outcome: api.ClipDone, Cleared: hasText(fs)}, nil
	}
	// read
	fs := c.Formats()
	if len(fs) == 0 {
		return &api.ClipboardReply{Outcome: api.ClipEmpty}, nil
	}
	if isPrivate(c, fs) {
		return &api.ClipboardReply{Outcome: api.ClipPrivate}, nil
	}
	if !hasText(fs) {
		return &api.ClipboardReply{Outcome: kindOf(fs)}, nil
	}
	max := req.Max
	if max == 0 {
		max = api.MaxClipboardText
	}
	// One unit more than the limit: if it is there, the text is longer than
	// what can be told (a unit is at least one byte of UTF-8).
	u, total, err := c.Text(api.MaxClipboardText + 1)
	if err != nil {
		return nil, err
	}
	truncated := total > len(u)
	if truncated && len(u) > 0 && u[len(u)-1] >= 0xD800 && u[len(u)-1] < 0xDC00 {
		u = u[:len(u)-1] // a pair cut in two by our own limit
	}
	s, ok := fromUTF16(u)
	if !ok {
		return &api.ClipboardReply{Outcome: api.ClipBadText}, nil
	}
	rep := &api.ClipboardReply{Outcome: api.ClipText}
	if truncated || len(s) > api.MaxClipboardText {
		rep.Unbounded = true
		rep.Cut = true
		rep.Text = cutUTF8(s, max)
		return rep, nil
	}
	if len(s) > max {
		rep.Cut, rep.Size = true, len(s)
		rep.Text = cutUTF8(s, max)
		return rep, nil
	}
	rep.Text = s
	return rep, nil
}
