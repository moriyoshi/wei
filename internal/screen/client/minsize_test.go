package client

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

// The smallest display size is written three times: here (what Resize accepts), in the guest's SPICE server (what it takes from a
// resize request) and in the page (what it asks for at least). A page that asks for less than the server takes would be refused, one
// that asks for more would leave a small window unfollowed. This keeps them equal.
func TestTheMinimumSizeIsTheSameInTheViewerTheServerAndThePage(t *testing.T) {
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Skipf("%s is not here: %v", path, err)
		}
		return string(b)
	}
	num := func(re, text, what string) int {
		m := regexp.MustCompile(re).FindStringSubmatch(text)
		if m == nil {
			t.Fatalf("%s: no match for %s", what, re)
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
	server := read("../spiceserver/main_chan.go")
	sw := num(`mons\[0\]\.Width >= (\d+)`, server, "the SPICE server's width")
	sh := num(`mons\[0\]\.Height >= (\d+)`, server, "the SPICE server's height")
	page := read("../../../web/src/screen/geometry.ts")
	pw := num(`MIN_GUEST_W = (\d+)`, page, "the page's width")
	ph := num(`MIN_GUEST_H = (\d+)`, page, "the page's height")
	if MinResizeW != sw || MinResizeH != sh {
		t.Errorf("the viewer's minimum is %dx%d, the SPICE server's %dx%d", MinResizeW, MinResizeH, sw, sh)
	}
	if MinResizeW != pw || MinResizeH != ph {
		t.Errorf("the viewer's minimum is %dx%d, the page's %dx%d", MinResizeW, MinResizeH, pw, ph)
	}
}
