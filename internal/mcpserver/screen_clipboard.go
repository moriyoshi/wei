package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/mcpscreen"
)

// What the clipboard tool hands to a model by default, and at most: the text
// is the machine's and is read once, so a model does not take in a megabyte it
// did not ask for. A script reads up to the limit of the viewer link.
const (
	clipboardDefaultRead = 16 << 10
	clipboardMaxRead     = 64 << 10
	// clipboardMaxSet is the most text one call sets: a request is one JSON body of
	// at most 1 MiB, and escaping can make text six times as long. screen_script
	// builds the text in the script and sets up to the limit of the viewer link.
	clipboardMaxSet = 128 << 10
)

type clipboardArgs struct {
	Handle    string  `json:"handle" jsonschema:"the screen's handle (scr_...)"`
	Action    string  `json:"action" jsonschema:"read, set or clear"`
	Text      *string `json:"text,omitempty" jsonschema:"for set: the text to put on the clipboard (UTF-8, at most 128 KiB); it replaces what is there"`
	Selection string  `json:"selection,omitempty" jsonschema:"clipboard (default; what ctrl-v pastes) or primary (what a middle click pastes, on a Linux desktop)"`
	MaxBytes  int     `json:"max_bytes,omitempty" jsonschema:"for read: the most text to return (default 16384, at most 65536); the reply says when it cut"`
}

const clipboardConsoleAdvice = "A VM console shows pixels only, so there is no clipboard that a tool can reach. Copy and paste inside the machine with screen_input keys ctrl-c and ctrl-v (ctrl-shift-c and ctrl-shift-v in a terminal), and look at a screenshot."

func (s *Server) screenClipboard(ctx context.Context, c mcpauth.Caller, in clipboardArgs, a *call) (string, error) {
	sess, err := s.screen(c, in.Handle, a)
	if err != nil {
		return "", err
	}
	if err := s.live(sess); err != nil {
		return "", err
	}
	if !sess.HasWindows() {
		return "", refuse("not_supported", "%s", clipboardConsoleAdvice)
	}
	sel := in.Selection
	if sel == "" {
		sel = api.SelClipboard
	}
	req := api.ClipboardRequest{Action: in.Action, Selection: sel}
	if in.Action != api.ClipSet && in.Text != nil {
		return "", refuse("invalid", "Nothing was done. text: only set takes text")
	}
	switch in.Action {
	case api.ClipRead:
		if in.MaxBytes < 0 || in.MaxBytes > clipboardMaxRead {
			return "", refuse("invalid", "Nothing was done. max_bytes: must be from 1 to %d (screen_script can read up to 1 MiB)", clipboardMaxRead)
		}
		req.Max = in.MaxBytes
		if req.Max == 0 {
			req.Max = clipboardDefaultRead
		}
	case api.ClipSet:
		if in.Text == nil {
			return "", refuse("invalid", "Nothing was done. text: set needs the text to put on the clipboard")
		}
		if len(*in.Text) > clipboardMaxSet {
			return "", refuse("invalid", "Nothing was done. text: %d bytes is more than the %d that one call takes (screen_script can build text in the script and set up to %d)", len(*in.Text), clipboardMaxSet, api.MaxClipboardText)
		}
		req.Text = in.Text
		a.inBytes = len(*in.Text)
	case api.ClipClear:
	default:
		return "", refuse("invalid", "Nothing was done. action: %q is not read, set or clear", oneLine(in.Action, 20))
	}
	if err := req.Validate(); err != nil {
		return "", refuse("invalid", "Nothing was done. %v", err)
	}
	rep, err := sess.Clipboard(ctx, req)
	switch {
	case err == nil:
	case errors.Is(err, mcpscreen.ErrClipboardUnsupported):
		return "", refuse("not_supported", "%s", clipboardOldAgent)
	case errors.Is(err, mcpscreen.ErrNoClipboard):
		return "", refuse("not_supported", "%s", clipboardConsoleAdvice)
	case ctx.Err() != nil:
		return "", refuse("cancelled", "the request was cancelled")
	default:
		return "", s.explainScreen(err, "", "", sess.Kind())
	}
	// The audit line: what was done and how much, never the text.
	a.detail = fmt.Sprintf("clipboard %s selection=%s", in.Action, sel)
	var r reply
	r.line("selection: %s", sel)
	switch in.Action {
	case api.ClipSet:
		a.detail += fmt.Sprintf(" bytes=%d", len(*in.Text))
		r.line("The %s now holds the %d bytes of text you gave, in place of what was there. Paste it into a program with screen_input keys ctrl-v (ctrl-shift-v in a terminal). It stays until something replaces it or the desktop stops.", clipboardName(sel), len(*in.Text))
	case api.ClipClear:
		r.line("The %s is empty now.", clipboardName(sel))
	default:
		a.detail += fmt.Sprintf(" outcome=%s bytes=%d", rep.Outcome, len(rep.Text))
		s.clipboardRead(&r, rep, req.Max, sel)
	}
	return r.String(), nil
}

