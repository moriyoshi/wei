// Package winiso looks into a Windows installation ISO without unpacking or
// mounting it: which editions it holds (name, edition ID, languages, version,
// architecture, evaluation or not) and the licence text of an edition.
//
// The disc is read with package udf, and sources/install.wim inside it with
// github.com/Microsoft/go-winio/wim (MIT). A disc that holds install.esd or split
// .swm files, or doesn't hold an install image, is refused with an error of its
// own (ErrESD, ErrSplit, ErrNotWindows).
//
// The file is untrusted. Package udf checks the disc's structures. For the WIM,
// the header, the table of resources and the security block that starts the
// metadata of each image are checked here, before go-winio sees them (the block
// needs the first chunks of the metadata, which are decompressed here with
// go-winio's LZX package), so that no number in the file makes go-winio allocate
// from a count that the data doesn't have. Every call into go-winio is made
// behind a recover, so that a panic in it is an error (ErrDamaged).
//
// What this does not cover, and what to put in a process with a memory limit:
// an allocation that fails in go-winio ends the process with a fatal "out of
// memory" that no recover catches; the number of entries of one directory is
// bounded only by the size of the metadata (at most 256 MiB after decompression:
// a directory of millions of entries takes about a gigabyte); the XML (at most
// 16 MiB) is parsed whole, twice; and time is bounded by the sizes checked here,
// not by a clock.
package winiso

import (
	"crypto/sha1" //nolint:gosec // the WIM names its files by SHA-1; it is checked, not trusted for security
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sort"
	"strings"
	"sync"

	"github.com/Microsoft/go-winio/wim"

	"github.com/moriyoshi/wei/internal/udf"
)

// Errors. The first four have the texts the product shows. Test with errors.Is.
var (
	ErrNotWindows = errors.New("not a Windows installation disc")
	ErrESD        = errors.New("this disc has install.esd, which isn't supported yet")
	ErrSplit      = errors.New("this disc has split install files (install.swm), which isn't supported yet")
	ErrIncomplete = errors.New("the ISO is incomplete")
	// ErrDamaged is for contents that break their format, including a panic in
	// a library that reads them.
	ErrDamaged = errors.New("the ISO is damaged")
	// ErrUnsupported is for a valid disc that uses something we can't read; the
	// message after it names it.
	ErrUnsupported = errors.New("this disc uses something that isn't supported yet")
	// ErrNoLicence is returned when the image has no licence text we can pick.
	ErrNoLicence = errors.New("no licence text found in this edition")
)

const (
	maxLicenceBytes = 1 << 20
	maxDirEntries   = 1 << 17
	maxSearchDirs   = 500
)

// Edition is one image of install.wim.
type Edition struct {
	Index            int    // as in the WIM, from 1
	Name             string // "Windows Server 2025 SERVERSTANDARD"
	DisplayName      string // "Windows Server 2025 Standard Evaluation (Desktop Experience)"
	EditionID        string // "ServerStandardEval"
	InstallationType string // "Server", "Server Core", "Client"
	Languages        []string
	DefaultLanguage  string
	Major, Minor     int
	Build, Revision  int    // Revision is the service pack build, the last part of the version
	Version          string // "10.0.26100.1742"
	Architecture     string // "x64", "x86", "arm64", "arm"
	Evaluation       bool
	systemRoot       string
}

// Disc is an inspected ISO.
type Disc struct {
	Editions []Edition

	tree *wimTree
	imgs []*wim.Image
}

// Inspect reads the editions of the Windows installation disc in r, which is
// size bytes long. It reads a few megabytes of a disc of several gigabytes.
func Inspect(r io.ReaderAt, size int64) (*Disc, error) {
	v, err := udf.Open(r, size)
	if err != nil {
		return nil, mapUDF(err)
	}
	f, err := installImage(v)
	if err != nil {
		return nil, err
	}
	d := &Disc{}
	if err := safely("reading install.wim", func() error { return d.load(f) }); err != nil {
		return nil, err
	}
	return d, nil
}

