package compositor

import (
	"image"
	"image/color"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"

	"github.com/moriyoshi/wei/internal/screen/compositor/fontdata"
)

// Limits on what is read from the guest's font directories.
const (
	maxFontFiles   = 24        // files kept in the fallback chain
	maxFontScan    = 4000      // directory entries looked at
	maxFontFileLen = 128 << 20 // larger files are skipped
	fontPx         = 14.0      // size of system fonts next to the 16 pixel embedded font
)

// fontStack draws text for title bars and the empty-desktop notice. Each
// character comes from the first of: the guest's fonts (TrueType, OpenType and
// collections, parsed lazily by a pure Go rasteriser), the embedded Japanese
// bitmap font, and finally a question mark. All use is on the compositor
// goroutine.
type fontStack struct {
	files  []string // nil: scan the usual directories on first use
	loaded bool
	faces  []*sysFace
	logf   func(string, ...any)
}

type sysFace struct {
	path string
	f    *sfnt.Font
	buf  sfnt.Buffer
	face font.Face // size fontPx
	big  font.Face // size 2*fontPx, made on demand
	bad  bool
	file *os.File
}

func newFontStack(files []string, logf func(string, ...any)) *fontStack {
	return &fontStack{files: files, logf: logf}
}

// defaultFontDirs are searched when no font files are configured.
func defaultFontDirs() []string {
	dirs := []string{"/usr/share/fonts", "/usr/local/share/fonts"}
	if h := os.Getenv("XDG_DATA_HOME"); h != "" && filepath.IsAbs(h) {
		dirs = append(dirs, filepath.Join(h, "fonts"))
	} else if h := os.Getenv("HOME"); h != "" && filepath.IsAbs(h) {
		dirs = append(dirs, filepath.Join(h, ".local/share/fonts"))
	}
	if h := os.Getenv("HOME"); h != "" && filepath.IsAbs(h) {
		dirs = append(dirs, filepath.Join(h, ".fonts"))
	}
	return dirs
}

// fontRank orders candidate files: plain sans fonts with wide coverage first,
// CJK fonts after them (they are asked for characters the others lack).
// A negative rank drops the file.
func fontRank(path string) int {
	b := strings.ToLower(filepath.Base(path))
	switch ext := filepath.Ext(b); ext {
	case ".ttf", ".otf", ".ttc", ".otc":
	default:
		return -1
	}
	for _, bad := range []string{"bold", "italic", "oblique", "light", "thin", "black", "condensed", "semi", "extra", "medium", "demi", "narrow", "symbol", "emoji", "math", "color"} {
		if strings.Contains(b, bad) {
			return -1
		}
	}
	score := 5
	switch {
	case strings.Contains(b, "dejavusans") && !strings.Contains(b, "mono"):
		score = 0
	case strings.Contains(b, "notosans-regular"), strings.Contains(b, "liberationsans"), strings.Contains(b, "freesans"):
		score = 1
	case strings.Contains(b, "cjk"), strings.Contains(b, "ipa"), strings.Contains(b, "takao"), strings.Contains(b, "vl-"), strings.Contains(b, "gothic"), strings.Contains(b, "noto") && strings.Contains(b, "jp"):
		score = 3
	case strings.Contains(b, "mono"), strings.Contains(b, "serif"):
		score = 8
	}
	return score
}

func (fs_ *fontStack) scan() []string {
	type cand struct {
		p string
		r int
	}
	var cs []cand
	seen := 0
	for _, root := range defaultFontDirs() {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if seen++; seen > maxFontScan {
				return fs.SkipAll
			}
			if d.IsDir() {
				if strings.Count(strings.TrimPrefix(p, root), "/") > 6 {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() { // symlinks are not followed
				return nil
			}
			if r := fontRank(p); r >= 0 {
				cs = append(cs, cand{p, r})
			}
			return nil
		})
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].r != cs[j].r {
			return cs[i].r < cs[j].r
		}
		return cs[i].p < cs[j].p
	})
	var out []string
	for _, c := range cs {
		out = append(out, c.p)
		if len(out) >= maxFontFiles {
			break
		}
	}
	return out
}

func (fs_ *fontStack) load() {
	if fs_.loaded {
		return
	}
	fs_.loaded = true
	files := fs_.files
	if files == nil {
		files = fs_.scan()
	}
	for _, p := range files {
		if len(fs_.faces) >= maxFontFiles {
			break
		}
		fs_.open(p)
	}
}

