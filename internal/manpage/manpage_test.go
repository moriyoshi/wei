package manpage

import (
	"strings"
	"testing"
)

func TestRoff(t *testing.T) {
	p := Page{
		Name: "prog", Section: "1", Version: "1.2.3", Date: "2026-01-02", Title: "does a thing",
		Synopsis:    []string{"prog [options] <file> ..."},
		Description: "First paragraph, with a back\\slash.\n\n.starts with a dot and 'quotes'\n\n- one item\n- another item\n\n  indented example\n  second line",
		Options:     []Option{{Names: []string{"-v", "--verbose"}, Help: "Say more."}, {Names: []string{"--out"}, Arg: "FILE", Help: "Write to FILE.", Default: "a-b"}},
		Commands:    []Command{{Name: "sub cmd", Usage: "[options]", Help: "Does -x things.", Options: []Option{{Names: []string{"-x"}, Help: "Extra."}}}},
		Sections:    []Section{{Title: "Files", Text: "- /etc/prog: settings."}},
		SeeAlso:     []string{"other(8)", "/usr/share/doc/prog/x.md"},
	}
	got := p.Roff()
	for _, want := range []string{
		`.TH "PROG" 1 "2026-01-02" "prog 1.2.3" "prog manual"`,
		`prog \- does a thing`,
		`\fBprog\fR [options] <file> ...`,
		`.SH "OPTIONS"`,
		`\fB\-v\fR, \fB\-\-verbose\fR`,
		`\fB\-\-out\fR=\fIFILE\fR`,
		`(default: a-b)`,
		`.SS "sub cmd"`,
		`\fBprog sub cmd\fR [options]`,
		`Does \-x things.`,
		`back\eslash`,
		`\&.starts with a dot and 'quotes'`,
		".IP \\(bu 2\none item\n",
		".EX\nindented example\nsecond line\n.EE",
		`.IP \(bu 2`,
		`.BR "other" "(8),"`,
		`.IR "/usr/share/doc/prog/x.md" ""`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the page lacks %q:\n%s", want, got)
		}
	}
	// No line other than a request starts with a dot or an apostrophe.
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, ".") && !strings.HasPrefix(l, ".\\\"") && !isRequest(l) {
			t.Errorf("line %q would be read as a request", l)
		}
	}
}

func isRequest(l string) bool {
	for _, r := range []string{".TH ", ".SH ", ".SS ", ".TP", ".PP", ".br", ".IP ", ".EX", ".EE", ".BR ", ".IR "} {
		if strings.HasPrefix(l, r) {
			return true
		}
	}
	return false
}

func TestDateFromEpoch(t *testing.T) {
	for in, want := range map[string]string{"0": "1970-01-01", "1700000000": "2023-11-14", "": "", "x": "", "-1": ""} {
		if got := DateFromEpoch(in); got != want {
			t.Errorf("DateFromEpoch(%q) = %q, want %q", in, got, want)
		}
	}
}
