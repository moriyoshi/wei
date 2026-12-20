package scrollbars

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

// The pictures in testdata/real were taken from real programs in a container
// through the guest agent, by capture_test.go (go test -tags capture): the
// GTK 3 and GTK 4 demos, Qt 6 examples, Firefox and Chromium, light and dark.
// "-wheel" pictures were taken after the pointer was moved over the content
// and the wheel turned once, which is what reveal does. The expectations were
// written by looking at each picture.

type expectBar struct {
	dir     Direction
	thumb   Rect
	minConf float64
}

var realPictures = []struct {
	file string
	// bars must each be found, with a thumb within 4 px of the given one.
	bars []expectBar
	// What the picture holds that looks like a scrollbar and is not: nothing
	// at or above notAbove may be found, apart from bars.
	notAbove float64
	why      string
}{
	// Classic scrollbars with a track: an inner pane (the demo's tree list).
	{"gtk3-light-classic.png", []expectBar{{Vertical, Rect{225, 51, 8, 377}, 0.75}}, 0.6, "GTK 3 with overlay scrolling off, inner pane"},
	{"gtk3-light-classic-wheel.png", []expectBar{{Vertical, Rect{225, 117, 8, 376}, 0.75}}, 0.6, "the thumb moved down after the wheel"},
	{"gtk3-dark-classic.png", []expectBar{{Vertical, Rect{225, 52, 8, 375}, 0.75}}, 0.6, "GTK 3 dark theme"},
	{"qt6-fetchmore.png", []expectBar{{Vertical, Rect{972, 58, 12, 352}, 0.6}}, 0.6, "Qt Fusion with arrow buttons, inner list in a window"},
	{"qt6-fetchmore-wheel.png", []expectBar{{Vertical, Rect{972, 120, 12, 352}, 0.6}}, 0.6, "Qt, thumb at the end"},
	{"qt6-sliders.png", []expectBar{{Vertical, Rect{547, 181, 12, 191}, 0.6}}, 0.6, "Qt: a scrollbar among a slider, a dial and spin boxes"},
	{"chromium-dark.png", []expectBar{{Vertical, Rect{988, 161, 9, 32}, 0.75}}, 0.6, "Chromium dark, track drawn while the page is dark"},
	{"chromium-dark-wheel.png", []expectBar{{Vertical, Rect{988, 181, 9, 32}, 0.75}}, 0.6, "Chromium dark after the wheel"},
	// Overlay scrollbars that show only a thumb: found, but never as sure.
	{"chromium.png", []expectBar{{Vertical, Rect{988, 161, 9, 32}, 0.5}}, 0.6, "Chromium light: thumb on a track the colour of the page"},
	{"chromium-wheel.png", []expectBar{{Vertical, Rect{988, 181, 9, 32}, 0.5}}, 0.6, "Chromium light after the wheel"},
	{"firefox-wheel.png", []expectBar{{Vertical, Rect{1200, 113, 3, 45}, 0.5}}, 0.6, "Firefox overlay thumb, 3 px wide"},
	{"gtk3-light-wheel.png", []expectBar{{Vertical, Rect{217, 250, 3, 377}, 0.4}}, 0.6, "GTK 3 overlay thumb shown by the wheel"},
	{"gtk4-light-wheel.png", []expectBar{{Vertical, Rect{246, 80, 3, 81}, 0.4}}, 0.6, "GTK 4 overlay thumb shown by the wheel"},
	{"gtk4-dark-wheel.png", []expectBar{{Vertical, Rect{246, 80, 3, 81}, 0.4}}, 0.6, "GTK 4 dark overlay thumb"},
	// Nothing to find, and what looks like a bar.
	{"gtk3-light.png", nil, 0.4, "GTK 3 overlay bars are hidden until the pointer moves: nothing is drawn"},
	{"gtk4-light.png", nil, 0.4, "GTK 4 overlay bars are hidden until the pointer moves: nothing is drawn"},
	{"gtk3-dark-wheel.png", nil, 0.4, "GTK 3 dark, bar hidden again (overlay bars fade)"},
	{"firefox.png", nil, 0.4, "Firefox before the wheel: no bar drawn"},
	{"qt6-spreadsheet.png", nil, 0.4, "a table that fits in its window, header cells and gridlines"},
	{"qt6-addressbook.png", nil, 0.4, "a form with text fields and buttons"},
	{"gtk3-widgets-wheel.png", nil, 0.6, "the widget factory: sliders, progress bars, level bars, a spin button, tab labels"},
	{"gtk4-widgets-wheel.png", nil, 0.6, "the same in GTK 4: thin sliders and progress bars"},
}

func TestRealPictures(t *testing.T) {
	for _, tc := range realPictures {
		t.Run(tc.file, func(t *testing.T) {
			fh, err := os.Open(filepath.Join("testdata", "real", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			defer fh.Close()
			img, err := png.Decode(fh)
			if err != nil {
				t.Fatal(err)
			}
			found := Find(img, Options{MinConfidence: 0.3})
			isExpected := func(b Bar) bool {
				for _, e := range tc.bars {
					if b.Direction == e.dir && sameRect(b.Thumb, e.thumb, 4) {
						return true
					}
				}
				return false
			}
			for _, e := range tc.bars {
				ok := false
				for _, b := range found {
					if b.Direction == e.dir && sameRect(b.Thumb, e.thumb, 4) {
						ok = true
						if b.Confidence < e.minConf {
							t.Errorf("the bar at %v has confidence %.2f, want at least %.2f (%s)", e.thumb, b.Confidence, e.minConf, tc.why)
						}
					}
				}
				if !ok {
					t.Errorf("no %s bar with thumb near %v found (%s); found %d candidates", e.dir, e.thumb, tc.why, len(found))
				}
			}
			for _, b := range found {
				if !isExpected(b) && b.Confidence >= tc.notAbove {
					t.Errorf("a %s candidate at track %v thumb %v has confidence %.2f, but nothing here should reach %.2f (%s)", b.Direction, b.Track, b.Thumb, b.Confidence, tc.notAbove, tc.why)
				}
			}
		})
	}
}

func sameRect(a, b Rect, tol int) bool {
	return abs(a.X-b.X) <= tol && abs(a.Y-b.Y) <= tol && abs(a.W-b.W) <= tol && abs(a.H-b.H) <= tol
}
