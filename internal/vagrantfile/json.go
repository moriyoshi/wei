package vagrantfile

import (
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The JSON parser of the built-in Ruby. It reads what Ruby's json reads, including what
// the standard is stricter about: comments (/* */ and //), and a backslash before any
// character in a string (the character itself). It reads bytes, so a string with bytes
// that are not UTF-8 keeps them (encoding/json would turn them into U+FFFD).

type jsonScan struct {
	src       string
	i         int
	symbolize bool
	max       int
}

func opJSONParse(b *builtinRun, a []any) (any, error) {
	src := argStr(a, 0)
	m := argMap(a, 1)
	p := &jsonScan{src: src, max: 100, symbolize: m != nil && m["symbolize_names"] == true}
	if m != nil {
		if n, ok := m["max_nesting"].(int64); ok {
			p.max = int(n)
		}
		if m["max_nesting"] == false {
			p.max = 0
		}
	}
	p.skip()
	if p.i >= len(src) {
		return nil, rbErr("JSON::ParserError", "unexpected end of input")
	}
	v, err := p.value(0)
	if err != nil {
		return nil, err
	}
	p.skip()
	if p.i < len(src) {
		return nil, p.unexpected()
	}
	return v, nil
}

func (p *jsonScan) unexpected() error {
	r := p.src[p.i:]
	if len(r) > 32 {
		r = r[:32]
		for !utf8.ValidString(r) && len(r) > 0 {
			r = r[:len(r)-1]
		}
	}
	return rbErr("JSON::ParserError", "unexpected token at '%s'", r)
}

// skip passes white space and comments.
func (p *jsonScan) skip() {
	for p.i < len(p.src) {
		switch c := p.src[p.i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			p.i++
		case c == '/' && p.i+1 < len(p.src) && p.src[p.i+1] == '*':
			end := strings.Index(p.src[p.i+2:], "*/")
			if end < 0 {
				return // an unterminated comment is an error where the next token is read
			}
			p.i += 2 + end + 2
		case c == '/' && p.i+1 < len(p.src) && p.src[p.i+1] == '/':
			end := strings.IndexByte(p.src[p.i:], '\n')
			if end < 0 {
				return // Ruby wants the newline: without it the comment is an error
			}
			p.i += end + 1
		default:
			return
		}
	}
}

func (p *jsonScan) value(depth int) (any, error) {
	if p.i >= len(p.src) {
		return nil, rbErr("JSON::ParserError", "unexpected end of input")
	}
	switch c := p.src[p.i]; {
	case c == '[':
		return p.array(depth + 1)
	case c == '{':
		return p.object(depth + 1)
	case c == '"':
		return p.str()
	case c == '-' || (c >= '0' && c <= '9'):
		if strings.HasPrefix(p.src[p.i:], "-Infinity") {
			return nil, rbErr("JSON::ParserError", "unexpected token at '%s'", p.src[p.i:])
		}
		return p.number()
	case strings.HasPrefix(p.src[p.i:], "true"):
		p.i += 4
		return true, nil
	case strings.HasPrefix(p.src[p.i:], "false"):
		p.i += 5
		return false, nil
	case strings.HasPrefix(p.src[p.i:], "null"):
		p.i += 4
		return rawLit("nil"), nil
	}
	return nil, p.unexpected()
}

func (p *jsonScan) enter(depth int) error {
	if p.max > 0 && depth > p.max {
		return rbErr("JSON::NestingError", "nesting of %d is too deep", depth)
	}
	return nil
}

func (p *jsonScan) array(depth int) (any, error) {
	if err := p.enter(depth); err != nil {
		return nil, err
	}
	p.i++
	out := []any{}
	p.skip()
	if p.i < len(p.src) && p.src[p.i] == ']' {
		p.i++
		return out, nil
	}
	for {
		p.skip()
		v, err := p.value(depth)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		p.skip()
		if p.i >= len(p.src) {
			return nil, rbErr("JSON::ParserError", "unexpected end of input")
		}
		switch p.src[p.i] {
		case ',':
			p.i++
		case ']':
			p.i++
			return out, nil
		default:
			return nil, p.unexpected()
		}
	}
}

func (p *jsonScan) object(depth int) (any, error) {
	if err := p.enter(depth); err != nil {
		return nil, err
	}
	p.i++
	res := &ordered{}
	index := map[string]int{}
	p.skip()
	if p.i < len(p.src) && p.src[p.i] == '}' {
		p.i++
		return res, nil
	}
	for {
		p.skip()
		if p.i >= len(p.src) {
			return nil, rbErr("JSON::ParserError", "unexpected end of input")
		}
		if p.src[p.i] != '"' {
			return nil, p.unexpected()
		}
		ks, err := p.str()
		if err != nil {
			return nil, err
		}
		p.skip()
		if p.i >= len(p.src) || p.src[p.i] != ':' {
			if p.i >= len(p.src) {
				return nil, rbErr("JSON::ParserError", "unexpected end of input")
			}
			return nil, p.unexpected()
		}
		p.i++
		p.skip()
		v, err := p.value(depth)
		if err != nil {
			return nil, err
		}
		var k any = ks
		if p.symbolize {
			k = sym(ks.(string))
		}
		name := ks.(string)
		if n, ok := index[name]; ok {
			res.vals[n] = v
		} else {
			index[name] = len(res.keys)
			res.keys = append(res.keys, k)
			res.vals = append(res.vals, v)
		}
		p.skip()
		if p.i >= len(p.src) {
			return nil, rbErr("JSON::ParserError", "unexpected end of input")
		}
		switch p.src[p.i] {
		case ',':
			p.i++
		case '}':
			p.i++
			return res, nil
		default:
			return nil, p.unexpected()
		}
	}
}

func (p *jsonScan) str() (any, error) {
	start := p.i
	p.i++
	var sb strings.Builder
	for p.i < len(p.src) {
		c := p.src[p.i]
		switch {
		case c == '"':
			p.i++
			return sb.String(), nil
		case c < 0x20:
			p.i = start
			return nil, p.unexpected()
		case c == '\\':
			p.i++
			if p.i >= len(p.src) {
				return nil, rbErr("JSON::ParserError", "unexpected end of input")
			}
			e := p.src[p.i]
			p.i++
			switch e {
			case 'b':
				sb.WriteByte('\b')
			case 'f':
				sb.WriteByte('\f')
			case 'n':
				sb.WriteByte('\n')
			case 'r':
				sb.WriteByte('\r')
			case 't':
				sb.WriteByte('\t')
			case 'u':
				r, ok := p.hex4()
				if !ok {
					p.i = start
					return nil, p.unexpected()
				}
				if r >= 0xD800 && r < 0xDC00 { // a high surrogate needs a low one
					ok := false
					if strings.HasPrefix(p.src[p.i:], "\\u") {
						save := p.i
						p.i += 2
						if r2, ok2 := p.hex4(); ok2 && r2 >= 0xDC00 && r2 < 0xE000 {
							r = 0x10000 + (r-0xD800)<<10 + (r2 - 0xDC00)
							ok = true
						} else {
							p.i = save
						}
					}
					if !ok {
						p.i = start
						return nil, p.unexpected()
					}
				}
				if r >= 0xDC00 && r < 0xE000 { // a lone low surrogate: its three bytes, as Ruby does
					sb.WriteByte(0xE0 | byte(r>>12))
					sb.WriteByte(0x80 | byte(r>>6)&0x3F)
					sb.WriteByte(0x80 | byte(r)&0x3F)
				} else {
					sb.WriteRune(r)
				}
			default: // '"', '\\', '/', and any other character: itself
				sb.WriteByte(e)
			}
		default:
			sb.WriteByte(c)
			p.i++
		}
	}
	return nil, rbErr("JSON::ParserError", "unexpected end of input")
}

func (p *jsonScan) hex4() (rune, bool) {
	if p.i+4 > len(p.src) {
		return 0, false
	}
	n, err := strconv.ParseUint(p.src[p.i:p.i+4], 16, 32)
	if err != nil {
		return 0, false
	}
	p.i += 4
	return rune(n), true
}

func (p *jsonScan) number() (any, error) {
	start := p.i
	i := p.i
	s := p.src
	if s[i] == '-' {
		i++
	}
	if i >= len(s) || s[i] < '0' || s[i] > '9' {
		return nil, p.unexpected()
	}
	if s[i] == '0' {
		i++
		if i < len(s) && s[i] >= '0' && s[i] <= '9' {
			return nil, p.unexpected()
		}
	} else {
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	isFloat := false
	if i < len(s) && s[i] == '.' {
		j := i + 1
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j == i+1 {
			return nil, p.unexpected()
		}
		i, isFloat = j, true
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		k := j
		for k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
		}
		if k == j {
			return nil, p.unexpected()
		}
		i, isFloat = k, true
	}
	text := s[start:i]
	p.i = i
	if !isFloat {
		if n, err := strconv.ParseInt(text, 10, 64); err == nil {
			return n, nil
		}
		n, _ := new(big.Int).SetString(text, 10)
		return bigInt(n.String()), nil
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil && !math.IsInf(f, 0) {
		return nil, rbErr("JSON::ParserError", "unexpected token at '%s'", text)
	}
	return f, nil
}
