package mcpserver

import (
	"context"
	"fmt"
	"image"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/mcpauth"
	"github.com/moriyoshi/wei/internal/mcpscreen"
	"github.com/moriyoshi/wei/internal/scrollbars"
)

type scrollbarsArgs struct {
	Handle   string     `json:"handle" jsonschema:"the screen's handle (scr_...)"`
	Window   uint32     `json:"window,omitempty" jsonschema:"a window id from screen_windows (desktop only)"`
	Region   *regionArg `json:"region,omitempty" jsonschema:"x, y, width and height in screen pixels (or in those of region_of); for a VM console, where to look; default: the whole screen"`
	RegionOf string     `json:"region_of,omitempty" jsonschema:"a screenshot id whose pixels the region's numbers are in"`
	Reveal   bool       `json:"reveal,omitempty" jsonschema:"move the pointer into the area and turn the wheel one step down and back first, to make hidden scrollbars appear"`
}

// maxBars is how many candidates one reply lists.
const maxBars = 8

func (s *Server) screenScrollbars(ctx context.Context, c mcpauth.Caller, in scrollbarsArgs, a *call) (string, error) {
	var err error
	sess, err := s.screen(c, in.Handle, a)
	if err != nil {
		return "", err
	}
	if err := s.live(sess); err != nil {
		return "", err
	}
	if in.Window != 0 && in.Region != nil {
		return "", refuse("invalid", "give window or region, not both")
	}
	spec := mcpscreen.CaptureSpec{Window: in.Window, Shot: in.RegionOf}
	if in.Region != nil {
		if in.Region.Width < 1 || in.Region.Height < 1 || in.Region.X < 0 || in.Region.Y < 0 {
			return "", refuse("invalid", "region needs x and y of 0 or more, and width and height of 1 or more")
		}
		rc := in.Region.rect()
		spec.Region = &rc
	}
	sess.Touch()
	var r reply
	var capt *mcpscreen.Capture
	if in.Reveal {
		var err error
		if capt, err = s.reveal(ctx, sess, spec, &r); err != nil {
			return "", err
		}
	} else {
		sess.WaitStill(ctx, settle(nil, 250), 3*time.Second)
		if capt, err = sess.Capture(ctx, spec); err != nil {
			return "", s.explainScreen(err, "", "", sess.Kind())
		}
	}
	bars := scrollbars.Find(capt.Image, scrollbars.Options{})
	if len(bars) > maxBars {
		bars = bars[:maxBars]
	}
	sh := capt.Shot
	what := "the whole screen"
	switch {
	case sh.Window != 0:
		what = fmt.Sprintf("window %d", sh.Window)
	case sh.SrcW != sh.ScreenW || sh.SrcH != sh.ScreenH:
		what = "a region of the screen"
	}
	r.line("searched: %s, x=%d y=%d width=%d height=%d (screen pixels; the screen is %dx%d)", what, sh.X, sh.Y, sh.SrcW, sh.SrcH, sh.ScreenW, sh.ScreenH)
	r.line("method: analysis of the picture, at full size, frame %d. Not the program's own scrollbar data: a program can draw things that look like scrollbars, and scrollbars that are not drawn at the moment are not found.", sh.Frame)
	if len(bars) == 0 {
		r.line("scrollbars: none found")
		r.line("That does not mean there are none: many programs draw scrollbars only while the pointer is over the content or while it scrolls. Try reveal: true, or look at a screenshot, or just scroll with the wheel or Page Down and see whether the picture changes.")
		return r.String(), nil
	}
	r.line("scrollbars: %d candidate(s), the most certain first. Coordinates are screen pixels, usable in screen_input.", len(bars))
	for i, b := range bars {
		describeBar(&r, i+1, b, sh)
	}
	if in.Region == nil && in.Window == 0 {
		r.line("Looking at one window (window) or region (region) finds fewer wrong ones.")
	}
	return r.String(), nil
}

// areaOf is the rectangle that a capture would cover, for where to put the
// pointer.
func (s *Server) areaOf(ctx context.Context, sess *mcpscreen.Session, spec mcpscreen.CaptureSpec) (image.Rectangle, error) {
	switch {
	case spec.Window != 0:
		ws, err := sess.Windows(ctx)
		if err != nil {
			return image.Rectangle{}, s.explainScreen(err, "", "", sess.Kind())
		}
		for _, w := range ws.Windows {
			if w.ID == spec.Window {
				return image.Rect(w.X, w.Y, w.X+w.Width, w.Y+w.Height), nil
			}
		}
		return image.Rectangle{}, refuse("not_found", "There is no window %d on this desktop: it may have been closed. screen_windows lists the windows.", spec.Window)
	case spec.Region != nil:
		rc := *spec.Region
		if spec.Shot != "" {
			if p, ok := sess.Shot(spec.Shot); ok {
				rc = p.RegionToScreen(rc)
			}
		}
		return rc, nil
	}
	capt, err := sess.Capture(ctx, mcpscreen.CaptureSpec{})
	if err != nil {
		return image.Rectangle{}, s.explainScreen(err, "", "", sess.Kind())
	}
	return image.Rect(0, 0, capt.Shot.ScreenW, capt.Shot.ScreenH), nil
}

func band(c float64) string {
	switch {
	case c >= 0.75:
		return "likely"
	case c >= 0.5:
		return "probable"
	}
	return "possible"
}

