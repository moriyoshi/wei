//go:build js && wasm

// Command wasm is the browser entry point: it exposes a global `spiceScreen`
// object to JavaScript. JavaScript owns the canvas and the DOM events; Go owns
// the SPICE session and the framebuffer.
package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"syscall/js"
	"unsafe"

	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

var (
	cl       *client.Client
	handlers js.Value
	funcs    []js.Func
)

func fn(f func(this js.Value, args []js.Value) any) js.Func {
	jf := js.FuncOf(f)
	funcs = append(funcs, jf)
	return jf
}

func call(name string, args ...any) {
	if h := handlers.Get(name); h.Type() == js.TypeFunction {
		h.Invoke(args...)
	}
}

// surface is {ptr,w,h} of the framebuffer, or null when there is none yet.
func surface() js.Value {
	o := js.Global().Get("Object").New()
	got := false
	cl.Frame(func(pix []byte, fw, fh int) {
		if len(pix) == 0 {
			return
		}
		o.Set("ptr", int(uintptr(unsafe.Pointer(&pix[0]))))
		o.Set("w", fw)
		o.Set("h", fh)
		got = true
	})
	if !got {
		return js.Null()
	}
	return o
}

func main() {
	api := js.Global().Get("Object").New()
	api.Set("connect", fn(connect))
	api.Set("close", fn(func(js.Value, []js.Value) any {
		if cl != nil {
			cl.Close()
		}
		return nil
	}))
	// frame returns {ptr,w,h,x,y,dw,dh} for the framebuffer and the damaged rectangle, or null.
	api.Set("frame", fn(func(js.Value, []js.Value) any {
		if cl == nil {
			return nil
		}
		x, y, w, h, ok := cl.TakeDamage()
		if !ok {
			return nil
		}
		o := surface()
		if o.IsNull() {
			return nil
		}
		o.Set("x", x)
		o.Set("y", y)
		o.Set("dw", w)
		o.Set("dh", h)
		return o
	}))
	// surface returns {ptr,w,h} for the framebuffer as it is now, whole, and leaves the damage as it is; null when there is none.
	api.Set("surface", fn(func(js.Value, []js.Value) any {
		if cl == nil {
			return nil
		}
		return surface()
	}))
	api.Set("key", fn(func(_ js.Value, a []js.Value) any { return errStr(cl.Key(a[0].String(), a[1].Bool())) }))
	// setPicture(mode): the Picture setting, 0 sharp, 1 balanced, 2 fast.
	api.Set("setPicture", fn(func(_ js.Value, a []js.Value) any {
		if cl == nil {
			return nil
		}
		return errStr(cl.SetPicture(uint8(a[0].Int())))
	}))
	api.Set("releaseAll", fn(func(js.Value, []js.Value) any { return errStr(cl.ReleaseAll()) }))
	api.Set("ctrlAltDel", fn(func(js.Value, []js.Value) any { return errStr(cl.CtrlAltDel()) }))
	api.Set("mouseAbs", fn(func(_ js.Value, a []js.Value) any { return errStr(cl.MouseAbs(a[0].Int(), a[1].Int())) }))
	api.Set("mouseRel", fn(func(_ js.Value, a []js.Value) any { return errStr(cl.MouseRel(a[0].Int(), a[1].Int())) }))
	api.Set("mouseButton", fn(func(_ js.Value, a []js.Value) any { return errStr(cl.MouseButton(uint8(a[0].Int()), a[1].Bool())) }))
	api.Set("mouseMode", fn(func(_ js.Value, a []js.Value) any { return errStr(cl.RequestMouseMode(uint16(a[0].Int()))) }))
	api.Set("wheel", fn(func(_ js.Value, a []js.Value) any { return errStr(cl.Wheel(a[0].Int())) }))
	api.Set("resize", fn(func(_ js.Value, a []js.Value) any { return errStr(cl.Resize(a[0].Int(), a[1].Int())) }))
	api.Set("setClipboard", fn(func(_ js.Value, a []js.Value) any { return errStr(cl.SetClipboard(a[0].Bool())) }))
	api.Set("clipboardSend", fn(func(_ js.Value, a []js.Value) any { return errStr(cl.ClipboardSend(a[0].String())) }))
	api.Set("textPreedit", fn(func(_ js.Value, a []js.Value) any {
		return errStr(cl.TextPreedit(a[0].Int(), a[1].Int(), a[2].String()))
	}))
	api.Set("textCommit", fn(func(_ js.Value, a []js.Value) any { return errStr(cl.TextCommit(a[0].String())) }))
	// agentState describes what the guest agent can do.
	api.Set("agentState", fn(func(js.Value, []js.Value) any {
		o := js.Global().Get("Object").New()
		if cl == nil {
			return o
		}
		ag, can := cl.AgentInfo()
		o.Set("connected", ag)
		o.Set("resize", can)
		o.Set("clipboard", cl.ClipboardSupported())
		o.Set("textInput", cl.TextInputSupported())
		o.Set("announced", cl.AgentCapsKnown())
		return o
	}))
	api.Set("drawTimes", fn(func(js.Value, []js.Value) any {
		if cl == nil {
			return "[]"
		}
		var sb strings.Builder
		sb.WriteByte('[')
		for i, v := range cl.DrainDrawTimes() {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(strconv.FormatInt(v, 10))
		}
		sb.WriteByte(']')
		return sb.String()
	}))
	// arrivals(on) turns the timing of the display channel's messages on or off (on starts it over); arrivalsReset starts it over.
	api.Set("arrivals", fn(func(_ js.Value, a []js.Value) any {
		if cl != nil {
			cl.Arrivals.SetOn(a[0].Bool())
		}
		return nil
	}))
	api.Set("arrivalsReset", fn(func(js.Value, []js.Value) any {
		if cl != nil {
			cl.Arrivals.Reset()
		}
		return nil
	}))
	api.Set("stats", fn(func(js.Value, []js.Value) any {
		if cl == nil {
			return "{}"
		}
		m := cl.Stats.Snapshot()
		cl.Arrivals.Report(m)
		w, h := cl.Size()
		m["width"], m["height"] = int64(w), int64(h)
		ag, can := cl.AgentInfo()
		m["agent"], m["agentResize"] = b2i(ag), b2i(can)
		m["mouseMode"] = int64(cl.MouseMode())
		m["pressedKeys"] = int64(cl.PressedKeys())
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var sb strings.Builder
		sb.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(strconv.Quote(k) + ":" + strconv.FormatInt(m[k], 10))
		}
		sb.WriteByte('}')
		return sb.String()
	}))
	// setAudio(on): the person's sound switch; the playback channel is opened while it is on.
	api.Set("setAudio", fn(func(_ js.Value, a []js.Value) any {
		if cl != nil && len(a) == 1 {
			cl.SetAudio(a[0].Bool())
		}
		return nil
	}))
	// streamFailed(id, why): a stream can't be decoded: it is not shown from now on.
	api.Set("streamFailed", fn(func(_ js.Value, a []js.Value) any {
		if cl != nil && len(a) == 2 {
			cl.StreamFailed(uint32(a[0].Int()), a[1].String())
		}
		return nil
	}))
	// putPixels(x, y, w, h, rgba): the last frame of a stream that ended, into the picture.
	api.Set("putPixels", fn(func(_ js.Value, a []js.Value) any {
		if cl == nil || len(a) != 5 {
			return nil
		}
		w, h := a[2].Int(), a[3].Int()
		if w <= 0 || h <= 0 || w > 8192 || h > 8192 || a[4].Get("length").Int() < w*h*4 {
			return nil
		}
		px := make([]byte, w*h*4)
		js.CopyBytesToGo(px, a[4])
		cl.PutPixels(a[0].Int(), a[1].Int(), w, h, px)
		return nil
	}))
	// memory returns the wasm linear memory size in bytes.
	js.Global().Set("spiceScreen", api)
	select {}
}

