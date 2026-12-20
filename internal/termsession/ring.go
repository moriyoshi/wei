package termsession

// ring keeps the most recent output with absolute byte positions: position 0
// is the first byte the shell ever wrote, and a reader that asks for bytes
// that have been pushed out is told how many it missed.
type ring struct {
	buf  []byte
	size int   // how much is kept at least
	end  int64 // position after the last byte
}

func newRing(size int) *ring { return &ring{size: size} }

// start is the position of the oldest byte still kept.
func (r *ring) start() int64 { return r.end - int64(len(r.buf)) }

func (r *ring) write(p []byte) {
	r.end += int64(len(p))
	if len(p) >= r.size {
		r.buf = append(r.buf[:0], p[len(p)-r.size:]...)
		return
	}
	r.buf = append(r.buf, p...)
	// Compact when twice the size is held, so the copy is rare.
	if len(r.buf) > 2*r.size {
		n := copy(r.buf, r.buf[len(r.buf)-r.size:])
		r.buf = r.buf[:n]
	}
}

// read returns up to max bytes from position from. lost is how many bytes
// before the first returned one were gone when it was asked for (0 when the
// reader kept up). The returned slice is a copy.
func (r *ring) read(from int64, max int) (data []byte, lost int64) {
	if from < r.start() {
		lost = r.start() - from
		from = r.start()
	}
	if from > r.end {
		from = r.end
	}
	i := int(from - r.start())
	n := min(len(r.buf)-i, max)
	return append([]byte(nil), r.buf[i:i+n]...), lost
}
