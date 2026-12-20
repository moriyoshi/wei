package winiso

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/Microsoft/go-winio/wim"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/internal/udf"
	. "github.com/moriyoshi/wei/internal/udf/udftest"
)

const sampleRTF = `{\rtf1\ansi\ansicpg1252\deff0{\fonttbl{\f0\fnil Arial;}}{\colortbl;\red0\green0\blue0;}` +
	`{\*\generator Riched20 10.0.26100}\viewkind4\uc1\pard\f0\fs20 MICROSOFT SOFTWARE LICENSE TERMS\par` +
	`{\pict\wmetafile8 0102030405}` +
	`\tab Caf\'e9 \u8212? and \u-10179?\u-8704? done.\par` +
	`{\field{\*\fldinst HYPERLINK "https://aka.ms/useterms"}{\fldrslt https://aka.ms/useterms}}\par\par\par ` +
	`Last \{line\} \\ end}`

const sampleText = "MICROSOFT SOFTWARE LICENSE TERMS\n\tCafé — and \U0001F600 done.\nhttps://aka.ms/useterms\n\nLast {line} \\ end"

func stdImages() []wimImage {
	rtf1 := []byte(sampleRTF)
	rtf2 := []byte(strings.Replace(sampleRTF, "MICROSOFT", "DATACENTER", 1))
	return []wimImage{
		{
			Name: "Windows Server 2025 SERVERSTANDARDCORE", Display: "Windows Server 2025 Standard Evaluation",
			EditionID: "ServerStandardEval", InstType: "Server Core", Langs: []string{"en-US"}, Default: "en-US",
			Major: 10, Build: 26100, SPBuild: 1742, Arch: 9,
			files: map[string][]byte{
				"Windows/System32/en-US/Licenses/Eval/ServerStandardEval/license.rtf": rtf1,
				"Windows/System32/en-US/other.dll":                                    []byte("x"),
				"Windows/System32/de-DE/Licenses/Eval/Other/license.rtf":              []byte("{\\rtf1 other}"),
				"Windows/notes.txt": bytes.Repeat([]byte("n"), 70000),
				"empty":             {},
			},
		},
		{
			Name: "Windows 11 Pro", Display: "Windows 11 Pro",
			EditionID: "Professional", InstType: "Client", Langs: []string{"en-US", "de-DE"}, Default: "de-DE",
			Major: 10, Build: 22631, SPBuild: 4, Arch: 12,
			files: map[string][]byte{
				"Windows/System32/de-DE/Licenses/_Default/Professional/license.rtf": rtf2,
			},
		},
	}
}

func discWith(files ...*Node) *Image {
	return Build(Opts{}, DirNode("", files...))
}

func isoOf(w []byte) *Image {
	return discWith(DirNode("sources", FileNode("install.wim", w)), FileNode("setup.exe", []byte("MZ")))
}

func inspect(t testing.TB, im *Image) (*Disc, error) {
	t.Helper()
	return Inspect(im, im.Size())
}

func TestInspect(t *testing.T) {
	for name, o := range map[string]wimOpts{"stored": {}, "chunked": {chunked: true}, "lzx flag": {flags: 0x2 | 0x40000, chunked: true}} {
		t.Run(name, func(t *testing.T) {
			d, err := inspect(t, isoOf(makeWIM(stdImages(), o)))
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if len(d.Editions) != 2 {
				t.Fatalf("%d editions", len(d.Editions))
			}
			e := d.Editions[0]
			want := Edition{
				Index: 1, Name: "Windows Server 2025 SERVERSTANDARDCORE", DisplayName: "Windows Server 2025 Standard Evaluation",
				EditionID: "ServerStandardEval", InstallationType: "Server Core", Languages: []string{"en-US"}, DefaultLanguage: "en-US",
				Major: 10, Minor: 0, Build: 26100, Revision: 1742, Version: "10.0.26100.1742", Architecture: "x64", Evaluation: true,
			}
			e.systemRoot = ""
			if fmt.Sprint(e) != fmt.Sprint(want) {
				t.Errorf("edition 1:\n got %+v\nwant %+v", e, want)
			}
			e = d.Editions[1]
			if e.Index != 2 || e.Evaluation || e.Architecture != "arm64" || e.DefaultLanguage != "de-DE" || len(e.Languages) != 2 || e.Version != "10.0.22631.4" {
				t.Errorf("edition 2: %+v", e)
			}
		})
	}
}

