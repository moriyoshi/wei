package manifest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/pkgfile"
)

// PackOptions say what `wei plugin pack` makes a package of.
type PackOptions struct {
	// Dir holds plugin.yaml (its `images` entry for Arch is filled in by the pack) and, optionally, README, README.md or README.txt.
	Dir string
	// Rootfs is the folder that becomes the image's root file system ("" is <Dir>/rootfs).
	Rootfs string
	// Arch is the image's architecture (amd64 or arm64).
	Arch string
	// Policy is what the package is checked against after it is made (the defaults when zero).
	Policy ThirdParty
	// Program is what the image is rewritten with in the check (the pack does not run it; "" uses a stand-in).
	Program []byte
}

// Packed is what Pack made.
type Packed struct {
	Digest string
	Size   int64
	Parsed *Parsed
}

// Pack writes a package of a folder: the rootfs becomes `images/<arch>.tar.gz` (the entries' owners are root's and their mode bits are kept; the
// daemon rewrites the image anyway), the manifest's `images.<arch>` gets its file and digest, and the result is checked with the rules the daemon
// applies to it at staging (the manifest and the table of what a third party may ask, the image through the rewrite), so that a package that is
// made is a package that stages. The output is deterministic: the same folder makes the same bytes.
func Pack(o PackOptions, out io.Writer) (*Packed, error) {
	if o.Arch == "" {
		o.Arch = hostArch()
	}
	if o.Arch != "amd64" && o.Arch != "arm64" {
		return nil, fmt.Errorf("architecture %q: only amd64 and arm64 are supported", o.Arch)
	}
	if o.Rootfs == "" {
		o.Rootfs = filepath.Join(o.Dir, "rootfs")
	}
	raw, err := os.ReadFile(filepath.Join(o.Dir, pkgfile.ManifestFile))
	if err != nil {
		return nil, err
	}
	if len(raw) > pkgfile.MaxManifestBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", pkgfile.ManifestFile, pkgfile.MaxManifestBytes)
	}
	if _, err := DecodeDoc(raw); err != nil {
		return nil, err
	}
	image, err := packRootfs(o.Rootfs, o.Arch)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(image)
	digest := hex.EncodeToString(sum[:])
	manifest, err := SetImage(raw, o.Arch, pkgfile.ImagePath(o.Arch), digest)
	if err != nil {
		return nil, err
	}
	var readme []byte
	var readmeName string
	for _, n := range []string{"README", "README.md", "README.txt"} {
		if b, err := os.ReadFile(filepath.Join(o.Dir, n)); err == nil {
			readme, readmeName = b, n
			break
		}
	}
	skills, err := readSkillsDir(filepath.Join(o.Dir, SkillsDir))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	put := func(name string, b []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg, ModTime: packEpoch}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	if err := put(pkgfile.ManifestFile, manifest); err != nil {
		return nil, err
	}
	if readmeName != "" {
		if err := put(readmeName, readme); err != nil {
			return nil, err
		}
	}
	for _, sk := range slices.Sorted(mapKeysOf(skills)) {
		for _, f := range slices.Sorted(mapKeysOf(skills[sk])) {
			if err := put(SkillsDir+"/"+sk+"/"+f, skills[sk][f]); err != nil {
				return nil, err
			}
		}
	}
	if err := put(pkgfile.ImagePath(o.Arch), image); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	pk := buf.Bytes()
	// The check: what the daemon would do with this package.
	p, err := checkPackage(pk, o)
	if err != nil {
		return nil, err
	}
	psum := sha256.Sum256(pk)
	if _, err := out.Write(pk); err != nil {
		return nil, err
	}
	return &Packed{Digest: hex.EncodeToString(psum[:]), Size: int64(len(pk)), Parsed: p}, nil
}

var packEpoch = time.Unix(1767225600, 0).UTC()

