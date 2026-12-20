package guest

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

func init() { displayWait = 0 } // the tests of sizes that are refused do not wait for them

// fakeDisplay is the display driver of a VM. takesAny says whether it takes any
// size (a driver with custom modes) or only the ones it lists.
type fakeDisplay struct {
	mu       sync.Mutex
	w, h     int
	listed   []displayMode
	takesAny bool
	tested   []displayMode
	set      []displayMode
	failSet  bool
	// learnsAfter: the driver takes the size learns (as one of its own) from the learnsAfter-th test on.
	learnsAfter int
	learns      displayMode
	tests       int
}

func (d *fakeDisplay) size() (int, int) { d.mu.Lock(); defer d.mu.Unlock(); return d.w, d.h }

func (f *fakeSys) DisplayModes() ([]displayMode, error) {
	f.disp.mu.Lock()
	defer f.disp.mu.Unlock()
	return append([]displayMode(nil), f.disp.listed...), nil
}

func (f *fakeSys) SetMode(w, h int, test bool) error {
	d := f.disp
	d.mu.Lock()
	defer d.mu.Unlock()
	ok := d.takesAny
	for _, m := range d.listed {
		ok = ok || m == (displayMode{w, h})
	}
	if test {
		d.tested = append(d.tested, displayMode{w, h})
		d.tests++
	}
	if d.learnsAfter > 0 && d.tests >= d.learnsAfter && (displayMode{w, h}) == d.learns {
		ok = true
	}
	if !ok {
		return errors.New("the driver does not take that mode")
	}
	if test {
		return nil
	}
	if d.failSet {
		return errors.New("the change failed")
	}
	d.set = append(d.set, displayMode{w, h})
	d.w, d.h = w, h
	return nil
}

func (f *fakeSys) Pointer(x, y int, steps []pointerStep) error {
	if f.secure {
		return errors.New("access denied") // SendInput on another desktop
	}
	if f.pointerErr != nil {
		return f.pointerErr
	}
	f.pointerAt = [2]int{x, y}
	f.pointerSteps = append(f.pointerSteps, steps...)
	return nil
}

func (f *fakeSys) ClipSeq() uint32 {
	if f.clip != nil {
		return uint32(f.clip.emptied + len(f.clip.sets))
	}
	return 0
}

var viogpuList = []displayMode{{640, 480}, {800, 600}, {1024, 768}, {1280, 720}, {1280, 1024}, {1366, 768}, {1600, 900}, {1920, 1080}}

func TestDisplayTakesTheSizeWhenTheDriverDoes(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 1024, h: 768, takesAny: true}}
	m := newDeskModel(f)
	r, err := m.setDisplay(displayReq{W: 1311, H: 777})
	if err != nil || !r.Exact || r.W != 1311 || r.H != 777 {
		t.Fatalf("%+v %v", r, err)
	}
	if len(f.disp.tested) != 1 || len(f.disp.set) != 1 {
		t.Fatalf("tested %v, set %v: the size is tested, then set", f.disp.tested, f.disp.set)
	}
}

func TestDisplayOfADriverWithAListTakesTheClosestThatFits(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 1024, h: 768, listed: viogpuList}}
	m := newDeskModel(f)
	for _, c := range []struct{ w, h, gw, gh int }{
		{1311, 777, 1280, 720},   // largest that fits
		{1920, 1080, 1920, 1080}, // in the list
		{2560, 1440, 1920, 1080},
		{700, 700, 640, 480},
		{300, 200, 640, 480}, // none fits: the smallest there is
	} {
		r, err := m.setDisplay(displayReq{W: c.w, H: c.h})
		if err != nil || r.W != c.gw || r.H != c.gh {
			t.Fatalf("%dx%d: %+v %v, want %dx%d", c.w, c.h, r, err, c.gw, c.gh)
		}
		if r.Exact != (c.w == c.gw && c.h == c.gh) {
			t.Errorf("%dx%d: exact %v", c.w, c.h, r.Exact)
		}
	}
}

