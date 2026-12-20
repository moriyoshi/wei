package vagrantcli

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// archive is a tar file on disk with the ID the daemon will give it.
type archive struct {
	Path string // temporary file
	ID   string // SHA-256 of the content
	Size int64
	// Entries is how many top-level entries it has.
	Entries int
}

func (a *archive) remove() {
	if a != nil && a.Path != "" {
		os.Remove(a.Path)
	}
}

// buildArchive packs a file or folder for the daemon. A file becomes one
// entry. A folder becomes a tree under its own name; with contents (the source
// ended in a slash) the tree is its contents, which the daemon unpacks into the
// destination. Ownership isn't recorded: the agent gives the files to the SSH
// user.
func buildArchive(src string, contents bool) (*archive, error) {
	st, err := os.Stat(src)
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp("", "wei-upload-*.tar")
	if err != nil {
		return nil, err
	}
	a := &archive{Path: f.Name()}
	fail := func(err error) (*archive, error) {
		f.Close()
		a.remove()
		return nil, err
	}
	h := sha256.New()
	tw := tar.NewWriter(io.MultiWriter(f, h))
	top := map[string]bool{}
	add := func(rel string, path string, info fs.FileInfo) error {
		name := filepath.ToSlash(rel)
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			hdr, err = tar.FileInfoHeader(info, target)
			if err != nil {
				return err
			}
		} else if !info.Mode().IsRegular() && !info.IsDir() {
			return fmt.Errorf("%s is neither a file, a folder nor a link, and can't be uploaded", path)
		}
		hdr.Name = name
		if info.IsDir() {
			hdr.Name += "/"
		}
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		hdr.Mode &= 0o777
		hdr.ModTime = info.ModTime().UTC().Truncate(0)
		hdr.AccessTime, hdr.ChangeTime = hdr.ModTime, hdr.ModTime
		hdr.Format = tar.FormatPAX
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			in, err := os.Open(path)
			if err != nil {
				return err
			}
			defer in.Close()
			if _, err := io.Copy(tw, in); err != nil {
				return err
			}
		}
		top[strings.SplitN(name, "/", 2)[0]] = true
		return nil
	}
	switch {
	case !st.IsDir():
		if err := add(filepath.Base(src), src, st); err != nil {
			return fail(err)
		}
	default:
		root := src
		prefix := filepath.Base(filepath.Clean(src))
		if contents {
			prefix = ""
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, rerr := filepath.Rel(root, path)
			if rerr != nil {
				return rerr
			}
			if rel == "." {
				if contents {
					return nil
				}
				rel = ""
			}
			info, ierr := d.Info()
			if ierr != nil {
				return ierr
			}
			return add(filepath.Join(prefix, rel), path, info)
		})
		if err != nil {
			return fail(err)
		}
	}
	if err := tw.Close(); err != nil {
		return fail(err)
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		return fail(err)
	}
	a.ID, a.Size, a.Entries = hex.EncodeToString(h.Sum(nil)), size, len(top)
	return a, nil
}
