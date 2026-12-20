package compositor

import (
	"bytes"
	"fmt"
	"syscall"
	"unsafe"

	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

// Limits on what a client can make us map or allocate.
const (
	maxPoolSize       = 1 << 30 // one pool
	maxPoolBytes      = 2 << 30 // all pools of one client (virtual; copied on commit only)
	maxBufferDim      = 16384
	maxSurfacePixels  = 8192 * 8192 / 2 // per surface store (128 MiB)
	maxSurfaceBytesPC = 1 << 30         // per client
)

type shmImpl struct {
	wl.WlShmBase
	c *Compositor
}

type shmPool struct {
	c      *Compositor
	cl     *wl.Client
	fd     int
	data   []byte
	size   int
	refs   int
	closed bool
}

func (s *shmImpl) CreatePool(self *wl.Resource, id *wl.Resource, fd int, size int32) {
	cl := self.Client
	st := cs(cl)
	if size <= 0 || size > maxPoolSize || st.poolBytes+int64(size) > maxPoolBytes {
		syscall.Close(fd)
		self.PostError(wl.WlShm_Error_InvalidStride, "bad pool size %d", size)
		return
	}
	var fs syscall.Stat_t
	if err := syscall.Fstat(fd, &fs); err != nil || fs.Size < int64(size) || fs.Mode&syscall.S_IFMT != syscall.S_IFREG {
		// Files smaller than the claimed size would SIGBUS later; refuse now.
		// (A file can still shrink afterwards: copies are guarded, see copyOut.)
		syscall.Close(fd)
		self.PostError(wl.WlShm_Error_InvalidFd, "pool file is not a regular file of at least %d bytes", size)
		return
	}
	data, err := syscall.Mmap(fd, 0, int(size), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		syscall.Close(fd)
		self.PostError(wl.WlShm_Error_InvalidFd, "mmap: %v", err)
		return
	}
	p := &shmPool{c: s.c, cl: cl, fd: fd, data: data, size: int(size), refs: 1}
	st.poolBytes += int64(size)
	id.Impl = &poolImpl{p: p}
	id.OnDestroy = func() { p.unref() }
}

func (p *shmPool) unref() {
	p.refs--
	if p.refs > 0 {
		return
	}
	if p.data != nil {
		_ = syscall.Munmap(p.data)
		p.data = nil
		cs(p.cl).poolBytes -= int64(p.size)
	}
	if !p.closed {
		syscall.Close(p.fd)
		p.closed = true
	}
}

type poolImpl struct {
	wl.WlShmPoolBase
	p *shmPool
}

func (pi *poolImpl) Resize(self *wl.Resource, size int32) {
	p := pi.p
	if int(size) < p.size {
		self.PostError(wl.WlShm_Error_InvalidStride, "pool shrunk")
		return
	}
	st := cs(p.cl)
	if size > maxPoolSize || st.poolBytes+int64(int(size)-p.size) > maxPoolBytes {
		self.PostError(wl.WlShm_Error_InvalidStride, "pool too big")
		return
	}
	if int(size) == p.size {
		return
	}
	var fs syscall.Stat_t
	if err := syscall.Fstat(p.fd, &fs); err != nil || fs.Size < int64(size) {
		self.PostError(wl.WlShm_Error_InvalidFd, "pool file too small for resize")
		return
	}
	data, err := syscall.Mmap(p.fd, 0, int(size), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		self.PostError(wl.WlShm_Error_InvalidFd, "mmap: %v", err)
		return
	}
	_ = syscall.Munmap(p.data)
	st.poolBytes += int64(int(size) - p.size)
	p.data, p.size = data, int(size)
}

func (pi *poolImpl) CreateBuffer(self *wl.Resource, id *wl.Resource, offset, width, height, stride int32, format uint32) {
	p := pi.p
	if format != wl.WlShm_Format_Argb8888 && format != wl.WlShm_Format_Xrgb8888 {
		self.PostError(wl.WlShm_Error_InvalidFormat, "unsupported format %#x", format)
		return
	}
	if width <= 0 || height <= 0 || width > maxBufferDim || height > maxBufferDim || offset < 0 ||
		stride < width*4 || int64(width)*int64(height) > maxSurfacePixels {
		self.PostError(wl.WlShm_Error_InvalidStride, "bad buffer geometry %dx%d stride %d offset %d", width, height, stride, offset)
		return
	}
	end := int64(offset) + int64(stride)*int64(height-1) + int64(width)*4
	if end > int64(p.size) {
		self.PostError(wl.WlShm_Error_InvalidStride, "buffer exceeds pool")
		return
	}
	b := &Buffer{res: id, pool: p, offset: int(offset), w: int(width), h: int(height), stride: int(stride), opaque: format == wl.WlShm_Format_Xrgb8888}
	p.refs++
	id.Impl = &bufferImpl{b: b}
	id.OnDestroy = func() { b.dead = true; p.unref() }
}

// Buffer is a wl_buffer: shm or a single pixel.
type Buffer struct {
	res    *wl.Resource
	pool   *shmPool
	offset int
	w, h   int
	stride int
	opaque bool
	solid  bool
	color  uint32 // premultiplied ARGB when solid
	dead   bool
}

type bufferImpl struct {
	wl.WlBufferBase
	b *Buffer
}

var errFault = fmt.Errorf("shm file shrank or faulted")

// copyOut copies rows of rectangle r (buffer pixels) into dst, a w*h store
// with the same stride/4 layout. A client may truncate the file at any time;
// then reading the mapping raises SIGBUS, which the runtime turns into a
// panic on this goroutine (Run enables debug.SetPanicOnFault); we recover and
// report errFault so the caller can disconnect the client.
func (b *Buffer) copyOut(dst []uint32, r Rect) (err error) {
	defer func() {
		if x := recover(); x != nil {
			err = fmt.Errorf("%w: %v", errFault, x)
		}
	}()
	if b.solid {
		for i := range dst {
			dst[i] = b.color
		}
		return nil
	}
	p := b.pool
	if p.data == nil {
		return errFault
	}
	// Cheap pre-check, so the usual shrink is caught without a fault.
	var fs syscall.Stat_t
	if !testSkipSizeCheck && (syscall.Fstat(p.fd, &fs) != nil || fs.Size < int64(p.size)) {
		return errFault
	}
	r = r.Intersect(Rect{0, 0, b.w, b.h})
	if r.Empty() {
		return nil
	}
	db := unsafe.Slice((*byte)(unsafe.Pointer(&dst[0])), len(dst)*4)
	n := r.W() * 4
	for y := r.Y0; y < r.Y1; y++ {
		so := b.offset + y*b.stride + r.X0*4
		do := (y*b.w + r.X0) * 4
		if so < 0 || so+n > len(p.data) || do+n > len(db) {
			return fmt.Errorf("buffer out of bounds")
		}
		copy(db[do:do+n], p.data[so:so+n])
	}
	return nil
}

// ---- wp_single_pixel_buffer ----

type singlePixelMgrImpl struct {
	wl.WpSinglePixelBufferManagerV1Base
	c *Compositor
}

func (s *singlePixelMgrImpl) CreateU32RgbaBuffer(self *wl.Resource, id *wl.Resource, r, g, b, a uint32) {
	// components are 32-bit fractions of 1.0; premultiply into 8-bit ARGB
	cv := func(v uint32) uint32 { return v >> 24 }
	A := cv(a)
	pm := func(v uint32) uint32 { return uint32(uint64(cv(v)) * uint64(A) / 255) }
	buf := &Buffer{res: id, w: 1, h: 1, solid: true, color: A<<24 | pm(r)<<16 | pm(g)<<8 | pm(b), opaque: A == 255}
	id.Impl = &bufferImpl{b: buf}
	id.OnDestroy = func() { buf.dead = true }
}

// minTrimArea is the smallest damage rectangle worth comparing.
const minTrimArea = 4096

// diffTrim shrinks r (buffer pixels) to the bounding box of the pixels that
// really differ from the stored copy old. Clients often report a whole
// window as damaged for a small change; trimming here saves composition,
// encoding and bytes on the wire. It reads the client's memory, so it is
// guarded like copyOut.
func (b *Buffer) diffTrim(old []uint32, r Rect) (out Rect, err error) {
	defer func() {
		if x := recover(); x != nil {
			err = fmt.Errorf("%w: %v", errFault, x)
		}
	}()
	r = r.Intersect(Rect{0, 0, b.w, b.h})
	if b.solid || r.Area() < minTrimArea || b.pool == nil || b.pool.data == nil || len(old) < b.w*b.h {
		return r, nil
	}
	p := b.pool
	var fs syscall.Stat_t
	if syscall.Fstat(p.fd, &fs) != nil || fs.Size < int64(p.size) {
		return r, errFault
	}
	ob := unsafe.Slice((*byte)(unsafe.Pointer(&old[0])), len(old)*4)
	n := r.W() * 4
	minX, maxX := r.X1, r.X0
	minY, maxY := r.Y1, r.Y0
	for y := r.Y0; y < r.Y1; y++ {
		so := b.offset + y*b.stride + r.X0*4
		do := (y*b.w + r.X0) * 4
		if so < 0 || so+n > len(p.data) || do+n > len(ob) {
			return r, fmt.Errorf("buffer out of bounds")
		}
		a, o := p.data[so:so+n], ob[do:do+n]
		if bytes.Equal(a, o) {
			continue
		}
		f := 0
		for a[f] == o[f] {
			f++
		}
		l := n - 1
		for a[l] == o[l] {
			l--
		}
		if y < minY {
			minY = y
		}
		maxY = y + 1
		minX = min(minX, r.X0+f/4)
		maxX = max(maxX, r.X0+l/4+1)
	}
	if maxY <= minY {
		return Rect{}, nil
	}
	return Rect{minX, minY, maxX, maxY}, nil
}

// testSkipSizeCheck lets a test reach the real fault path.
var testSkipSizeCheck bool