// checkPackage reads the package the way the daemon does at staging, as far as it can without the daemon's policy of the host: the reader, the
// manifest against the table, and the image through the rewrite to nowhere.
func checkPackage(pk []byte, o PackOptions) (*Parsed, error) {
	c, err := pkgfile.Scan(bytes.NewReader(pk), pkgfile.Limits{})
	if err != nil {
		return nil, err
	}
	p, err := ParseManifest(c.Manifest, ParseOptions{Arch: o.Arch, Policy: o.Policy, Reserved: Reserved(nil), Skills: c.Skills})
	if err != nil {
		return nil, err
	}
	open := func() (io.ReadCloser, error) {
		return pkgfile.OpenImage(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(pk)), nil }, o.Arch, pkgfile.Limits{})
	}
	prog := o.Program
	if prog == nil {
		prog = []byte("pack check")
	}
	ro := pkgfile.RewriteOptions{Arch: o.Arch, Plugin: p.Manifest.Name, PackageDigest: strings.Repeat("0", 64), IDMapSize: IDMapSize, UID: PluginUID, GID: PluginUID, Program: prog,
		MaxBytes: int64(o.Policy.Defaults().MaxImageMiB) << 20, MaxEntries: o.Policy.Defaults().MaxImageEntries}
	for _, v := range p.Manifest.Volumes {
		ro.VolumePaths = append(ro.VolumePaths, v.Path)
	}
	if err := pkgfile.RewriteImage(open, io.Discard, ro); err != nil {
		return nil, err
	}
	return p, nil
}

// SetImage sets images.<arch> in the manifest text (YAML or JSON) and writes it as YAML. Comments of the author's file do not survive: the manifest
// in a package is data, and is written by the tool.
func SetImage(raw []byte, arch, file, digest string) ([]byte, error) {
	var m map[string]any
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", pkgfile.ManifestFile, err)
	}
	if m == nil {
		return nil, fmt.Errorf("%s is empty", pkgfile.ManifestFile)
	}
	imgs, _ := m["images"].(map[string]any)
	if imgs == nil {
		imgs = map[string]any{}
	}
	imgs[arch] = map[string]any{"file": file, "sha256": digest}
	m["images"] = imgs
	return yaml.Marshal(m)
}

