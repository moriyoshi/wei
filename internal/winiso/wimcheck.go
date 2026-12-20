package winiso

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/Microsoft/go-winio/wim/lzx"

	"github.com/moriyoshi/wei/internal/udf"
)

// checkWIM reads the 208-byte header of a WIM file and its table of resources
// before go-winio does, and refuses what would make go-winio allocate from a
// number it hasn't checked. The format is the one Microsoft documents in
// "Windows Imaging File Format (WIM)" (version 1.13): the header, the resource
// descriptors of 24 bytes, and the table of 50-byte stream entries.
//
// What is bounded here: the XML (read whole into memory by go-winio), the
// table of resources (a map entry per stream), the number of images, and for
// every resource its position in the file and its original size, from which
// go-winio makes the table of chunk offsets (8 bytes per 32 KiB).
func checkWIM(r io.ReaderAt, size int64) error {
	const (
		headerSize   = 208
		entrySize    = 50
		maxImages    = 64
		maxXML       = 16 << 20
		maxTable     = 32 << 20
		maxMetadata  = 256 << 20
		maxResource  = 1 << 36
		flagCompress = 0x2
		flagXpress   = 0x20000
		flagLZX      = 0x40000
		flagLZMS     = 0x80000
		resFree      = 1
		resSpanned   = 8
	)
	if size < headerSize {
		return fmt.Errorf("%w: install.wim is %d bytes", ErrDamaged, size)
	}
	var h [headerSize]byte
	if err := readFull(r, h[:], 0); err != nil {
		return err
	}
	if string(h[:8]) != "MSWIM\x00\x00\x00" {
		return fmt.Errorf("%w: install.wim is not a WIM file", ErrDamaged)
	}
	le32 := func(o int) uint32 { return binary.LittleEndian.Uint32(h[o:]) }
	if le32(8) != headerSize {
		return fmt.Errorf("%w: install.wim has a header of %d bytes", ErrDamaged, le32(8))
	}
	flags := le32(16)
	switch {
	case flags&flagLZMS != 0:
		return fmt.Errorf("%w: install.wim is compressed with LZMS, as install.esd is", ErrUnsupported)
	case flags&flagXpress != 0:
		return fmt.Errorf("%w: install.wim is compressed with XPRESS", ErrUnsupported)
	case flags&flagCompress != 0 && flags&flagLZX == 0:
		return fmt.Errorf("%w: install.wim is compressed in a way that isn't named", ErrUnsupported)
	}
	if parts := binary.LittleEndian.Uint16(h[40:]); binary.LittleEndian.Uint16(h[42:]) > 1 || parts > 1 {
		return ErrSplit
	}
	if n := le32(44); n > maxImages {
		return fmt.Errorf("%w: install.wim holds %d images (up to %d)", ErrUnsupported, n, maxImages)
	}
	wantImages := le32(44)

	desc := wimResource
	inFile := func(x resource) error {
		if x.off > uint64(size) || x.csize > uint64(size)-x.off {
			return fmt.Errorf("%w: a resource of %d bytes at %d is beyond the end of install.wim (%d bytes)", ErrDamaged, x.csize, x.off, size)
		}
		return nil
	}

	xmlRes, table := desc(h[72:]), desc(h[48:])
	if xmlRes.csize > maxXML || xmlRes.osize > maxXML {
		return fmt.Errorf("%w: the XML of install.wim is %d bytes", ErrUnsupported, xmlRes.osize)
	}
	if xmlRes.csize > 0 && (xmlRes.osize < 2 || xmlRes.osize%2 != 0) {
		return fmt.Errorf("%w: the XML of install.wim is %d bytes", ErrDamaged, xmlRes.osize)
	}
	if err := inFile(xmlRes); err != nil {
		return err
	}
	if table.csize > maxTable || table.csize%entrySize != 0 {
		return fmt.Errorf("%w: the table of resources of install.wim is %d bytes", ErrDamaged, table.csize)
	}
	if err := inFile(table); err != nil {
		return err
	}
	if table.flags&resCompress != 0 {
		return fmt.Errorf("%w: a compressed table of resources", ErrUnsupported)
	}
	buf := make([]byte, table.csize)
	if err := readFull(r, buf, int64(table.off)); err != nil {
		return err
	}
	metadata := uint32(0)
	for o := 0; o < len(buf); o += entrySize {
		x := desc(buf[o:])
		if x.flags&^(resMetadata|resCompress) != 0 {
			if x.flags&resSpanned != 0 {
				return ErrSplit
			}
			return fmt.Errorf("%w: a resource with flags %#x", ErrUnsupported, x.flags)
		}
		if err := inFile(x); err != nil {
			return err
		}
		limit := uint64(maxResource)
		if x.flags&resMetadata != 0 {
			limit = maxMetadata
			metadata++
		}
		if x.osize > limit {
			return fmt.Errorf("%w: a resource of %d bytes", ErrUnsupported, x.osize)
		}
		if x.flags&resCompress == 0 && x.osize != x.csize {
			return fmt.Errorf("%w: a stored resource of %d bytes with %d recorded", ErrDamaged, x.osize, x.csize)
		}
		if x.flags&resCompress != 0 {
			// go-winio reads a table of chunk offsets first: 4 bytes per chunk of
			// 32 KiB, or 8 above 4 GiB, except for the first chunk.
			if x.osize == 0 {
				return fmt.Errorf("%w: a compressed resource with no data", ErrDamaged)
			}
			chunks, width := (x.osize+32767)/32768, uint64(4)
			if x.osize > 0xffffffff {
				width = 8
			}
			if (chunks-1)*width > x.csize {
				return fmt.Errorf("%w: a compressed resource of %d bytes can't hold its chunk table", ErrDamaged, x.csize)
			}
		}
		if x.flags&resMetadata != 0 {
			if err := checkSecurity(r, x, int(metadata)); err != nil {
				return err
			}
		}
	}
	if metadata != wantImages {
		return fmt.Errorf("%w: install.wim says it holds %d images and has %d", ErrDamaged, wantImages, metadata)
	}
	return nil
}

