// Package udftest writes small UDF volumes for the tests of the reader and of
// the packages above it. It is written from ECMA-167 and the OSTA UDF
// specification, as the reader is, but shares no code with it, so that a
// misreading of the standard shows in the tests. It makes unusual and damaged
// volumes too. It is for tests only.
package udftest

// The image keeps only the sectors that hold structures, so a volume of
// several gigabytes costs a few kilobytes: file data may be a pattern made on
// reading.

import (
	"encoding/binary"
	"io"
	"sort"
	"unicode/utf16"
)

const blockSize = 2048

type pattern struct {
	off, n int64
	gen    func(off int64) byte // off counts from the start of the pattern
}

// Image is an io.ReaderAt over sparse sectors and patterns.
type Image struct {
	size      int64
	blocks    map[int64][]byte
	pats      []pattern
	partStart int64
}

// Block returns sector n for changing; a sector that isn't there is made.
func (im *Image) Block(n int64) []byte {
	b := im.blocks[n]
	if b == nil {
		b = make([]byte, blockSize)
		im.blocks[n] = b
		if (n+1)*blockSize > im.size {
			im.size = (n + 1) * blockSize
		}
	}
	return b
}

func (im *Image) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if off >= im.size {
		return 0, io.EOF
	}
	n := int64(len(p))
	if rest := im.size - off; n > rest {
		n = rest
	}
	out := p[:n]
	clear(out)
	for s := off / blockSize; s*blockSize < off+n; s++ {
		if b := im.blocks[s]; b != nil {
			lo := max(off, s*blockSize)
			hi := min(off+n, (s+1)*blockSize)
			copy(out[lo-off:hi-off], b[lo-s*blockSize:])
		}
	}
	for _, pt := range im.pats {
		lo, hi := max(off, pt.off), min(off+n, pt.off+pt.n)
		for x := lo; x < hi; x++ {
			out[x-off] = pt.gen(x - pt.off)
		}
	}
	if n < int64(len(p)) {
		return int(n), io.EOF
	}
	return int(n), nil
}

// Patch overwrites bytes of the image.
func (im *Image) Patch(off int64, b []byte) {
	for i := range b {
		im.Block((off + int64(i)) / blockSize)[(off+int64(i))%blockSize] = b[i]
	}
}

// Compact returns the image as the fuzz tests take it: a list of records, each
// a sector number (2 bytes), a length (2 bytes) and that many bytes of the
// sector, for every sector that holds anything, without its trailing zeros.
// It is for images of fewer than 65536 sectors.
func (im *Image) Compact() []byte {
	var secs []int64
	for s := range im.blocks {
		secs = append(secs, s)
	}
	sort.Slice(secs, func(i, j int) bool { return secs[i] < secs[j] })
	var out []byte
	for _, s := range secs {
		b := im.blocks[s]
		n := len(b)
		for n > 0 && b[n-1] == 0 {
			n--
		}
		if n == 0 || s > 0xffff {
			continue
		}
		out = append(out, byte(s), byte(s>>8), byte(n), byte(n>>8))
		out = append(out, b[:n]...)
	}
	return out
}

// Expand is the reverse of Compact. Any input makes an image: records that are
// cut off or out of order are used as far as they go, and the image ends at the
// last sector that was written.
func Expand(data []byte) *Image {
	im := &Image{blocks: map[int64][]byte{}}
	for len(data) >= 4 {
		s, n := int64(data[0])|int64(data[1])<<8, int(data[2])|int(data[3])<<8
		data = data[4:]
		n = min(n, len(data), blockSize)
		copy(im.Block(s), data[:n])
		data = data[n:]
	}
	return im
}

// Opts chooses how the volume is written.
type Opts struct {
	AD         string // "short" (default), "long" or "embed" for files that fit
	EFE        bool   // Extended File Entries
	MaxPiece   int64  // the longest extent; default as long as 30 bits allow
	ADsInEntry int    // allocation descriptors in the entry before a continuation; 0 for no limit
	Wide       bool   // file names always with 16 bits
	Compact    bool   // keep all structures at sector 256 and after
	EmbedDirs  bool   // directories inside their entry when they fit
	EndAnchor  bool   // a second anchor at the last sector minus 256
	PadSectors int64  // make the disc at least this long
	Revision   uint16 // default 0x0102
	// mut changes a descriptor before its tag is made, so that the tag stays
	// valid. Keys: "avdp", "lvd", "pd", "fsd", "fe:" and a name.
	Mut map[string]func([]byte)
}

