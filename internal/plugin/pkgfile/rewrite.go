package pkgfile

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
)

// RewriteImage reads a publisher's image (a unified Incus image: a tar, optionally gzipped, with metadata.yaml, rootfs/ and maybe templates/)
// and writes the image Incus is given, which is a different one: it keeps the root file system's files and nothing else of the publisher's
// word. It is a sibling of box.SanitizeImage and not a change to it: a box wants an image kept as it is, and a plugin's image is a stranger's.
//
// What Incus's own unpack does with a hostile tar was measured (T0, .agents/docs/design/third-party-plugins.md, "Measured in T0", 4): it keeps
// file capabilities and every other extended attribute, setuid bits, the owners it is given, templates (a `templates` section of metadata.yaml
// has Incus render files into the container at its start), the image's own metadata.yaml, symlinks anywhere and a hard link to metadata.yaml,
// and one owner outside the id map fails the whole unpack. So this function:
//
//   - writes its own metadata.yaml (never a byte of the publisher's) and drops templates/;
//   - drops every extended attribute and every time but the modification time, and keeps the permission bits and the sticky bit only: a setuid
//     or setgid bit is taken off (T1b: the plugin runs with no_new_privs, which makes one harmless, but a bit the image never had is one thing
//     less to rely on, and `wei plugin pack` already says the daemon takes them off);
//   - refuses an owner outside the id map, naming the path;
//   - refuses names that are absolute or have "..", a second entry for one path, an entry behind a symlink the image made, a hard link
//     that is not to a regular file of the root file system, a symlink that climbs above the root;
//   - drops device nodes and pipes (the container makes its own devices);
//   - refuses more than MaxEntries entries or MaxBytes of declared file sizes before Incus sees one byte;
//   - makes root's, with real folders, the paths the agent, the init and the shim live in, whatever the image said: a plugin that owned
//     /usr/local/lib/wei could replace the agent, which the daemon runs as the container's root;
//   - puts the init at /sbin/init and the shim in /usr/lib/wei-plugin, following links of the image to the real folder and replacing the
//     link's entry, and removes what the image had at those places;
//   - adds the plugin's account to /etc/passwd and /etc/group (the callback relay is made for a user by name) and the folders a container
//     needs, when they are not there.
//
// open is called twice: the first pass reads the whole tree (what the plan needs, such as where /sbin really is), the second writes.
func RewriteImage(open func() (io.ReadCloser, error), dst io.Writer, o RewriteOptions) error {
	o.defaults()
	t, err := scanImage(open, o)
	if err != nil {
		return err
	}
	pl, err := t.plan(o)
	if err != nil {
		return err
	}
	return t.write(open, dst, pl, o)
}

// RewriteOptions say what the rewritten image is.
type RewriteOptions struct {
	// Arch is the architecture ("amd64"), Plugin the local name, PackageDigest the package's (it goes into the image's properties).
	Arch, Plugin, PackageDigest string
	// MaxBytes and MaxEntries bound the image (defaults 2 GiB and 200 000).
	MaxBytes   int64
	MaxEntries int
	// IDMapSize is how many ids the container's map has (default 8192); an owner at or above it is refused. UID and GID are the plugin's
	// (default 1000).
	IDMapSize, UID, GID int
	// Program is the daemon's static program, put in twice: as the init and as the shim.
	Program []byte
	// Account is the plugin's account name (default "wei-plugin").
	Account string
	// VolumePaths are where the container has the plugin's volumes: a path through a link of the image, or one over the agent's, is refused.
	VolumePaths []string
}

// Defaults of a third-party image.
const (
	DefaultImageBytes   = 2 << 30
	DefaultImageEntries = 200_000
	DefaultIDMapSize    = 8192
	DefaultUID          = 1000
	AccountName         = "wei-plugin"
	// InitPath, ShimPath, AgentDir and AgentStateDir are the places of the container that are root's whatever the image says.
	InitPath      = "/sbin/init"
	ShimPath      = "/usr/lib/wei-plugin/shim"
	AgentDir      = "/usr/local/lib/wei"
	AgentStateDir = "/var/lib/wei-agent"
	maxSymlink    = 4096
	maxAccount    = 1 << 20
)

