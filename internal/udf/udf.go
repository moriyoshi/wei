// Package udf is a small read-only reader of UDF volumes, written for the
// installation discs of Windows. It uses the standard library only.
//
// It is written from two public standards:
//
//   - ECMA-167, 3rd edition (June 1997), the volume and file structure that UDF
//     is built on: part 2 (volume recognition), part 3 (volume structure) and
//     part 4 (file structure). Section numbers below read "3/10.5" for part 3,
//     clause 10.5.
//   - the OSTA Universal Disk Format specification, revisions 1.02 and 2.60
//     (2.00 to 2.60 only add things this package refuses by name): which parts
//     of ECMA-167 are used, the OSTA CS0 file names (2.1.1) and the partition
//     maps of 2.2.8 to 2.2.10.
//
// What it reads: 2048-byte blocks, one physical partition (a type 1 partition
// map), ICB strategy type 4, File Entry and Extended File Entry, short and
// long allocation descriptors, data held inside the entry, files in several
// extents with continuation extents of allocation descriptors, unrecorded
// extents (read as zeros), and file names in OSTA compressed Unicode with 8 or
// 16 bits per character. Everything else is refused with an error that names it
// and satisfies errors.Is(err, ErrUnsupported). There is no writing and no
// following of links.
//
// The file is untrusted. Every descriptor's tag is checked as 3/7.2 and 4/7.2
// say (identifier, version, checksum, CRC, and the location where the position
// is known), every count, size, depth and loop has a limit, nothing is allocated
// from a number in the file before it has been checked, and offsets are
// computed so that they can't overflow. A disc that ends before data that its
// structures point to gives an error that wraps io.ErrUnexpectedEOF
// (ErrTruncated). No input makes the package panic.
//
// An FS and a File keep no state that changes after Open, so they are safe for
// concurrent use as long as the io.ReaderAt is (and io.ReaderAt requires that).
package udf

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"unicode/utf16"
)

const (
	blockSize = 2048

	// Limits. They are generous for a real disc and small enough that a damaged
	// one can't make us work or allocate much.
	maxDirBytes     = 8 << 20  // a directory's data
	maxDirEntries   = 1 << 16  // entries listed from one directory
	maxExtents      = 1 << 18  // extents of one file
	maxContinuation = 1 << 12  // continuation extents of one file
	maxContBytes    = 64 << 10 // one continuation extent
	maxPathDepth    = 64
	maxPathBytes    = 4096
	maxVDSSectors   = 1024 // volume descriptors read in all
	maxVDSExtents   = 16   // extents of the volume descriptor sequence
	maxFSDBlocks    = 256  // file set descriptors read in all
	maxNameBytes    = 255  // the length of a file identifier is a Uint8
	maxPartMaps     = 64
	recognitionArea = 32768 // 2/8.3: the first sector after byte 32767
	recognitionMax  = 64    // sectors looked at in the volume recognition area
	maxFileSize     = 1 << 62
)

// Errors. Test with errors.Is.
var (
	// ErrNotUDF means the volume has no UDF (NSR02 or NSR03) recognition
	// structure at all, for instance a plain ISO 9660 disc.
	ErrNotUDF = errors.New("udf: not a UDF volume")
	// ErrUnsupported is wrapped by every refusal of a valid but unsupported
	// feature. The message names it.
	ErrUnsupported = errors.New("udf: unsupported")
	// ErrCorrupt is wrapped by every error about contents that break the standard.
	ErrCorrupt = errors.New("udf: damaged volume")
	// ErrTruncated is returned when the structures point beyond the end of the
	// disc, or the reader has fewer bytes than the size given. It wraps
	// io.ErrUnexpectedEOF.
	ErrTruncated = fmt.Errorf("udf: the disc is cut short: %w", io.ErrUnexpectedEOF)
	// ErrNotDir and ErrIsDir are returned for a path of the wrong kind.
	ErrNotDir = errors.New("udf: not a directory")
	ErrIsDir  = errors.New("udf: is a directory")
)

type kindError struct {
	kind error
	msg  string
}

func (e *kindError) Error() string { return e.msg }
func (e *kindError) Unwrap() error { return e.kind }

func unsupported(format string, a ...any) error {
	return &kindError{ErrUnsupported, "udf: " + fmt.Sprintf(format, a...) + " isn't supported"}
}

func corrupt(format string, a ...any) error {
	return &kindError{ErrCorrupt, "udf: damaged volume: " + fmt.Sprintf(format, a...)}
}

// Info describes a file or a directory.
type Info struct {
	Name  string
	Size  int64
	IsDir bool
}

