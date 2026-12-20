package box

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Limits bound what an untrusted box may expand to.
type Limits struct {
	MaxEntries int
	// MaxBytes bounds the unpacked size of the root file system.
	MaxBytes int64
}

// DefaultLimits are generous for real boxes and stop archive bombs.
var DefaultLimits = Limits{MaxEntries: 5_000_000, MaxBytes: 64 << 30}

// ConvertLXC turns a Vagrant lxc-format box (a tar archive, optionally gzipped,
// holding metadata.json and rootfs.tar.gz) into a unified Incus image (a
// gzipped tar with metadata.yaml and rootfs/) written to dst. A box that is
// already an Incus image (it has metadata.yaml) is copied through unchanged.
// scratch is a directory for temporary files.
//
// The box is untrusted. Absolute paths, parent references and entries behind a
// symlink the box itself created are refused, device nodes are dropped (a
// container gets its own), and the unpacked size is bounded.
func ConvertLXC(src io.Reader, dst io.Writer, scratch string, lim Limits) (arch string, err error) {
	br := bufio.NewReader(src)
	var outer io.Reader = br
	if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return "", fmt.Errorf("the box is damaged: %w", err)
		}
		defer func() { _ = gz.Close() }()
		outer = gz
	}
	tr := tar.NewReader(outer)

	var meta struct {
		Provider string `json:"provider"`
	}
	var haveMeta, haveRootfs bool
	var lxcConfig []byte
	rootfs, err := os.CreateTemp(scratch, "box-rootfs-*")
	if err != nil {
		return "", err
	}
	defer func() { rootfs.Close(); os.Remove(rootfs.Name()) }()

	// Only top-level names count toward the Vagrant-box size check. A
	// unified Incus image can hold millions of entries before a late
	// metadata.yaml shows what it is; those count against the entry limit.
	var top, nested int
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("the box is not a readable archive: %w", err)
		}
		clean := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if clean == "." {
			continue
		}
		if strings.Contains(clean, "/") {
			if nested++; nested > lim.MaxEntries {
				return "", errors.New("the box has too many entries")
			}
		} else if top++; top > 1000 {
			return "", errors.New("the box has too many top-level files to be a Vagrant box")
		}
		switch clean {
		case "metadata.yaml":
			return "", errUnified
		case "metadata.json":
			b, err := io.ReadAll(io.LimitReader(tr, 1<<20))
			if err != nil || json.Unmarshal(b, &meta) != nil {
				return "", errors.New("the box's metadata.json is not valid")
			}
			haveMeta = true
		case "lxc-config":
			lxcConfig, _ = io.ReadAll(io.LimitReader(tr, 1<<20))
		case "rootfs.tar.gz", "rootfs.tar":
			c := &countingLimit{w: rootfs, max: lim.MaxBytes}
			if _, err := io.Copy(c, tr); err != nil {
				return "", fmt.Errorf("copy the box's root file system: %w", err)
			}
			haveRootfs = true
		}
	}
	if !haveMeta || !haveRootfs {
		return "", errors.New("this is not a Vagrant lxc box: it needs metadata.json and rootfs.tar.gz")
	}
	if meta.Provider != "lxc" {
		return "", fmt.Errorf("this is a %q box; only lxc boxes can be used", meta.Provider)
	}
	arch, err = archOf(lxcConfig)
	if err != nil {
		return "", err
	}
	if _, err := rootfs.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if err := writeImage(rootfs, dst, arch, lim); err != nil {
		return "", err
	}
	return arch, nil
}

// errUnified means the archive is already an Incus image.
var errUnified = errors.New("already an Incus image")

// IsUnified reports whether ConvertLXC refused because the archive is an
// Incus image, which can be imported as it is.
func IsUnified(err error) bool { return errors.Is(err, errUnified) }

type countingLimit struct {
	w   io.Writer
	n   int64
	max int64
}

func (c *countingLimit) Write(p []byte) (int, error) {
	if c.max > 0 && c.n+int64(len(p)) > c.max {
		return 0, fmt.Errorf("the box is larger than the limit of %d bytes", c.max)
	}
	c.n += int64(len(p))
	return c.w.Write(p)
}

func archOf(lxcConfig []byte) (string, error) {
	arch := "x86_64"
	for _, line := range strings.Split(string(lxcConfig), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == "lxc.arch" {
			arch = strings.TrimSpace(v)
		}
	}
	switch arch {
	case "x86_64", "amd64":
		return "x86_64", nil
	}
	return "", fmt.Errorf("the box is for architecture %q; only x86_64 is supported", arch)
}

