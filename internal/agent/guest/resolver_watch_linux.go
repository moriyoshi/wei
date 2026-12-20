//go:build linux

package guest

import (
	"encoding/binary"
	"os"
	"sync"

	"golang.org/x/sys/unix"
)

// The Linux watcher: one inotify instance (the x/sys/unix calls: no cgo, so the agent stays free of libc) on the directories of the files the agent
// keeps. A watch is on the directory and an event counts when its name is one of the watched names there.

const watchMask = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_CLOSE_WRITE | unix.IN_ATTRIB | unix.IN_MODIFY | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF

type inotifyWatcher struct {
	f  *os.File
	fd int
	ch chan struct{}

	mu    sync.Mutex
	byWd  map[int]string             // watch -> directory
	dirs  map[string]int             // directory -> watch
	names map[string]map[string]bool // directory -> names
}

func newFileWatcher() fileWatcher {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil
	}
	w := &inotifyWatcher{f: os.NewFile(uintptr(fd), "inotify"), fd: fd, ch: make(chan struct{}, 1), byWd: map[int]string{}, dirs: map[string]int{}, names: map[string]map[string]bool{}}
	go w.read()
	return w
}

func (w *inotifyWatcher) events() <-chan struct{} { return w.ch }

func (w *inotifyWatcher) watch(targets map[string][]string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.names = map[string]map[string]bool{}
	for dir, names := range targets {
		set := map[string]bool{}
		for _, n := range names {
			set[n] = true
		}
		w.names[dir] = set
		if _, ok := w.dirs[dir]; ok {
			continue
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			continue
		}
		wd, err := unix.InotifyAddWatch(w.fd, dir, watchMask)
		if err != nil {
			continue
		}
		w.byWd[wd], w.dirs[dir] = dir, wd
	}
	// directories no longer wanted
	for dir, wd := range w.dirs {
		if _, ok := targets[dir]; !ok {
			_, _ = unix.InotifyRmWatch(w.fd, uint32(wd))
			delete(w.dirs, dir)
			delete(w.byWd, wd)
		}
	}
}

func (w *inotifyWatcher) close() { _ = w.f.Close() }

func (w *inotifyWatcher) read() {
	buf := make([]byte, 8192)
	for {
		n, err := w.f.Read(buf)
		if err != nil {
			return
		}
		hit := false
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			wd := int(int32(binary.LittleEndian.Uint32(buf[off:])))
			mask := binary.LittleEndian.Uint32(buf[off+4:])
			l := int(binary.LittleEndian.Uint32(buf[off+12:]))
			name := ""
			if l > 0 && off+unix.SizeofInotifyEvent+l <= n {
				b := buf[off+unix.SizeofInotifyEvent : off+unix.SizeofInotifyEvent+l]
				for i, c := range b {
					if c == 0 {
						b = b[:i]
						break
					}
				}
				name = string(b)
			}
			off += unix.SizeofInotifyEvent + l
			w.mu.Lock()
			dir := w.byWd[wd]
			switch {
			case mask&unix.IN_IGNORED != 0 || mask&(unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0:
				// the directory is gone: its watch with it, and the next watch() makes it again; what was in it may have been ours
				delete(w.byWd, wd)
				delete(w.dirs, dir)
				hit = true
			case mask&unix.IN_Q_OVERFLOW != 0:
				hit = true
			case name != "" && w.names[dir][name]:
				hit = true
			}
			w.mu.Unlock()
		}
		if hit {
			select {
			case w.ch <- struct{}{}:
			default:
			}
		}
	}
}
