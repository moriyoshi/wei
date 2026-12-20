//go:build !windows

package desktop

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

const firefoxEntry = `[Desktop Entry]
Type=Application
Name=Firefox Web Browser
Name[ja]=Firefox ウェブ・ブラウザー
GenericName=Web Browser
GenericName[ja]=ウェブ・ブラウザー
GenericName[de]=Webbrowser
Comment=Browse the World Wide Web
Comment[fr]=Naviguer sur le Web
Keywords=Internet;WWW;Browser;Web;Explorer;
Keywords[ja]=インターネット;ウェブ;
Categories=GTK;Network;WebBrowser;
StartupWMClass=firefox-esr
Exec=firefox-esr %u
`

const editorEntry = `[Desktop Entry]
Type=Application
Name=Text Editor
Name[ja]=テキストエディター
Name[fr]=Éditeur de texte
Comment=Edit text files
Categories=GNOME;GTK;Utility;TextEditor;
Keywords=text;editor;plain;
Exec=gnome-text-editor %U
`

const calcEntry = `[Desktop Entry]
Type=Application
Name=Calculator
Name[ja]=電卓
Comment=Perform arithmetic
Categories=Utility;Calculator;
Exec=calc
`

func entryOf(t *testing.T, id, body string) *Entry {
	t.Helper()
	e, err := ParseEntry(strings.NewReader(body), []string{"en"})
	if err != nil {
		t.Fatal(err)
	}
	e.ID = id
	return e
}

func testEntries(t *testing.T) []*Entry {
	hidden := entryOf(t, "hidden", "[Desktop Entry]\nType=Application\nName=Browser Secret\nNoDisplay=true\nExec=x\n")
	term := entryOf(t, "vim", "[Desktop Entry]\nType=Application\nName=Vim Browser Editor\nTerminal=true\nExec=vim\n")
	return []*Entry{
		entryOf(t, "org.mozilla.firefox", firefoxEntry), entryOf(t, "org.gnome.TextEditor", editorEntry),
		entryOf(t, "org.gnome.Calculator", calcEntry), hidden, term,
	}
}

func idsOf(f []Found) []string {
	var out []string
	for _, x := range f {
		out = append(out, x.Entry.ID)
	}
	return out
}

func TestParseEntryKeepsWhatASearchNeeds(t *testing.T) {
	e := entryOf(t, "org.mozilla.firefox", firefoxEntry)
	if e.GenericName != "Web Browser" || e.StartupWMClass != "firefox-esr" ||
		!reflect.DeepEqual(e.Categories, []string{"GTK", "Network", "WebBrowser"}) ||
		!reflect.DeepEqual(e.Keywords, []string{"Internet", "WWW", "Browser", "Web", "Explorer"}) {
		t.Fatalf("%+v", e)
	}
	// the user's language is picked for what is shown, and every language is searched
	ja, _ := ParseEntry(strings.NewReader(firefoxEntry), []string{"ja"})
	if ja.GenericName != "ウェブ・ブラウザー" || !reflect.DeepEqual(ja.Keywords, []string{"インターネット", "ウェブ"}) {
		t.Fatalf("%+v", ja)
	}
	if len(e.names) < 4 || len(e.texts) < 6 {
		t.Fatalf("names %q texts %q", e.names, e.texts)
	}
}