func (o *RewriteOptions) defaults() {
	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultImageBytes
	}
	if o.MaxEntries <= 0 {
		o.MaxEntries = DefaultImageEntries
	}
	if o.IDMapSize <= 0 {
		o.IDMapSize = DefaultIDMapSize
	}
	if o.UID <= 0 {
		o.UID = DefaultUID
	}
	if o.GID <= 0 {
		o.GID = o.UID
	}
	if o.Account == "" {
		o.Account = AccountName
	}
}

func imageBad(path, format string, a ...any) error {
	return &Error{Pointer: path, Reason: fmt.Sprintf(format, a...)}
}

type node struct {
	typ      byte // tar.TypeReg, TypeDir, TypeSymlink, TypeLink, or 'x' for what is dropped
	link     string
	uid, gid int
}

type tree struct {
	nodes map[string]*node // keyed by the path below rootfs/ ("" is rootfs itself)
	syms  map[string]bool
}

func openImageTar(open func() (io.ReadCloser, error)) (*tar.Reader, func(), error) {
	src, err := open()
	if err != nil {
		return nil, nil, err
	}
	tr, closeFn, err := openTar(src)
	if err != nil {
		_ = src.Close()
		return nil, nil, imageBad("/image", "is not a readable archive: %v", err)
	}
	return tr, func() { closeFn(); _ = src.Close() }, nil
}

// splitTop gives the part of an image path below its first name: "rootfs/usr/bin" -> ("rootfs", "usr/bin").
func splitTop(n string) (top, rest string) {
	top, rest, _ = strings.Cut(n, "/")
	return
}

// imagePath names an entry in a message: what a person sees is the image's own name for it.
func imagePath(n string) string { return "/image/" + n }

