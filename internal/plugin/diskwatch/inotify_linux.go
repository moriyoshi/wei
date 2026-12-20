//go:build linux

package diskwatch

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

// inotify is used as a dirty signal and nothing else: an event says which directory had something happen in it, never how big anything is. It is
// the x/sys/unix interface directly (the dependency we already have) and not fsnotify: fsnotify watches by path, which is what a plugin that
// swaps a directory for a link would exploit, and has no way to add a watch to a descriptor we hold; the watch here is added through
// /proc/self/fd/N of the directory we opened with O_NOFOLLOW, so it is on that inode and no other.

var errWatchBudget = errors.New("the budget of watches is used")

const watchMask = unix.IN_MODIFY | unix.IN_ATTRIB | unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO |
	unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_ONLYDIR | unix.IN_EXCL_UNLINK

// watchGroup is one inotify instance with the directories of one plugin watched through it.
type watchGroup struct {
	f   *os.File
	fd  int // the descriptor itself: File.Fd would make it blocking
	max int

	mu       sync.Mutex
	byWd     map[int]*node
	pending  map[int]struct{}
	ignored  map[int]struct{}
	overflow bool
	closed   bool
	done     chan struct{}
}

func newWatchGroup(max int) (*watchGroup, error) {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, err
	}
	g := &watchGroup{f: os.NewFile(uintptr(fd), "inotify"), fd: fd, max: max, byWd: map[int]*node{}, pending: map[int]struct{}{}, ignored: map[int]struct{}{}, done: make(chan struct{})}
	go g.read()
	return g, nil
}

// count is the number of directories watched.
func (g *watchGroup) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.byWd)
}

// add watches the directory that fd is open on, for the node. The watch is on that inode (through /proc/self/fd, not a path), and is made before
// the directory is read, so that nothing that happens after the read is missed.
func (g *watchGroup) add(fd int, n *node) error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return errors.New("the watch group is closed")
	}
	if len(g.byWd) >= g.max {
		g.mu.Unlock()
		return errWatchBudget
	}
	g.mu.Unlock()
	wd, err := unix.InotifyAddWatch(g.fd, fmt.Sprintf("/proc/self/fd/%d", fd), watchMask)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// The same inode again (a directory that moved to another parent) has the same descriptor: the node that has it now is the one that holds it.
	g.byWd[wd] = n
	n.wd = wd
	return nil
}

// removeTree takes the watches of a node and its descendants away (those that are still theirs).
func (g *watchGroup) removeTree(n *node) {
	var rm []int
	g.mu.Lock()
	var walk func(n *node)
	walk = func(n *node) {
		if n.wd >= 0 && g.byWd[n.wd] == n {
			delete(g.byWd, n.wd)
			delete(g.pending, n.wd)
			rm = append(rm, n.wd)
		}
		n.wd = -1
		for _, k := range n.kids {
			walk(k)
		}
	}
	walk(n)
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return
	}
	for _, wd := range rm {
		_, _ = unix.InotifyRmWatch(g.fd, uint32(wd))
	}
}

// take returns whether the kernel's queue overflowed, and marks dirty every directory that had an event since the last take (and says so on its
// parents, so that the walk finds it).
func (g *watchGroup) take() (overflow bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	overflow = g.overflow
	g.overflow = false
	for wd := range g.ignored {
		// The watch is gone (its directory was deleted or its file system unmounted): the node forgets it.
		if n := g.byWd[wd]; n != nil {
			delete(g.byWd, wd)
			n.wd = -1
			g.pending[wd] = struct{}{}
			n.dirty = true
			for p := n.parent; p != nil && !p.sub; p = p.parent {
				p.sub = true
			}
		}
	}
	clear(g.ignored)
	for wd := range g.pending {
		if n := g.byWd[wd]; n != nil {
			n.dirty = true
			for p := n.parent; p != nil && !p.sub; p = p.parent {
				p.sub = true
			}
		}
	}
	clear(g.pending)
	return overflow
}

// changed says whether an event came that no count has taken yet.
func (g *watchGroup) changed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.overflow || len(g.pending) > 0 || len(g.ignored) > 0
}

func (g *watchGroup) close() {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.closed = true
	g.mu.Unlock()
	_ = g.f.Close()
	<-g.done
}

// read takes events off the queue as they come, so that it stays short; it keeps the set of directories that had one.
func (g *watchGroup) read() {
	defer close(g.done)
	buf := make([]byte, 64<<10)
	for {
		n, err := g.f.Read(buf)
		if err != nil {
			if errors.Is(err, os.ErrClosed) {
				return
			}
			g.mu.Lock()
			g.overflow = true // we can't tell what happened: the same as a queue that overflowed
			g.mu.Unlock()
			return
		}
		g.mu.Lock()
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
			switch {
			case ev.Mask&unix.IN_Q_OVERFLOW != 0:
				g.overflow = true
			case ev.Mask&unix.IN_IGNORED != 0:
				// The watch is gone (its directory was deleted, or unmounted): the directory above has its own event for that.
				g.ignored[int(ev.Wd)] = struct{}{}
			default:
				g.pending[int(ev.Wd)] = struct{}{}
			}
			off += unix.SizeofInotifyEvent + int(ev.Len)
		}
		g.mu.Unlock()
	}
}