// mapUDF turns the errors of package udf into ours.
func mapUDF(err error) error {
	switch {
	case errors.Is(err, udf.ErrNotUDF):
		return fmt.Errorf("%w: it has no UDF file system", ErrNotWindows)
	case errors.Is(err, udf.ErrTruncated), errors.Is(err, io.ErrUnexpectedEOF):
		return fmt.Errorf("%w: %w", ErrIncomplete, err)
	case errors.Is(err, udf.ErrCorrupt):
		return fmt.Errorf("%w: %w", ErrDamaged, err)
	case errors.Is(err, udf.ErrUnsupported):
		return fmt.Errorf("%w: %w", ErrUnsupported, err)
	}
	return err
}

func installImage(v *udf.FS) (*udf.File, error) {
	st, err := v.Stat("sources/install.wim")
	switch {
	case err == nil && !st.IsDir:
		f, err := v.Open("sources/install.wim")
		if err != nil {
			return nil, mapUDF(err)
		}
		return f, nil
	case err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, udf.ErrNotDir):
	default:
		return nil, mapUDF(err)
	}
	if st, err := v.Stat("sources/install.esd"); err == nil && !st.IsDir {
		return nil, ErrESD
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, udf.ErrNotDir) {
		return nil, mapUDF(err)
	}
	l, err := v.ReadDir("sources")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, udf.ErrNotDir) {
			return nil, fmt.Errorf("%w: it has no sources folder", ErrNotWindows)
		}
		return nil, mapUDF(err)
	}
	for _, e := range l {
		if n := strings.ToLower(e.Name); !e.IsDir && strings.HasPrefix(n, "install") && strings.HasSuffix(n, ".swm") {
			return nil, ErrSplit
		}
	}
	return nil, fmt.Errorf("%w: sources has no install.wim", ErrNotWindows)
}

// xmlExtra is what go-winio doesn't give us from the WIM's XML.
type xmlExtra struct {
	Images []struct {
		Index       int    `xml:"INDEX,attr"`
		DisplayName string `xml:"DISPLAYNAME"`
	} `xml:"IMAGE"`
}

func (d *Disc) load(f *udf.File) error {
	if err := checkWIM(f, f.Size()); err != nil {
		return err
	}
	rd, err := wim.NewReader(f)
	if err != nil {
		return wimError(err)
	}
	d.tree = &wimTree{r: rd}
	var extra xmlExtra
	// go-winio has parsed the same text, so a failure here only costs the display names.
	_ = xml.Unmarshal([]byte(rd.XMLInfo), &extra)
	display := map[int]string{}
	for _, x := range extra.Images {
		display[x.Index] = x.DisplayName
	}
	for i, img := range rd.Image {
		w := img.Windows
		if w == nil {
			continue
		}
		e := Edition{
			Index: i + 1, Name: img.Name, DisplayName: display[i+1],
			EditionID: w.EditionID, InstallationType: w.InstallationType,
			Languages: append([]string(nil), w.Languages...), DefaultLanguage: w.DefaultLanguage,
			Major: w.Version.Major, Minor: w.Version.Minor, Build: w.Version.Build, Revision: w.Version.SPBuild,
			Architecture: arch(w.Arch), systemRoot: w.SystemRoot,
		}
		e.Version = fmt.Sprintf("%d.%d.%d.%d", e.Major, e.Minor, e.Build, e.Revision)
		e.Evaluation = strings.HasSuffix(strings.ToLower(e.EditionID), "eval") ||
			strings.Contains(strings.ToLower(e.DisplayName), "evaluation")
		d.Editions = append(d.Editions, e)
		d.imgs = append(d.imgs, img)
	}
	if len(d.Editions) == 0 {
		return fmt.Errorf("%w: install.wim holds no Windows image", ErrNotWindows)
	}
	return nil
}

