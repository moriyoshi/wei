package vagrantfile

import (
	"bytes"
	"errors"
	"io"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// YAML.load and JSON.parse for the built-in Ruby, with Psych's rules for what a
// plain scalar is (YAML 1.1: yes and no are booleans, 0755 is octal, :name is a
// Symbol, 1_000 and 1,000 are integers, 12:30 is 750 ...), since Vagrantfiles
// are written for Ruby's YAML, not for YAML 1.2.

type yamlOpts struct {
	symbolize bool
	permitted map[string]bool
	aliases   bool
	unsafe    bool // YAML.unsafe_load
	scanOnly  bool // yaml_tokenize: what the scalar is, nothing else
}

type yamlLoader struct {
	b    *builtinRun
	o    yamlOpts
	file string
}

func opYAMLLoad(b *builtinRun, a []any) (any, error) {
	src := argStr(a, 0)
	m := argMap(a, 1)
	l := &yamlLoader{b: b, o: yamlOpts{permitted: map[string]bool{}}}
	l.file = "<unknown>"
	if m != nil {
		l.o.symbolize = m["symbolize_names"] == true
		l.o.aliases = m["aliases"] == true
		l.o.unsafe = m["unsafe"] == true
		if p, ok := m["permitted"].([]any); ok {
			for _, x := range p {
				if s, ok := x.(string); ok {
					l.o.permitted[s] = true
				}
			}
		}
		if f, ok := m["filename"].(string); ok && f != "" {
			l.file = f
		}
	}
	all := m != nil && m["all"] == true
	dec := yaml.NewDecoder(strings.NewReader(src))
	var docs []any
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, l.syntaxError(err)
		}
		v, err := l.conv(&n)
		if err != nil {
			return nil, err
		}
		docs = append(docs, v)
		if !all {
			break
		}
	}
	if all {
		if docs == nil {
			docs = []any{}
		}
		return docs, nil
	}
	if len(docs) == 0 {
		return []any{false, rawLit("nil")}, nil
	}
	return []any{true, docs[0]}, nil
}

var reYAMLErr = regexp.MustCompile(`^yaml: (?:line (\d+): )?(.*)$`)

func (l *yamlLoader) syntaxError(err error) error {
	msg := err.Error()
	line := "0"
	if m := reYAMLErr.FindStringSubmatch(msg); m != nil {
		msg = m[2]
		if m[1] != "" {
			line = m[1]
		}
	}
	return rbErr("Psych::SyntaxError", "(%s): %s at line %s", l.file, msg, line)
}

func (l *yamlLoader) disallowed(class string) error {
	if l.o.unsafe || l.o.permitted[class] {
		return nil
	}
	return rbErr("Psych::DisallowedClass", "Tried to load unspecified class: %s", class)
}

func (l *yamlLoader) conv(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return rawLit("nil"), nil
		}
		return l.conv(n.Content[0])
	case yaml.AliasNode:
		if !l.o.aliases && !l.o.unsafe {
			return nil, rbErr("Psych::AliasesNotEnabled", "Alias parsing was not enabled. To enable it, pass `aliases: true` to `Psych::load` or `Psych::safe_load`.")
		}
		return l.conv(n.Alias)
	case yaml.SequenceNode:
		if n.Style&yaml.TaggedStyle != 0 && n.Tag != "!!seq" {
			l.b.noteMissing("YAML tag " + n.Tag)
			return nil, l.disallowedTag(n.Tag)
		}
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := l.conv(c)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		if n.Style&yaml.TaggedStyle != 0 && n.Tag != "!!map" {
			l.b.noteMissing("YAML tag " + n.Tag)
			return nil, l.disallowedTag(n.Tag)
		}
		return l.mapping(n)
	case yaml.ScalarNode:
		return l.scalar(n)
	}
	return nil, rbErr("Psych::SyntaxError", "(%s): unexpected YAML node", l.file)
}

func (l *yamlLoader) disallowedTag(tag string) error {
	name := strings.TrimPrefix(tag, "!ruby/object:")
	name = strings.TrimPrefix(name, "!ruby/struct:")
	name = strings.TrimPrefix(name, "!ruby/hash:")
	name = strings.TrimPrefix(name, "!ruby/array:")
	name = strings.TrimPrefix(name, "!ruby/")
	return rbErr("Psych::DisallowedClass", "Tried to load unspecified class: %s", name)
}

