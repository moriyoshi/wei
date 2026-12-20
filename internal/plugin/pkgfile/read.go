// Package pkgfile is the file of a third-party plugin (.agents/docs/design/third-party-plugins.md): the package a person gives the daemon
// (a tar, optionally gzipped, with a manifest and one container image for each architecture), the store that keeps it by its digest, and
// the rewrite that turns the publisher's image into the one Incus is given.
//
// Everything in a package is a stranger's data. This package knows nothing of what the manifest means: it reads the file with limits,
// hands the manifest's bytes to the caller, and hashes the images as they go by. The meaning (names, permissions, limits) is the plugin
// package's.
package pkgfile

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Limits of a package. Zero values are the defaults.
type Limits struct {
	// MaxBytes bounds the package's tar stream, uncompressed (default 1 GiB: the upload's limit is the same number, so a gzip layer on top
	// can't hold more than the upload could).
	MaxBytes int64
	// MaxEntries bounds the entries of the package's own tar (default 64: it holds a manifest, a few images and a text).
	MaxEntries int
}

const (
	DefaultMaxBytes   = 1 << 30
	DefaultMaxEntries = 64
	// MaxManifestBytes bounds plugin.yaml.
	MaxManifestBytes = 256 << 10
	// MaxReadmeBytes bounds the README.
	MaxReadmeBytes = 64 << 10
	// MaxSignatureBytes bounds plugin.sig (an Ed25519 signature is about 300 bytes).
	MaxSignatureBytes = 8 << 10
	// SignatureFile is the signature's name in a package.
	SignatureFile = "plugin.sig"
	// SkillsDir is the folder of a package that holds the plugin's skills (skills/<name>/<file>, text; .agents/docs/design/plugin-skills.md). The reader
	// keeps their bytes and bounds them: a file, all of them, and how many entries; what they mean is the manifest package's.
	SkillsDir           = "skills"
	MaxSkillFileBytes   = 64 << 10
	MaxSkillsTotalBytes = 256 << 10
	MaxSkillEntries     = 160
	// SignatureNamespace is the namespace of the SSH signature of a package: a signature made for anything else is not a plugin's.
	SignatureNamespace = "wei-plugin"
)

func (l Limits) bytes() int64 {
	if l.MaxBytes <= 0 {
		return DefaultMaxBytes
	}
	return l.MaxBytes
}

func (l Limits) entries() int {
	if l.MaxEntries <= 0 {
		return DefaultMaxEntries
	}
	return l.MaxEntries
}

// ManifestFile is the manifest's name in a package; the images are ImageDir/<arch>.tar.gz.
const (
	ManifestFile = "plugin.yaml"
	ImageDir     = "images"
	ImageSuffix  = ".tar.gz"
)

// Architectures a package may have an image for (Go's names).
var Architectures = []string{"amd64", "arm64"}

// ImagePath is the name of the image of an architecture in a package.
func ImagePath(arch string) string { return ImageDir + "/" + arch + ImageSuffix }

// ImageInfo is what the reader saw of one image: its size and the SHA-256 of its bytes.
type ImageInfo struct {
	Arch   string
	Size   int64
	SHA256 string
}

// Contents is what a package holds.
type Contents struct {
	// Manifest is plugin.yaml, as written.
	Manifest []byte
	// Readme is the README's text if the package has one (a claim: shown as text, never rendered).
	Readme []byte
	// Images are the images by architecture.
	Images map[string]ImageInfo
	// Signature is plugin.sig as written (an SSH signature, which nothing here reads), nil when the package has none. Payload is what a
	// signature of the package is made over (see PayloadOf): the same bytes whether or not the package carries a signature.
	Signature []byte
	Payload   []byte
	// Skills are the files under skills/, by skill folder and file name (nil when the package has none). Only their shape is checked here.
	Skills map[string]map[string][]byte
}

// Error is a package that is refused. Pointer names the part of the package at fault ("/images/amd64", "/plugin.yaml").
type Error struct {
	Pointer string
	Reason  string
}

func (e *Error) Error() string { return e.Pointer + ": " + e.Reason }

func bad(pointer, format string, a ...any) error {
	return &Error{Pointer: pointer, Reason: fmt.Sprintf(format, a...)}
}

