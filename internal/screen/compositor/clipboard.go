package compositor

import (
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

const maxClipboard = MaxClipboard

// MaxClipboard is the most clipboard text that crosses the viewer link.
const MaxClipboard = 1 << 20

// selSource is a clipboard (or primary selection) owner: a client's data
// source, or the host side (text set through ClipboardSet).
type selSource struct {
	res   *wl.Resource // nil for the host
	cl    *wl.Client
	mimes []string
	host  []byte
	// fetch, when set, produces the data when an application asks for it (the
	// viewer's clipboard is only read at paste time).
	fetch   func() ([]byte, error)
	owner   any        // who offered a host selection (ClipboardOffer)
	person  bool       // a person's computer offered it, through the viewer's clipboard sharing
	actions uint32     // dnd actions the source allows
	drag    *dragState // the drag this source started
	primary bool
}

func (s *selSource) hasMime(m string) bool {
	for _, x := range s.mimes {
		if x == m {
			return true
		}
	}
	return false
}

// send asks the owner to write the data for mime into fd (we close fd).
func (s *selSource) send(mime string, fd int) {
	if !s.hasMime(mime) {
		syscall.Close(fd)
		return
	}
	if s.res == nil {
		data, fetch := s.host, s.fetch
		go func() {
			f := os.NewFile(uintptr(fd), "clip")
			defer f.Close()
			if fetch != nil {
				var err error
				if data, err = fetch(); err != nil || len(data) > maxClipboard {
					return // closing the pipe without data tells the application there is none
				}
			}
			_ = f.SetWriteDeadline(time.Now().Add(5 * time.Second))
			_, _ = f.Write(data)
		}()
		return
	}
	if s.res.Dead() {
		syscall.Close(fd)
		return
	}
	if s.primary {
		wl.ZwpPrimarySelectionSourceV1Send(s.res, mime, fd)
	} else {
		wl.WlDataSourceSend(s.res, mime, fd)
	}
}

func (s *selSource) cancel() {
	if s.res == nil || s.res.Dead() {
		return
	}
	if s.primary {
		wl.ZwpPrimarySelectionSourceV1Cancelled(s.res)
	} else {
		wl.WlDataSourceCancelled(s.res)
	}
}

// ---- wl_data_device_manager ----

type ddmImpl struct {
	wl.WlDataDeviceManagerBase
	c *Compositor
}

type dataSourceImpl struct {
	wl.WlDataSourceBase
	src *selSource
	c   *Compositor
}

func (d *ddmImpl) CreateDataSource(self *wl.Resource, id *wl.Resource) {
	id.Impl = &dataSourceImpl{src: &selSource{res: id, cl: self.Client}, c: d.c}
}

func (d *dataSourceImpl) SetActions(self *wl.Resource, actions uint32) {
	if actions&^dndAll != 0 {
		self.PostError(wl.WlDataSource_Error_InvalidActionMask, "bad action mask")
		return
	}
	d.src.actions = actions
}

func (d *dataSourceImpl) Destroy(self *wl.Resource) {
	if dr := d.src.drag; dr != nil {
		dr.sourceGone()
	}
}

func (d *dataSourceImpl) Offer(self *wl.Resource, mime string) {
	if len(d.src.mimes) < 64 && len(mime) < 256 {
		d.src.mimes = append(d.src.mimes, mime)
	}
}

type dataDeviceImpl struct {
	wl.WlDataDeviceBase
	c *Compositor
}

func (d *ddmImpl) GetDataDevice(self *wl.Resource, id *wl.Resource, seat *wl.Resource) {
	st := cs(self.Client)
	st.dataDevs = append(st.dataDevs, id)
	id.Impl = &dataDeviceImpl{c: d.c}
	id.OnDestroy = func() { st.dataDevs = removeRes(st.dataDevs, id) }
	if f := d.c.seat.kfocus; f != nil && f.cl == self.Client {
		d.c.seat.sendSelectionDev(id, d.c.seat.sel, false)
	}
}

func (d *dataDeviceImpl) SetSelection(self *wl.Resource, source *wl.Resource, serial uint32) {
	var src *selSource
	if source != nil {
		if ds, ok := source.Impl.(*dataSourceImpl); ok {
			src = ds.src
		}
	}
	d.c.seat.setSelection(self.Client, src, false)
}

type dataOfferImpl struct {
	wl.WlDataOfferBase
	src  *selSource
	drag *dragState // set for the offers of a drag
	res  *wl.Resource
}

func (o *dataOfferImpl) Receive(self *wl.Resource, mime string, fd int) {
	if o.src == nil {
		syscall.Close(fd)
		return
	}
	o.src.send(mime, fd)
}

func (o *dataOfferImpl) Accept(self *wl.Resource, serial uint32, mime string) {
	d := o.drag
	if d == nil || d.cur != o || d.dropped {
		return
	}
	if mime != "" && (d.src == nil || !d.src.hasMime(mime)) {
		mime = "" // a type the source does not offer is no acceptance
	}
	d.mime = mime
	if d.src != nil && d.src.res != nil && !d.src.res.Dead() {
		if mime == "" {
			wl.WlDataSourceTargetNone(d.src.res)
		} else {
			wl.WlDataSourceTarget(d.src.res, mime)
		}
	}
}

func (o *dataOfferImpl) SetActions(self *wl.Resource, actions, preferred uint32) {
	d := o.drag
	if d == nil {
		self.PostError(wl.WlDataOffer_Error_InvalidOffer, "not an offer of a drag")
		return
	}
	if actions&^dndAll != 0 {
		self.PostError(wl.WlDataOffer_Error_InvalidActionMask, "bad action mask")
		return
	}
	if preferred != 0 && (preferred&(preferred-1) != 0 || preferred&actions == 0) {
		self.PostError(wl.WlDataOffer_Error_InvalidAction, "bad preferred action")
		return
	}
	d.choose(o, actions, preferred)
}

func (o *dataOfferImpl) Finish(self *wl.Resource) {
	if o.drag == nil {
		self.PostError(wl.WlDataOffer_Error_InvalidFinish, "not an offer of a drag")
		return
	}
	o.drag.finish(o, self)
}

func (s *Seat) setSelection(cl *wl.Client, src *selSource, primary bool) {
	// only the client with keyboard focus may set it (or the host with cl == nil)
	if cl != nil && (s.kfocus == nil || s.kfocus.cl != cl) && src != nil {
		src.cancel()
		return
	}
	old := &s.sel
	if primary {
		old = &s.prim
	}
	if *old != nil && *old != src {
		(*old).cancel()
	}
	*old = src
	s.broadcastSelection(primary)
	if cl != nil && s.c.clipHook != nil {
		offered := false
		if src != nil {
			for _, m := range hostTextMimes {
				if src.hasMime(m) {
					offered = true
				}
			}
		}
		s.c.clipHook(ClipboardEvent{Primary: primary, HasText: offered})
	}
}

func (s *Seat) broadcastSelection(primary bool) {
	if s.kfocus != nil {
		s.sendSelectionTo(s.kfocus.cl, primary)
	}
}

func (s *Seat) sendSelectionTo(cl *wl.Client, primary bool) {
	st := cs(cl)
	devs := st.dataDevs
	src := s.sel
	if primary {
		devs, src = st.primDevs, s.prim
	}
	for _, d := range devs {
		s.sendSelectionDev(d, src, primary)
	}
}

func (s *Seat) sendSelectionDev(dev *wl.Resource, src *selSource, primary bool) {
	if src == nil || len(src.mimes) == 0 {
		if primary {
			wl.ZwpPrimarySelectionDeviceV1Selection(dev, nil)
		} else {
			wl.WlDataDeviceSelection(dev, nil)
		}
		return
	}
	cl := dev.Client
	if primary {
		off := cl.NewServerResource("zwp_primary_selection_offer_v1", dev.Version)
		off.Impl = &primOfferImpl{src: src}
		wl.ZwpPrimarySelectionDeviceV1DataOffer(dev, off)
		for _, m := range src.mimes {
			wl.ZwpPrimarySelectionOfferV1Offer(off, m)
		}
		wl.ZwpPrimarySelectionDeviceV1Selection(dev, off)
		return
	}
	off := cl.NewServerResource("wl_data_offer", dev.Version)
	off.Impl = &dataOfferImpl{src: src, res: off}
	wl.WlDataDeviceDataOffer(dev, off)
	for _, m := range src.mimes {
		wl.WlDataOfferOffer(off, m)
	}
	wl.WlDataDeviceSelection(dev, off)
}

// ---- primary selection ----

type primMgrImpl struct {
	wl.ZwpPrimarySelectionDeviceManagerV1Base
	c *Compositor
}

type primSourceImpl struct {
	wl.ZwpPrimarySelectionSourceV1Base
	src *selSource
}

func (p *primMgrImpl) CreateSource(self *wl.Resource, id *wl.Resource) {
	id.Impl = &primSourceImpl{src: &selSource{res: id, cl: self.Client, primary: true}}
}

func (p *primSourceImpl) Offer(self *wl.Resource, mime string) {
	if len(p.src.mimes) < 64 && len(mime) < 256 {
		p.src.mimes = append(p.src.mimes, mime)
	}
}

type primDeviceImpl struct {
	wl.ZwpPrimarySelectionDeviceV1Base
	c *Compositor
}

func (p *primMgrImpl) GetDevice(self *wl.Resource, id *wl.Resource, seat *wl.Resource) {
	st := cs(self.Client)
	st.primDevs = append(st.primDevs, id)
	id.Impl = &primDeviceImpl{c: p.c}
	id.OnDestroy = func() { st.primDevs = removeRes(st.primDevs, id) }
	if f := p.c.seat.kfocus; f != nil && f.cl == self.Client {
		p.c.seat.sendSelectionDev(id, p.c.seat.prim, true)
	}
}

func (p *primDeviceImpl) SetSelection(self *wl.Resource, source *wl.Resource, serial uint32) {
	var src *selSource
	if source != nil {
		if ps, ok := source.Impl.(*primSourceImpl); ok {
			src = ps.src
		}
	}
	p.c.seat.setSelection(self.Client, src, true)
}

type primOfferImpl struct {
	wl.ZwpPrimarySelectionOfferV1Base
	src *selSource
}

func (o *primOfferImpl) Receive(self *wl.Resource, mime string, fd int) { o.src.send(mime, fd) }

// ---- host clipboard API ----

var hostTextMimes = []string{"text/plain;charset=utf-8", "text/plain", "UTF8_STRING", "STRING", "TEXT"}

// ClipboardSet makes text the clipboard contents (the viewer copied it).
func (c *Compositor) ClipboardSet(text string) {
	if len(text) > maxClipboard {
		text = text[:maxClipboard]
	}
	c.Post(func() {
		c.seat.setSelection(nil, &selSource{mimes: hostTextMimes, host: []byte(text)}, false)
	})
}

// ErrNoClipboard means nothing text-like is on the clipboard.
var ErrNoClipboard = errors.New("no text on the clipboard")

// ClipboardGet reads the current clipboard text from its owner, with a limit
// on size and time. The owner is an untrusted guest program. It is what the
// viewer is given when a person pastes: text that a program marked as private
// is a person's own business, so it is passed on.
func (c *Compositor) ClipboardGet(primary bool) (string, error) {
	l, err := c.look(primary, MaxClipboard, false)
	switch {
	case err != nil:
		return "", err
	case l.Found == ClipFoundText && !l.Unbounded:
		return l.Text, nil
	case l.Found == ClipFoundText:
		return "", errors.New("the clipboard text is too large")
	case l.Found == ClipFoundEmpty || l.Found == ClipFoundPicture || l.Found == ClipFoundFiles || l.Found == ClipFoundOther:
		return "", ErrNoClipboard
	}
	return "", errors.New("the clipboard owner gave no text: " + l.Found)
}

// ClipboardEvent says a guest program took or dropped the clipboard.
type ClipboardEvent struct {
	Primary bool
	HasText bool // the new owner offers text
}

// OnClipboard sets f to be called, on the compositor goroutine and so without
// blocking, when a guest program changes the clipboard. Changes made through
// ClipboardSet and ClipboardOffer are not reported.
func (c *Compositor) OnClipboard(f func(ClipboardEvent)) { c.Post(func() { c.clipHook = f }) }

// ClipboardOffer makes the clipboard the viewer's, without its data: fetch is
// called when a program pastes. Offering is what the viewer announced; the
// text is only read from the viewer when somebody asks for it.
func (c *Compositor) ClipboardOffer(owner any, fetch func() ([]byte, error)) {
	c.Post(func() {
		if c.clipBarred() {
			return // an AI client holds the screen: a person's text does not get onto it
		}
		c.seat.setSelection(nil, &selSource{mimes: hostTextMimes, fetch: fetch, owner: owner, person: true}, false)
	})
}

// ClipboardRelease drops the clipboard if owner offered it. A viewer that was
// replaced cannot take away what its successor offered.
func (c *Compositor) ClipboardRelease(owner any) {
	c.Post(func() {
		if s := c.seat.sel; s != nil && s.res == nil && s.owner == owner {
			c.seat.setSelection(nil, nil, false)
		}
	})
}

// ---- the clipboard of an AI client ----

// clipBarred says whether a bar (ClipboardGuard) is on. Compositor goroutine.
func (c *Compositor) clipBarred() bool {
	return !c.clipBar.IsZero() && time.Now().Before(c.clipBar)
}

// ClipboardGuard is what keeps a person's text away from an AI client. With
// bar, it removes what a person's computer put on the clipboard (through the
// viewer's clipboard sharing), whether the viewer is still there or not, from
// both selections, and refuses new offers of that kind until lease has passed
// (a later call renews it). Without bar it lifts the bar. It reports whether
// a person's text was removed. What a program has copied for itself is the
// program's own, and stays.
func (c *Compositor) ClipboardGuard(bar bool, lease time.Duration) (cleared bool, err error) {
	if !c.Do(func() {
		if !bar {
			c.clipBar = time.Time{}
			return
		}
		c.clipBar = time.Now().Add(lease)
		if s := c.seat.sel; s != nil && s.person {
			c.seat.setSelection(nil, nil, false)
			cleared = true
		}
		if s := c.seat.prim; s != nil && s.person {
			c.seat.setSelection(nil, nil, true)
			cleared = true
		}
	}) {
		return false, ErrEnded
	}
	return cleared, nil
}

// ClipboardPut makes text what the selection holds, in place of whatever was
// there. It stays until something replaces it. The viewer is not told: it was
// not asked for.
func (c *Compositor) ClipboardPut(text string, primary bool) error {
	if !c.Do(func() {
		c.seat.setSelection(nil, &selSource{mimes: hostTextMimes, host: []byte(text), primary: primary}, primary)
	}) {
		return ErrEnded
	}
	return nil
}

// ClipboardDrop empties the selection.
func (c *Compositor) ClipboardDrop(primary bool) error {
	if !c.Do(func() { c.seat.setSelection(nil, nil, primary) }) {
		return ErrEnded
	}
	return nil
}

// What a ClipboardLook found.
const (
	ClipFoundText    = "text"
	ClipFoundEmpty   = "empty"
	ClipFoundPicture = "picture"
	ClipFoundFiles   = "files"
	ClipFoundOther   = "other"
	ClipFoundPrivate = "private"
	ClipFoundNoReply = "no_reply"
	ClipFoundGone    = "gone"
	ClipFoundBadText = "bad_text"
)

// passwordHint is the type a password manager adds to what it copies.
const passwordHint = "x-kde-passwordManagerHint"

// ClipLook is the answer of ClipboardLook.
type ClipLook struct {
	Found string
	// Text is at most the max asked for, cut at a character; Size is the
	// whole size when the owner sent no more than MaxClipboard bytes, and
	// Unbounded says it sent more (Size is then 0).
	Text      string
	Size      int
	Cut       bool
	Unbounded bool
}

// clipLookWait is how long the owner has to send its text.
var clipLookWait = 3 * time.Second

// ClipboardLook reads the text on the selection from its owner, a program that
// we don't trust: it may send nothing, endless data, or what is not text, and
// the read ends after clipLookWait. max is how much of the text is wanted. A
// selection that a program marked as private is not read.
// When the desktop has ended it says ErrEnded, never "empty".
func (c *Compositor) ClipboardLook(primary bool, max int) (ClipLook, error) {
	return c.look(primary, max, true)
}

func (c *Compositor) look(primary bool, max int, honourPrivate bool) (ClipLook, error) {
	if max <= 0 || max > MaxClipboard {
		max = MaxClipboard
	}
	type pick struct {
		look ClipLook
		fd   int
	}
	ch := make(chan pick, 1)
	c.Post(func() {
		src := c.seat.sel
		if primary {
			src = c.seat.prim
		}
		switch {
		case src == nil || len(src.mimes) == 0:
			ch <- pick{ClipLook{Found: ClipFoundEmpty}, -1}
			return
		case src.res != nil && src.res.Dead():
			ch <- pick{ClipLook{Found: ClipFoundGone}, -1}
			return
		case honourPrivate && src.hasMime(passwordHint):
			ch <- pick{ClipLook{Found: ClipFoundPrivate}, -1}
			return
		}
		mime := ""
		for _, m := range hostTextMimes {
			if src.hasMime(m) {
				mime = m
				break
			}
		}
		if mime == "" {
			for _, m := range src.mimes {
				if strings.HasPrefix(m, "text/plain") {
					mime = m
					break
				}
			}
		}
		if mime == "" {
			found := ClipFoundOther
			for _, m := range src.mimes {
				switch {
				case strings.HasPrefix(m, "image/"):
					found = ClipFoundPicture
				case m == "text/uri-list" || m == "x-special/gnome-copied-files":
					if found != ClipFoundPicture {
						found = ClipFoundFiles
					}
				}
			}
			ch <- pick{ClipLook{Found: found}, -1}
			return
		}
		var p [2]int
		if err := syscall.Pipe2(p[:], syscall.O_CLOEXEC); err != nil {
			ch <- pick{ClipLook{Found: ClipFoundNoReply}, -1}
			return
		}
		// Our end does not block, so that the deadline of the read works (a blocking
		// descriptor has no deadline). The owner's end stays as it is: it is the
		// owner's to write to.
		if err := syscall.SetNonblock(p[0], true); err != nil {
			syscall.Close(p[0])
			syscall.Close(p[1])
			ch <- pick{ClipLook{Found: ClipFoundNoReply}, -1}
			return
		}
		src.send(mime, p[1]) // closes p[1]
		ch <- pick{ClipLook{}, p[0]}
	})
	var pk pick
	select {
	case pk = <-ch:
	case <-c.stopped:
		select {
		case pk = <-ch: // answered before the loop ended
		default:
			return ClipLook{}, ErrEnded
		}
	}
	if pk.fd < 0 {
		return pk.look, nil
	}
	f := os.NewFile(uintptr(pk.fd), "clip-look")
	defer f.Close()
	deadline := time.Now().Add(clipLookWait)
	_ = f.SetReadDeadline(deadline)
	b, err := io.ReadAll(io.LimitReader(f, MaxClipboard+1))
	over := len(b) > MaxClipboard
	if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		// the owner closed or broke the pipe early: what came is all there is
		err = nil
	}
	if err != nil || (len(b) == 0 && time.Now().After(deadline)) {
		return ClipLook{Found: ClipFoundNoReply}, nil
	}
	if len(b) == 0 {
		return ClipLook{Found: ClipFoundEmpty}, nil
	}
	if over {
		b = b[:MaxClipboard]
	}
	b = cutUTF8(b, over) // a partial character at the end of an endless text is not an error
	if !utf8.Valid(b) {
		return ClipLook{Found: ClipFoundBadText}, nil
	}
	out := ClipLook{Found: ClipFoundText, Size: len(b), Unbounded: over}
	if over {
		out.Size = 0
	}
	if len(b) > max {
		b = cutUTF8(b[:max], true)
		out.Cut = true
	}
	out.Text = string(b)
	return out, nil
}

// cutUTF8 drops an incomplete character from the end of b when partial says b
// may have been cut in the middle of one.
func cutUTF8(b []byte, partial bool) []byte {
	if !partial {
		return b
	}
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return b[:i]
			}
			break
		}
	}
	return b
}
