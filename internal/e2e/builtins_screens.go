package e2e

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"strings"
	"sync"
	"time"

	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/mcpscreen"
	scrclient "github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// Screen sessions a scenario opened. The daemon's ticket and password stay
// here: a scenario gets a handle ({id, kind, ...}) and the builtins use the
// secrets, so that they never reach a scenario's output or the recording.
type screenRec struct {
	env, machine string
	sess         api.ScreenSession
	ac           *apiClient
	closed       bool
	held         []*client.ScreenChannel
}

type screenView struct {
	rec    *screenRec
	c      *scrclient.Client
	cancel context.CancelFunc

	mu    sync.Mutex
	chans []*client.ScreenChannel
}

// endReason is why the view ended: the SPICE client's error and the reason in
// the close frame the daemon sent on its channels (the client sees only an
// end of stream).
func (v *screenView) endReason() string {
	var parts []string
	if e := v.c.Err(); e != nil {
		parts = append(parts, e.Error())
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	seen := map[string]bool{}
	for _, ch := range v.chans {
		if code, reason := ch.CloseStatus(); code >= 0 {
			text := fmt.Sprintf("close %d: %s", code, reason)
			if !seen[text] {
				seen[text] = true
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "; ")
}

type screenState struct {
	mu      sync.Mutex
	screens map[string]*screenRec
	views   map[string]*screenView
	seq     int
	cleanup bool
}

func (s *Session) screenState() *screenState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scr == nil {
		s.scr = &screenState{screens: map[string]*screenRec{}, views: map[string]*screenView{}}
	}
	return s.scr
}

// trackScreens makes the session close what a scenario opened, before the
// environments go: the daemon would end the sessions with the machines, but a
// scenario that fails halfway should not leave a viewer talking to a machine
// that is being destroyed.
func (s *Session) trackScreens() {
	st := s.screenState()
	st.mu.Lock()
	first := !st.cleanup
	st.cleanup = true
	st.mu.Unlock()
	if !first {
		return
	}
	s.addCleanup(cleanup{early: true, what: "the screens the scenario opened", do: func(ctx context.Context) error {
		st.mu.Lock()
		views := st.views
		recs := st.screens
		st.views, st.screens = map[string]*screenView{}, map[string]*screenRec{}
		st.mu.Unlock()
		for _, v := range views {
			v.close()
		}
		var errs []error
		for _, r := range recs {
			r.release()
			if r.closed {
				continue
			}
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := r.ac.c.CloseScreen(cctx, r.env, r.machine, r.sess.ID)
			cancel()
			if err != nil && !client.IsNotFound(err) {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}})
}

func (r *screenRec) release() {
	for _, c := range r.held {
		_ = c.Close()
	}
	r.held = nil
}

func (v *screenView) close() {
	v.c.Close()
	v.cancel()
}

// screenArg takes a handle from screen_open, or its id.
func (s *Session) screenArg(v starlark.Value) (*screenRec, error) {
	id := ""
	switch x := v.(type) {
	case starlark.String:
		id = string(x)
	case *starlark.Dict:
		if iv, ok, _ := x.Get(starlark.String("id")); ok {
			id, _ = starlark.AsString(iv)
		}
	}
	st := s.screenState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if r := st.screens[id]; r != nil {
		return r, nil
	}
	return nil, fmt.Errorf("no screen session %q was opened by this scenario (use the value screen_open returned)", id)
}

var inputsWait = 20 * time.Second

// waitInputsUp makes the first input of a call wait, up to 20 seconds, for the viewer's inputs channel: the first
// picture can be there before it is linked, and a key sent then fails with "inputs channel not connected". It does not
// fail itself: an input that still cannot be sent says so. Scenarios should not each do this.
func (s *Session) waitInputsUp(ready func() bool) {
	deadline := time.Now().Add(inputsWait)
	for !ready() && time.Now().Before(deadline) {
		if sleepCtx(s.ctx, 25*time.Millisecond) != nil {
			return
		}
	}
}

func (s *Session) viewArg(v starlark.Value) (*screenView, error) {
	id := ""
	switch x := v.(type) {
	case starlark.String:
		id = string(x)
	case *starlark.Dict:
		if iv, ok, _ := x.Get(starlark.String("view")); ok {
			id, _ = starlark.AsString(iv)
		}
	}
	st := s.screenState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if r := st.views[id]; r != nil {
		return r, nil
	}
	return nil, fmt.Errorf("no screen view %q (use the value screen_view returned)", id)
}

func screenHandle(r *screenRec) *starlark.Dict {
	return dictOf("id", r.sess.ID, "kind", string(r.sess.Kind), "environment", r.env, "machine", r.machine,
		"expires_at", r.sess.ExpiresAt.Format(time.RFC3339), "has_password", r.sess.Password != "",
		"read_only", r.sess.ReadOnly, "client", r.sess.Client)
}

// pictureOf describes the view's framebuffer: its size, whether anything but
// one colour is on it, and a hash that changes when the picture does.
func pictureOf(c *scrclient.Client) (w, h int, nonblank bool, hash uint64) {
	hs := fnv.New64a()
	c.Frame(func(pix []byte, pw, ph int) {
		w, h = pw, ph
		if len(pix) < 4 || w == 0 {
			return
		}
		_, _ = hs.Write(pix)
		first := [4]byte{pix[0], pix[1], pix[2], pix[3]}
		for i := 4; i+4 <= len(pix); i += 4 {
			if pix[i] != first[0] || pix[i+1] != first[1] || pix[i+2] != first[2] {
				nonblank = true
				return
			}
		}
	})
	return w, h, nonblank, hs.Sum64()
}

func pictureDict(c *scrclient.Client) *starlark.Dict {
	w, h, nb, hash := pictureOf(c)
	return dictOf("width", w, "height", h, "nonblank", nb, "hash", fmt.Sprintf("%016x", hash), "rgb_hash", rgbHash(c))
}

// rgbHash is a hash of the picture's colours alone, in the form that
// pictureInfo gives of a PNG: the same picture has the same one in both.
func rgbHash(c *scrclient.Client) string {
	hs := fnv.New64a()
	c.Frame(func(pix []byte, w, h int) {
		for i := 0; i+4 <= len(pix); i += 4 {
			_, _ = hs.Write(pix[i : i+3])
		}
	})
	return fmt.Sprintf("%016x", hs.Sum64())
}

func screenBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "screens", Usage: "screens(env, machine)", API: true,
			Doc: "Lists the screens the machine can show (GET .../screens): {kind, available, reason, ...} for the console and the desktop.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				if err := starlark.UnpackArgs("screens", args, kwargs, "env", &env, "machine", &machine); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				list, err := ac.c.ListScreens(s.ctx, env, machine)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(list)
			}},
		{Name: "screen_open", Usage: `screen_open(env, machine, kind, width=0, height=0, keymap="", take_over=False, watch=False)`, API: true,
			Doc: "Opens a screen session (POST .../screens) of kind \"console\" or \"desktop\" and returns its handle: {id, kind, environment, machine, expires_at, has_password, read_only, client}. With watch=True it is a read-only view of the screen an AI client holds (fails with 409 and code screen_not_held when none does; `client` is the client's own name for itself); screen_view works on it as on any session, and what it sends is dropped. The ticket and password stay with the harness. A console that is open elsewhere fails with 409 and error code screen_in_use (take_over=True forces it); a screen the machine's state does not allow is 409 screen_unavailable; both are in the failure's `code`. Sessions still open when the scenario ends are closed before its environments are removed.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, kind, keymap string
				var width, height int
				var takeOver, watch bool
				if err := starlark.UnpackArgs("screen_open", args, kwargs, "env", &env, "machine", &machine, "kind", &kind,
					"width?", &width, "height?", &height, "keymap?", &keymap, "take_over?", &takeOver, "watch?", &watch); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				sess, err := ac.c.OpenScreen(s.ctx, env, machine, api.ScreenRequest{Kind: api.ScreenKind(kind), Width: width, Height: height, Keymap: keymap, TakeOver: takeOver, Watch: watch})
				if err != nil {
					return nil, apiErr(err)
				}
				s.trackScreens()
				r := &screenRec{env: env, machine: machine, sess: sess, ac: ac}
				st := s.screenState()
				st.mu.Lock()
				st.screens[sess.ID] = r
				st.mu.Unlock()
				return screenHandle(r), nil
			}},
		{Name: "screen_close", Usage: "screen_close(screen)", API: true,
			Doc: "Ends a screen session (DELETE .../screens/{id}); its channels close with \"session closed\". Fails with 404 if it has ended already.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				if err := starlark.UnpackArgs("screen_close", args, kwargs, "screen", &sv); err != nil {
					return nil, err
				}
				r, err := s.screenArg(sv)
				if err != nil {
					return nil, err
				}
				err = r.ac.c.CloseScreen(s.ctx, r.env, r.machine, r.sess.ID)
				if err == nil {
					r.closed = true
				}
				return starlark.None, apiErr(err)
			}},
		{Name: "screen_view", Usage: "screen_view(screen, timeout=30)", API: true,
			Doc: "Connects a SPICE client (the same one the browser uses, built natively) to the session over its channel WebSockets, the way a viewer does: link handshake on the main channel, then display, inputs and cursor. Returns a handle for screen_wait_picture, screen_picture, screen_type and screen_key. Fails if the main channel does not come up in `timeout` seconds. The first input (screen_type, screen_key, screen_pointer) waits up to 20 seconds for the inputs channel to be linked, which can be later than the first picture.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				timeout := number(30)
				if err := starlark.UnpackArgs("screen_view", args, kwargs, "screen", &sv, "timeout?", &timeout); err != nil {
					return nil, err
				}
				r, err := s.screenArg(sv)
				if err != nil {
					return nil, err
				}
				vctx, cancel := context.WithCancel(s.ctx)
				view := &screenView{rec: r, cancel: cancel}
				c := scrclient.New(scrclient.Options{
					Password: r.sess.Password,
					Dial: func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
						ch, err := r.ac.c.DialScreenChannel(vctx, r.env, r.machine, r.sess)
						if err != nil {
							return nil, err
						}
						view.mu.Lock()
						view.chans = append(view.chans, ch)
						view.mu.Unlock()
						return ch, nil
					},
				})
				view.c = c
				// Run takes the client's whole life as its context, so the time limit
				// is kept apart from it.
				done := make(chan error, 1)
				go func() { done <- c.Run(vctx) }()
				select {
				case err := <-done:
					if err != nil {
						cancel()
						return nil, fmt.Errorf("the SPICE client did not connect: %w", err)
					}
				case <-time.After(time.Duration(float64(timeout) * float64(time.Second))):
					cancel()
					return nil, fmt.Errorf("the SPICE client did not connect within %v seconds", float64(timeout))
				}
				st := s.screenState()
				st.mu.Lock()
				st.seq++
				id := fmt.Sprintf("v%d", st.seq)
				st.views[id] = view
				st.mu.Unlock()
				return dictOf("view", id, "screen", r.sess.ID), nil
			}},
		{Name: "screen_wait_picture", Usage: "screen_wait_picture(view, timeout=60, nonblank=True)",
			Doc: "Waits for the first picture: the display channel has made a surface and, with nonblank=True, it holds more than one colour (a booting machine's screen starts black). Returns {width, height, nonblank, hash}; `hash` changes whenever the picture does. Fails with the SPICE client's error if the session ends first.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var vv starlark.Value
				timeout := number(60)
				nonblank := true
				if err := starlark.UnpackArgs("screen_wait_picture", args, kwargs, "view", &vv, "timeout?", &timeout, "nonblank?", &nonblank); err != nil {
					return nil, err
				}
				v, err := s.viewArg(vv)
				if err != nil {
					return nil, err
				}
				deadline := time.Now().Add(time.Duration(float64(timeout) * float64(time.Second)))
				for {
					w, _, nb, _ := pictureOf(v.c)
					if w > 0 && (nb || !nonblank) {
						return pictureDict(v.c), nil
					}
					select {
					case <-v.c.Done():
						return nil, fmt.Errorf("the screen ended before a picture came: %v", v.c.Err())
					case <-s.ctx.Done():
						return nil, s.ctx.Err()
					case <-time.After(50 * time.Millisecond):
					}
					if time.Now().After(deadline) {
						w, h, nb, _ := pictureOf(v.c)
						return nil, fmt.Errorf("no picture within %v seconds (surface %dx%d, nonblank=%v)", float64(timeout), w, h, nb)
					}
				}
			}},
		{Name: "screen_picture", Usage: "screen_picture(view)",
			Doc: "The view's picture now: {width, height, nonblank, hash, rgb_hash}. Compare `hash` before and after typing to see that the machine reacted; `rgb_hash` is the same for a picture and for an MCP screenshot (the `rgb_hash` of its picture entry) of the same pixels at full size, which is how a watcher's picture is compared with the client's.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var vv starlark.Value
				if err := starlark.UnpackArgs("screen_picture", args, kwargs, "view", &vv); err != nil {
					return nil, err
				}
				v, err := s.viewArg(vv)
				if err != nil {
					return nil, err
				}
				return pictureDict(v.c), nil
			}},
		{Name: "screen_wait_change", Usage: "screen_wait_change(view, since, timeout=30)",
			Doc: "Waits until the view's picture differs from the one with hash `since` (from screen_wait_picture or screen_picture) and returns the new one. Fails on timeout.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var vv starlark.Value
				var since string
				timeout := number(30)
				if err := starlark.UnpackArgs("screen_wait_change", args, kwargs, "view", &vv, "since", &since, "timeout?", &timeout); err != nil {
					return nil, err
				}
				v, err := s.viewArg(vv)
				if err != nil {
					return nil, err
				}
				deadline := time.Now().Add(time.Duration(float64(timeout) * float64(time.Second)))
				for {
					if _, _, _, h := pictureOf(v.c); fmt.Sprintf("%016x", h) != since {
						return pictureDict(v.c), nil
					}
					if time.Now().After(deadline) {
						return nil, fmt.Errorf("the picture did not change within %v seconds", float64(timeout))
					}
					select {
					case <-v.c.Done():
						return nil, fmt.Errorf("the screen ended: %v", v.c.Err())
					case <-s.ctx.Done():
						return nil, s.ctx.Err()
					case <-time.After(50 * time.Millisecond):
					}
				}
			}},
		{Name: "screen_type", Usage: `screen_type(view, text, delay_ms=15, layout="us")`,
			Doc: "Types text on a keyboard layout (an xkb name such as \"us\", \"de\" or \"fr(bepo)\"; the default is the US keyboard) through the SPICE inputs channel: key down and up for each character, with the modifiers the layout asks for (Shift, AltGr); \"\\n\" is Enter. Give the layout the desktop has. A character that has no key on the layout (a dead key, a letter of the second group) fails.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var vv starlark.Value
				var text string
				delay := 15
				layout := "us"
				if err := starlark.UnpackArgs("screen_type", args, kwargs, "view", &vv, "text", &text, "delay_ms?", &delay, "layout?", &layout); err != nil {
					return nil, err
				}
				v, err := s.viewArg(vv)
				if err != nil {
					return nil, err
				}
				s.waitInputsUp(v.c.InputReady)
				for _, r := range text {
					code, mods, ok := mcpscreen.KeysFor(r, layout)
					if !ok {
						return nil, fmt.Errorf("no key types %q on the layout %s", string(r), layout)
					}
					for _, m := range mods {
						if err := v.c.Key(m, true); err != nil {
							return nil, err
						}
					}
					if err := v.c.Key(code, true); err != nil {
						return nil, err
					}
					if err := v.c.Key(code, false); err != nil {
						return nil, err
					}
					for i := len(mods) - 1; i >= 0; i-- {
						if err := v.c.Key(mods[i], false); err != nil {
							return nil, err
						}
					}
					time.Sleep(time.Duration(delay) * time.Millisecond)
				}
				return starlark.None, nil
			}},
		{Name: "screen_pointer", Usage: `screen_pointer(view, x, y, button="", down=True)`,
			Doc: "Moves the pointer to x, y of the screen (the picture's own pixels) and, when button (\"left\", \"middle\" or \"right\") is given, presses it (down=True) or releases it (down=False) there. The button stays down until it is released or the view closes: a drag is a press, moves and a release. A desktop and a VM console in tablet mode take absolute positions; a console in server mode fails.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var vv starlark.Value
				var x, y int
				button := ""
				down := true
				if err := starlark.UnpackArgs("screen_pointer", args, kwargs, "view", &vv, "x", &x, "y", &y, "button?", &button, "down?", &down); err != nil {
					return nil, err
				}
				v, err := s.viewArg(vv)
				if err != nil {
					return nil, err
				}
				s.waitInputsUp(v.c.InputReady)
				if err := v.c.MouseAbs(x, y); err != nil {
					return nil, err
				}
				var b uint8
				switch button {
				case "":
					return starlark.None, nil
				case "left":
					b = spice.ButtonLeft
				case "middle":
					b = spice.ButtonMiddle
				case "right":
					b = spice.ButtonRight
				default:
					return nil, fmt.Errorf("button must be left, middle or right")
				}
				return starlark.None, v.c.MouseButton(b, down)
			}},
		{Name: "screen_key", Usage: "screen_key(view, code, modifiers=[])",
			Doc: "Presses and releases one key, named by its KeyboardEvent.code (\"Enter\", \"F2\", \"ArrowDown\"), with the modifier keys (\"ControlLeft\", \"AltLeft\", ...) held around it.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var vv starlark.Value
				var code string
				var mods *starlark.List
				if err := starlark.UnpackArgs("screen_key", args, kwargs, "view", &vv, "code", &code, "modifiers?", &mods); err != nil {
					return nil, err
				}
				v, err := s.viewArg(vv)
				if err != nil {
					return nil, err
				}
				s.waitInputsUp(v.c.InputReady)
				var held []string
				if mods != nil {
					for i := 0; i < mods.Len(); i++ {
						m, _ := starlark.AsString(mods.Index(i))
						if err := v.c.Key(m, true); err != nil {
							return nil, err
						}
						held = append(held, m)
					}
				}
				err = v.c.Key(code, true)
				if err == nil {
					err = v.c.Key(code, false)
				}
				for i := len(held) - 1; i >= 0; i-- {
					_ = v.c.Key(held[i], false)
				}
				return starlark.None, err
			}},
		{Name: "screen_view_close", Usage: "screen_view_close(view)",
			Doc: "Disconnects a view: its channels close, the session stays open (it ends 10 seconds after its last channel).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var vv starlark.Value
				if err := starlark.UnpackArgs("screen_view_close", args, kwargs, "view", &vv); err != nil {
					return nil, err
				}
				v, err := s.viewArg(vv)
				if err != nil {
					return nil, err
				}
				v.close()
				return starlark.None, nil
			}},
		{Name: "screen_view_state", Usage: "screen_view_state(view)",
			Doc: "Whether the view is still connected: {ended, error}. `error` is the SPICE client's reason once it has ended, which includes the close reason the daemon gave (\"session closed\", \"the machine stopped\", ...).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var vv starlark.Value
				if err := starlark.UnpackArgs("screen_view_state", args, kwargs, "view", &vv); err != nil {
					return nil, err
				}
				v, err := s.viewArg(vv)
				if err != nil {
					return nil, err
				}
				select {
				case <-v.c.Done():
					return dictOf("ended", true, "error", v.endReason()), nil
				default:
					return dictOf("ended", false, "error", ""), nil
				}
			}},
		{Name: "screen_wait_end", Usage: "screen_wait_end(view, timeout=30)",
			Doc: "Waits for the view to end (the session was closed, the machine stopped, the login ended) and returns {error}: the SPICE client's reason, which carries the daemon's close reason. Fails on timeout.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var vv starlark.Value
				timeout := number(30)
				if err := starlark.UnpackArgs("screen_wait_end", args, kwargs, "view", &vv, "timeout?", &timeout); err != nil {
					return nil, err
				}
				v, err := s.viewArg(vv)
				if err != nil {
					return nil, err
				}
				select {
				case <-v.c.Done():
					return dictOf("error", v.endReason()), nil
				case <-time.After(time.Duration(float64(timeout) * float64(time.Second))):
					return nil, fmt.Errorf("the view did not end within %v seconds", float64(timeout))
				case <-s.ctx.Done():
					return nil, s.ctx.Err()
				}
			}},
		{Name: "screen_probe", Usage: "screen_probe(screen, channel_type=1, count=1, hold=False, timeout=5)", API: true,
			Doc: "Opens `count` raw channel WebSockets of the session and sends each a link message for `channel_type` (1 main, 2 display, 3 inputs, 4 cursor; 5 and above are refused by the daemon), without a SPICE client. Returns one {status, linked, close_code, close_reason} per channel: `status` is the HTTP status of the upgrade (101 when it opened), `linked` whether a link reply came back, and the close fields say how the daemon ended a refused one. With hold=True the channels that opened stay open until screen_release or the scenario's end, which is how to reach the limit of 8.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				ctype, count := 1, 1
				var hold bool
				timeout := number(5)
				if err := starlark.UnpackArgs("screen_probe", args, kwargs, "screen", &sv, "channel_type?", &ctype, "count?", &count, "hold?", &hold, "timeout?", &timeout); err != nil {
					return nil, err
				}
				r, err := s.screenArg(sv)
				if err != nil {
					return nil, err
				}
				var out []starlark.Value
				for i := 0; i < count; i++ {
					out = append(out, probeChannel(s, r, uint8(ctype), hold, time.Duration(float64(timeout)*float64(time.Second))))
				}
				return starlark.NewList(out), nil
			}},
		{Name: "screen_release", Usage: "screen_release(screen)",
			Doc: "Closes the channels that screen_probe(hold=True) kept open.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				if err := starlark.UnpackArgs("screen_release", args, kwargs, "screen", &sv); err != nil {
					return nil, err
				}
				r, err := s.screenArg(sv)
				if err != nil {
					return nil, err
				}
				r.release()
				return starlark.None, nil
			}},
		{Name: "desktop_apps", Usage: `desktop_apps(env, machine, query="", running=False)`, API: true,
			Doc: "Lists the applications of the machine's menu and the programs that have windows (GET .../desktop/apps): [{id, name, comment, running, windows, ...}]. `query` keeps those whose names, descriptions, categories or keywords have every word; `running` those that have a window.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, query string
				var running bool
				if err := starlark.UnpackArgs("desktop_apps", args, kwargs, "env", &env, "machine", &machine, "query?", &query, "running?", &running); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				apps, err := ac.c.FindDesktopApps(s.ctx, env, machine, query, running, 0)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(apps.Apps)
			}},
		{Name: "keyboard_layouts", Usage: "keyboard_layouts()", API: true,
			Doc: "Lists the keyboard layouts a desktop can have (GET /keyboard-layouts): [{id, description, indicator, languages, countries, extra}], ids in xkb's form (\"de\", \"de(nodeadkeys)\").",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("keyboard_layouts", args, kwargs); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				l, err := ac.c.KeyboardLayouts(s.ctx)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(l)
			}},
		{Name: "desktop_keymap", Usage: "desktop_keymap(env, machine, keymap)", API: true,
			Doc: "Changes the keyboard layout of the machine's running desktop (POST .../desktop/:keymap) and returns the desktop as the screens list shows it: {kind, keymap, size, ...}. The screens that are open stay open.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, keymap string
				if err := starlark.UnpackArgs("desktop_keymap", args, kwargs, "env", &env, "machine", &machine, "keymap", &keymap); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				info, err := ac.c.SetDesktopKeymap(s.ctx, env, machine, keymap)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(info)
			}},
		{Name: "desktop_windows", Usage: "desktop_windows(env, machine)", API: true,
			Doc: "Lists the windows of the machine's desktop, the lowest first (GET .../desktop/windows): {revision, windows: [{id, title, app, last_use, ...}]}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				if err := starlark.UnpackArgs("desktop_windows", args, kwargs, "env", &env, "machine", &machine); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				ws, err := ac.c.DesktopWindows(s.ctx, env, machine, 0, 0)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(ws)
			}},
		{Name: "desktop_launch", Usage: `desktop_launch(env, machine, app="", command=[], wait_ms=0)`, API: true,
			Doc: "Starts an application (`app`, an id from desktop_apps) or a command (`command`, an argument list run without a shell) on the machine's desktop and waits for its window (POST .../desktop/:launch). Exactly one of the two. Returns {outcome, window, windows, via, running, exit_code, output}: outcome is window, existing, nothing or exited.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, app string
				var command *starlark.List
				var waitMS int
				if err := starlark.UnpackArgs("desktop_launch", args, kwargs, "env", &env, "machine", &machine, "app?", &app, "command?", &command, "wait_ms?", &waitMS); err != nil {
					return nil, err
				}
				var argv []string
				if command != nil {
					for i := 0; i < command.Len(); i++ {
						a, _ := starlark.AsString(command.Index(i))
						argv = append(argv, a)
					}
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				res, err := ac.c.OpenDesktopApp(s.ctx, env, machine, api.DesktopLaunch{App: app, Command: argv, WaitMS: waitMS})
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(res)
			}},
		{Name: "desktop_switch", Usage: "desktop_switch(env, machine, window)", API: true,
			Doc: "Raises a window with its dialogs and gives it the keyboard (POST .../desktop/:switch). Returns {window, focus, raised, children}: focus is what has the keyboard then, an open dialog instead of its parent.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				var window int
				if err := starlark.UnpackArgs("desktop_switch", args, kwargs, "env", &env, "machine", &machine, "window", &window); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				res, err := ac.c.SwitchDesktopWindow(s.ctx, env, machine, window)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(res)
			}},
		{Name: "desktop_close", Usage: "desktop_close(env, machine, window, wait_ms=0)", API: true,
			Doc: "Asks a window to close, as its close button does (POST .../desktop/:close). Returns {outcome, window, dialogs}: outcome is closed, dialog (the program asked a question: dialogs) or nothing.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				var window, waitMS int
				if err := starlark.UnpackArgs("desktop_close", args, kwargs, "env", &env, "machine", &machine, "window", &window, "wait_ms?", &waitMS); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				res, err := ac.c.CloseDesktopWindow(s.ctx, env, machine, window, waitMS)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(res)
			}},
		{Name: "desktop_install_deps", Usage: "desktop_install_deps(env, machine)", API: true,
			Doc: "Installs what the machine's desktop is missing (POST .../desktop/:install-deps), waits for the operation and returns it. Nothing else installs anything: opening a desktop never does.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				if err := starlark.UnpackArgs("desktop_install_deps", args, kwargs, "env", &env, "machine", &machine); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				op, err := ac.c.InstallDesktopDeps(s.ctx, env, machine)
				if err != nil {
					return nil, apiErr(err)
				}
				done, err := op.Wait(s.ctx)
				if err != nil {
					return nil, apiErr(err)
				}
				return goToStarlark(done)
			}},
		{Name: "desktop_stop", Usage: "desktop_stop(env, machine)", API: true,
			Doc: "Stops the machine's desktop and the programs on it; the sessions that show it end.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				if err := starlark.UnpackArgs("desktop_stop", args, kwargs, "env", &env, "machine", &machine); err != nil {
					return nil, err
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				return starlark.None, apiErr(ac.c.StopDesktop(s.ctx, env, machine))
			}},
	}
}