// openTar opens a package (or an image): a gzip layer is recognised by its magic bytes. The caller closes the returned function when done.
func openTar(src io.Reader) (*tar.Reader, func(), error) {
	br := bufio.NewReader(src)
	if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return nil, nil, fmt.Errorf("the gzip layer is damaged: %w", err)
		}
		return tar.NewReader(gz), func() { _ = gz.Close() }, nil
	}
	return tar.NewReader(br), func() {}, nil
}

// cleanName normalises an entry's name: no absolute path, no "..", no empty or "." part, no NUL; "./" in front and "/" at the end are dropped.
func cleanName(name string) (string, bool) {
	n := strings.TrimPrefix(name, "./")
	n = strings.TrimSuffix(n, "/")
	if n == "" || strings.ContainsRune(n, 0) || len(n) > 4096 || strings.HasPrefix(n, "/") {
		return "", false
	}
	for _, part := range strings.Split(n, "/") {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
	}
	return n, true
}

// Scan reads a package's stream once: it keeps the manifest and the README, and hashes each image without keeping it. It refuses, naming the
// part: a name that is absolute or climbs out, a second entry for one name, anything but regular files (and the folders the images are in),
// an entry that is not the manifest, the README or an image of a known architecture, more bytes or entries than the limits, a manifest or
// README over its limit, a manifest that is missing, no image at all.
func Scan(src io.Reader, lim Limits) (*Contents, error) {
	tr, closeFn, err := openTar(src)
	if err != nil {
		return nil, bad("/", "the file is not a package: %v", err)
	}
	defer closeFn()
	c := &Contents{Images: map[string]ImageInfo{}}
	sums := map[string]string{} // the SHA-256 of every file the signature covers, by its name
	seen := map[string]bool{}
	var total, skillBytes int64
	skillEntries := 0
	for n := 0; ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, bad("/", "the file is not a readable archive: %v", err)
		}
		name, ok := cleanName(h.Name)
		isSkill := ok && (name == SkillsDir || strings.HasPrefix(name, SkillsDir+"/"))
		if isSkill {
			if skillEntries++; skillEntries > MaxSkillEntries {
				return nil, bad("/"+SkillsDir, "has more than %d entries", MaxSkillEntries)
			}
		} else if n++; n > lim.entries() {
			return nil, bad("/", "the package has more than %d entries", lim.entries())
		}
		if !ok {
			return nil, bad("/"+strings.TrimPrefix(h.Name, "/"), "is not a name a package may have (no absolute path, no .., no empty part)")
		}
		if seen[name] {
			return nil, bad("/"+name, "is in the package twice")
		}
		seen[name] = true
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if h.Typeflag == tar.TypeDir {
			if name != ImageDir && !(isSkill && strings.Count(name, "/") <= 1) {
				return nil, bad("/"+name, "is a folder, and the package has only %s/ and %s/<name>/", ImageDir, SkillsDir)
			}
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return nil, bad("/"+name, "is not a regular file (a package has no links, devices or other special files)")
		}
		if h.Size < 0 {
			return nil, bad("/"+name, "has a negative size")
		}
		if total += h.Size; total > lim.bytes() {
			return nil, bad("/", "the package holds more than %d bytes", lim.bytes())
		}
		switch {
		case isSkill:
			parts := strings.Split(name, "/")
			if len(parts) != 3 {
				return nil, bad("/"+name, "is not skills/<name>/<file>: a skill is a folder of files, with no folder in it")
			}
			if h.Mode&0o7111 != 0 {
				return nil, bad("/"+name, "has an execute or set-id bit (mode %o): a skill is text, and nothing in it is run", h.Mode&0o7777)
			}
			if h.Size > MaxSkillFileBytes {
				return nil, bad("/"+name, "is larger than %d bytes", MaxSkillFileBytes)
			}
			if skillBytes += h.Size; skillBytes > MaxSkillsTotalBytes {
				return nil, bad("/"+SkillsDir, "holds more than %d bytes", MaxSkillsTotalBytes)
			}
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, bad("/"+name, "is damaged: %v", err)
			}
			if c.Skills == nil {
				c.Skills = map[string]map[string][]byte{}
			}
			if c.Skills[parts[1]] == nil {
				c.Skills[parts[1]] = map[string][]byte{}
			}
			c.Skills[parts[1]][parts[2]] = b
			sums[name] = sumHex(b)
		case name == ManifestFile:
			if h.Size > MaxManifestBytes {
				return nil, bad("/"+ManifestFile, "is larger than %d bytes", MaxManifestBytes)
			}
			if c.Manifest, err = io.ReadAll(tr); err != nil {
				return nil, bad("/"+ManifestFile, "is damaged: %v", err)
			}
			sums[name] = sumHex(c.Manifest)
		case name == "README" || name == "README.md" || name == "README.txt":
			if h.Size > MaxReadmeBytes {
				return nil, bad("/"+name, "is larger than %d bytes", MaxReadmeBytes)
			}
			if c.Readme, err = io.ReadAll(tr); err != nil {
				return nil, bad("/"+name, "is damaged: %v", err)
			}
			sums[name] = sumHex(c.Readme)
		case name == SignatureFile:
			if h.Size > MaxSignatureBytes {
				return nil, bad("/"+SignatureFile, "is larger than %d bytes, which no signature is", MaxSignatureBytes)
			}
			if c.Signature, err = io.ReadAll(tr); err != nil {
				return nil, bad("/"+SignatureFile, "is damaged: %v", err)
			}
		case strings.HasPrefix(name, ImageDir+"/") && strings.HasSuffix(name, ImageSuffix):
			arch := strings.TrimSuffix(strings.TrimPrefix(name, ImageDir+"/"), ImageSuffix)
			if !slices.Contains(Architectures, arch) {
				return nil, bad("/"+name, "is an image for %q, which is not one of %s", arch, strings.Join(Architectures, ", "))
			}
			hash := sha256.New()
			got, err := io.Copy(hash, tr)
			if err != nil {
				return nil, bad("/"+name, "is damaged: %v", err)
			}
			c.Images[arch] = ImageInfo{Arch: arch, Size: got, SHA256: hex.EncodeToString(hash.Sum(nil))}
			sums[name] = c.Images[arch].SHA256
		default:
			return nil, bad("/"+name, "is not part of a package (it has plugin.yaml, images/<architecture>.tar.gz, skills/<name>/<file> and a README)")
		}
	}
	if c.Manifest == nil {
		return nil, bad("/"+ManifestFile, "the package has no manifest")
	}
	if len(c.Images) == 0 {
		return nil, bad("/"+ImageDir, "the package has no image")
	}
	c.Payload = PayloadOf(sums)
	return c, nil
}

