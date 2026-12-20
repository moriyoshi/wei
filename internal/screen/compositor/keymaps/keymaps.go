// Package keymaps holds the keyboard layouts of xkeyboard-config: every layout
// and variant of rules/evdev.xml and rules/evdev.extras.xml, compiled once by
// libxkbcommon (scripts/xkb/gen.sh) into the keymap text a Wayland client reads
// and into the tables the compositor works from. No xkb code is linked and the
// guest needs no xkb data: everything is in data/keymaps.bin.
//
// The data is shared and compressed: the sections every layout has in common
// (keycodes, types, compat) are stored once, the symbols of a layout as the
// difference from the US layout, and the layouts in blocks that are inflated
// one at a time, so a layout in use costs a few hundred KiB of memory for the
// moment it is loaded and about 30 KiB after.
//
// File format (little endian; uvarint is encoding/binary's):
//
//	"XKBM" 1
//	uvarint n; n names (uvarint length, bytes)            the layouts, in the order of kblayouts
//	z(parts)      5 strings: the text before, between and after the four sections
//	z(shared)     uvarint n; n x (uvarint kind 0 keycodes 1 types 2 compat, uvarint length, text)
//	z(keysyms)    uvarint n; n x (uvarint keysym delta from the one before, uvarint rune)
//	z(base)       the symbols of the first layout ("us"): uvarint n; statements (uvarint length, text);
//	              uvarint n; rows (key, group<<4|level, uvarint keysym, mods)
//	uvarint nblocks; per block: uvarint first layout, uvarint count, uvarint compressed length
//	blocks        z(...) each: per layout: uvarint length of the record, then
//	                keycodes id, types id, compat id, groups | latin2<<7 (4 bytes),
//	                uvarint nops; ops (0 equal n, 1 delete n of the base statements; 2 insert n
//	                statements: uvarint byte length, text),
//	                uvarint nkeys; per key that differs from the base (key, uvarint nrows; rows),
//	                uvarint neffects; (key, dep, lock, latch, again)
//
// z(x) is uvarint raw length, uvarint compressed length, a raw deflate stream.
package keymaps

import (
	"bytes"
	"compress/flate"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
)

//go:embed data/keymaps.bin
var blob []byte

// symPrefix opens the symbols section of every layout; the section ends with "};\n".
const symPrefix = "xkb_symbols \"(unnamed)\" {\n"

// Row is what one key gives at one level of one group, and the real
// modifiers (xkb masks) that select the level: the smallest set libxkbcommon
// lists for it. A key whose level has no keysym, or several, has no row.
type Row struct {
	Key   uint8 // Linux evdev code
	Group uint8
	Level uint8
	Sym   uint32
	Mods  uint8
}

// Effect is what pressing a key does to the modifiers, from the state with
// none: Dep is held while it is down, Lock is toggled by the press, Latch is
// set for the next key by the release; Again says what a second tap does while it is
// latched (AgainKeep, AgainCancel, AgainLock).
type Effect struct {
	Key   uint8
	Dep   uint8
	Lock  uint8
	Latch uint8
	Again uint8
}

// What tapping a latch key again does while it is latched.
const (
	AgainKeep   = 0 // the key is pressed as before and the latch stays
	AgainCancel = 1 // the latch is cancelled
	AgainLock   = 2 // the modifier is locked
)

// Layout is one keymap: what a client is sent and what the compositor needs.
type Layout struct {
	Name    string
	Text    string // the xkb_keymap, format text v1
	Groups  int    // 2 when the Latin layout "us" follows the layout as its second group
	Latin2  bool   // true when Groups is 2 only for that reason
	Rows    []Row  // by key, group, level
	Effects []Effect

	strokeOnce sync.Once
	strokes    map[rune]Stroke
}

var (
	loadOnce sync.Once
	loadErr  error
	hdr      header
)

type header struct {
	names   []string
	index   map[string]int
	parts   [5]string
	shared  [3][]string
	keysyms map[uint32]rune
	baseSt  []string
	baseRow []Row
	blocks  []block
	data    []byte // after the block table
}

type block struct {
	first, count int
	off, zlen    int
}

// Names lists the layouts, in the order of their ids in the table.
func Names() []string {
	loadOnce.Do(func() { loadErr = parseHeader() })
	if loadErr != nil {
		return nil
	}
	return hdr.names
}

// Has says whether the layout is in the data.
func Has(name string) bool {
	loadOnce.Do(func() { loadErr = parseHeader() })
	_, ok := hdr.index[name]
	return ok
}