// videoCodecs reads the list of codec names the page can decode, in its order of preference.
func videoCodecs(v js.Value) []uint8 {
	if v.Type() != js.TypeObject || v.IsNull() {
		return nil
	}
	var out []uint8
	for i := 0; i < v.Length(); i++ {
		if v.Index(i).Type() != js.TypeString {
			continue
		}
		switch v.Index(i).String() {
		case "mjpeg":
			out = append(out, client.CodecMJPEG)
		case "vp8":
			out = append(out, client.CodecVP8)
		case "h264":
			out = append(out, client.CodecH264)
		case "vp9":
			out = append(out, client.CodecVP9)
		}
	}
	return out
}

// audioModes reads the list of audio modes ("raw", "opus") the page can play. Raw is always there once audio is asked for.
func audioModes(v js.Value) []uint16 {
	if v.Type() != js.TypeObject || v.IsNull() {
		return nil
	}
	out := []uint16{spice.AudioModeRaw}
	for i := 0; i < v.Length(); i++ {
		if v.Index(i).Type() == js.TypeString && v.Index(i).String() == "opus" {
			out = append(out, spice.AudioModeOpus)
		}
	}
	return out
}

// jsAudio hands the machine's sound to the page's worker (the playback channel's goroutine calls it).
type jsAudio struct{}

