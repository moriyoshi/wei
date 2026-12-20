//go:build !windows

package desktop

import (
	"sort"
	"strings"
	"unicode"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Search over the applications of the menu. A desktop entry has its name,
// generic name, description and keywords in every language its authors
// translated, and a person (or an AI) may ask in any of them; so the search
// looks at all of them, here in the guest, and only the best matches are
// sent.

const (
	maxSearchTexts = 160 // folded strings kept per entry
	maxSearchText  = 200 // bytes of one
)

// latinBase maps accented Latin letters to their base letter.
var latinBase = func() map[rune]rune {
	m := map[rune]rune{}
	for base, letters := range map[rune]string{
		'a': "àáâãäåāăąǎ", 'c': "çćĉċč", 'd': "ďđ", 'e': "èéêëēĕėęěȩ", 'g': "ĝğġģ", 'h': "ĥħ",
		'i': "ìíîïĩīĭįıǐ", 'j': "ĵ", 'k': "ķ", 'l': "ĺļľŀł", 'n': "ñńņňŉ", 'o': "òóôõöøōŏőǒ",
		'r': "ŕŗř", 's': "śŝşšș", 't': "ţťŧț", 'u': "ùúûüũūŭůűųǔ", 'w': "ŵ", 'y': "ýÿŷ", 'z': "źżž",
	} {
		for _, r := range letters {
			m[r] = base
		}
	}
	return m
}()

// fold makes text comparable across how it was written: lower case, full width
// forms as ordinary ones, katakana as hiragana, Latin letters without accents,
// and no mark between words other than a space.
func fold(s string) string {
	var b strings.Builder
	for _, r := range s {
		r = unicode.ToLower(r)
		switch {
		case r >= 0xff01 && r <= 0xff5e: // full width ASCII
			r = unicode.ToLower(r - 0xfee0)
		case r == 0x3000:
			r = ' '
		case r >= 0x30a1 && r <= 0x30f6: // katakana to hiragana
			r -= 0x60
		case r == 0x30fb || r == 0x00b7: // the middle dot between katakana words
			r = ' '
		default:
			if base, ok := latinBase[r]; ok {
				r = base
			}
		}
		if unicode.IsControl(r) {
			r = ' '
		}
		b.WriteRune(r)
	}
	return b.String()
}

// searchTexts collects what a search of an entry looks at: the names (every
// language, Name and GenericName) and the other texts (every language,
// Comment and the items of Keywords).
func searchTexts(names, gnames, comments, keywords map[string]string) (n, t []string) {
	seen := map[string]bool{}
	add := func(dst *[]string, v string) {
		v = strings.TrimSpace(fold(cleanText(unescape(v), maxSearchText)))
		if v == "" || seen[v] || len(n)+len(t) >= maxSearchTexts {
			return
		}
		seen[v] = true
		*dst = append(*dst, v)
	}
	for _, m := range []map[string]string{names, gnames} {
		for _, k := range sortedKeys(m) {
			add(&n, m[k])
		}
	}
	for _, k := range sortedKeys(comments) {
		add(&t, comments[k])
	}
	for _, k := range sortedKeys(keywords) {
		for _, w := range splitList(unescape(keywords[k])) {
			add(&t, w)
		}
	}
	return n, t
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Match classes of one query word, the best first.
const (
	mName    = iota // a name that is the word, or a name or a word of it that starts with it
	mNameIn         // a name that contains it
	mID             // the ID contains it
	mKeyword        // a keyword or category that starts with it, or is it
	mText           // a description or a longer keyword that contains it
	mNone
)

// wordClass says how well one folded word matches an entry.
func (e *Entry) wordClass(w string) int {
	best := mNone
	upd := func(c int) {
		if c < best {
			best = c
		}
	}
	for _, n := range e.names {
		switch {
		case n == w || strings.HasPrefix(n, w) || strings.Contains(n, " "+w):
			upd(mName)
		case strings.Contains(n, w):
			upd(mNameIn)
		}
	}
	if strings.Contains(fold(e.ID), w) {
		upd(mID)
	}
	for _, c := range e.Categories {
		if c = fold(c); strings.HasPrefix(c, w) || strings.Contains(c, w) && len(w) >= 4 {
			upd(mKeyword)
		}
	}
	for _, t := range e.texts {
		switch {
		case t == w || strings.HasPrefix(t, w):
			upd(mKeyword)
		case strings.Contains(t, w):
			upd(mText)
		}
	}
	return best
}

// score rates an entry for the words of a query; ok is false when a word
// matches nothing. A lower score is a better match.
func (e *Entry) score(words []string) (int, bool) {
	total := 0
	for _, w := range words {
		c := e.wordClass(w)
		if c == mNone {
			return 0, false
		}
		total += c
	}
	return total, true
}

// Found is one application of a search, with what is known about its windows.
type Found struct {
	Entry   *Entry
	Windows []uint32
}

// Find searches the entries that are shown and can be started (as Apps does)
// for q. running maps an entry's ID to the IDs of its windows. The result is
// ordered running first, then by match, then by name; total is the number of
// matches before the limit.
func Find(entries []*Entry, q api.DesktopAppsQuery, running map[string][]uint32) (found []Found, total int) {
	words := strings.Fields(fold(q.Query))
	type hit struct {
		f     Found
		score int
		run   bool
	}
	var hits []hit
	for _, e := range entries {
		if e.Hidden != "" || e.Terminal {
			continue
		}
		w := running[e.ID]
		if q.Running && len(w) == 0 {
			continue
		}
		sc, ok := e.score(words)
		if !ok {
			continue
		}
		hits = append(hits, hit{Found{e, w}, sc, len(w) > 0})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.run != b.run {
			return a.run
		}
		if a.score != b.score {
			return a.score < b.score
		}
		an, bn := strings.ToLower(a.f.Entry.Name), strings.ToLower(b.f.Entry.Name)
		if an != bn {
			return an < bn
		}
		return a.f.Entry.ID < b.f.Entry.ID
	})
	total = len(hits)
	limit := q.Limit
	if limit <= 0 {
		limit = api.DefaultAppsLimit
	}
	for i := 0; i < len(hits) && i < limit; i++ {
		found = append(found, hits[i].f)
	}
	return found, total
}

// AppOf is the full description of an entry for a search reply.
func AppOf(f Found) api.DesktopApp {
	e := f.Entry
	return api.DesktopApp{
		ID: e.ID, Name: e.Name, Comment: e.Comment, GenericName: e.GenericName,
		Categories: e.Categories, Keywords: e.Keywords,
		Running: len(f.Windows) > 0, Windows: capWindows(f.Windows),
	}
}

const maxAppWindows = 16

func capWindows(w []uint32) []uint32 {
	if len(w) > maxAppWindows {
		w = w[:maxAppWindows]
	}
	return w
}