func sumHex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// PayloadHeader is the first line of what a package's signature covers.
const PayloadHeader = "wei-plugin-package 1"

// PayloadOf is the text a signature of a package is made over: a header line, then one line for each file of the package but the signature,
// `NAME sha256:HEX`, in the order of the names. It covers the manifest (and through it the images' digests), the README and every image, so no part
// of a package can change under a signature, and it is the same text for the package with its signature and without it. A publisher signs it with
// `wei plugin payload FILE | ssh-keygen -Y sign -n wei-plugin -f KEY`.
func PayloadOf(sums map[string]string) []byte {
	names := make([]string, 0, len(sums))
	for n := range sums {
		names = append(names, n)
	}
	slices.Sort(names)
	var b strings.Builder
	b.WriteString(PayloadHeader + "\n")
	for _, n := range names {
		b.WriteString(n + " sha256:" + sums[n] + "\n")
	}
	return []byte(b.String())
}

// OpenImage opens the image of an architecture in a package for reading (a second pass over the package, which is a file). The closer ends
// the read; the bytes are the image's own, not decompressed (the rewrite does that).
func OpenImage(open func() (io.ReadCloser, error), arch string, lim Limits) (io.ReadCloser, error) {
	src, err := open()
	if err != nil {
		return nil, err
	}
	tr, closeFn, err := openTar(src)
	if err != nil {
		_ = src.Close()
		return nil, err
	}
	want := ImagePath(arch)
	for {
		h, err := tr.Next()
		if err != nil {
			closeFn()
			_ = src.Close()
			if errors.Is(err, io.EOF) {
				return nil, bad("/"+ImageDir+"/"+arch, "the package has no image for %s", arch)
			}
			return nil, err
		}
		if n, ok := cleanName(h.Name); ok && n == want && h.Typeflag == tar.TypeReg {
			return &entryReader{Reader: io.LimitReader(tr, h.Size), close: func() error { closeFn(); return src.Close() }}, nil
		}
	}
}

type entryReader struct {
	io.Reader
	close func() error
}

func (e *entryReader) Close() error { return e.close() }

// Hex says whether s is a SHA-256 in lower-case hexadecimal.
func Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
