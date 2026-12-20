package pkgfile

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"time"
)

// packTime is the time every entry has, as `plugin pack` writes it, so that a package made twice is the same bytes.
var packTime = time.Unix(1767225600, 0).UTC()

// WithSignature copies a package to dst with plugin.sig set to sig (an SSH signature, as `ssh-keygen -Y sign` writes it): the entries are the same
// bytes, in the same order, and an earlier plugin.sig is replaced. The package is read by Scan's rules (nothing a package may not hold is copied), so a
// file that Scan refuses is refused here too. The output is an uncompressed tar, as `plugin pack` writes. It is how a publisher attaches a signature;
// the signature is not checked here (the caller checks it against Contents.Payload first).
func WithSignature(src io.Reader, sig []byte, dst io.Writer, lim Limits) error {
	if len(sig) == 0 || len(sig) > MaxSignatureBytes {
		return bad("/"+SignatureFile, "is empty or larger than %d bytes", MaxSignatureBytes)
	}
	tr, closeFn, err := openTar(src)
	if err != nil {
		return bad("/", "the file is not a package: %v", err)
	}
	defer closeFn()
	tw := tar.NewWriter(dst)
	seen := map[string]bool{}
	var total int64
	for n := 0; ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return bad("/", "the file is not a readable archive: %v", err)
		}
		if n++; n > lim.entries() {
			return bad("/", "the package has more than %d entries", lim.entries())
		}
		name, ok := cleanName(h.Name)
		if !ok {
			return bad("/"+h.Name, "is not a name a package may have")
		}
		if seen[name] {
			return bad("/"+name, "is in the package twice")
		}
		seen[name] = true
		if h.Typeflag == tar.TypeXGlobalHeader || name == SignatureFile {
			continue
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			return bad("/"+name, "is not a regular file")
		}
		if total += h.Size; h.Size < 0 || total > lim.bytes() {
			return bad("/", "the package holds more than %d bytes", lim.bytes())
		}
		nh := &tar.Header{Name: name, Typeflag: h.Typeflag, Mode: 0o644, Size: h.Size, ModTime: packTime}
		if h.Typeflag == tar.TypeDir {
			nh.Mode = 0o755
		}
		if err := tw.WriteHeader(nh); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := io.CopyN(tw, tr, h.Size); err != nil {
				return bad("/"+name, "is damaged: %v", err)
			}
		}
	}
	if err := tw.WriteHeader(&tar.Header{Name: SignatureFile, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(sig)), ModTime: packTime}); err != nil {
		return err
	}
	if _, err := tw.Write(sig); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("closing the package: %w", err)
	}
	return nil
}