// open parses one font file (all fonts of a collection) without reading the
// whole file, and without trusting it: any failure or panic drops the file.
func (fs_ *fontStack) open(p string) {
	defer func() {
		if r := recover(); r != nil {
			fs_.logf("font %s: %v", p, r)
		}
	}()
	f, err := os.Open(p)
	if err != nil {
		return
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxFontFileLen || st.Size() < 12 {
		f.Close()
		return
	}
	var fonts []*sfnt.Font
	if strings.HasSuffix(strings.ToLower(p), "c") { // .ttc, .otc
		col, err := opentype.ParseCollectionReaderAt(f)
		if err == nil {
			for i := 0; i < col.NumFonts() && i < 8; i++ {
				if ft, err := col.Font(i); err == nil {
					fonts = append(fonts, ft)
				}
			}
		}
	} else if ft, err := opentype.ParseReaderAt(f); err == nil {
		fonts = append(fonts, ft)
	}
	if len(fonts) == 0 {
		f.Close()
		fs_.logf("font %s: not usable", p)
		return
	}
	for _, ft := range fonts {
		face, err := opentype.NewFace(ft, &opentype.FaceOptions{Size: fontPx, DPI: 72, Hinting: font.HintingNone})
		if err != nil {
			continue
		}
		fs_.faces = append(fs_.faces, &sysFace{path: p, f: ft, face: face, file: f})
	}
}

// sysFor returns the first guest font that has r, or nil.
func (fs_ *fontStack) sysFor(r rune) (sf *sysFace) {
	for _, s := range fs_.faces {
		if s.bad {
			continue
		}
		func() {
			defer func() {
				if x := recover(); x != nil {
					s.bad = true
					fs_.logf("font %s: %v", s.path, x)
				}
			}()
			if i, err := s.f.GlyphIndex(&s.buf, r); err == nil && i != 0 {
				sf = s
			}
		}()
		if sf != nil {
			return sf
		}
	}
	return nil
}

// render draws text at scale 1 or 2 into an alpha bitmap.
func (fs_ *fontStack) render(text string, scale int) *bitmap {
	if scale < 1 {
		scale = 1
	}
	fs_.load()
	type item struct {
		r     rune
		sys   *sysFace
		adv   int
		rows  []byte
		width int // embedded glyph width in dots, 0 for system
	}
	var items []item
	total := 0
	for n, r := range text {
		if n > 4096 {
			break
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			continue
		}
		it := item{r: r}
		if s := fs_.sysFor(r); s != nil {
			it.sys = s
			it.adv = fs_.advance(s, r, scale)
		} else if rows, w, ok := fontdata.Glyph(r); ok {
			it.rows, it.width, it.adv = rows, w, w*scale
		} else if rows, w, ok := fontdata.Glyph('?'); ok {
			it.r, it.rows, it.width, it.adv = '?', rows, w, w*scale
		}
		if it.adv <= 0 {
			continue
		}
		items = append(items, it)
		total += it.adv
		if total > 8192 {
			break
		}
	}
	if total <= 0 {
		return &bitmap{}
	}
	h := (fontdata.Height + 2) * scale
	base := fontdata.Ascent * scale
	img := image.NewAlpha(image.Rect(0, 0, total, h))
	x := 0
	for _, it := range items {
		switch {
		case it.sys != nil:
			fs_.drawSys(img, it.sys, it.r, x, base, scale)
		default:
			bpr := it.width / 8
			for row := 0; row < fontdata.Height; row++ {
				for col := 0; col < it.width; col++ {
					if it.rows[row*bpr+col/8]&(0x80>>(col%8)) != 0 {
						for dy := 0; dy < scale; dy++ {
							for dx := 0; dx < scale; dx++ {
								img.Pix[(row*scale+dy)*img.Stride+x+col*scale+dx] = 255
							}
						}
					}
				}
			}
		}
		x += it.adv
	}
	return &bitmap{w: total, h: h, a: img.Pix}
}

func (fs_ *fontStack) faceFor(s *sysFace, scale int) font.Face {
	if scale <= 1 {
		return s.face
	}
	if s.big == nil {
		f, err := opentype.NewFace(s.f, &opentype.FaceOptions{Size: fontPx * 2, DPI: 72, Hinting: font.HintingNone})
		if err != nil {
			return s.face
		}
		s.big = f
	}
	return s.big
}

func (fs_ *fontStack) advance(s *sysFace, r rune, scale int) (adv int) {
	defer func() {
		if x := recover(); x != nil {
			s.bad = true
			adv = 0
		}
	}()
	a, ok := fs_.faceFor(s, scale).GlyphAdvance(r)
	if !ok {
		return 0
	}
	return a.Ceil()
}

func (fs_ *fontStack) drawSys(img *image.Alpha, s *sysFace, r rune, x, base, scale int) {
	defer func() {
		if x := recover(); x != nil {
			s.bad = true
		}
	}()
	d := font.Drawer{Dst: img, Src: image.NewUniform(color.Alpha{255}), Face: fs_.faceFor(s, scale), Dot: fixed.P(x, base)}
	d.DrawString(string(r))
}
