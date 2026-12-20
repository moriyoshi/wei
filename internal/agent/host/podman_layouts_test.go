//go:build podman

package host

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor/keymaps"
)

// What the keyboard layouts do in real programs: GTK 4, GTK 3 and Qt 6 text
// fields and foot, with the desktop's compositor and a layout from package
// keymaps, switched while the program runs.

// kbd types on a layout the way a viewer does: modifier keys down, the key,
// everything up. Text goes by the layout's own strokes; a key by name by its
// first-group keysym.
type kbd struct {
	t *testing.T
	r *imeRig
	l *keymaps.Layout
}

func (k *kbd) use(layout string) {
	k.t.Helper()
	k.r.c.SetKeymap(layout)
	l, err := keymaps.Load(layout)
	if err != nil {
		k.t.Fatal(err)
	}
	k.l = l
	time.Sleep(120 * time.Millisecond) // the program reads the new keymap
}

func (k *kbd) press(key uint8, mods uint8) {
	k.t.Helper()
	keys, ok := k.l.ModKeys(mods, nil)
	if !ok {
		k.t.Fatalf("no keys hold the modifiers %#x on %s", mods, k.l.Name)
	}
	for _, m := range keys {
		k.r.c.Key(uint32(m), true)
	}
	k.r.c.Key(uint32(key), true)
	time.Sleep(4 * time.Millisecond)
	k.r.c.Key(uint32(key), false)
	for i := len(keys) - 1; i >= 0; i-- {
		k.r.c.Key(uint32(keys[i]), false)
	}
	time.Sleep(12 * time.Millisecond)
}

// text types characters that the layout makes with keys of its first group.
func (k *kbd) text(s string) {
	k.t.Helper()
	for _, c := range s {
		st, ok := k.l.StrokeFor(c)
		if !ok || st.Group != 0 {
			k.t.Fatalf("%s has no key for %q", k.l.Name, c)
		}
		k.press(st.Key, st.Mods)
	}
}

// sym types the key that makes keysym sym (a dead key, say) on the layout.
func (k *kbd) sym(sym uint32) {
	k.t.Helper()
	var best *keymaps.Row
	for i := range k.l.Rows {
		r := &k.l.Rows[i]
		if r.Sym == sym && r.Group == 0 && (best == nil || r.Mods < best.Mods) {
			best = r
		}
	}
	if best == nil {
		k.t.Fatalf("%s has no key with keysym %#x", k.l.Name, sym)
	}
	k.press(best.Key, best.Mods)
}

const (
	deadGrave      = 0xfe50
	deadAcute      = 0xfe51
	deadCircumflex = 0xfe52
	deadTilde      = 0xfe53
	deadDiaeresis  = 0xfe57
	deadCaron      = 0xfe5a
	deadCedilla    = 0xfe5b
)

type layoutCase struct {
	name, layout string
	do           func(k *kbd)
	want         string
}

func layoutCases() []layoutCase {
	return []layoutCase{
		{"us", "us", func(k *kbd) { k.text("Hello, World! {x} \"q\" ~|\\") }, "Hello, World! {x} \"q\" ~|\\"},
		{"de altgr", "de", func(k *kbd) { k.text("Größe @€ {z}y~|\\ [ß]") }, "Größe @€ {z}y~|\\ [ß]"},
		{"de dead acute", "de", func(k *kbd) {
			k.sym(deadAcute)
			k.text("e")
			k.sym(deadAcute)
			k.text("a")
			k.sym(deadCircumflex)
			k.text("o")
		}, "éáô"},
		{"de nodeadkeys", "de(nodeadkeys)", func(k *kbd) { k.text("´^`e") }, "´^`e"},
		{"fr", "fr", func(k *kbd) { k.text("Ete é à ç ù # @ ~ { [ | \\ ^ ] } € 1234") }, "Ete é à ç ù # @ ~ { [ | \\ ^ ] } € 1234"},
		{"fr dead", "fr", func(k *kbd) { k.sym(deadCircumflex); k.text("e"); k.sym(deadDiaeresis); k.text("i") }, "êï"},
		{"us intl", "us(intl)", func(k *kbd) {
			k.text("éüñ¿©ß")
			k.sym(deadAcute)
			k.text("a")
			k.sym(deadDiaeresis)
			k.text("u")
			k.sym(deadTilde)
			k.text("n")
			k.sym(deadGrave)
			k.text("e")
		}, "éüñ¿©ßáüñè"},
		{"us intl apostrophe space", "us(intl)", func(k *kbd) { k.sym(deadAcute); k.text(" "); k.sym(deadDiaeresis); k.text(" ") }, "'\""},
		{"jp", "jp", func(k *kbd) { k.text(`Hello@[];:\_=+"'&*()^~|`) }, `Hello@[];:\_=+"'&*()^~|`},
		{"ch", "ch", func(k *kbd) { k.text("Grüezi äöü éàè @#|\\ ¢ £ ¦ § ° ! \"") }, "Grüezi äöü éàè @#|\\ ¢ £ ¦ § ° ! \""},
		{"cz", "cz", func(k *kbd) { k.text("ěščřžýáíé=; příliš €") }, "ěščřžýáíé=; příliš €"},
		{"cz dead caron", "cz", func(k *kbd) { k.sym(deadCaron); k.text("e"); k.sym(deadAcute); k.text("o") }, "ěó"},
		{"ru", "ru", func(k *kbd) { k.text("Привет, мир! 123 ёъ") }, "Привет, мир! 123 ёъ"},
		{"br", "br", func(k *kbd) { k.text("cao ? / ; ç") }, "cao ? / ; ç"},
		{"br dead", "br", func(k *kbd) {
			k.sym(deadTilde)
			k.text("a")
			k.sym(deadAcute)
			k.text("e")
			k.sym(deadCircumflex)
			k.text("o")
		}, "ãéô"},
		{"gr", "gr", func(k *kbd) { k.text("Ελληνικα ; ,") }, "Ελληνικα ; ,"},
		{"kr keys", "kr", func(k *kbd) { k.text("korean 123 ABC"); k.r.tap(122); k.r.tap(123) }, "korean 123 ABC"},
	}
}

