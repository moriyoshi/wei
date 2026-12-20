package box

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
)

// maxZstdWindow is the most memory a zstd stream may ask a decoder for: what the zstd tool itself takes without being told otherwise
// (--long=27). It is the bound `wei volume import` puts on a zstd archive (internal/volumes/compress.go), and the decoder is the same
// pure-Go one with the same options. A stream that asks for more is refused, not allocated. The bytes a stream unpacks to are bounded
// by the callers (Limits).
const maxZstdWindow = 128 << 20

// zstdMagic is the first four bytes of a zstd frame.
var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

// unpack opens the decompressed stream of a box file or of an archive inside one. Gzip and zstd are told from the first bytes, and
// anything else is returned as it is (a plain tar, or what is not an archive at all, which the tar reader then refuses). what names
// the thing for the messages ("the box", "the image"). The returned func releases the decoder.
func unpack(br *bufio.Reader, what string) (io.Reader, func(), error) {
	head, _ := br.Peek(4)
	switch {
	case len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b:
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, nil, fmt.Errorf("%s is damaged: %w", what, err)
		}
		return gz, func() { _ = gz.Close() }, nil
	case len(head) == 4 && string(head) == string(zstdMagic):
		// One goroutine, the window bounded, the stream's own checksum checked.
		zr, err := zstd.NewReader(br, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxZstdWindow), zstd.WithDecoderMaxMemory(maxZstdWindow), zstd.WithDecoderLowmem(true))
		if err != nil {
			return nil, nil, fmt.Errorf("%s is damaged: %w", what, err)
		}
		return &zstdReader{Decoder: zr, what: what}, zr.Close, nil
	}
	return br, func() {}, nil
}

// zstdReader says what is wrong with a zstd stream in terms of a box.
type zstdReader struct {
	*zstd.Decoder
	what string
}

func (z *zstdReader) Read(p []byte) (int, error) {
	n, err := z.Decoder.Read(p)
	if errors.Is(err, zstd.ErrWindowSizeExceeded) {
		return n, fmt.Errorf("%s is a zstd file whose window is larger than the %d MiB taken (compress it with a smaller one: zstd --long=27 is the most)", z.what, maxZstdWindow>>20)
	}
	return n, err
}
