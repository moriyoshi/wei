package spiceserver

import (
	"bytes"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

type jobKind int

const (
	jobResize jobKind = iota
	jobFrame
)

type jobRect struct {
	r     compositor.Rect
	pix   []byte // BGRX, r.W()*r.H()*4, top-down; nil for a lossy rectangle, which is read from the shadow picture when it is sent
	lossy bool
}

type job struct {
	kind   jobKind
	w, h   int
	rects  []jobRect
	resync bool // the whole picture asked for by the viewer
}

// displayChan is the display channel and the compositor's Sink.
type displayChan struct {
	s  *session
	ch *channel

	mu        sync.Mutex
	jobs      []*job
	frameJobs int
	ready     bool
	stopped   bool
	wantReady bool
	sig       chan struct{}
	lz4       bool
	prefOff   bool
	imageID   uint64
	haveSurf  bool
	curW      int
	curH      int

	resyncQueued bool // a whole-picture job is waiting: another request is not queued behind it

	ls lossyState // the lossy picture (lossy.go); its cap is off for a viewer that can't decode JPEG
}

func newDisplayChan(s *session, ch *channel) *displayChan {
	d := &displayChan{s: s, ch: ch, sig: make(chan struct{}, 1)}
	d.lz4 = spice.HasCap(ch.clientCaps, spice.DisplayCapLZ4Compression) && !s.srv.opt.NoLZ4
	// JPEG goes only to a viewer that said it decodes it, never to a read-only watcher (which serves screenshots and
	// the AI client's picture) and not when the server was told not to. The setting starts at Balanced and the viewer
	// changes it with MsgcDisplayPicture.
	if spice.HasCap(ch.clientCaps, spice.DisplayCapLossyPicture) && d.lz4 && s.srv.lossyAllowed() {
		d.ls.cap = true
		d.ls.nowFn = s.srv.lossyClock
		d.ls.mode = spice.PictureBalanced
		if m := s.srv.opt.Picture; m != nil {
			d.ls.mode = *m
		}
	}
	return d
}

func (d *displayChan) start() { go d.loop() }

func (d *displayChan) stop() {
	d.mu.Lock()
	already := d.stopped
	d.stopped = true
	d.jobs = nil
	d.mu.Unlock()
	if already {
		return
	}
	select {
	case d.sig <- struct{}{}:
	default:
	}
	// detach from the compositor if we are its sink
	d.s.srv.comp.DetachSink(d)
}

func (d *displayChan) handle(typ uint16, body []byte) error {
	switch typ {
	case spice.MsgcDisplayInit:
		if _, err := spice.DecodeDisplayInit(body); err != nil {
			return err
		}
		d.mu.Lock()
		d.ready = true
		d.mu.Unlock()
		d.s.srv.comp.SetSink(d)
	case spice.MsgcDisplayPicture:
		if !d.ls.cap {
			return nil // a viewer that did not announce it: not for us, dropped
		}
		mode, flags, err := spice.DecodePicture(body)
		if err != nil {
			return err
		}
		d.setPicture(mode, flags&spice.PictureFlagResync != 0)
	case spice.MsgcDisplayPreferredCompression:
		c, err := spice.DecodePreferredCompression(body)
		if err != nil {
			return err
		}
		d.mu.Lock()
		d.prefOff = c == spice.ImageCompressionOff
		d.mu.Unlock()
	}
	return nil
}

func (d *displayChan) kick() {
	select {
	case d.sig <- struct{}{}:
	default:
	}
}

// ---- compositor.Sink ----

func (d *displayChan) SetCursor(c *compositor.Cursor) { d.s.setCursor(c) }

func (d *displayChan) Resized(w, h int) {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	d.jobs = append(d.jobs, &job{kind: jobResize, w: w, h: h})
	d.curW, d.curH = w, h
	if d.ls.cap {
		d.ls.reset(w, h)
	}
	d.mu.Unlock()
	d.kick()
}

func (d *displayChan) Present(f *compositor.Frame, damage []compositor.Rect) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped {
		return true
	}
	if !d.ready || f.W != d.curW || f.H != d.curH {
		return false
	}
	if d.frameJobs >= d.s.srv.opt.MaxQueuedJobs {
		d.wantReady = true
		return false
	}
	j := &job{kind: jobFrame, w: f.W, h: f.H}
	var dm []compositor.Rect
	for _, r := range damage {
		if r = r.Intersect(compositor.Rect{X0: 0, Y0: 0, X1: f.W, Y1: f.H}); !r.Empty() {
			dm = append(dm, r)
		}
	}
	if len(dm) == 0 {
		return true
	}
	exact := dm
	if d.ls.cap && len(d.ls.shadow) == f.W*f.H {
		d.ls.copyShadow(f, dm)
		if p, ok := paramsFor(d.ls.mode); ok && !d.prefOff {
			pl := d.ls.classify(f, dm, p, true)
			exact = pl.exact
			now := d.ls.now()
			for _, r := range pl.lossy {
				j.rects = append(j.rects, jobRect{r: r, lossy: true})
				d.ls.noteLossy(r, now)
			}
		}
	}
	for _, r := range exact {
		buf := getBuf(r.W() * r.H() * 4)
		for y := r.Y0; y < r.Y1; y++ {
			row := f.Pix[y*f.W+r.X0 : y*f.W+r.X1]
			o := (y - r.Y0) * r.W() * 4
			for i, p := range row {
				buf[o+i*4], buf[o+i*4+1], buf[o+i*4+2], buf[o+i*4+3] = byte(p), byte(p>>8), byte(p>>16), 0
			}
		}
		j.rects = append(j.rects, jobRect{r: r, pix: buf})
	}
	if len(j.rects) == 0 {
		return true
	}
	d.jobs = append(d.jobs, j)
	d.frameJobs++
	d.kick()
	return true
}

