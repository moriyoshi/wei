//go:build !windows

// Package desktop is the program that draws the machine's graphical desktop:
// it runs as an ordinary user (never root), hosts the Wayland compositor and
// the SPICE server, starts applications and answers the agent server over a
// control socket. This file reads the desktop entries (.desktop files) that
// say which applications exist.
package desktop

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Limits on what is read from the guest's files.
const (
	maxEntryKeys  = 400 // localized keys of one kind that an entry may have
	maxKeywords   = 16
	maxCategories = 12
	maxEntryBytes = 64 << 10
	maxEntryFiles = 20000
	maxEntryDepth = 6
)

// Entry is one application read from a desktop entry.
type Entry struct {
	ID       string // desktop file ID ("org.gnome.gedit"), the key for launching
	Path     string
	Name     string
	Comment  string
	Icon     string
	Exec     string
	TryExec  string
	WorkDir  string
	Terminal bool

	GenericName    string
	Categories     []string
	Keywords       []string // in the user's language
	StartupWMClass string

	// names and texts are what a search looks at, folded (see fold): the names
	// and generic names in every language, and the descriptions and keywords
	// in every language. They are not sent anywhere.
	names, texts []string

	// Hidden is set when the entry must not be shown, with the reason.
	Hidden string
}

// Locales turns the environment's language settings into the ordered list of
// locale names the entry keys are matched against, most specific first, such
// as ["ja_JP", "ja"]. Names are in the form lang_COUNTRY@MODIFIER; the
// encoding after the dot is ignored.
func Locales(lcAll, lcMessages, language, lang string) []string {
	var raw []string
	switch {
	case lcAll == "C" || lcAll == "POSIX" || (lcAll == "" && (lcMessages == "C" || lcMessages == "POSIX")) || (lcAll == "" && lcMessages == "" && (lang == "C" || lang == "POSIX")):
		return nil
	}
	if language != "" {
		raw = append(raw, strings.Split(language, ":")...)
	}
	for _, v := range []string{lcAll, lcMessages, lang} {
		if v != "" {
			raw = append(raw, v)
			break
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, r := range raw {
		for _, l := range expandLocale(r) {
			if !seen[l] {
				seen[l] = true
				out = append(out, l)
			}
		}
	}
	return out
}

// expandLocale returns lang_COUNTRY@MOD, lang_COUNTRY, lang@MOD, lang.
func expandLocale(l string) []string {
	if l == "" || l == "C" || l == "POSIX" {
		return nil
	}
	mod := ""
	if i := strings.IndexByte(l, '@'); i >= 0 {
		l, mod = l[:i], l[i:]
	}
	if i := strings.IndexByte(l, '.'); i >= 0 {
		l = l[:i]
	}
	lang, country := l, ""
	if i := strings.IndexByte(l, '_'); i >= 0 {
		lang, country = l[:i], l[i:]
	}
	if lang == "" {
		return nil
	}
	var out []string
	if country != "" && mod != "" {
		out = append(out, lang+country+mod)
	}
	if country != "" {
		out = append(out, lang+country)
	}
	if mod != "" {
		out = append(out, lang+mod)
	}
	return append(out, lang)
}

// unescape applies the desktop entry string escapes.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 's':
			b.WriteByte(' ')
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case '\\':
			b.WriteByte('\\')
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// cleanText makes a string safe to show: valid UTF-8, no control characters,
// at most max bytes.
func cleanText(s string, max int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > max {
		s = s[:max]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// ParseEntry reads one desktop entry. locales come from Locales.
func ParseEntry(r io.Reader, locales []string) (*Entry, error) {
	br := bufio.NewReader(io.LimitReader(r, maxEntryBytes+1))
	e := &Entry{}
	in := false
	typ := ""
	var noDisplay, hidden bool
	var only, not []string
	names := map[string]string{}
	comments := map[string]string{}
	gnames := map[string]string{}
	keywords := map[string]string{}
	var categories []string
	total := 0
	for {
		line, err := br.ReadString('\n')
		total += len(line)
		if total > maxEntryBytes {
			return nil, fmt.Errorf("entry is larger than %d bytes", maxEntryBytes)
		}
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			if strings.HasPrefix(line, "[") {
				in = line == "[Desktop Entry]"
			} else if in {
				k, v, ok := strings.Cut(line, "=")
				if ok {
					k, v = strings.TrimSpace(k), strings.TrimLeft(v, " \t")
					switch {
					case k == "Type":
						typ = v
					case k == "Name" || strings.HasPrefix(k, "Name["):
						names[k] = v
					case k == "Comment" || strings.HasPrefix(k, "Comment["):
						comments[k] = v
					case k == "GenericName" || strings.HasPrefix(k, "GenericName["):
						if len(gnames) < maxEntryKeys {
							gnames[k] = v
						}
						if k == "GenericName" {
							if _, ok := names["GenericName"]; !ok {
								names["GenericName"] = v
							}
						}
					case k == "Keywords" || strings.HasPrefix(k, "Keywords["):
						if len(keywords) < maxEntryKeys {
							keywords[k] = v
						}
					case k == "Categories":
						categories = splitList(v)
					case k == "StartupWMClass":
						e.StartupWMClass = cleanText(unescape(v), 200)
					case k == "Exec":
						e.Exec = v
					case k == "TryExec":
						e.TryExec = unescape(v)
					case k == "Icon":
						e.Icon = unescape(v)
					case k == "Path":
						e.WorkDir = unescape(v)
					case k == "NoDisplay":
						noDisplay = v == "true"
					case k == "Hidden":
						hidden = v == "true"
					case k == "Terminal":
						e.Terminal = v == "true"
					case k == "OnlyShowIn":
						only = splitList(v)
					case k == "NotShowIn":
						not = splitList(v)
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	if typ != "Application" {
		return nil, fmt.Errorf("the Type key is %q, not Application", typ)
	}
	pick := func(m map[string]string, key string) string {
		for _, l := range locales {
			if v, ok := m[key+"["+l+"]"]; ok && v != "" {
				return unescape(v)
			}
		}
		return unescape(m[key])
	}
	e.Name = cleanText(pick(names, "Name"), api.MaxDesktopTextLen)
	if e.Name == "" {
		e.Name = cleanText(unescape(names["GenericName"]), api.MaxDesktopTextLen)
	}
	e.Comment = cleanText(pick(comments, "Comment"), api.MaxDesktopTextLen)
	e.GenericName = cleanText(pick(gnames, "GenericName"), api.MaxDesktopTextLen)
	e.Keywords = splitCleanList(pick(keywords, "Keywords"), maxKeywords, 64)
	for _, c := range categories {
		if c = cleanText(c, 40); c != "" && len(e.Categories) < maxCategories {
			e.Categories = append(e.Categories, c)
		}
	}
	e.names, e.texts = searchTexts(names, gnames, comments, keywords)
	e.Icon = cleanText(e.Icon, 256)
	if e.Name == "" {
		return nil, fmt.Errorf("no Name")
	}
	if strings.TrimSpace(e.Exec) == "" {
		return nil, fmt.Errorf("no Exec")
	}
	switch {
	case hidden:
		e.Hidden = "Hidden=true"
	case noDisplay:
		e.Hidden = "NoDisplay=true"
	case len(only) > 0 && !containsAny(only, showIn):
		e.Hidden = "OnlyShowIn does not include " + strings.Join(showIn, ":")
	case containsAny(not, showIn):
		e.Hidden = "NotShowIn includes " + strings.Join(showIn, ":")
	}
	return e, nil
}

// CurrentDesktop is what XDG_CURRENT_DESKTOP says for programs we start.
const CurrentDesktop = "Wei"

// showIn is the desktop names OnlyShowIn and NotShowIn are matched against:
// ours, or in `desktop apps --session`, those of the session whose menu is
// listed.
var showIn = []string{CurrentDesktop}

func containsAny(l, of []string) bool {
	for _, x := range of {
		if contains(l, x) {
			return true
		}
	}
	return false
}

func splitList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ";") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// ExecArgs turns an Exec value into an argument vector without a shell: the
// quoting rules of the specification, then field codes. Codes that stand for
// files or URLs expand to nothing (nothing is passed); %i becomes
// "--icon NAME", %c the name and %k the path of the entry.
func ExecArgs(e *Entry) ([]string, error) {
	toks, err := splitExec(e.Exec)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range toks {
		if t == "%i" {
			if e.Icon != "" {
				out = append(out, "--icon", e.Icon)
			}
			continue
		}
		if t == "%f" || t == "%F" || t == "%u" || t == "%U" {
			continue
		}
		var b strings.Builder
		for i := 0; i < len(t); i++ {
			if t[i] != '%' {
				b.WriteByte(t[i])
				continue
			}
			i++
			if i == len(t) {
				return nil, fmt.Errorf("the Exec key ends with a lone %%")
			}
			switch t[i] {
			case '%':
				b.WriteByte('%')
			case 'c':
				b.WriteString(e.Name)
			case 'k':
				b.WriteString(e.Path)
			case 'f', 'F', 'u', 'U', 'd', 'D', 'n', 'N', 'v', 'm', 'i':
				// embedded in a longer word: nothing to put there
			default:
				return nil, fmt.Errorf("unknown field code %%%c in Exec", t[i])
			}
		}
		out = append(out, b.String())
	}
	if len(out) == 0 || out[0] == "" {
		return nil, fmt.Errorf("the Exec key is empty")
	}
	return out, nil
}

// splitExec splits on unquoted white space; inside double quotes \" \` \$ \\
// are escapes. (Entry strings were already unescaped once by the file
// format, which for Exec the specification applies as "\\\\" for backslash;
// we undo only that.)
func splitExec(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	have, inQ := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQ:
			switch c {
			case '"':
				inQ = false
			case '\\':
				if i+1 < len(s) && strings.IndexByte("\"`$\\", s[i+1]) >= 0 {
					i++
					cur.WriteByte(s[i])
				} else {
					cur.WriteByte(c)
				}
			default:
				cur.WriteByte(c)
			}
		case c == '"':
			inQ, have = true, true
		case c == ' ' || c == '\t':
			if have {
				out = append(out, cur.String())
				cur.Reset()
				have = false
			}
		case c == '\\' && i+1 < len(s) && s[i+1] == '\\':
			// "\\" in the file is one backslash
			i++
			cur.WriteByte('\\')
			have = true
		default:
			cur.WriteByte(c)
			have = true
		}
	}
	if inQ {
		return nil, fmt.Errorf("unterminated quote in Exec")
	}
	if have {
		out = append(out, cur.String())
	}
	return out, nil
}

// DataDirs returns the application directories for an environment, in
// precedence order.
func DataDirs(home, dataHome, dataDirs string) []string {
	if dataHome == "" && home != "" {
		dataHome = filepath.Join(home, ".local", "share")
	}
	if dataDirs == "" {
		dataDirs = "/usr/local/share:/usr/share"
	}
	var out []string
	if dataHome != "" {
		out = append(out, filepath.Join(dataHome, "applications"))
	}
	for _, d := range strings.Split(dataDirs, ":") {
		if d != "" && filepath.IsAbs(d) {
			out = append(out, filepath.Join(d, "applications"))
		}
	}
	return out
}

func validID(id string) bool {
	if id == "" || len(id) > 200 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._+-", r)) {
			return false
		}
	}
	return true
}

// Scan reads every desktop entry below dirs. The first entry for an ID wins,
// as in the specification. Unreadable and malformed files are skipped; they
// are reported in skipped so a log can say why an application is missing.
func Scan(dirs, locales []string, lookPath func(string) (string, error)) (entries []*Entry, skipped []string) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	seen := map[string]bool{}
	files := 0
	for _, dir := range dirs {
		root := filepath.Clean(dir)
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			if d.IsDir() {
				if strings.Count(rel, string(filepath.Separator)) >= maxEntryDepth {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".desktop") {
				return nil
			}
			files++
			if files > maxEntryFiles {
				return filepath.SkipAll
			}
			id := strings.ReplaceAll(strings.TrimSuffix(rel, ".desktop"), string(filepath.Separator), "-")
			if !validID(id) {
				skipped = append(skipped, rel+": unusable file name")
				return nil
			}
			if seen[id] {
				return nil
			}
			seen[id] = true // a later directory never overrides, even if this one is hidden
			f, err := os.Open(p)
			if err != nil {
				skipped = append(skipped, rel+": "+err.Error())
				return nil
			}
			st, serr := f.Stat()
			if serr != nil || !st.Mode().IsRegular() {
				f.Close()
				skipped = append(skipped, rel+": not a regular file")
				return nil
			}
			e, err := ParseEntry(f, locales)
			f.Close()
			if err != nil {
				skipped = append(skipped, rel+": "+err.Error())
				return nil
			}
			e.ID, e.Path = id, p
			if e.Hidden == "" && e.TryExec != "" {
				if _, err := lookPath(e.TryExec); err != nil {
					e.Hidden = "TryExec " + e.TryExec + " not found"
				}
			}
			if e.Hidden == "" {
				if args, err := ExecArgs(e); err != nil {
					e.Hidden = err.Error()
				} else if _, err := lookPath(args[0]); err != nil {
					e.Hidden = "program " + args[0] + " not found"
				}
			}
			entries = append(entries, e)
			return nil
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name)
		if a != b {
			return a < b
		}
		return entries[i].ID < entries[j].ID
	})
	return entries, skipped
}

// Apps is what the interface lists: entries that are shown and can be
// started. Terminal programs are left out: nothing here can host a terminal
// for them, and launching one by id says so.
func Apps(entries []*Entry) []api.DesktopApp {
	out := []api.DesktopApp{}
	for _, e := range entries {
		if e.Hidden != "" || e.Terminal {
			continue
		}
		out = append(out, api.DesktopApp{ID: e.ID, Name: e.Name, Comment: e.Comment})
		if len(out) >= api.MaxDesktopApps {
			break
		}
	}
	return out
}

// splitCleanList splits a ;-separated list (with \; escapes undone by
// unescape beforehand) into at most n cleaned items of at most max bytes.
func splitCleanList(v string, n, max int) []string {
	var out []string
	for _, x := range splitList(v) {
		if x = cleanText(x, max); x != "" {
			out = append(out, x)
			if len(out) >= n {
				break
			}
		}
	}
	return out
}
