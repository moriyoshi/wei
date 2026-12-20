package vagrantcli

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// opts reads the options of a provisioner or trigger as the Vagrantfile gave
// them (decoded from JSON, so numbers are float64). It collects every mistake
// instead of stopping at the first, and tracks which options were read so that
// the rest can be refused: an option nobody handles is never ignored.
type opts struct {
	m    map[string]any
	used map[string]bool
	errs []string
	what string // "provisioner shell" for messages
}

func newOpts(what string, m map[string]any) *opts {
	return &opts{m: m, used: map[string]bool{}, what: what}
}

func (o *opts) errf(format string, a ...any) { o.errs = append(o.errs, fmt.Sprintf(format, a...)) }

func (o *opts) has(key string) bool {
	v, ok := o.m[key]
	return ok && v != nil
}

func (o *opts) take(key string) (any, bool) {
	o.used[key] = true
	v, ok := o.m[key]
	return v, ok && v != nil
}

// ignore marks options as handled without reading them.
func (o *opts) ignore(keys ...string) {
	for _, k := range keys {
		o.used[k] = true
	}
}

func (o *opts) str(key string) (string, bool) {
	v, ok := o.take(key)
	if !ok {
		return "", false
	}
	switch t := v.(type) {
	case string:
		return t, true
	case float64, bool:
		return scalar(t), true
	}
	o.errf("%s must be a string", key)
	return "", false
}

func (o *opts) boolean(key string, def bool) bool {
	v, ok := o.take(key)
	if !ok {
		return def
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		switch strings.ToLower(t) {
		case "true", "yes", "on":
			return true
		case "false", "no", "off":
			return false
		}
	}
	o.errf("%s must be true or false", key)
	return def
}

// strs reads a string or a list of strings.
func (o *opts) strs(key string) ([]string, bool) {
	v, ok := o.take(key)
	if !ok {
		return nil, false
	}
	switch t := v.(type) {
	case string:
		return []string{t}, true
	case []any:
		var out []string
		for _, e := range t {
			switch x := e.(type) {
			case string:
				out = append(out, x)
			case float64, bool:
				out = append(out, scalar(x))
			default:
				o.errf("%s must hold only strings", key)
				return nil, false
			}
		}
		return out, true
	}
	o.errf("%s must be a string or a list of strings", key)
	return nil, false
}

// strMap reads a hash of strings; numbers and booleans become their text.
func (o *opts) strMap(key string) (map[string]string, bool) {
	v, ok := o.take(key)
	if !ok {
		return nil, false
	}
	m, isMap := v.(map[string]any)
	if !isMap {
		o.errf("%s must be a hash", key)
		return nil, false
	}
	out := map[string]string{}
	for k, e := range m {
		switch x := e.(type) {
		case string:
			out[k] = x
		case float64, bool:
			out[k] = scalar(x)
		case nil:
			out[k] = ""
		default:
			o.errf("%s[%q] must be a string, a number or true/false", key, k)
		}
	}
	return out, true
}

// leftovers refuses what nobody read.
func (o *opts) leftovers() {
	var left []string
	for k := range o.m {
		if !o.used[k] {
			left = append(left, k)
		}
	}
	sort.Strings(left)
	for _, k := range left {
		o.errf("the option %q isn't supported", k)
	}
}

func scalar(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case float64:
		if t == math.Trunc(t) && math.Abs(t) < 1e15 {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

// splitWords splits a string into words the way a shell does for quotes and
// backslashes, without expanding anything. It reports whether the text holds
// characters that a shell would have acted on ($, `, ; | & < > ( ) * ? ~ outside
// single quotes), so that the caller can say they are passed on literally.
func splitWords(s string) (words []string, special bool, err error) {
	var cur strings.Builder
	inWord := false
	quote := byte(0)
	flush := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case quote == '"':
			switch {
			case c == '"':
				quote = 0
			case c == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`", s[i+1]) >= 0:
				i++
				cur.WriteByte(s[i])
			default:
				if c == '$' || c == '`' {
					special = true
				}
				cur.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote, inWord = c, true
		case c == '\\':
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				inWord = true
			}
		case c == ' ' || c == '\t' || c == '\n':
			flush()
		default:
			if strings.IndexByte("$`;|&<>()*?~{}", c) >= 0 {
				special = true
			}
			cur.WriteByte(c)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, false, fmt.Errorf("unbalanced quote in %q", s)
	}
	flush()
	return words, special, nil
}
