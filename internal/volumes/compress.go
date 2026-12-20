package volumes

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"io"
	"os"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz/lzma"
)

// The compressions an import takes: gzip, xz and zstd, or a plain tar (docs/volumes.md, "Export and import"). All three decoders are
// pure Go, and each is given an explicit bound on the memory it may use for an untrusted stream; the bytes they produce are bounded by
// the caller (limitReader).

const (
	// maxWindow is the most memory a zstd window or an xz dictionary may ask for: what the zstd tool itself takes without being told
	// otherwise (--long=27), and twice what `xz -9` uses (64 MiB). A stream that asks for more is refused, not allocated.
	maxWindow = 128 << 20
	// maxXZBlocks bounds the blocks of an xz file, so that the bookkeeping of a hostile file stays small.
	maxXZBlocks = 1 << 20
)

// archiveKind says how an archive is packed, from its first bytes. "" is a plain tar.
type archiveKind string

const (
	packPlain archiveKind = "tar"
	packGzip  archiveKind = "gzip"
	packXZ    archiveKind = "xz"
	packZstd  archiveKind = "zstd"
)

// sniffPacking looks at the first bytes of an archive. The formats that are named and refused (bzip2, zip, 7z) and what is not
// recognised are errors that say so.
func sniffPacking(head []byte) (archiveKind, error) {
	switch {
	case len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b:
		return packGzip, nil
	case len(head) >= 262 && string(head[257:262]) == "ustar":
		return packPlain, nil
	case bytes.HasPrefix(head, []byte("\xfd7zXZ\x00")):
		return packXZ, nil
	case bytes.HasPrefix(head, []byte("\x28\xb5\x2f\xfd")):
		return packZstd, nil
	case bytes.HasPrefix(head, []byte("7z\xbc\xaf\x27\x1c")):
		return "", badArchive("is a 7z file. 7z is not taken: it does not keep owners, permissions or symbolic links; make a tar (gzip, xz or zstd compressed)")
	case bytes.HasPrefix(head, []byte("BZh")):
		return "", badArchive("is bzip2-compressed; only gzip, xz and zstd (or a plain tar) are taken: compress it with one of those")
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x05\x06")):
		return "", badArchive("is a zip file; an export is a tar, plain or compressed with gzip, xz or zstd")
	}
	return "", badArchive("is not a tar file, plain or compressed with gzip, xz or zstd: not an export made by wei")
}

// tarSource opens the decompressed tar stream of an archive (gzip, xz, zstd, or a plain tar). Reading fails with a refusal when the
// stream unpacks to more than limit bytes (a decompression bomb). The returned func releases the decoder.
func tarSource(r io.Reader, limit int64) (io.Reader, func(), error) {
	src, closeSrc, err := openPacked(r)
	if err != nil {
		return nil, nil, err
	}
	return &limitReader{r: src, n: limit, err: badArchive("unpacks to more than %d bytes: that is more than a volume's archive can hold", limit)}, closeSrc, nil
}

// openPacked opens the decompressed stream of an archive, with no bound on its size (the caller's limitReader is the bound).
func openPacked(r io.Reader) (io.Reader, func(), error) {
	br := bufio.NewReaderSize(r, 1<<16)
	head, _ := br.Peek(512)
	kind, err := sniffPacking(head)
	if err != nil {
		return nil, nil, err
	}
	switch kind {
	case packGzip:
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, nil, badArchive("is not a valid gzip file: %v", err)
		}
		return gz, func() { _ = gz.Close() }, nil
	case packXZ:
		x, err := newXZReader(br)
		if err != nil {
			return nil, nil, err
		}
		return x, func() {}, nil
	case packZstd:
		// One goroutine, the window bounded, the stream's own checksum checked.
		zr, err := zstd.NewReader(br, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxWindow), zstd.WithDecoderMaxMemory(maxWindow), zstd.WithDecoderLowmem(true))
		if err != nil {
			return nil, nil, badArchive("is not a valid zstd file: %v", err)
		}
		return &zstdReader{zr}, zr.Close, nil
	}
	return br, func() {}, nil
}

// zstdReader says what is wrong with a zstd stream in terms of an archive.
type zstdReader struct{ *zstd.Decoder }

