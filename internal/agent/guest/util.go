package guest

import (
	"os"
	"path/filepath"
)

// writeFileAtomic replaces path with data via a temporary file in the same
// directory, so readers never see a partial file. Files that cannot be
// renamed over (bind mounts such as /etc/hosts in some container runtimes)
// are rewritten in place instead.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if st, err := os.Stat(path); err == nil {
		keepOwner(tmp, st)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		if renameInPlace(err) {
			return os.WriteFile(path, data, mode)
		}
		return err
	}
	ok = true
	return nil
}