func (jsAudio) AudioStart(ch, rate int, mode uint16) { call("audioStart", ch, rate, int(mode)) }
func (jsAudio) AudioData(data []byte) {
	u := js.Global().Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(u, data)
	call("audioData", u)
}
func (jsAudio) AudioStop() { call("audioStop") }
func (jsAudio) AudioVolume(v []uint16) {
	a := js.Global().Get("Array").New(len(v))
	for i, x := range v {
		a.SetIndex(i, int(x))
	}
	call("audioVolume", a)
}
func (jsAudio) AudioMute(m bool) { call("audioMute", m) }

// jsSink hands the video streams to the page's worker. The calls come with the client's lock held and are not to call back into it.
type jsSink struct{}

func streamArgs(s client.Stream) []any {
	var clip any
	if s.Clip != nil {
		a := js.Global().Get("Int32Array").New(len(s.Clip) * 4)
		for i, r := range s.Clip {
			a.SetIndex(i*4, r.Left)
			a.SetIndex(i*4+1, r.Top)
			a.SetIndex(i*4+2, r.Right)
			a.SetIndex(i*4+3, r.Bottom)
		}
		clip = a
	}
	return []any{int(s.ID), int(s.Codec), s.W, s.H, s.X, s.Y, s.DW, s.DH, clip}
}

func (jsSink) StreamCreate(s client.Stream) { call("streamCreate", streamArgs(s)...) }
func (jsSink) StreamUpdate(s client.Stream) { call("streamUpdate", streamArgs(s)...) }
func (jsSink) StreamFrame(id uint32, mm uint32, data []byte) {
	u := js.Global().Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(u, data)
	call("streamFrame", int(id), int(mm), u)
}
func (jsSink) StreamDestroy(id uint32) { call("streamDestroy", int(id)) }

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// intOpt and strOpt read an option that may be missing.
func intOpt(o js.Value, key string) int {
	if v := o.Get(key); v.Type() == js.TypeNumber {
		return v.Int()
	}
	return 0
}

func strOpt(o js.Value, key string) string {
	if v := o.Get(key); v.Type() == js.TypeString {
		return v.String()
	}
	return ""
}

func errStr(err error) any {
	if err != nil {
		return err.Error()
	}
	return nil
}

