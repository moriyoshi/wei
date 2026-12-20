//go:build linux

package diskwatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// What a walk does, and why it is written like this: the plugin owns what is inside its folders and may change them while they are read. It can
// swap a directory for a link to the host's /etc between our look at a name and our opening of it. So every step is relative to a directory
// we hold open (openat, O_NOFOLLOW), the decision about a directory is made on the descriptor we got (not on the name we looked at), a link is
// counted as the link it is (st_blocks of the link itself) and never opened, and a directory on another file system, or that is the root of
// a mount, is not entered.

// maxDepth is how deep a tree may be: a descriptor is held for each level, and a plugin that makes a tree of ten thousand levels must not be able
// to use the daemon's. Below it nothing is counted, and the count says it is incomplete.
const maxDepth = 400

// maxMulti is how many distinct inodes with more than one link a count remembers to count each once. Past it a hard-linked file is counted at
// each name (more than it uses: the error is on the safe side).
const maxMulti = 1 << 20

// direntBuf is the buffer a directory is read with.
const direntBuf = 32 << 10

// fileInfo is what the walk needs of a name.
type fileInfo struct {
	dev, ino  uint64
	mode      uint32
	nlink     uint32
	blocks    uint64 // 512-byte units
	mountRoot bool
}

func (f fileInfo) isDir() bool  { return f.mode&unix.S_IFMT == unix.S_IFDIR }
func (f fileInfo) bytes() int64 { return int64(f.blocks) * 512 }

var noStatx bool // statx is not there (a kernel older than 4.11): fstatat, and a mount point is found by its device only

// statName looks at a name in an open directory without following a link. name "" looks at the directory itself.
func statName(dirfd int, name string) (fileInfo, error) {
	flags := unix.AT_SYMLINK_NOFOLLOW
	if name == "" {
		flags |= unix.AT_EMPTY_PATH
	}
	if !noStatx {
		var sx unix.Statx_t
		err := unix.Statx(dirfd, name, flags, unix.STATX_TYPE|unix.STATX_INO|unix.STATX_NLINK|unix.STATX_BLOCKS, &sx)
		switch err {
		case nil:
			fi := fileInfo{dev: unix.Mkdev(sx.Dev_major, sx.Dev_minor), ino: sx.Ino, mode: uint32(sx.Mode), nlink: sx.Nlink, blocks: sx.Blocks}
			if sx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT != 0 && sx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0 {
				fi.mountRoot = true
			}
			return fi, nil
		case unix.ENOSYS:
			noStatx = true
		default:
			return fileInfo{}, err
		}
	}
	var st unix.Stat_t
	var err error
	if name == "" {
		err = unix.Fstat(dirfd, &st)
	} else {
		err = unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	}
	if err != nil {
		return fileInfo{}, err
	}
	return fileInfo{dev: uint64(st.Dev), ino: st.Ino, mode: st.Mode, nlink: uint32(st.Nlink), blocks: uint64(st.Blocks)}, nil
}

// openDirAt opens a directory under an open one without following a link at the last step.
func openDirAt(dirfd int, name string) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.EINTR {
			continue
		}
		return fd, err
	}
}

// node is a directory of a watched tree, with what was counted in it itself (the directory's own blocks and its entries that are not
// directories) and what the tree knew the last time it was read. Only the counting goroutine touches it, except through the watch group's map.
type node struct {
	name       string
	dev, ino   uint64
	own        int64
	multi      []multiEnt
	kids       map[string]*node
	parent     *node
	wd         int // the inotify watch, or -1
	dirty      bool
	sub        bool // a directory below it is dirty
	incomplete bool // read only in part (the budget, the depth)
	entries    int
}

type multiEnt struct {
	dev, ino uint64
	bytes    int64
}

// tree is the count of one folder.
type tree struct {
	f    Folder
	root *node // kept only while the tree is watched
	dev  uint64
}