// Rune is the character a keysym stands for (0, false for the keysyms that are
// not characters: Shift_L, dead keys, F1, ...).
func Rune(sym uint32) (rune, bool) {
	loadOnce.Do(func() { loadErr = parseHeader() })
	switch {
	case sym >= 0x20 && sym <= 0x7e, sym >= 0xa0 && sym <= 0xff:
		return rune(sym), true
	case sym >= 0x01000100 && sym <= 0x0110ffff:
		return rune(sym - 0x01000000), true
	}
	r, ok := hdr.keysyms[sym]
	return r, ok
}

// ErrUnknown is the error of Load for a name that is not a layout.
var ErrUnknown = errors.New("unknown keyboard layout")

// Load inflates and decodes one layout.
func Load(name string) (*Layout, error) {
	loadOnce.Do(func() { loadErr = parseHeader() })
	if loadErr != nil {
		return nil, loadErr
	}
	n, ok := hdr.index[name]
	if !ok {
		return nil, fmt.Errorf("%w %q", ErrUnknown, name)
	}
	return decodeLayout(n)
}

type reader struct {
	b   []byte
	err error
}

func (r *reader) uv() uint64 {
	if r.err != nil {
		return 0
	}
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.err = io.ErrUnexpectedEOF
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) byte() byte {
	if r.err != nil || len(r.b) == 0 {
		r.err = io.ErrUnexpectedEOF
		return 0
	}
	c := r.b[0]
	r.b = r.b[1:]
	return c
}

func (r *reader) bytes(n uint64) []byte {
	if r.err != nil || uint64(len(r.b)) < n {
		r.err = io.ErrUnexpectedEOF
		return nil
	}
	c := r.b[:n]
	r.b = r.b[n:]
	return c
}

func (r *reader) str() string { return string(r.bytes(r.uv())) }

// z reads one deflated section.
func (r *reader) z() []byte {
	raw, zl := r.uv(), r.uv()
	zb := r.bytes(zl)
	if r.err != nil {
		return nil
	}
	return inflate(zb, raw, &r.err)
}

func inflate(zb []byte, raw uint64, errp *error) []byte {
	if raw > 64<<20 {
		*errp = errors.New("keymaps: section too big")
		return nil
	}
	out := make([]byte, raw)
	fr := flate.NewReader(bytes.NewReader(zb))
	if _, err := io.ReadFull(fr, out); err != nil {
		*errp = fmt.Errorf("keymaps: inflate: %w", err)
		return nil
	}
	return out
}

func parseHeader() error {
	if len(blob) < 5 || string(blob[:4]) != "XKBM" || blob[4] != 1 {
		return errors.New("keymaps: bad data")
	}
	r := &reader{b: blob[5:]}
	n := r.uv()
	hdr.names = make([]string, 0, n)
	hdr.index = make(map[string]int, n)
	for i := uint64(0); i < n && r.err == nil; i++ {
		s := r.str()
		hdr.index[s] = int(i)
		hdr.names = append(hdr.names, s)
	}
	pr := &reader{b: r.z()}
	for i := range hdr.parts {
		hdr.parts[i] = pr.str()
	}
	sr := &reader{b: r.z()}
	for i, c := uint64(0), sr.uv(); i < c && sr.err == nil; i++ {
		kind := sr.uv()
		t := sr.str()
		if kind > 2 {
			return errors.New("keymaps: bad section kind")
		}
		hdr.shared[kind] = append(hdr.shared[kind], t)
	}
	kr := &reader{b: r.z()}
	cnt := kr.uv()
	hdr.keysyms = make(map[uint32]rune, cnt)
	var sym uint64
	for i := uint64(0); i < cnt && kr.err == nil; i++ {
		sym += kr.uv()
		hdr.keysyms[uint32(sym)] = rune(kr.uv())
	}
	br := &reader{b: r.z()}
	for i, c := uint64(0), br.uv(); i < c && br.err == nil; i++ {
		hdr.baseSt = append(hdr.baseSt, br.str())
	}
	hdr.baseRow = readRows(br)
	nb := r.uv()
	off := 0
	for i := uint64(0); i < nb && r.err == nil; i++ {
		b := block{first: int(r.uv()), count: int(r.uv()), zlen: int(r.uv())}
		b.off = off
		off += b.zlen
		hdr.blocks = append(hdr.blocks, b)
	}
	hdr.data = r.b
	for _, e := range []error{r.err, pr.err, sr.err, kr.err, br.err} {
		if e != nil {
			return fmt.Errorf("keymaps: %w", e)
		}
	}
	if off > len(hdr.data) {
		return errors.New("keymaps: truncated")
	}
	return nil
}