// A Node is a file or directory to write.
type Node struct {
	Name    string
	Dir     bool
	Data    []byte
	Size    int64
	Gen     func(off int64) byte // data of a big file, made on reading
	Kids    []*Node
	Deleted bool // a directory entry that is marked deleted
	Parts   []Part
	LBN     uint32
	Typ     uint8  // file type; 0 means 4 for a directory and 5 for a file
	Flags   uint16 // ORed into the flags of the ICB tag
}

// Part describes one extent of a file written in pieces of chosen size.
type Part struct {
	N    int64
	Kind uint32 // 0 recorded, 1 allocated but not recorded, 2 not allocated
}

// FileNode is a file with the data given.
func FileNode(name string, data []byte) *Node {
	return &Node{Name: name, Data: data, Size: int64(len(data))}
}

// DirNode is a directory.
func DirNode(name string, kids ...*Node) *Node { return &Node{Name: name, Dir: true, Kids: kids} }

type builder struct {
	o         Opts
	im        *Image
	next      uint32 // next free block of the partition
	partStart int64
	partLen   uint32
}

func (b *builder) mut(key string, buf []byte) {
	if f := b.o.Mut[key]; f != nil {
		f(buf)
	}
}

func tagBlock(buf []byte, id uint16, loc uint32, crcLen int) {
	binary.LittleEndian.PutUint16(buf[0:], id)
	binary.LittleEndian.PutUint16(buf[2:], 3)
	buf[5] = 0
	binary.LittleEndian.PutUint16(buf[6:], 1)
	binary.LittleEndian.PutUint16(buf[10:], uint16(crcLen))
	binary.LittleEndian.PutUint32(buf[12:], loc)
	binary.LittleEndian.PutUint16(buf[8:], crc16(buf[16:16+crcLen]))
	var sum byte
	for i, x := range buf[:16] {
		if i != 4 {
			sum += x
		}
	}
	buf[4] = sum
}

// Regid makes an entity identifier, 1/7.4 and UDF 2.1.5.
func Regid(id string, suffix uint16) []byte {
	r := make([]byte, 32)
	copy(r[1:24], id)
	binary.LittleEndian.PutUint16(r[24:], suffix)
	return r
}

func put32(b []byte, v uint32) { binary.LittleEndian.PutUint32(b, v) }
func put16(b []byte, v uint16) { binary.LittleEndian.PutUint16(b, v) }
func put64(b []byte, v uint64) { binary.LittleEndian.PutUint64(b, v) }

func (b *builder) alloc(n int64) uint32 {
	l := b.next
	b.next += uint32(n)
	return l
}

// build writes the tree and returns the image. The partition starts at sector
// 260 (or 300 for a compact layout), the volume descriptors are at 32 (or 257).
// Build writes the tree and returns the image. The partition starts at sector
// 260 (or 300 for a compact layout), the volume descriptors are at 32 (or 257).
func Build(o Opts, root *Node) *Image {
	if o.Revision == 0 {
		o.Revision = 0x0102
	}
	if o.MaxPiece == 0 {
		o.MaxPiece = 0x3fffffff &^ (blockSize - 1)
	}
	b := &builder{o: o, im: &Image{blocks: map[int64][]byte{}}}
	im := b.im
	mainVDS, resVDS, partStart := int64(32), int64(48), int64(260)
	if o.Compact {
		mainVDS, resVDS, partStart = 257, 273, 300
	}
	b.partStart = partStart
	im.partStart = partStart

	// Volume recognition, 2/9 and 3/9.1, behind an ISO 9660 stub.
	for i, id := range []string{"CD001", "BEA01", "NSR03", "TEA01"} {
		blk := im.Block(int64(16 + i))
		blk[0] = 0
		if i == 0 {
			blk[0] = 1
		}
		copy(blk[1:], id)
		blk[6] = 1
	}

	// The partition: the file set descriptor at block 0, then entries and data.
	b.next = 1
	var assign func(n *Node)
	assign = func(n *Node) {
		n.LBN = b.alloc(1)
		for _, k := range n.Kids {
			assign(k)
		}
	}
	assign(root)
	b.writeFileSet(root)
	var write func(n, parent *Node)
	write = func(n, parent *Node) {
		b.writeNode(n, parent)
		for _, k := range n.Kids {
			write(k, n)
		}
	}
	write(root, root)
	b.partLen = b.next
	end := partStart + int64(b.partLen)

	// Volume descriptor sequences, 3/10.
	for _, at := range []int64{mainVDS, resVDS} {
		b.writeVDS(at)
	}
	// Anchors, 3/10.2, at 256 and optionally at N-256.
	anchor := func(sec int64) {
		blk := im.Block(sec)
		put32(blk[16:], 16*blockSize)
		put32(blk[20:], uint32(mainVDS))
		put32(blk[24:], 16*blockSize)
		put32(blk[28:], uint32(resVDS))
		b.mut("avdp", blk)
		tagBlock(blk, 2, uint32(sec), 496)
	}
	anchor(256)
	if end < 258 {
		end = 258
	}
	im.size = max(im.size, end*blockSize, o.PadSectors*blockSize)
	if o.EndAnchor {
		last := im.size/blockSize - 1
		anchor(last - 256)
	}
	return im
}