// scanImage is the first pass: it checks every entry and keeps what the plan needs.
func scanImage(open func() (io.ReadCloser, error), o RewriteOptions) (*tree, error) {
	tr, done, err := openImageTar(open)
	if err != nil {
		return nil, err
	}
	defer done()
	t := &tree{nodes: map[string]*node{}, syms: map[string]bool{}}
	seenTop := map[string]bool{}
	var total int64
	count := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, imageBad("/image", "is not a readable archive: %v", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if count++; count > o.MaxEntries {
			return nil, imageBad("/image", "has more than %d entries", o.MaxEntries)
		}
		name, ok := cleanName(h.Name)
		if !ok {
			return nil, imageBad("/image/"+strings.TrimPrefix(h.Name, "/"), "is not a name an image may have (no absolute path, no .., no empty part)")
		}
		top, rest := splitTop(name)
		switch top {
		case "metadata.yaml":
			if rest != "" || h.Typeflag != tar.TypeReg {
				return nil, imageBad(imagePath(name), "is not the image's metadata.yaml")
			}
			if seenTop[top] {
				return nil, imageBad(imagePath(name), "is in the image twice")
			}
			seenTop[top] = true
			continue
		case "templates":
			continue // dropped: Incus renders them into the container at its start
		case "rootfs":
		default:
			return nil, imageBad(imagePath(name), "is not part of an image (an image has metadata.yaml and rootfs/)")
		}
		key := rest
		if key == "" && h.Typeflag != tar.TypeDir {
			return nil, imageBad(imagePath(name), "is not a folder: the root file system must be one")
		}
		if t.nodes[key] != nil {
			return nil, imageBad(imagePath(name), "is in the image twice")
		}
		if key != "" {
			for p := path.Dir(key); p != "."; p = path.Dir(p) {
				if t.syms[p] {
					return nil, imageBad(imagePath(name), "is written behind the link %s that the image made", p)
				}
			}
		}
		n := &node{uid: h.Uid, gid: h.Gid}
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeGNUSparse, tar.TypeCont:
			n.typ = tar.TypeReg
			if h.Size < 0 {
				return nil, imageBad(imagePath(name), "has a negative size")
			}
			if total += h.Size; total > o.MaxBytes {
				return nil, imageBad("/image", "holds more than %d bytes of files", o.MaxBytes)
			}
		case tar.TypeDir:
			n.typ = tar.TypeDir
		case tar.TypeSymlink:
			n.typ, n.link = tar.TypeSymlink, h.Linkname
			if len(h.Linkname) == 0 || len(h.Linkname) > maxSymlink || strings.ContainsRune(h.Linkname, 0) {
				return nil, imageBad(imagePath(name), "is a link with a target that is empty or too long")
			}
			if !strings.HasPrefix(h.Linkname, "/") && climbs(path.Dir(key), h.Linkname) {
				return nil, imageBad(imagePath(name), "is a link to %q, which leaves the root file system", h.Linkname)
			}
			t.syms[key] = true
		case tar.TypeLink:
			tn, ok := cleanName(h.Linkname)
			ttop, trest := splitTop(tn)
			if !ok || ttop != "rootfs" || trest == "" {
				return nil, imageBad(imagePath(name), "is a hard link to %q, which is not a file of the root file system", h.Linkname)
			}
			target := t.nodes[trest]
			if target == nil || target.typ != tar.TypeReg {
				return nil, imageBad(imagePath(name), "is a hard link to %q, which is not a regular file the image has before it", h.Linkname)
			}
			n.typ, n.link = tar.TypeLink, trest
		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			n.typ = 'x' // the container makes its own devices
		default:
			return nil, imageBad(imagePath(name), "is an entry of a kind (%q) that an image may not have", string(h.Typeflag))
		}
		if n.typ != 'x' && (h.Uid < 0 || h.Uid >= o.IDMapSize || h.Gid < 0 || h.Gid >= o.IDMapSize) {
			return nil, imageBad(imagePath(name), "is owned by %d:%d, outside the %d ids the plugin's container has", h.Uid, h.Gid, o.IDMapSize)
		}
		t.nodes[key] = n
	}
	if len(t.nodes) == 0 {
		return nil, imageBad("/image/rootfs", "the image has no root file system")
	}
	return t, nil
}

// climbs says whether a relative link target, from the folder dir, goes above the root.
func climbs(dir, target string) bool {
	depth := 0
	if dir != "." && dir != "" {
		depth = len(strings.Split(dir, "/"))
	}
	for _, part := range strings.Split(target, "/") {
		switch part {
		case "", ".":
		case "..":
			if depth--; depth < 0 {
				return true
			}
		default:
			depth++
		}
	}
	return false
}

// resolve follows the links of the image in a path (a name below rootfs/): every folder on the way is followed, the last name only when
// followLast. A name that is not there is a plain name. The answer is the path as the tar has it; an error says what is in the way.
func (t *tree) resolve(p string, followLast bool) (string, error) {
	todo := strings.Split(strings.Trim(p, "/"), "/")
	var cur []string
	hops := 0
	for len(todo) > 0 {
		c := todo[0]
		todo = todo[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			if len(cur) == 0 {
				return "", fmt.Errorf("%q leaves the root file system", p)
			}
			cur = cur[:len(cur)-1]
			continue
		}
		cand := strings.Join(append(slices.Clone(cur), c), "/")
		n := t.nodes[cand]
		last := len(todo) == 0
		if n != nil && n.typ == tar.TypeSymlink && (!last || followLast) {
			if hops++; hops > 40 {
				return "", fmt.Errorf("%q goes through too many links", p)
			}
			if strings.HasPrefix(n.link, "/") {
				cur = nil
			}
			todo = append(strings.Split(n.link, "/"), todo...)
			continue
		}
		if n != nil && n.typ != tar.TypeDir && n.typ != tar.TypeSymlink && !last {
			return "", fmt.Errorf("%q is a file, where a folder is needed", cand)
		}
		cur = append(cur, c)
	}
	return strings.Join(cur, "/"), nil
}