func readRows(r *reader) []Row {
	n := r.uv()
	if n > 1<<16 {
		r.err = errors.New("too many rows")
		return nil
	}
	rows := make([]Row, 0, n)
	var key uint8
	for i := uint64(0); i < n && r.err == nil; i++ {
		key = r.byte()
		gl := r.byte()
		sym := r.uv()
		m := r.byte()
		rows = append(rows, Row{Key: key, Group: gl >> 4, Level: gl & 15, Sym: uint32(sym), Mods: m})
	}
	return rows
}

func decodeLayout(n int) (*Layout, error) {
	bi := sort.Search(len(hdr.blocks), func(i int) bool { return hdr.blocks[i].first+hdr.blocks[i].count > n })
	if bi == len(hdr.blocks) || hdr.blocks[bi].first > n {
		return nil, errors.New("keymaps: layout without a block")
	}
	b := hdr.blocks[bi]
	br := &reader{b: hdr.data[b.off : b.off+b.zlen]}
	raw := br.z()
	if br.err != nil {
		return nil, br.err
	}
	rr := &reader{b: raw}
	var rec []byte
	for i := b.first; i <= n; i++ {
		rec = rr.bytes(rr.uv())
	}
	if rr.err != nil {
		return nil, rr.err
	}
	return decodeRecord(n, rec)
}

func decodeRecord(n int, rec []byte) (*Layout, error) {
	r := &reader{b: rec}
	kc, ty, co := int(r.byte()), int(r.byte()), int(r.byte())
	gf := r.byte()
	l := &Layout{Name: hdr.names[n], Groups: int(gf & 0x7f), Latin2: gf&0x80 != 0}
	if kc >= len(hdr.shared[0]) || ty >= len(hdr.shared[1]) || co >= len(hdr.shared[2]) {
		return nil, errors.New("keymaps: bad section id")
	}
	// symbols: the base statements with the edit script applied
	var sy strings.Builder
	pos := 0
	for i, c := uint64(0), r.uv(); i < c && r.err == nil; i++ {
		op, cnt := r.byte(), int(r.uv())
		switch op {
		case 0:
			if pos+cnt > len(hdr.baseSt) {
				return nil, errors.New("keymaps: bad edit")
			}
			for _, s := range hdr.baseSt[pos : pos+cnt] {
				sy.WriteString(s)
			}
			pos += cnt
		case 1:
			pos += cnt
		case 2:
			sy.Write(r.bytes(r.uv()))
		default:
			return nil, errors.New("keymaps: bad op")
		}
	}
	p := hdr.parts
	l.Text = p[0] + hdr.shared[0][kc] + p[1] + hdr.shared[1][ty] + p[2] + hdr.shared[2][co] + p[3] + symPrefix + sy.String() + "};\n" + p[4]
	// rows: the base rows with the changed keys replaced
	changed := map[uint8][]Row{}
	for i, c := uint64(0), r.uv(); i < c && r.err == nil; i++ {
		key := r.byte()
		nr := r.uv()
		rows := make([]Row, 0, nr)
		for j := uint64(0); j < nr && r.err == nil; j++ {
			gl := r.byte()
			sym := r.uv()
			rows = append(rows, Row{Key: key, Group: gl >> 4, Level: gl & 15, Sym: uint32(sym), Mods: r.byte()})
		}
		changed[key] = rows
	}
	seen := map[uint8]bool{}
	var out []Row
	for _, row := range hdr.baseRow {
		if cr, ok := changed[row.Key]; ok {
			if !seen[row.Key] {
				seen[row.Key] = true
				out = append(out, cr...)
			}
			continue
		}
		out = append(out, row)
	}
	for k, cr := range changed {
		if !seen[k] {
			out = append(out, cr...)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		if a.Group != b.Group {
			return a.Group < b.Group
		}
		return a.Level < b.Level
	})
	l.Rows = out
	for i, c := uint64(0), r.uv(); i < c && r.err == nil; i++ {
		e := Effect{Key: r.byte(), Dep: r.byte(), Lock: r.byte(), Latch: r.byte()}
		e.Again = r.byte()
		l.Effects = append(l.Effects, e)
	}
	if r.err != nil {
		return nil, fmt.Errorf("keymaps: %w", r.err)
	}
	return l, nil
}
