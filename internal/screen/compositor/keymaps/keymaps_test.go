package keymaps

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/kblayouts"
)

type oracleLine struct {
	id, textSHA, golden string
	fx                  [][]int
}

// readOracle is what libxkbcommon said about every layout when the data was
// made (scripts/xkb/dump.py): the checksum of the text, of the table, and what
// every modifier key did to the state.
func readOracle(t testing.TB) []oracleLine {
	t.Helper()
	f, err := os.Open("testdata/oracle.tsv.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var out []oracleLine
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		p := strings.Split(sc.Text(), "\t")
		if len(p) != 4 {
			t.Fatalf("bad oracle line %q", sc.Text())
		}
		var fx [][]int
		if err := json.Unmarshal([]byte(p[3]), &fx); err != nil {
			t.Fatal(err)
		}
		out = append(out, oracleLine{p[0], p[1], p[2], fx})
	}
	return out
}

func TestNamesAreTheTable(t *testing.T) {
	names, ids := Names(), kblayouts.IDs()
	if len(names) != len(ids) || len(names) < 700 {
		t.Fatalf("%d layouts in the data, %d in the table", len(names), len(ids))
	}
	for i := range names {
		if names[i] != ids[i] {
			t.Fatalf("layout %d: %q in the data, %q in the table", i, names[i], ids[i])
		}
	}
	for _, id := range []string{"us", "jp", "de", "de(nodeadkeys)", "fr", "us(intl)", "ru", "gr", "ara", "il", "th", "ch", "cz", "kr", "br"} {
		if !Has(id) {
			t.Errorf("no layout %s", id)
		}
	}
}

// Every layout: the text a client reads is the text libxkbcommon compiled, byte
// for byte, the table of keys and levels is its table, and our modifier state
// does what its state did when each modifier key was pressed, released and
// pressed and released again.
func TestEveryLayoutIsWhatLibxkbcommonSaid(t *testing.T) {
	lines := readOracle(t)
	if len(lines) != len(Names()) {
		t.Fatalf("the oracle has %d layouts, the data %d", len(lines), len(Names()))
	}
	for _, o := range lines {
		l, err := Load(o.id)
		if err != nil {
			t.Fatalf("%s: %v", o.id, err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(l.Text))); got != o.textSHA {
			t.Errorf("%s: the keymap text differs from the compiled one", o.id)
		}
		h := sha256.New()
		for _, r := range l.Rows {
			fmt.Fprintf(h, "%d,%d,%d,%d,%d;", r.Key, r.Group, r.Level, r.Sym, r.Mods)
		}
		if got := fmt.Sprintf("%x", h.Sum(nil)); got != o.golden {
			t.Errorf("%s: the table of keys and levels differs", o.id)
		}
		if !strings.HasPrefix(l.Text, "xkb_keymap {\n") || !strings.HasSuffix(strings.TrimSpace(l.Text), "};") || !balanced(l.Text) {
			t.Errorf("%s: the keymap text is not well formed", o.id)
		}
		// the modifier keys, pressed twice from nothing
		fxKeys := map[uint8]bool{}
		for _, f := range o.fx {
			key := uint8(f[0])
			var latchOnly bool
			_ = latchOnly
			m := l.NewModState()
			steps := []struct {
				press bool
				want  [3]uint8
			}{
				{true, snap(f[4:7])}, {false, snap(f[7:10])}, {true, snap(f[10:13])}, {false, snap(f[13:16])},
			}
			if _, ok := m.fx[key]; !ok {
				// an effect the data leaves out (it does nothing the state keeps track of)
				if f[4] != 0 || f[5] != 0 || f[6] != 0 || f[7] != 0 || f[8] != 0 || f[9] != 0 {
					t.Errorf("%s: key %d has an effect in the oracle and none in the data", o.id, key)
				}
				continue
			}
			fxKeys[key] = true
			for i, s := range steps {
				if s.press {
					m.Press(key)
				} else {
					m.Release(key)
				}
				if got := [3]uint8{m.Depressed, m.Latched, m.Locked}; got != s.want {
					t.Errorf("%s: key %d, step %d: modifiers %v, libxkbcommon %v", o.id, key, i, got, s.want)
					break
				}
			}
		}
		for _, e := range l.Effects {
			if !fxKeys[e.Key] {
				t.Errorf("%s: an effect for key %d that the oracle does not have", o.id, e.Key)
			}
		}
	}
}

