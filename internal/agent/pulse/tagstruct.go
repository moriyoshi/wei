package pulse

import (
	"encoding/binary"
	"errors"
	"strings"
)

var errTag = errors.New("pulse: malformed tagstruct")

// sampleSpec is pa_sample_spec.
type sampleSpec struct {
	Format   uint8
	Channels uint8
	Rate     uint32
}

// formatInfo is pa_format_info, of which only the encoding matters here.
type formatInfo struct {
	Encoding uint8
	Props    map[string]string
}

// tagReader reads a tagstruct. It never reads past the end of its data and never allocates more than the data holds: the first
// failure sticks in err, and every read after it returns a zero value.
type tagReader struct {
	b   []byte
	i   int
	err error
}

func newReader(b []byte) *tagReader { return &tagReader{b: b} }

func (r *tagReader) fail() { r.err = errTag }

func (r *tagReader) eof() bool { return r.i >= len(r.b) }

// done says whether everything was read without a failure.
func (r *tagReader) done() bool { return r.err == nil && r.eof() }

func (r *tagReader) take(n int) []byte {
	if r.err != nil || n < 0 || len(r.b)-r.i < n {
		r.fail()
		return nil
	}
	v := r.b[r.i : r.i+n]
	r.i += n
	return v
}

func (r *tagReader) tag(t byte) bool {
	v := r.take(1)
	if v == nil {
		return false
	}
	if v[0] != t {
		r.fail()
		return false
	}
	return true
}

func (r *tagReader) rawU32() uint32 {
	v := r.take(4)
	if v == nil {
		return 0
	}
	return binary.BigEndian.Uint32(v)
}

func (r *tagReader) rawU8() uint8 {
	v := r.take(1)
	if v == nil {
		return 0
	}
	return v[0]
}

func (r *tagReader) u32() uint32 {
	if !r.tag(tagU32) {
		return 0
	}
	return r.rawU32()
}

func (r *tagReader) u8() uint8 {
	if !r.tag(tagU8) {
		return 0
	}
	return r.rawU8()
}

func (r *tagReader) rawU64() uint64 {
	hi := r.rawU32()
	lo := r.rawU32()
	return uint64(hi)<<32 | uint64(lo)
}

func (r *tagReader) u64() uint64 {
	if !r.tag(tagU64) {
		return 0
	}
	return r.rawU64()
}

func (r *tagReader) usec() uint64 {
	if !r.tag(tagUsec) {
		return 0
	}
	return r.rawU64()
}

func (r *tagReader) s64() int64 {
	if !r.tag(tagS64) {
		return 0
	}
	return int64(r.rawU64())
}

func (r *tagReader) boolean() bool {
	v := r.take(1)
	if v == nil {
		return false
	}
	switch v[0] {
	case tagBoolTrue:
		return true
	case tagBoolFalse:
		return false
	}
	r.fail()
	return false
}

// str reads a string or a null string (ok false for the null).
func (r *tagReader) str() (s string, ok bool) {
	if r.err != nil || r.i >= len(r.b) {
		r.fail()
		return "", false
	}
	if r.b[r.i] == tagStringNull {
		r.i++
		return "", false
	}
	if !r.tag(tagString) {
		return "", false
	}
	rest := r.b[r.i:]
	n := 0
	for n < len(rest) && rest[n] != 0 {
		n++
	}
	if n == len(rest) {
		r.fail()
		return "", false
	}
	s = string(rest[:n])
	r.i += n + 1
	return s, true
}

func (r *tagReader) arbitrary() []byte {
	if !r.tag(tagArbitrary) {
		return nil
	}
	n := r.rawU32()
	if r.err != nil {
		return nil
	}
	if n > maxTagSize {
		r.fail()
		return nil
	}
	return r.take(int(n))
}

func (r *tagReader) sampleSpec() sampleSpec {
	var s sampleSpec
	if !r.tag(tagSampleSpec) {
		return s
	}
	s.Format = r.rawU8()
	s.Channels = r.rawU8()
	s.Rate = r.rawU32()
	return s
}

func (r *tagReader) timeval() (sec, usec uint32) {
	if !r.tag(tagTimeval) {
		return 0, 0
	}
	return r.rawU32(), r.rawU32()
}

func (r *tagReader) channelMap() []uint8 {
	if !r.tag(tagChannelMap) {
		return nil
	}
	n := int(r.rawU8())
	if n > maxChannelMap {
		r.fail()
		return nil
	}
	v := r.take(n)
	if v == nil && n > 0 {
		return nil
	}
	return append([]uint8(nil), v...)
}

func (r *tagReader) cvolume() []uint32 {
	if !r.tag(tagCVolume) {
		return nil
	}
	n := int(r.rawU8())
	if n > maxChannels {
		r.fail()
		return nil
	}
	out := make([]uint32, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, r.rawU32())
	}
	if r.err != nil {
		return nil
	}
	return out
}