func TestPodmanLayoutsInTextFields(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	only := os.Getenv("WEI_LAYOUTS_ONLY")
	for _, tk := range imeToolkits() {
		tk := tk
		if tk.title || (only != "" && !strings.Contains(only, tk.label)) {
			continue
		}
		t.Run(tk.label, func(t *testing.T) {
			r := newIMERig(t, img)
			r.start(tk.cmd)
			defer r.stop(tk.kill)
			if !r.waitField(60 * time.Second) {
				for _, w := range r.c.Windows() {
					r.c.PointerMotion(w.Rect.Min.X+125, w.Rect.Min.Y+110)
					r.c.PointerButton(0x110, true)
					r.c.PointerButton(0x110, false)
				}
				if !r.waitField(10 * time.Second) {
					t.Fatalf("no text field: windows %+v\n%s", r.c.Windows(), sh(t, r.name, "tail -c 600 /tmp/err"))
				}
			}
			time.Sleep(time.Second)
			k := &kbd{t: t, r: r}
			for _, tc := range layoutCases() {
				k.use("us")
				if !r.clear() {
					t.Fatalf("%s: the field was not emptied: %q", tc.name, r.content())
				}
				k.use(tc.layout)
				tc.do(k)
				if got := r.settled(); got != tc.want {
					t.Errorf("%s (%s): got %q, want %q", tc.name, tc.layout, got, tc.want)
				}
			}
		})
	}
}

// foot has no text field to read, so a shell reads a line of what it is given.
// Shortcuts: Ctrl+C ends a program on every layout, the non-Latin ones
// included.
func TestPodmanLayoutsInFoot(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	r := newIMERig(t, img)
	k := &kbd{t: t, r: r}
	run := func(name, script string) string {
		sh(t, r.name, "rm -f /tmp/out")
		r.start("foot -T t sh -c '" + script + "'")
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end) && len(r.c.Windows()) == 0; time.Sleep(100 * time.Millisecond) {
		}
		time.Sleep(700 * time.Millisecond)
		return name
	}
	read := func() string {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			if out, err := exec_(r.name, "cat /tmp/out"); err == nil && out != "" {
				return out
			}
		}
		return ""
	}
	for _, tc := range layoutCases() {
		if strings.HasPrefix(tc.name, "kr") {
			continue
		}
		t.Run("text "+tc.name, func(t *testing.T) {
			k.t = t
			k.use("us")
			run(tc.name, `IFS= read -r l; printf %s "$l" > /tmp/out`)
			k.use(tc.layout)
			tc.do(k)
			k.use("us")
			k.r.tap(28)
			if got := read(); got != tc.want {
				t.Errorf("%s: got %q, want %q", tc.layout, got, tc.want)
			}
			exec_(r.name, "pkill foot")
			time.Sleep(300 * time.Millisecond)
		})
	}
	// Ctrl+C on the key that is C on a US keyboard
	for _, layout := range []string{"us", "de", "fr", "jp", "ru", "gr", "ara", "il", "th", "kr", "ua", "bg", "ge", "am", "in", "us(dvorak)"} {
		layout := layout
		t.Run("ctrl-c "+layout, func(t *testing.T) {
			k.t = t
			k.use("us")
			run("c", `trap "echo INT > /tmp/out; exit" INT; while :; do sleep 0.1; done`)
			k.use(layout)
			cKey := uint32(46)
			if layout == "us(dvorak)" {
				cKey = 23 // the key that is C on dvorak: KEY_I position
			}
			k.r.c.Key(29, true)
			k.r.c.Key(cKey, true)
			time.Sleep(10 * time.Millisecond)
			k.r.c.Key(cKey, false)
			k.r.c.Key(29, false)
			if got := strings.TrimSpace(read()); got != "INT" {
				t.Errorf("Ctrl+C on %s did not interrupt the program (%q)", layout, got)
			}
			exec_(r.name, "pkill foot")
			time.Sleep(300 * time.Millisecond)
		})
	}
}

func exec_(name, script string) (string, error) {
	out, err := exec.Command("podman", "exec", name, "sh", "-c", script).Output()
	return string(out), err
}

