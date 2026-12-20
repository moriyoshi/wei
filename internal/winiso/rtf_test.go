package winiso

import (
	"errors"
	"strings"
	"testing"
)

func TestRTFToText(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"plain", `{\rtf1 hello}`, "hello"},
		{"paragraphs", `{\rtf1 a\par b\line c\tab d}`, "a\nb\nc\td"},
		{"blank lines are limited", `{\rtf1 a\par\par\par\par b}`, "a\n\nb"},
		{"trailing spaces go", `{\rtf1 a   \par b  }`, "a\nb"},
		{"escapes", `{\rtf1 \{ \} \\ \~ \_}`, "{ } \\   -"},
		{"hex", `{\rtf1\ansicpg1252 \'e9\'80\'93\'41}`, "é€“A"},
		{"hex in cyrillic", `{\rtf1\ansicpg1251 \'cf\'f0}`, "Пр"},
		{"other code page", `{\rtf1\ansicpg932 \'88\'ea}`, "��"},
		{"unicode with fallback", `{\rtf1\uc1 a\u233?b\u8364\'80c}`, "aéb€c"},
		{"unicode, fallback of 2", `{\rtf1\uc2 a\u233??b}`, "aéb"},
		{"unicode, no fallback", `{\rtf1\uc0 a\u233 b}`, "aéb"},
		{"negative unicode", `{\rtf1 \u-4096?}`, ""},
		{"surrogates", `{\rtf1 \u-10179?\u-8704?}`, "\U0001F600"},
		{"lone surrogate", `{\rtf1 \u-10179?x}`, "�x"},
		{"symbols", `{\rtf1 \emdash\endash\bullet\lquote\rquote\ldblquote\rdblquote}`, "—–•‘’“”"},
		{"font table is dropped", `{\rtf1{\fonttbl{\f0 Arial;}}Text}`, "Text"},
		{"unknown optional destination", `{\rtf1 a{\*\foo secret}b}`, "ab"},
		{"colour table and stylesheet", `{\rtf1{\colortbl;\red1;}{\stylesheet{\s1 Normal;}}x}`, "x"},
		{"picture", `{\rtf1 a{\pict\pngblip 89504e47}b}`, "ab"},
		{"field keeps its result", `{\rtf1{\field{\*\fldinst HYPERLINK "x"}{\fldrslt shown}}}`, "shown"},
		{"binary", `{\rtf1 a\bin3 }}}b}`, "ab"},
		{"binary past the end", `{\rtf1 a\bin999999999 b}`, "a"},
		{"control word then text", `{\rtf1 \b bold\b0 text}`, "boldtext"},
		{"unbalanced close", `{\rtf1 a}}}b`, "ab"},
		{"unbalanced open", `{\rtf1 a{b{c`, "abc"},
		{"line breaks in the source", "{\\rtf1 a\r\nb\\\r\nc}", "ab\nc"},
		{"cut in a word", `{\rtf1 a\par`, "a"},
		{"cut after backslash", `{\rtf1 a\`, "a"},
		{"cut in hex", `{\rtf1 a\'4`, "a"},
		{"leading space", " \r\n{\\rtf1 x}", "x"},
		{"empty", `{\rtf1}`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RTFToText([]byte(tc.in))
			if err != nil || got != tc.want {
				t.Errorf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestRTFRefusals(t *testing.T) {
	for _, in := range []string{"", "hello", "{\\rt", "{rtf1 x}", "<html>"} {
		if _, err := RTFToText([]byte(in)); !errors.Is(err, ErrNotRTF) {
			t.Errorf("%q: %v", in, err)
		}
	}
	deep := `{\rtf1 ` + strings.Repeat("{", 101) + "x" + strings.Repeat("}", 101) + "}"
	if _, err := RTFToText([]byte(deep)); err == nil {
		t.Error("nesting of 101")
	}
	ok := `{\rtf1 ` + strings.Repeat("{", 98) + "x" + strings.Repeat("}", 98) + "}"
	if got, err := RTFToText([]byte(ok)); err != nil || got != "x" {
		t.Errorf("nesting of 99: %q %v", got, err)
	}
}

func TestRTFLimits(t *testing.T) {
	big := `{\rtf1 ` + strings.Repeat("0123456789", 300000) + "}"
	got, err := RTFToText([]byte(big))
	if err != nil || len(got) > maxRTFOut+10 || len(got) < maxRTFOut/2 {
		t.Errorf("%d bytes, %v", len(got), err)
	}
	// A long run of control words and of numbers.
	if _, err := RTFToText([]byte(`{\rtf1 \` + strings.Repeat("a", 100000) + ` x}`)); err != nil {
		t.Error(err)
	}
	if _, err := RTFToText([]byte(`{\rtf1 \u` + strings.Repeat("9", 100000) + ` x}`)); err != nil {
		t.Error(err)
	}
}

func FuzzRTFToText(f *testing.F) {
	f.Add([]byte(sampleRTF))
	f.Add([]byte(`{\rtf1\ansicpg1251 \'cf\u233?\uc2\u-10179?\u-8704?\bin5 xxxxx{\*\x{\pict a}}}`))
	f.Add([]byte(`{\rtf1{\fonttbl{\f0 x;}}\par\tab\'`))
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := RTFToText(b)
		if err == nil && len(got) > maxRTFOut+4 {
			t.Fatalf("%d bytes of text", len(got))
		}
	})
}