func (l *yamlLoader) mapping(n *yaml.Node) (any, error) {
	res := &ordered{}
	index := map[string]int{}
	key := func(k any) string { return lit(k) }
	set := func(k, v any) {
		ks := key(k)
		if i, ok := index[ks]; ok {
			res.vals[i] = v
			return
		}
		index[ks] = len(res.keys)
		res.keys = append(res.keys, k)
		res.vals = append(res.vals, v)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		kn, vn := n.Content[i], n.Content[i+1]
		if kn.Kind == yaml.ScalarNode && kn.Tag == "!!merge" && kn.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) == 0 {
			if err := l.merge(vn, set); err != nil {
				return nil, err
			}
			continue
		}
		k, err := l.conv(kn)
		if err != nil {
			return nil, err
		}
		if l.o.symbolize {
			if s, ok := k.(string); ok {
				k = sym(s)
			}
		}
		v, err := l.conv(vn)
		if err != nil {
			return nil, err
		}
		set(k, v)
	}
	return res, nil
}

func (l *yamlLoader) merge(v *yaml.Node, set func(k, v any)) error {
	switch v.Kind {
	case yaml.AliasNode:
		if !l.o.aliases && !l.o.unsafe {
			return rbErr("Psych::AliasesNotEnabled", "Alias parsing was not enabled. To enable it, pass `aliases: true` to `Psych::load` or `Psych::safe_load`.")
		}
		return l.merge(v.Alias, set)
	case yaml.MappingNode:
		m, err := l.mapping(v)
		if err != nil {
			return err
		}
		o := m.(*ordered)
		for i := range o.keys {
			set(o.keys[i], o.vals[i])
		}
	case yaml.SequenceNode:
		for i := len(v.Content) - 1; i >= 0; i-- {
			if err := l.merge(v.Content[i], set); err != nil {
				return err
			}
		}
	default:
		return rbErr("Psych::SyntaxError", "(%s): invalid merge key value", l.file)
	}
	return nil
}

func (l *yamlLoader) scalar(n *yaml.Node) (any, error) {
	s := n.Value
	if n.Style&yaml.TaggedStyle != 0 {
		switch n.Tag {
		case "!!str", "tag:yaml.org,2002:str":
			return s, nil
		case "!!int":
			if v, ok := parseInt(s); ok {
				return v, nil
			}
			return nil, rbErr("ArgumentError", "invalid value for Integer(): %q", s)
		case "!!float":
			f, err := strconv.ParseFloat(strings.NewReplacer(",", "", "_", "").Replace(s), 64)
			if err != nil {
				return nil, rbErr("ArgumentError", "invalid value for Float(): %q", s)
			}
			return f, nil
		case "!!null":
			return rawLit("nil"), nil
		case "!!bool":
			return strings.ToLower(s) == "true" || strings.ToLower(s) == "yes" || strings.ToLower(s) == "on", nil
		case "!ruby/symbol", "!ruby/sym":
			if err := l.disallowed("Symbol"); err != nil {
				return nil, err
			}
			return sym(s), nil
		default:
			l.b.noteMissing("YAML tag " + n.Tag)
			return nil, l.disallowedTag(n.Tag)
		}
	}
	if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return s, nil
	}
	return l.tokenize(s)
}

var (
	reNotNumeric = regexp.MustCompile(`^[^\d.:-]?[\p{L}_\s!@#$%^&*(){}<>|/\\~;=]+`)
	reTime       = regexp.MustCompile(`^-?\d{4}-\d{1,2}-\d{1,2}(?:[Tt]|\s+)\d{1,2}:\d\d:\d\d(?:\.\d*)?(?:\s*(?:Z|[-+]\d{1,2}:?(\d\d)?))?$`)
	reDate       = regexp.MustCompile(`^\d{4}-(?:1[012]|0\d|\d)-(?:[12]\d|3[01]|0\d|\d)$`)
	reSexInt     = regexp.MustCompile(`^[-+]?[0-9][0-9_]*(:[0-5]?[0-9]){1,2}$`)
	reSexFloat   = regexp.MustCompile(`^[-+]?[0-9][0-9_]*(:[0-5]?[0-9]){1,2}\.[0-9_]*$`)
	reFloat      = regexp.MustCompile(`^[-+]?([0-9][0-9_,]*)?\.[0-9]*([eE][-+][0-9]+)?$`)
	reInt        = regexp.MustCompile(`^(?:[-+]?0b[0-1_,]+|[-+]?0[0-7_,]+|[-+]?(?:0|[1-9](?:[0-9]|,[0-9]|_[0-9])*)|[-+]?0x[0-9a-fA-F_,]+)$`)
	reYTONF      = regexp.MustCompile(`(?i)^[^ytonf~]`)
	reNull       = regexp.MustCompile(`(?i)^null$`)
	reTrue       = regexp.MustCompile(`(?i)^(yes|true|on)$`)
	reFalse      = regexp.MustCompile(`(?i)^(no|false|off)$`)
	reInf        = regexp.MustCompile(`(?i)^\+?\.inf$`)
	reNegInf     = regexp.MustCompile(`(?i)^-\.inf$`)
	reNaN        = regexp.MustCompile(`(?i)^\.nan$`)
	reQSym       = regexp.MustCompile(`^:(["'])(.*)(["'])$`)
)

