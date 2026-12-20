package logtext

import (
	"strings"
	"testing"
	"unicode"
)

func TestHiddenCharactersAreCountedAndShown(t *testing.T) {
	cases := []struct {
		in    string
		count int
		show  string
	}{
		{"plain text, tab\there\nand a line", 0, "plain text, tab\there\nand a line"},
		{"\x1b[31mred\x1b[0m", 2, "␛[31mred␛[0m"},
		{"bell\x07 nul\x00 cr\rline", 3, "bell␇ nul␀ cr␍line"},
		{"del\x7f", 1, "del␡"},
		{"reorder \u202eevil\u202c", 2, "reorder <U+202E>evil<U+202C>"},
		{"zero\u200bwidth \ufeff", 2, "zero<U+200B>width <U+FEFF>"},
		{"c1 \u009b", 1, "c1 <U+009B>"},
		{"bad \xff\xfe bytes", 2, "bad <?><?> bytes"},
		{"日本語 and é stay", 0, "日本語 and é stay"},
	}
	for _, c := range cases {
		if got := Count(c.in); got != c.count {
			t.Errorf("Count(%q) = %d, want %d", c.in, got, c.count)
		}
		if got := Visible(c.in); got != c.show {
			t.Errorf("Visible(%q) = %q, want %q", c.in, got, c.show)
		}
	}
}

// Whatever the text, what Visible gives has nothing a terminal would act on.
func FuzzVisible(f *testing.F) {
	f.Add("\x1b]0;title\x07")
	f.Add("a\u202eb")
	f.Add("\xff\x00")
	f.Fuzz(func(t *testing.T, s string) {
		v := Visible(s)
		if Count(v) != 0 {
			t.Fatalf("Visible(%q) = %q still has hidden characters", s, v)
		}
		for _, r := range v {
			if unicode.IsControl(r) && r != '\n' && r != '\t' {
				t.Fatalf("control %U in %q", r, v)
			}
		}
		if !strings.Contains(v, "\n") && strings.Contains(s, "\n") {
			t.Fatalf("newline lost")
		}
	})
}