func arch(a byte) string {
	switch a {
	case wim.PROCESSOR_ARCHITECTURE_INTEL:
		return "x86"
	case wim.PROCESSOR_ARCHITECTURE_ARM:
		return "arm"
	case wim.PROCESSOR_ARCHITECTURE_AMD64:
		return "x64"
	case wim.PROCESSOR_ARCHITECTURE_ARM64:
		return "arm64"
	}
	return fmt.Sprintf("unknown(%d)", a)
}

// wimError sorts what go-winio's NewReader says.
func wimError(err error) error {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, udf.ErrTruncated) {
		return fmt.Errorf("%w: %w", ErrIncomplete, err)
	}
	return fmt.Errorf("%w: install.wim: %w", ErrDamaged, err)
}

// Close releases what the reading holds. The disc itself isn't closed.
func (d *Disc) Close() error {
	if d.tree == nil {
		return nil
	}
	return d.tree.close()
}

func (d *Disc) edition(index int) (int, *Edition, error) {
	for i := range d.Editions {
		if d.Editions[i].Index == index {
			return i, &d.Editions[i], nil
		}
	}
	return 0, nil, fmt.Errorf("the disc has no edition %d", index)
}

// Licence returns the licence file of the edition with that index (the RTF as
// it is on the disc, at most 1 MiB) and its path in the image. It checks the
// SHA-1 that the WIM records for the file.
func (d *Disc) Licence(index int) (rtf []byte, path string, err error) {
	i, e, err := d.edition(index)
	if err != nil {
		return nil, "", err
	}
	err = safely("reading the licence", func() error {
		f, p, err := d.findLicence(d.imgs[i], e)
		if err != nil {
			return err
		}
		path = p
		if f.Size > maxLicenceBytes {
			return fmt.Errorf("%w: the licence file is %d bytes", ErrUnsupported, f.Size)
		}
		d.tree.mu.Lock()
		defer d.tree.mu.Unlock()
		rc, err := f.Open()
		if err != nil {
			return wimError(err)
		}
		defer rc.Close()
		rtf, err = io.ReadAll(io.LimitReader(rc, f.Size+1))
		if err != nil {
			return wimError(err)
		}
		if int64(len(rtf)) != f.Size {
			return fmt.Errorf("%w: the licence file is %d bytes, not %d", ErrDamaged, len(rtf), f.Size)
		}
		if f.Hash != (wim.SHA1Hash{}) {
			if sum := sha1.Sum(rtf); sum != f.Hash { //nolint:gosec
				return fmt.Errorf("%w: the licence file does not match its checksum", ErrDamaged)
			}
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return rtf, path, nil
}

// LicenceText is the licence of an edition as plain text.
func (d *Disc) LicenceText(index int) (string, error) {
	rtf, _, err := d.Licence(index)
	if err != nil {
		return "", err
	}
	return RTFToText(rtf)
}

// findLicence looks for Windows/System32/<language>/Licenses/**/license.rtf,
// preferring the folder named like the edition and the image's default language.
func (d *Disc) findLicence(img *wim.Image, e *Edition) (*wim.File, string, error) {
	root, err := d.tree.root(img)
	if err != nil {
		return nil, "", err
	}
	sys, err := d.tree.walk(root, firstNonEmpty(e.systemRoot, "Windows"), "System32")
	if err != nil {
		return nil, "", fmt.Errorf("%w (%v)", ErrNoLicence, err)
	}
	langs := []string{e.DefaultLanguage}
	langs = append(langs, e.Languages...)
	// Other language folders come last: they may hold a licence too.
	if l, err := d.tree.readdir(sys); err == nil {
		var rest []string
		for _, c := range l {
			if c.IsDir() && len(c.Name) <= 12 && strings.Contains(c.Name, "-") {
				rest = append(rest, c.Name)
			}
		}
		sort.Strings(rest)
		langs = append(langs, rest...)
	}
	seen := map[string]bool{}
	for _, lang := range langs {
		if lang == "" || seen[strings.ToLower(lang)] {
			continue
		}
		seen[strings.ToLower(lang)] = true
		lic, err := d.tree.walk(sys, lang, "Licenses")
		if err != nil {
			continue
		}
		if f, p, ok := d.tree.searchLicence(lic, e.EditionID); ok {
			return f, "Windows/System32/" + lang + "/Licenses/" + p, nil
		}
	}
	return nil, "", ErrNoLicence
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// wimTree reads directories of an image through go-winio.
//
// go-winio v0.6.4 keeps one stream per image for reading directories, and in
// Image.readdir it skips forward in that stream when the next directory is
// within 32 KiB, without recording the new position. The next skip then counts
// from the old one, and the entries that follow are read from the wrong place:
// on the Windows Server 2025 evaluation image about one directory in a dozen
// came out as garbage or as a parse error when directories were read in some
// orders. Reader.Close drops that stream and its position, and the next
// readdir starts a new one at the right place, so it is called before every
// directory read.
type wimTree struct {
	mu sync.Mutex
	r  *wim.Reader
}

func (t *wimTree) close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.r.Close()
}

func (t *wimTree) root(img *wim.Image) (f *wim.File, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	_ = t.r.Close()
	f, err = img.Open()
	if err != nil {
		return nil, wimError(err)
	}
	return f, nil
}

func (t *wimTree) readdir(f *wim.File) ([]*wim.File, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	_ = t.r.Close()
	l, err := f.Readdir()
	if err != nil {
		return nil, wimError(err)
	}
	if len(l) > maxDirEntries {
		return nil, fmt.Errorf("%w: a folder of %d entries", ErrUnsupported, len(l))
	}
	return l, nil
}

// child finds an entry of a directory by name, ignoring case.
func (t *wimTree) child(dir *wim.File, name string) (*wim.File, error) {
	l, err := t.readdir(dir)
	if err != nil {
		return nil, err
	}
	for _, c := range l {
		if strings.EqualFold(c.Name, name) {
			return c, nil
		}
	}
	return nil, fs.ErrNotExist
}

func (t *wimTree) walk(from *wim.File, names ...string) (*wim.File, error) {
	cur := from
	for _, n := range names {
		c, err := t.child(cur, n)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		if !c.IsDir() {
			return nil, fmt.Errorf("%s: not a folder", n)
		}
		cur = c
	}
	return cur, nil
}

// searchLicence looks below the Licenses folder, at most three folders deep,
// for license.rtf. A folder named like the edition wins; without one, a single
// licence is taken, and several are not guessed between.
func (t *wimTree) searchLicence(lic *wim.File, editionID string) (*wim.File, string, bool) {
	type hit struct {
		f    *wim.File
		path string
	}
	var hits []hit
	visited := 0
	var rec func(dir *wim.File, path string, depth int)
	rec = func(dir *wim.File, path string, depth int) {
		if visited++; visited > maxSearchDirs {
			return
		}
		l, err := t.readdir(dir)
		if err != nil {
			return
		}
		for _, c := range l {
			switch {
			case c.IsDir() && depth < 3:
				rec(c, path+c.Name+"/", depth+1)
			case !c.IsDir() && strings.EqualFold(c.Name, "license.rtf"):
				hits = append(hits, hit{c, path + c.Name})
			}
		}
	}
	rec(lic, "", 0)
	for _, h := range hits {
		parts := strings.Split(h.path, "/")
		if len(parts) >= 2 && strings.EqualFold(parts[len(parts)-2], editionID) {
			return h.f, h.path, true
		}
	}
	if len(hits) == 1 {
		return hits[0].f, hits[0].path, true
	}
	return nil, "", false
}

// safely runs f and turns a panic into an error. It can't catch a fatal error
// of the runtime, such as running out of memory.
func safely(what string, f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %s went wrong (%v)", ErrDamaged, what, r)
		}
	}()
	return f()
}
