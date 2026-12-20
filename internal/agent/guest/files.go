package guest

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// FileLimits bound what one upload may do to the guest.
type FileLimits struct {
	MaxBytes   int64 // total regular-file data
	MaxEntries int
}

// DefaultFileLimits are applied when the caller sets none.
var DefaultFileLimits = FileLimits{MaxBytes: api.DefaultMaxUpload, MaxEntries: 200_000}

// errBadArchive marks failures caused by the request rather than the guest,
// so the HTTP layer can answer 400.
type errBadArchive struct{ msg string }

func (e errBadArchive) Error() string { return e.msg }

func bad(format string, a ...any) error { return errBadArchive{fmt.Sprintf(format, a...)} }

// Unpack extracts a tar stream according to q, using the identity of the
// current process. Every path inside the archive is confined to the target
// directory with os.Root, so ".." entries and symlinks cannot reach outside.
func Unpack(r io.Reader, q api.FilesQuery, lim FileLimits) (*api.FilesResult, error) {
	if lim.MaxBytes <= 0 {
		lim.MaxBytes = DefaultFileLimits.MaxBytes
	}
	if lim.MaxEntries <= 0 {
		lim.MaxEntries = DefaultFileLimits.MaxEntries
	}
	if !destIsAbs(q.Dest) || strings.ContainsRune(q.Dest, 0) {
		return nil, bad("destination must be an absolute path")
	}
	slash := destEndsInSep(q.Dest)
	dest := filepath.Clean(q.Dest)
	u := &unpacker{tr: tar.NewReader(r), lim: lim, res: &api.FilesResult{}}
	switch q.Kind {
	case api.KindFile:
		return u.file(dest, slash)
	case api.KindDir:
		return u.dir(dest, slash, q.Contents)
	}
	return nil, bad("kind must be %q or %q", api.KindFile, api.KindDir)
}

type unpacker struct {
	tr      *tar.Reader
	lim     FileLimits
	res     *api.FilesResult
	entries int
}

func (u *unpacker) next() (*tar.Header, error) {
	for {
		h, err := u.tr.Next()
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		u.entries++
		if u.entries > u.lim.MaxEntries {
			return nil, bad("archive has more than %d entries", u.lim.MaxEntries)
		}
		return h, nil
	}
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// mustBeDir refuses, naming the path, a directory that an upload is to go into
// when something else is there: a file that an earlier run left (it is not
// removed: it may be someone's). The error is the request's, not the guest's.
func mustBeDir(p string) error {
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return bad("%s exists and is a file, not a directory: remove it or choose another destination", p)
	}
	return nil
}

func (u *unpacker) file(dest string, slash bool) (*api.FilesResult, error) {
	h, err := u.next()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, bad("archive is empty")
		}
		return nil, bad("read archive: %v", err)
	}
	if h.Typeflag != tar.TypeReg {
		return nil, bad("archive entry %q is not a regular file", h.Name)
	}
	name := path.Base(path.Clean("/" + h.Name))
	if name == "/" || name == "." || name == ".." {
		return nil, bad("archive entry has no file name")
	}
	dir, base := filepath.Dir(dest), filepath.Base(dest)
	if slash || isDir(dest) {
		dir, base = dest, name
	}
	if err := mustBeDir(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if err := u.writeRegular(root, base, h); err != nil {
		return nil, err
	}
	// Anything after the file means the supervisor and agent disagree about
	// what was sent; refuse rather than silently drop it.
	if _, err := u.tr.Next(); !errors.Is(err, io.EOF) {
		_ = root.Remove(base)
		return nil, bad("archive for a single file has more than one entry")
	}
	u.res.Dest = filepath.Join(dir, base)
	return u.res, nil
}

func (u *unpacker) writeRegular(root *os.Root, rel string, h *tar.Header) error {
	if h.Size < 0 || u.res.Bytes+h.Size > u.lim.MaxBytes {
		return bad("upload exceeds the limit of %d bytes", u.lim.MaxBytes)
	}
	if st, err := root.Lstat(rel); err == nil && st.IsDir() {
		return bad("%s exists and is a directory", rel)
	}
	tmp := path.Join(path.Dir(rel), ".wei-"+strconv.FormatInt(time.Now().UnixNano(), 36)+".tmp")
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			_ = root.Remove(tmp)
		}
	}()
	n, err := io.Copy(f, u.tr)
	if err != nil {
		return bad("read %s: %v", h.Name, err)
	}
	u.res.Bytes += n
	mode := os.FileMode(h.Mode) & 0o777 // setuid, setgid and sticky are never honoured
	if mode == 0 {
		mode = 0o644
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if !h.ModTime.IsZero() {
		_ = root.Chtimes(tmp, h.ModTime, h.ModTime)
	}
	if err := root.Rename(tmp, rel); err != nil {
		return err
	}
	ok = true
	u.res.Files++
	return nil
}

type dirMode struct {
	rel  string
	mode os.FileMode
	mt   time.Time
}