// Shortcuts on a layout whose letters are not Latin: Ctrl+A selects all in
// GTK and Qt text fields because the second group of such a layout is US, and
// the toolkits look there for the Latin letter of a shortcut.
func TestPodmanNonLatinShortcutsInTextFields(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	only := os.Getenv("WEI_LAYOUTS_ONLY")
	for _, tk := range imeToolkits() {
		tk := tk
		if tk.title || (only != "" && !strings.Contains(only, tk.label)) {
			continue
		}
		t.Run(tk.label, func(t *testing.T) {
			r := newIMERig(t, img)
			r.start(tk.cmd)
			defer r.stop(tk.kill)
			if !r.waitField(60 * time.Second) {
				for _, w := range r.c.Windows() {
					r.c.PointerMotion(w.Rect.Min.X+125, w.Rect.Min.Y+110)
					r.c.PointerButton(0x110, true)
					r.c.PointerButton(0x110, false)
				}
				if !r.waitField(10 * time.Second) {
					t.Fatalf("no text field: windows %+v", r.c.Windows())
				}
			}
			time.Sleep(time.Second)
			k := &kbd{t: t, r: r}
			for _, layout := range []string{"ru", "gr", "ara", "il", "th", "ua", "bg", "ge", "am", "by", "us(dvorak)", "de"} {
				k.use("us")
				if !r.clear() {
					t.Fatalf("%s: the field was not emptied: %q", layout, r.content())
				}
				k.text("some text")
				if got := r.settled(); got != "some text" {
					t.Fatalf("%s: typed %q", layout, got)
				}
				k.use(layout)
				r.c.Key(29, true)
				r.tap(30) // the key that is A on a US keyboard
				r.c.Key(29, false)
				r.tap(14) // Backspace
				time.Sleep(150 * time.Millisecond)
				if got := r.settled(); got != "" {
					t.Errorf("Ctrl+A on %s did not select all (the field has %q)", layout, got)
				}
			}
		})
	}
}

// The control of the two tests above: the same Ctrl+A and Ctrl+C on the
// Russian layout WITHOUT its US second group do nothing in the toolkits, so
// the second group is what makes them work and the tests can fail.
func TestPodmanShortcutsFailWithoutTheSecondGroup(t *testing.T) {
	base := appsImage(t)
	browsers := ensureImage(t, "localhost/wei-agent-test-browsers", "testdata/browsers.Containerfile", "BASE="+base)
	img := ensureImage(t, "localhost/wei-agent-test-ime", "testdata/ime.Containerfile", "BASE="+browsers)
	ru, err := keymaps.Load("ru")
	if err != nil {
		t.Fatal(err)
	}
	bare := ru.WithoutSecondGroup()
	for _, tk := range imeToolkits() {
		tk := tk
		if tk.title {
			continue
		}
		t.Run(tk.label, func(t *testing.T) {
			r := newIMERig(t, img)
			r.start(tk.cmd)
			defer r.stop(tk.kill)
			if !r.waitField(60 * time.Second) {
				for _, w := range r.c.Windows() {
					r.c.PointerMotion(w.Rect.Min.X+125, w.Rect.Min.Y+110)
					r.c.PointerButton(0x110, true)
					r.c.PointerButton(0x110, false)
				}
				if !r.waitField(10 * time.Second) {
					t.Fatalf("no text field: windows %+v", r.c.Windows())
				}
			}
			time.Sleep(time.Second)
			k := &kbd{t: t, r: r}
			k.use("us")
			if !r.clear() {
				t.Fatal("not emptied")
			}
			k.text("some text")
			if got := r.settled(); got != "some text" {
				t.Fatalf("typed %q", got)
			}
			r.c.SetLayout(bare)
			time.Sleep(150 * time.Millisecond)
			r.c.Key(29, true)
			r.tap(30)
			r.c.Key(29, false)
			r.tap(14)
			time.Sleep(150 * time.Millisecond)
			if got := r.settled(); got == "" {
				t.Errorf("Ctrl+A selected all on a Russian layout with no Latin group: the second group is not what the toolkit uses")
			}
		})
	}
	t.Run("foot", func(t *testing.T) {
		r := newIMERig(t, img)
		sh(t, r.name, "rm -f /tmp/out")
		r.start(`foot -T t sh -c 'trap "echo INT > /tmp/out; exit" INT; while :; do sleep 0.1; done'`)
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end) && len(r.c.Windows()) == 0; time.Sleep(100 * time.Millisecond) {
		}
		time.Sleep(700 * time.Millisecond)
		r.c.SetLayout(bare)
		time.Sleep(150 * time.Millisecond)
		r.c.Key(29, true)
		r.c.Key(46, true)
		time.Sleep(10 * time.Millisecond)
		r.c.Key(46, false)
		r.c.Key(29, false)
		time.Sleep(2 * time.Second)
		if out, _ := exec_(r.name, "cat /tmp/out"); strings.TrimSpace(out) == "INT" {
			t.Errorf("Ctrl+C interrupted the program on a Russian layout with no Latin group")
		}
	})
}