// plan is what the rewrite does besides passing the image's files through.
type plan struct {
	// drop are the paths whose entries (and everything below them) are not copied.
	drop []string
	// force are the folders that are root's, with a mode: existing ones are changed, missing ones are made.
	force map[string]int64
	// create are the folders to make (the missing ones of force and the container's own), file entries to make.
	mkdirs map[string]int64
	// files are the files the rewrite makes: init and shim.
	initKey, shimKey string
	// account files, by the real path they have (or will have).
	passwdKey, groupKey string
}

func (p *plan) dropped(key string) bool {
	for _, d := range p.drop {
		if key == d || strings.HasPrefix(key, d+"/") {
			return true
		}
	}
	return false
}

func (t *tree) plan(o RewriteOptions) (*plan, error) {
	pl := &plan{force: map[string]int64{}, mkdirs: map[string]int64{}}
	// protect makes the folders above a path root's (real folders, no write for group or other) and returns the path with its parents followed.
	protect := func(abs string) (string, error) {
		key := strings.TrimPrefix(abs, "/")
		parent, leaf := path.Split(key)
		real, err := t.resolve(strings.TrimSuffix(parent, "/"), true)
		if err != nil {
			return "", imageBad("/image/rootfs/"+strings.TrimSuffix(parent, "/"), "%v (%s needs real folders)", err, abs)
		}
		var chain []string
		if real != "" {
			parts := strings.Split(real, "/")
			for i := range parts {
				chain = append(chain, strings.Join(parts[:i+1], "/"))
			}
		}
		for _, d := range append([]string{""}, chain...) {
			if n := t.nodes[d]; n != nil && n.typ != tar.TypeDir {
				return "", imageBad("/image/rootfs/"+d, "must be a folder, because %s is below it", abs)
			}
			pl.force[d] = 0o755
		}
		if real == "" {
			return leaf, nil
		}
		return real + "/" + leaf, nil
	}
	var err error
	if pl.initKey, err = protect(InitPath); err != nil {
		return nil, err
	}
	if pl.shimKey, err = protect(ShimPath); err != nil {
		return nil, err
	}
	agent, err := protect(AgentDir)
	if err != nil {
		return nil, err
	}
	state, err := protect(AgentStateDir)
	if err != nil {
		return nil, err
	}
	pl.drop = []string{pl.initKey, pl.shimKey, agent, state}
	// The agent's folders are made new, whatever was there (what the image had at those paths is dropped, with everything below).
	pl.mkdirs[agent], pl.mkdirs[state] = 0o755, 0o700
	// A hard link to a file that is replaced would have nothing to point at.
	for k, n := range t.nodes {
		if n.typ == tar.TypeLink && pl.dropped(n.link) && !pl.dropped(k) {
			return nil, imageBad("/image/rootfs/"+k, "is a hard link to %s, which the rewrite replaces", n.link)
		}
	}
	// What the container needs as folders.
	for _, d := range []struct {
		name string
		mode int64
	}{{"dev", 0o755}, {"proc", 0o555}, {"sys", 0o555}, {"run", 0o755}, {"tmp", 0o1777}, {"root", 0o700}, {"etc", 0o755}} {
		if n := t.nodes[d.name]; n == nil {
			pl.mkdirs[d.name] = d.mode
		} else if n.typ != tar.TypeDir && n.typ != tar.TypeSymlink {
			return nil, imageBad("/image/rootfs/"+d.name, "must be a folder")
		}
	}
	etc, err := t.resolve("etc", true)
	if err != nil {
		return nil, imageBad("/image/rootfs/etc", "%v", err)
	}
	if t.nodes[etc] == nil {
		pl.mkdirs[etc] = 0o755
	}
	for _, f := range []struct {
		name string
		dst  *string
	}{{"passwd", &pl.passwdKey}, {"group", &pl.groupKey}} {
		key := etc + "/" + f.name
		if etc == "" {
			key = f.name
		}
		if n := t.nodes[key]; n != nil && n.typ != tar.TypeReg {
			return nil, imageBad("/image/rootfs/"+key, "must be a regular file: the plugin's account is added to it")
		}
		*f.dst = key
	}
	// Where the plugin's volumes are: not through a link of the image, and not over what is root's.
	for _, vp := range o.VolumePaths {
		key := strings.Trim(path.Clean(vp), "/")
		if key == "" || key == "." {
			return nil, imageBad("/volumes", "a volume at / is not possible")
		}
		parts := strings.Split(key, "/")
		for i := range parts {
			if n := t.nodes[strings.Join(parts[:i+1], "/")]; n != nil && n.typ == tar.TypeSymlink {
				return nil, imageBad("/volumes", "the volume's path %s goes through the link %s of the image", vp, strings.Join(parts[:i+1], "/"))
			}
		}
		for _, p := range []string{pl.initKey, pl.shimKey, agent, state} {
			if key == p || strings.HasPrefix(key, p+"/") || strings.HasPrefix(p, key+"/") {
				return nil, imageBad("/volumes", "the volume's path %s is where the agent, the init or the shim of the container are", vp)
			}
		}
	}
	// The folders that the plan forces and the image does not have are made, before what is below them.
	for d, mode := range pl.force {
		if t.nodes[d] == nil && d != "" {
			pl.mkdirs[d] = mode
		}
	}
	return pl, nil
}