func (u *unpacker) dir(dest string, slash, contents bool) (*api.FilesResult, error) {
	existed := isDir(dest)
	strip := false
	switch {
	case contents:
	case existed || slash:
		// into an existing directory: the archive's own top directory is kept
	default:
		strip = true // dest takes the place of the archive's top directory
	}
	if err := mustBeDir(dest); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	u.res.Dest = dest

	var dirs []dirMode
	top := ""
	for {
		h, err := u.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if errors.As(err, new(errBadArchive)) {
				return nil, err
			}
			return nil, bad("read archive: %v", err)
		}
		rel, err := cleanEntry(h.Name)
		if err != nil {
			return nil, err
		}
		if strip {
			first, rest, _ := strings.Cut(rel, "/")
			if first == "." {
				return nil, bad("archive entry %q has no top-level directory", h.Name)
			}
			if top == "" {
				top = first
			} else if first != top {
				return nil, bad("archive has more than one top-level entry (%q and %q)", top, first)
			}
			if rest == "" {
				if h.Typeflag != tar.TypeDir {
					return nil, bad("archive's top-level entry %q must be a directory", first)
				}
				rest = "."
			}
			rel = rest
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if rel != "." {
				if st, err := root.Lstat(rel); err == nil && !st.IsDir() {
					return nil, bad("%s exists and is not a directory", rel)
				}
				if err := root.MkdirAll(rel, 0o755); err != nil {
					return nil, err
				}
				u.res.Dirs++
			}
			// Modes are applied last: a read-only directory would otherwise
			// block the files that go into it.
			if rel != "." || !existed {
				dirs = append(dirs, dirMode{rel, os.FileMode(h.Mode) & 0o777, h.ModTime})
			}
		case tar.TypeReg:
			if rel == "." {
				return nil, bad("archive entry %q is a file at the top level", h.Name)
			}
			if err := root.MkdirAll(path.Dir(rel), 0o755); err != nil {
				return nil, err
			}
			if err := u.writeRegular(root, rel, h); err != nil {
				return nil, err
			}
		case tar.TypeSymlink:
			if !symlinksAllowed {
				return nil, bad("entry %q is a symbolic link, which this system does not accept", h.Name)
			}
			if rel == "." {
				return nil, bad("symlink at the top level")
			}
			if err := checkSymlink(rel, h.Linkname); err != nil {
				return nil, err
			}
			if err := root.MkdirAll(path.Dir(rel), 0o755); err != nil {
				return nil, err
			}
			if st, err := root.Lstat(rel); err == nil {
				if st.IsDir() {
					return nil, bad("%s exists and is a directory", rel)
				}
				_ = root.Remove(rel)
			}
			if err := root.Symlink(h.Linkname, rel); err != nil {
				return nil, err
			}
			u.res.Files++
		default:
			return nil, bad("entry %q has an unsupported type (only files, directories and symlinks are accepted)", h.Name)
		}
	}
	if strip && top == "" {
		return nil, bad("archive is empty")
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if d.mode != 0 {
			_ = root.Chmod(d.rel, d.mode)
		}
		if !d.mt.IsZero() {
			_ = root.Chtimes(d.rel, d.mt, d.mt)
		}
	}
	return u.res, nil
}

// cleanEntry turns an archive name into a relative, normalised path or
// refuses it. Names that need ".." or an absolute root to mean anything are
// never legitimate output of the supervisor's packer.
func cleanEntry(name string) (string, error) {
	if name == "" || len(name) > 4096 || strings.ContainsRune(name, 0) {
		return "", bad("invalid entry name")
	}
	if strings.HasPrefix(name, "/") {
		return "", bad("entry %q is an absolute path", name)
	}
	for _, c := range strings.Split(name, "/") {
		if c == ".." {
			return "", bad("entry %q contains '..'", name)
		}
	}
	c := path.Clean(name)
	if c == "" {
		c = "."
	}
	if err := entryNameOK(c); err != nil {
		return "", err
	}
	return c, nil
}

// checkSymlink accepts only relative links that stay inside the extraction
// directory when resolved from the link's own location.
func checkSymlink(rel, target string) error {
	if target == "" || strings.ContainsRune(target, 0) {
		return bad("symlink %q has an empty or invalid target", rel)
	}
	if strings.HasPrefix(target, "/") {
		return bad("symlink %q points to the absolute path %q", rel, target)
	}
	r := path.Join(path.Dir(rel), target)
	if r == ".." || strings.HasPrefix(r, "../") {
		return bad("symlink %q points outside the destination", rel)
	}
	return nil
}

type limitedBuffer struct {
	bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// UnpackMain is the `unpack-files` helper. The agent re-executes itself with
// the target user's credentials so the kernel, not agent code, decides what
// that user may write.
func UnpackMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("unpack-files", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dest := flags.String("dest", "", "")
	kind := flags.String("kind", "", "")
	contents := flags.Bool("contents", false, "")
	maxBytes := flags.Int64("max-bytes", 0, "")
	maxEntries := flags.Int("max-entries", 0, "")
	if err := flags.Parse(args); err != nil {
		return 1
	}
	setFileUmask()
	res, err := Unpack(stdin, api.FilesQuery{Dest: *dest, Kind: *kind, Contents: *contents},
		FileLimits{MaxBytes: *maxBytes, MaxEntries: *maxEntries})
	if err != nil {
		fmt.Fprintln(stderr, err)
		if errors.As(err, new(errBadArchive)) || errors.Is(err, fs.ErrPermission) {
			return 2
		}
		return 1
	}
	_ = json.NewEncoder(stdout).Encode(res)
	return 0
}