const clipboardOldAgent = "This machine's guest agent cannot read or set the clipboard yet (an older agent; it is replaced when the machine is next started or provisioned). Nothing was done. Copy and paste inside the machine with screen_input keys ctrl-c and ctrl-v."

func clipboardName(sel string) string {
	if sel == api.SelPrimary {
		return "primary selection"
	}
	return "clipboard"
}

// clipboardRead says what a read found.
func (s *Server) clipboardRead(r *reply, rep *api.ClipboardReply, max int, sel string) {
	name := clipboardName(sel)
	switch rep.Outcome {
	case api.ClipText:
		switch {
		case rep.Unbounded:
			r.line("The text is more than 1 MiB. Showing the first %d bytes (cut). max_bytes asks for more, up to %d; screen_script reads up to 1 MiB.", len(rep.Text), clipboardMaxRead)
		case rep.Cut:
			r.line("The text is %d bytes. Showing the first %d (cut). max_bytes asks for more, up to %d; screen_script reads up to 1 MiB.", rep.Size, len(rep.Text), clipboardMaxRead)
		default:
			r.line("The text is %d bytes.", len(rep.Text))
		}
		r.guest("guest clipboard text", rep.Text)
	case api.ClipEmpty:
		r.line("The %s is empty.", name)
	case api.ClipPicture:
		r.line("The %s holds a picture and no text. Its content is not read; screen_screenshot shows what is on the screen.", name)
	case api.ClipFiles:
		r.line("The %s holds files (a list of paths, no text). Its content is not read.", name)
	case api.ClipOther:
		r.line("The %s holds something that is not text. Its content is not read.", name)
	case api.ClipPrivate:
		r.line("The program that copied this marked it as private (a password, for example), so it is not read.")
	case api.ClipNoReply:
		r.line("The program that owns the %s did not answer in time (3 seconds). Nothing was read. Try again in a moment, or copy again in the program.", name)
	case api.ClipGone:
		r.line("The program that owned the %s has gone, so there is nothing to read.", name)
	case api.ClipBadText:
		r.line("The program that owns the %s sent bytes that are not text (not valid UTF-8). Nothing is shown.", name)
	default:
		r.line("The machine answered with something unknown (%s). Nothing was read.", oneLine(rep.Outcome, 20))
	}
}

// clipboard answers the clipboard operations of a screen script. Its replies
// are text for the script: the first line says what was found, the rest is the
// text. Every operation is logged like the tool's call: what, which selection and how
// much, never the text.
func (sc *scriptScreen) clipboard(ctx context.Context, sess *mcpscreen.Session, op string, in []byte) ([]byte, error) {
	if !sess.HasWindows() {
		return nil, errors.New("a VM console has no clipboard that a script can reach: use ctrl-c and ctrl-v with screen.keys")
	}
	var req api.ClipboardRequest
	var n int
	var sel string
	switch op {
	case "screen.clipboard":
		f := strings.Fields(string(in))
		if len(f) != 2 {
			return nil, errors.New("bad arguments")
		}
		max, err := strconv.Atoi(f[1])
		if err != nil || max < 0 {
			return nil, errors.New("bad arguments")
		}
		sel = f[0]
		req = api.ClipboardRequest{Action: api.ClipRead, Selection: sel, Max: max}
	case "screen.set_clipboard":
		head, text, ok := strings.Cut(string(in), "\n")
		if !ok {
			return nil, errors.New("bad arguments")
		}
		if len(text) > api.MaxClipboardText {
			return nil, fmt.Errorf("the text is %d bytes, more than the %d that fit on a clipboard", len(text), api.MaxClipboardText)
		}
		if !utf8.ValidString(text) {
			return nil, errors.New("the text is not valid UTF-8")
		}
		sel, n = head, len(text)
		req = api.ClipboardRequest{Action: api.ClipSet, Selection: sel, Text: &text}
	default:
		sel = strings.TrimSpace(string(in))
		req = api.ClipboardRequest{Action: api.ClipClear, Selection: sel}
	}
	if err := req.Validate(); err != nil {
		return nil, errors.New(oneLine(err.Error(), 200))
	}
	rep, err := sess.Clipboard(ctx, req)
	switch {
	case errors.Is(err, mcpscreen.ErrClipboardUnsupported):
		return nil, errors.New("this machine's guest agent cannot read or set the clipboard yet: use ctrl-c and ctrl-v with screen.keys")
	case err != nil:
		return nil, scriptErr(err)
	}
	if req.Action == api.ClipRead {
		n = len(rep.Text)
	}
	env, machine := sess.Machine()
	sc.s.log.Info("MCP clipboard", "caller", sc.c.Owner, "machine", env+"/"+machine, "handle", sc.handle,
		"action", req.Action, "selection", sel, "bytes", n, "via", "script")
	if req.Action != api.ClipRead {
		return nil, nil
	}
	kind := rep.Outcome
	if rep.Outcome == api.ClipText && rep.Unbounded && req.Max == 0 {
		return []byte("unbounded\n"), nil
	}
	return []byte(kind + "\n" + rep.Text), nil
}
