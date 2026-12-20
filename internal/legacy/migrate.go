package legacy

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Moving what an install of the name before wei left on the host.
//
// It is done once, by the package's postinst through `weid migrate`, and not
// by the daemon at its start, for these reasons: it must happen while the
// units are stopped (the package manager has just stopped the old ones and
// has not started the new ones), it moves the state of three programs (the
// daemon, the log store and the Tailscale host program) of which the daemon
// is only one, and it is easier to test and to repeat as a command than as a
// side effect of a start. The daemon still looks (CheckState) and refuses to
// start while old state sits unmoved, so nothing ever runs on an empty state
// directory beside a full old one.

// DirMove is one directory the migration moves.
type DirMove struct{ From, To string }

// Moves lists the state directories. Storage directories of the WSL image
// (StorageStateDir and the btrfs image beside it) are not here: an Incus
// storage pool records its path, so those keep their names (see
// .agents/docs/packaging.md).
func Moves() []DirMove {
	return []DirMove{
		{StateDir, "/var/lib/wei"},
		{LogsStateDir, "/var/lib/wei-logd"},
		{TailscaleStateDir, "/var/lib/wei-tailscale"},
	}
}

// Report says what Migrate did, one line for each thing, for the package's
// output.
type Report struct{ Lines []string }

func (r *Report) addf(format string, args ...any) {
	r.Lines = append(r.Lines, fmt.Sprintf(format, args...))
}

// ConflictError is returned when old and new state both hold data: nothing is
// moved then, and a person has to decide.
type ConflictError struct{ From, To string }

func (e *ConflictError) Error() string {
	return fmt.Sprintf("both %s and %s hold data: not moving one over the other. Keep the one you want and remove or move the other, then run `weid migrate` again", e.From, e.To)
}

// Migrate moves the state of the old name under root ("" is the real
// filesystem). It is safe to run again: a move that was done is not repeated,
// and nothing is moved over existing data. The first error stops the rest of
// that step, and the others still run, so one refusal does not leave the
// other programs without their state; every error is returned, joined.
func Migrate(root string) (Report, error) {
	var rep Report
	var errs []error
	for _, m := range Moves() {
		if err := moveDir(root, m, &rep); err != nil {
			errs = append(errs, err)
		}
	}
	if err := moveConfig(root, &rep); err != nil {
		errs = append(errs, err)
	}
	return rep, errors.Join(errs...)
}

func under(root, p string) string { return filepath.Join(root, p) }

// hasData reports whether dir exists and holds anything.
func hasData(dir string) (exists, data bool, err error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	return true, len(ents) > 0, nil
}

func moveDir(root string, m DirMove, rep *Report) error {
	from, to := under(root, m.From), under(root, m.To)
	if st, err := os.Lstat(from); err != nil || st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
		return nil // nothing old (or not a plain directory: not ours to move)
	}
	_, fromData, err := hasData(from)
	if err != nil {
		return err
	}
	toExists, toData, err := hasData(to)
	if err != nil {
		return err
	}
	switch {
	case toData && fromData:
		return &ConflictError{From: m.From, To: m.To}
	case toData:
		// The old directory is empty: only a leftover.
		_ = os.Remove(from)
		return nil
	case toExists:
		if err := os.Remove(to); err != nil { // an empty directory (a unit made it): make room
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return fmt.Errorf("move %s to %s: %w (they must be on the same filesystem)", m.From, m.To, err)
	}
	rep.addf("moved %s to %s", m.From, m.To)
	return nil
}

// nameInText is how an old name is rewritten inside a file that moves with the
// settings: paths and unit names, which are all that settings files hold.
var textReplacer = strings.NewReplacer(
	"/etc/incus-provision", "/etc/wei",
	"/var/lib/incus-provision-logd", "/var/lib/wei-logd",
	"/var/lib/incus-provision-tailscale", "/var/lib/wei-tailscale",
	"/var/lib/incus-provision", "/var/lib/wei",
	"/run/incus-provision-logd", "/run/wei-logd",
	"/run/incus-provision-tailscale", "/run/wei-tailscale",
	"/run/incus-provision", "/run/wei",
	"/usr/lib/incus-provision", "/usr/lib/wei",
	"/usr/libexec/incus-provision", "/usr/libexec/wei",
	"/usr/share/doc/incus-provision", "/usr/share/doc/wei",
	"incus-provision-tailscale", "wei-tailscale",
	"incus-provision-logd", "wei-logd",
	"incus-provisiond", "weid",
	"incus-provision", "wei",
)

