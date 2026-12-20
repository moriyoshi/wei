package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"go.starlark.net/starlark"
)

// The viewer in the page: page_screen_* builtins.
//
// What a person sees of a machine's screen is a canvas in the web UI. These
// builtins act on it the way a person does (a mouse over the canvas, the
// browser's own picture of it) and speak in the guest's pixels, whatever size
// the canvas has on the page: a point is mapped from the guest's grid to the
// canvas, and a picture the browser made at the canvas's size is read back on
// the guest's grid. They do not use the native viewer (screen_view): the point
// of a scenario that drives the page is to test the page's viewer.

// pageShot is one picture of the canvas, as the browser painted it.
type pageShot struct {
	img    image.Image
	gw, gh int
	hash   string
}

// at is the colour of the guest pixel (x, y): the browser's pixel at the
// middle of it.
func (p *pageShot) at(x, y int) color.NRGBA {
	b := p.img.Bounds()
	ix := b.Min.X + int((float64(x)+0.5)*float64(b.Dx())/float64(p.gw))
	iy := b.Min.Y + int((float64(y)+0.5)*float64(b.Dy())/float64(p.gh))
	return color.NRGBAModel.Convert(p.img.At(clampInt(ix, b.Min.X, b.Max.X-1), clampInt(iy, b.Min.Y, b.Max.Y-1))).(color.NRGBA)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

type pageScreenRec struct {
	id   string
	page *pageRec
}

func (s *Session) screenOfPage(v starlark.Value) (*pageScreenRec, error) {
	d, ok := v.(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf("expected a screen from page_screen, got %s", v.Type())
	}
	p, err := s.pageArg(dictOf("id", dictString(d, "page")))
	if err != nil {
		return nil, fmt.Errorf("the page of this screen is closed")
	}
	return &pageScreenRec{id: dictString(d, "id"), page: p}, nil
}

func (s *Session) pageShot(r *pageScreenRec, wait time.Duration) (*pageShot, error) {
	raw, err := s.pageCall("screen_picture", r.page, nil, wait)
	if err != nil {
		return nil, err
	}
	var out struct {
		PNG    string `json:"png"`
		Hash   string `json:"hash"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	b, err := base64.StdEncoding.DecodeString(out.PNG)
	if err != nil {
		return nil, err
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("the browser's picture of the screen is not a PNG: %v", err)
	}
	return &pageShot{img: img, gw: out.Width, gh: out.Height, hash: out.Hash}, nil
}

func parseColor(v starlark.Value) (color.NRGBA, error) {
	switch x := v.(type) {
	case starlark.String:
		m := regexp.MustCompile(`^#?([0-9a-fA-F]{2})([0-9a-fA-F]{2})([0-9a-fA-F]{2})$`).FindStringSubmatch(string(x))
		if m == nil {
			return color.NRGBA{}, fmt.Errorf("a colour is [r, g, b] or \"#rrggbb\", not %s", x)
		}
		var c [3]uint8
		for i := range c {
			var n int
			_, _ = fmt.Sscanf(m[i+1], "%x", &n)
			c[i] = uint8(n)
		}
		return color.NRGBA{c[0], c[1], c[2], 255}, nil
	case *starlark.List, starlark.Tuple:
		g, err := fromStarlark(x)
		l, ok := g.([]any)
		if err != nil || !ok || len(l) != 3 {
			return color.NRGBA{}, errors.New("a colour is [r, g, b] or \"#rrggbb\"")
		}
		var c [3]uint8
		for i, e := range l {
			n, ok := e.(int64)
			if !ok || n < 0 || n > 255 {
				return color.NRGBA{}, errors.New("a colour is three numbers from 0 to 255")
			}
			c[i] = uint8(n)
		}
		return color.NRGBA{c[0], c[1], c[2], 255}, nil
	}
	return color.NRGBA{}, errors.New("a colour is [r, g, b] or \"#rrggbb\"")
}

func near(a, b color.NRGBA, tol int) bool {
	d := func(x, y uint8) int {
		if x > y {
			return int(x - y)
		}
		return int(y - x)
	}
	return d(a.R, b.R) <= tol && d(a.G, b.G) <= tol && d(a.B, b.B) <= tol
}

func pageScreenBuiltins() []builtinDef {
	// one is the shape of the builtins that take a screen and a point.
	unpack := func(name string, args starlark.Tuple, kwargs []starlark.Tuple, pairs ...any) error {
		return starlark.UnpackArgs(name, args, kwargs, pairs...)
	}
	return []builtinDef{
		{Name: "page_screen", Usage: "page_screen(page, timeout=30)", Needs: CapBrowser,
			Doc: "The viewer in the page: waits until the page shows a machine's screen (the canvas named \"Desktop screen\" or \"Console screen\", with a picture) and returns its handle {id, page, width, height, replaced, reattached}: the guest's size in pixels; `replaced` is how many times the page took a canvas that showed a picture out of itself (a person sees a flash and loses clicks: it should be 0), and `reattached` how many times the driver had to look the canvas up again because the page replaced it under an action. Everything the page_screen_* builtins take is in the guest's pixels, whatever size the canvas has on the page (scaled to fit, or the machine resized to it). The mouse and the picture are the browser's own: this tests the page's viewer, not the daemon's SPICE link. A screen that is only watched (an AI client's, shown read only: an image named \"Desktop screen, a view that takes no keys\") is found too, and can be seen (page_screen_picture, page_screen_hash, the colour and wait builtins) but not acted on: page_screen_click, page_screen_move, page_screen_drag, and page_click, page_press, page_fill and page_check on it fail with \"this picture is only watched\".",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var timeout number = 30
				if err := unpack("page_screen", args, kwargs, "page", &pv, "timeout?", &timeout); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				raw, err := s.pageCall("screen_info", p, nil, time.Duration(float64(timeout)*float64(time.Second)))
				if err != nil {
					return nil, err
				}
				var info struct{ Width, Height, Replaced, Reattached int }
				if err := json.Unmarshal(raw, &info); err != nil {
					return nil, err
				}
				return dictOf("id", p.id+"-screen", "page", p.id, "width", info.Width, "height", info.Height, "replaced", info.Replaced, "reattached", info.Reattached), nil
			}},
		{Name: "page_canvas_events", Usage: "page_canvas_events(page)", Needs: CapBrowser,
			Doc: "What the page did to the screen's canvas since it loaded: a list of {t (ms), op (\"added\" or \"removed\"), picture (it had one), name, node (what was added or removed: the canvas or a container of it), parent}. A canvas that shows a picture should never be removed.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				if err := unpack("page_canvas_events", args, kwargs, "page", &pv); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				raw, err := s.pageCall("canvas_events", p, nil, 10*time.Second)
				if err != nil {
					return nil, err
				}
				var out struct {
					Events json.RawMessage `json:"events"`
				}
				if err := json.Unmarshal(raw, &out); err != nil {
					return nil, err
				}
				return jsonToStarlark(out.Events)
			}},
		{Name: "page_screen_info", Usage: "page_screen_info(screen)", Needs: CapBrowser,
			Doc: "The screen now: {width, height} in guest pixels (they change when the machine is resized), {box} where the canvas is in the page (CSS pixels, so the scale is box.width / width), and {session}: the screen session the page has a channel open to (the newest; empty when none), and {cursor}: where the input method sits, {x, y, w, h} in guest pixels, while the guest has a text cursor and the viewer has given its input method the keyboard, otherwise None; and `replaced` and `reattached` as in page_screen.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				if err := unpack("page_screen_info", args, kwargs, "screen", &sv); err != nil {
					return nil, err
				}
				r, err := s.screenOfPage(sv)
				if err != nil {
					return nil, err
				}
				raw, err := s.pageCall("screen_info", r.page, nil, 10*time.Second)
				if err != nil {
					return nil, err
				}
				return jsonToStarlark(raw)
			}},
		mouseBuiltin("page_screen_click", `page_screen_click(screen, x, y, button="left", clicks=1)`, "Moves the mouse to the guest pixel (x, y) and clicks (clicks=2 is a double click).", "click"),
		mouseBuiltin("page_screen_move", `page_screen_move(screen, x, y)`, "Moves the mouse to the guest pixel (x, y).", "move"),
		{Name: "page_screen_drag", Usage: `page_screen_drag(screen, x, y, x2, y2, button="left", steps=10)`, Needs: CapBrowser,
			Doc: "Presses the button at the guest pixel (x, y), moves to (x2, y2) in `steps` moves, and lets go.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				var x, y, x2, y2, steps = 0, 0, 0, 0, 10
				button := "left"
				if err := unpack("page_screen_drag", args, kwargs, "screen", &sv, "x", &x, "y", &y, "x2", &x2, "y2", &y2, "button?", &button, "steps?", &steps); err != nil {
					return nil, err
				}
				r, err := s.screenOfPage(sv)
				if err != nil {
					return nil, err
				}
				_, err = s.pageCall("screen_mouse", r.page, map[string]any{"action": "drag", "x": x, "y": y, "x2": x2, "y2": y2, "button": button, "steps": steps}, 20*time.Second)
				return starlark.None, err
			}},
		{Name: "page_screen_hash", Usage: "page_screen_hash(screen)", Needs: CapBrowser,
			Doc: "A short text that is the same for the same picture: what page_screen_wait_change compares with.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				if err := unpack("page_screen_hash", args, kwargs, "screen", &sv); err != nil {
					return nil, err
				}
				r, err := s.screenOfPage(sv)
				if err != nil {
					return nil, err
				}
				sh, err := s.pageShot(r, 20*time.Second)
				if err != nil {
					return nil, err
				}
				return starlark.String(sh.hash), nil
			}},
		{Name: "page_screen_wait_change", Usage: "page_screen_wait_change(screen, since, timeout=30)", Needs: CapBrowser,
			Doc: "Waits until the picture differs from the one with hash `since` (from page_screen_hash or an earlier wait) and returns the new hash. Fails on timeout.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				var since string
				var timeout number = 30
				if err := unpack("page_screen_wait_change", args, kwargs, "screen", &sv, "since", &since, "timeout?", &timeout); err != nil {
					return nil, err
				}
				r, err := s.screenOfPage(sv)
				if err != nil {
					return nil, err
				}
				d := time.Duration(float64(timeout) * float64(time.Second))
				raw, err := s.pageCall("screen_wait", r.page, map[string]any{"mode": "change", "since": since}, d)
				if err != nil {
					return nil, err
				}
				var out struct{ Hash string }
				_ = json.Unmarshal(raw, &out)
				return starlark.String(out.Hash), nil
			}},
		{Name: "page_screen_wait_still", Usage: "page_screen_wait_still(screen, still_ms=500, timeout=30)", Needs: CapBrowser,
			Doc: "Waits until the picture has not changed for still_ms and returns its hash. A screen with something that always moves (a clock, a blinking cursor with nothing else) never holds still: that fails on timeout, saying so.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				still := 500
				var timeout number = 30
				if err := unpack("page_screen_wait_still", args, kwargs, "screen", &sv, "still_ms?", &still, "timeout?", &timeout); err != nil {
					return nil, err
				}
				if still < 50 || still > 60000 {
					return nil, errors.New("still_ms is from 50 to 60000")
				}
				r, err := s.screenOfPage(sv)
				if err != nil {
					return nil, err
				}
				d := time.Duration(float64(timeout) * float64(time.Second))
				raw, err := s.pageCall("screen_wait", r.page, map[string]any{"mode": "still", "still_ms": still}, d)
				if err != nil {
					return nil, err
				}
				var out struct{ Hash string }
				_ = json.Unmarshal(raw, &out)
				return starlark.String(out.Hash), nil
			}},
		{Name: "page_screen_pixel", Usage: "page_screen_pixel(screen, x, y)", Needs: CapBrowser,
			Doc: "The colour [r, g, b] the page shows at the guest pixel (x, y), read from the browser's picture of the canvas, so after whatever scaling the page does: use points inside blocks of a colour, not at their edges.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				var x, y int
				if err := unpack("page_screen_pixel", args, kwargs, "screen", &sv, "x", &x, "y", &y); err != nil {
					return nil, err
				}
				r, err := s.screenOfPage(sv)
				if err != nil {
					return nil, err
				}
				sh, err := s.pageShot(r, 20*time.Second)
				if err != nil {
					return nil, err
				}
				if x < 0 || y < 0 || x >= sh.gw || y >= sh.gh {
					return nil, fmt.Errorf("(%d, %d) is outside the screen, which is %dx%d", x, y, sh.gw, sh.gh)
				}
				c := sh.at(x, y)
				return starlark.NewList([]starlark.Value{starlark.MakeInt(int(c.R)), starlark.MakeInt(int(c.G)), starlark.MakeInt(int(c.B))}), nil
			}},
		{Name: "page_screen_find", Usage: "page_screen_find(screen, color, tolerance=8, min_pixels=16)", Needs: CapBrowser,
			Doc: "Looks for a colour ([r, g, b] or \"#rrggbb\", each channel within `tolerance`) in the picture and returns the box that holds every pixel of it, {x, y, w, h, pixels}, in guest pixels, or None when fewer than min_pixels have it. A program that draws blocks of known colours is how a scenario checks the page shows what the guest drew and where.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv, cv starlark.Value
				tol, minPix := 8, 16
				if err := unpack("page_screen_find", args, kwargs, "screen", &sv, "color", &cv, "tolerance?", &tol, "min_pixels?", &minPix); err != nil {
					return nil, err
				}
				want, err := parseColor(cv)
				if err != nil {
					return nil, err
				}
				r, err := s.screenOfPage(sv)
				if err != nil {
					return nil, err
				}
				sh, err := s.pageShot(r, 20*time.Second)
				if err != nil {
					return nil, err
				}
				b := sh.img.Bounds()
				x0, y0, x1, y1, n := b.Max.X, b.Max.Y, -1, -1, 0
				for y := b.Min.Y; y < b.Max.Y; y++ {
					for x := b.Min.X; x < b.Max.X; x++ {
						if near(color.NRGBAModel.Convert(sh.img.At(x, y)).(color.NRGBA), want, tol) {
							n++
							x0, y0, x1, y1 = min(x0, x), min(y0, y), max(x1, x), max(y1, y)
						}
					}
				}
				// To the guest's grid: the browser's pixels are scaled by (guest / picture).
				sx, sy := float64(sh.gw)/float64(b.Dx()), float64(sh.gh)/float64(b.Dy())
				pix := int(float64(n) * sx * sy)
				if n == 0 || pix < minPix {
					return starlark.None, nil
				}
				return dictOf("x", int(float64(x0-b.Min.X)*sx), "y", int(float64(y0-b.Min.Y)*sy),
					"w", int(float64(x1-x0+1)*sx+0.5), "h", int(float64(y1-y0+1)*sy+0.5), "pixels", pix), nil
			}},
		{Name: "page_screen_colors", Usage: "page_screen_colors(screen, x=0, y=0, w=0, h=0, top=6)", Needs: CapBrowser,
			Doc: "The colours that fill a region of the picture (the whole screen when w and h are 0), most common first: a list of {rgb: [r, g, b], percent}. For checking that the page shows something other than a blank or one colour.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				var x, y, w, h = 0, 0, 0, 0
				top := 6
				if err := unpack("page_screen_colors", args, kwargs, "screen", &sv, "x?", &x, "y?", &y, "w?", &w, "h?", &h, "top?", &top); err != nil {
					return nil, err
				}
				r, err := s.screenOfPage(sv)
				if err != nil {
					return nil, err
				}
				sh, err := s.pageShot(r, 20*time.Second)
				if err != nil {
					return nil, err
				}
				if w == 0 || h == 0 {
					x, y, w, h = 0, 0, sh.gw, sh.gh
				}
				if x < 0 || y < 0 || x+w > sh.gw || y+h > sh.gh || w < 0 || h < 0 {
					return nil, fmt.Errorf("the region is outside the screen, which is %dx%d", sh.gw, sh.gh)
				}
				// Sample the guest grid, at most about 200 000 points.
				step := 1
				for (w/step)*(h/step) > 200000 {
					step++
				}
				counts := map[[3]uint8]int{}
				total := 0
				for yy := y; yy < y+h; yy += step {
					for xx := x; xx < x+w; xx += step {
						c := sh.at(xx, yy)
						counts[[3]uint8{c.R, c.G, c.B}]++
						total++
					}
				}
				type kv struct {
					c [3]uint8
					n int
				}
				var all []kv
				for c, n := range counts {
					all = append(all, kv{c, n})
				}
				sort.Slice(all, func(i, j int) bool {
					if all[i].n != all[j].n {
						return all[i].n > all[j].n
					}
					return fmt.Sprint(all[i].c) < fmt.Sprint(all[j].c)
				})
				if len(all) > top {
					all = all[:top]
				}
				var out []starlark.Value
				for _, e := range all {
					out = append(out, dictOf("rgb", []any{int(e.c[0]), int(e.c[1]), int(e.c[2])}, "percent", float64(e.n)*100/float64(max(total, 1))))
				}
				return starlark.NewList(out), nil
			}},
		{Name: "page_screen_save", Usage: "page_screen_save(screen, name)", Needs: CapBrowser,
			Doc: "Saves the browser's picture of the screen (as the page shows it) with the report, evidence/<scenario>/<name>.png, and returns the path.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var sv starlark.Value
				var name string
				if err := unpack("page_screen_save", args, kwargs, "screen", &sv, "name", &name); err != nil {
					return nil, err
				}
				if !regexp.MustCompile(`^[A-Za-z0-9._-]{1,60}$`).MatchString(name) {
					return nil, errors.New("the name of a picture is letters, digits, . _ and -")
				}
				r, err := s.screenOfPage(sv)
				if err != nil {
					return nil, err
				}
				sh, err := s.pageShot(r, 20*time.Second)
				if err != nil {
					return nil, err
				}
				dir := s.outputFile(filepath.Join("evidence", s.sc.Name))
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return nil, err
				}
				f := filepath.Join(dir, name+".png")
				var buf bytes.Buffer
				if err := png.Encode(&buf, sh.img); err != nil {
					return nil, err
				}
				if err := os.WriteFile(f, buf.Bytes(), 0o644); err != nil {
					return nil, err
				}
				return starlark.String(f), nil
			}},
	}
}

func mouseBuiltin(name, usage, doc, action string) builtinDef {
	return builtinDef{Name: name, Usage: usage, Needs: CapBrowser, Doc: doc,
		Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var sv starlark.Value
			var x, y int
			button := "left"
			clicks := 1
			pairs := []any{"screen", &sv, "x", &x, "y", &y}
			if action == "click" {
				pairs = append(pairs, "button?", &button, "clicks?", &clicks)
			}
			if err := starlark.UnpackArgs(name, args, kwargs, pairs...); err != nil {
				return nil, err
			}
			if button != "left" && button != "middle" && button != "right" {
				return nil, errors.New("button is left, middle or right")
			}
			r, err := s.screenOfPage(sv)
			if err != nil {
				return nil, err
			}
			_, err = s.pageCall("screen_mouse", r.page, map[string]any{"action": action, "x": x, "y": y, "button": button, "clicks": clicks}, 20*time.Second)
			return starlark.None, err
		}}
}
