// Command perfdesk is a development tool, not part of the product: a headless desktop (our compositor and SPICE server) that
// runs a scripted workload, so that the screen viewer's cost can be measured in a browser against what the product serves.
//
//	perfdesk -spice 127.0.0.1:5999 -ctl 127.0.0.1:5998
//	curl 'http://127.0.0.1:5998/hash'                    the desktop's pixels as a 32 bit FNV-1a (see screentest.ScreenHash)
//	curl 'http://127.0.0.1:5998/work?name=terminal'      idle | terminal | animation | photo256 | photo720 | resize | stop
//
// The viewer reaches the SPICE address through the scripted server's `-spice tcp:...` forwarding (web/mock/screens.mjs does it
// for `POST /__mock/screen/agent {"spice": ...}`).
package main

import (
	"context"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"log"
	"math"
	"math/rand"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
	"github.com/moriyoshi/wei/internal/screen/screentest"
)

func main() {
	spiceAddr := flag.String("spice", "127.0.0.1:5999", "SPICE listen address (tcp)")
	ctlAddr := flag.String("ctl", "127.0.0.1:5998", "workload control address (http)")
	w := flag.Int("w", 1280, "screen width")
	h := flag.Int("h", 720, "screen height")
	flag.Parse()
	d := screentest.New(*w, *h)
	defer d.Close()
	ln, err := net.Listen("tcp", *spiceAddr)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go d.ServeConn(c)
		}
	}()
	r := &runner{d: d, w: *w, h: *h}
	mux := http.NewServeMux()
	mux.HandleFunc("/work", func(rw http.ResponseWriter, req *http.Request) {
		name := req.URL.Query().Get("name")
		if err := r.start(name); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		fmt.Fprintln(rw, "ok", name)
	})
	mux.HandleFunc("/hash", func(rw http.ResponseWriter, req *http.Request) {
		h, err := d.ScreenHash()
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		fmt.Fprintln(rw, h)
	})
	log.Printf("spice on %s, workloads on %s", *spiceAddr, *ctlAddr)
	log.Fatal(http.ListenAndServe(*ctlAddr, mux))
}

type runner struct {
	d    *screentest.Display
	w, h int

	mu     sync.Mutex
	cancel context.CancelFunc
	wins   []*wltest.Window
}

// start stops what runs and starts the named workload.
func (r *runner) start(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	switch name {
	case "idle", "stop":
		cancel()
	case "terminal":
		win, err := r.window("terminal", 800, 480)
		if err != nil {
			cancel()
			return err
		}
		r.cancel = cancel
		go terminal(ctx, win, 800, 480, 30)
	case "animation":
		win, err := r.window("animation", r.w-80, r.h-80)
		if err != nil {
			cancel()
			return err
		}
		r.cancel = cancel
		go animation(ctx, win, r.w-80, r.h-80, 30)
	case "photo256", "photo720":
		// a photographic window (smooth structure and a little grain) of the size a JPEG decode is measured at
		w, h := 256, 256
		if name == "photo720" {
			w, h = 1280, 720
			r.d.Resize(1400, 820)
		}
		win, err := r.window(name, w, h)
		if err != nil {
			cancel()
			return err
		}
		r.cancel = cancel
		go photo(ctx, win, w, h, 30)
	case "resize":
		r.cancel = cancel
		go func() {
			sizes := [][2]int{{r.w, r.h}, {r.w - 240, r.h - 120}, {r.w + 160, r.h + 80}}
			for i := 0; ; i++ {
				select {
				case <-ctx.Done():
					return
				case <-time.After(500 * time.Millisecond):
				}
				s := sizes[i%len(sizes)]
				r.d.Resize(s[0], s[1])
			}
		}()
	default:
		cancel()
		return fmt.Errorf("no workload %q", name)
	}
	return nil
}

func (r *runner) window(title string, w, h int) (*wltest.Window, error) {
	win, err := r.d.OpenAppWindow(title, "perfdesk", w, h)
	if err != nil {
		return nil, err
	}
	r.wins = append(r.wins, win)
	return win, nil
}

