//go:build !windows

package desktop

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor"
)

func apiWindow(wi compositor.WindowInfo) api.DesktopWindow {
	return api.DesktopWindow{
		ID: wi.ID, ParentID: wi.ParentID,
		Title: cleanText(wi.Title, api.MaxDesktopTextLen), AppID: cleanText(wi.AppID, api.MaxDesktopTextLen),
		X: coord(wi.Rect.Min.X), Y: coord(wi.Rect.Min.Y), Width: coord(wi.Rect.Dx()), Height: coord(wi.Rect.Dy()),
		Focused: wi.Active, Maximized: wi.Maximized, Fullscreen: wi.Fullscreen, Modal: wi.Modal, LastUse: wi.LastUse,
	}
}

// arrange resizes, moves, maximizes or restores a window.
func (d *state) arrange(r CtlRequest) CtlReply {
	a := r.Arrange
	if a == nil {
		return CtlReply{Error: "arrange: no request"}
	}
	if err := a.Validate(); err != nil {
		return CtlReply{Error: err.Error()}
	}
	res, err := d.comp.Arrange(compositor.ArrangeRequest{
		ID: a.ID, Width: a.Width, Height: a.Height, X: a.X, Y: a.Y,
		Maximize: a.Maximize, Restore: a.Restore, Wait: api.ArrangeWait,
	})
	switch {
	case errors.Is(err, compositor.ErrNoWindow):
		return CtlReply{Error: fmt.Sprintf("no window with id %d: it may have been closed", a.ID), Code: api.CodeNoWindow}
	case errors.Is(err, compositor.ErrFixedSize):
		return CtlReply{Error: fmt.Sprintf("window %d: %s", a.ID, err), Code: api.CodeFixedSize}
	case errors.Is(err, compositor.ErrUserBusy):
		return CtlReply{Error: fmt.Sprintf("window %d: %s; try again when they are done", a.ID, err), Code: api.CodeUserBusy}
	case err != nil:
		return CtlReply{Error: err.Error()}
	}
	w := describeWindow(res.Window, d.linker(d.entries()).Link(res.Window))
	w.Pending = res.Pending
	return CtlReply{OK: true, Window: &w}
}

// capture answers a capture request: a PNG of the desktop, a region of it, a
// window, or a region of a window.
func (d *state) capture(r CtlRequest) CtlReply {
	req := api.DesktopCaptureRequest{Window: r.Window, Region: r.Region}
	if err := req.Validate(); err != nil {
		return CtlReply{Error: err.Error()}
	}
	var region *image.Rectangle
	if g := r.Region; g != nil {
		v := image.Rect(g.X, g.Y, g.X+g.Width, g.Y+g.Height)
		region = &v
	}
	// one picture at a time: each holds the desktop's pixels twice and a PNG
	d.capMu.Lock()
	defer d.capMu.Unlock()
	var pic *compositor.Picture
	var err error
	if r.Window != 0 {
		pic, err = d.comp.CaptureWindow(r.Window, region)
	} else {
		pic, err = d.comp.CaptureScreen(region)
	}
	if err != nil {
		rep := CtlReply{Error: err.Error()}
		if err == compositor.ErrNoWindow {
			rep.Error = fmt.Sprintf("no window with id %d: it may have been closed", r.Window)
			rep.Code = api.CodeNoWindow
		}
		return rep
	}
	b, err := EncodePicture(pic)
	if err != nil {
		return CtlReply{Error: err.Error()}
	}
	return CtlReply{OK: true, Picture: &api.DesktopCapture{
		X: pic.Rect.Min.X, Y: pic.Rect.Min.Y, Width: pic.Rect.Dx(), Height: pic.Rect.Dy(),
		ScreenWidth: pic.ScreenW, ScreenHeight: pic.ScreenH, Window: r.Window, PNG: b,
	}}
}

// EncodePicture makes the PNG, or says that it would be too large.
func EncodePicture(p *compositor.Picture) ([]byte, error) {
	w, h := p.Rect.Dx(), p.Rect.Dy()
	img := &image.RGBA{Pix: make([]byte, w*h*4), Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	for i, px := range p.Pix {
		o := i * 4
		img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = byte(px>>16), byte(px>>8), byte(px), 255
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	if buf.Len() > api.MaxCapturePNG {
		return nil, fmt.Errorf("the picture is %d bytes as a PNG (at most %d): ask for a region or a smaller window", buf.Len(), api.MaxCapturePNG)
	}
	return buf.Bytes(), nil
}

func coord(v int) int { return max(-api.MaxDesktopCoord, min(api.MaxDesktopCoord, v)) }
