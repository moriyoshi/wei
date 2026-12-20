//go:build linux

package diskwatch

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// truth counts a folder the plain way (lstat, each inode once, st_blocks * 512), to compare the walk with.
func truth(t *testing.T, root string) int64 {
	t.Helper()
	var total int64
	seen := map[[2]uint64]bool{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st := fi.Sys().(*syscall.Stat_t)
		if st.Nlink > 1 && !fi.IsDir() {
			k := [2]uint64{uint64(st.Dev), st.Ino}
			if seen[k] {
				return nil
			}
			seen[k] = true
		}
		total += st.Blocks * 512
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

func write(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, c *counter) Result {
	t.Helper()
	r, err := c.Count(context.Background(), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func one(r Result) int64 { return r.Folders[0].Bytes }

func newTest(t *testing.T, root string, watches int) *counter {
	t.Helper()
	c := newCounter([]Folder{{Name: "data", Path: root, Limit: 1 << 30}}, watches)
	t.Cleanup(c.close)
	return c
}

func hashTree(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		fi, _ := os.Lstat(p)
		if fi == nil {
			return nil
		}
		st := fi.Sys().(*syscall.Stat_t)
		fmt.Fprintf(h, "%s %d %d %d %d\n", p, fi.Size(), st.Mtim.Nano(), st.Ctim.Nano(), st.Ino)
		if fi.Mode().IsRegular() {
			f, _ := os.Open(p)
			io.Copy(h, f)
			f.Close()
		}
		return nil
	})
	return fmt.Sprintf("%x", h.Sum(nil))
}

func eachMode(t *testing.T, f func(t *testing.T, watches int)) {
	t.Run("watched", func(t *testing.T) { f(t, 4096) })
	t.Run("unwatched", func(t *testing.T) { f(t, 0) })
}

func TestWalkCountsWhatIsThere(t *testing.T) {
	eachMode(t, func(t *testing.T, watches int) {
		root := filepath.Join(t.TempDir(), "vol")
		write(t, filepath.Join(root, "a", "one"), 100_000)
		write(t, filepath.Join(root, "a", "b", "two"), 1)
		write(t, filepath.Join(root, "empty-dir", ".keep"), 0)
		write(t, filepath.Join(root, "top"), 5000)
		c := newTest(t, root, watches)
		r := count(t, c)
		if got, want := one(r), truth(t, root); got != want || want < 100_000 {
			t.Fatalf("counted %d, the plain count is %d", got, want)
		}
		if r.Incomplete || !r.Full || r.Dirs != 4 || r.Entries != 4 {
			t.Fatalf("%+v", r)
		}
	})
}

// The hostile volume of the T1b scenario: links to a folder of the host and to a file in it, links that loop, dangle and climb, a link to /, a
// long one, hard links to the plugin's own files. The count of the folder is the count of what is in it, the host's canary is not entered, not
// counted and not touched (its names, sizes, times and bytes are the same after).
func TestWalkNeverFollowsALink(t *testing.T) {
	eachMode(t, func(t *testing.T, watches int) {
		base := t.TempDir()
		canary := filepath.Join(base, "host-canary")
		write(t, filepath.Join(canary, "big.bin"), 24<<20)
		write(t, filepath.Join(canary, "sub", "deep.txt"), 4000)
		hostFile := filepath.Join(base, "host-file")
		write(t, hostFile, 3<<20)
		before := hashTree(t, canary) + hashTree(t, hostFile)

		root := filepath.Join(base, "vol")
		write(t, filepath.Join(root, "data", "keep"), 10_000)
		for name, target := range map[string]string{
			"to-host-dir":           canary,
			"to-host-file":          hostFile,
			"to-root":               "/",
			"to-etc":                "/etc",
			"to-proc":               "/proc/1/root",
			"loop":                  "loop",
			"loop2":                 ".",
			"parent":                "..",
			"dangling":              "/nonexistent/target",
			"data/again":            "..",
			"data/to-host-relative": "../../host-canary",
			"long":                  strings.Repeat("a/", 1800) + "z",
		} {
			if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}
		}
		// A link in the middle of a path the plugin makes to look like a directory of its own.
		if err := os.Mkdir(filepath.Join(root, "real"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.Join(root, "data", "keep"), filepath.Join(root, "real", "keep-too")); err != nil {
			t.Fatal(err)
		}
		c := newTest(t, root, watches)
		r := count(t, c)
		if got, want := one(r), truth(t, root); got != want {
			t.Fatalf("counted %d, what is in the folder is %d (the canary has %d)", got, want, truth(t, canary))
		}
		if one(r) > 1<<20 {
			t.Fatalf("the count (%d) holds something of what the links point at", one(r))
		}
		if after := hashTree(t, canary) + hashTree(t, hostFile); after != before {
			t.Fatal("the host's files changed")
		}
		if r.Dirs != 3 { // vol, data, real
			t.Fatalf("looked into %d directories", r.Dirs)
		}
	})
}

func TestWalkCountsAHardLinkOnce(t *testing.T) {
	eachMode(t, func(t *testing.T, watches int) {
		root := filepath.Join(t.TempDir(), "vol")
		write(t, filepath.Join(root, "a", "big"), 1<<20)
		for _, d := range []string{"b", "c/d"} {
			if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(filepath.Join(root, "a", "big"), filepath.Join(root, d, "alias")); err != nil {
				t.Fatal(err)
			}
		}
		c := newTest(t, root, watches)
		r := count(t, c)
		if got, want := one(r), truth(t, root); got != want || got >= 2<<20 {
			t.Fatalf("counted %d (plain count %d): a hard link counts once", got, want)
		}
		if watches > 0 {
			// Drop two of the three names: it still counts once, and the last name going takes it away.
			os.Remove(filepath.Join(root, "a", "big"))
			os.Remove(filepath.Join(root, "b", "alias"))
			waitDirty(t, c)
			if got, want := one(count(t, c)), truth(t, root); got != want || got < 1<<20 {
				t.Fatalf("counted %d, plain count %d", got, want)
			}
			os.Remove(filepath.Join(root, "c", "d", "alias"))
			waitDirty(t, c)
			if got, want := one(count(t, c)), truth(t, root); got != want || got >= 1<<20 {
				t.Fatalf("counted %d, plain count %d", got, want)
			}
		}
	})
}

// waitDirty waits until the watch group has been told something (events arrive from another goroutine).
func waitDirty(t *testing.T, c *counter) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.grp.mu.Lock()
		n := len(c.grp.pending) + len(c.grp.ignored)
		c.grp.mu.Unlock()
		if n > 0 {
			time.Sleep(20 * time.Millisecond) // the rest of a burst
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("no event arrived")
}

// A directory is swapped for a link to the host's folder between the look at its name and the open of it (the hook is that moment). What is
// opened is not followed: the canary is not counted, whatever the plugin does.
func TestWalkASwappedDirectoryIsNotFollowed(t *testing.T) {
	eachMode(t, func(t *testing.T, watches int) {
		base := t.TempDir()
		canary := filepath.Join(base, "host-canary")
		write(t, filepath.Join(canary, "big.bin"), 8<<20)
		before := hashTree(t, canary)
		root := filepath.Join(base, "vol")
		write(t, filepath.Join(root, "victim", "small"), 100)
		write(t, filepath.Join(root, "other", "small"), 100)
		c := newTest(t, root, watches)
		swapped := 0
		c.hook = func(stage, name string) {
			if stage == "open" && name == "victim" && swapped == 0 {
				swapped++
				if err := os.Rename(filepath.Join(root, "victim"), filepath.Join(root, "victim.moved")); err != nil {
					t.Error(err)
				}
				if err := os.Symlink(canary, filepath.Join(root, "victim")); err != nil {
					t.Error(err)
				}
			}
		}
		r := count(t, c)
		if swapped != 1 {
			t.Fatal("the swap did not happen")
		}
		if one(r) > 1<<20 {
			t.Fatalf("counted %d bytes: the canary's 8 MiB are in it", one(r))
		}
		if hashTree(t, canary) != before {
			t.Fatal("the canary changed")
		}
		// The next count sees the folder as it is now, and does not follow the link either.
		c.hook = nil
		if watches > 0 {
			waitDirty(t, c)
		}
		if r2 := count(t, c); one(r2) > 1<<20 {
			t.Fatalf("the next count is %d bytes", one(r2))
		}
	})
}

// The same swap in the incremental path: a directory that is known and dirty is replaced by a link before it is opened again.
func TestWalkASwappedKnownDirectoryIsNotFollowed(t *testing.T) {
	base := t.TempDir()
	canary := filepath.Join(base, "host-canary")
	write(t, filepath.Join(canary, "big.bin"), 8<<20)
	root := filepath.Join(base, "vol")
	write(t, filepath.Join(root, "a", "b", "f"), 100)
	c := newTest(t, root, 4096)
	count(t, c)
	write(t, filepath.Join(root, "a", "b", "g"), 100)
	waitDirty(t, c)
	done := false
	c.hook = func(stage, name string) {
		if stage == "open" && name == "b" && !done {
			done = true
			os.Rename(filepath.Join(root, "a", "b"), filepath.Join(root, "a", "b.moved"))
			os.Symlink(canary, filepath.Join(root, "a", "b"))
		}
	}
	r := count(t, c)
	if !done {
		t.Fatal("no swap")
	}
	if one(r) > 1<<20 {
		t.Fatalf("counted %d: the canary is in it", one(r))
	}
}

func TestWalkTheTimeBudget(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vol")
	for i := range 60 {
		for j := range 5 {
			write(t, filepath.Join(root, fmt.Sprintf("d%02d", i), fmt.Sprintf("e%d", j), "f"), 4096)
		}
	}
	want := truth(t, root)
	for _, watches := range []int{0, 4096} {
		c := newTest(t, root, watches)
		// A budget that is already over: nothing is read, and the count says it is incomplete.
		r, err := c.Count(context.Background(), time.Now().Add(-time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if !r.Incomplete || !r.Folders[0].Incomplete || r.Why == "" || one(r) >= want {
			t.Fatalf("watches %d: %+v (the whole is %d)", watches, r, want)
		}
		if watches > 0 {
			// With watches the count goes on from where it stopped, and is exact when it has the time.
			r2 := count(t, c)
			if r2.Incomplete || one(r2) != want {
				t.Fatalf("the next count is %+v, want %d", r2, want)
			}
		}
	}
	// A budget that runs out in the middle: the part counted is at most the whole.
	c := newTest(t, root, 4096)
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	c.hook = func(stage, name string) {
		if stage == "open" {
			if n++; n == 20 {
				cancel()
			}
		}
	}
	r, err := c.Count(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Incomplete || one(r) <= 0 || one(r) >= want {
		t.Fatalf("%+v of %d", r, want)
	}
	c.hook = nil
	if r2 := count(t, c); r2.Incomplete || one(r2) != want {
		t.Fatalf("resumed: %+v, want %d", r2, want)
	}
}

func TestWalkIsIncrementalWhenWatched(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vol")
	for i := range 20 {
		write(t, filepath.Join(root, fmt.Sprintf("d%02d", i), "sub", "f"), 8192)
	}
	c := newTest(t, root, 4096)
	r := count(t, c)
	if r.Dirs != 41 || !r.Full {
		t.Fatalf("first count: %+v", r)
	}
	if st, n, _ := c.watchState(); st != WatchWatching || n != 41 {
		t.Fatalf("watches: %s %d", st, n)
	}
	// Nothing happened: nothing is read again, and the count is the same.
	r2 := count(t, c)
	if r2.Dirs != 0 || one(r2) != one(r) || r2.Full {
		t.Fatalf("nothing changed: %+v", r2)
	}
	if c.changed() {
		t.Fatal("it says something changed, and nothing did")
	}
	// A file grows in one directory: that directory is read again, the 40 others keep their totals.
	write(t, filepath.Join(root, "d07", "sub", "f"), 1<<20)
	waitDirty(t, c)
	if !c.changed() {
		t.Fatal("an event came and it says nothing changed")
	}
	r3 := count(t, c)
	if r3.Dirs != 1 || one(r3) != truth(t, root) || one(r3) <= one(r) {
		t.Fatalf("one directory changed: %+v (plain %d)", r3, truth(t, root))
	}
	if c.changed() {
		t.Fatal("a count took the events, and it still says something changed")
	}
	// A new directory with files in it gets its own watch, and a write there is seen at the next count.
	write(t, filepath.Join(root, "new", "deep", "g"), 1<<20)
	waitDirty(t, c)
	r4 := count(t, c)
	if one(r4) != truth(t, root) {
		t.Fatalf("new directory: %d, plain %d", one(r4), truth(t, root))
	}
	if _, n, _ := c.watchState(); n != 43 {
		t.Fatalf("%d watches after two new directories (41 + 2)", n)
	}
	write(t, filepath.Join(root, "new", "deep", "g"), 3<<20)
	waitDirty(t, c)
	if r5 := count(t, c); r5.Dirs != 1 || one(r5) != truth(t, root) {
		t.Fatalf("a write in the new directory: %+v", r5)
	}
	// A move is seen at both ends, and a moved-in tree is walked.
	if err := os.Rename(filepath.Join(root, "new", "deep"), filepath.Join(root, "d01", "deep-moved")); err != nil {
		t.Fatal(err)
	}
	waitDirty(t, c)
	if r6 := count(t, c); one(r6) != truth(t, root) {
		t.Fatalf("after a move: %d, plain %d", one(r6), truth(t, root))
	}
	write(t, filepath.Join(root, "d01", "deep-moved", "g"), 5<<20)
	waitDirty(t, c)
	if r7 := count(t, c); one(r7) != truth(t, root) {
		t.Fatalf("a write in the moved directory: %d, plain %d", one(r7), truth(t, root))
	}
	// A rename inside one directory keeps what was known.
	if err := os.Rename(filepath.Join(root, "d02"), filepath.Join(root, "d02-renamed")); err != nil {
		t.Fatal(err)
	}
	waitDirty(t, c)
	if r8 := count(t, c); one(r8) != truth(t, root) || r8.Dirs > 2 {
		t.Fatalf("after a rename: %+v plain %d", r8, truth(t, root))
	}
	// Removing a tree gives its watches back and takes its bytes off.
	_, before, _ := c.watchState()
	if err := os.RemoveAll(filepath.Join(root, "d01")); err != nil {
		t.Fatal(err)
	}
	waitDirty(t, c)
	if r9 := count(t, c); one(r9) != truth(t, root) {
		t.Fatalf("after a removal: %d, plain %d", one(r9), truth(t, root))
	}
	if _, after, _ := c.watchState(); after >= before {
		t.Fatalf("watches %d -> %d", before, after)
	}
}

// A tree with more directories than the budget has watches is unwatched, and counts in full from then on.
func TestWalkPastTheWatchBudget(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vol")
	for i := range 12 {
		write(t, filepath.Join(root, fmt.Sprintf("d%02d", i), "f"), 4096*(i+1))
	}
	c := newTest(t, root, 5)
	r := count(t, c)
	if got := one(r); got != truth(t, root) || r.Incomplete {
		t.Fatalf("counted %d, plain %d: %+v", got, truth(t, root), r)
	}
	st, n, why := c.watchState()
	if st != WatchUnwatched || n != 0 || !strings.Contains(why, "budget of 5 watches") {
		t.Fatalf("%s %d %q", st, n, why)
	}
	write(t, filepath.Join(root, "d03", "f"), 1<<20)
	r2 := count(t, c)
	if one(r2) != truth(t, root) || !r2.Full || r2.Dirs != 13 {
		t.Fatalf("an unwatched count: %+v", r2)
	}
}

// IN_Q_OVERFLOW (made by hand: a real one needs 16384 events nobody read): the tree is unwatched and the next count is a full one.
func TestWalkAnOverflowUnwatchesTheTree(t *testing.T) {
	root := filepath.Join(t.TempDir(), "vol")
	write(t, filepath.Join(root, "a", "f"), 4096)
	c := newTest(t, root, 4096)
	count(t, c)
	write(t, filepath.Join(root, "a", "f"), 1<<20)
	c.grp.mu.Lock()
	c.grp.overflow = true
	c.grp.mu.Unlock()
	r := count(t, c)
	if one(r) != truth(t, root) || !r.Full {
		t.Fatalf("%+v plain %d", r, truth(t, root))
	}
	st, _, why := c.watchState()
	if st != WatchUnwatched || !strings.Contains(why, "IN_Q_OVERFLOW") {
		t.Fatalf("%s %q", st, why)
	}
}

// A real overflow: the kernel's queue is 16384 events by default; the reader is held back (it takes the lock) while a lot of events are made.
func TestWalkAFloodOfEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("makes thousands of files")
	}
	root := filepath.Join(t.TempDir(), "vol")
	write(t, filepath.Join(root, "a", "f"), 10)
	c := newTest(t, root, 4096)
	count(t, c)
	for i := range 3000 {
		write(t, filepath.Join(root, "a", fmt.Sprintf("n%d", i)), 1)
	}
	waitDirty(t, c)
	r := count(t, c) // events were read as they came: no overflow, one directory read again
	if one(r) != truth(t, root) || r.Dirs != 1 {
		t.Fatalf("%+v plain %d", r, truth(t, root))
	}
}

func TestWalkAFolderThatIsNotThere(t *testing.T) {
	c := newTest(t, filepath.Join(t.TempDir(), "nope"), 4096)
	if _, err := c.Count(context.Background(), time.Time{}); err == nil || !strings.Contains(err.Error(), "data") {
		t.Fatalf("%v", err)
	}
	// A folder that is a link is not the pool's.
	base := t.TempDir()
	os.Mkdir(filepath.Join(base, "real"), 0o755)
	os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "link"))
	c2 := newTest(t, filepath.Join(base, "link"), 0)
	if _, err := c2.Count(context.Background(), time.Time{}); err == nil {
		t.Fatal("a link as the folder was followed")
	}
}

func TestWalkATreeTooDeep(t *testing.T) {
	root := t.TempDir()
	p := root
	for range maxDepth + 20 {
		p = filepath.Join(p, "d")
		// MkdirAll of the whole path would pass PATH_MAX: go in a step at a time with openat-free relative names.
	}
	// Built with a working directory that moves down, so that no path is long.
	cwd, _ := os.Getwd()
	defer os.Chdir(cwd)
	os.Chdir(root)
	for range maxDepth + 20 {
		if err := os.Mkdir("d", 0o755); err != nil {
			t.Skip("cannot make a deep tree here:", err)
		}
		os.Chdir("d")
	}
	os.Chdir(cwd)
	for _, watches := range []int{0, 4096} {
		c := newTest(t, root, watches)
		r := count(t, c)
		if !r.Incomplete || !strings.Contains(r.Why, "400 levels") {
			t.Fatalf("watches %d: %+v", watches, r)
		}
	}
}

// Mounts: a tmpfs and a bind mount of a folder of the same file system inside the folder are not entered. They need a mount namespace of our own, which a
// test makes by running itself under `unshare -rm`.
func TestWalkDoesNotCrossAMount(t *testing.T) {
	if os.Getenv("DISKWATCH_MOUNT_CHILD") != "" {
		t.Skip("the child runs the other test")
	}
	if _, err := exec.LookPath("unshare"); err != nil {
		t.Skip("no unshare")
	}
	cmd := exec.Command("unshare", "-rm", os.Args[0], "-test.run=^TestMountChild$", "-test.v")
	cmd.Env = append(os.Environ(), "DISKWATCH_MOUNT_CHILD=1")
	out, err := cmd.CombinedOutput()
	if err != nil && strings.Contains(string(out), "Operation not permitted") && !strings.Contains(string(out), "FAIL: TestMountChild") {
		t.Skip("no user namespaces here:", string(out))
	}
	if err != nil || !strings.Contains(string(out), "PASS: TestMountChild") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestMountChild(t *testing.T) {
	if os.Getenv("DISKWATCH_MOUNT_CHILD") == "" {
		t.Skip("run by TestWalkDoesNotCrossAMount")
	}
	base := t.TempDir()
	root := filepath.Join(base, "vol")
	write(t, filepath.Join(root, "own", "f"), 10_000)
	other := filepath.Join(base, "elsewhere")
	write(t, filepath.Join(other, "big"), 6<<20)
	if err := os.MkdirAll(filepath.Join(root, "bind"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(other, filepath.Join(root, "bind"), "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount("tmpfs", filepath.Join(root, "tmp"), "tmpfs", 0, "size=16m"); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "tmp", "inner"), 4<<20)
	t.Cleanup(func() {
		_ = unix.Unmount(filepath.Join(root, "tmp"), 0)
		_ = unix.Unmount(filepath.Join(root, "bind"), 0)
	})
	for _, watches := range []int{0, 4096} {
		c := newTest(t, root, watches)
		r := count(t, c)
		if one(r) > 1<<20 || r.Skipped != 2 {
			t.Fatalf("watches %d: counted %d, skipped %d: a mount was entered", watches, one(r), r.Skipped)
		}
	}
}

func TestStatfsUsed(t *testing.T) {
	u, err := StatfsUsed(t.TempDir())
	if err != nil || u == 0 {
		t.Fatal(u, err)
	}
}

// The whole of it on a real folder and the real clock: a plugin that fills its folder past its limit is found by the guess (the pool's use grew), the
// count it asks for is exact and over, and the watcher says so and ends; a folder under its limit is left alone however the pool moves.
func TestRunFindsAFolderThatFilledUp(t *testing.T) {
	if testing.Short() {
		t.Skip("takes a few seconds")
	}
	base := t.TempDir()
	over, calm := filepath.Join(base, "over"), filepath.Join(base, "calm")
	write(t, filepath.Join(over, "f"), 4096)
	write(t, filepath.Join(calm, "f"), 4096)
	overs := make(chan Over, 4)
	mk := func(path string, limit int64, onOver func(Over, Status)) *Watcher {
		w, err := New(Config{Folders: []Folder{{Name: "data", Path: path, Limit: limit}}, MaxWatches: 64,
			Used: func() (uint64, error) { return StatfsUsed(path) }, OnOver: onOver})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	wo := mk(over, 4<<20, func(o Over, _ Status) { overs <- o })
	wc := mk(calm, 4<<20, func(Over, Status) { t.Error("the folder under its limit was acted on") })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { wo.Run(ctx); close(done) }()
	go wc.Run(ctx)
	deadline := time.Now().Add(10 * time.Second)
	for wo.Status().Counts == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if wo.Status().Counts == 0 {
		t.Fatal("no first count")
	}
	start := time.Now()
	write(t, filepath.Join(over, "grown"), 12<<20)
	write(t, filepath.Join(calm, "grown"), 1<<20)
	select {
	case o := <-overs:
		if o.Folder != "data" || o.Used < 12<<20 || o.By() < 8<<20 {
			t.Fatalf("%+v", o)
		}
		if took := time.Since(start); took > 8*time.Second {
			t.Fatalf("found after %v", took)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("the folder over its limit was not found")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the watcher did not end after it acted")
	}
	if st := wc.Status(); st.Over != nil || st.Used > 2<<20 {
		t.Fatalf("%+v", st)
	}
}