// A resource as the table of resources describes it (24 bytes).
type resource struct {
	flags             byte
	csize, off, osize uint64
}

func wimResource(b []byte) resource {
	v := binary.LittleEndian.Uint64(b)
	return resource{byte(v >> 56), v & (1<<56 - 1), binary.LittleEndian.Uint64(b[8:]), binary.LittleEndian.Uint64(b[16:])}
}

const (
	resCompress = 4
	resMetadata = 2
	// The security block at the start of the metadata of an image is
	// real descriptors, a few hundred bytes each; this is far more than any
	// image has.
	maxSecurity = 8 << 20
	wimChunk    = 32768
)

// checkSecurity reads the start of the metadata of an image, and refuses a
// security block that makes go-winio allocate more than the block holds. The
// block starts the metadata: its length, the number of descriptors, a size for
// each, then the descriptors. go-winio allocates 8 bytes and 24 bytes per
// descriptor, and each descriptor in full, before it looks at the length: a
// count of 2^32 asks for 137 GB, and this is the one thing in a WIM that the
// header checks above can't bound. For a compressed resource the first chunks
// are decompressed here with go-winio's own LZX package.
func checkSecurity(r io.ReaderAt, x resource, image int) error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%w: image %d of install.wim: %s", ErrDamaged, image, fmt.Sprintf(format, a...))
	}
	if x.osize < 8 {
		return bad("its metadata is %d bytes", x.osize)
	}
	head := make([]byte, 8)
	if err := readResource(r, x, head, 0); err != nil {
		return err
	}
	total, count := uint64(binary.LittleEndian.Uint32(head)), uint64(binary.LittleEndian.Uint32(head[4:]))
	if total > x.osize || total < 8+8*count || total > maxSecurity {
		if total > maxSecurity && total <= x.osize && total >= 8+8*count {
			return fmt.Errorf("%w: the security block of image %d of install.wim is %d bytes", ErrUnsupported, image, total)
		}
		return bad("its security block says %d bytes and %d descriptors, in a resource of %d bytes", total, count, x.osize)
	}
	if count == 0 {
		return nil
	}
	block := make([]byte, 8+8*count)
	if err := readResource(r, x, block, 0); err != nil {
		return err
	}
	// go-winio takes the low 32 bits of each size as the size of a descriptor.
	sum := uint64(8 + 8*count)
	for i := range count {
		sum += binary.LittleEndian.Uint64(block[8+8*i:]) & 0xffffffff
		if sum > (total+7)&^7 {
			return bad("its security descriptors are longer than the %d bytes of the security block", total)
		}
	}
	return nil
}