// Rewrite returns settings text with the old name's paths and names replaced.
func Rewrite(text string) string { return textReplacer.Replace(text) }

// settingsFiles are the files of the old settings directory that the package
// ships under the new one. A file whose lines are all comments or blank (an
// unedited default) is not copied over the new package's own.
var settingsFiles = map[string]bool{"config.yaml": true, "tailscale.env": true, "logd.env": true}

func isDefault(b []byte) bool {
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" && !strings.HasPrefix(l, "#") {
			return false
		}
	}
	return true
}

// moveConfig moves /etc/incus-provision/* to /etc/wei. A settings file that
// the person edited is carried over with the old name's paths rewritten (so
// that /run/incus-provision-logd/logd.sock in it becomes /run/wei-logd/...);
// one that is still the default is left to the new package. Anything else
// (the Tailscale auth key, the WSL image's storage and firmware settings,
// which are read by units that keep their old names) moves as it is, unless
// the new directory has a file of that name.
func moveConfig(root string, rep *Report) error {
	from, to := under(root, ConfigDir), under(root, "/etc/wei")
	ents, err := os.ReadDir(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		src, dst := filepath.Join(from, e.Name()), filepath.Join(to, e.Name())
		st, err := os.Lstat(src)
		if err != nil || !st.Mode().IsRegular() {
			continue // a directory or a link: left where it is
		}
		if e.Name() == "storage.conf" || e.Name() == "firmware.conf" {
			continue // read by the WSL image's units under their old names
		}
		body, err := os.ReadFile(src)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		_, dstErr := os.Lstat(dst)
		dstExists := dstErr == nil
		switch {
		case settingsFiles[e.Name()] && isDefault(body):
			// Nothing of the person's: the new package's default stands, and the old copy is not needed.
			_ = os.Remove(src)
		case dstExists && settingsFiles[e.Name()]:
			// The package's default is there and the old one was edited: the edit wins. Written
			// through a temporary file so a stop in the middle leaves one of the two whole.
			if err := writeAtomic(dst, []byte(Rewrite(string(body))), st.Mode().Perm()); err != nil {
				errs = append(errs, err)
				continue
			}
			_ = os.Remove(src)
			rep.addf("carried over your settings in %s/%s (with the old name's paths rewritten)", ConfigDir, e.Name())
		case dstExists:
			errs = append(errs, &ConflictError{From: filepath.Join(ConfigDir, e.Name()), To: filepath.Join("/etc/wei", e.Name())})
		default:
			data := body
			if settingsFiles[e.Name()] {
				data = []byte(Rewrite(string(body)))
			}
			if err := writeAtomic(dst, data, st.Mode().Perm()); err != nil {
				errs = append(errs, err)
				continue
			}
			_ = os.Remove(src)
			rep.addf("moved %s/%s to /etc/wei/%s", ConfigDir, e.Name(), e.Name())
		}
	}
	_ = os.Remove(from) // only when empty
	return errors.Join(errs...)
}

func writeAtomic(path string, data []byte, perm fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".migrate-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, bytes.NewReader(data)); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// CheckState returns an error when state of the old name is still where it was
// (it holds data), for the daemon to refuse to start on: running on a new,
// empty state directory beside a full old one would look like data loss.
func CheckState(root string) error {
	_, data, err := hasData(under(root, StateDir))
	if err != nil {
		return nil // unreadable is not something to refuse on
	}
	if data {
		return fmt.Errorf("%s still holds the state of this program under its old name (incus-provision): run `weid migrate` (the package does it when it is installed or upgraded) and start again", StateDir)
	}
	return nil
}
