package host

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func windowsReply(t *testing.T, ws api.DesktopWindows) string {
	b, err := json.Marshal(ws)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDesktopWindowsAreChecked(t *testing.T) {
	ctx := context.Background()
	good := api.DesktopWindows{Width: 800, Height: 600, Windows: []api.DesktopWindow{
		{ID: 1, Title: "Files\x1b[31m\n", AppID: "org.example.Files", X: -10, Y: 0, Width: 300, Height: 200},
		{ID: 2, ParentID: 1, Title: "Dialog", X: 20, Y: 20, Width: 100, Height: 80, Focused: true},
		{ID: 3, ParentID: 99, Title: "Orphan", Width: 1, Height: 1},
	}}
	got, err := deskClient(jsonHandler(200, windowsReply(t, good))).DesktopWindows(ctx)
	if err != nil || len(got.Windows) != 3 {
		t.Fatalf("%v %+v", err, got)
	}
	if strings.ContainsAny(got.Windows[0].Title, "\x1b\n") || got.Windows[0].X != -10 || got.Windows[1].ParentID != 1 || got.Windows[2].ParentID != 0 {
		t.Fatalf("%+v", got.Windows)
	}
	mod := func(f func(*api.DesktopWindows)) string {
		c := good
		c.Windows = append([]api.DesktopWindow(nil), good.Windows...)
		f(&c)
		return windowsReply(t, c)
	}
	for name, body := range map[string]string{
		"id 0":          mod(func(w *api.DesktopWindows) { w.Windows[0].ID = 0 }),
		"duplicate id":  mod(func(w *api.DesktopWindows) { w.Windows[1].ID = 1 }),
		"own parent":    mod(func(w *api.DesktopWindows) { w.Windows[0].ParentID = 1 }),
		"two focused":   mod(func(w *api.DesktopWindows) { w.Windows[0].Focused = true }),
		"far away":      mod(func(w *api.DesktopWindows) { w.Windows[0].X = api.MaxDesktopCoord + 1 }),
		"negative size": mod(func(w *api.DesktopWindows) { w.Windows[0].Width = -1 }),
		"huge size":     mod(func(w *api.DesktopWindows) { w.Windows[0].Height = api.MaxDesktopCoord + 1 }),
		"desktop size":  mod(func(w *api.DesktopWindows) { w.Width = 99999 }),
		"not json":      `{"windows":[`,
	} {
		if _, err := deskClient(jsonHandler(200, body)).DesktopWindows(ctx); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
	many := api.DesktopWindows{Width: 10, Height: 10}
	for i := 1; i <= api.MaxDesktopWindows+1; i++ {
		many.Windows = append(many.Windows, api.DesktopWindow{ID: uint32(i)})
	}
	if _, err := deskClient(jsonHandler(200, windowsReply(t, many))).DesktopWindows(ctx); !errors.Is(err, ErrInvalidReply) {
		t.Errorf("too many windows: %v", err)
	}
	// no desktop, and an agent without the endpoint
	if _, err := deskClient(jsonHandler(409, `{"error":"no desktop is running","code":"no_desktop"}`)).DesktopWindows(ctx); !errors.Is(err, ErrNoDesktop) {
		t.Errorf("no desktop: %v", err)
	}
	if _, err := deskClient(jsonHandler(404, `{"error":"no such endpoint","code":"not_found"}`)).DesktopWindows(ctx); !errors.Is(err, ErrAgentTooOld) {
		t.Errorf("old agent: %v", err)
	}
}

func pngOf(img image.Image) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func capReply(c api.DesktopCapture) string {
	b, _ := json.Marshal(c)
	return string(b)
}

func solid(w, h int, c color.Color) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	return img
}

// a PNG whose header says w by h and whose data is missing
func hugeHeader(w, h uint32) []byte {
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	chunk := func(kind string, data []byte) {
		binary.Write(&b, binary.BigEndian, uint32(len(data)))
		b.WriteString(kind)
		b.Write(data)
		binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(append([]byte(kind), data...)))
	}
	ihdr := binary.BigEndian.AppendUint32(nil, w)
	ihdr = binary.BigEndian.AppendUint32(ihdr, h)
	ihdr = append(ihdr, 8, 6, 0, 0, 0)
	chunk("IHDR", ihdr)
	chunk("IEND", nil)
	return b.Bytes()
}