func TestParseEntryLimitsAndCleansWhatItKeeps(t *testing.T) {
	var b strings.Builder
	b.WriteString("[Desktop Entry]\nType=Application\nName=X\nExec=x\nStartupWMClass=" + strings.Repeat("w", 5000) + "\n")
	b.WriteString("Categories=" + strings.Repeat("Cat\x01egory;", 100) + "\n")
	b.WriteString("Keywords=" + strings.Repeat("kéy\x1b;", 100) + "\n")
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&b, "Name[x%d]=n%d\nComment[x%d]=c%d\nKeywords[x%d]=k%d\n", i, i, i, i, i, i)
	}
	e, err := ParseEntry(strings.NewReader(b.String()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(e.StartupWMClass) > 200 || len(e.Categories) > maxCategories || len(e.Keywords) > maxKeywords {
		t.Fatalf("%d %d %d", len(e.StartupWMClass), len(e.Categories), len(e.Keywords))
	}
	for _, s := range append(append([]string{}, e.Categories...), e.Keywords...) {
		if strings.ContainsAny(s, "\x01\x1b") || len(s) > 64 {
			t.Fatalf("%q", s)
		}
	}
	if len(e.names)+len(e.texts) > maxSearchTexts {
		t.Fatalf("%d texts kept", len(e.names)+len(e.texts))
	}
}

func TestFindInEveryLanguage(t *testing.T) {
	es := testEntries(t)
	cases := []struct {
		q    string
		want []string
	}{
		{"browser", []string{"org.mozilla.firefox"}},
		{"ブラウザ", []string{"org.mozilla.firefox"}},       // katakana, in the generic name of the ja entry
		{"ぶらうざ", []string{"org.mozilla.firefox"}},       // the same in hiragana
		{"ﾌﾞﾗｳｻﾞ", nil},                                 // half width katakana is not folded
		{"ＦＩＲＥＦＯＸ", []string{"org.mozilla.firefox"}},    // full width
		{"webbrowser", []string{"org.mozilla.firefox"}}, // the category
		{"editeur", []string{"org.gnome.TextEditor"}},   // Éditeur de texte: accents and French
		{"でんたく", nil},
		{"電卓", []string{"org.gnome.Calculator"}},
		{"naviguer", []string{"org.mozilla.firefox"}}, // a French description
		{"edit text", []string{"org.gnome.TextEditor"}},
		{"arithmetic utility", []string{"org.gnome.Calculator"}},
		{"nothing like this", nil},
		{"secret", nil}, // hidden entries are not found
		{"vim", nil},    // nor are terminal programs
	}
	for _, c := range cases {
		got, total := Find(es, api.DesktopAppsQuery{Query: c.q}, nil)
		if !reflect.DeepEqual(idsOf(got), c.want) || total != len(c.want) {
			t.Errorf("%q: %v (%d), want %v", c.q, idsOf(got), total, c.want)
		}
	}
	// the empty query is everything that is shown, by name
	got, total := Find(es, api.DesktopAppsQuery{}, nil)
	if want := []string{"org.gnome.Calculator", "org.mozilla.firefox", "org.gnome.TextEditor"}; !reflect.DeepEqual(idsOf(got), want) || total != 3 {
		t.Fatalf("%v", idsOf(got))
	}
}

func TestFindRanksNamesFirstAndRunningFirst(t *testing.T) {
	es := testEntries(t)
	// "text" is a name for the editor, a keyword for others; a name beats a description
	extra := entryOf(t, "zzz.reader", "[Desktop Entry]\nType=Application\nName=Reader\nComment=Reads text aloud\nExec=r\n")
	es = append(es, extra)
	got, _ := Find(es, api.DesktopAppsQuery{Query: "text"}, nil)
	if want := []string{"org.gnome.TextEditor", "zzz.reader"}; !reflect.DeepEqual(idsOf(got), want) {
		t.Fatalf("%v", idsOf(got))
	}
	// running applications come first, and Running leaves out the rest
	run := map[string][]uint32{"zzz.reader": {7, 9}}
	got, _ = Find(es, api.DesktopAppsQuery{Query: "text"}, run)
	if want := []string{"zzz.reader", "org.gnome.TextEditor"}; !reflect.DeepEqual(idsOf(got), want) {
		t.Fatalf("%v", idsOf(got))
	}
	got, total := Find(es, api.DesktopAppsQuery{Running: true}, run)
	if len(got) != 1 || got[0].Entry.ID != "zzz.reader" || total != 1 || !reflect.DeepEqual(got[0].Windows, []uint32{7, 9}) {
		t.Fatalf("%+v", got)
	}
	// the limit cuts the list, the total says how many matched
	got, total = Find(es, api.DesktopAppsQuery{Limit: 2}, nil)
	if len(got) != 2 || total != 4 {
		t.Fatalf("%d of %d", len(got), total)
	}
	if a := AppOf(Found{Entry: es[0], Windows: []uint32{3}}); !a.Running || a.ID != "org.mozilla.firefox" || a.GenericName == "" || len(a.Categories) == 0 {
		t.Fatalf("%+v", a)
	}
}

func TestFoldIsSafeOnAnyText(t *testing.T) {
	for _, s := range []string{"", "\x00\xff", strings.Repeat("あ", 1000), "ＡＢＣ　ｄｅｆ", "Ünïcödé ñ", "・·"} {
		_ = fold(s)
	}
	if fold("ＡＢＣ　ｄｅｆ") != "abc def" || fold("カタカナ") != "かたかな" || fold("Ünïcödé ñ") != "unicode n" {
		t.Fatalf("%q %q %q", fold("ＡＢＣ　ｄｅｆ"), fold("カタカナ"), fold("Ünïcödé ñ"))
	}
}

func FuzzFind(f *testing.F) {
	for _, s := range []string{"browser", "ブラウザ", "\x00", "a b c", strings.Repeat("x", 300)} {
		f.Add(s, true, 5)
	}
	es := []*Entry{}
	for i, b := range []string{firefoxEntry, editorEntry, calcEntry} {
		e, _ := ParseEntry(strings.NewReader(b), nil)
		e.ID = fmt.Sprint("id", i)
		es = append(es, e)
	}
	f.Fuzz(func(t *testing.T, q string, running bool, limit int) {
		Find(es, api.DesktopAppsQuery{Query: q, Running: running, Limit: limit}, map[string][]uint32{"id1": {1}})
	})
}