func (z *zstdReader) Read(p []byte) (int, error) {
	n, err := z.Decoder.Read(p)
	if errors.Is(err, zstd.ErrWindowSizeExceeded) {
		return n, badArchive("is a zstd file whose window is larger than the %d MiB taken (compress it with a smaller one: zstd --long=27 is the most)", maxWindow>>20)
	}
	if err != nil && err != io.EOF {
		return n, badArchive("is not a valid zstd file: %v", err)
	}
	return n, err
}

// ---- xz ---------------------------------------------------------------------------------------------------------------------------

// The xz container is read here and not by xz.NewReader because the library takes the dictionary size of every block from the file and
// allocates it before the block is read, and has no way to say "no more than this". A hostile 100-byte file could ask for 4 GiB. Here
// each block's header is read first and a dictionary over maxWindow refuses the file; the LZMA2 data of the block goes to the library's
// lzma.Reader2 with the capacity set. One stream of LZMA2 blocks (what `xz` makes, with CRC32, CRC64, SHA-256 or no check) is taken;
// other filters (delta, BCJ) and several streams are refused. Every block's check and the index and footer are verified.

type xzReader struct {
	br     *byteCounter
	check  byte
	blocks uint64
	size   int
	cur    io.Reader // the current block's decoded data
	hash   hash.Hash
	hdrLen int64 // header length of the current block
	start  int64 // offset where the current block's data began
	nrec   uint64
	done   bool
	err    error

	wantComp, wantRaw uint64 // what the block's header says, when it says
	hasComp, hasRaw   bool
	raw               uint64 // bytes the block has unpacked to
}

// byteCounter counts the bytes read through it (Reader2 needs a ByteReader that does not read ahead).
type byteCounter struct {
	r *bufio.Reader
	n int64
}