func (t *tree) write(open func() (io.ReadCloser, error), dst io.Writer, pl *plan, o RewriteOptions) error {
	tr, done, err := openImageTar(open)
	if err != nil {
		return err
	}
	defer done()
	gw, _ := gzip.NewWriterLevel(dst, gzip.BestSpeed)
	gw.ModTime = time.Time{}
	tw := tar.NewWriter(gw)
	epoch := time.Unix(1767225600, 0).UTC()
	put := func(h tar.Header, body []byte) error {
		h.ModTime, h.Uid, h.Gid, h.Uname, h.Gname = epoch, 0, 0, "", ""
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		if err := tw.WriteHeader(&h); err != nil {
			return err
		}
		_, err := tw.Write(body)
		return err
	}
	dir := func(name string, mode int64) error {
		return put(tar.Header{Typeflag: tar.TypeDir, Name: "rootfs/" + name + "/", Mode: mode}, nil)
	}
	if err := put(tar.Header{Typeflag: tar.TypeReg, Name: "metadata.yaml", Mode: 0o644}, []byte(o.metadata(epoch))); err != nil {
		return err
	}
	if err := put(tar.Header{Typeflag: tar.TypeDir, Name: "rootfs/", Mode: 0o755}, nil); err != nil {
		return err
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return imageBad("/image", "is not a readable archive: %v", err)
		}
		name, ok := cleanName(h.Name)
		if !ok {
			return imageBad("/image", "changed between two readings")
		}
		top, key := splitTop(name)
		if top != "rootfs" || key == "" {
			continue // metadata.yaml and templates are the publisher's; the rootfs folder itself is made above
		}
		n := t.nodes[key]
		if n == nil || n.typ == 'x' || pl.dropped(key) {
			continue
		}
		out := tar.Header{Typeflag: h.Typeflag, Name: "rootfs/" + key, Mode: h.Mode & 0o1777, Uid: h.Uid, Gid: h.Gid, ModTime: h.ModTime.Truncate(time.Second)}
		switch n.typ {
		case tar.TypeReg:
			out.Typeflag = tar.TypeReg
		case tar.TypeDir:
			out.Name += "/"
		case tar.TypeSymlink:
			out.Linkname = h.Linkname
		case tar.TypeLink:
			out.Linkname = "rootfs/" + n.link
		}
		if mode, forced := pl.force[key]; forced && n.typ == tar.TypeDir {
			out.Uid, out.Gid, out.Mode = 0, 0, mode
		}
		if n.typ == tar.TypeReg && (key == pl.passwdKey || key == pl.groupKey) {
			body, err := io.ReadAll(io.LimitReader(tr, maxAccount+1))
			if err != nil || len(body) > maxAccount {
				return imageBad(imagePath(name), "is damaged or larger than %d bytes", maxAccount)
			}
			body = addAccount(body, o.Account, o.UID, o.GID, key == pl.passwdKey)
			out.Size = int64(len(body))
			if err := tw.WriteHeader(&out); err != nil {
				return err
			}
			if _, err := tw.Write(body); err != nil {
				return err
			}
			continue
		}
		if n.typ == tar.TypeReg {
			out.Size = h.Size
		}
		if err := tw.WriteHeader(&out); err != nil {
			return err
		}
		if n.typ == tar.TypeReg {
			if _, err := io.CopyN(tw, tr, h.Size); err != nil {
				return imageBad(imagePath(name), "is damaged: %v", err)
			}
		}
	}
	// What the rewrite adds: folders (parents first), the account files if the image had none, the init and the shim.
	var made []string
	for d := range pl.mkdirs {
		made = append(made, d)
	}
	sort.Strings(made)
	for _, d := range made {
		mode := pl.mkdirs[d]
		if m, ok := pl.force[d]; ok {
			mode = m
		}
		if err := dir(d, mode); err != nil {
			return err
		}
	}
	if t.nodes[pl.passwdKey] == nil {
		if err := put(tar.Header{Typeflag: tar.TypeReg, Name: "rootfs/" + pl.passwdKey, Mode: 0o644}, addAccount(nil, o.Account, o.UID, o.GID, true)); err != nil {
			return err
		}
	}
	if t.nodes[pl.groupKey] == nil {
		if err := put(tar.Header{Typeflag: tar.TypeReg, Name: "rootfs/" + pl.groupKey, Mode: 0o644}, addAccount(nil, o.Account, o.UID, o.GID, false)); err != nil {
			return err
		}
	}
	if err := put(tar.Header{Typeflag: tar.TypeReg, Name: "rootfs/" + pl.initKey, Mode: 0o755}, o.Program); err != nil {
		return err
	}
	if err := put(tar.Header{Typeflag: tar.TypeReg, Name: "rootfs/" + pl.shimKey, Mode: 0o755}, o.Program); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gw.Close()
}