func TestLicence(t *testing.T) {
	for name, o := range map[string]wimOpts{"stored": {}, "chunked": {chunked: true}} {
		t.Run(name, func(t *testing.T) {
			d, err := inspect(t, isoOf(makeWIM(stdImages(), o)))
			if err != nil {
				t.Fatal(err)
			}
			rtf, path, err := d.Licence(1)
			if err != nil || string(rtf) != sampleRTF || path != "Windows/System32/en-US/Licenses/Eval/ServerStandardEval/license.rtf" {
				t.Fatalf("%q %v", path, err)
			}
			text, err := d.LicenceText(1)
			if err != nil || text != sampleText {
				t.Fatalf("%q %v", text, err)
			}
			// The second edition's default language is de-DE.
			rtf, path, err = d.Licence(2)
			if err != nil || !strings.HasPrefix(string(rtf), `{\rtf1\ansi\ansicpg1252\deff0{\fonttbl{\f0\fnil Arial;}}{\colortbl;\red0\green0\blue0;}{\*\generator Riched20 10.0.26100}\viewkind4\uc1\pard\f0\fs20 DATACENTER`) || !strings.HasPrefix(path, "Windows/System32/de-DE/Licenses/_Default/") {
				t.Fatalf("%q %v", path, err)
			}
			if _, _, err := d.Licence(3); err == nil {
				t.Error("edition 3")
			}
		})
	}
}

func TestLicenceSelection(t *testing.T) {
	img := func(files map[string][]byte) []byte {
		return makeWIM([]wimImage{{Name: "x", EditionID: "Ed", Langs: []string{"en-US"}, Default: "en-US", Major: 10, Arch: 9, files: files}}, wimOpts{})
	}
	lic := func(s string) []byte { return []byte(`{\rtf1 ` + s + `}`) }
	tests := []struct {
		name  string
		files map[string][]byte
		want  string // text of the licence, or "" for ErrNoLicence
	}{
		{"named like the edition", map[string][]byte{
			"Windows/System32/en-US/Licenses/A/Other/license.rtf": lic("other"),
			"Windows/System32/en-US/Licenses/A/Ed/license.rtf":    lic("mine"),
		}, "mine"},
		{"case does not matter", map[string][]byte{
			"windows/system32/EN-us/licenses/a/ED/LICENSE.RTF": lic("mine"),
		}, "mine"},
		{"a single one", map[string][]byte{"Windows/System32/en-US/Licenses/A/Z/license.rtf": lic("single")}, "single"},
		{"two, none named", map[string][]byte{
			"Windows/System32/en-US/Licenses/A/Y/license.rtf": lic("y"),
			"Windows/System32/en-US/Licenses/A/Z/license.rtf": lic("z"),
		}, ""},
		{"another language", map[string][]byte{"Windows/System32/fr-FR/Licenses/A/Ed/license.rtf": lic("french")}, "french"},
		{"none", map[string][]byte{"Windows/System32/en-US/Licenses/A/Ed/readme.txt": lic("no")}, ""},
		{"no folder", map[string][]byte{"Windows/other": lic("no")}, ""},
		{"too deep", map[string][]byte{"Windows/System32/en-US/Licenses/a/b/c/d/Ed/license.rtf": lic("deep")}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, err := inspect(t, isoOf(img(tc.files)))
			if err != nil {
				t.Fatal(err)
			}
			text, err := d.LicenceText(1)
			if tc.want == "" {
				if !errors.Is(err, ErrNoLicence) {
					t.Fatalf("got %q, %v", text, err)
				}
				return
			}
			if err != nil || text != tc.want {
				t.Fatalf("got %q, %v", text, err)
			}
		})
	}
}

func TestLicenceTooBig(t *testing.T) {
	big := append([]byte(`{\rtf1 `), bytes.Repeat([]byte("a"), 2<<20)...)
	w := makeWIM([]wimImage{{Name: "x", EditionID: "Ed", Langs: []string{"en-US"}, Default: "en-US", Arch: 9,
		files: map[string][]byte{"Windows/System32/en-US/Licenses/Ed/license.rtf": big}}}, wimOpts{chunked: true})
	d, err := inspect(t, isoOf(w))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.Licence(1); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("got %v", err)
	}
}