func (b *builder) writeVDS(at int64) {
	im := b.im
	pvd := im.Block(at)
	put32(pvd[16:], 1)
	tagBlock(pvd, 1, uint32(at), 496)

	iuvd := im.Block(at + 1)
	put32(iuvd[16:], 2)
	tagBlock(iuvd, 4, uint32(at+1), 496)

	pd := im.Block(at + 2)
	put32(pd[16:], 3)
	put16(pd[20:], 1)
	put16(pd[22:], 0) // partition number
	copy(pd[24:], Regid("+NSR03", 0))
	put32(pd[184:], 1) // read only
	put32(pd[188:], uint32(b.partStart))
	put32(pd[192:], b.partLen)
	b.mut("pd", pd)
	tagBlock(pd, 5, uint32(at+2), 496)

	lvd := im.Block(at + 3)
	put32(lvd[16:], 4)
	copy(lvd[84:], "\x08UDF volume")
	lvd[84+127] = 11
	put32(lvd[212:], blockSize)
	copy(lvd[216:], Regid("*OSTA UDF Compliant", b.o.Revision))
	put32(lvd[248:], blockSize) // File Set Descriptor extent: long_ad, block 0
	put32(lvd[252:], 0)
	put32(lvd[264:], 6) // map table length
	put32(lvd[268:], 1)
	lvd[440], lvd[441] = 1, 6
	put16(lvd[442:], 1)
	put16(lvd[444:], 0)
	b.mut("lvd", lvd)
	tagBlock(lvd, 6, uint32(at+3), 440-16+int(le32(lvd[264:])))

	usd := im.Block(at + 4)
	put32(usd[16:], 5)
	tagBlock(usd, 7, uint32(at+4), 496)

	td := im.Block(at + 5)
	tagBlock(td, 8, uint32(at+5), 496)
}

func (b *builder) partBlock(lbn uint32) []byte { return b.im.Block(b.partStart + int64(lbn)) }

func (b *builder) writeFileSet(root *Node) {
	blk := b.partBlock(0)
	put32(blk[40:], 0)
	copy(blk[304:], "\x08fileset")
	put32(blk[400:], blockSize) // root directory ICB
	put32(blk[404:], root.LBN)
	b.mut("fsd", blk)
	tagBlock(blk, 256, 0, 496)
}

func encodeName(n string, wide bool) []byte {
	if n == "" {
		return nil
	}
	narrow := !wide
	for _, r := range n {
		if r > 0xff {
			narrow = false
		}
	}
	if narrow {
		out := []byte{8}
		for _, r := range n {
			out = append(out, byte(r))
		}
		return out
	}
	out := []byte{16}
	for _, u := range utf16.Encode([]rune(n)) {
		out = append(out, byte(u>>8), byte(u))
	}
	return out
}

// fid makes a file identifier descriptor, 4/14.4.
func fid(name []byte, chars uint8, lbn uint32) []byte {
	total := (38 + len(name) + 3) &^ 3
	f := make([]byte, total)
	put16(f[16:], 1)
	f[18] = chars
	f[19] = byte(len(name))
	put32(f[20:], blockSize)
	put32(f[24:], lbn)
	copy(f[38:], name)
	tagBlock(f, 257, 0, total-16)
	return f
}

// writeData stores the recorded parts of a file and returns its allocation
// descriptors, as (length with type, block) pairs.
func (b *builder) writeData(n *Node) [][2]uint32 {
	parts := n.Parts
	if parts == nil && n.Size > 0 {
		for left := n.Size; left > 0; {
			p := min(left, b.o.MaxPiece)
			parts = append(parts, Part{N: p})
			left -= p
		}
	}
	var ads [][2]uint32
	var pos int64
	for _, p := range parts {
		blocks := (p.N + blockSize - 1) / blockSize
		var lbn uint32
		if p.Kind == 0 {
			lbn = b.alloc(blocks)
			from := pos
			base := (b.partStart + int64(lbn)) * blockSize
			if n.Gen != nil {
				b.im.pats = append(b.im.pats, pattern{off: base, n: p.N, gen: func(o int64) byte { return n.Gen(from + o) }})
				b.im.size = max(b.im.size, base+blocks*blockSize)
			} else {
				b.im.Patch(base, n.Data[from:from+p.N])
			}
		}
		ads = append(ads, [2]uint32{uint32(p.N) | p.Kind<<30, lbn})
		pos += p.N
	}
	return ads
}