func (c *byteCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (c *byteCounter) ReadByte() (byte, error) {
	b, err := c.r.ReadByte()
	if err == nil {
		c.n++
	}
	return b, err
}

func xzBad(format string, args ...any) error {
	return badArchive("is not a valid xz file: "+format, args...)
}

func newXZReader(br *bufio.Reader) (io.Reader, error) {
	x := &xzReader{br: &byteCounter{r: br}}
	var hdr [12]byte
	if _, err := io.ReadFull(x.br, hdr[:]); err != nil {
		return nil, xzBad("the stream header is cut short")
	}
	if hdr[6] != 0 || hdr[7]&0xf0 != 0 || crc32.ChecksumIEEE(hdr[6:8]) != binary.LittleEndian.Uint32(hdr[8:]) {
		return nil, xzBad("the stream header is damaged")
	}
	x.check = hdr[7] & 0x0f
	switch x.check {
	case 0:
	case 1:
		x.size = 4
	case 4:
		x.size = 8
	case 10:
		x.size = 32
	default:
		return nil, xzBad("it uses the integrity check %d, which is not taken (none, CRC32, CRC64 and SHA-256 are)", x.check)
	}
	return x, nil
}

func (x *xzReader) newHash() hash.Hash {
	switch x.check {
	case 1:
		return crc32.NewIEEE()
	case 4:
		return crc64.New(crc64.MakeTable(crc64.ECMA))
	case 10:
		return sha256.New()
	}
	return nil
}

func (x *xzReader) Read(p []byte) (int, error) {
	for {
		if x.err != nil {
			return 0, x.err
		}
		if x.cur != nil {
			n, err := x.cur.Read(p)
			if n > 0 && x.hash != nil {
				x.hash.Write(p[:n])
			}
			if err == io.EOF {
				x.err = x.endBlock()
				x.cur = nil
				if n > 0 {
					return n, nil
				}
				continue
			}
			if err != nil {
				x.err = xzBad("%v", err)
				return n, x.err
			}
			return n, nil
		}
		if x.done {
			return 0, io.EOF
		}
		if x.err = x.nextBlock(); x.err != nil {
			return 0, x.err
		}
	}
}

// nextBlock reads the next block's header and starts its data, or reads the index and the footer when there is no block.
func (x *xzReader) nextBlock() error {
	first, err := x.br.ReadByte()
	if err != nil {
		return xzBad("it ends before its index")
	}
	if first == 0 {
		return x.finish()
	}
	if x.blocks++; x.blocks > maxXZBlocks {
		return xzBad("it has more than %d blocks", maxXZBlocks)
	}
	hlen := (int(first) + 1) * 4
	h := make([]byte, hlen)
	h[0] = first
	if _, err := io.ReadFull(x.br, h[1:]); err != nil {
		return xzBad("a block header is cut short")
	}
	if crc32.ChecksumIEEE(h[:hlen-4]) != binary.LittleEndian.Uint32(h[hlen-4:]) {
		return xzBad("a block header is damaged")
	}
	flags := h[1]
	if flags&0x3c != 0 {
		return xzBad("a block header sets flags that are reserved")
	}
	if flags&0x03 != 0 {
		return xzBad("a block has more than one filter (delta and BCJ filters are not taken)")
	}
	rd := bytes.NewReader(h[2 : hlen-4])
	var wantComp, wantRaw uint64
	if flags&0x40 != 0 {
		if wantComp, err = binary.ReadUvarint(rd); err != nil {
			return xzBad("a block header is damaged")
		}
	}
	if flags&0x80 != 0 {
		if wantRaw, err = binary.ReadUvarint(rd); err != nil {
			return xzBad("a block header is damaged")
		}
	}
	id, e1 := binary.ReadUvarint(rd)
	psz, e2 := binary.ReadUvarint(rd)
	if e1 != nil || e2 != nil {
		return xzBad("a block header is damaged")
	}
	if id != 0x21 || psz != 1 {
		return xzBad("a block is not LZMA2-compressed (filter %#x)", id)
	}
	prop, err := rd.ReadByte()
	if err != nil {
		return xzBad("a block header is damaged")
	}
	for rd.Len() > 0 {
		if b, _ := rd.ReadByte(); b != 0 {
			return xzBad("a block header's padding is not zero")
		}
	}
	dict, err := lzma.DecodeDictCap(prop)
	if err != nil {
		return xzBad("a block asks for a dictionary of an impossible size")
	}
	if dict > maxWindow {
		return badArchive("is an xz file whose dictionary is %d MiB; at most %d MiB is taken (compress with a smaller one: xz -9 uses 64 MiB)", dict>>20, maxWindow>>20)
	}
	x.hdrLen = int64(hlen)
	x.start = x.br.n
	// Reader2 reads its first chunk header when it is made.
	r2, err := lzma.Reader2Config{DictCap: int(dict)}.NewReader2(x.br)
	if err != nil {
		return xzBad("%v", err)
	}
	x.hash = x.newHash()
	x.wantComp, x.wantRaw = wantComp, wantRaw
	x.raw = 0
	x.hasComp, x.hasRaw = flags&0x40 != 0, flags&0x80 != 0
	x.cur = &countRead{r: r2, n: &x.raw}
	return nil
}

type countRead struct {
	r io.Reader
	n *uint64
}

func (c *countRead) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	*c.n += uint64(n)
	return n, err
}

// endBlock checks what follows a block's data: the padding, the check, and the sizes its header gave.
func (x *xzReader) endBlock() error {
	comp := x.br.n - x.start
	if x.hasComp && uint64(comp) != x.wantComp {
		return xzBad("a block is %d bytes, its header says %d", comp, x.wantComp)
	}
	if x.hasRaw && x.raw != x.wantRaw {
		return xzBad("a block unpacks to %d bytes, its header says %d", x.raw, x.wantRaw)
	}
	x.nrec++
	pad := int((4 - (x.hdrLen+comp)%4) % 4)
	buf := make([]byte, pad+x.size)
	if _, err := io.ReadFull(x.br, buf); err != nil {
		return xzBad("a block is cut short")
	}
	for _, b := range buf[:pad] {
		if b != 0 {
			return xzBad("a block's padding is not zero")
		}
	}
	if x.hash != nil && !bytes.Equal(x.hash.Sum(nil), checkBytes(x.check, buf[pad:])) {
		return xzBad("a block does not match its check: the file is damaged")
	}
	return nil
}