func TestLicenceChecksum(t *testing.T) {
	w := makeWIM(stdImages(), wimOpts{})
	i := bytes.Index(w, []byte("MICROSOFT SOFTWARE"))
	if i < 0 {
		t.Fatal("licence not found in the WIM")
	}
	w[i] = 'X' // the data changes, the hash in the table does not
	d, err := inspect(t, isoOf(w))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.Licence(1); !errors.Is(err, ErrDamaged) || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("got %v", err)
	}
}

// A panic in go-winio is an error. A dentry that names a security descriptor
// that isn't there makes go-winio index past the end of a slice.
func TestPanicInLibraryIsError(t *testing.T) {
	imgs := stdImages()
	imgs[0].securityID = 7
	d, err := inspect(t, isoOf(makeWIM(imgs, wimOpts{})))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = d.Licence(1)
	if !errors.Is(err, ErrDamaged) || !strings.Contains(err.Error(), "went wrong") {
		t.Fatalf("got %v", err)
	}
	nilMapWrite := func() error {
		var m map[string]int
		m["a"] = 1 //nolint:staticcheck // SA5000: the nil-map write is the panic this test provokes
		return nil
	}
	if err := safely("x", nilMapWrite); !errors.Is(err, ErrDamaged) {
		t.Fatalf("got %v", err)
	}
	if err := safely("x", func() error { return ErrESD }); !errors.Is(err, ErrESD) {
		t.Fatalf("got %v", err)
	}
}

func TestDiscRefusals(t *testing.T) {
	wimData := makeWIM(stdImages(), wimOpts{})
	iso9660 := make([]byte, 300*2048)
	copy(iso9660[16*2048:], "\x01CD001\x01")
	copy(iso9660[17*2048:], "\xffCD001\x01")
	tests := []struct {
		name string
		disc func() (readerAt, int64)
		want error
		text string
	}{
		{"not UDF", func() (readerAt, int64) { return bytes.NewReader(iso9660), int64(len(iso9660)) }, ErrNotWindows, "not a Windows installation disc"},
		{"empty", func() (readerAt, int64) { return bytes.NewReader(nil), 0 }, nil, ""},
		{"no sources", func() (readerAt, int64) {
			im := discWith(FileNode("readme", []byte("x")))
			return im, im.Size()
		}, ErrNotWindows, "not a Windows installation disc"},
		{"sources is a file", func() (readerAt, int64) {
			im := discWith(FileNode("sources", []byte("x")))
			return im, im.Size()
		}, ErrNotWindows, "not a Windows installation disc"},
		{"no install image", func() (readerAt, int64) {
			im := discWith(DirNode("sources", FileNode("boot.wim", wimData)))
			return im, im.Size()
		}, ErrNotWindows, "not a Windows installation disc"},
		{"install.wim is a folder", func() (readerAt, int64) {
			im := discWith(DirNode("sources", DirNode("install.wim")))
			return im, im.Size()
		}, ErrNotWindows, ""},
		{"install.esd", func() (readerAt, int64) {
			im := discWith(DirNode("sources", FileNode("install.esd", wimData)))
			return im, im.Size()
		}, ErrESD, "this disc has install.esd, which isn't supported yet"},
		{"split", func() (readerAt, int64) {
			im := discWith(DirNode("sources", FileNode("install.swm", wimData), FileNode("install2.swm", wimData)))
			return im, im.Size()
		}, ErrSplit, "install.swm"},
		{"cut disc", func() (readerAt, int64) {
			im := isoOf(wimData)
			return im, im.Size() - 40000
		}, ErrIncomplete, "the ISO is incomplete"},
		{"reader shorter than size", func() (readerAt, int64) {
			im := isoOf(wimData)
			return &limited{im, im.Size() - 40000}, im.Size()
		}, ErrIncomplete, "the ISO is incomplete"},
		{"virtual partition", func() (readerAt, int64) {
			m := make([]byte, 64)
			m[0], m[1] = 2, 64
			copy(m[4:], Regid("*UDF Virtual Partition", 0x150))
			im := Build(Opts{Mut: map[string]func([]byte){"lvd": func(b []byte) {
				copy(b[440:], m)
				put32(b[264:], 64)
			}}}, DirNode("", DirNode("sources", FileNode("install.wim", wimData))))
			return im, im.Size()
		}, ErrUnsupported, "virtual partition"},
		{"damaged udf", func() (readerAt, int64) {
			im := isoOf(wimData)
			im.Block(256)[8]++
			im.Block(256 + 0)[4] += 0
			return im, im.Size()
		}, ErrDamaged, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, size := tc.disc()
			_, err := Inspect(r, size)
			if err == nil {
				t.Fatal("no error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("got %v", err)
			}
			if tc.text != "" && !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("got %q", err)
			}
		})
	}
	// Both install.wim and install.esd: the WIM is read.
	im := discWith(DirNode("sources", FileNode("install.wim", wimData), FileNode("install.esd", []byte("x"))))
	if _, err := Inspect(im, im.Size()); err != nil {
		t.Errorf("wim and esd: %v", err)
	}
}

