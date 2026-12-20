package termsession

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPlain(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"plain":            {"hello\r\nworld\r\n", "hello\nworld\n"},
		"colours":          {"\x1b[1;31mred\x1b[0m ok", "red ok"},
		"progress bar":     {"10%\r50%\r100%\ndone\n", "100%\ndone\n"},
		"shorter rewrite":  {"abcdef\rxy\n", "xycdef\n"},
		"backspace":        {"abc\b\bX\n", "aXc\n"},
		"osc title":        {"\x1b]0;title\x07text", "text"},
		"osc st":           {"\x1b]2;title\x1b\\text", "text"},
		"charset":          {"\x1b(0lqk\x1b(Bx", "lqkx"},
		"cursor movement":  {"a\x1b[2Kb\x1b[10;5Hc", "abc"},
		"bell and others":  {"a\x07b\x00c\x0e\x0f", "abc"},
		"japanese":         {"日本語\r\n", "日本語\n"},
		"invalid utf-8":    {"a\xffb\xe3\x81", "a�b��"},
		"c1 bytes":         {"a\u0085b\u009bc", "abc"},
		"tab":              {"a\tb", "a\tb"},
		"unterminated csi": {"a\x1b[1;3", "a"},
		"lone esc":         {"a\x1b", "a"},
		"dcs":              {"a\x1bPq...\x1b\\b", "ab"},
		"esc esc":          {"\x1b\x1b[1mx", "x"},
	} {
		got := Plain([]byte(tc.in))
		if got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
		if !utf8.ValidString(got) {
			t.Errorf("%s: not valid UTF-8", name)
		}
	}
}

func FuzzPlain(f *testing.F) {
	for _, s := range []string{"\x1b[1;31mx", "a\rb\n", "\x1b]0;t\x07", "\xff\xfe", "\x1b(0q", "日本\b\b"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		got := Plain(b)
		if !utf8.ValidString(got) {
			t.Fatal("invalid UTF-8")
		}
		for _, r := range got {
			if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f {
				t.Fatalf("control character %q", r)
			}
		}
		if len(got) > 4*len(b)+4 {
			t.Fatalf("%d bytes became %d", len(b), len(got))
		}
		if c := safeCut(b); c < 0 || c > len(b) {
			t.Fatalf("cut %d of %d", c, len(b))
		}
	})
}

func TestSafeCut(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want int
	}{
		"plain":           {"hello", 5},
		"cut utf-8":       {"ab\xe3\x81", 2},
		"whole utf-8":     {"ab\xe3\x81\x82", 5},
		"cut csi":         {"ab\x1b[1;3", 2},
		"whole csi":       {"ab\x1b[1;31m", 9},
		"cut osc":         {"ab\x1b]0;tit", 2},
		"whole osc":       {"ab\x1b]0;t\x07", 8},
		"osc st":          {"ab\x1b]0;t\x1b\\", 9},
		"lone esc":        {"ab\x1b", 2},
		"charset":         {"ab\x1b(", 2},
		"whole charset":   {"ab\x1b(0", 5},
		"esc seven":       {"ab\x1b7", 4},
		"only an escape":  {"\x1b[1;3", 0},
		"four byte":       {"a\xf0\x9f\x98", 1},
		"stray continues": {"a\x80\x80", 3},
	} {
		if got := safeCut([]byte(tc.in)); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
	// A very long unfinished sequence is not held back for ever.
	if got := safeCut([]byte("a\x1b]0;" + strings.Repeat("t", 3000))); got != 3005 {
		t.Errorf("%d", got)
	}
}

func TestRing(t *testing.T) {
	r := newRing(10)
	r.write([]byte("0123456789abcdef"))
	if r.start() != 6 || r.end != 16 {
		t.Fatalf("%d %d", r.start(), r.end)
	}
	d, lost := r.read(0, 100)
	if string(d) != "6789abcdef" || lost != 6 {
		t.Fatalf("%q %d", d, lost)
	}
	d, lost = r.read(10, 3)
	if string(d) != "abc" || lost != 0 {
		t.Fatalf("%q %d", d, lost)
	}
	d, _ = r.read(99, 3)
	if len(d) != 0 {
		t.Fatalf("%q", d)
	}
	for i := 0; i < 1000; i++ {
		r.write([]byte("xyz"))
	}
	if len(r.buf) > 3*r.size || r.end != 16+3000 {
		t.Fatalf("%d %d", len(r.buf), r.end)
	}
	d, _ = r.read(r.end-3, 10)
	if string(d) != "xyz" {
		t.Fatalf("%q", d)
	}
}
