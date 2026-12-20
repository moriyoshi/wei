package screentest

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"sync"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

// Windows and pictures, as the guest agent answers them: the fakes use these
// to stand in for a desktop with applications on it. They read the
// compositor, as the agent's desktop does.

// ErrNoWindow is what Capture returns for a window that isn't there.
var ErrNoWindow = errors.New("no such window")

type windowHost struct {
	once sync.Once
	dir  string
	cli  *wltest.Client
	err  error
}

var hosts sync.Map // *Display -> *windowHost

// OpenWindow shows a window of w by h pixels filled with colour col
// (0xRRGGBB) and returns its id. It lasts until the display is closed. The
// application is a Wayland client of the compositor, as a real one is.
func (d *Display) OpenWindow(title, appID string, w, h int, col uint32) (uint32, error) {
	return d.OpenWindowWith(title, appID, w, h, col, WindowOptions{})
}

// WindowOptions says how an application behaves when it is asked for a size.
type WindowOptions struct {
	// Snap turns the size asked for into the one the application draws: a
	// terminal snaps to whole characters. Nil takes the size as asked.
	Snap func(w, h int) (int, int)
	// MinW, MinH, MaxW and MaxH are the limits the application announces
	// (0: none). All four the same pair is a fixed-size dialog.
	MinW, MinH, MaxW, MaxH int
	// OnClose says what the application does when it is asked to close the
	// window (its close button, or the compositor's close request).
	OnClose CloseBehaviour
}

// CloseBehaviour is what an application does with a request to close.
type CloseBehaviour int

const (
	// CloseDestroys closes the window at once, as a program with nothing to
	// save does.
	CloseDestroys CloseBehaviour = iota
	// CloseIgnores leaves the window as it is, as a program that is busy does.
	CloseIgnores
	// CloseAsks opens a modal dialog "Save changes?" over the window the first
	// time; the next request closes the window (the dialog goes first, if it
	// is asked to close, and answers nothing else).
	CloseAsks
)

// OpenWindowWith is OpenWindow for an application with a way of its own with
// sizes. The window answers every resize, as a real application does.
func (d *Display) OpenWindowWith(title, appID string, w, h int, col uint32, o WindowOptions) (uint32, error) {
	wh, err := d.windowHost()
	if err != nil {
		return 0, err
	}
	before := map[uint32]bool{}
	for _, wi := range d.comp.Windows() {
		before[wi.ID] = true
	}
	win, err := wh.cli.OpenWindow(title, appID, w, h, col)
	if err != nil {
		return 0, err
	}
	win.Follow(o.Snap)
	if o.OnClose != CloseIgnores {
		go d.answerCloseRequests(wh.cli, win, o.OnClose, appID)
	}
	if o.MinW != 0 || o.MinH != 0 || o.MaxW != 0 || o.MaxH != 0 {
		if err := win.SetMinMax(o.MinW, o.MinH, o.MaxW, o.MaxH); err != nil {
			return 0, err
		}
	}
	for _, wi := range d.comp.Windows() {
		if !before[wi.ID] {
			return wi.ID, nil
		}
	}
	return 0, errors.New("the window did not appear")
}

// answerCloseRequests is the application's side of "close this window".
func (d *Display) answerCloseRequests(cli *wltest.Client, win *wltest.Window, how CloseBehaviour, appID string) {
	seen, asked := 0, false
	for {
		select {
		case <-d.done:
			return
		case <-time.After(10 * time.Millisecond):
		}
		n := win.CloseRequests()
		if n == seen {
			continue
		}
		seen = n
		if how == CloseAsks && !asked {
			asked = true
			dlg, err := cli.OpenWindow("Save changes?", appID, 300, 120, 0xe0e0e0)
			if err != nil {
				return
			}
			dlg.SetParent(win)
			_ = dlg.SetModal(true)
			go func() { // a dialog that is asked to close goes away
				for {
					select {
					case <-d.done:
						return
					case <-time.After(10 * time.Millisecond):
					}
					if dlg.CloseRequests() > 0 {
						_ = dlg.Destroy()
						return
					}
				}
			}()
			continue
		}
		_ = win.Destroy()
		return
	}
}

// Windows lists the windows the way the agent does: shown ones only, the
// lowest first.
func (d *Display) Windows() *agentapi.DesktopWindows {
	w, h := d.comp.Size()
	out := &agentapi.DesktopWindows{Width: w, Height: h, Windows: []agentapi.DesktopWindow{}}
	for _, wi := range d.comp.Windows() {
		if !wi.Mapped {
			continue
		}
		out.Windows = append(out.Windows, info(wi))
	}
	return out
}

// info is a window as the agent reports it.
func info(wi compositor.WindowInfo) agentapi.DesktopWindow {
	return agentapi.DesktopWindow{ID: wi.ID, ParentID: wi.ParentID, Title: wi.Title, AppID: wi.AppID,
		X: wi.Rect.Min.X, Y: wi.Rect.Min.Y, Width: wi.Rect.Dx(), Height: wi.Rect.Dy(),
		Focused: wi.Active, Maximized: wi.Maximized, Fullscreen: wi.Fullscreen, Modal: wi.Modal,
		LastUse: wi.LastUse, Process: wi.Client, PID: wi.PID}
}

// Switch raises a window with its dialogs and gives it the keyboard, as the
// agent does. Errors: ErrNoWindow, ErrUserBusy.
func (d *Display) Switch(id uint32) (*agentapi.DesktopSwitched, error) {
	r, err := d.comp.Switch(id)
	if errors.Is(err, compositor.ErrNoWindow) {
		return nil, fmt.Errorf("%w: id %d", ErrNoWindow, id)
	}
	if err != nil {
		return nil, err
	}
	out := &agentapi.DesktopSwitched{Window: info(r.Window), Focus: info(r.Focus), Raised: r.Raised, Popups: r.Popups}
	for _, c := range r.Children {
		out.Children = append(out.Children, info(c))
	}
	return out, nil
}