// A virtio-gpu driver learns the size from the host after the console asked for it (JOURNAL: the entry on the VM
// console's screen size): the size is not taken at the first try and is a moment later.
func TestDisplayWaitsForTheDriverToLearnTheSizeFromTheHost(t *testing.T) {
	displayStep, displayWait = time.Millisecond, 2*time.Second
	t.Cleanup(func() { displayStep, displayWait = 100*time.Millisecond, 0 })
	f := &fakeSys{disp: &fakeDisplay{w: 1280, h: 800, listed: viogpuList, learnsAfter: 4, learns: displayMode{820, 506}}}
	r, err := newDeskModel(f).setDisplay(displayReq{W: 820, H: 506})
	if err != nil || !r.Exact || r.W != 820 || r.H != 506 {
		t.Fatalf("%+v %v", r, err)
	}
	if w, h := f.ScreenSize(); w != 820 || h != 506 {
		t.Fatalf("%dx%d", w, h)
	}
}

func TestDisplayAlreadyThatSizeChangesNothing(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 1280, h: 720, listed: viogpuList}}
	if r, err := newDeskModel(f).setDisplay(displayReq{W: 1280, H: 720}); err != nil || !r.Exact {
		t.Fatalf("%+v %v", r, err)
	}
	// the closest is the size it has: nothing is changed either
	if r, err := newDeskModel(f).setDisplay(displayReq{W: 1300, H: 730}); err != nil || r.Exact || r.W != 1280 {
		t.Fatalf("%+v %v", r, err)
	}
	if len(f.disp.set) != 0 {
		t.Fatalf("set %v", f.disp.set)
	}
}

func TestDisplayRefusesWhatCannotBeDone(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 1024, h: 768, listed: viogpuList}}
	m := newDeskModel(f)
	if _, err := m.setDisplay(displayReq{W: 10, H: 10}); err == nil {
		t.Error("a size below the limit")
	}
	if _, err := m.setDisplay(displayReq{W: 99999, H: 600}); err == nil {
		t.Error("a size above the limit")
	}
	f.secure = true
	if _, err := m.setDisplay(displayReq{W: 800, H: 600}); !errors.Is(err, errSecure) {
		t.Errorf("the lock screen: %v", err)
	}
	f.secure = false
	f.disp.failSet = true
	if _, err := m.setDisplay(displayReq{W: 800, H: 600}); err == nil {
		t.Error("a change that failed")
	}
	if len(f.disp.set) != 0 {
		t.Error("changed")
	}
	f2 := &fakeSys{disp: &fakeDisplay{w: 1024, h: 768}}
	if _, err := newDeskModel(f2).setDisplay(displayReq{W: 800, H: 600}); err == nil {
		t.Error("a driver with no sizes")
	}
}

func TestClosestMode(t *testing.T) {
	m, ok := closestMode([]displayMode{{1280, 720}, {1024, 1024}, {1000, 700}}, 1300, 1100)
	if !ok || m != (displayMode{1024, 1024}) { // the largest area that fits
		t.Fatalf("%v %v", m, ok)
	}
	if _, ok := closestMode(nil, 800, 600); ok {
		t.Fatal("a mode from nothing")
	}
}

func TestHelperServesDisplayAndClipSeq(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 1024, h: 768, listed: viogpuList}}
	m := newDeskModel(f)
	res, err := helperDo(m, helperReq{Op: "display", Display: &displayReq{W: 800, H: 600}})
	if err != nil || res.(*displayResult).W != 800 {
		t.Fatalf("%v %v", res, err)
	}
	if _, err := helperDo(m, helperReq{Op: "display"}); err == nil {
		t.Fatal("a request without a size")
	}
	if _, err := helperDo(m, helperReq{Op: "clipseq"}); err != nil {
		t.Fatal(err)
	}
}

func roundTrip(in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}