func (b *builder) writeNode(n, parent *Node) {
	ftype := n.Typ
	if ftype == 0 {
		ftype = 5
		if n.Dir {
			ftype = 4
		}
	}
	var content []byte
	if n.Dir {
		// The parent comes first, UDF 2.3.4.
		content = fid(nil, 0x0a, parent.LBN)
		for _, k := range n.Kids {
			chars := uint8(0)
			if k.Dir {
				chars = 2
			}
			if k.Deleted {
				chars |= 4
			}
			name := encodeName(k.Name, b.o.Wide)
			if k.Deleted && len(name) > 0 {
				name[0] = 254 + name[0]/16 // 8 to 254, 16 to 255, UDF 2.3.4.2.1
			}
			content = append(content, fid(name, chars, k.LBN)...)
		}
		n.Data, n.Size, n.Parts = content, int64(len(content)), nil
	}
	embed := (b.o.AD == "embed" && !n.Dir || n.Dir && b.o.EmbedDirs) && n.Size <= 1600
	hdr := 176
	if b.o.EFE {
		hdr = 216
	}
	var adType uint16
	var adBytes []byte
	switch {
	case embed:
		adType, adBytes = 3, n.Data
	default:
		ads := b.writeData(n)
		long := b.o.AD == "long"
		sz := 8
		if long {
			adType, sz = 1, 16
		}
		enc := func(a [2]uint32) []byte {
			e := make([]byte, sz)
			put32(e, a[0])
			put32(e[4:], a[1])
			return e
		}
		limit := b.o.ADsInEntry
		if limit == 0 {
			limit = 1 << 30
		}
		// Continuation extents: the entry holds limit-1 descriptors and one that
		// points to an extent holding the rest (which may point on).
		var emit func(ads [][2]uint32, room int) []byte
		emit = func(ads [][2]uint32, room int) []byte {
			var out []byte
			if len(ads) <= room {
				for _, a := range ads {
					out = append(out, enc(a)...)
				}
				return out
			}
			for _, a := range ads[:room-1] {
				out = append(out, enc(a)...)
			}
			lbn := b.alloc(1)
			rest := emit(ads[room-1:], max(limit, 2))
			blk := b.partBlock(lbn)
			put32(blk[20:], uint32(len(rest)))
			copy(blk[24:], rest)
			tagBlock(blk, 258, lbn, 8+len(rest))
			out = append(out, enc([2]uint32{uint32(24+len(rest)) | 3<<30, lbn})...)
			return out
		}
		adBytes = emit(ads, limit)
	}

	blk := b.partBlock(n.LBN)
	put16(blk[20:], 4) // strategy type
	put16(blk[24:], 1) // maximum number of entries
	blk[27] = ftype
	put16(blk[34:], adType|n.Flags)
	put64(blk[56:], uint64(n.Size))
	var lad int
	if b.o.EFE {
		put64(blk[64:], uint64(n.Size))
		put32(blk[212:], uint32(len(adBytes)))
		lad = 212
	} else {
		put32(blk[172:], uint32(len(adBytes)))
		lad = 172
	}
	_ = lad
	copy(blk[hdr:], adBytes)
	id := uint16(261)
	if b.o.EFE {
		id = 266
	}
	b.mut("fe:"+n.Name, blk)
	tagBlock(blk, id, n.LBN, hdr+len(adBytes)-16)
}

// listNames returns the sorted names of a listing.

// Size is the length of the image in bytes.
func (im *Image) Size() int64 { return im.size }

// PartStart is the sector where the partition starts.
func (im *Image) PartStart() int64 { return im.partStart }

// crc16 is the CRC-ITU-T of ECMA-167 3/7.2.6.
func crc16(b []byte) uint16 {
	var c uint16
	for _, x := range b {
		c ^= uint16(x) << 8
		for range 8 {
			if c&0x8000 != 0 {
				c = c<<1 ^ 0x1021
			} else {
				c <<= 1
			}
		}
	}
	return c
}

func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

// Retag changes the tag identifier of the descriptor in block b and makes its
// checksum again.
func Retag(b []byte, id uint16) {
	put16(b, id)
	var sum byte
	for i, x := range b[:16] {
		if i != 4 {
			sum += x
		}
	}
	b[4] = sum
}

// TagBlock fills in the tag of a descriptor in b: id, location and the CRC over
// crcLen bytes after the tag.
func TagBlock(b []byte, id uint16, loc uint32, crcLen int) { tagBlock(b, id, loc, crcLen) }
