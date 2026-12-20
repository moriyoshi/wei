package winiso

// A writer of small WIM files for the tests, written from Microsoft's "Windows
// Imaging File Format (WIM)" description (version 1.13). Resources are stored,
// not compressed with LZX (there is no encoder here); with chunked set they are
// laid out as compressed resources whose chunks are stored, which takes go-winio
// through its chunk table code. The real LZX path is tested with a real disc.

import (
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"fmt"
	"sort"
	"strings"
	"unicode/utf16"
)

type wimImage struct {
	Name, Display, EditionID, InstType string
	Langs                              []string
	Default                            string
	Major, Minor, Build, SPBuild       int
	Arch                               int
	noWindows                          bool
	files                              map[string][]byte // "Windows/System32/en-US/x" -> data
	securityID                         uint32            // for dentries of files; 0xffffffff is none
	secBlock                           []byte            // replaces the security block of the metadata when set
}

type wimOpts struct {
	chunked   bool
	lzx       bool // chunked, and every chunk is an LZX stream of one uncompressed block
	flags     uint32
	parts     uint16
	totalPart uint16
	badMagic  bool
	// Header and table changes for the refusal tests.
	edit func(hdr []byte, table *[]byte)
}

type dentry struct {
	name  string
	dir   bool
	data  []byte
	kids  map[string]*dentry
	order []string
}

func newDir() *dentry { return &dentry{dir: true, kids: map[string]*dentry{}} }

func (d *dentry) add(path string, data []byte) {
	parts := strings.Split(path, "/")
	cur := d
	for i, p := range parts {
		if i == len(parts)-1 && data != nil {
			cur.kids[p] = &dentry{name: p, data: data}
			cur.order = append(cur.order, p)
			return
		}
		next, ok := cur.kids[p]
		if !ok {
			next = &dentry{name: p, dir: true, kids: map[string]*dentry{}}
			cur.kids[p] = next
			cur.order = append(cur.order, p)
		}
		cur = next
	}
}

func u16s(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u), byte(u>>8))
	}
	return b
}

