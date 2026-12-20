package guest

import (
	"fmt"
	"sort"
	"time"

	"github.com/moriyoshi/wei/internal/agent/vdagent"
)

// The screen size of a Windows machine, set for the console's SPICE agent
// (vdagent.go): the helper in the signed-in user's session asks the display
// driver for the size, or for the closest one the driver lists when it does not
// take that one. Whether the VirtIO GPU driver takes any size is for the
// machine to say, so this tries the size itself first (a test of the mode, then
// the change) and only then the list.

// displayMode is a size of the screen.
type displayMode struct{ W, H int }

// displayReq is the helper's "display" request.
type displayReq struct {
	W int `json:"w"`
	H int `json:"h"`
}

// displayResult is what the helper reports: the size the screen has now, and
// whether it is the one asked for.
type displayResult struct {
	W     int  `json:"w"`
	H     int  `json:"h"`
	Exact bool `json:"exact"`
}

// closestMode picks the mode to use for a size the driver doesn't list: the
// largest one that fits within it (by area, the one closest in shape first),
// and when none fits, the smallest one that is larger. ok is false for an
// empty list.
func closestMode(modes []displayMode, w, h int) (displayMode, bool) {
	var fit, over []displayMode
	for _, m := range modes {
		if m.W <= 0 || m.H <= 0 {
			continue
		}
		if m.W <= w && m.H <= h {
			fit = append(fit, m)
		} else {
			over = append(over, m)
		}
	}
	shape := func(m displayMode) float64 {
		d := float64(m.W)/float64(m.H) - float64(w)/float64(h)
		if d < 0 {
			d = -d
		}
		return d
	}
	switch {
	case len(fit) > 0:
		sort.Slice(fit, func(i, j int) bool {
			ai, aj := fit[i].W*fit[i].H, fit[j].W*fit[j].H
			if ai != aj {
				return ai > aj
			}
			return shape(fit[i]) < shape(fit[j])
		})
		return fit[0], true
	case len(over) > 0:
		sort.Slice(over, func(i, j int) bool {
			ai, aj := over[i].W*over[i].H, over[j].W*over[j].H
			if ai != aj {
				return ai < aj
			}
			return shape(over[i]) < shape(over[j])
		})
		return over[0], true
	}
	return displayMode{}, false
}

// How long a size that the driver does not take yet is tried again before the closest listed one is used.
var (
	displayWait = 1500 * time.Millisecond
	displayStep = 100 * time.Millisecond
)

func (m *deskModel) setDisplay(req displayReq) (*displayResult, error) {
	if req.W < vdagent.MinScreenDim || req.H < vdagent.MinScreenDim || req.W > vdagent.MaxScreenDim || req.H > vdagent.MaxScreenDim {
		return nil, badf("display: %dx%d is outside %d-%d", req.W, req.H, vdagent.MinScreenDim, vdagent.MaxScreenDim)
	}
	if m.sys.SecureDesktop() {
		return nil, errSecure
	}
	// The size itself, if the driver takes it.
	if cw, ch := m.sys.ScreenSize(); cw == req.W && ch == req.H {
		return &displayResult{W: cw, H: ch, Exact: true}, nil
	}
	// A virtio-gpu machine's driver takes the size the host asked for last as a size of its own, a moment after the
	// host (QEMU, on the console's request) has told it: the size is tried for a short time before the list is used.
	for end := time.Now().Add(displayWait); ; time.Sleep(displayStep) {
		if err := m.sys.SetMode(req.W, req.H, true); err == nil {
			if err := m.sys.SetMode(req.W, req.H, false); err != nil {
				return nil, err
			}
			return &displayResult{W: req.W, H: req.H, Exact: true}, nil
		}
		if !time.Now().Before(end) {
			break
		}
	}
	// Only the sizes of its list: the closest one.
	modes, err := m.sys.DisplayModes()
	if err != nil {
		return nil, err
	}
	best, ok := closestMode(modes, req.W, req.H)
	if !ok {
		return nil, fmt.Errorf("the display driver lists no sizes")
	}
	if cw, ch := m.sys.ScreenSize(); cw == best.W && ch == best.H {
		return &displayResult{W: cw, H: ch}, nil
	}
	if err := m.sys.SetMode(best.W, best.H, false); err != nil {
		return nil, err
	}
	return &displayResult{W: best.W, H: best.H}, nil
}