func describeBar(r *reply, n int, b scrollbars.Bar, sh mcpscreen.Shot) {
	at := func(rc scrollbars.Rect) string {
		return fmt.Sprintf("x=%d y=%d width=%d height=%d", sh.X+rc.X, sh.Y+rc.Y, rc.W, rc.H)
	}
	r.line("%d. %s, confidence %.2f (%s), found by %s", n, b.Direction, b.Confidence, band(b.Confidence), b.Method)
	if b.TrackKnown {
		r.line("   track: %s", at(b.Track))
	} else {
		r.line("   track: not seen (only the thumb is drawn)")
	}
	r.line("   thumb: %s", at(b.Thumb))
	if b.Position >= 0 && b.Visible >= 0 {
		start, end := "top", "bottom"
		if b.Direction == scrollbars.Horizontal {
			start, end = "left", "right"
		}
		r.line("   position: %.2f (0 is the %s, 1 the %s); visible: %.0f%% of the content", b.Position, start, end, b.Visible*100)
	} else {
		r.line("   position and visible share: unknown without a track")
	}
	if b.Arrows > 0 {
		r.line("   arrow buttons: %d", b.Arrows)
	}
	r.line("   because: %s", strings.Join(b.Notes, "; "))
}

// undoTime bounds the wheel's way back and the pictures taken for it: the
// call may have been cancelled, and the content must not stay scrolled.
const undoTime = 5 * time.Second

// scrolledShare is the share of changed pixels, outside the scrollbars, at
// which the content counts as having moved. A thumb that appears changes a
// few hundredths of a percent; a wheel step moves most of a page of text.
const scrolledShare = 0.005

// reveal turns the wheel one step down over the middle of the area, takes the
// picture while a hidden scrollbar shows, and turns the wheel back only if the
// content really moved: at the end of the content the step down does nothing,
// and a step up would scroll it away from where it was. The way back does not
// depend on the request's context, so a call that is cancelled in between
// still leaves the content where it was.
func (s *Server) reveal(ctx context.Context, sess *mcpscreen.Session, spec mcpscreen.CaptureSpec, r *reply) (*mcpscreen.Capture, error) {
	area, err := s.areaOf(ctx, sess, spec)
	if err != nil {
		return nil, err
	}
	before, err := sess.Capture(ctx, spec)
	if err != nil {
		return nil, s.explainScreen(err, "", "", sess.Kind())
	}
	cx, cy := (area.Min.X+area.Max.X)/2, (area.Min.Y+area.Max.Y)/2
	pause := 150
	_, stepErr := sess.Run(ctx, "", []mcpscreen.Action{{Action: "move", X: &cx, Y: &cy}, {Action: "wheel", X: &cx, Y: &cy, Amount: 1, PauseMS: &pause}})
	after, capErr := (*mcpscreen.Capture)(nil), error(nil)
	if stepErr == nil {
		after, capErr = sess.Capture(ctx, spec)
	}

	// Whatever happened to the call, decide about the way back with a context
	// of our own. When the step itself failed, nobody knows whether the wheel
	// had turned, so the picture says.
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTime)
	defer cancel()
	if after == nil || capErr != nil {
		after, _ = sess.Capture(uctx, spec)
	}
	scrolled := after != nil && contentMoved(before.Image, after.Image)
	if scrolled {
		_, _ = sess.Run(uctx, "", []mcpscreen.Action{{Action: "wheel", X: &cx, Y: &cy, Amount: -1}})
	}
	if stepErr != nil {
		return nil, s.explainScreen(stepErr, "", "", sess.Kind())
	}
	if capErr != nil {
		return nil, s.explainScreen(capErr, "", "", sess.Kind())
	}
	if scrolled {
		r.line("reveal: the pointer was moved to x=%d y=%d and the wheel turned one step down; the picture was taken, and the wheel was turned back up one step.", cx, cy)
	} else {
		r.line("reveal: the pointer was moved to x=%d y=%d and the wheel turned one step down; the content did not move (it may be at its end, or not scroll), so the wheel was not turned back.", cx, cy)
	}
	return after, nil
}

// contentMoved says whether two pictures of the same area differ by more than
// a scrollbar appearing would: the share of pixels that changed, apart from
// the scrollbars' own places in either picture, is above scrolledShare.
func contentMoved(a, b *image.RGBA) bool {
	if a == nil || b == nil || a.Bounds() != b.Bounds() {
		return true
	}
	var mask []image.Rectangle
	for _, img := range []*image.RGBA{a, b} {
		for _, bar := range scrollbars.Find(img, scrollbars.Options{MinConfidence: 0.3}) {
			rc := bar.Thumb
			if bar.TrackKnown {
				rc = bar.Track
			}
			mask = append(mask, image.Rect(rc.X-6, rc.Y-6, rc.X+rc.W+6, rc.Y+rc.H+6))
		}
	}
	masked := func(x, y int) bool {
		for _, m := range mask {
			if image.Pt(x, y).In(m) {
				return true
			}
		}
		return false
	}
	bd := a.Bounds()
	changed, total := 0, 0
	for y := bd.Min.Y; y < bd.Max.Y; y++ {
		for x := bd.Min.X; x < bd.Max.X; x++ {
			if masked(x, y) {
				continue
			}
			total++
			i, j := a.PixOffset(x, y), b.PixOffset(x, y)
			if a.Pix[i] != b.Pix[j] || a.Pix[i+1] != b.Pix[j+1] || a.Pix[i+2] != b.Pix[j+2] {
				changed++
			}
		}
	}
	return total > 0 && float64(changed)/float64(total) > scrolledShare
}