// tokenize is Psych::ScalarScanner#tokenize: what an unquoted scalar means.
func (l *yamlLoader) tokenize(s string) (any, error) {
	if s == "" {
		return rawLit("nil"), nil
	}
	if reNotNumeric.MatchString(s) || strings.Contains(s, "\n") {
		if len(s) > 5 {
			return s, nil
		}
		switch {
		case reYTONF.MatchString(s):
			return s, nil
		case s == "~" || reNull.MatchString(s):
			return rawLit("nil"), nil
		case reTrue.MatchString(s):
			return true, nil
		case reFalse.MatchString(s):
			return false, nil
		}
		return s, nil
	}
	switch {
	case reTime.MatchString(s):
		if l.o.scanOnly {
			return sym("time"), nil
		}
		if err := l.disallowed("Time"); err != nil {
			return nil, err
		}
		l.b.noteMissing("YAML timestamps")
		return s, nil
	case reDate.MatchString(s):
		if l.o.scanOnly {
			return sym("date"), nil
		}
		if err := l.disallowed("Date"); err != nil {
			return nil, err
		}
		l.b.noteMissing("YAML dates")
		return s, nil
	case reInf.MatchString(s):
		return math.Inf(1), nil
	case reNegInf.MatchString(s):
		return math.Inf(-1), nil
	case reNaN.MatchString(s):
		return math.NaN(), nil
	case len(s) > 1 && s[0] == ':':
		if err := l.disallowed("Symbol"); err != nil {
			return nil, err
		}
		if m := reQSym.FindStringSubmatch(s); m != nil && m[1] == m[3] {
			return sym(strings.TrimPrefix(m[2], ":")), nil
		}
		return sym(s[1:]), nil
	case reSexInt.MatchString(s):
		i := int64(0)
		parts := strings.Split(s, ":")
		for e, p := range parts {
			n, _ := strconv.ParseInt(strings.ReplaceAll(p, "_", ""), 10, 64)
			pow := int64(1)
			for k := 0; k < absInt(e-2); k++ {
				pow *= 60
			}
			i += n * pow
		}
		return i, nil
	case reSexFloat.MatchString(s):
		f := 0.0
		parts := strings.Split(s, ":")
		for e, p := range parts {
			n, _ := strconv.ParseFloat(strings.ReplaceAll(p, "_", ""), 64)
			f += n * math.Pow(60, float64(absInt(e-2)))
		}
		return f, nil
	case reFloat.MatchString(s):
		if len(s) <= 2 && strings.Trim(s, "+-.") == "" {
			return s, nil
		}
		t := strings.NewReplacer(",", "", "_", "").Replace(s)
		t = regexp.MustCompile(`\.([Ee]|$)`).ReplaceAllString(t, "$1")
		if f, err := strconv.ParseFloat(t, 64); err == nil {
			return f, nil
		}
		return s, nil
	case reInt.MatchString(s):
		if v, ok := parseInt(s); ok {
			return v, nil
		}
	}
	return s, nil
}

func absInt(i int) int {
	if i < 0 {
		return -i
	}
	return i
}

// parseInt is Ruby's Integer() of a string without "," and "_".
func parseInt(s string) (any, bool) {
	t := strings.NewReplacer(",", "", "_", "").Replace(s)
	neg := false
	if strings.HasPrefix(t, "-") {
		neg = true
		t = t[1:]
	} else if strings.HasPrefix(t, "+") {
		t = t[1:]
	}
	base := 10
	switch {
	case strings.HasPrefix(t, "0x") || strings.HasPrefix(t, "0X"):
		base, t = 16, t[2:]
	case strings.HasPrefix(t, "0b") || strings.HasPrefix(t, "0B"):
		base, t = 2, t[2:]
	case len(t) > 1 && t[0] == '0':
		base, t = 8, t[1:]
	}
	n, ok := new(big.Int).SetString(t, base)
	if !ok {
		return nil, false
	}
	if neg {
		n.Neg(n)
	}
	if n.IsInt64() {
		return n.Int64(), true
	}
	return bigInt(n.String()), true
}

// opYAMLTokenize says whether Psych reads a plain scalar as a String.
func opYAMLTokenize(b *builtinRun, a []any) (any, error) {
	l := &yamlLoader{b: b, o: yamlOpts{permitted: map[string]bool{}, unsafe: true, scanOnly: true}}
	v, err := l.tokenize(argStr(a, 0))
	if err != nil {
		return false, nil
	}
	_, isStr := v.(string)
	return isStr, nil
}

var _ = bytes.MinRead