// writeImage copies the root file system tar into a unified image, checking
// every entry on the way.
func writeImage(rootfs io.Reader, dst io.Writer, arch string, lim Limits) error {
	br := bufio.NewReader(rootfs)
	var in io.Reader = br
	if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return fmt.Errorf("the box's root file system is damaged: %w", err)
		}
		defer func() { _ = gz.Close() }()
		in = gz
	}

	gw := gzip.NewWriter(dst)
	tw := tar.NewWriter(gw)
	md, _ := yaml.Marshal(map[string]any{
		"architecture":  arch,
		"creation_date": time.Now().Unix(),
		"properties":    map[string]string{"description": "Vagrant lxc box"},
	})
	if err := tw.WriteHeader(&tar.Header{Name: "metadata.yaml", Mode: 0o644, Size: int64(len(md)), Typeflag: tar.TypeReg}); err != nil {
		return err
	}
	if _, err := tw.Write(md); err != nil {
		return err
	}

	tr := tar.NewReader(in)
	g := newGuard(lim)
	// Real boxes pack ./rootfs/...; others pack the file system's own root.
	// The first entry decides, and the rest must agree.
	prefixed := -1
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("the box's root file system is damaged: %w", err)
		}
		if unsafePath(h.Name) {
			return fmt.Errorf("the box contains an unsafe path %q", h.Name)
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if name == "." {
			continue
		}
		isPrefixed := name == "rootfs" || strings.HasPrefix(name, "rootfs/")
		if prefixed == -1 {
			if isPrefixed {
				prefixed = 1
			} else {
				prefixed = 0
			}
		}
		if prefixed == 1 {
			if !isPrefixed {
				return fmt.Errorf("the box's root file system mixes paths inside and outside rootfs/ (%q)", name)
			}
		} else {
			name = "rootfs/" + name
		}
		if name == "rootfs" {
			continue
		}
		out := *h
		out.Name = name
		if h.Typeflag == tar.TypeLink {
			if unsafePath(h.Linkname) {
				return fmt.Errorf("the box has a hard link to an unsafe path %q", h.Linkname)
			}
			l := path.Clean(strings.TrimPrefix(h.Linkname, "./"))
			if prefixed == 0 {
				l = "rootfs/" + l
			}
			out.Linkname = l
		}
		keep, err := g.admit(&out)
		if err != nil {
			return err
		}
		if !keep {
			continue
		}
		if err := tw.WriteHeader(&out); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := io.CopyN(tw, tr, h.Size); err != nil {
				return fmt.Errorf("the box's root file system is damaged: %w", err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gw.Close()
}

// guard applies the checks every entry of an untrusted image goes through,
// whether it was converted from a Vagrant box or was an Incus image already.
type guard struct {
	lim      Limits
	symlinks map[string]bool
	entries  int
	total    int64
}

func newGuard(lim Limits) *guard { return &guard{lim: lim, symlinks: map[string]bool{}} }

// admit checks one entry whose name (and link target) are already clean and
// rooted as they will be written. keep is false for entries to drop.
func (g *guard) admit(h *tar.Header) (keep bool, err error) {
	if g.entries++; g.entries > g.lim.MaxEntries {
		return false, errors.New("the box's root file system has too many entries")
	}
	// Nothing may be written through a symlink the archive itself made.
	if g.behindSymlink(h.Name) {
		return false, fmt.Errorf("the box writes %q through a symlink", h.Name)
	}
	switch h.Typeflag {
	case tar.TypeSymlink:
		g.symlinks[h.Name] = true
	case tar.TypeLink:
		// A hard link is made to the target's inode: through a symlinked
		// parent it would reach outside the image.
		if g.behindSymlink(h.Linkname) {
			return false, fmt.Errorf("the box has a hard link to %q, which is behind a symlink", h.Linkname)
		}
	case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		return false, nil // the container makes its own devices
	case tar.TypeReg, tar.TypeDir:
	default:
		return false, nil
	}
	if g.total += h.Size; g.lim.MaxBytes > 0 && g.total > g.lim.MaxBytes {
		return false, fmt.Errorf("the box expands beyond the limit of %d bytes", g.lim.MaxBytes)
	}
	return true, nil
}

func (g *guard) behindSymlink(name string) bool {
	for p := path.Dir(name); p != "." && p != "rootfs" && p != "/"; p = path.Dir(p) {
		if g.symlinks[p] {
			return true
		}
	}
	return false
}

// SanitizeImage copies an Incus unified image (a tar, optionally gzipped, with
// metadata.yaml, rootfs/ and optionally templates/) to dst after the checks a
// converted box gets: no absolute or parent paths, nothing behind a symlink
// the image made (for names and hard links alike), no device nodes, and
// bounds on entries and size. Entries outside the three top-level names an
// image has are refused.
func SanitizeImage(src io.Reader, dst io.Writer, lim Limits) error {
	br := bufio.NewReader(src)
	var in io.Reader = br
	if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return fmt.Errorf("the image is damaged: %w", err)
		}
		defer func() { _ = gz.Close() }()
		in = gz
	}
	gw := gzip.NewWriter(dst)
	tw := tar.NewWriter(gw)
	tr := tar.NewReader(in)
	g := newGuard(lim)
	var haveMeta bool
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("the image is not a readable archive: %w", err)
		}
		if unsafePath(h.Name) || (h.Typeflag == tar.TypeLink && unsafePath(h.Linkname)) {
			return fmt.Errorf("the image contains an unsafe path %q", h.Name)
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if name == "." {
			continue
		}
		top, _, _ := strings.Cut(name, "/")
		switch top {
		case "metadata.yaml":
			if name != "metadata.yaml" {
				return fmt.Errorf("the image has an unexpected entry %q", name)
			}
			haveMeta = true
		case "rootfs", "templates":
		default:
			return fmt.Errorf("the image has an unexpected entry %q", name)
		}
		out := *h
		out.Name = name
		if h.Typeflag == tar.TypeLink {
			out.Linkname = path.Clean(strings.TrimPrefix(h.Linkname, "./"))
		}
		keep, err := g.admit(&out)
		if err != nil {
			return err
		}
		if !keep {
			continue
		}
		if err := tw.WriteHeader(&out); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := io.CopyN(tw, tr, h.Size); err != nil {
				return fmt.Errorf("the image is damaged: %w", err)
			}
		}
	}
	if !haveMeta {
		return errors.New("the image has no metadata.yaml")
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gw.Close()
}

// unsafePath reports whether an archive path is absolute or climbs out of its
// root with "..". It looks at the raw text: cleaning first would quietly turn
// "../etc" into something harmless-looking.
func unsafePath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") {
		return true
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}
