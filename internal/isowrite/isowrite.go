// Package isowrite writes a small ISO 9660 disc with a Joliet tree (long
// names in UTF-16, folders) from files in memory. Windows Setup and Windows
// itself read the Joliet tree.
//
// It exists because the pure-Go writer we tried first leaves the path table
// empty, and Windows then can't open any folder on the disc (see
// .agents/docs/design/windows-boxes.md and the trial in JOURNAL.md). Here the
// path tables are written, for both trees, in both byte orders.
//
// Limits (all refused by name, nothing is cut): names of at most 64 UTF-16
// units without / \ : ; * ? and not "." or ".."; folders at most 8 deep; at
// most MaxEntries entries; a file of less than 4 GiB and a disc of at most
// MaxBytes; no Rock Ridge, no El Torito (the disc is not bootable).
package isowrite

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

const sector = 2048

// Limits.
const (
	MaxEntries = 4096
	MaxDepth   = 8
	MaxNameLen = 64
	MaxBytes   = 1 << 30
)

// File is one file of the disc.
type File struct {
	// Name is the path inside the disc, with "/" between folders:
	// "provision/build.ps1". The folders are made as needed.
	Name string
	Data []byte
}

type node struct {
	name     string
	isoName  string
	dir      bool
	data     []byte
	children []*node
	parent   *node
	depth    int

	lba      uint32
	jlba     uint32
	dirSize  uint32
	jdirSize uint32
}

// Write writes the disc. label is the volume label: 1 to 16 characters of
// A-Z, 0-9 and _. t is the time given to every entry (use a fixed one for a
// reproducible disc).
func Write(w io.Writer, label string, files []File, t time.Time) error {
	if err := checkLabel(label); err != nil {
		return err
	}
	root, err := build(files)
	if err != nil {
		return err
	}
	return write(w, root, label, t)
}

func checkLabel(l string) error {
	if l == "" || len(l) > 16 {
		return errors.New("isowrite: the label must have 1 to 16 characters")
	}
	for _, c := range l {
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return fmt.Errorf("isowrite: the label may only have A-Z, 0-9 and _, not %q", c)
		}
	}
	return nil
}

func checkName(n string) error {
	if n == "" || n == "." || n == ".." {
		return fmt.Errorf("isowrite: bad name %q", n)
	}
	if len(utf16.Encode([]rune(n))) > MaxNameLen {
		return fmt.Errorf("isowrite: name too long for Joliet (more than %d characters): %q", MaxNameLen, n)
	}
	for _, c := range n {
		if c < 0x20 || strings.ContainsRune(`/\:;*?`, c) {
			return fmt.Errorf("isowrite: name %q has a character Joliet forbids (%q)", n, c)
		}
	}
	return nil
}

func build(files []File) (*node, error) {
	root := &node{dir: true}
	count := 0
	var total int64
	for _, f := range files {
		parts := strings.Split(f.Name, "/")
		if len(parts) > MaxDepth {
			return nil, fmt.Errorf("isowrite: %q is more than %d folders deep", f.Name, MaxDepth-1)
		}
		cur := root
		for i, p := range parts {
			if err := checkName(p); err != nil {
				return nil, err
			}
			last := i == len(parts)-1
			var found *node
			for _, c := range cur.children {
				if strings.EqualFold(c.name, p) {
					found = c
					break
				}
			}
			if last {
				if found != nil {
					return nil, fmt.Errorf("isowrite: %q is there twice", f.Name)
				}
				if int64(len(f.Data)) >= 1<<32 {
					return nil, fmt.Errorf("isowrite: %q is too large", f.Name)
				}
				total += int64(len(f.Data))
				if total > MaxBytes {
					return nil, fmt.Errorf("isowrite: more than %d bytes of files", MaxBytes)
				}
				cur.children = append(cur.children, &node{name: p, data: f.Data, parent: cur, depth: cur.depth + 1})
				count++
				break
			}
			if found != nil && !found.dir {
				return nil, fmt.Errorf("isowrite: %q is a file and a folder", p)
			}
			if found == nil {
				found = &node{name: p, dir: true, parent: cur, depth: cur.depth + 1}
				cur.children = append(cur.children, found)
				count++
			}
			cur = found
		}
		if count > MaxEntries {
			return nil, fmt.Errorf("isowrite: more than %d entries", MaxEntries)
		}
	}
	assignISONames(root)
	return root, nil
}

func isoChars(s string, max int) string {
	var b strings.Builder
	for _, c := range strings.ToUpper(s) {
		if c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' {
			b.WriteRune(c)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= max {
			break
		}
	}
	return b.String()
}