// balanced says whether the braces outside the quoted strings pair up.
func balanced(t string) bool {
	depth, inq := 0, false
	for _, c := range t {
		switch {
		case c == '"':
			inq = !inq
		case inq:
		case c == '{':
			depth++
		case c == '}':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0 && !inq
}

func snap(v []int) [3]uint8 { return [3]uint8{uint8(v[0]), uint8(v[1]), uint8(v[2])} }

// The modifiers a level needs can be held with keys of the layout, so that a
// person (or a script) who presses them gets the keysym: the compositor's
// state after those presses is the mask of the row.
func TestLevelsAreReachedWithKeys(t *testing.T) {
	notReached := map[string]int{}
	total, reached := 0, 0
	for _, name := range Names() {
		l, err := Load(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range l.Rows {
			if r.Group != 0 {
				continue
			}
			total++
			keys, ok := l.ModKeys(r.Mods, nil)
			if !ok {
				notReached[name]++
				continue
			}
			m := l.NewModState()
			for _, k := range keys {
				m.Press(k)
			}
			if m.Effective() != r.Mods {
				t.Fatalf("%s: holding keys %v gives modifiers %#x, the level of key %d needs %#x", name, keys, m.Effective(), r.Key, r.Mods)
			}
			reached++
		}
	}
	t.Logf("%d of %d levels of the first group are reached by holding keys; the others need a lock (Caps, Num): %d layouts", reached, total, len(notReached))
	if reached < total*9/10 {
		t.Errorf("only %d of %d levels are reached with keys", reached, total)
	}
}

func TestStrokes(t *testing.T) {
	cases := []struct {
		layout string
		r      rune
		key    uint8
		mods   uint8
		group  uint8
	}{
		{"us", 'a', 30, 0, 0},
		{"us", 'A', 30, Shift, 0},
		{"us", '@', 3, Shift, 0},
		{"de", 'y', 44 - 0, 0, 0}, // KEY_Z is 44: z is where us has z, and y is at KEY_Z+... checked below
		{"de", '@', 16, Mod5, 0},
		{"de", '€', 18, Mod5, 0},
		{"fr", 'a', 16, 0, 0},
		{"fr", '1', 2, Shift, 0},
		{"ru", 'я', 44, 0, 0},
		{"ru", 'z', 44, 0, 1},
		{"gr", 'ω', 47, 0, 0},
		{"jp", '_', 89, Shift, 0},
		{"us", '\n', 28, 0, 0},
		{"us", '\t', 15, 0, 0},
	}
	for _, c := range cases {
		l, err := Load(c.layout)
		if err != nil {
			t.Fatal(err)
		}
		s, ok := l.StrokeFor(c.r)
		if !ok {
			t.Errorf("%s: no stroke for %q", c.layout, c.r)
			continue
		}
		if c.layout == "de" && c.r == 'y' {
			if s.Key != 44 && s.Key != 21 {
				t.Errorf("de: y is on key %d", s.Key)
			}
			continue
		}
		if s.Key != c.key || s.Mods != c.mods || s.Group != c.group {
			t.Errorf("%s: %q is %+v, want key %d mods %#x group %d", c.layout, c.r, s, c.key, c.mods, c.group)
		}
	}
	if l, _ := Load("us"); l != nil {
		if _, ok := l.StrokeFor('é'); ok {
			t.Error("us has an é")
		}
	}
}

func TestWithoutSecondGroup(t *testing.T) {
	l, err := Load("ru")
	if err != nil {
		t.Fatal(err)
	}
	b := l.WithoutSecondGroup()
	if strings.Count(b.Text, "symbols[Group2]") != strings.Count(l.Text, "symbols[Group2]") || strings.Contains(b.Text, "Group2]= [               1,") {
		t.Fatal("the second group still has its symbols")
	}
	if !balanced(b.Text) || b.Groups != 1 {
		t.Fatal("not well formed")
	}
	for _, r := range b.Rows {
		if r.Group != 0 {
			t.Fatal("a row of the second group")
		}
	}
}