// probeChannel opens one raw channel, sends a link message and reports what
// came of it.
func probeChannel(s *Session, r *screenRec, ctype uint8, hold bool, wait time.Duration) starlark.Value {
	ch, err := r.ac.c.DialScreenChannel(s.ctx, r.env, r.machine, r.sess)
	if err != nil {
		status := statusOf(err)
		msg := err.Error()
		return dictOf("status", status, "linked", false, "close_code", -1, "close_reason", "", "error", msg)
	}
	if _, err := ch.Write(spice.LinkMess{ChannelType: ctype}.Encode()); err != nil {
		_ = ch.Close()
		return dictOf("status", 101, "linked", false, "close_code", -1, "close_reason", "", "error", err.Error())
	}
	timer := time.AfterFunc(wait, func() { _ = ch.Close() })
	defer timer.Stop()
	buf := make([]byte, 4)
	n, rerr := io.ReadFull(ch, buf)
	linked := rerr == nil && n == 4 && string(buf) == "REDQ"
	if linked && hold {
		timer.Stop()
		st := s.screenState()
		st.mu.Lock()
		r.held = append(r.held, ch)
		st.mu.Unlock()
		return dictOf("status", 101, "linked", true, "close_code", -1, "close_reason", "")
	}
	if linked {
		_ = ch.Close()
		return dictOf("status", 101, "linked", true, "close_code", -1, "close_reason", "")
	}
	code, reason := ch.CloseStatus()
	_ = ch.Close()
	return dictOf("status", 101, "linked", false, "close_code", code, "close_reason", reason)
}