func makeWIM(imgs []wimImage, o wimOpts) []byte {
	var body bytes.Buffer
	body.Write(make([]byte, 208))
	var table []byte
	type placed struct{ off, csize, osize int64 }
	place := func(data []byte, metadata bool) (placed, byte) {
		off := int64(body.Len())
		var flags byte
		if metadata {
			flags |= 2
		}
		if o.lzx && len(data) > 0 {
			flags |= 4
			var chunks [][]byte
			for p := 0; p < len(data); p += 32768 {
				chunks = append(chunks, lzxStored(data[p:min(p+32768, len(data))]))
			}
			var tab, all []byte
			pos := 0
			for i, c := range chunks {
				if i > 0 {
					tab = binary.LittleEndian.AppendUint32(tab, uint32(pos))
				}
				pos += len(c)
				all = append(all, c...)
			}
			body.Write(tab)
			body.Write(all)
			return placed{off, int64(len(tab) + len(all)), int64(len(data))}, flags
		}
		if o.chunked && len(data) > 0 {
			flags |= 4
			n := (len(data) + 32767) / 32768
			var tab []byte
			pos := 0
			for i := 1; i < n; i++ {
				pos += 32768
				tab = binary.LittleEndian.AppendUint32(tab, uint32(pos))
			}
			body.Write(tab)
			body.Write(data)
			return placed{off, int64(len(tab) + len(data)), int64(len(data))}, flags
		}
		body.Write(data)
		return placed{off, int64(len(data)), int64(len(data))}, flags
	}
	entry := func(p placed, flags byte, hash [20]byte) []byte {
		e := make([]byte, 50)
		binary.LittleEndian.PutUint64(e, uint64(p.csize)|uint64(flags)<<56)
		binary.LittleEndian.PutUint64(e[8:], uint64(p.off))
		binary.LittleEndian.PutUint64(e[16:], uint64(p.osize))
		binary.LittleEndian.PutUint16(e[24:], 1)
		binary.LittleEndian.PutUint32(e[26:], 1)
		copy(e[30:], hash[:])
		return e
	}

	seen := map[[20]byte]bool{}
	for _, img := range imgs {
		root := newDir()
		paths := make([]string, 0, len(img.files))
		for p := range img.files {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		for _, p := range paths {
			root.add(p, img.files[p])
		}
		// Metadata: the security block, the root entry, then directories.
		var meta []byte
		if img.secBlock != nil {
			meta = append(meta, img.secBlock...)
		} else {
			meta = binary.LittleEndian.AppendUint32(meta, 8)
			meta = binary.LittleEndian.AppendUint32(meta, 0)
		}
		sec := img.securityID
		if sec == 0 {
			sec = 0xffffffff
		}
		var emit func(d *dentry, rootEntry bool) int
		mkEntry := func(d *dentry, name string) []byte {
			names := u16s(name)
			length := (102 + len(names) + 2 + 7) &^ 7
			e := make([]byte, length)
			binary.LittleEndian.PutUint64(e, uint64(length))
			attr := uint32(0x80)
			if d.dir {
				attr = 0x10
			}
			binary.LittleEndian.PutUint32(e[8:], attr)
			binary.LittleEndian.PutUint32(e[12:], sec)
			if !d.dir && len(d.data) > 0 {
				h := sha1.Sum(d.data)
				copy(e[64:], h[:])
			}
			binary.LittleEndian.PutUint16(e[100:], uint16(len(names)))
			copy(e[102:], names)
			return e
		}
		emit = func(d *dentry, rootEntry bool) int {
			// The entries of d, then 8 zero bytes; subdirectories follow.
			start := len(meta)
			var at []int
			for _, n := range d.order {
				k := d.kids[n]
				at = append(at, len(meta))
				meta = append(meta, mkEntry(k, n)...)
			}
			meta = append(meta, make([]byte, 8)...)
			for i, n := range d.order {
				k := d.kids[n]
				if k.dir {
					sub := emit(k, false)
					binary.LittleEndian.PutUint64(meta[at[i]+16:], uint64(sub))
				}
			}
			return start
		}
		rootAt := len(meta)
		meta = append(meta, mkEntry(root, "")...)
		meta = append(meta, make([]byte, 8)...)
		sub := emit(root, true)
		binary.LittleEndian.PutUint64(meta[rootAt+16:], uint64(sub))

		// Files first, so that their hashes are in the table.
		for _, p := range paths {
			data := img.files[p]
			if len(data) == 0 {
				continue
			}
			h := sha1.Sum(data)
			if seen[h] {
				continue
			}
			seen[h] = true
			pl, fl := place(data, false)
			table = append(table, entry(pl, fl, h)...)
		}
		pl, fl := place(meta, true)
		mh := sha1.Sum(meta)
		table = append(table, entry(pl, fl, mh)...)
	}

	// XML, UTF-16LE with a byte order mark.
	var x strings.Builder
	x.WriteString("<WIM>")
	for i, img := range imgs {
		fmt.Fprintf(&x, `<IMAGE INDEX="%d"><NAME>%s</NAME><DISPLAYNAME>%s</DISPLAYNAME>`, i+1, img.Name, img.Display)
		if !img.noWindows {
			fmt.Fprintf(&x, "<WINDOWS><ARCH>%d</ARCH><EDITIONID>%s</EDITIONID><INSTALLATIONTYPE>%s</INSTALLATIONTYPE><LANGUAGES>", img.Arch, img.EditionID, img.InstType)
			for _, l := range img.Langs {
				fmt.Fprintf(&x, "<LANGUAGE>%s</LANGUAGE>", l)
			}
			fmt.Fprintf(&x, "<DEFAULT>%s</DEFAULT></LANGUAGES><VERSION><MAJOR>%d</MAJOR><MINOR>%d</MINOR><BUILD>%d</BUILD><SPBUILD>%d</SPBUILD></VERSION><SYSTEMROOT>WINDOWS</SYSTEMROOT></WINDOWS>",
				img.Default, img.Major, img.Minor, img.Build, img.SPBuild)
		}
		x.WriteString("</IMAGE>")
	}
	x.WriteString("</WIM>")
	xmlBytes := append([]byte{0xff, 0xfe}, u16s(x.String())...)
	xmlOff := int64(body.Len())
	body.Write(xmlBytes)
	if o.edit != nil {
		o.edit(nil, &table)
	}
	tableOff := int64(body.Len())
	body.Write(table)

	out := body.Bytes()
	hdr := out[:208]
	copy(hdr, "MSWIM\x00\x00\x00")
	if o.badMagic {
		hdr[0] = 'X'
	}
	binary.LittleEndian.PutUint32(hdr[8:], 208)
	binary.LittleEndian.PutUint32(hdr[12:], 0x10d00)
	flags := o.flags
	binary.LittleEndian.PutUint32(hdr[16:], flags)
	binary.LittleEndian.PutUint32(hdr[20:], 0x8000)
	parts, total := uint16(1), uint16(1)
	if o.parts != 0 {
		parts = o.parts
	}
	if o.totalPart != 0 {
		total = o.totalPart
	}
	binary.LittleEndian.PutUint16(hdr[40:], parts)
	binary.LittleEndian.PutUint16(hdr[42:], total)
	binary.LittleEndian.PutUint32(hdr[44:], uint32(len(imgs)))
	binary.LittleEndian.PutUint64(hdr[48:], uint64(len(table)))
	binary.LittleEndian.PutUint64(hdr[56:], uint64(tableOff))
	binary.LittleEndian.PutUint64(hdr[64:], uint64(len(table)))
	binary.LittleEndian.PutUint64(hdr[72:], uint64(len(xmlBytes)))
	binary.LittleEndian.PutUint64(hdr[80:], uint64(xmlOff))
	binary.LittleEndian.PutUint64(hdr[88:], uint64(len(xmlBytes)))
	if o.edit != nil {
		o.edit(hdr, nil)
	}
	return out
}

// lzxStored is data as the LZX stream of a WIM chunk that holds one block of
// the "uncompressed" type: three bits of type, one bit "not full", 16 bits of
// size, bits up to the end of the 16-bit word, the three recent offsets, the data.
func lzxStored(data []byte) []byte {
	n := len(data)
	out := []byte{0, 0, 0, 0}
	binary.LittleEndian.PutUint16(out, uint16(0b0110<<12|n>>4))
	binary.LittleEndian.PutUint16(out[2:], uint16(n&15)<<12)
	for range 3 {
		out = binary.LittleEndian.AppendUint32(out, 1)
	}
	return append(out, data...)
}
