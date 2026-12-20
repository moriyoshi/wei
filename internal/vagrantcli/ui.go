package vagrantcli

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
)

// masker hides secret values. Every string the CLI prints goes through it, so
// that a value from config.vagrant.sensitive, a sensitive environment variable
// or a sensitive argument can't reach the screen by any route (a guest's
// output, an error message, a host command's output).
type masker struct {
	mu      sync.Mutex
	secrets []string
}

// Add registers secrets. Empty ones are ignored. A multi-line secret also
// registers each of its lines, since output is masked line by line.
func (m *masker) Add(secrets ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	add := func(s string) {
		if s == "" {
			return
		}
		for _, have := range m.secrets {
			if have == s {
				return
			}
		}
		m.secrets = append(m.secrets, s)
	}
	for _, s := range secrets {
		add(s)
		if strings.Contains(s, "\n") {
			for _, l := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") {
				if l = strings.TrimSpace(l); len(l) >= 3 {
					add(l)
				}
			}
		}
	}
}

// Apply replaces every secret in s, longest first.
func (m *masker) Apply(s string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.secrets) == 0 {
		return s
	}
	list := append([]string(nil), m.secrets...)
	for i := 1; i < len(list); i++ { // insertion sort, longest first: lists are short
		for j := i; j > 0 && len(list[j]) > len(list[j-1]); j-- {
			list[j], list[j-1] = list[j-1], list[j]
		}
	}
	for _, sec := range list {
		s = strings.ReplaceAll(s, sec, api.RedactedValue)
	}
	return s
}

// cleanText makes untrusted text (a guest's output) safe to show: it removes
// terminal escape sequences, control characters and text-direction overrides,
// which could move the cursor, set the window title or hide what was printed.
// With keepColor, colour sequences (SGR) stay.
func cleanText(s string, keepColor bool) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == 0x1b:
			end := escapeEnd(s, i)
			if keepColor && end-i >= 3 && s[i+1] == '[' && s[end-1] == 'm' && onlyParams(s[i+2:end-1]) {
				b.WriteString(s[i:end])
			}
			i = end
			continue
		case c == '\t' || c == '\n':
			b.WriteByte(c)
		case c < 0x20 || c == 0x7f:
			// dropped
		case c < utf8.RuneSelf:
			b.WriteByte(c)
		default:
			r, n := utf8.DecodeRuneInString(s[i:])
			switch {
			case r == utf8.RuneError && n == 1:
				b.WriteRune('�')
			case r >= 0x80 && r <= 0x9f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f:
				// C1 controls and bidirectional overrides
			default:
				b.WriteString(s[i : i+n])
			}
			i += n
			continue
		}
		i++
	}
	return b.String()
}

func onlyParams(s string) bool {
	for i := 0; i < len(s); i++ {
		if !(s[i] >= '0' && s[i] <= '9' || s[i] == ';') {
			return false
		}
	}
	return true
}

// escapeEnd returns the index just after the escape sequence that starts at
// s[i] (an ESC). A sequence that is cut off ends at the end of the string.
func escapeEnd(s string, i int) int {
	if i+1 >= len(s) {
		return len(s)
	}
	switch s[i+1] {
	case '[': // CSI: parameters, then a final byte 0x40-0x7e
		j := i + 2
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x3f {
			j++
		}
		if j < len(s) {
			j++
		}
		return j
	case ']', 'P', 'X', '^', '_': // OSC, DCS and friends: end at BEL or ST
		j := i + 2
		for j < len(s) {
			if s[j] == 0x07 {
				return j + 1
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2
			}
			j++
		}
		return len(s)
	}
	// ESC followed by intermediate bytes and one final byte
	j := i + 1
	for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
		j++
	}
	if j < len(s) {
		j++
	}
	return j
}

// ui prints what the user sees, in Vagrant's style. All methods are safe for
// concurrent use, and a line is never split by another: machines that work in
// parallel interleave by line.
type ui struct {
	mu     sync.Mutex
	out    io.Writer
	err    io.Writer
	color  bool
	mr     bool // --machine-readable
	stamp  bool // --timestamp
	now    func() time.Time
	mask   *masker
	onceMu sync.Mutex
	once   map[string]bool
}

func newUI(out, err io.Writer, color, mr, stamp bool, now func() time.Time) *ui {
	return &ui{out: out, err: err, color: color, mr: mr, stamp: stamp, now: now, mask: &masker{}, once: map[string]bool{}}
}