// FS is an opened UDF volume.
type FS struct {
	r    io.ReaderAt
	size int64

	partStart int64 // in blocks, from the start of the disc
	partLen   int64 // in blocks
	root      uint32
	revision  uint16 // UDF revision from the domain identifier, such as 0x0102
}

// Revision returns the UDF revision the volume says it follows, such as 0x0102
// for 1.02 or 0x0260 for 2.60.
func (v *FS) Revision() uint16 { return v.revision }

// readAt reads exactly len(p) bytes at off. It never reads past size, so a disc
// that is cut short is told apart from a failing reader.
func (v *FS) readAt(p []byte, off int64) (int, error) {
	if off < 0 || off > v.size || int64(len(p)) > v.size-off {
		return 0, ErrTruncated
	}
	n, err := v.r.ReadAt(p, off)
	if n == len(p) {
		return n, nil
	}
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		// The reader is shorter than the size we were told.
		err = ErrTruncated
	}
	return n, err
}

func (v *FS) readBlock(abs int64) ([]byte, error) {
	b := make([]byte, blockSize)
	if _, err := v.readAt(b, abs*blockSize); err != nil {
		return nil, err
	}
	return b, nil
}

// Open reads the volume structures of the UDF volume in r, which is size bytes
// long. It reads a few kilobytes.
func Open(r io.ReaderAt, size int64) (*FS, error) {
	if r == nil || size <= 0 {
		return nil, fmt.Errorf("udf: no data (size %d)", size)
	}
	v := &FS{r: r, size: size}
	if err := v.recognise(); err != nil {
		return nil, err
	}
	main, reserve, err := v.findAnchor()
	if err != nil {
		return nil, err
	}
	vol, err := v.readVDS(main)
	if err != nil && reserve.length != 0 {
		// 3/8.4.2.2: the reserve sequence says the same as the main one.
		var err2 error
		if vol, err2 = v.readVDS(reserve); err2 != nil {
			return nil, err
		}
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if err := v.setup(vol); err != nil {
		return nil, err
	}
	return v, nil
}

// recognise looks for NSR02 or NSR03 in the volume recognition area, 2/8.3 and
// 3/9.1. A Windows disc has an ISO 9660 bridge in front of it ("CD001").
func (v *FS) recognise() error {
	sawBEA, sawNSR := false, false
	for i := int64(0); i < recognitionMax; i++ {
		off := recognitionArea + i*blockSize
		if off+blockSize > v.size {
			break
		}
		var b [8]byte
		if _, err := v.readAt(b[:], off); err != nil {
			return err
		}
		id := string(b[1:6])
		if id == "CD001" {
			continue
		}
		if b[0] != 0 && id != "BOOT2" {
			break
		}
		switch id {
		case "BEA01":
			sawBEA = true
		case "NSR02", "NSR03":
			if sawBEA {
				sawNSR = true
			}
		case "BOOT2":
		case "TEA01":
			i = recognitionMax
		default:
			i = recognitionMax
		}
	}
	if !sawNSR {
		return ErrNotUDF
	}
	return nil
}

type extentAD struct{ length, loc uint32 } // 3/7.1

func le16(b []byte) uint16 { return uint16(b[0]) | uint16(b[1])<<8 }
func le32(b []byte) uint32 { return uint32(le16(b)) | uint32(le16(b[2:]))<<16 }
func le64(b []byte) uint64 { return uint64(le32(b)) | uint64(le32(b[4:]))<<32 }

// crcTable is for CRC-ITU-T, x^16+x^12+x^5+1, started at 0, as 3/7.2.6 says.
var crcTable = func() (t [256]uint16) {
	for i := range t {
		c := uint16(i) << 8
		for range 8 {
			if c&0x8000 != 0 {
				c = c<<1 ^ 0x1021
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return
}()

func crc16(b []byte) uint16 {
	var c uint16
	for _, x := range b {
		c = c<<8 ^ crcTable[byte(c>>8)^x]
	}
	return c
}

type tag struct {
	id  uint16
	loc uint32
}

// checkTag verifies the descriptor tag at the start of b, 3/7.2 and 4/7.2: the
// version, the checksum over bytes 0-3 and 5-15, the CRC over the bytes that
// follow the tag, and (when checkLoc is set) the location. b is the space the
// descriptor may use; the CRC length must fit in it.
func checkTag(b []byte, loc uint32, checkLoc bool) (tag, error) {
	if len(b) < 16 {
		return tag{}, corrupt("descriptor shorter than its tag")
	}
	t := tag{id: le16(b), loc: le32(b[12:])}
	if v := le16(b[2:]); v != 2 && v != 3 {
		return t, corrupt("descriptor %d has version %d", t.id, v)
	}
	var sum byte
	for i, x := range b[:16] {
		if i != 4 {
			sum += x
		}
	}
	if sum != b[4] {
		return t, corrupt("descriptor %d has a wrong tag checksum", t.id)
	}
	n := int(le16(b[10:]))
	if n > len(b)-16 {
		return t, corrupt("descriptor %d: CRC length %d is longer than the descriptor", t.id, n)
	}
	if crc16(b[16:16+n]) != le16(b[8:]) {
		return t, corrupt("descriptor %d has a wrong CRC", t.id)
	}
	if checkLoc && t.loc != loc {
		return t, corrupt("descriptor %d says it is at %d, but it is at %d", t.id, t.loc, loc)
	}
	return t, nil
}

func allZero(b []byte) bool {
	for _, x := range b {
		if x != 0 {
			return false
		}
	}
	return true
}

// findAnchor reads the Anchor Volume Descriptor Pointer, 3/10.2, at one of the
// places 3/8.4.2.1 allows: sector 256, the last sector minus 256, the last sector.
func (v *FS) findAnchor() (main, reserve extentAD, err error) {
	last := v.size/blockSize - 1
	var first error
	for _, s := range []int64{256, last - 256, last} {
		if s < 256 || s > last {
			continue
		}
		b, e := v.readBlock(s)
		if e == nil {
			var t tag
			if t, e = checkTag(b, uint32(s), true); e == nil && t.id != 2 {
				e = corrupt("sector %d is not an anchor volume descriptor pointer", s)
			}
		}
		if e != nil {
			if first == nil {
				first = e
			}
			continue
		}
		main = extentAD{le32(b[16:]), le32(b[20:])}
		reserve = extentAD{le32(b[24:]), le32(b[28:])}
		return main, reserve, nil
	}
	if first == nil {
		first = ErrTruncated // the disc ends before sector 256
	}
	return main, reserve, first
}

type partDesc struct {
	seq           uint32
	start, length uint32
	contents      string
}

type volume struct {
	lvd      []byte
	lvdSeq   uint32
	partDesc map[uint16]partDesc
}

// readVDS reads a Volume Descriptor Sequence, 3/8.4: extents of descriptors
// that end at a terminating descriptor, an unrecorded sector or the end of the
// extent, and that can be chained by a Volume Descriptor Pointer. The prevailing
// descriptors are the ones with the highest sequence number, 3/8.4.3.
func (v *FS) readVDS(ext extentAD) (*volume, error) {
	vol := &volume{partDesc: map[uint16]partDesc{}}
	sectors := 0
	for hop := 0; ; hop++ {
		if hop >= maxVDSExtents {
			return nil, corrupt("the volume descriptor sequence has more than %d extents", maxVDSExtents)
		}
		if ext.length == 0 || ext.length >= 1<<30 || ext.length%blockSize != 0 {
			return nil, corrupt("the volume descriptor sequence has an extent of %d bytes", ext.length)
		}
		n := int64(ext.length / blockSize)
		next := extentAD{}
		ended := false
	scan:
		for i := range n {
			if sectors++; sectors > maxVDSSectors {
				return nil, corrupt("more than %d volume descriptors", maxVDSSectors)
			}
			sec := int64(ext.loc) + i
			b, err := v.readBlock(sec)
			if err != nil {
				return nil, err
			}
			if allZero(b) {
				ended = true
				break
			}
			if sec > 0xffffffff {
				return nil, corrupt("volume descriptor beyond sector 2^32")
			}
			t, err := checkTag(b, uint32(sec), true)
			if err != nil {
				return nil, err
			}
			switch t.id {
			case 3: // 3/10.3 Volume Descriptor Pointer
				next = extentAD{le32(b[20:]), le32(b[24:])}
				break scan
			case 5: // 3/10.5 Partition Descriptor
				seq := le32(b[16:])
				num := le16(b[22:])
				if old, ok := vol.partDesc[num]; !ok || seq > old.seq {
					vol.partDesc[num] = partDesc{
						seq: seq, start: le32(b[188:]), length: le32(b[192:]),
						contents: regidName(b[24:56]),
					}
				}
			case 6: // 3/10.6 Logical Volume Descriptor
				if seq := le32(b[16:]); vol.lvd == nil || seq > vol.lvdSeq {
					vol.lvd, vol.lvdSeq = b, seq
				}
			case 8: // 3/10.9 Terminating Descriptor
				ended = true
				break scan
			}
		}
		if ended || next.length == 0 {
			break
		}
		ext = next
	}
	if vol.lvd == nil {
		return nil, corrupt("no logical volume descriptor")
	}
	return vol, nil
}

// regidName returns the identifier of an entity identifier (1/7.4, UDF 2.1.5),
// which is 23 bytes after a flags byte.
func regidName(b []byte) string {
	id := b[1:24]
	if i := strings.IndexByte(string(id), 0); i >= 0 {
		id = id[:i]
	}
	return string(id)
}

// setup takes what a Windows disc needs from the Logical Volume Descriptor
// (3/10.6, UDF 2.2.4): the block size, one type 1 partition map, and where the
// File Set Descriptor is. It refuses the rest by name.
func (v *FS) setup(vol *volume) error {
	b := vol.lvd
	if bs := le32(b[212:]); bs != blockSize {
		return unsupported("logical block size %d (only %d)", bs, blockSize)
	}
	domain := regidName(b[216:248])
	if domain != "*OSTA UDF Compliant" {
		return unsupported("a volume without the domain *OSTA UDF Compliant (found %q)", domain)
	}
	v.revision = le16(b[240:]) // the domain suffix starts with the UDF revision, little endian
	if v.revision > 0x0260 {
		return unsupported("UDF revision %x.%02x (up to 2.60)", v.revision>>8, v.revision&0xff)
	}
	mapLen, nMaps := uint64(le32(b[264:])), uint64(le32(b[268:]))
	if 440+mapLen > uint64(len(b)) {
		return unsupported("partition maps longer than the descriptor (%d bytes)", mapLen)
	}
	if nMaps == 0 {
		return corrupt("the logical volume has no partition")
	}
	if nMaps > maxPartMaps || nMaps*2 > mapLen {
		return corrupt("%d partition maps in %d bytes", nMaps, mapLen)
	}
	maps := b[440 : 440+mapLen]
	var partNum uint16
	for i := uint64(0); i < nMaps; i++ {
		if len(maps) < 2 || int(maps[1]) < 2 || int(maps[1]) > len(maps) {
			return corrupt("partition map %d has a wrong length", i)
		}
		pm := maps[:maps[1]]
		maps = maps[maps[1]:]
		switch pm[0] {
		case 1: // 3/10.7.2 Type 1 Partition Map
			if len(pm) != 6 {
				return corrupt("type 1 partition map of %d bytes", len(pm))
			}
			partNum = le16(pm[4:])
		case 2: // 3/10.7.3 Type 2, named by UDF 2.2.8 to 2.2.10
			if len(pm) != 64 {
				return corrupt("type 2 partition map of %d bytes", len(pm))
			}
			switch id := regidName(pm[4:36]); id {
			case "*UDF Virtual Partition":
				return unsupported("a virtual partition (%s, a disc written in packets)", id)
			case "*UDF Sparable Partition":
				return unsupported("a sparable partition (%s)", id)
			case "*UDF Metadata Partition":
				return unsupported("a metadata partition (%s, UDF 2.50 and later)", id)
			default:
				return unsupported("a type 2 partition map %q", id)
			}
		default:
			return unsupported("partition map type %d", pm[0])
		}
	}
	if nMaps != 1 {
		return unsupported("%d partitions (only one physical partition)", nMaps)
	}
	pd, ok := vol.partDesc[partNum]
	if !ok {
		return corrupt("the logical volume uses partition %d, which has no descriptor", partNum)
	}
	if pd.contents != "+NSR02" && pd.contents != "+NSR03" {
		return unsupported("a partition with contents %q", pd.contents)
	}
	v.partStart, v.partLen = int64(pd.start), int64(pd.length)

	// UDF 2.2.4.4: the first File Set Descriptor extent is a long_ad here.
	fsd := parseLongAD(b[248:264])
	if fsd.part != 0 {
		return unsupported("a file set in partition reference %d", fsd.part)
	}
	return v.readFileSet(fsd)
}

type longAD struct {
	length uint32 // with the type in the top two bits
	lbn    uint32
	part   uint16
}

func parseLongAD(b []byte) longAD {
	return longAD{le32(b), le32(b[4:]), le16(b[8:])}
}

// readFileSet finds the prevailing File Set Descriptor, 4/8.3.1 and 4/14.1: the
// highest file set number, and among those the highest descriptor number.
func (v *FS) readFileSet(ext longAD) error {
	var bestSet, bestDesc uint32
	var root longAD
	found := false
	blocks := 0
	for hop := 0; ext.length&0x3fffffff != 0; hop++ {
		if hop >= maxVDSExtents {
			return corrupt("the file set descriptors have more than %d extents", maxVDSExtents)
		}
		if ext.part != 0 {
			return unsupported("a file set in partition reference %d", ext.part)
		}
		n := int64(ext.length&0x3fffffff+blockSize-1) / blockSize
		next := longAD{}
	scan:
		for i := range n {
			if blocks++; blocks > maxFSDBlocks {
				return corrupt("more than %d file set descriptor blocks", maxFSDBlocks)
			}
			lbn := int64(ext.lbn) + i
			b, err := v.readPartBlock(lbn)
			if err != nil {
				return err
			}
			if allZero(b) {
				break
			}
			t, err := checkTag(b, uint32(lbn), true)
			if err != nil {
				return err
			}
			switch t.id {
			case 256: // 4/14.1
				set, desc := le32(b[40:]), le32(b[44:])
				if !found || set > bestSet || set == bestSet && desc > bestDesc {
					bestSet, bestDesc, found = set, desc, true
					root = parseLongAD(b[400:416])
				}
				if nx := parseLongAD(b[448:464]); nx.length&0x3fffffff != 0 {
					next = nx
					break scan
				}
			case 8:
				break scan
			default:
				return corrupt("descriptor %d in the file set descriptor sequence", t.id)
			}
		}
		ext = next
	}
	if !found {
		return corrupt("no file set descriptor")
	}
	if root.length&0x3fffffff == 0 {
		return corrupt("the file set has no root directory")
	}
	if root.part != 0 {
		return unsupported("a root directory in partition reference %d", root.part)
	}
	v.root = root.lbn
	return nil
}

// readPartBlock reads logical block lbn of the partition.
func (v *FS) readPartBlock(lbn int64) ([]byte, error) {
	if lbn < 0 || lbn >= v.partLen {
		return nil, corrupt("block %d is outside the partition (%d blocks)", lbn, v.partLen)
	}
	return v.readBlock(v.partStart + lbn)
}

// extent is a run of a file's data.
type extent struct {
	off    int64 // in the file
	length int64
	phys   int64 // byte position on the disc; -1 for zeros (not recorded)
}

type entry struct {
	isDir    bool
	size     int64
	embedded []byte // the data, when it is kept in the entry
	hasEmbed bool
	ext      []extent
}

// readEntry reads the File Entry (4/14.9) or Extended File Entry (4/14.17) at
// block lbn, and the allocation descriptors of the file (4/12, 4/14.14),
// including the continuation extents.
func (v *FS) readEntry(lbn uint32) (*entry, error) {
	b, err := v.readPartBlock(int64(lbn))
	if err != nil {
		return nil, err
	}
	t, err := checkTag(b, lbn, true)
	if err != nil {
		return nil, err
	}
	var hdr int
	switch t.id {
	case 261:
		hdr = 176
	case 266:
		hdr = 216
	case 259:
		return nil, unsupported("an indirect entry (ICB strategy type 4096)")
	default:
		return nil, corrupt("the entry at block %d is a descriptor of type %d, not a file entry", lbn, t.id)
	}
	// 4/14.6: strategy type, file type and flags of the ICB tag.
	if s := le16(b[20:]); s != 4 {
		return nil, unsupported("ICB strategy type %d (only 4)", s)
	}
	ftype, flags := b[27], le16(b[34:])
	e := &entry{}
	switch ftype {
	case 4:
		e.isDir = true
	case 5, 0:
	case 12:
		return nil, unsupported("a symbolic link")
	case 249:
		return nil, unsupported("a real-time file (type 249)")
	default:
		return nil, unsupported("file type %d", ftype)
	}
	if flags&(1<<11) != 0 {
		return nil, unsupported("a transformed file (ICB flag 11)")
	}
	info := le64(b[56:])
	if info >= maxFileSize {
		return nil, corrupt("a file of %d bytes", info)
	}
	e.size = int64(info)
	lea, lad := uint64(le32(b[hdr-8:])), uint64(le32(b[hdr-4:]))
	if uint64(hdr)+lea+lad > uint64(len(b)) {
		return nil, corrupt("the entry at block %d has extended attributes and allocation descriptors beyond its block", lbn)
	}
	ads := b[uint64(hdr)+lea : uint64(hdr)+lea+lad]

	adType := flags & 7
	switch adType {
	case 0, 1:
		if err := v.collect(e, ads, adType); err != nil {
			return nil, err
		}
	case 3: // 4/14.6.8: the data is the allocation descriptors field itself
		if e.size > int64(len(ads)) {
			return nil, corrupt("a file of %d bytes held in %d bytes of its entry", e.size, len(ads))
		}
		e.embedded, e.hasEmbed = append([]byte(nil), ads[:e.size]...), true
	case 2:
		return nil, unsupported("extended allocation descriptors")
	default:
		return nil, unsupported("allocation descriptor type %d", adType)
	}
	return e, nil
}

// collect turns allocation descriptors into extents. A descriptor of type 3
// continues the list in another extent that starts with an Allocation Extent
// Descriptor (4/14.5).
func (v *FS) collect(e *entry, ads []byte, adType uint16) error {
	size := 8
	if adType == 1 {
		size = 16
	}
	var pos int64 // file offset of the next extent
	conts := 0
	seen := map[uint32]bool{}
	for len(ads) >= size {
		n := int64(le32(ads) & 0x3fffffff)
		kind := le32(ads) >> 30
		lbn := le32(ads[4:])
		part := uint16(0)
		if adType == 1 {
			part = le16(ads[8:])
		}
		ads = ads[size:]
		if n == 0 { // 4/12: a length of 0 ends the list
			ads = nil
			break
		}
		if part != 0 {
			return unsupported("an extent in partition reference %d", part)
		}
		if kind == 3 { // the next extent of allocation descriptors
			if conts++; conts > maxContinuation {
				return corrupt("more than %d continuation extents", maxContinuation)
			}
			if seen[lbn] {
				return corrupt("the allocation descriptors of a file loop at block %d", lbn)
			}
			seen[lbn] = true
			more, err := v.readContinuation(lbn, n)
			if err != nil {
				return err
			}
			ads = more
			continue
		}
		if len(e.ext) >= maxExtents {
			return corrupt("a file with more than %d extents", maxExtents)
		}
		if k := len(e.ext); k > 0 && e.ext[k-1].length%blockSize != 0 {
			return corrupt("an extent that is not the last has %d bytes, not a whole number of blocks", e.ext[k-1].length)
		}
		x := extent{off: pos, length: n, phys: -1}
		if kind == 0 { // recorded; 1 and 2 read as zeros, 4/12
			blocks := (n + blockSize - 1) / blockSize
			if int64(lbn)+blocks > v.partLen {
				return corrupt("an extent of %d bytes at block %d is outside the partition (%d blocks)", n, lbn, v.partLen)
			}
			x.phys = (v.partStart + int64(lbn)) * blockSize
		}
		if pos += n; pos > maxFileSize {
			return corrupt("a file of more than 2^62 bytes")
		}
		e.ext = append(e.ext, x)
	}
	if len(ads) != 0 {
		return corrupt("allocation descriptors with %d bytes left over", len(ads))
	}
	if e.size > pos {
		return corrupt("a file of %d bytes with extents for %d", e.size, pos)
	}
	return nil
}

// readContinuation reads the Allocation Extent Descriptor at lbn and returns the
// allocation descriptors that follow it. n is the length of the extent.
func (v *FS) readContinuation(lbn uint32, n int64) ([]byte, error) {
	if n > maxContBytes || n < 24 {
		return nil, corrupt("a continuation extent of %d bytes", n)
	}
	if int64(lbn)+(n+blockSize-1)/blockSize > v.partLen {
		return nil, corrupt("a continuation extent outside the partition")
	}
	base := (v.partStart + int64(lbn)) * blockSize
	buf := make([]byte, 24)
	if _, err := v.readAt(buf, base); err != nil {
		return nil, err
	}
	l := int64(le32(buf[20:]))
	if 24+l > n {
		return nil, corrupt("a continuation extent of %d bytes with %d bytes of descriptors", n, l)
	}
	buf = append(buf, make([]byte, l)...)
	if _, err := v.readAt(buf[24:], base+24); err != nil {
		return nil, err
	}
	// The CRC of the descriptor covers the allocation descriptors that follow it.
	t, err := checkTag(buf, lbn, true)
	if err != nil {
		return nil, err
	}
	if t.id != 258 {
		return nil, corrupt("the continuation extent at block %d starts with descriptor %d", lbn, t.id)
	}
	return buf[24:], nil
}

// File is a regular file. It is an io.ReaderAt.
type File struct {
	v    *FS
	size int64
	data []byte
	ext  []extent
}

// Size returns the length of the file in bytes.
func (f *File) Size() int64 { return f.size }

// ReadAt implements io.ReaderAt. It returns fewer bytes than asked for only
// with an error: io.EOF at the end of the file, ErrTruncated (wrapping
// io.ErrUnexpectedEOF) where the disc is cut short.
func (f *File) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("udf: negative offset")
	}
	if off >= f.size {
		if len(p) == 0 {
			return 0, nil
		}
		return 0, io.EOF
	}
	want := int64(len(p))
	atEnd := false
	if rest := f.size - off; want > rest {
		want, atEnd = rest, true
	}
	p = p[:want]
	n := 0
	if f.data != nil || len(f.ext) == 0 {
		n = copy(p, f.data[off:])
	} else {
		// The first extent that ends after off.
		lo, hi := 0, len(f.ext)
		for lo < hi {
			m := int(uint(lo+hi) >> 1)
			if f.ext[m].off+f.ext[m].length > off {
				hi = m
			} else {
				lo = m + 1
			}
		}
		for i := lo; n < len(p) && i < len(f.ext); i++ {
			x := f.ext[i]
			from := off + int64(n) - x.off
			c := min(int64(len(p)-n), x.length-from)
			if x.phys < 0 {
				clear(p[n : n+int(c)])
				n += int(c)
				continue
			}
			k, err := f.v.readAt(p[n:n+int(c)], x.phys+from)
			n += k
			if err != nil {
				return n, err
			}
		}
	}
	if n < len(p) {
		return n, ErrTruncated
	}
	if atEnd {
		return n, io.EOF
	}
	return n, nil
}

// Extent is one piece of a file, as the allocation descriptors give it.
type Extent struct {
	Offset, Length int64 // in the file
	Recorded       bool  // false for data that reads as zeros
}

// Extents lists the pieces of the file in order. A file held in its entry has
// none. It is for tests and diagnostics.
func (f *File) Extents() []Extent {
	out := make([]Extent, len(f.ext))
	for i, x := range f.ext {
		out[i] = Extent{x.off, x.length, x.phys >= 0}
	}
	return out
}

// verify checks that every recorded extent of the file is on the disc.
func (f *File) verify() error {
	for _, x := range f.ext {
		if x.phys >= 0 && (x.phys > f.v.size || x.length > f.v.size-x.phys) {
			return ErrTruncated
		}
	}
	return nil
}

func (v *FS) newFile(e *entry) *File {
	f := &File{v: v, size: e.size, ext: e.ext}
	if e.hasEmbed {
		f.data = e.embedded
		if f.data == nil {
			f.data = []byte{}
		}
	}
	return f
}

// decodeName reads a file identifier in OSTA compressed Unicode, UDF 2.1.1.
func decodeName(b []byte) (string, error) {
	if len(b) == 0 {
		return "", nil
	}
	switch b[0] {
	case 8:
		r := make([]rune, len(b)-1)
		for i, c := range b[1:] {
			r[i] = rune(c)
		}
		return string(r), nil
	case 16:
		if len(b)%2 != 1 {
			return "", corrupt("a 16-bit file name of %d bytes", len(b)-1)
		}
		u := make([]uint16, (len(b)-1)/2)
		for i := range u {
			u[i] = uint16(b[1+2*i])<<8 | uint16(b[2+2*i])
		}
		return string(utf16.Decode(u)), nil
	}
	return "", unsupported("a file name with compression ID %d", b[0])
}

// dirEntry is a file identifier descriptor, 4/14.4, that is neither deleted
// nor the parent.
type dirEntry struct {
	name  string
	isDir bool
	lbn   uint32
}

// readDir calls fn for each entry of directory e until it returns false.
func (v *FS) readDir(e *entry, fn func(dirEntry) bool) error {
	if e.size > maxDirBytes {
		return unsupported("a directory of %d bytes (up to %d)", e.size, maxDirBytes)
	}
	f := v.newFile(e)
	if err := f.verify(); err != nil {
		return err
	}
	buf := make([]byte, 0, min(e.size, 64<<10))
	for int64(len(buf)) < e.size {
		chunk := min(e.size-int64(len(buf)), 1<<20)
		old := len(buf)
		buf = append(buf, make([]byte, chunk)...)
		if _, err := f.ReadAt(buf[old:], int64(old)); err != nil {
			return err
		}
	}
	for off := 0; off < len(buf); {
		rest := buf[off:]
		if allZero(rest) {
			break
		}
		if len(rest) < 38 {
			return corrupt("a directory ends in the middle of an entry")
		}
		lfi, liu := int(rest[19]), int(le16(rest[36:]))
		total := (38 + liu + lfi + 3) &^ 3
		if total > len(rest) {
			return corrupt("a directory entry of %d bytes is cut off", total)
		}
		// The tag location of a directory entry isn't checked: the position is
		// in the directory's data, which may be inside the file entry.
		t, err := checkTag(rest[:total], 0, false)
		if err != nil {
			return err
		}
		if t.id != 257 {
			return corrupt("descriptor %d in a directory", t.id)
		}
		chars := rest[18]
		if chars&0x0c == 0 { // not deleted, not the parent
			if part := le16(rest[28:]); part != 0 {
				return unsupported("a directory entry in partition reference %d", part)
			}
			name, err := decodeName(rest[38+liu : 38+liu+lfi])
			if err != nil {
				return err
			}
			if !fn(dirEntry{name: name, isDir: chars&2 != 0, lbn: le32(rest[24:])}) {
				return nil
			}
		}
		off += total
	}
	return nil
}

func (v *FS) rootEntry() (*entry, error) {
	e, err := v.readEntry(v.root)
	if err != nil {
		return nil, err
	}
	if !e.isDir {
		return nil, corrupt("the root is not a directory")
	}
	return e, nil
}

// splitPath cuts a "/"-separated path into its names. "." and empty names are
// dropped; ".." is refused, since there are no links and nothing may leave the
// volume.
func splitPath(p string) ([]string, error) {
	if len(p) > maxPathBytes {
		return nil, fmt.Errorf("udf: path of %d bytes: %w", len(p), fs.ErrInvalid)
	}
	var out []string
	for _, c := range strings.Split(p, "/") {
		switch c {
		case "", ".":
		case "..":
			return nil, fmt.Errorf("udf: %q: %w", p, fs.ErrInvalid)
		default:
			out = append(out, c)
		}
	}
	if len(out) > maxPathDepth {
		return nil, fmt.Errorf("udf: path of %d names: %w", len(out), fs.ErrInvalid)
	}
	return out, nil
}

// find walks the path. Names match without regard to case (an exact match
// wins over a folded one, since a UDF volume may hold both).
func (v *FS) find(path string) (*entry, string, error) {
	names, err := splitPath(path)
	if err != nil {
		return nil, "", err
	}
	cur, err := v.rootEntry()
	if err != nil {
		return nil, "", err
	}
	name := ""
	for _, want := range names {
		if !cur.isDir {
			return nil, "", fmt.Errorf("udf: %q: %w", path, ErrNotDir)
		}
		var hit, fold *dirEntry
		err := v.readDir(cur, func(d dirEntry) bool {
			if d.name == want {
				hit = &d
				return false
			}
			if fold == nil && strings.EqualFold(d.name, want) {
				fold = &d
			}
			return true
		})
		if err != nil {
			return nil, "", err
		}
		if hit == nil {
			hit = fold
		}
		if hit == nil {
			return nil, "", fmt.Errorf("udf: %q: %w", path, fs.ErrNotExist)
		}
		if cur, err = v.readEntry(hit.lbn); err != nil {
			return nil, "", err
		}
		name = hit.name
	}
	return cur, name, nil
}

// Stat describes the file or directory at path. The path is "/"-separated and
// case does not matter; "" and "/" are the root.
func (v *FS) Stat(path string) (Info, error) {
	e, name, err := v.find(path)
	if err != nil {
		return Info{}, err
	}
	return Info{Name: name, Size: e.size, IsDir: e.isDir}, nil
}

// ReadDir lists a directory in the order it is recorded. At most about a
// million entries are returned.
func (v *FS) ReadDir(path string) ([]Info, error) {
	e, _, err := v.find(path)
	if err != nil {
		return nil, err
	}
	if !e.isDir {
		return nil, fmt.Errorf("udf: %q: %w", path, ErrNotDir)
	}
	var out []Info
	var inner error
	err = v.readDir(e, func(d dirEntry) bool {
		if len(out) >= maxDirEntries {
			inner = unsupported("a directory of more than %d entries", maxDirEntries)
			return false
		}
		c, err := v.readEntry(d.lbn)
		if err != nil {
			inner = fmt.Errorf("%q: %w", d.name, err)
			return false
		}
		out = append(out, Info{Name: d.name, Size: c.size, IsDir: c.isDir})
		return true
	})
	if err == nil {
		err = inner
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Open opens the file at path for reading. It fails with ErrTruncated if any
// part of the file is beyond the end of the disc.
func (v *FS) Open(path string) (*File, error) {
	e, _, err := v.find(path)
	if err != nil {
		return nil, err
	}
	if e.isDir {
		return nil, fmt.Errorf("udf: %q: %w", path, ErrIsDir)
	}
	f := v.newFile(e)
	if err := f.verify(); err != nil {
		return nil, err
	}
	return f, nil
}
