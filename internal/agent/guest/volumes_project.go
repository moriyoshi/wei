package guest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The projection of config and secret volumes into the machine (api/volumes.go).
//
// On Linux the layout under the mount point is that of a Kubernetes ConfigMap:
//
//	PATH/..20261223_101500.123456789_ab12cd34/   one directory for each version: the files, mode and owner as asked
//	PATH/..data -> ..20261223_101500.123456789_ab12cd34
//	PATH/key    -> ..data/key                    one symlink for each file
//
// A new version is written whole into a new directory, `..data` is made to point at it with one rename (atomic), the links of new
// keys are added and the links of keys that are gone and the old directory are removed. A reader that resolves `..data` once sees
// one version; one that opens `key` sees the old file or the new one, never a half-written one.
//
// A secret goes on a tmpfs that the agent mounts at PATH, so that nothing reaches the disk and a reboot forgets it. Windows has no
// symlink rename and no RAM-backed folder: there the files are plain files in PATH, a new version is written next to it and swapped
// with two renames (a reader that opens a file in the instant between them tries again), and a secret is protected by an ACL on the
// folder (SYSTEM and Administrators only), which is a weaker guarantee than tmpfs: the files are on the machine's disk.

const (
	dataLink   = "..data"
	dataTmp    = "..data_tmp"
	stateName  = "volumes.json"
	tmpfsLimit = 8 << 20 // 4 MiB of files, the inodes and the version directories during a swap
)

// projectorOps are the system's parts that the projector uses; tests replace them.
type projectorOps struct {
	// mountTmpfs mounts a tmpfs of at most size bytes on an existing directory.
	mountTmpfs func(path string, size int) error
	// isTmpfs says whether path is a mount point of a tmpfs.
	isTmpfs func(path string) bool
	// unmount ends a mount made by mountTmpfs.
	unmount func(path string) error
	// lookup resolves an owner (a user or group name or a number) to ids of the machine.
	lookup func(owner string) (uid, gid int, err error)
	chown  func(path string, uid, gid int) error
	// protect restricts a folder to the machine's administrators (Windows); nil elsewhere.
	protect func(path string) error
	// windows makes the projector write plain files and swap by renames.
	windows bool
	// tmpfs says whether a secret is held on a tmpfs here.
	tmpfs bool
	// root, when set, is a directory the machine's paths are made under instead of the system's own (tests: the fake guest of the
	// scenarios of the fake daemon).
	root string
}

type projRec struct {
	Kind       string `json:"kind"`
	Path       string `json:"path"`
	Version    int64  `json:"version,omitempty"`
	Digest     string `json:"digest"`
	Files      int    `json:"files"`
	Bytes      int    `json:"bytes"`
	Created    bool   `json:"created,omitempty"` // the agent made the mount point (and removes it again when it is empty)
	Mounted    bool   `json:"mounted,omitempty"` // the agent mounted a tmpfs at Path
	Protection string `json:"protection,omitempty"`
}

type projState struct {
	Version int                 `json:"version"`
	Volumes map[string]*projRec `json:"volumes"`
}

// projector holds the projections of one machine.
type projector struct {
	dir string // where volumes.json is kept (the agent's state directory); "" keeps nothing (tests)
	ops projectorOps
	now func() time.Time

	mu sync.Mutex
	st projState
}

func newProjector(stateDir string, ops projectorOps) *projector {
	p := &projector{dir: stateDir, ops: ops, now: time.Now, st: projState{Version: 1, Volumes: map[string]*projRec{}}}
	if stateDir != "" {
		if b, err := os.ReadFile(filepath.Join(stateDir, stateName)); err == nil {
			var st projState
			if json.Unmarshal(b, &st) == nil && st.Volumes != nil {
				p.st = st
			}
		}
	}
	return p
}