// acked is called when the client acknowledges messages.
func (d *displayChan) acked() { d.maybeReady() }

func (d *displayChan) maybeReady() {
	d.mu.Lock()
	w := d.wantReady && d.frameJobs < d.s.srv.opt.MaxQueuedJobs
	if w {
		d.wantReady = false
	}
	d.mu.Unlock()
	if w {
		d.s.srv.comp.SinkReady()
	}
}

// ---- writer ----

var bufPool sync.Pool

func getBuf(n int) []byte {
	if b, ok := bufPool.Get().(*[]byte); ok && cap(*b) >= n {
		return (*b)[:n]
	}
	return make([]byte, n)
}

func putBuf(b []byte) { bufPool.Put(&b) }

func (d *displayChan) loop() {
	for {
		d.mu.Lock()
		for len(d.jobs) == 0 && !d.stopped {
			wait := d.refineWait()
			if wait == 0 {
				d.mu.Unlock()
				if err := d.refineStep(); err != nil {
					d.s.srv.opt.Logf("spice display: %v", err)
					d.ch.conn.Close()
					return
				}
				d.mu.Lock()
				continue
			}
			d.mu.Unlock()
			if wait < 0 {
				<-d.sig
			} else {
				t := time.NewTimer(wait)
				select {
				case <-d.sig:
				case <-t.C:
				}
				t.Stop()
			}
			d.mu.Lock()
		}
		if d.stopped {
			d.mu.Unlock()
			return
		}
		j := d.jobs[0]
		d.jobs = d.jobs[1:]
		d.mu.Unlock()
		var err error
		switch j.kind {
		case jobResize:
			err = d.doResize(j)
		case jobFrame:
			err = d.doFrame(j)
			d.mu.Lock()
			if j.resync {
				d.resyncQueued = false
			}
			d.frameJobs--
			d.mu.Unlock()
			d.maybeReady()
		}
		if err != nil {
			d.s.srv.opt.Logf("spice display: %v", err)
			d.ch.conn.Close()
			return
		}
	}
}

func (d *displayChan) doResize(j *job) error {
	ch := d.ch
	if d.haveSurf {
		if err := ch.send(spice.MsgDisplaySurfaceDestroy, spice.EncodeSurfaceDestroy(0)); err != nil {
			return err
		}
	}
	d.haveSurf = true
	if err := ch.send(spice.MsgDisplaySurfaceCreate, spice.SurfaceCreate{SurfaceID: 0, Width: uint32(j.w), Height: uint32(j.h),
		Format: spice.SurfaceFmt32_xRGB, Flags: spice.SurfaceFlagPrimary}.Encode()); err != nil {
		return err
	}
	if spice.HasCap(d.ch.clientCaps, spice.DisplayCapMonitorsConfig) {
		mc := spice.MonitorsConfig{MaxAllowed: 1, Heads: []spice.MonitorHead{{MonitorID: 0, SurfaceID: 0, Width: uint32(j.w), Height: uint32(j.h)}}}
		if err := ch.send(spice.MsgDisplayMonitorsConfig, mc.Encode()); err != nil {
			return err
		}
	}
	return ch.send(spice.MsgDisplayMark, nil)
}

const maxBandRows = 256