func (r *tagReader) volume() uint32 {
	if !r.tag(tagVolume) {
		return 0
	}
	return r.rawU32()
}

// proplist reads a property list and returns its text properties (values that end in a NUL, at most maxProps of them, the first
// maxPropValKeep bytes of each); the rest is read and dropped. Keys are checked as PulseAudio checks them: ASCII, no controls.
func (r *tagReader) proplist() map[string]string {
	if !r.tag(tagProplist) {
		return nil
	}
	out := map[string]string{}
	for {
		k, ok := r.str()
		if r.err != nil {
			return nil
		}
		if !ok {
			return out
		}
		if k == "" || len(k) > maxPropKeyLen || !validKey(k) {
			r.fail()
			return nil
		}
		n := r.u32()
		v := r.arbitrary()
		if r.err != nil || uint32(len(v)) != n {
			r.fail()
			return nil
		}
		if len(out) < maxProps && len(v) > 0 && v[len(v)-1] == 0 {
			v = v[:len(v)-1]
			if len(v) > maxPropValKeep {
				v = v[:maxPropValKeep]
			}
			out[k] = cleanText(string(v))
		}
	}
}

func validKey(k string) bool {
	for i := 0; i < len(k); i++ {
		if k[i] < 0x20 || k[i] >= 0x7f {
			return false
		}
	}
	return true
}

// cleanText drops what must not reach a terminal or a log from a text a client gave.
func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == 0xfffd {
			return -1
		}
		return r
	}, s)
}

func (r *tagReader) formatInfo() formatInfo {
	if !r.tag(tagFormatInfo) {
		return formatInfo{}
	}
	e := r.u8()
	return formatInfo{Encoding: e, Props: r.proplist()}
}

// tagWriter builds a tagstruct.
type tagWriter struct{ b []byte }

func (w *tagWriter) raw8(v byte)    { w.b = append(w.b, v) }
func (w *tagWriter) raw32(v uint32) { w.b = binary.BigEndian.AppendUint32(w.b, v) }
func (w *tagWriter) raw64(v uint64) { w.raw32(uint32(v >> 32)); w.raw32(uint32(v)) }

func (w *tagWriter) u32(v uint32) *tagWriter { w.raw8(tagU32); w.raw32(v); return w }
func (w *tagWriter) u8(v uint8) *tagWriter   { w.raw8(tagU8); w.raw8(v); return w }
func (w *tagWriter) u64(v uint64) *tagWriter { w.raw8(tagU64); w.raw64(v); return w }
func (w *tagWriter) s64(v int64) *tagWriter  { w.raw8(tagS64); w.raw64(uint64(v)); return w }
func (w *tagWriter) usec(v uint64) *tagWriter {
	w.raw8(tagUsec)
	w.raw64(v)
	return w
}
func (w *tagWriter) boolean(v bool) *tagWriter {
	if v {
		w.raw8(tagBoolTrue)
	} else {
		w.raw8(tagBoolFalse)
	}
	return w
}
func (w *tagWriter) str(s string) *tagWriter {
	w.raw8(tagString)
	w.b = append(w.b, s...)
	w.raw8(0)
	return w
}
func (w *tagWriter) nullStr() *tagWriter { w.raw8(tagStringNull); return w }
func (w *tagWriter) sampleSpec(s sampleSpec) *tagWriter {
	w.raw8(tagSampleSpec)
	w.raw8(s.Format)
	w.raw8(s.Channels)
	w.raw32(s.Rate)
	return w
}
func (w *tagWriter) timeval(sec, usec uint32) *tagWriter {
	w.raw8(tagTimeval)
	w.raw32(sec)
	w.raw32(usec)
	return w
}
func (w *tagWriter) channelMap(m []uint8) *tagWriter {
	w.raw8(tagChannelMap)
	w.raw8(uint8(len(m)))
	w.b = append(w.b, m...)
	return w
}
func (w *tagWriter) cvolume(v []uint32) *tagWriter {
	w.raw8(tagCVolume)
	w.raw8(uint8(len(v)))
	for _, x := range v {
		w.raw32(x)
	}
	return w
}
func (w *tagWriter) volume(v uint32) *tagWriter { w.raw8(tagVolume); w.raw32(v); return w }

// proplist writes properties in sorted order of the given pairs (key, value, key, value...); values are text with their NUL.
func (w *tagWriter) proplist(kv ...string) *tagWriter {
	w.raw8(tagProplist)
	for i := 0; i+1 < len(kv); i += 2 {
		w.str(kv[i])
		w.u32(uint32(len(kv[i+1]) + 1))
		w.raw8(tagArbitrary)
		w.raw32(uint32(len(kv[i+1]) + 1))
		w.b = append(w.b, kv[i+1]...)
		w.raw8(0)
	}
	return w.nullStr()
}

func (w *tagWriter) formatInfoPCM(kv ...string) *tagWriter {
	w.raw8(tagFormatInfo)
	w.u8(encodingPCM)
	return w.proplist(kv...)
}