// counter counts a plugin's folders; it is the real thing behind Watcher's counter interface.
type counter struct {
	folders []Folder
	trees   []*tree
	grp     *watchGroup // nil: unwatched
	max     int
	why     string // why it is unwatched
	hook    func(stage, path string)
	closed  bool
}

// newCounter makes the counter; maxWatches 0 (or less) means no watches at all.
func newCounter(folders []Folder, maxWatches int) *counter {
	c := &counter{folders: folders, max: maxWatches}
	for _, f := range folders {
		c.trees = append(c.trees, &tree{f: f})
	}
	switch {
	case maxWatches <= 0:
		c.why = "the plugin is not allowed any watches (plugins.third_party.max_watches)"
	default:
		g, err := newWatchGroup(maxWatches)
		if err != nil {
			c.why = "the host would not make a watch group: " + err.Error()
		} else {
			c.grp = g
		}
	}
	return c
}

// changed says whether a watched tree had an event since the last count: something in it may have grown, whatever the pool's use says (another program
// that frees space at the same time hides a growth from the guess). A tree that is not watched can't say, and says no.
func (c *counter) changed() bool { return c.grp != nil && c.grp.changed() }

func (c *counter) watchState() (state string, n int, why string) {
	if c.grp != nil {
		return WatchWatching, c.grp.count(), ""
	}
	return WatchUnwatched, 0, c.why
}

// unwatch gives up the watches for good (the budget, an overflow): every later count walks everything.
func (c *counter) unwatch(why string) {
	if c.grp != nil {
		c.grp.close()
		c.grp = nil
	}
	c.why = why
	for _, t := range c.trees {
		t.root = nil
	}
}

func (c *counter) close() {
	c.closed = true
	if c.grp != nil {
		c.grp.close()
		c.grp = nil
	}
	for _, t := range c.trees {
		t.root = nil
	}
}

var errUnwatch = errors.New("the tree can't be watched")

// walkCtx is the state of one count.
type walkCtx struct {
	c        *counter
	ctx      context.Context
	deadline time.Time
	t        *tree
	keep     bool // the nodes are kept (the tree is watched)
	acc      int64
	seen     map[[2]uint64]struct{}
	multis   int
	res      *Result
	expired  bool
	partial  bool // some directory was not read in full (the budget, the depth)
	incWhy   string
	buf      []byte
}

func (w *walkCtx) over() bool {
	if w.expired {
		return true
	}
	if w.ctx.Err() != nil {
		w.expired, w.incWhy = true, "the count was stopped"
		return true
	}
	if !w.deadline.IsZero() && time.Now().After(w.deadline) {
		w.expired, w.incWhy = true, "the count ran out of its time budget"
		return true
	}
	return false
}

// Count brings the exact count up to date: a watched tree reads again only what had an event, an unwatched one reads everything. It stops at the
// deadline and says so.
func (c *counter) Count(ctx context.Context, deadline time.Time) (Result, error) {
	if c.closed {
		return Result{}, errors.New("the counter is closed")
	}
	if c.grp != nil {
		overflow := c.grp.take()
		if overflow {
			c.unwatch("the kernel's queue of events overflowed, so what changed is not known (IN_Q_OVERFLOW)")
		}
	}
	for attempt := 0; ; attempt++ {
		res, err := c.countOnce(ctx, deadline)
		if errors.Is(err, errUnwatch) && attempt == 0 {
			continue // countOnce unwatched the tree: again, all of it
		}
		return res, err
	}
}

func (c *counter) countOnce(ctx context.Context, deadline time.Time) (Result, error) {
	res := Result{Full: true}
	for _, t := range c.trees {
		w := &walkCtx{c: c, ctx: ctx, deadline: deadline, t: t, res: &res, buf: make([]byte, direntBuf), keep: c.grp != nil}
		fc, err := w.countFolder()
		if errors.Is(err, errUnwatch) {
			return Result{}, errUnwatch
		}
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", t.f.Name, err)
		}
		res.Folders = append(res.Folders, fc)
		if fc.Incomplete {
			res.Incomplete = true
			if res.Why == "" {
				res.Why = w.incWhy
			}
		}
	}
	return res, nil
}