func TestCaptureDesktopIsChecked(t *testing.T) {
	ctx := context.Background()
	pic := func(x, y, w, h, win int, img image.Image) api.DesktopCapture {
		return api.DesktopCapture{X: x, Y: y, Width: w, Height: h, ScreenWidth: 800, ScreenHeight: 600, Window: uint32(win), PNG: pngOf(img)}
	}
	do := func(req api.DesktopCaptureRequest, body string) (*api.DesktopCapture, error) {
		return deskClient(jsonHandler(200, body)).CaptureDesktop(ctx, req)
	}
	red := color.RGBA{255, 0, 0, 255}

	// a good one: what comes back is a plain 8-bit opaque PNG of that size
	got, err := do(api.DesktopCaptureRequest{}, capReply(pic(0, 0, 800, 600, 0, solid(800, 600, red))))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(got.PNG))
	if err != nil || cfg.Width != 800 || cfg.Height != 600 {
		t.Fatalf("%v %+v", err, cfg)
	}
	// a window, and a region of a window
	if _, err := do(api.DesktopCaptureRequest{Window: 7}, capReply(pic(100, 50, 200, 100, 7, solid(200, 100, red)))); err != nil {
		t.Fatal(err)
	}
	r := &api.DesktopRect{X: 5, Y: 6, Width: 20, Height: 10}
	if _, err := do(api.DesktopCaptureRequest{Window: 7, Region: r}, capReply(pic(105, 56, 20, 10, 7, solid(20, 10, red)))); err != nil {
		t.Fatal(err)
	}
	if _, err := do(api.DesktopCaptureRequest{Region: r}, capReply(pic(5, 6, 20, 10, 0, solid(20, 10, red)))); err != nil {
		t.Fatal(err)
	}

	// 16 bits, a palette, transparency and text chunks all come out as 8-bit opaque
	var buf bytes.Buffer
	img16 := image.NewNRGBA64(image.Rect(0, 0, 4, 4))
	for i := range img16.Pix {
		img16.Pix[i] = byte(i * 7)
	}
	buf.Write(pngOf(img16))
	got, err = do(api.DesktopCaptureRequest{Region: &api.DesktopRect{Width: 4, Height: 4}}, capReply(api.DesktopCapture{Width: 4, Height: 4, ScreenWidth: 800, ScreenHeight: 600, PNG: buf.Bytes()}))
	if err != nil {
		t.Fatal(err)
	}
	dec, _ := png.Decode(bytes.NewReader(got.PNG))
	if _, ok := dec.(*image.RGBA); !ok {
		t.Fatalf("decoded as %T", dec)
	}
	if _, _, _, a := dec.At(1, 1).RGBA(); a != 0xffff {
		t.Fatalf("alpha %#x", a)
	}
	pal := image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.RGBA{1, 2, 3, 255}, color.RGBA{9, 9, 9, 255}})
	if _, err := do(api.DesktopCaptureRequest{Region: &api.DesktopRect{Width: 4, Height: 4}}, capReply(api.DesktopCapture{Width: 4, Height: 4, ScreenWidth: 800, ScreenHeight: 600, PNG: pngOf(pal)})); err != nil {
		t.Fatalf("palette: %v", err)
	}

	small := solid(10, 10, red)
	bad := map[string]struct {
		req  api.DesktopCaptureRequest
		body string
	}{
		"not a png":            {api.DesktopCaptureRequest{Region: &api.DesktopRect{Width: 10, Height: 10}}, capReply(api.DesktopCapture{Width: 10, Height: 10, ScreenWidth: 800, ScreenHeight: 600, PNG: []byte("GIF89a")})},
		"no png":               {api.DesktopCaptureRequest{Region: &api.DesktopRect{Width: 10, Height: 10}}, capReply(api.DesktopCapture{Width: 10, Height: 10, ScreenWidth: 800, ScreenHeight: 600})},
		"png size differs":     {api.DesktopCaptureRequest{Region: &api.DesktopRect{Width: 20, Height: 20}}, capReply(pic(0, 0, 20, 20, 0, small))},
		"png huge, said small": {api.DesktopCaptureRequest{Region: &api.DesktopRect{Width: 10, Height: 10}}, capReply(api.DesktopCapture{Width: 10, Height: 10, ScreenWidth: 800, ScreenHeight: 600, PNG: hugeHeader(100000, 100000)})},
		"png huge, said huge":  {api.DesktopCaptureRequest{}, capReply(api.DesktopCapture{Width: 100000, Height: 100000, ScreenWidth: 100000, ScreenHeight: 100000, PNG: hugeHeader(100000, 100000)})},
		"truncated png":        {api.DesktopCaptureRequest{Region: &api.DesktopRect{Width: 10, Height: 10}}, capReply(api.DesktopCapture{Width: 10, Height: 10, ScreenWidth: 800, ScreenHeight: 600, PNG: pngOf(small)[:60]})},
		"outside the desktop":  {api.DesktopCaptureRequest{Window: 3}, capReply(pic(795, 0, 10, 10, 3, small))},
		"negative position":    {api.DesktopCaptureRequest{Window: 3}, capReply(pic(-1, 0, 10, 10, 3, small))},
		"other window":         {api.DesktopCaptureRequest{Window: 3}, capReply(pic(0, 0, 10, 10, 4, small))},
		"window when none":     {api.DesktopCaptureRequest{Region: &api.DesktopRect{Width: 10, Height: 10}}, capReply(pic(0, 0, 10, 10, 4, small))},
		"not the whole":        {api.DesktopCaptureRequest{}, capReply(pic(0, 0, 10, 10, 0, small))},
		"other region":         {api.DesktopCaptureRequest{Region: &api.DesktopRect{X: 1, Width: 10, Height: 10}}, capReply(pic(0, 0, 10, 10, 0, small))},
		"region size":          {api.DesktopCaptureRequest{Window: 3, Region: &api.DesktopRect{Width: 11, Height: 10}}, capReply(pic(0, 0, 10, 10, 3, small))},
		"no desktop size":      {api.DesktopCaptureRequest{Window: 3}, capReply(api.DesktopCapture{Width: 10, Height: 10, Window: 3, PNG: pngOf(small)})},
		"zero size":            {api.DesktopCaptureRequest{Window: 3}, capReply(pic(0, 0, 0, 0, 3, small))},
		"not json":             {api.DesktopCaptureRequest{}, `{"png":"`},
	}
	for name, c := range bad {
		if _, err := do(c.req, c.body); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a picture that is too large to carry is refused before it is parsed
	huge := api.DesktopCapture{Width: 10, Height: 10, ScreenWidth: 800, ScreenHeight: 600, PNG: bytes.Repeat([]byte{1}, api.MaxCapturePNG+1)}
	if _, err := do(api.DesktopCaptureRequest{Region: &api.DesktopRect{Width: 10, Height: 10}}, capReply(huge)); !errors.Is(err, ErrInvalidReply) {
		t.Errorf("a PNG over the limit: %v", err)
	}

	// a bad request does not reach the agent
	if _, err := do(api.DesktopCaptureRequest{Region: &api.DesktopRect{Width: -1, Height: 10}}, "{}"); err == nil || errors.Is(err, ErrInvalidReply) {
		t.Errorf("bad request: %v", err)
	}
	// what the agent says about windows and desktops
	if _, err := deskClient(jsonHandler(409, `{"error":"no window with id 5","code":"no_window"}`)).CaptureDesktop(ctx, api.DesktopCaptureRequest{Window: 5}); !errors.Is(err, ErrNoWindow) {
		t.Errorf("no window: %v", err)
	}
	if _, err := deskClient(jsonHandler(409, `{"error":"x","code":"no_desktop"}`)).CaptureDesktop(ctx, api.DesktopCaptureRequest{}); !errors.Is(err, ErrNoDesktop) {
		t.Errorf("no desktop: %v", err)
	}
	if _, err := deskClient(jsonHandler(404, `{"error":"no such endpoint","code":"not_found"}`)).CaptureDesktop(ctx, api.DesktopCaptureRequest{}); !errors.Is(err, ErrAgentTooOld) {
		t.Errorf("old agent: %v", err)
	}
}