// checkBytes is the check as the hash's Sum gives it (xz stores the CRCs little-endian, Go's Sum is big-endian).
func checkBytes(kind byte, stored []byte) []byte {
	out := bytes.Clone(stored)
	if kind == 1 || kind == 4 {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	return out
}

// finish reads the index (its indicator byte is read) and the footer, and then only zero padding to the end.
func (x *xzReader) finish() error {
	crc := crc32.NewIEEE()
	crc.Write([]byte{0})
	tee := &teeByte{r: x.br, w: crc}
	n, err := binary.ReadUvarint(tee)
	if err != nil || n != x.nrec {
		return xzBad("its index does not list the blocks it has")
	}
	for i := uint64(0); i < 2*n; i++ {
		if _, err := binary.ReadUvarint(tee); err != nil {
			return xzBad("its index is damaged")
		}
	}
	// The index is padded to a multiple of four bytes (with its indicator and before its CRC32).
	idxLen := 1 + tee.n
	pad := int((4 - idxLen%4) % 4)
	buf := make([]byte, pad+4)
	if _, err := io.ReadFull(x.br, buf); err != nil {
		return xzBad("its index is cut short")
	}
	for _, b := range buf[:pad] {
		if b != 0 {
			return xzBad("its index's padding is not zero")
		}
	}
	crc.Write(buf[:pad])
	if crc.Sum32() != binary.LittleEndian.Uint32(buf[pad:]) {
		return xzBad("its index is damaged")
	}
	var ft [12]byte
	if _, err := io.ReadFull(x.br, ft[:]); err != nil {
		return xzBad("its footer is cut short")
	}
	back := (uint64(binary.LittleEndian.Uint32(ft[4:8])) + 1) * 4
	if string(ft[10:]) != "YZ" || crc32.ChecksumIEEE(ft[4:10]) != binary.LittleEndian.Uint32(ft[:4]) || back != uint64(idxLen+int64(pad)+4) || ft[8] != 0 || ft[9]&0x0f != x.check {
		return xzBad("its footer is damaged")
	}
	// Only zeros may follow (stream padding); a second stream is not taken.
	var b [512]byte
	for {
		k, err := x.br.Read(b[:])
		for _, c := range b[:k] {
			if c != 0 {
				return xzBad("it has data after its end (several streams are not taken)")
			}
		}
		if err != nil {
			break
		}
	}
	x.done = true
	return nil
}

type teeByte struct {
	r *byteCounter
	w io.Writer
	n int64
}

func (t *teeByte) ReadByte() (byte, error) {
	b, err := t.r.ReadByte()
	if err == nil {
		_, _ = t.w.Write([]byte{b})
		t.n++
	}
	return b, err
}

// ---- what Incus is given ----------------------------------------------------------------------------------------------------------

// handoff gives back the archive in the spool file as Incus should read it. The daemon scanned the archive through its own decoder, so
// Incus is handed what that decoder saw: a gzip or plain tar goes through as it is, and an xz or zstd one is decoded here and
// compressed with gzip on the way (no second file), so that Incus never decodes a format the daemon has not checked and does not
// depend on the host having the xz and zstd tools. limit is the bound the scan used. The caller closes it.
func handoff(f *os.File, limit int64) (io.ReadCloser, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	head := make([]byte, 512)
	k, _ := io.ReadFull(f, head)
	kind, err := sniffPacking(head[:k])
	if err != nil {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if kind == packGzip || kind == packPlain {
		return io.NopCloser(f), nil
	}
	src, closeSrc, err := tarSource(f, limit)
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer closeSrc()
		gz, _ := gzip.NewWriterLevel(pw, gzip.BestSpeed)
		_, err := io.Copy(gz, src)
		if err == nil {
			err = gz.Close()
		}
		_ = pw.CloseWithError(err)
	}()
	return &pipeCloser{PipeReader: pr, done: done}, nil
}

// pipeCloser closes the reading end of the pipe and waits for the goroutine that fills it, which has then stopped reading the file.
type pipeCloser struct {
	*io.PipeReader
	done chan struct{}
}

func (p *pipeCloser) Close() error {
	err := p.PipeReader.Close()
	<-p.done
	return err
}

// finishStream reads what is left of a decompressed stream after its tar ended: nothing but zeros may be there (tar pads with them),
// and reading it to the end is what makes the decoder check the stream's own checksum.
func finishStream(r io.Reader) error {
	var b [32 << 10]byte
	for {
		n, err := r.Read(b[:])
		for _, c := range b[:n] {
			if c != 0 {
				return badArchive("has data after the end of its tar")
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