// CloseWindow asks a window to close and says what came of it, as the agent
// does. Errors: ErrNoWindow.
func (d *Display) CloseWindow(id uint32, wait time.Duration) (*agentapi.DesktopClosed, error) {
	r, err := d.comp.Close(id, wait)
	if errors.Is(err, compositor.ErrNoWindow) {
		return nil, fmt.Errorf("%w: id %d", ErrNoWindow, id)
	}
	if err != nil {
		return nil, err
	}
	out := &agentapi.DesktopClosed{Outcome: agentapi.CloseNothing}
	switch {
	case r.Closed:
		out.Outcome = agentapi.CloseClosed
	case len(r.Dialogs) > 0:
		out.Outcome = agentapi.CloseDialog
	}
	if !r.Closed {
		w := info(r.Window)
		out.Window = &w
		for _, q := range r.Dialogs {
			out.Dialogs = append(out.Dialogs, info(q))
		}
	}
	return out, nil
}

// Arrange resizes, moves, maximizes or restores a window the way the agent
// does, and returns the window as it is when the application has drawn at the
// new size. Errors: ErrNoWindow, ErrFixedSize, ErrUserBusy.
func (d *Display) Arrange(req agentapi.WindowArrange) (*agentapi.DesktopWindow, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	res, err := d.comp.Arrange(compositor.ArrangeRequest{ID: req.ID, Width: req.Width, Height: req.Height, X: req.X, Y: req.Y,
		Maximize: req.Maximize, Restore: req.Restore, Wait: agentapi.ArrangeWait})
	if errors.Is(err, compositor.ErrNoWindow) {
		return nil, fmt.Errorf("%w: id %d", ErrNoWindow, req.ID)
	}
	if err != nil {
		return nil, err
	}
	wi := res.Window
	return &agentapi.DesktopWindow{ID: wi.ID, ParentID: wi.ParentID, Title: wi.Title, AppID: wi.AppID,
		X: wi.Rect.Min.X, Y: wi.Rect.Min.Y, Width: wi.Rect.Dx(), Height: wi.Rect.Dy(),
		Focused: wi.Active, Maximized: wi.Maximized, Fullscreen: wi.Fullscreen, Pending: res.Pending}, nil
}

// ErrFixedSize and ErrUserBusy are what Arrange returns for those refusals.
var (
	ErrFixedSize = compositor.ErrFixedSize
	ErrUserBusy  = compositor.ErrUserBusy
)

// Capture takes a picture the way the agent does.
func (d *Display) Capture(req agentapi.DesktopCaptureRequest) (*agentapi.DesktopCapture, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var region *image.Rectangle
	if g := req.Region; g != nil {
		r := image.Rect(g.X, g.Y, g.X+g.Width, g.Y+g.Height)
		region = &r
	}
	var pic *compositor.Picture
	var err error
	if req.Window != 0 {
		pic, err = d.comp.CaptureWindow(req.Window, region)
		if errors.Is(err, compositor.ErrNoWindow) {
			return nil, fmt.Errorf("%w: id %d", ErrNoWindow, req.Window)
		}
	} else {
		pic, err = d.comp.CaptureScreen(region)
	}
	if err != nil {
		return nil, err
	}
	w, h := pic.Rect.Dx(), pic.Rect.Dy()
	img := &image.RGBA{Pix: make([]byte, w*h*4), Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	for i, px := range pic.Pix {
		img.Pix[i*4], img.Pix[i*4+1], img.Pix[i*4+2], img.Pix[i*4+3] = byte(px>>16), byte(px>>8), byte(px), 255
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return &agentapi.DesktopCapture{X: pic.Rect.Min.X, Y: pic.Rect.Min.Y, Width: w, Height: h,
		ScreenWidth: pic.ScreenW, ScreenHeight: pic.ScreenH, Window: req.Window, PNG: buf.Bytes()}, nil
}

// closeWindows releases what OpenWindow made; Close calls it.
func (d *Display) closeWindows() {
	revs.Delete(d)
	if v, ok := hosts.LoadAndDelete(d); ok {
		wh := v.(*windowHost)
		if wh.cli != nil {
			wh.cli.Close()
		}
		if wh.dir != "" {
			os.RemoveAll(wh.dir)
		}
	}
}

// OpenAppWindow shows a window of w by h pixels and gives the application's side of it, so that a test or a measurement can
// draw what it likes (wltest.Window.PaintPixels).
func (d *Display) OpenAppWindow(title, appID string, w, h int) (*wltest.Window, error) {
	wh, err := d.windowHost()
	if err != nil {
		return nil, err
	}
	win, err := wh.cli.OpenWindow(title, appID, w, h, 0)
	if err != nil {
		return nil, err
	}
	win.Follow(nil)
	return win, nil
}

// Resize changes the size of the screen, as a guest agent does when the viewer asks.
func (d *Display) Resize(w, h int) { d.comp.Resize(w, h) }

// ScreenHash is the FNV-1a (32 bit) of the desktop's pixels as red, green, blue bytes, row after row: what a test compares
// with the same hash of the picture a viewer holds, to see that the viewer's picture is exact.
func (d *Display) ScreenHash() (uint32, error) {
	pic, err := d.comp.CaptureScreen(nil)
	if err != nil {
		return 0, err
	}
	h := uint32(2166136261)
	for _, p := range pic.Pix {
		for _, b := range [3]byte{byte(p >> 16), byte(p >> 8), byte(p)} {
			h = (h ^ uint32(b)) * 16777619
		}
	}
	return h, nil
}
