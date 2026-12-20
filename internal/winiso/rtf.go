package winiso

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// RTF is read here only to show a licence to a person, so this is a small
// reader of what such text uses, written from the "Rich Text Format (RTF)
// Specification" (Microsoft, version 1.9.1): groups, control words and symbols,
// \'hh and \uN characters, and the destinations whose text must not be shown.
// Everything it doesn't know it drops. The input is untrusted: the work is
// linear in its size, the nesting is limited and nothing is recursive.

const (
	maxRTFDepth = 100
	maxRTFOut   = 1 << 20
)

// ErrNotRTF is returned for text that doesn't start as RTF does.
var ErrNotRTF = errors.New("not an RTF document")

// Destinations that hold no text for the reader (RTF spec, "Destination control
// words"): the group they start is dropped.
var skipWords = map[string]bool{
	"fonttbl": true, "colortbl": true, "stylesheet": true, "info": true, "pict": true,
	"header": true, "headerl": true, "headerr": true, "headerf": true,
	"footer": true, "footerl": true, "footerr": true, "footerf": true,
	"footnote": true, "listtable": true, "listoverridetable": true, "rsidtbl": true,
	"generator": true, "fldinst": true, "object": true, "datastore": true,
	"themedata": true, "colorschememapping": true, "latentstyles": true,
	"xmlnstbl": true, "pgdsctbl": true, "revtbl": true, "mmathPr": true,
	"private": true, "bkmkstart": true, "bkmkend": true, "falt": true,
	"panose": true, "fchars": true, "lchars": true, "nonshppict": true,
	"shpinst": true, "wgrffmtfilter": true, "template": true, "userprops": true,
	"password": true, "protusertbl": true, "txfieldtext": true, "fontemb": true,
}

// Control words that stand for a character.
var symbolWords = map[string]string{
	"par": "\n", "line": "\n", "sect": "\n", "page": "\n", "row": "\n",
	"tab": "\t", "cell": "\t", "emdash": "—", "endash": "–",
	"emspace": " ", "enspace": " ", "qmspace": " ", "bullet": "•",
	"lquote": "‘", "rquote": "’", "ldblquote": "“", "rdblquote": "”",
}

var codepages = map[int]*charmap.Charmap{
	874: charmap.Windows874, 1250: charmap.Windows1250, 1251: charmap.Windows1251,
	1252: charmap.Windows1252, 1253: charmap.Windows1253, 1254: charmap.Windows1254,
	1255: charmap.Windows1255, 1256: charmap.Windows1256, 1257: charmap.Windows1257,
	1258: charmap.Windows1258,
}

type rtfState struct {
	skip bool // text of this group is dropped
	uc   int  // characters that follow \uN as a fallback
}

// RTFToText turns RTF into plain text: paragraphs become lines, tabs stay,
// fonts, colours and pictures go. At most about a megabyte of text is returned.
func RTFToText(rtf []byte) (string, error) {
	if !strings.HasPrefix(strings.TrimLeft(string(rtf[:min(len(rtf), 64)]), "\r\n\t "), "{\\rtf") {
		return "", ErrNotRTF
	}
	var out strings.Builder
	var stack []rtfState
	cur := rtfState{uc: 1}
	cp := charmap.Windows1252
	fallback := 0 // characters still to drop after a \uN
	var high rune // a high surrogate waiting for its low half

	emit := func(s string) {
		if cur.skip || out.Len() >= maxRTFOut {
			return
		}
		if high != 0 { // a high surrogate that no low one followed
			out.WriteRune(utf8.RuneError)
		}
		high = 0
		out.WriteString(s)
	}
	// text is a character that came as itself or as \'hh: the fallback of a
	// \uN is dropped.
	text := func(r rune) {
		if fallback > 0 {
			fallback--
			return
		}
		emit(string(r))
	}

	for i := 0; i < len(rtf); {
		c := rtf[i]
		switch c {
		case '{':
			if len(stack) >= maxRTFDepth {
				return "", errors.New("RTF is nested too deeply")
			}
			stack = append(stack, cur)
			fallback = 0
			i++
		case '}':
			if len(stack) > 0 {
				cur = stack[len(stack)-1]
				stack = stack[:len(stack)-1]
			}
			fallback = 0
			i++
		case '\r', '\n':
			i++
		case '\\':
			i++
			if i >= len(rtf) {
				break
			}
			d := rtf[i]
			if !(d >= 'a' && d <= 'z' || d >= 'A' && d <= 'Z') {
				i++
				switch d {
				case '\\', '{', '}':
					text(rune(d))
				case '\'':
					// Two hex digits; fewer are dropped.
					j := i
					for j < len(rtf) && j < i+2 && isHex(rtf[j]) {
						j++
					}
					if j == i+2 {
						v, _ := strconv.ParseUint(string(rtf[i:j]), 16, 8)
						if v < 0x80 {
							text(rune(v))
						} else if cp != nil {
							text(cp.DecodeByte(byte(v)))
						} else {
							text(utf8.RuneError)
						}
					}
					i = j
				case '*':
					cur.skip = true // an optional destination we don't know
				case '~':
					text(' ')
				case '_':
					text('-')
				case '\r', '\n':
					emit("\n")
				}
				break
			}
			// A control word: letters, an optional number, one optional space.
			j := i
			for j < len(rtf) && (rtf[j] >= 'a' && rtf[j] <= 'z' || rtf[j] >= 'A' && rtf[j] <= 'Z') && j-i < 32 {
				j++
			}
			word := string(rtf[i:j])
			param, hasParam := 0, false
			k := j
			if k < len(rtf) && rtf[k] == '-' {
				k++
			}
			for k < len(rtf) && rtf[k] >= '0' && rtf[k] <= '9' && k-j < 10 {
				k++
			}
			if k > j {
				if n, err := strconv.Atoi(string(rtf[j:k])); err == nil {
					param, hasParam = n, true
				}
			}
			if k < len(rtf) && rtf[k] == ' ' {
				k++
			}
			i = k
			switch {
			case word == "u" && hasParam:
				if param < 0 {
					param += 65536
				}
				r := rune(param)
				switch {
				case utf16.IsSurrogate(r) && r < 0xdc00:
					emit("")
					high = r
				case utf16.IsSurrogate(r) && high != 0:
					r, high = utf16.DecodeRune(high, r), 0
					emit(string(r))
				case utf16.IsSurrogate(r):
					emit(string(utf8.RuneError))
				default:
					emit(string(r))
				}
				fallback = cur.uc
			case word == "uc" && hasParam:
				cur.uc = max(0, min(param, 8))
			case word == "ansicpg" && hasParam:
				cp = codepages[param]
			case word == "bin" && hasParam:
				i = min(len(rtf), i+max(param, 0))
			case word == "pict" || skipWords[word]:
				cur.skip = true
			default:
				if s, ok := symbolWords[word]; ok {
					emit(s)
				}
			}
		default:
			if c < 0x80 {
				text(rune(c))
			} else if cp != nil {
				text(cp.DecodeByte(c))
			} else {
				text(utf8.RuneError)
			}
			i++
		}
	}
	return tidy(out.String()), nil
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// tidy trims the ends of lines and the whole text, and limits blank lines.
func tidy(s string) string {
	lines := strings.Split(s, "\n")
	var out []string
	blank := 0
	for _, l := range lines {
		l = strings.TrimRight(l, " \t ")
		if l == "" {
			if blank++; blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