func tick(ctx context.Context, hz int, f func(n int) error) {
	t := time.NewTicker(time.Second / time.Duration(hz))
	defer t.Stop()
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := f(n); err != nil {
			log.Printf("workload ended: %v", err)
			return
		}
	}
}

// terminal scrolls a line of text up through the window every tick, as a program that prints a lot does.
func terminal(ctx context.Context, win *wltest.Window, w, h, hz int) {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{0x10, 0x10, 0x18, 0xff}), image.Point{}, draw.Src)
	face := basicfont.Face7x13
	lineH := 15
	rng := rand.New(rand.NewSource(1))
	words := []string{"GET", "POST", "/api/v1/screens", "200", "404", "ok", "error:", "connection", "reset", "by", "peer", "level=info", "msg=\"started\"", "session", "0x7fa3c0", "duration=12ms", "bytes=4096"}
	px := make([]byte, w*h*4)
	tick(ctx, hz, func(n int) error {
		copy(img.Pix, img.Pix[lineH*img.Stride:])
		bottom := image.Rect(0, h-lineH, w, h)
		draw.Draw(img, bottom, image.NewUniform(color.RGBA{0x10, 0x10, 0x18, 0xff}), image.Point{}, draw.Src)
		line := fmt.Sprintf("%05d", n)
		for len(line) < w/7-12 {
			line += " " + words[rng.Intn(len(words))]
		}
		dr := font.Drawer{Dst: img, Src: image.NewUniform(color.RGBA{0xd0, 0xd0, 0xd0, 0xff}), Face: face, Dot: fixed.P(4, h-4)}
		dr.DrawString(line)
		toXRGB(px, img.Pix)
		return win.PaintPixels(px)
	})
}

// animation repaints the whole window every tick with content that does not compress much, as a video or a game does.
func animation(ctx context.Context, win *wltest.Window, w, h, hz int) {
	px := make([]byte, w*h*4)
	tick(ctx, hz, func(n int) error {
		t := n * 3
		for y := 0; y < h; y++ {
			row := px[y*w*4:]
			for x := 0; x < w; x++ {
				v := uint32(x*7+y*13+t*5) * 2654435761
				row[x*4+0] = byte(x + t + int(v>>29)) // blue
				row[x*4+1] = byte(y*2 - t + int(v>>30))
				row[x*4+2] = byte((x+y)/2 + t*2)
				row[x*4+3] = 0xff
			}
		}
		return win.PaintPixels(px)
	})
}

// photo repaints the whole window every tick with a photograph-like picture: smooth structure that moves, and a little grain.
func photo(ctx context.Context, win *wltest.Window, w, h, hz int) {
	px := make([]byte, w*h*4)
	rng := rand.New(rand.NewSource(7))
	tick(ctx, hz, func(n int) error {
		t := float64(n)
		for y := 0; y < h; y++ {
			fy := float64(y)
			row := px[y*w*4:]
			for x := 0; x < w; x++ {
				fx := float64(x)
				g := float64(rng.Intn(5) - 2)
				row[x*4+0] = clamp8(128 + 50*math.Sin((fx-fy)/19+t/5) + 40*math.Cos(fy/11) + g)
				row[x*4+1] = clamp8(128 + 60*math.Sin(fy/31-t/11) + 40*math.Sin(fx/17+fy/29) + g)
				row[x*4+2] = clamp8(128 + 70*math.Sin(fx/23+t/7) + 40*math.Sin((fx+fy)/13) + g)
				row[x*4+3] = 0xff
			}
		}
		return win.PaintPixels(px)
	})
}

func clamp8(v float64) byte { return byte(math.Max(0, math.Min(255, v))) }

// toXRGB converts RGBA to the order the window's buffer has (blue, green, red, x).
func toXRGB(dst, rgba []byte) {
	for i := 0; i+3 < len(rgba); i += 4 {
		dst[i], dst[i+1], dst[i+2], dst[i+3] = rgba[i+2], rgba[i+1], rgba[i], 0xff
	}
}