// readResource fills b with the data of resource x from byte off on (of the
// data after decompression). Stored resources are read as they are; compressed
// ones chunk by chunk (see the format description, "Compressed resources").
// The caller has checked that x is in the file and that its chunk table fits.
func readResource(r io.ReaderAt, x resource, b []byte, off uint64) error {
	if uint64(len(b)) > x.osize || off > x.osize-uint64(len(b)) {
		return fmt.Errorf("%w: a read beyond the end of a resource", ErrDamaged)
	}
	if x.flags&resCompress == 0 {
		return readFull(r, b, int64(x.off+off))
	}
	chunks := (x.osize + wimChunk - 1) / wimChunk
	width := uint64(4)
	if x.osize > 0xffffffff {
		width = 8
	}
	base := (chunks - 1) * width
	if base > x.csize {
		return fmt.Errorf("%w: a compressed resource can't hold its chunk table", ErrDamaged)
	}
	// Where chunk i is, from the start of the data after the table.
	chunkAt := func(i uint64) (uint64, error) {
		switch {
		case i == 0:
			return 0, nil
		case i == chunks:
			return x.csize - base, nil
		}
		var e [8]byte
		if err := readFull(r, e[:width], int64(x.off+(i-1)*width)); err != nil {
			return 0, err
		}
		if width == 4 {
			return uint64(binary.LittleEndian.Uint32(e[:])), nil
		}
		return binary.LittleEndian.Uint64(e[:]), nil
	}
	for done := 0; done < len(b); {
		pos := off + uint64(done)
		i := pos / wimChunk
		start, err := chunkAt(i)
		if err != nil {
			return err
		}
		end, err := chunkAt(i + 1)
		if err != nil {
			return err
		}
		if end < start || end > x.csize-base {
			return fmt.Errorf("%w: a compressed resource with a chunk outside it", ErrDamaged)
		}
		usize := uint64(wimChunk)
		if i == chunks-1 && x.osize%wimChunk != 0 {
			usize = x.osize % wimChunk
		}
		data := make([]byte, usize)
		sec := io.NewSectionReader(r, int64(x.off+base+start), int64(end-start))
		if end-start == usize {
			if _, err := io.ReadFull(sec, data); err != nil {
				return readErr(err)
			}
		} else {
			d, err := lzx.NewReader(sec, int(usize))
			if err != nil {
				return fmt.Errorf("%w: %v", ErrDamaged, err)
			}
			if _, err := io.ReadFull(d, data); err != nil {
				return readErr(err)
			}
		}
		done += copy(b[done:], data[pos%wimChunk:])
	}
	return nil
}

// readErr is the error of a read of the disc inside a chunk: a cut disc, or
// data that doesn't decompress.
func readErr(err error) error {
	if errors.Is(err, ErrIncomplete) {
		return err
	}
	if errors.Is(err, udf.ErrTruncated) {
		return wimError(err)
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: a compressed resource ends too soon", ErrDamaged)
	}
	return fmt.Errorf("%w: %v", ErrDamaged, err)
}

func readFull(r io.ReaderAt, b []byte, off int64) error {
	n, err := r.ReadAt(b, off)
	if n == len(b) {
		return nil
	}
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: install.wim is cut short", ErrIncomplete)
	}
	return wimError(err)
}