// saveLocked writes the record of what is projected where: names, paths and digests, never contents.
func (p *projector) saveLocked() error {
	if p.dir == "" {
		return nil
	}
	b, err := json.MarshalIndent(p.st, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(p.dir, stateName+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(p.dir, stateName))
}

// real is where a path of the machine is on this system.
func (p *projector) real(path string) string {
	if p.ops.root == "" {
		return path
	}
	return filepath.Join(p.ops.root, path)
}

func (p *projector) list() []api.VolumeProjected {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]api.VolumeProjected, 0, len(p.st.Volumes))
	for n, r := range p.st.Volumes {
		out = append(out, r.view(n))
	}
	slices.SortFunc(out, func(a, b api.VolumeProjected) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (r *projRec) view(name string) api.VolumeProjected {
	return api.VolumeProjected{Name: name, Kind: r.Kind, Path: r.Path, Version: r.Version, Digest: r.Digest, Files: r.Files, Bytes: r.Bytes,
		Tmpfs: r.Kind == api.ProjectionSecret && r.Mounted, Protection: r.Protection}
}

// digestOf identifies a projection's files and how they are put.
func digestOf(in api.VolumeProjection) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00", in.Kind, in.Owner, in.Mode)
	files := slices.Clone(in.Files)
	slices.SortFunc(files, func(a, b api.VolumeProjectionFile) int { return strings.Compare(a.Name, b.Name) })
	for _, f := range files {
		fmt.Fprintf(h, "%s\x00%d\x00", f.Name, len(f.Data))
		h.Write(f.Data)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func projBad(format string, a ...any) error {
	return badf(format, a...)
}

// checkMountPath is the agent's own look at a path the host sent (the daemon has judged it too; the machine's agent is not to be
// the one that writes under /etc because a message said so).
func checkMountPath(windows bool, p string) error {
	if windows {
		if len(p) < 4 || p[1] != ':' || p[2] != '\\' || !(p[0] >= 'A' && p[0] <= 'Z' || p[0] >= 'a' && p[0] <= 'z') {
			return projBad("path: %q is not a Windows path such as C:\\ProgramData\\app", p)
		}
		for _, seg := range strings.Split(p[3:], `\`) {
			if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, `<>:"/|?*`) {
				return projBad("path: %q has a segment that is not a folder name", p)
			}
		}
		l := strings.ToLower(p[3:])
		for _, bad := range []string{"windows", "program files", "program files (x86)", "programdata\\wei-agent", "users\\default"} {
			if l == bad || strings.HasPrefix(l, bad+`\`) {
				return projBad("path: %q is under a system folder", p)
			}
		}
		return nil
	}
	if !strings.HasPrefix(p, "/") || filepath.Clean(p) != p || p == "/" {
		return projBad("path: %q is not a plain absolute path", p)
	}
	if isSkillsPath(p) {
		return nil
	}
	for _, d := range []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/libx32", "/proc", "/root", "/run", "/sbin", "/sys", "/usr", "/var/lib", "/var/run"} {
		if p == d || strings.HasPrefix(p, d+"/") {
			return projBad("path: %q is a system directory or under one (%s)", p, d)
		}
	}
	return nil
}

// isSkillsPath says whether p is where the daemon puts one skill of a plugin: /usr/share/wei/skills/<plugin>/<skill>, two plain names below the skills
// folder (.agents/docs/design/plugin-skills.md). It is the one place under /usr that a projection may be; the daemon refuses every other path there.
func isSkillsPath(p string) bool {
	rest, ok := strings.CutPrefix(p, api.SkillsDirUnix+"/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		return false
	}
	for _, s := range parts {
		if s == "" || s[0] == '.' || !skillSegmentRE.MatchString(s) {
			return false
		}
	}
	return true
}

var skillSegmentRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// noSymlinkInPath fails when a component of p that exists is a symlink: a mount point is made by the agent as root, and a link planted
// by somebody in the machine must not send it elsewhere.
func noSymlinkInPath(windows bool, p, root string) error {
	if windows {
		return nil
	}
	cur := "/"
	if root != "" {
		// Under a test's root: the directories above it are the test's own.
		cur = root
		p = strings.TrimPrefix(p, root)
	}
	for _, seg := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return errState{fmt.Sprintf("path: %s is a symbolic link; a volume is mounted on a plain directory", cur)}
		}
	}
	return nil
}

func parseMode(s string, def os.FileMode) os.FileMode {
	if s == "" {
		return def
	}
	n, err := strconv.ParseUint(strings.TrimPrefix(s, "0"), 8, 32)
	if err != nil {
		return def
	}
	return os.FileMode(n) & 0o7777
}

// project makes the machine hold the files of in under name, and says what it holds.
func (p *projector) project(name string, in api.VolumeProjection) (api.VolumeProjected, error) {
	if !api.ValidVolumeName(name) {
		return api.VolumeProjected{}, projBad("volume: %q is not a volume name", name)
	}
	if err := in.Validate(); err != nil {
		return api.VolumeProjected{}, projBad("%v", err)
	}
	if err := checkMountPath(p.ops.windows, in.Path); err != nil {
		return api.VolumeProjected{}, err
	}
	if p.ops.windows && (in.Owner != "" || in.Mode != "") {
		return api.VolumeProjected{}, projBad("owner and mode: a Windows machine takes none (the folder's ACL decides who reads)")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	old := p.st.Volumes[name]
	if old != nil && old.Path != in.Path {
		// The mount point moved: the files at the old one go first.
		if err := p.removeLocked(name); err != nil {
			return api.VolumeProjected{}, err
		}
		old = nil
	}
	for n, r := range p.st.Volumes {
		if n != name && r.Path == in.Path {
			return api.VolumeProjected{}, errState{fmt.Sprintf("path: %s is where volume %s is", in.Path, n)}
		}
	}
	guestPath := in.Path
	in.Path = p.real(guestPath)
	if err := noSymlinkInPath(p.ops.windows, in.Path, p.ops.root); err != nil {
		return api.VolumeProjected{}, err
	}
	digest := digestOf(in)
	rec := old
	if rec == nil {
		rec = &projRec{Kind: in.Kind, Path: guestPath}
	}
	created, err := p.prepareDir(in, rec)
	if err != nil {
		return api.VolumeProjected{}, err
	}
	if created {
		rec.Created = true
	}
	rec.Kind, rec.Version = in.Kind, in.Version
	if in.Kind == api.ProjectionSecret {
		switch {
		case p.ops.windows:
			rec.Protection = "on disk, in a folder that only SYSTEM and the Administrators can open (Windows has no memory-only folder: a copy of the machine's disk holds it)"
		case rec.Mounted:
			rec.Protection = "tmpfs (memory only; nothing reaches the disk, and a reboot forgets it)"
		}
	}
	changed := true
	if old != nil && old.Digest == digest && p.intact(in, digest) {
		changed = false
	} else if err := p.write(in, digest); err != nil {
		if old == nil {
			p.undoPrepare(rec)
		}
		return api.VolumeProjected{}, err
	}
	rec.Digest, rec.Files, rec.Bytes = digest, len(in.Files), totalBytes(in)
	p.st.Volumes[name] = rec
	if err := p.saveLocked(); err != nil {
		return api.VolumeProjected{}, err
	}
	out := rec.view(name)
	out.Changed = changed
	return out, nil
}

func totalBytes(in api.VolumeProjection) int {
	n := 0
	for _, f := range in.Files {
		n += len(f.Data)
	}
	return n
}

// prepareDir makes the mount point ready: a plain directory that is empty or was made by an earlier projection; for a secret on
// Linux, with a tmpfs mounted on it. It says whether it made the directory.
func (p *projector) prepareDir(in api.VolumeProjection, rec *projRec) (created bool, err error) {
	fi, err := os.Lstat(in.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(in.Path), 0o755); err != nil {
			return false, fmt.Errorf("path: the parent of %s can't be made: %w", in.Path, err)
		}
		if err := os.Mkdir(in.Path, 0o755); err != nil {
			return false, fmt.Errorf("path: %w", err)
		}
		created = true
	case err != nil:
		return false, err
	case !fi.IsDir():
		return false, errState{fmt.Sprintf("path: %s exists and is not a directory", in.Path)}
	default:
		if !p.ownedDir(in.Path) {
			return false, errState{fmt.Sprintf("path: %s is a directory that has files of its own; a volume goes on an empty directory", in.Path)}
		}
	}
	if in.Kind == api.ProjectionSecret && p.ops.protect != nil {
		if err := p.ops.protect(in.Path); err != nil {
			if created {
				_ = os.Remove(in.Path)
			}
			return created, fmt.Errorf("the folder of a secret can't be restricted: %w", err)
		}
	}
	if in.Kind == api.ProjectionSecret && p.ops.tmpfs {
		// Also when the record says it is mounted: a reboot forgets the mount and leaves the empty directory.
		if !p.ops.isTmpfs(in.Path) {
			if err := p.ops.mountTmpfs(in.Path, tmpfsLimit); err != nil {
				if created {
					_ = os.Remove(in.Path)
				}
				return created, errCoded{status: 409, code: api.CodeUnsupported, msg: fmt.Sprintf("a secret is kept on a tmpfs and this machine does not let the agent mount one at %s: %v (nothing was written)", in.Path, err)}
			}
		}
		rec.Mounted = true
	}
	return created, nil
}

func (p *projector) undoPrepare(rec *projRec) {
	rp := p.real(rec.Path)
	if rec.Mounted && p.ops.unmount != nil {
		_ = p.ops.unmount(rp)
		rec.Mounted = false
	}
	if rec.Created {
		_ = os.Remove(rp)
	}
}

// ownedDir says whether a directory is empty or holds what a projection made.
func (p *projector) ownedDir(path string) bool {
	if p.ops.windows {
		for _, r := range p.st.Volumes {
			if p.real(r.Path) == path {
				return true
			}
		}
	}
	ents, err := os.ReadDir(path)
	if err != nil {
		return false
	}
	if len(ents) == 0 {
		return true
	}
	if _, err := os.Lstat(filepath.Join(path, dataLink)); err == nil {
		return true
	}
	for _, r := range p.st.Volumes {
		if p.real(r.Path) == path {
			return true
		}
	}
	return false
}

// intact says whether the files of digest are in place as they should be (a reboot may have emptied a tmpfs, or somebody may have
// removed a file).
func (p *projector) intact(in api.VolumeProjection, digest string) bool {
	if p.ops.windows {
		for _, f := range in.Files {
			if b, err := os.ReadFile(filepath.Join(in.Path, f.Name)); err != nil || len(b) != len(f.Data) {
				return false
			}
		}
		return true
	}
	target, err := os.Readlink(filepath.Join(in.Path, dataLink))
	if err != nil || !strings.HasSuffix(target, "_"+digest[:8]) {
		return false
	}
	ents, err := os.ReadDir(filepath.Join(in.Path, target))
	if err != nil || len(ents) != len(in.Files) {
		return false
	}
	for _, f := range in.Files {
		if l, err := os.Readlink(filepath.Join(in.Path, f.Name)); err != nil || l != dataLink+"/"+f.Name {
			return false
		}
	}
	return true
}

// write puts a new version in place.
func (p *projector) write(in api.VolumeProjection, digest string) error {
	if p.ops.windows {
		return p.writeWindows(in)
	}
	mode := parseMode(in.Mode, 0o444)
	if in.Kind == api.ProjectionSecret {
		mode = parseMode(in.Mode, 0o400)
	}
	uid, gid := -1, -1
	if in.Owner != "" {
		u, g, err := p.ops.lookup(in.Owner)
		if err != nil {
			return projBad("owner: %v", err)
		}
		uid, gid = u, g
	}
	ver := ".." + p.now().UTC().Format("20060102_150405.000000000") + "_" + digest[:8]
	verDir := filepath.Join(in.Path, ver)
	if err := os.Mkdir(verDir, 0o755); err != nil {
		return err
	}
	fail := func(err error) error {
		_ = os.RemoveAll(verDir)
		return err
	}
	for _, f := range in.Files {
		fp := filepath.Join(verDir, f.Name)
		w, err := os.OpenFile(fp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fail(err)
		}
		_, err = w.Write(f.Data)
		if err == nil && !p.ops.tmpfs {
			err = w.Sync()
		}
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fail(err)
		}
		if uid >= 0 && p.ops.chown != nil {
			if err := p.ops.chown(fp, uid, gid); err != nil {
				return fail(fmt.Errorf("owner: %w", err))
			}
		}
		if err := os.Chmod(fp, mode); err != nil {
			return fail(err)
		}
	}
	syncDir(verDir)
	// The swap: a link to the new directory, renamed over the one that points at the old.
	tmp := filepath.Join(in.Path, dataTmp)
	_ = os.Remove(tmp)
	if err := os.Symlink(ver, tmp); err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp, filepath.Join(in.Path, dataLink)); err != nil {
		_ = os.Remove(tmp)
		return fail(err)
	}
	syncDir(in.Path)
	// Links of the keys, then the removal of what is no longer in the set and of the directories that nobody points at.
	want := map[string]bool{}
	for _, f := range in.Files {
		want[f.Name] = true
		lp := filepath.Join(in.Path, f.Name)
		if l, err := os.Readlink(lp); err == nil && l == dataLink+"/"+f.Name {
			continue
		}
		_ = os.RemoveAll(lp)
		if err := os.Symlink(dataLink+"/"+f.Name, lp); err != nil {
			return err
		}
	}
	ents, _ := os.ReadDir(in.Path)
	for _, e := range ents {
		n := e.Name()
		switch {
		case n == dataLink:
		case strings.HasPrefix(n, ".."):
			if n != ver {
				_ = os.RemoveAll(filepath.Join(in.Path, n))
			}
		case !want[n]:
			if l, err := os.Readlink(filepath.Join(in.Path, n)); err == nil && strings.HasPrefix(l, dataLink+"/") {
				_ = os.Remove(filepath.Join(in.Path, n))
			}
		}
	}
	return nil
}

// writeWindows swaps the folder's files for the new ones: the files are written in a folder beside it, and the two folders change
// places with two renames.
func (p *projector) writeWindows(in api.VolumeProjection) error {
	next := in.Path + ".new"
	prev := in.Path + ".old"
	_ = os.RemoveAll(next)
	_ = os.RemoveAll(prev)
	if err := os.Mkdir(next, 0o755); err != nil {
		return err
	}
	fail := func(err error) error { _ = os.RemoveAll(next); return err }
	if in.Kind == api.ProjectionSecret && p.ops.protect != nil {
		if err := p.ops.protect(next); err != nil {
			return fail(fmt.Errorf("the folder can't be restricted: %w", err))
		}
	}
	for _, f := range in.Files {
		if err := os.WriteFile(filepath.Join(next, f.Name), f.Data, 0o600); err != nil {
			return fail(err)
		}
	}
	if err := os.Rename(in.Path, prev); err != nil {
		return fail(err)
	}
	if err := os.Rename(next, in.Path); err != nil {
		_ = os.Rename(prev, in.Path)
		return fail(err)
	}
	_ = os.RemoveAll(prev)
	return nil
}

func syncDir(path string) {
	if d, err := os.Open(path); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// remove takes a projection away: the files, the tmpfs, and the mount point when the agent made it. A name it does not hold is no error.
func (p *projector) remove(name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.removeLocked(name)
}

func (p *projector) removeLocked(name string) error {
	rec := p.st.Volumes[name]
	if rec == nil {
		return nil
	}
	rp := p.real(rec.Path)
	if rec.Mounted && p.ops.unmount != nil {
		if err := p.ops.unmount(rp); err != nil {
			return fmt.Errorf("the tmpfs at %s can't be unmounted: %w", rec.Path, err)
		}
		rec.Mounted = false
	}
	// A directory of ours: its entries are the ones the projection made.
	ents, err := os.ReadDir(rp)
	if err == nil {
		for _, e := range ents {
			n := e.Name()
			if strings.HasPrefix(n, "..") {
				_ = os.RemoveAll(filepath.Join(rp, n))
				continue
			}
			if p.ops.windows {
				_ = os.RemoveAll(filepath.Join(rp, n))
				continue
			}
			if l, err := os.Readlink(filepath.Join(rp, n)); err == nil && strings.HasPrefix(l, dataLink+"/") {
				_ = os.Remove(filepath.Join(rp, n))
			}
		}
	}
	if rec.Created {
		_ = os.Remove(rp) // only when empty
		if !p.ops.windows && isSkillsPath(rec.Path) {
			// The plugin's folder, and the skills folder, when nothing else is in them.
			_ = os.Remove(filepath.Dir(rp))
			_ = os.Remove(filepath.Dir(filepath.Dir(rp)))
		}
	}
	delete(p.st.Volumes, name)
	return p.saveLocked()
}