const (
	cReset  = "\x1b[0m"
	cRed    = "\x1b[31m"
	cGreen  = "\x1b[32m"
	cYellow = "\x1b[33m"
	cBold   = "\x1b[1m"
)

func (u *ui) paint(code, s string) string {
	if !u.color || s == "" {
		return s
	}
	return code + s + cReset
}

// mrEscape encodes a field of a machine-readable record.
func mrEscape(s string) string {
	s = strings.ReplaceAll(s, ",", "%!(VAGRANT_COMMA)")
	s = strings.ReplaceAll(s, "\r", "\\r")
	return strings.ReplaceAll(s, "\n", "\\n")
}

// Record writes one machine-readable line: timestamp, target, type, data....
// In normal mode it does nothing.
func (u *ui) Record(target, typ string, data ...string) {
	if !u.mr {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	fields := []string{fmt.Sprint(u.now().Unix()), mrEscape(u.mask.Apply(target)), mrEscape(typ)}
	for _, d := range data {
		fields = append(fields, mrEscape(u.mask.Apply(d)))
	}
	fmt.Fprintln(u.out, strings.Join(fields, ","))
}

func (u *ui) stampPrefix() string {
	if !u.stamp {
		return ""
	}
	return u.now().Format("2006-01-02T15:04:05-07:00") + " "
}

// write prints text line by line to w, adding prefix to each line.
func (u *ui) write(w io.Writer, prefix, text string) {
	text = u.mask.Apply(text)
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		fmt.Fprintf(w, "%s%s%s\n", u.stampPrefix(), prefix, line)
	}
}

// writeBlock prints a message that may have several lines: the first one with
// prefix, the others indented, so that a list of problems isn't a column of
// "Error:" words.
func (u *ui) writeBlock(w io.Writer, prefix, text string) {
	text = u.mask.Apply(text)
	for i, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		p := prefix
		if i > 0 {
			p = "  "
		}
		fmt.Fprintf(w, "%s%s%s\n", u.stampPrefix(), p, line)
	}
}

func targetPrefix(target string) string {
	if target == "" {
		return ""
	}
	return target + ": "
}

// Info prints "==> target: message".
func (u *ui) Info(target, msg string) {
	if u.mr {
		u.Record(target, "ui", "info", msg)
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.write(u.out, u.paint(cBold+cGreen, "==> "+targetPrefix(target)), msg)
}

// Detail prints "    target: line", for output of provisioners and commands.
func (u *ui) Detail(target, line string, stderr bool) {
	if u.mr {
		u.Record(target, "ui", map[bool]string{false: "detail", true: "error"}[stderr], line)
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	prefix := "    " + targetPrefix(target)
	if stderr {
		// colour only the text, so that the prefix stays easy to read
		line = u.paint(cRed, u.mask.Apply(line))
	}
	u.write(u.out, prefix, line)
}

// Say prints plain text on stdout.
func (u *ui) Say(text string) {
	if u.mr {
		u.Record("", "ui", "info", text)
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.write(u.out, "", text)
}

// Raw prints text exactly (after masking), with no prefix or timestamp, and
// not as a record: for ssh-config and other output that is meant to be piped.
func (u *ui) Raw(text string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprint(u.out, u.mask.Apply(text))
}

// Warn prints a warning on stderr.
func (u *ui) Warn(target, msg string) {
	if u.mr {
		u.Record(target, "ui", "warn", msg)
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.writeBlock(u.err, u.paint(cYellow, targetPrefix(target)+"Warning: "), msg)
}

// WarnOnce prints a warning the first time its key is seen.
func (u *ui) WarnOnce(key, target, msg string) {
	u.onceMu.Lock()
	seen := u.once[key]
	u.once[key] = true
	u.onceMu.Unlock()
	if !seen {
		u.Warn(target, msg)
	}
}

// Error prints an error on stderr.
func (u *ui) Error(msg string) {
	if u.mr {
		u.Record("", "error-exit", "Error", msg)
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.writeBlock(u.err, u.paint(cRed, "Error: "), msg)
}

// ErrorLines prints an error that has several lines, such as a list of
// problems in the Vagrantfile, without repeating the heading on each.
func (u *ui) ErrorLines(heading string, lines []string) {
	if u.mr {
		u.Record("", "error-exit", "Error", heading+"\n"+strings.Join(lines, "\n"))
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.write(u.err, u.paint(cRed, "Error: "), heading)
	for _, l := range lines {
		u.write(u.err, "  ", l)
	}
}

// Prompt writes a question without a newline, to stdout.
func (u *ui) Prompt(text string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprint(u.out, u.mask.Apply(text))
}