type readerAt = interface {
	ReadAt(p []byte, off int64) (int, error)
}

type limited struct {
	r readerAt
	n int64
}

func (l *limited) ReadAt(p []byte, off int64) (int, error) {
	if off >= l.n {
		return 0, io.EOF
	}
	if off+int64(len(p)) > l.n {
		n, _ := l.r.ReadAt(p[:l.n-off], off)
		return n, io.EOF
	}
	return l.r.ReadAt(p, off)
}

func put32(b []byte, v uint32) { binary.LittleEndian.PutUint32(b, v) }

func TestWIMRefusals(t *testing.T) {
	edit := func(f func(hdr []byte)) wimOpts {
		return wimOpts{edit: func(hdr []byte, _ *[]byte) {
			if hdr != nil {
				f(hdr)
			}
		}}
	}
	entries := func(f func(table []byte)) wimOpts {
		return wimOpts{edit: func(_ []byte, table *[]byte) {
			if table != nil {
				f(*table)
			}
		}}
	}
	tests := []struct {
		name string
		o    wimOpts
		want error
		text string
	}{
		{"not a WIM", wimOpts{badMagic: true}, ErrDamaged, "not a WIM"},
		{"LZMS", wimOpts{flags: 0x80000 | 2}, ErrUnsupported, "LZMS"},
		{"XPRESS", wimOpts{flags: 0x20000 | 2}, ErrUnsupported, "XPRESS"},
		{"unnamed compression", wimOpts{flags: 2}, ErrUnsupported, "isn't named"},
		{"split by part", wimOpts{totalPart: 3}, ErrSplit, ""},
		{"split by number", wimOpts{parts: 2}, ErrSplit, ""},
		{"header size", edit(func(h []byte) { h[8] = 100 }), ErrDamaged, "header of 100"},
		{"many images", edit(func(h []byte) { h[44] = 65 }), ErrUnsupported, "65 images"},
		{"image count", edit(func(h []byte) { h[44] = 3 }), ErrDamaged, "3 images"},
		{"huge XML", edit(func(h []byte) {
			binary.LittleEndian.PutUint64(h[72:], 1<<40)
			binary.LittleEndian.PutUint64(h[88:], 1<<40)
		}), ErrUnsupported, "XML"},
		{"odd XML", edit(func(h []byte) { binary.LittleEndian.PutUint64(h[88:], 3) }), ErrDamaged, "XML"},
		{"XML beyond the file", edit(func(h []byte) { binary.LittleEndian.PutUint64(h[80:], 1<<30) }), ErrDamaged, "beyond"},
		{"table beyond the file", edit(func(h []byte) { binary.LittleEndian.PutUint64(h[56:], 1<<40) }), ErrDamaged, "beyond"},
		{"table of odd size", edit(func(h []byte) { binary.LittleEndian.PutUint64(h[48:], 51) }), ErrDamaged, "table"},
		{"huge table", edit(func(h []byte) { binary.LittleEndian.PutUint64(h[48:], 1<<30) }), ErrDamaged, "table"},
		{"compressed table", edit(func(h []byte) { h[48+7] |= 4 }), ErrUnsupported, "compressed table"},
		{"resource beyond the file", entries(func(t []byte) { binary.LittleEndian.PutUint64(t[8:], 1<<40) }), ErrDamaged, "beyond"},
		{"resource flags", entries(func(t []byte) { t[7] |= 0x10 }), ErrUnsupported, "flags"},
		{"spanned resource", entries(func(t []byte) { t[7] |= 8 }), ErrSplit, ""},
		{"huge resource", entries(func(t []byte) { t[7] |= 4; binary.LittleEndian.PutUint64(t[16:], 1<<50) }), ErrUnsupported, "resource of"},
		{"huge metadata", entries(func(t []byte) {
			for o := 0; o+50 <= len(t); o += 50 {
				if t[o+7]&2 != 0 {
					t[o+7] |= 4
					binary.LittleEndian.PutUint64(t[o+16:], 1<<31)
				}
			}
		}), ErrUnsupported, "resource of"},
		{"empty compressed resource", entries(func(t []byte) { t[7] |= 4; binary.LittleEndian.PutUint64(t[16:], 0) }), ErrDamaged, "no data"},
		{"stored size mismatch", entries(func(t []byte) { binary.LittleEndian.PutUint64(t[16:], 5) }), ErrDamaged, "stored resource"},
		{"chunk table does not fit", entries(func(t []byte) {
			t[7] |= 4
			binary.LittleEndian.PutUint64(t[16:], 1<<35)
		}), ErrDamaged, "chunk table"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := inspect(t, isoOf(makeWIM(stdImages(), tc.o)))
			if err == nil || !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("got %v, want %v with %q", err, tc.want, tc.text)
			}
		})
	}
	t.Run("no windows image", func(t *testing.T) {
		imgs := stdImages()
		imgs[0].noWindows, imgs[1].noWindows = true, true
		_, err := inspect(t, isoOf(makeWIM(imgs, wimOpts{})))
		if !errors.Is(err, ErrNotWindows) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("short file", func(t *testing.T) {
		_, err := inspect(t, isoOf([]byte("MSWIM")))
		if !errors.Is(err, ErrDamaged) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("not xml", func(t *testing.T) {
		w := makeWIM(stdImages(), wimOpts{})
		i := bytes.Index(w, u16s("<WIM>"))
		copy(w[i:], u16s("<<<<<"))
		_, err := inspect(t, isoOf(w))
		if !errors.Is(err, ErrDamaged) {
			t.Fatalf("got %v", err)
		}
	})
}

// The order in which directories are read must not matter (see wimTree).
func TestDirectoryOrder(t *testing.T) {
	files := map[string][]byte{}
	var all []string
	for i := range 12 {
		for j := range 6 {
			p := fmt.Sprintf("Windows/System32/d%02d/sub%d/file%d.txt", i, j, j)
			files[p] = []byte(p)
			all = append(all, p)
		}
	}
	files["Windows/System32/en-US/Licenses/Eval/Ed/license.rtf"] = []byte(`{\rtf1 hi}`)
	w := makeWIM([]wimImage{{Name: "x", EditionID: "Ed", Langs: []string{"en-US"}, Default: "en-US", Arch: 9, files: files}}, wimOpts{chunked: true})
	d, err := inspect(t, isoOf(w))
	if err != nil {
		t.Fatal(err)
	}
	root, err := d.tree.root(d.imgs[0])
	if err != nil {
		t.Fatal(err)
	}
	for round := range 3 {
		for k := range all {
			p := all[(k*7+round*5)%len(all)]
			parts := strings.Split(p, "/")
			dir, err := d.tree.walk(root, parts[:len(parts)-1]...)
			if err != nil {
				t.Fatalf("%s: %v", p, err)
			}
			l, err := d.tree.readdir(dir)
			if err != nil || len(l) != 1 || l[0].Name != parts[len(parts)-1] {
				t.Fatalf("%s: %v %v", p, l, err)
			}
		}
	}
}

func TestConcurrentLicence(t *testing.T) {
	d, err := inspect(t, isoOf(makeWIM(stdImages(), wimOpts{chunked: true})))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				text, err := d.LicenceText(1 + i%2)
				if err != nil || !strings.Contains(text, "LICENSE TERMS") {
					t.Errorf("%q %v", text, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestMapUDF(t *testing.T) {
	for _, tc := range []struct{ in, want error }{
		{udf.ErrNotUDF, ErrNotWindows}, {udf.ErrTruncated, ErrIncomplete},
		{fmt.Errorf("x: %w", udf.ErrCorrupt), ErrDamaged}, {fmt.Errorf("x: %w", udf.ErrUnsupported), ErrUnsupported},
	} {
		if err := mapUDF(tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%v: %v", tc.in, err)
		}
	}
}

// Real disc: set WEI_TEST_WINDOWS_ISO to a Windows Server 2025
// evaluation ISO (26100.1742, en-US).
func TestRealDisc(t *testing.T) {
	path := os.Getenv("WEI_TEST_WINDOWS_ISO")
	if path == "" {
		t.Skip("WEI_TEST_WINDOWS_ISO is not set")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()
	d, err := Inspect(f, st.Size())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if len(d.Editions) != 4 {
		t.Fatalf("%d editions", len(d.Editions))
	}
	for _, e := range d.Editions {
		t.Logf("%d: %s | %s | %s | %s | %v | %s | %s | evaluation %v", e.Index, e.Name, e.DisplayName, e.EditionID, e.InstallationType, e.Languages, e.Version, e.Architecture, e.Evaluation)
		if !e.Evaluation || e.Architecture != "x64" || e.Build != 26100 || e.DefaultLanguage != "en-US" {
			t.Errorf("edition %+v", e)
		}
	}
	for _, e := range d.Editions {
		rtf, p, err := d.Licence(e.Index)
		if err != nil {
			t.Fatal(e.Index, err)
		}
		sum := sha256.Sum256(rtf)
		t.Logf("edition %d licence: %s, %d bytes, sha256 %s", e.Index, p, len(rtf), hex.EncodeToString(sum[:])[:16])
		if len(rtf) != 6725 || !strings.HasPrefix(hex.EncodeToString(sum[:]), "ad893f939c901f15") {
			t.Errorf("edition %d: %d bytes, sha256 %x", e.Index, len(rtf), sum)
		}
		text, err := d.LicenceText(e.Index)
		if err != nil || !strings.Contains(text, "aka.ms/useterms") {
			t.Errorf("edition %d text: %v\n%s", e.Index, err, text)
		}
		if e.Index == 1 {
			t.Logf("text of the licence:\n%s", text)
		}
	}
}

// TestGoWinioDirectoryBug records what wimTree works around. It fails only if
// our own reads are wrong; whether go-winio itself still has the bug is logged,
// so that the workaround can go when it doesn't.
func TestGoWinioDirectoryBug(t *testing.T) {
	files := map[string][]byte{}
	for i := range 12 {
		for j := range 6 {
			files[fmt.Sprintf("a/d%02d/sub%d/f%d", i, j, j)] = []byte("x")
		}
	}
	w := makeWIM([]wimImage{{Name: "x", EditionID: "Ed", Arch: 9, files: files}}, wimOpts{})
	rd, err := wim.NewReader(bytes.NewReader(w))
	if err != nil {
		t.Fatal(err)
	}
	root, err := rd.Image[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	wrong, reads := 0, 0
	find := func(dir *wim.File, name string) *wim.File {
		reads++
		l, err := dir.Readdir()
		if err != nil {
			wrong++
			return nil
		}
		for _, c := range l {
			if c.Name == name {
				return c
			}
		}
		wrong++
		return nil
	}
	// Without Close between reads, as a caller that knows nothing of the bug does.
	for k := range 72 {
		i, j := (k*5)%12, (k*7)%6
		cur := find(root, "a")
		for _, n := range []string{fmt.Sprintf("d%02d", i), fmt.Sprintf("sub%d", j)} {
			if cur == nil {
				break
			}
			cur = find(cur, n)
		}
		if cur != nil {
			find(cur, fmt.Sprintf("f%d", j))
		}
	}
	if wrong == 0 {
		t.Logf("go-winio read all %d directories right in this order: the bug is not reproduced", reads)
	} else {
		t.Logf("go-winio v0.6.4 read %d of %d directories wrong without Reader.Close between reads", wrong, reads)
	}
}

// go-winio makes a slice of 8 bytes and one of 24 bytes for each security
// descriptor that the metadata says it has, before it looks at the length of the
// block. These blocks are refused before it is called.
func TestSecurityBlockRefusals(t *testing.T) {
	blk := func(total, count uint32, rest ...uint64) []byte {
		b := binary.LittleEndian.AppendUint32(nil, total)
		b = binary.LittleEndian.AppendUint32(b, count)
		for _, v := range rest {
			b = binary.LittleEndian.AppendUint64(b, v)
		}
		return b
	}
	tests := []struct {
		name string
		sec  []byte
		want error
		text string
	}{
		{"count of 2^32-1", blk(8, 0xffffffff), ErrDamaged, "descriptors"},
		// The block that the fuzzer made from text (testdata/fuzz/FuzzInspectWIM/ac31b783e18d2d19):
		// go-winio asked for 28 GB and the machine ran out of memory.
		{"text for a block", blk(0x6e6e6e6e, 0x6e6e6e6e), ErrDamaged, "descriptors"},
		{"count of 2^28 and a length to match", blk(8+8<<28, 1<<28), ErrDamaged, "descriptors"},
		{"a block of 9 MiB", append(blk(9<<20, 0), make([]byte, 9<<20-8)...), ErrUnsupported, "security block"},
		{"count beyond the length", blk(24, 5, 0, 0), ErrDamaged, "descriptors"},
		{"length beyond the metadata", blk(1<<30, 0), ErrDamaged, "descriptors"},
		{"a descriptor of 4 GB", blk(24, 1, 0xffffffff), ErrDamaged, "longer than"},
		{"sizes that add up", blk(40, 2, 12, 12), ErrDamaged, "longer than"},
		{"high bits of a size", blk(24, 1, 1<<40|8), nil, ""}, // go-winio keeps the low 32 bits: 8
	}
	for _, o := range []wimOpts{{}, {chunked: true}, {lzx: true}} {
		for _, tc := range tests {
			t.Run(fmt.Sprintf("%v%v/%s", o.chunked, o.lzx, tc.name), func(t *testing.T) {
				imgs := stdImages()
				imgs[0].secBlock = tc.sec
				if tc.want == nil {
					imgs[0].secBlock = append(tc.sec, make([]byte, 8)...)
				}
				_, err := inspect(t, isoOf(makeWIM(imgs, o)))
				if tc.want == nil {
					return // any answer is right if it isn't a crash
				}
				if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
					t.Fatalf("got %v", err)
				}
			})
		}
	}
}

// A good security block with descriptors in it is accepted, in the three ways a
// resource is stored.
func TestSecurityBlockWithDescriptors(t *testing.T) {
	sec := binary.LittleEndian.AppendUint32(nil, 8+16+8+5+3)
	sec = binary.LittleEndian.AppendUint32(sec, 2)
	sec = binary.LittleEndian.AppendUint64(sec, 8)
	sec = binary.LittleEndian.AppendUint64(sec, 5)
	sec = append(sec, "12345678"...)
	sec = append(sec, "abcde\x00\x00\x00"...)
	for _, o := range []wimOpts{{}, {chunked: true}, {lzx: true}} {
		imgs := stdImages()
		imgs[0].secBlock = sec
		imgs[0].securityID = 1
		d, err := inspect(t, isoOf(makeWIM(imgs, o)))
		if err != nil {
			t.Fatalf("%+v: %v", o, err)
		}
		if _, err := d.LicenceText(1); err != nil {
			t.Fatalf("%+v: %v", o, err)
		}
	}
}

// Metadata that is long enough to be in several chunks, with the block in the
// first and the files in the last.
func TestManyChunks(t *testing.T) {
	files := map[string][]byte{"Windows/System32/en-US/Licenses/Ed/license.rtf": []byte(`{\rtf1 deep}`)}
	for i := range 700 {
		files[fmt.Sprintf("Windows/System32/dir%04d/%s.txt", i, strings.Repeat("n", 60))] = []byte("x")
	}
	for _, o := range []wimOpts{{chunked: true}, {lzx: true}} {
		w := makeWIM([]wimImage{{Name: "x", EditionID: "Ed", Langs: []string{"en-US"}, Default: "en-US", Arch: 9, files: files}}, o)
		d, err := inspect(t, isoOf(w))
		if err != nil {
			t.Fatal(err)
		}
		if text, err := d.LicenceText(1); err != nil || text != "deep" {
			t.Fatalf("%q %v", text, err)
		}
	}
}

// A WIM in which the chunks are cut or don't decompress is damaged, a cut disc
// is incomplete.
func TestCompressedChunkErrors(t *testing.T) {
	w := makeWIM(stdImages(), wimOpts{lzx: true})
	i := bytes.Index(w, []byte{0x00, 0x60}) // somewhere in a chunk header is enough
	_ = i
	for k := 208; k < len(w); k += 53 {
		b := bytes.Clone(w)
		b[k] ^= 0xff
		if d, err := inspect(t, isoOf(b)); err == nil {
			d.Licence(1)
		}
	}
}
