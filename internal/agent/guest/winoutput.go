package guest

import (
	"io"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/transform"
)

// codePageEncoding returns the decoder for a Windows code page number, or nil
// for UTF-8 and for one we don't know (its bytes then pass unchanged).
func codePageEncoding(cp uint32) encoding.Encoding {
	switch cp {
	case 437:
		return charmap.CodePage437
	case 850:
		return charmap.CodePage850
	case 852:
		return charmap.CodePage852
	case 855:
		return charmap.CodePage855
	case 858:
		return charmap.CodePage858
	case 860:
		return charmap.CodePage860
	case 862:
		return charmap.CodePage862
	case 863:
		return charmap.CodePage863
	case 865:
		return charmap.CodePage865
	case 866:
		return charmap.CodePage866
	case 1250:
		return charmap.Windows1250
	case 1251:
		return charmap.Windows1251
	case 1252:
		return charmap.Windows1252
	case 1253:
		return charmap.Windows1253
	case 1254:
		return charmap.Windows1254
	case 1255:
		return charmap.Windows1255
	case 1256:
		return charmap.Windows1256
	case 1257:
		return charmap.Windows1257
	case 1258:
		return charmap.Windows1258
	case 932:
		return japanese.ShiftJIS
	case 936:
		return simplifiedchinese.GBK
	case 949:
		return korean.EUCKR
	case 950:
		return traditionalchinese.Big5
	}
	return nil
}

// utf8OrCodePage returns r with its bytes turned into UTF-8. A program writing
// to a pipe uses the OEM code page of the machine unless it was told
// otherwise, and our own scripts tell it to write UTF-8; both have to come out
// as UTF-8. The first bytes above 0x7f decide for the whole stream: if they are
// valid UTF-8 (or the start of a character that is), the stream is UTF-8 and
// passes unchanged; otherwise it is in the code page cp.
func utf8OrCodePage(r io.Reader, cp uint32) io.Reader {
	enc := codePageEncoding(cp)
	if enc == nil {
		return r
	}
	return &sniffReader{src: r, enc: enc}
}

type sniffReader struct {
	src     io.Reader
	enc     encoding.Encoding
	decided bool
	dec     io.Reader // the code page decoder, once decided
	hold    []byte    // bytes read while undecided
}

func (s *sniffReader) Read(p []byte) (int, error) {
	for !s.decided {
		// ASCII is the same in every code page: deliver it at once.
		if n := asciiPrefix(s.hold); n > 0 {
			c := copy(p, s.hold[:n])
			s.hold = s.hold[c:]
			return c, nil
		}
		// What is held starts with a byte above 0x7f, or nothing is held.
		if verdict, known := sniff(s.hold); known {
			s.decide(verdict)
			break
		}
		buf := make([]byte, max(len(p), 4))
		n, err := s.src.Read(buf)
		s.hold = append(s.hold, buf[:n]...)
		if err != nil && n == 0 {
			// The stream ended inside what might have been a character.
			s.decide(true)
			if len(s.hold) == 0 {
				return 0, err
			}
			break
		}
	}
	if s.dec != nil {
		return s.dec.Read(p)
	}
	return s.src.Read(p)
}

func (s *sniffReader) decide(isUTF8 bool) {
	s.decided = true
	var r io.Reader = io.MultiReader(bytesReader(s.hold), s.src)
	if !isUTF8 {
		r = transform.NewReader(r, s.enc.NewDecoder())
	}
	s.dec, s.hold = r, nil
}

func asciiPrefix(b []byte) int {
	for i, c := range b {
		if c >= 0x80 {
			return i
		}
	}
	return len(b)
}

// sniff returns whether b is UTF-8, and whether that is known yet.
func sniff(b []byte) (isUTF8, known bool) {
	for i := 0; i < len(b); {
		if b[i] < 0x80 {
			i++
			continue
		}
		if !utf8.FullRune(b[i:]) {
			return true, false // cut inside a character: wait for more
		}
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size <= 1 {
			return false, true
		}
		return true, true
	}
	return true, false
}

type byteSliceReader struct{ b []byte }

func bytesReader(b []byte) io.Reader { return &byteSliceReader{b: append([]byte(nil), b...)} }

func (r *byteSliceReader) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.b)
	r.b = r.b[n:]
	return n, nil
}