func (w *walkCtx) countFolder() (FolderCount, error) {
	t := w.t
	fd, err := openRoot(t.f.Path)
	if err != nil {
		return FolderCount{}, err
	}
	defer func() { _ = unix.Close(fd) }()
	fi, err := statName(fd, "")
	if err != nil {
		return FolderCount{}, err
	}
	if !fi.isDir() {
		return FolderCount{}, fmt.Errorf("%s is not a directory", t.f.Path)
	}
	t.dev = fi.dev
	if !w.keep {
		// A streaming walk: nothing is kept, the totals add up as it goes.
		w.seen = map[[2]uint64]struct{}{}
		n := &node{name: ".", dev: fi.dev, ino: fi.ino, wd: -1, dirty: true}
		w.res.Full = true
		if err := w.readDir(fd, n, 0, fi); err != nil {
			return FolderCount{}, err
		}
		return FolderCount{Name: t.f.Name, Bytes: w.acc, Incomplete: w.expired || w.partial}, nil
	}
	if t.root == nil || t.root.dev != fi.dev || t.root.ino != fi.ino {
		if t.root != nil {
			w.c.dropTree(t.root)
		}
		t.root = &node{name: ".", dev: fi.dev, ino: fi.ino, wd: -1, dirty: true}
	} else {
		w.res.Full = false
	}
	if err := w.refresh(fd, t.root, 0, fi); err != nil {
		return FolderCount{}, err
	}
	sum, incomplete := sumTree(t.root)
	if incomplete && w.incWhy == "" {
		w.incWhy = "a directory was not read in full"
	}
	return FolderCount{Name: t.f.Name, Bytes: sum, Incomplete: incomplete || w.expired || w.partial}, nil
}

// openRoot opens the folder the daemon named. Its last component is not followed (a folder that is a link is not one of the pool's).
func openRoot(path string) (int, error) {
	for {
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return -1, &os.PathError{Op: "open", Path: path, Err: err}
		}
		return fd, nil
	}
}

// sumTree adds a kept tree up: every node's own bytes, and each inode with several links once.
func sumTree(root *node) (int64, bool) {
	var total int64
	var seen map[[2]uint64]struct{}
	incomplete := false
	var walk func(n *node)
	walk = func(n *node) {
		total += n.own
		if n.incomplete || n.dirty {
			incomplete = true
		}
		for _, m := range n.multi {
			k := [2]uint64{m.dev, m.ino}
			if seen == nil {
				seen = map[[2]uint64]struct{}{}
			}
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				total += m.bytes
			}
		}
		for _, k := range n.kids {
			walk(k)
		}
	}
	walk(root)
	return total, incomplete
}

// dropTree gives up the watches of a node and everything below it.
func (c *counter) dropTree(n *node) {
	if c.grp != nil {
		c.grp.removeTree(n)
	}
}

// refresh brings a watched node up to date: a dirty one is read again, a clean one that has something dirty below it is only descended into.
func (w *walkCtx) refresh(fd int, n *node, depth int, fi fileInfo) error {
	if n.dirty || n.wd < 0 {
		return w.readDir(fd, n, depth, fi)
	}
	if !n.sub {
		return nil
	}
	// Clean itself: only the children that are dirty or have a dirty child are looked at, through the name they have and with their identity checked.
	for name, k := range n.kids {
		if !k.dirty && !k.sub {
			continue
		}
		if w.over() {
			return nil
		}
		cfd, cfi, err := w.openChild(fd, name, n)
		if err != nil || cfi.ino != k.ino || cfi.dev != k.dev {
			if cfd >= 0 {
				_ = unix.Close(cfd)
			}
			// It is not what we knew (renamed away, swapped, gone): this directory is read again, which finds out what it holds now.
			n.dirty = true
			return w.readDir(fd, n, depth, fi)
		}
		if depth+1 >= maxDepth {
			_ = unix.Close(cfd)
			k.incomplete, k.dirty = true, true
			w.incWhy, w.partial = "a tree deeper than 400 levels was not counted below that", true
			continue
		}
		err = w.refresh(cfd, k, depth+1, cfi)
		_ = unix.Close(cfd)
		if err != nil {
			return err
		}
	}
	n.sub = false
	for _, k := range n.kids {
		if k.dirty || k.sub {
			n.sub = true
		}
	}
	return nil
}