// sendBands sends the BGRX pixels pix of rectangle r as DRAW_COPY messages of at most maxBandRows rows, LZ4 when that is
// smaller, raw otherwise. refine marks the images as the exact picture of an area that was sent as JPEG. It returns the
// bytes of the messages.
func (d *displayChan) sendBands(r compositor.Rect, pix []byte, refine bool) (int, error) {
	srv := d.s.srv
	d.mu.Lock()
	useLZ4 := d.lz4 && !d.prefOff
	d.mu.Unlock()
	w := r.W()
	total := 0
	for y := 0; y < r.H(); y += maxBandRows {
		rows := min(maxBandRows, r.H()-y)
		band := pix[y*w*4 : (y+rows)*w*4]
		d.imageID++
		img := &spice.Image{ID: d.imageID, Width: uint32(w), Height: uint32(rows)}
		sent := false
		if useLZ4 {
			encode := srv.opt.Encoder
			if encode == nil {
				encode = spice.EncodeLZ4Image
			}
			enc := encode(band, spice.BitmapFmt32Bit)
			if len(enc) < len(band) {
				img.Type, img.Data = spice.ImageLZ4, enc
				if refine {
					img.Flags |= spice.ImageFlagRefine
				}
				sent = true
			}
		}
		if !sent {
			img.Type, img.Format, img.BFlags, img.Stride, img.Data = spice.ImageBitmap, spice.BitmapFmt32Bit, spice.BitmapTopDown, uint32(w*4), band
		}
		msg := spice.DrawCopy{
			Base:  spice.DrawBase{SurfaceID: 0, Box: spice.Rect{Top: int32(r.Y0 + y), Left: int32(r.X0), Bottom: int32(r.Y0 + y + rows), Right: int32(r.X1)}},
			Image: img, SrcArea: spice.Rect{Top: 0, Left: 0, Bottom: int32(rows), Right: int32(w)}, Rop: spice.RopOpPut,
		}
		body := msg.Encode()
		if err := d.ch.sendWindowed(spice.MsgDisplayDrawCopy, body); err != nil {
			return total, err
		}
		srv.draws.Add(1)
		srv.dispBytes.Add(int64(len(body)))
		srv.rawEq.Add(int64(len(band)))
		if refine {
			srv.refineBytes.Add(int64(len(body)))
			srv.refineDraws.Add(1)
		} else {
			srv.exactBytes.Add(int64(len(body)))
		}
		total += len(body)
	}
	return total, nil
}

func (d *displayChan) doFrame(j *job) error {
	srv := d.s.srv
	srv.frames.Add(1)
	var jbuf bytes.Buffer
	for _, jr := range j.rects {
		if jr.lossy {
			if err := d.sendLossy(jr.r, j.w, &jbuf); err != nil {
				return err
			}
			continue
		}
		if _, err := d.sendBands(jr.r, jr.pix, false); err != nil {
			return err
		}
		putBuf(jr.pix)
	}
	return nil
}

// sendLossy sends rectangle r of the picture as one JPEG, or exact when the JPEG would not be much smaller. The pixels
// are the shadow picture's as they are now, which can be newer than the frame that asked for it: the message that
// follows for any later change puts them right, and the refinement ends the lossy state.
func (d *displayChan) sendLossy(r compositor.Rect, w int, jbuf *bytes.Buffer) error {
	srv := d.s.srv
	d.mu.Lock()
	if len(d.ls.shadow) != w*d.curH || r.X1 > w || r.Y1 > d.curH {
		d.mu.Unlock()
		return nil // the picture was resized meanwhile; the resize redraws everything
	}
	p, _ := paramsFor(d.ls.mode)
	if p.quality == 0 {
		p, _ = paramsFor(spice.PictureBalanced)
	}
	rgba := d.ls.readRGBA(w, r)
	d.mu.Unlock()
	t0 := time.Now()
	enc := encodeJPEG(rgba, p.quality, jbuf)
	srv.encNanos.Add(int64(time.Since(t0)))
	if enc == nil {
		d.mu.Lock()
		pix := make([]byte, r.W()*r.H()*4)
		d.ls.readBGRX(pix, w, r)
		d.mu.Unlock()
		_, err := d.sendBands(r, pix, false)
		return err
	}
	d.imageID++
	img := &spice.Image{ID: d.imageID, Type: spice.ImageJPEG, Width: uint32(r.W()), Height: uint32(r.H()), Data: enc}
	msg := spice.DrawCopy{
		Base:  spice.DrawBase{SurfaceID: 0, Box: spice.Rect{Top: int32(r.Y0), Left: int32(r.X0), Bottom: int32(r.Y1), Right: int32(r.X1)}},
		Image: img, SrcArea: spice.Rect{Top: 0, Left: 0, Bottom: int32(r.H()), Right: int32(r.W())}, Rop: spice.RopOpPut,
	}
	body := msg.Encode()
	if err := d.ch.sendWindowed(spice.MsgDisplayDrawCopy, body); err != nil {
		return err
	}
	srv.draws.Add(1)
	srv.dispBytes.Add(int64(len(body)))
	srv.rawEq.Add(int64(r.W() * r.H() * 4))
	srv.lossyBytes.Add(int64(len(body)))
	srv.lossyDraws.Add(1)
	return nil
}

