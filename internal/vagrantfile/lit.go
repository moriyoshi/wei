package vagrantfile

import (
	"math"
	"strconv"
	"strings"
)

// The built-in Ruby gets the answers of host calls as Ruby source: the prelude
// evals them. lit writes a Go value the way Ruby spells it. Strings keep their
// bytes whatever they are.

// ordered is a Hash whose order matters (YAML and JSON mappings).
type ordered struct {
	keys []any
	vals []any
}

// sym is a Symbol.
type sym string

func lit(v any) string {
	var b strings.Builder
	writeLit(&b, v)
	return b.String()
}

func writeLit(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("nil")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case uint32:
		b.WriteString(strconv.FormatUint(uint64(x), 10))
	case uint64:
		b.WriteString(strconv.FormatUint(x, 10))
	case float64:
		switch {
		case math.IsNaN(x):
			b.WriteString("Float::NAN")
		case math.IsInf(x, 1):
			b.WriteString("Float::INFINITY")
		case math.IsInf(x, -1):
			b.WriteString("(-Float::INFINITY)")
		default:
			s := strconv.FormatFloat(x, 'g', -1, 64)
			if !strings.ContainsAny(s, ".eE") {
				s += ".0"
			} else if !strings.Contains(s, ".") {
				// 1e+20 is a valid Ruby literal; 1e20 too, but keep it unambiguous.
				s = strings.Replace(s, "e", ".0e", 1)
			}
			if x < 0 {
				b.WriteString("(" + s + ")")
			} else {
				b.WriteString(s)
			}
		}
	case bigInt:
		b.WriteString(string(x))
	case string:
		writeStr(b, x)
	case []byte:
		writeStr(b, string(x))
	case sym:
		b.WriteString(":\"")
		writeStrBody(b, string(x))
		b.WriteString("\"")
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			writeLit(b, e)
		}
		b.WriteByte(']')
	case []string:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			writeStr(b, e)
		}
		b.WriteByte(']')
	case map[string]any:
		b.WriteByte('{')
		first := true
		for k, e := range x {
			if !first {
				b.WriteString(", ")
			}
			first = false
			writeStr(b, k)
			b.WriteString(" => ")
			writeLit(b, e)
		}
		b.WriteByte('}')
	case *ordered:
		b.WriteByte('{')
		for i := range x.keys {
			if i > 0 {
				b.WriteString(", ")
			}
			writeLit(b, x.keys[i])
			b.WriteString(" => ")
			writeLit(b, x.vals[i])
		}
		b.WriteByte('}')
	case rawLit:
		b.WriteString(string(x))
	default:
		panic("lit: unsupported type")
	}
}

// bigInt is an integer too large for int64, as decimal digits.
type bigInt string

// rawLit is Ruby source that is already written.
type rawLit string

func writeStr(b *strings.Builder, s string) {
	b.WriteByte('"')
	writeStrBody(b, s)
	b.WriteByte('"')
}

const hexdigits = "0123456789abcdef"

func writeStrBody(b *strings.Builder, s string) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\' || c == '#':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c == '\t':
			b.WriteString(`\t`)
		case c >= 0x20 && c < 0x7f:
			b.WriteByte(c)
		default:
			b.WriteString(`\x`)
			b.WriteByte(hexdigits[c>>4])
			b.WriteByte(hexdigits[c&15])
		}
	}
}
