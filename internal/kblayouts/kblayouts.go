// Package kblayouts is the list of the keyboard layouts a desktop can have: the
// layouts and variants of xkeyboard-config, by the name xkb gives them
// ("de", "de(nodeadkeys)", "us", "jp"). It is small and has no keymap data (that
// is in internal/screen/compositor/keymaps, in the guest's agent): the daemon,
// the command line and the page use it to list and to validate names.
package kblayouts

import (
	"fmt"
	"sort"
	"strings"
)

// Layout is one entry of the list.
type Layout struct {
	// ID is xkb's name of the layout and variant: "de" or "de(nodeadkeys)".
	ID string
	// Description is the English name xkeyboard-config gives it ("German (no dead keys)").
	Description string
	// Indicator is the short name a keyboard indicator shows ("de").
	Indicator string
	// Languages are ISO 639-3 codes and Countries ISO 3166 ones, space separated.
	Languages, Countries string
	// Extra is true for the layouts of evdev.extras.xml (non-standard, for
	// special purposes): they are valid but a person is not shown them first.
	Extra bool
}

// LanguageList and CountryList split the fields.
//
// LanguageList carries the ISO 639-3 codes of the table and, where there is
// one, the ISO 639-1 code after each ("deu", "de"), so that a client can match
// the two-letter codes of a browser or a locale without a table of its own.
func (l Layout) LanguageList() []string {
	var out []string
	for _, c := range strings.Fields(l.Languages) {
		out = append(out, c)
		out = append(out, iso1[c]...)
	}
	return out
}
func (l Layout) CountryList() []string { return strings.Fields(l.Countries) }

// Default is the layout of a machine whose locale says nothing: the one a
// desktop has had since it was first made.
const Default = "us"

// All returns every layout, sorted by ID.
func All() []Layout { return table }

var index map[string]int

func init() {
	index = make(map[string]int, len(table))
	for i, l := range table {
		index[l.ID] = i
	}
}

// Lookup finds a layout by its ID.
func Lookup(id string) (Layout, bool) {
	i, ok := index[id]
	if !ok {
		return Layout{}, false
	}
	return table[i], true
}

// Validate says what is wrong with a name, naming the field.
func Validate(field, id string) error {
	if id == "" {
		return fmt.Errorf("%s: the keyboard layout is empty", field)
	}
	if _, ok := index[id]; ok {
		return nil
	}
	return fmt.Errorf("%s: %q is not a keyboard layout (use xkb's name, such as \"de\" or \"de(nodeadkeys)\"; the list is GET /keyboard-layouts)", field, sanitize(id))
}

func sanitize(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

// IDs returns the IDs in order.
func IDs() []string {
	out := make([]string, len(table))
	for i, l := range table {
		out[i] = l.ID
	}
	return out
}

var _ = sort.Strings

// localeOverrides are the places where language and country pick the wrong
// layout or none: the Spanish of Latin America has its own layout.
var localeOverrides = map[string]string{
	"es_MX": "latam", "es_AR": "latam", "es_CL": "latam", "es_CO": "latam", "es_PE": "latam", "es_VE": "latam",
	"es_UY": "latam", "es_EC": "latam", "es_BO": "latam", "es_PY": "latam", "es_GT": "latam", "es_CR": "latam",
	"es_PA": "latam", "es_DO": "latam", "es_HN": "latam", "es_NI": "latam", "es_SV": "latam", "es_419": "latam",
	"nb": "no", "nn": "no", "nb_NO": "no", "nn_NO": "no", "no_NO": "no",
}

// ForLocale infers a layout from a locale such as "de_CH.UTF-8" or "ja_JP":
// the layout whose language indicator is the locale's language and whose
// countries include its country, a layout of the language alone when no
// country matches, and Default when the locale says nothing ("C", "POSIX", an
// unknown language). The result is always in the list.
func ForLocale(locale string) string {
	loc := locale
	if i := strings.IndexAny(loc, ".@"); i >= 0 {
		loc = loc[:i]
	}
	lang, country, _ := strings.Cut(loc, "_")
	lang = strings.ToLower(lang)
	if lang == "" || lang == "c" || lang == "posix" {
		return Default
	}
	country = strings.ToUpper(country)
	if id, ok := localeOverrides[lang+"_"+country]; ok {
		return id
	}
	if id, ok := localeOverrides[lang]; ok {
		return id
	}
	l3 := iso3[lang]
	best, bestScore := "", 0
	for _, l := range table {
		if l.Extra {
			continue
		}
		if l.Indicator != lang && (l3 == "" || !strings.Contains(" "+l.Languages+" ", " "+l3+" ")) {
			continue
		}
		score := 2
		if country != "" && strings.Contains(" "+l.Countries+" ", " "+country+" ") {
			score += 4
			if !strings.Contains(l.Countries, " ") {
				score++ // the layout of that country alone, not of a dozen
			}
		}
		if l.ID == lang {
			score++
		}
		if strings.Contains(l.ID, "(") {
			score-- // the plain layout of a language before its variants
		}
		if score > bestScore {
			best, bestScore = l.ID, score
		}
	}
	if best == "" {
		return Default
	}
	return best
}

// iso3 maps the ISO 639-1 language of a locale to the ISO 639-3 code the list uses.
var iso3 = map[string]string{
	"af": "afr", "am": "amh", "ar": "ara", "az": "aze", "be": "bel", "bg": "bul", "bn": "ben", "bs": "bos", "ca": "cat",
	"cs": "ces", "cy": "cym", "da": "dan", "de": "deu", "dv": "div", "dz": "dzo", "el": "ell", "en": "eng", "eo": "epo",
	"es": "spa", "et": "est", "eu": "eus", "fa": "fas", "fi": "fin", "fo": "fao", "fr": "fra", "ga": "gle", "gd": "gla",
	"gl": "glg", "gu": "guj", "he": "heb", "hi": "hin", "hr": "hrv", "hu": "hun", "hy": "hye", "id": "ind", "is": "isl",
	"it": "ita", "ja": "jpn", "ka": "kat", "kk": "kaz", "km": "khm", "kn": "kan", "ko": "kor", "ku": "kur", "ky": "kir",
	"lo": "lao", "lt": "lit", "lv": "lav", "mk": "mkd", "ml": "mal", "mn": "mon", "mr": "mar", "ms": "msa", "mt": "mlt",
	"my": "mya", "nb": "nor", "ne": "nep", "nl": "nld", "nn": "nno", "no": "nor", "pa": "pan", "pl": "pol", "ps": "pus",
	"pt": "por", "ro": "ron", "ru": "rus", "si": "sin", "sk": "slk", "sl": "slv", "sq": "sqi", "sr": "srp", "sv": "swe",
	"sw": "swa", "ta": "tam", "te": "tel", "tg": "tgk", "th": "tha", "tk": "tuk", "tr": "tur", "uk": "ukr", "ur": "urd",
	"uz": "uzb", "vi": "vie", "zh": "zho",
}

// iso1 is iso3 the other way round (a three-letter code can have several).
var iso1 = func() map[string][]string {
	m := map[string][]string{}
	for k, v := range iso3 {
		m[v] = append(m[v], k)
	}
	for _, v := range m {
		sort.Strings(v)
	}
	return m
}()