func FuzzDesktopCapture(f *testing.F) {
	f.Add(`{"x":0,"y":0,"width":2,"height":2,"screen_width":2,"screen_height":2,"png":""}`)
	f.Add(capReply(api.DesktopCapture{Width: 4, Height: 4, ScreenWidth: 8, ScreenHeight: 8, PNG: pngOf(solid(4, 4, color.White))}))
	f.Fuzz(func(t *testing.T, body string) {
		got, err := deskClient(jsonHandler(200, body)).CaptureDesktop(context.Background(), api.DesktopCaptureRequest{})
		if err != nil {
			return
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(got.PNG))
		if err != nil || cfg.Width != got.Width || cfg.Height != got.Height || got.Width != got.ScreenWidth {
			t.Fatalf("accepted a picture that is not valid: %v %+v", err, got)
		}
	})
}

func FuzzDesktopWindows(f *testing.F) {
	f.Add(`{"width":10,"height":10,"windows":[{"id":1,"title":"a","x":1,"y":2,"width":3,"height":4}]}`)
	f.Fuzz(func(t *testing.T, body string) {
		got, err := deskClient(jsonHandler(200, body)).DesktopWindows(context.Background())
		if err != nil {
			return
		}
		ids := map[uint32]bool{}
		for _, w := range got.Windows {
			if w.ID == 0 || ids[w.ID] || len(w.Title) > api.MaxDesktopTextLen || strings.ContainsAny(w.Title, "\x00\x1b\n") {
				t.Fatalf("accepted %+v", w)
			}
			ids[w.ID] = true
		}
	})
}