// connect(opts, handlers). opts: {url, password, clipboard, textInput,
// compression (1 off, 6 lz or 7 lz4; 0 is lz4 where the server has it; others are refused by name), noLZ4, video, cache}. url is the channel URL with its ticket
// (relative to the page is fine).
func connect(_ js.Value, a []js.Value) any {
	o := a[0]
	handlers = a[1]
	opt := client.Options{
		NoLZ4:                o.Get("noLZ4").Truthy(),
		Lossy:                o.Get("lossy").Truthy(),
		Picture:              uint8(intOpt(o, "picture")),
		VideoCodecs:          videoCodecs(o.Get("video")),
		PreferredCompression: uint8(intOpt(o, "compression")),
		PixmapCachePixels:    int64(intOpt(o, "cache")),
		Password:             strOpt(o, "password"),
		Clipboard:            o.Get("clipboard").Truthy(),
		TextInput:            o.Get("textInput").Truthy(),
		Logf:                 func(f string, args ...any) { call("log", fmt.Sprintf(f, args...)) },
		OnDamage:             func() { call("damage") },
		OnResize:             func(w, h int) { call("resize", w, h) },
		OnStatus:             func(s string) { call("status", s) },
		OnMouseMode:          func(m uint16) { call("mouseMode", int(m)) },
		OnAgent:              func(c bool) { call("agent", c) },
		OnClipboard:          func(t string) { call("clipboard", t) },
		OnNotice:             func(m string) { call("notice", m) },
		OnCursorRect: func(r spice.CursorRect) {
			call("cursorRect", r.Enabled, int(r.X), int(r.Y), int(r.W), int(r.H))
		},
		OnCursor: func(c client.CursorState) {
			var arr any
			if c.RGBA != nil {
				u := js.Global().Get("Uint8Array").New(len(c.RGBA))
				js.CopyBytesToJS(u, c.RGBA)
				arr = u
			}
			call("cursor", c.Visible, c.X, c.Y, c.HotX, c.HotY, c.Width, c.Height, arr)
		},
	}
	if o.Get("browserJPEG").Truthy() {
		opt.JPEGDecode = browserJPEG
	}
	if len(opt.VideoCodecs) > 0 {
		opt.Streams = jsSink{}
	}
	if modes := audioModes(o.Get("audio")); len(modes) > 0 {
		opt.Audio, opt.AudioModes = jsAudio{}, modes
		opt.OnAudioAvailable = func(a bool) { call("audioAvailable", a) }
		opt.OnAudioEnd = func(err error) { call("audioEnd", "The machine's sound stopped: "+err.Error()) }
	}
	url := strOpt(o, "url")
	if url == "" {
		call("end", client.CodeProtocol, "no screen URL given")
		return nil
	}
	opt.Dial = client.WSDialer(url, "")
	cl = client.New(opt)
	end := func() {
		code, msg := client.Classify(cl.Err())
		call("end", code, msg)
	}
	go func() {
		if err := cl.Run(context.Background()); err != nil {
			end()
			return
		}
		<-cl.Done()
		end()
	}()
	return nil
}

// browserJPEG decodes a JPEG picture in the browser: the worker's `jpeg` handler writes the RGBA pixels into out, which is
// in this program's memory, and says when it is done. The goroutine that applies the draws waits here (the event loop goes on),
// so what follows is applied in order.
func browserJPEG(data []byte, w, h int, out []byte) error {
	if len(out) < w*h*4 || len(out) == 0 {
		return errors.New("no room for the picture")
	}
	done := make(chan string, 1)
	cb := js.FuncOf(func(_ js.Value, a []js.Value) any {
		done <- a[0].String()
		return nil
	})
	defer cb.Release()
	arr := js.Global().Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(arr, data)
	handlers.Call("jpeg", arr, w, h, int(uintptr(unsafe.Pointer(&out[0]))), cb)
	if msg := <-done; msg != "" {
		return errors.New(msg)
	}
	return nil
}
