package mcpscreen

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// CaptureSpec says what to take a picture of: the whole screen, a region of
// it (in the pixels of the screen, or of the screenshot Shot when that is
// given), or one window (a desktop only).
type CaptureSpec struct {
	Window uint32
	Region *image.Rectangle
	// Shot, when set, is the screenshot that Region's coordinates belong to.
	Shot string
}

// Capture is a picture at full size and where it is on the screen.
type Capture struct {
	Image *image.RGBA
	Shot  Shot // everything but the id and the size handed out
}

// Capture takes the picture. The whole screen and regions come from the
// viewer's own picture of the screen: what a person sees in the web UI. A
// window comes from the desktop's compositor, which draws it alone even when
// other windows cover it.
func (s *Session) Capture(ctx context.Context, spec CaptureSpec) (*Capture, error) {
	if spec.Window != 0 && spec.Region != nil {
		return nil, errors.New("give a window or a region, not both")
	}
	if spec.Window != 0 {
		return s.captureWindow(ctx, spec.Window)
	}
	var r image.Rectangle
	if spec.Region != nil {
		r = *spec.Region
		if spec.Shot != "" {
			p, ok := s.Shot(spec.Shot)
			if !ok {
				return nil, fmt.Errorf("screenshot %q is not one of this screen's recent pictures: take a new one", spec.Shot)
			}
			r = p.RegionToScreen(r)
		}
		if r.Empty() {
			return nil, errors.New("the region is empty")
		}
	}
	img, frame, sw, sh, err := s.Grab(r)
	if err != nil {
		return nil, err
	}
	if r.Empty() {
		r = image.Rect(0, 0, sw, sh)
	}
	return &Capture{Image: img, Shot: Shot{X: r.Min.X, Y: r.Min.Y, SrcW: r.Dx(), SrcH: r.Dy(), ScreenW: sw, ScreenH: sh, Frame: frame}}, nil
}

func (s *Session) captureWindow(ctx context.Context, id uint32) (*Capture, error) {
	if !s.HasWindows() {
		return nil, ErrNoWindows
	}
	frame := s.Frame()
	c, err := s.m.o.Engine.CaptureDesktop(ctx, s.env, s.machine, agentapi.DesktopCaptureRequest{Window: id})
	if err != nil {
		return nil, err
	}
	img, err := decodePNG(c)
	if err != nil {
		return nil, err
	}
	return &Capture{Image: img, Shot: Shot{X: c.X, Y: c.Y, SrcW: c.Width, SrcH: c.Height, ScreenW: c.ScreenWidth, ScreenH: c.ScreenHeight, Window: id, Frame: frame}}, nil
}

// decodePNG reads what the agent sent. The host checked it; this checks that it
// is what the answer says.
func decodePNG(c *agentapi.DesktopCapture) (*image.RGBA, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(c.PNG))
	if err != nil {
		return nil, fmt.Errorf("the picture of the window is not a PNG: %w", err)
	}
	if cfg.Width != c.Width || cfg.Height != c.Height || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > agentapi.DesktopMaxPixels {
		return nil, errors.New("the picture of the window is not the size the desktop said")
	}
	img, err := png.Decode(bytes.NewReader(c.PNG))
	if err != nil {
		return nil, fmt.Errorf("the picture of the window is damaged: %w", err)
	}
	return ToRGBA(img), nil
}

// Publish scales a capture to at most maxSize on its longer side, encodes it,
// and remembers how it was made under a new screenshot id.
func (s *Session) Publish(c *Capture, maxSize int) ([]byte, Shot, error) {
	sh := c.Shot
	sh.W, sh.H = FitSize(sh.SrcW, sh.SrcH, maxSize)
	out := Downscale(c.Image, sh.W, sh.H)
	b, err := EncodePNG(out)
	if err != nil {
		return nil, Shot{}, err
	}
	return b, s.Remember(sh), nil
}

// Errors of Arrange besides the ones every call has.
var (
	// ErrWindowFixed: the window's application allows one size only.
	ErrWindowFixed = engine.ErrWindowFixed
	// ErrWindowBusy: a person is moving or resizing the window.
	ErrWindowBusy = engine.ErrWindowBusy
	// ErrWindowElevated: the window's program has more rights than the agent.
	ErrWindowElevated = engine.ErrWindowElevated
	// ErrArrangeUnsupported: the machine's agent cannot move or resize windows.
	ErrArrangeUnsupported = engine.ErrArrangeUnsupported
)

// Arrange resizes, moves, maximizes or restores a window of a desktop, waits
// until the application has drawn at the new size, and returns the window as
// it really is then. A console has no windows. The caller compares the answer
// with what it asked for: an application may refuse or adjust a size.
func (s *Session) Arrange(ctx context.Context, req agentapi.WindowArrange) (*agentapi.DesktopWindow, error) {
	if !s.HasWindows() {
		return nil, ErrNoWindows
	}
	if s.Ended() {
		return nil, ErrEnded
	}
	if err := req.Validate(); err != nil {
		return nil, &InputError{Index: -1, Field: "window_resize", Msg: err.Error()}
	}
	// One thing at a time on a screen: input and arranging don't interleave.
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.Touch()
	w, err := s.m.o.Engine.ArrangeDesktopWindow(ctx, s.env, s.machine, req)
	s.Touch()
	s.markAction()
	return w, err
}