func assignISONames(n *node) {
	used := map[string]bool{}
	for _, c := range n.children {
		var base, ext string
		if c.dir {
			base = isoChars(c.name, 8)
		} else if i := strings.LastIndexByte(c.name, '.'); i > 0 {
			base, ext = isoChars(c.name[:i], 8), isoChars(c.name[i+1:], 3)
		} else {
			base = isoChars(c.name, 8)
		}
		if base == "" {
			base = "_"
		}
		cand := func(b string) string {
			if c.dir {
				return b
			}
			return b + "." + ext
		}
		name := cand(base)
		for i := 1; used[name]; i++ {
			suf := fmt.Sprintf("~%d", i)
			b := base
			if len(b)+len(suf) > 8 {
				b = b[:8-len(suf)]
			}
			name = cand(b + suf)
		}
		used[name] = true
		c.isoName = name
		if !c.dir {
			c.isoName += ";1"
		}
		if c.dir {
			assignISONames(c)
		}
	}
}

func sortedISO(n *node) []*node {
	cs := append([]*node(nil), n.children...)
	sort.Slice(cs, func(i, j int) bool { return cs[i].isoName < cs[j].isoName })
	return cs
}

func sortedJoliet(n *node) []*node {
	cs := append([]*node(nil), n.children...)
	sort.Slice(cs, func(i, j int) bool { return bytes.Compare(ucs2(cs[i].name), ucs2(cs[j].name)) < 0 })
	return cs
}

func ucs2(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2*len(u))
	for i, v := range u {
		binary.BigEndian.PutUint16(b[2*i:], v)
	}
	return b
}

func both32(v uint32) []byte {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint32(b, v)
	binary.BigEndian.PutUint32(b[4:], v)
	return b
}

func both16(v uint16) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint16(b, v)
	binary.BigEndian.PutUint16(b[2:], v)
	return b
}

func recDate(t time.Time) []byte {
	t = t.UTC()
	return []byte{byte(t.Year() - 1900), byte(t.Month()), byte(t.Day()), byte(t.Hour()), byte(t.Minute()), byte(t.Second()), 0}
}

func volDate(t time.Time) []byte {
	t = t.UTC()
	return []byte(fmt.Sprintf("%04d%02d%02d%02d%02d%02d00", t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second()) + "\x00")
}

func dirRecord(id []byte, lba, size uint32, dir bool, t time.Time) []byte {
	l := 33 + len(id)
	if l%2 == 1 {
		l++
	}
	b := make([]byte, l)
	b[0] = byte(l)
	copy(b[2:], both32(lba))
	copy(b[10:], both32(size))
	copy(b[18:], recDate(t))
	if dir {
		b[25] = 2
	}
	copy(b[28:], both16(1))
	b[32] = byte(len(id))
	copy(b[33:], id)
	return b
}

func dirExtent(n *node, joliet bool, t time.Time) []byte {
	var out bytes.Buffer
	add := func(rec []byte) {
		if out.Len()%sector+len(rec) > sector {
			out.Write(make([]byte, sector-out.Len()%sector))
		}
		out.Write(rec)
	}
	par := n
	if n.parent != nil {
		par = n.parent
	}
	lbaOf := func(x *node) uint32 {
		if joliet {
			return x.jlba
		}
		return x.lba
	}
	sizeOf := func(x *node) uint32 {
		if joliet {
			return x.jdirSize
		}
		return x.dirSize
	}
	add(dirRecord([]byte{0}, lbaOf(n), sizeOf(n), true, t))
	add(dirRecord([]byte{1}, lbaOf(par), sizeOf(par), true, t))
	cs := sortedISO(n)
	if joliet {
		cs = sortedJoliet(n)
	}
	for _, c := range cs {
		id := []byte(c.isoName)
		if joliet {
			id = ucs2(c.name)
		}
		if c.dir {
			add(dirRecord(id, lbaOf(c), sizeOf(c), true, t))
		} else {
			add(dirRecord(id, c.lba, uint32(len(c.data)), false, t))
		}
	}
	if out.Len()%sector != 0 {
		out.Write(make([]byte, sector-out.Len()%sector))
	}
	return out.Bytes()
}

func dirSizeOf(n *node, joliet bool) uint32 {
	return uint32(len(dirExtent(n, joliet, time.Unix(0, 0))))
}

func allDirs(r *node, joliet bool) []*node {
	var out []*node
	q := []*node{r}
	for len(q) > 0 {
		n := q[0]
		q = q[1:]
		out = append(out, n)
		cs := sortedISO(n)
		if joliet {
			cs = sortedJoliet(n)
		}
		for _, c := range cs {
			if c.dir {
				q = append(q, c)
			}
		}
	}
	return out
}

func pathTable(dirs []*node, joliet, little bool) []byte {
	var b bytes.Buffer
	num := map[*node]int{}
	for i, d := range dirs {
		num[d] = i + 1
	}
	for _, d := range dirs {
		var id []byte
		switch {
		case d.parent == nil:
			id = []byte{0}
		case joliet:
			id = ucs2(d.name)
		default:
			id = []byte(d.isoName)
		}
		lba := d.lba
		if joliet {
			lba = d.jlba
		}
		parent := 1
		if d.parent != nil {
			parent = num[d.parent]
		}
		rec := make([]byte, 8+len(id))
		rec[0] = byte(len(id))
		if little {
			binary.LittleEndian.PutUint32(rec[2:], lba)
			binary.LittleEndian.PutUint16(rec[6:], uint16(parent))
		} else {
			binary.BigEndian.PutUint32(rec[2:], lba)
			binary.BigEndian.PutUint16(rec[6:], uint16(parent))
		}
		copy(rec[8:], id)
		b.Write(rec)
		if len(id)%2 == 1 {
			b.WriteByte(0)
		}
	}
	return b.Bytes()
}