func TestDesktopStatusNewFieldsAreChecked(t *testing.T) {
	ctx := context.Background()
	good := `{"running":true,"user":"vagrant","width":800,"height":600,"keymap":"us","wayland_display":"wayland-0","runtime_dir":"/run/wei-desktop/1000",
	"enabled":true,"dbus_address":"unix:path=/run/wei-desktop/1000/bus","missing":["dbus","other"],"profile_script":"/etc/profile.d/x.sh","notes":["a\u001b[1m note"],
	"env":{"WAYLAND_DISPLAY":"/run/wei-desktop/1000/wayland-0","DBUS_SESSION_BUS_ADDRESS":"unix:path=/run/wei-desktop/1000/bus","GDK_BACKEND":"wayland","PULSE_SERVER":"unix:/run/wei-desktop/1000/pulse/native","LD_PRELOAD":"/evil.so"}}`
	st, err := deskClient(jsonHandler(200, good)).Desktop(ctx)
	if err != nil || !st.Enabled || st.DBusAddress == "" || len(st.Missing) != 1 || st.Missing[0] != "dbus" || st.Env["GDK_BACKEND"] != "wayland" {
		t.Fatalf("%v %+v", err, st)
	}
	if st.Env["PULSE_SERVER"] != "unix:/run/wei-desktop/1000/pulse/native" {
		t.Fatal("the desktop's sound server was not passed on")
	}
	if _, ok := st.Env["LD_PRELOAD"]; ok {
		t.Fatal("a variable that is not on the list was passed on")
	}
	if strings.ContainsRune(st.Notes[0], 0x1b) {
		t.Fatal("notes are not cleaned")
	}
	// a desktop that is not running can still be enabled, and lack things
	st, err = deskClient(jsonHandler(200, `{"running":false,"enabled":true,"missing":["dbus"],"error":"gave up"}`)).Desktop(ctx)
	if err != nil || !st.Enabled || len(st.Missing) != 1 {
		t.Fatalf("%v %+v", err, st)
	}
	for name, env := range map[string]string{
		"relative display": `"env":{"WAYLAND_DISPLAY":"wayland-0"}`,
		"dotdot":           `"env":{"WAYLAND_DISPLAY":"/run/../etc/x"}`,
		"newline":          `"env":{"GDK_BACKEND":"wayland\nx"}`,
		"long":             `"env":{"CHROMIUM_FLAGS":"` + strings.Repeat("a", 600) + `"}`,
		"bus tcp":          `"env":{"DBUS_SESSION_BUS_ADDRESS":"tcp:host=evil,port=1"}`,
		"sound over tcp":   `"env":{"PULSE_SERVER":"tcp:evil:4713"}`,
		"sound relative":   `"env":{"PULSE_SERVER":"unix:pulse/native"}`,
		"dbus address":     `"dbus_address":"tcp:host=evil,port=1"`,
		"profile path":     `"profile_script":"relative.sh"`,
	} {
		body := `{"running":true,"user":"u",` + env + `}`
		if _, err := deskClient(jsonHandler(200, body)).Desktop(ctx); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestInstallDesktopDeps(t *testing.T) {
	ctx := context.Background()
	got, err := deskClient(jsonHandler(200, `{"installed":["dbus"],"manager":"apt","output":"done\n\u001b[31mred\n"}`)).InstallDesktopDeps(ctx)
	if err != nil || len(got.Installed) != 1 || got.Manager != "apt" || strings.ContainsRune(got.Output, 0x1b) || !strings.Contains(got.Output, "\n") {
		t.Fatalf("%v %+v", err, got)
	}
	for name, body := range map[string]string{
		"unknown package": `{"installed":["rm -rf /"]}`,
		"unknown manager": `{"manager":"curl | sh"}`,
		"not json":        `[`,
	} {
		if _, err := deskClient(jsonHandler(200, body)).InstallDesktopDeps(ctx); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err = deskClient(jsonHandler(500, `{"error":"installing D-Bus with apt failed: exit status 100\nE: Unable to locate package","code":"internal"}`)).InstallDesktopDeps(ctx)
	var re *RemoteError
	if !errors.As(err, &re) || !strings.Contains(re.Message, "Unable to locate") {
		t.Fatalf("%v", err)
	}
	if _, err := deskClient(jsonHandler(404, `{"error":"no such endpoint","code":"not_found"}`)).InstallDesktopDeps(ctx); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("old agent: %v", err)
	}
}