// ---- the Picture setting and the refinement ----

// setPicture applies the viewer's setting. A new setting forgets what was learned about the picture, so that sharp is
// sharp at once and the others start over; resync also sends the whole picture exact.
func (d *displayChan) setPicture(mode uint8, resync bool) {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	changed := mode != d.ls.mode
	d.ls.mode = mode
	if changed || resync {
		d.ls.forget()
	}
	if resync && !d.resyncQueued && d.ready && d.curW > 0 && len(d.ls.shadow) == d.curW*d.curH {
		d.resyncQueued = true
		full := compositor.Rect{X0: 0, Y0: 0, X1: d.curW, Y1: d.curH}
		buf := getBuf(full.W() * full.H() * 4)
		d.ls.readBGRX(buf, d.curW, full)
		d.jobs = append(d.jobs, &job{kind: jobFrame, w: d.curW, h: d.curH, rects: []jobRect{{r: full, pix: buf}}, resync: true})
		d.frameJobs++
	}
	d.mu.Unlock()
	d.kick()
}

// refineDelay is how long an area must have been still before it is sent exact.
func (d *displayChan) refineDelay() time.Duration {
	if p, ok := paramsFor(d.ls.mode); ok {
		return p.refineAfter
	}
	p, _ := paramsFor(spice.PictureBalanced)
	return p.refineAfter
}

// refineWait says how long until a refinement is due: 0 now, -1 never (nothing is waiting), else the time. d.mu is held.
func (d *displayChan) refineWait() time.Duration {
	l := &d.ls
	if len(l.pend) == 0 || d.stopped {
		return -1
	}
	now := l.now()
	due := int64(1<<62 - 1)
	for _, p := range l.pend {
		due = min(due, p.lastNs+int64(d.refineDelay()))
	}
	wait := time.Duration(due - now)
	// the byte budget: tokens fill at refineRate; go on when there is some
	l.refill(now)
	if wait <= 0 && l.tokens <= 0 {
		wait = time.Duration(-l.tokens / refineRate * float64(time.Second))
		if wait <= 0 {
			wait = time.Millisecond
		}
	}
	return max(wait, 0)
}

func (l *lossyState) refill(now int64) {
	if l.tokensAt != 0 {
		l.tokens = min(l.tokens+float64(now-l.tokensAt)/float64(time.Second)*refineRate, refineRate/4)
	} else {
		l.tokens = refineRate / 4
	}
	l.tokensAt = now
}

// refineStep sends one band of the oldest area that is due, exact.
func (d *displayChan) refineStep() error {
	d.mu.Lock()
	l := &d.ls
	now := l.now()
	pick := -1
	for i, p := range l.pend {
		if now-p.lastNs >= int64(d.refineDelay()) && (pick < 0 || p.lastNs < l.pend[pick].lastNs) {
			pick = i
		}
	}
	if pick < 0 || len(d.jobs) > 0 || len(l.shadow) != d.curW*d.curH {
		d.mu.Unlock()
		return nil
	}
	pr := &l.pend[pick]
	w, h := d.curW, d.curH
	band := pr.r.Intersect(compositor.Rect{X0: 0, Y0: 0, X1: w, Y1: h})
	if band.Empty() {
		l.pend = append(l.pend[:pick], l.pend[pick+1:]...)
		d.mu.Unlock()
		return nil
	}
	band.Y1 = min(band.Y1, band.Y0+refineBand)
	pr.r.Y0 = band.Y1
	if pr.r.Empty() || pr.r.Y0 >= pr.r.Y1 {
		l.pend = append(l.pend[:pick], l.pend[pick+1:]...)
	}
	buf := getBuf(band.W() * band.H() * 4)
	l.readBGRX(buf, w, band)
	d.mu.Unlock()
	n, err := d.sendBands(band, buf, true)
	putBuf(buf)
	d.mu.Lock()
	d.ls.tokens -= float64(n)
	d.mu.Unlock()
	return err
}