func padSect(n int) int { return (n + sector - 1) / sector }

func pad(s string, n int, ucs bool) []byte {
	if ucs {
		b := ucs2(s)
		if len(b) > n {
			b = b[:n]
		}
		for len(b) < n {
			b = append(b, 0, 0x20)
		}
		return b
	}
	b := []byte(strings.ToUpper(s))
	if len(b) > n {
		b = b[:n]
	}
	for len(b) < n {
		b = append(b, ' ')
	}
	return b
}

func volumeDescriptor(typ byte, joliet bool, label string, total uint32, root *node, ptSize uint32, lL, lM uint32, t time.Time) []byte {
	b := make([]byte, sector)
	b[0] = typ
	copy(b[1:], "CD001")
	b[6] = 1
	if joliet {
		copy(b[8:], pad("", 32, true))
		copy(b[40:], pad(label, 32, true))
		copy(b[88:], []byte("%/E"))
	} else {
		copy(b[8:], pad("", 32, false))
		copy(b[40:], pad(label, 32, false))
	}
	copy(b[80:], both32(total))
	copy(b[120:], both16(1))
	copy(b[124:], both16(1))
	copy(b[128:], both16(sector))
	copy(b[132:], both32(ptSize))
	binary.LittleEndian.PutUint32(b[140:], lL)
	binary.BigEndian.PutUint32(b[148:], lM)
	lba, size := root.lba, root.dirSize
	if joliet {
		lba, size = root.jlba, root.jdirSize
	}
	copy(b[156:], dirRecord([]byte{0}, lba, size, true, t)[:34])
	b[156] = 34
	for _, off := range []int{190, 318, 446, 574} {
		copy(b[off:], bytes.Repeat([]byte{' '}, 128))
	}
	for _, off := range []int{702, 739, 776} {
		copy(b[off:], bytes.Repeat([]byte{' '}, 37))
	}
	copy(b[813:], volDate(t))
	copy(b[830:], volDate(t))
	copy(b[847:], []byte("0000000000000000\x00"))
	copy(b[864:], volDate(t))
	b[881] = 1
	return b
}

func write(w io.Writer, root *node, label string, t time.Time) error {
	dirs := allDirs(root, false)
	jdirs := allDirs(root, true)
	for _, d := range dirs {
		d.dirSize = dirSizeOf(d, false)
	}
	for _, d := range jdirs {
		d.jdirSize = dirSizeOf(d, true)
	}
	next := uint32(16 + 3) // system area, then PVD, SVD, terminator
	ptSize, jptSize := len(pathTable(dirs, false, true)), len(pathTable(jdirs, true, true))
	ptL, ptM := next, next+uint32(padSect(ptSize))
	next = ptM + uint32(padSect(ptSize))
	jptL, jptM := next, next+uint32(padSect(jptSize))
	next = jptM + uint32(padSect(jptSize))
	for _, d := range dirs {
		d.lba = next
		next += d.dirSize / sector
	}
	for _, d := range jdirs {
		d.jlba = next
		next += d.jdirSize / sector
	}
	var files []*node
	var collect func(n *node)
	collect = func(n *node) {
		for _, c := range sortedISO(n) {
			if c.dir {
				collect(c)
			} else {
				files = append(files, c)
			}
		}
	}
	collect(root)
	for _, f := range files {
		if len(f.data) == 0 {
			continue
		}
		f.lba = next
		next += uint32(padSect(len(f.data)))
	}
	total := next
	if _, err := w.Write(make([]byte, 16*sector)); err != nil {
		return err
	}
	pvd := volumeDescriptor(1, false, label, total, root, uint32(ptSize), ptL, ptM, t)
	svd := volumeDescriptor(2, true, label, total, root, uint32(jptSize), jptL, jptM, t)
	term := make([]byte, sector)
	term[0] = 255
	copy(term[1:], "CD001")
	term[6] = 1
	for _, b := range [][]byte{pvd, svd, term} {
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	writePad := func(b []byte) error {
		if _, err := w.Write(b); err != nil {
			return err
		}
		if r := len(b) % sector; r != 0 {
			_, err := w.Write(make([]byte, sector-r))
			return err
		}
		return nil
	}
	for _, b := range [][]byte{pathTable(dirs, false, true), pathTable(dirs, false, false), pathTable(jdirs, true, true), pathTable(jdirs, true, false)} {
		if err := writePad(b); err != nil {
			return err
		}
	}
	for _, d := range dirs {
		if err := writePad(dirExtent(d, false, t)); err != nil {
			return err
		}
	}
	for _, d := range jdirs {
		if err := writePad(dirExtent(d, true, t)); err != nil {
			return err
		}
	}
	for _, f := range files {
		if len(f.data) == 0 {
			continue
		}
		if err := writePad(f.data); err != nil {
			return err
		}
	}
	return nil
}
