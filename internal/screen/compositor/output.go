package compositor

import (
	"crypto/rand"
	"encoding/hex"
	"slices"

	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

type outputImpl struct{ wl.WlOutputBase }

func (c *Compositor) bindOutput(r *wl.Resource) {
	st := cs(r.Client)
	st.outputs = append(st.outputs, r)
	r.Impl = &outputImpl{}
	r.OnDestroy = func() { st.outputs = removeRes(st.outputs, r) }
	c.sendOutputInfo(r)
}

func (c *Compositor) sendOutputInfo(r *wl.Resource) {
	wl.WlOutputGeometry(r, 0, 0, int32(c.w*254/960), int32(c.h*254/960), wl.WlOutput_Subpixel_Unknown, "wei", "virtual", wl.WlOutput_Transform_Normal)
	wl.WlOutputMode(r, wl.WlOutput_Mode_Current|wl.WlOutput_Mode_Preferred, int32(c.w), int32(c.h), 60000)
	wl.WlOutputScale(r, 1)
	wl.WlOutputName(r, "SPICE-1")
	wl.WlOutputDescription(r, "Virtual output")
	for _, xo := range cs(r.Client).xdgOutputs {
		if xi, ok := xo.Impl.(*xdgOutputImpl); ok && xi.out == r {
			xi.send(c)
		}
	}
	wl.WlOutputDone(r)
}

type xdgOutputMgrImpl struct {
	wl.ZxdgOutputManagerV1Base
	c *Compositor
}

type xdgOutputImpl struct {
	wl.ZxdgOutputV1Base
	out *wl.Resource
	res *wl.Resource
}

func (m *xdgOutputMgrImpl) GetXdgOutput(self *wl.Resource, id, output *wl.Resource) {
	st := cs(self.Client)
	xi := &xdgOutputImpl{out: output, res: id}
	id.Impl = xi
	st.xdgOutputs = append(st.xdgOutputs, id)
	id.OnDestroy = func() { st.xdgOutputs = removeRes(st.xdgOutputs, id) }
	xi.send(m.c)
	if id.Version >= 3 { // xdg_output.done is deprecated: wl_output.done ends the update
		wl.WlOutputDone(output)
	}
}

func (x *xdgOutputImpl) send(c *Compositor) {
	wl.ZxdgOutputV1LogicalPosition(x.res, 0, 0)
	wl.ZxdgOutputV1LogicalSize(x.res, int32(c.w), int32(c.h))
	if x.res.Version >= 2 {
		wl.ZxdgOutputV1Name(x.res, "SPICE-1")
		wl.ZxdgOutputV1Description(x.res, "Virtual output")
	}
	if x.res.Version >= 3 {
		return
	}
	wl.ZxdgOutputV1Done(x.res)
}

// ---- xdg-activation ----

type activationImpl struct {
	wl.XdgActivationV1Base
	c *Compositor
}

type tokenImpl struct {
	wl.XdgActivationTokenV1Base
	c *Compositor
}

// actToken is a token that was handed out: by us, for a program that we start
// (NewActivationToken), or by a client through the protocol.
type actToken struct {
	windows []uint32 // the windows that were activated with it, in order
}

const maxTokens = 256

func (c *Compositor) addToken(tok string) *actToken {
	if c.tokens == nil {
		c.tokens = map[string]*actToken{}
	}
	t := &actToken{}
	c.tokens[tok] = t
	c.tokenFIFO = append(c.tokenFIFO, tok)
	if len(c.tokenFIFO) > maxTokens {
		delete(c.tokens, c.tokenFIFO[0])
		c.tokenFIFO = c.tokenFIFO[1:]
	}
	return t
}

func newTokenString() string {
	var b [12]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// NewActivationToken makes a token for a program that is about to start: it
// is put in the program's environment (XDG_ACTIVATION_TOKEN), and the program
// uses it to ask for its window to be shown. TokenWindows then says which
// windows did.
func (c *Compositor) NewActivationToken() string {
	var tok string
	c.Do(func() { tok = newTokenString(); c.addToken(tok) })
	return tok
}

// TokenWindows lists the windows that were activated with the token, in order.
func (c *Compositor) TokenWindows(tok string) []uint32 {
	var out []uint32
	c.Do(func() {
		if t := c.tokens[tok]; t != nil {
			out = append(out, t.windows...)
		}
	})
	return out
}

func (a *activationImpl) GetActivationToken(self *wl.Resource, id *wl.Resource) {
	id.Impl = &tokenImpl{c: a.c}
}

func (t *tokenImpl) Commit(self *wl.Resource) {
	tok := newTokenString()
	t.c.addToken(tok)
	wl.XdgActivationTokenV1Done(self, tok)
}

func (a *activationImpl) Activate(self *wl.Resource, token string, surface *wl.Resource) {
	// The token is not checked: the guest may raise its own windows. Only
	// windows of the same client are raised, so one program can't steal focus.
	s := surface.Impl.(*surfaceImpl).s
	if w, ok := s.root().role.(*Window); ok {
		// a program may ask before its window is shown: the token still names it
		if t := a.c.tokens[token]; t != nil && !slices.Contains(t.windows, w.id) && len(t.windows) < 64 {
			t.windows = append(t.windows, w.id)
		}
		if w.mapped {
			a.c.raise(w)
			a.c.seat.focusWindow(w)
		}
	}
}

// ---- idle inhibit: accepted and ignored (nothing sleeps) ----

type idleInhibitImpl struct {
	wl.ZwpIdleInhibitManagerV1Base
	c *Compositor
}

func (i *idleInhibitImpl) CreateInhibitor(self *wl.Resource, id, surface *wl.Resource) {
	id.Impl = &inhibitorImpl{}
}

type inhibitorImpl struct{ wl.ZwpIdleInhibitorV1Base }

// ---- cursor shape ----

type cursorShapeMgrImpl struct {
	wl.WpCursorShapeManagerV1Base
	c *Compositor
}

type cursorShapeDev struct {
	wl.WpCursorShapeDeviceV1Base
	c *Compositor
}

func (m *cursorShapeMgrImpl) GetPointer(self *wl.Resource, id, pointer *wl.Resource) {
	id.Impl = &cursorShapeDev{c: m.c}
}

func (m *cursorShapeMgrImpl) GetTabletToolV2(self *wl.Resource, id, tool *wl.Resource) {
	id.Impl = &cursorShapeDev{c: m.c}
}

func (d *cursorShapeDev) SetShape(self *wl.Resource, serial, shape uint32) {
	s := d.c.seat
	f := s.pfocus
	if f == nil || f.cl != self.Client || serial != s.enterSerial {
		return
	}
	if shape < 1 || shape > 34 {
		self.PostError(wl.WpCursorShapeDeviceV1_Error_InvalidShape, "bad shape %d", shape)
		return
	}
	s.cursorShape, s.cursorSurf, s.cursorHide = shape, nil, false
	s.updateCursor()
}

// TokensWindows lists, for each of the tokens, the windows that were
// activated with it.
func (c *Compositor) TokensWindows(toks []string) map[string][]uint32 {
	out := map[string][]uint32{}
	c.Do(func() {
		for _, tok := range toks {
			if t := c.tokens[tok]; t != nil && len(t.windows) > 0 {
				out[tok] = append([]uint32(nil), t.windows...)
			}
		}
	})
	return out
}