// openChild opens a directory entry and says what the descriptor is (not what the name was a moment ago). The directory must be on the folder's
// file system and not the root of a mount.
func (w *walkCtx) openChild(fd int, name string, parent *node) (int, fileInfo, error) {
	if w.c.hook != nil {
		w.c.hook("open", name)
	}
	cfd, err := openDirAt(fd, name)
	if err != nil {
		return -1, fileInfo{}, err
	}
	cfi, err := statName(cfd, "")
	if err != nil {
		_ = unix.Close(cfd)
		return -1, fileInfo{}, err
	}
	if cfi.dev != w.t.dev || cfi.mountRoot || !cfi.isDir() {
		_ = unix.Close(cfd)
		return -1, cfi, unix.EXDEV
	}
	return cfd, cfi, nil
}

// readDir reads a directory again: its entries are looked at (lstat), the directories among them are descended into (or kept, when the tree is
// watched and they are clean).
func (w *walkCtx) readDir(fd int, n *node, depth int, fi fileInfo) error {
	if w.over() {
		n.dirty = true
		n.incomplete = true
		w.partial = true
		return nil
	}
	if w.keep && n.wd < 0 {
		if err := w.c.grp.add(fd, n); err != nil {
			if w.c.grp != nil {
				w.c.unwatch(watchFailure(err, w.c.max))
			}
			return errUnwatch
		}
	}
	w.res.Dirs++
	own := int64(fi.blocks) * 512
	var multi []multiEnt
	ents := 0
	type child struct {
		name string
		fi   fileInfo
	}
	var dirs []child
	complete := true
	nread := 0
scan:
	for {
		nb, err := unix.ReadDirent(fd, w.buf)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if nb <= 0 {
			break
		}
		_, _, names := unix.ParseDirent(w.buf[:nb], -1, nil)
		for _, name := range names {
			if nread++; nread%1024 == 0 && w.over() {
				complete = false
				break scan
			}
			if w.c.hook != nil {
				w.c.hook("stat", name)
			}
			cfi, err := statName(fd, name)
			if err != nil {
				if err == unix.ENOENT {
					continue // gone since the listing
				}
				return err
			}
			if cfi.isDir() {
				dirs = append(dirs, child{name, cfi})
				continue
			}
			ents++
			w.res.Entries++
			if cfi.nlink > 1 {
				if w.keep {
					if w.multis++; w.multis <= maxMulti {
						multi = append(multi, multiEnt{cfi.dev, cfi.ino, cfi.bytes()})
						continue
					}
				} else if _, ok := w.seen[[2]uint64{cfi.dev, cfi.ino}]; ok {
					continue
				} else if len(w.seen) < maxMulti {
					w.seen[[2]uint64{cfi.dev, cfi.ino}] = struct{}{}
				}
			}
			own += cfi.bytes()
		}
	}
	if !complete {
		// Not all of the directory was looked at: what is known stays as it was, and it is read again at the next count.
		n.dirty, n.incomplete = true, true
		w.partial = true
		if !w.keep {
			w.acc += own
		}
		return nil
	}
	n.own, n.multi, n.entries, n.incomplete = own, multi, ents, false
	if !w.keep {
		w.acc += own
	}
	// The children: kept when they are what we knew and clean, read when new or dirty.
	old := n.kids
	var kids map[string]*node
	if w.keep {
		kids = make(map[string]*node, len(dirs))
	}
	var byIno map[[2]uint64]*node
	used := map[*node]bool{}
	sub := false
	for _, d := range dirs {
		if d.fi.dev != w.t.dev || d.fi.mountRoot {
			w.res.Skipped++ // a mount point inside the folder is not the plugin's
			continue
		}
		var k *node
		if w.keep {
			if o := old[d.name]; o != nil && o.dev == d.fi.dev && o.ino == d.fi.ino && !used[o] {
				k = o
			} else {
				if byIno == nil {
					byIno = map[[2]uint64]*node{}
					for _, o := range old {
						byIno[[2]uint64{o.dev, o.ino}] = o
					}
				}
				if o := byIno[[2]uint64{d.fi.dev, d.fi.ino}]; o != nil && !used[o] {
					k = o // renamed inside this directory: what we knew of it is still true
				}
			}
			if k == nil {
				k = &node{name: d.name, dev: d.fi.dev, ino: d.fi.ino, wd: -1, dirty: true, parent: n}
			} else {
				used[k] = true
				k.name = d.name
			}
			kids[d.name] = k
			if !k.dirty && !k.sub {
				continue
			}
		} else {
			k = &node{name: d.name, dev: d.fi.dev, ino: d.fi.ino, wd: -1, dirty: true}
		}
		if w.over() {
			if w.keep {
				k.dirty = true
				sub = true
			}
			continue
		}
		if depth+1 >= maxDepth {
			w.incWhy, w.partial = "a tree deeper than 400 levels was not counted below that", true
			if w.keep {
				k.incomplete, k.dirty = true, true
				sub = true
			}
			continue
		}
		cfd, cfi, err := w.openChild(fd, d.name, n)
		if err != nil {
			switch err {
			case unix.EXDEV:
				w.res.Skipped++
				if w.keep {
					delete(kids, d.name)
				}
			case unix.ENOENT, unix.ELOOP, unix.ENOTDIR:
				// Swapped or removed between the listing and the open: a link is never followed; the directory is looked at again at the next count.
				n.dirty = true
				if w.keep {
					delete(kids, d.name)
				}
				sub = true
			default:
				if w.keep {
					k.dirty = true
					sub = true
				}
			}
			continue
		}
		if w.keep && (cfi.ino != k.ino || cfi.dev != k.dev) {
			// What we opened is not what we listed (a swap): it is the descriptor that is looked at, as a new directory.
			w.c.dropTree(k)
			k = &node{name: d.name, dev: cfi.dev, ino: cfi.ino, wd: -1, dirty: true, parent: n}
			kids[d.name] = k
		}
		err = w.readDirOrRefresh(cfd, k, depth+1, cfi)
		_ = unix.Close(cfd)
		if err != nil {
			return err
		}
		if w.keep && (k.dirty || k.sub) {
			sub = true
		}
	}
	if w.keep {
		for _, o := range old {
			if !used[o] {
				w.c.dropTree(o)
			}
		}
		n.kids = kids
		n.sub = sub
		n.dirty = false
	}
	return nil
}

func (w *walkCtx) readDirOrRefresh(fd int, k *node, depth int, fi fileInfo) error {
	if w.keep {
		return w.refresh(fd, k, depth, fi)
	}
	return w.readDir(fd, k, depth, fi)
}

func watchFailure(err error, max int) string {
	switch {
	case errors.Is(err, errWatchBudget):
		return fmt.Sprintf("the plugin has more directories than its budget of %d watches", max)
	case errors.Is(err, unix.ENOSPC):
		return "the host's limit on watches is used up (fs.inotify.max_user_watches)"
	default:
		return strings.TrimSpace("a watch could not be made: " + err.Error())
	}
}