// metadata is the image's metadata.yaml: made by the daemon, and the same for the same package (the properties are the daemon's, never copied).
func (o RewriteOptions) metadata(epoch time.Time) string {
	arch := "x86_64"
	if o.Arch == "arm64" {
		arch = "aarch64"
	}
	return fmt.Sprintf("architecture: %s\ncreation_date: %d\nproperties:\n  description: wei plugin %s\n  os: wei-plugin\n  release: %s\n  provision.plugin_image: %s\n  provision.plugin_package: %s\n",
		arch, epoch.Unix(), o.Plugin, o.Plugin, o.Plugin, o.PackageDigest)
}

// addAccount returns the contents of /etc/passwd (passwd true) or /etc/group with the plugin's account in it: an old line of that name goes, root
// is added when there is none, and the file ends in a newline.
func addAccount(old []byte, name string, uid, gid int, passwd bool) []byte {
	var out bytes.Buffer
	hasRoot := false
	for _, line := range strings.Split(string(old), "\n") {
		if line == "" {
			continue
		}
		field, _, _ := strings.Cut(line, ":")
		if field == name {
			continue
		}
		if field == "root" {
			hasRoot = true
		}
		out.WriteString(line + "\n")
	}
	if !hasRoot {
		if passwd {
			out.WriteString("root:x:0:0:root:/root:/sbin/nologin\n")
		} else {
			out.WriteString("root:x:0:\n")
		}
	}
	if passwd {
		fmt.Fprintf(&out, "%s:x:%d:%d:wei plugin:/var/lib/wei-plugin:/sbin/nologin\n", name, uid, gid)
	} else {
		fmt.Fprintf(&out, "%s:x:%d:\n", name, gid)
	}
	return out.Bytes()
}