// packRootfs makes the image of a folder: `metadata.yaml` and `rootfs/...`, a gzip'd tar. Symbolic links are kept as links, hard links become
// copies, special files are refused (the daemon's rewrite drops them, and a pack that silently drops is a pack that surprises).
func packRootfs(dir, arch string) ([]byte, error) {
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("%s is not a folder", dir)
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	zw.ModTime = time.Time{}
	tw := tar.NewWriter(zw)
	meta := []byte("architecture: " + map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[arch] + "\ncreation_date: 1767225600\nproperties:\n  os: plugin\n  release: \"1\"\n")
	if err := tw.WriteHeader(&tar.Header{Name: "metadata.yaml", Mode: 0o644, Size: int64(len(meta)), Typeflag: tar.TypeReg, ModTime: packEpoch}); err != nil {
		return nil, err
	}
	if _, err := tw.Write(meta); err != nil {
		return nil, err
	}
	var paths []string
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		paths = append(paths, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	for _, p := range paths {
		rel, _ := filepath.Rel(dir, p)
		name := "rootfs"
		if rel != "." {
			name += "/" + filepath.ToSlash(rel)
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		h := &tar.Header{Name: name, Mode: int64(fi.Mode().Perm()), ModTime: packEpoch}
		if fi.Mode()&os.ModeSetuid != 0 || fi.Mode()&os.ModeSetgid != 0 {
			return nil, fmt.Errorf("%s has a setuid or setgid bit: a plugin runs with no_new_privs, and the daemon takes the bits off", rel)
		}
		switch {
		case fi.IsDir():
			h.Typeflag, h.Name = tar.TypeDir, name+"/"
			if rel == "." {
				h.Name = "rootfs/"
			}
		case fi.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return nil, err
			}
			h.Typeflag, h.Linkname, h.Mode = tar.TypeSymlink, target, 0o777
		case fi.Mode().IsRegular():
			h.Typeflag, h.Size = tar.TypeReg, fi.Size()
		default:
			return nil, fmt.Errorf("%s is not a file, folder or link (%s)", rel, fi.Mode().Type())
		}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg {
			f, err := os.Open(p)
			if err != nil {
				return nil, err
			}
			_, err = io.Copy(tw, f)
			_ = f.Close()
			if err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Inspect reads a package file without a daemon and returns what the daemon would show for it: the manifest, the review, the digest. It checks the
// reader's rules and the manifest; it does not read the image beyond its digest (the daemon's rewrite does that when the package is staged).
func Inspect(r io.Reader, pol ThirdParty) (*Inspected, error) {
	h := sha256.New()
	c, err := pkgfile.Scan(io.TeeReader(r, h), pkgfile.Limits{})
	if err != nil {
		return nil, err
	}
	// Scan stops at the end of the archive; the rest of the stream (padding) is part of the file.
	_, _ = io.Copy(h, r)
	p, err := ParseManifest(c.Manifest, ParseOptions{Arch: hostArch(), Policy: pol, Reserved: Reserved(nil), Skills: c.Skills})
	if err != nil {
		return nil, err
	}
	signer, err := VerifySignature(c)
	if err != nil {
		return nil, err
	}
	return &Inspected{Digest: hex.EncodeToString(h.Sum(nil)), Parsed: p, Readme: CleanReadme(c.Readme), Signer: signer, Skills: c.Skills}, nil
}

// Inspected is what Inspect found.
type Inspected struct {
	Digest string
	Parsed *Parsed
	Readme string
	// Signer is the key that signed the package, when it carries a signature that verifies (nil otherwise). Whether the key is trusted is the daemon's
	// trust list's to say; a command with no daemon can only say whose key it is.
	Signer *Signer
	// Skills is the text of the package's skills (skill, file, bytes), which the manifest lists and the review shows.
	Skills SkillTree
}

// ReviewOf is the review of an inspected package, with the sentence about the disk as it is when the pool is unknown (not enforced).
func (i *Inspected) ReviewOf(diskEnforced bool) api.PluginReview {
	return i.Parsed.Manifest.Review(diskEnforced, "")
}

func hostArch() string { return runtime.GOARCH }

// readSkillsDir reads <dir>/<skill>/<file> of a package's folder: regular files only (a link or a folder in a skill is an error, as it is in a package),
// each file of at most the size a skill's file has. A missing folder is no skills. The names and the text are judged when the package is checked.
func readSkillsDir(dir string) (SkillTree, error) {
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	tree := SkillTree{}
	for _, e := range ents {
		if !e.IsDir() {
			return nil, fmt.Errorf("%s/%s is not a folder: %s holds one folder for each skill", SkillsDir, e.Name(), SkillsDir)
		}
		files, err := os.ReadDir(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		tree[e.Name()] = map[string][]byte{}
		for _, f := range files {
			fp := filepath.Join(dir, e.Name(), f.Name())
			fi, err := os.Lstat(fp)
			if err != nil {
				return nil, err
			}
			if !fi.Mode().IsRegular() {
				return nil, fmt.Errorf("%s/%s/%s is not a regular file (a skill is a flat folder of text files)", SkillsDir, e.Name(), f.Name())
			}
			if fi.Mode().Perm()&0o111 != 0 {
				return nil, fmt.Errorf("%s/%s/%s has an execute bit: a skill is text, and nothing in it is run", SkillsDir, e.Name(), f.Name())
			}
			if fi.Size() > MaxSkillFileBytes {
				return nil, fmt.Errorf("%s/%s/%s is larger than %d bytes", SkillsDir, e.Name(), f.Name(), MaxSkillFileBytes)
			}
			b, err := os.ReadFile(fp)
			if err != nil {
				return nil, err
			}
			tree[e.Name()][f.Name()] = b
		}
	}
	return tree, nil
}
