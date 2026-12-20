package guest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// fakeTmpfs stands in for the system's mount (a test does not run as root): a "mount" is a record, so that what the projector asks
// of the system can be checked.
type fakeTmpfs struct {
	mu      sync.Mutex
	mounted map[string]bool
	failOn  bool
}

func (f *fakeTmpfs) ops(windows bool) projectorOps {
	f.mu.Lock()
	if f.mounted == nil {
		f.mounted = map[string]bool{}
	}
	f.mu.Unlock()
	return projectorOps{
		windows: windows,
		tmpfs:   !windows,
		mountTmpfs: func(path string, size int) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.failOn {
				return errors.New("operation not permitted")
			}
			f.mounted[path] = true
			return nil
		},
		isTmpfs: func(path string) bool { f.mu.Lock(); defer f.mu.Unlock(); return f.mounted[path] },
		unmount: func(path string) error { f.mu.Lock(); defer f.mu.Unlock(); delete(f.mounted, path); return nil },
		lookup:  func(string) (int, int, error) { return os.Getuid(), os.Getgid(), nil },
		chown:   func(string, int, int) error { return nil },
	}
}

func newTestProjector(t *testing.T, ft *fakeTmpfs) (*projector, string) {
	t.Helper()
	root := t.TempDir()
	p := newProjector(filepath.Join(root, "state"), ft.ops(false))
	return p, root
}

func proj(kind, path string, kv ...string) api.VolumeProjection {
	in := api.VolumeProjection{Kind: kind, Path: path}
	for i := 0; i+1 < len(kv); i += 2 {
		in.Files = append(in.Files, api.VolumeProjectionFile{Name: kv[i], Data: []byte(kv[i+1])})
	}
	return in
}

// checkPath makes a path a test may write under: the tests' own temp directory is below /tmp, which is not a system directory.
func readText(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestProjectionLayoutIsKubernetesStyle(t *testing.T) {
	p, root := newTestProjector(t, &fakeTmpfs{})
	dir := filepath.Join(root, "etc-app")
	out, err := p.project("app", proj("config", dir, "app.yml", "a: 1\n", "other", "x"))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Changed || out.Files != 2 || out.Bytes != 6 || out.Tmpfs {
		t.Fatalf("answer: %+v", out)
	}
	if l, _ := os.Readlink(filepath.Join(dir, "app.yml")); l != "..data/app.yml" {
		t.Fatalf("app.yml links to %q", l)
	}
	data, err := os.Readlink(filepath.Join(dir, "..data"))
	if err != nil || !strings.HasPrefix(data, "..") {
		t.Fatalf("..data -> %q (%v)", data, err)
	}
	if got := readText(t, filepath.Join(dir, "app.yml")); got != "a: 1\n" {
		t.Fatalf("content %q", got)
	}
	// The files are read-only for everybody and owned by nobody but the writer: 0444.
	fi, _ := os.Stat(filepath.Join(dir, "app.yml"))
	if fi.Mode().Perm() != 0o444 {
		t.Fatalf("mode %v, want 0444", fi.Mode().Perm())
	}
	// The same contents again: nothing is written.
	out, err = p.project("app", proj("config", dir, "other", "x", "app.yml", "a: 1\n"))
	if err != nil || out.Changed {
		t.Fatalf("again: %+v, %v", out, err)
	}
	// New contents: a new directory, the old one is gone, a removed key's link is gone, a new key has its link.
	out, err = p.project("app", proj("config", dir, "app.yml", "a: 2\n", "third", "t"))
	if err != nil || !out.Changed {
		t.Fatalf("update: %+v, %v", out, err)
	}
	if got := readText(t, filepath.Join(dir, "app.yml")); got != "a: 2\n" {
		t.Fatalf("content after update %q", got)
	}
	if _, err := os.Lstat(filepath.Join(dir, "other")); err == nil {
		t.Fatal("the link of a removed key is still there")
	}
	if got := readText(t, filepath.Join(dir, "third")); got != "t" {
		t.Fatalf("third %q", got)
	}
	ents, _ := os.ReadDir(dir)
	n := 0
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "..") && e.Name() != "..data" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d version directories are left, want 1: %v", n, ents)
	}
}

// A reader that resolves ..data once sees one version and never a mix; a reader that opens a key never fails and never reads a part
// of a file, however fast the versions change.
func TestAReaderNeverSeesAHalfWrittenSet(t *testing.T) {
	p, root := newTestProjector(t, &fakeTmpfs{})
	dir := filepath.Join(root, "swap")
	val := func(i int) string { return fmt.Sprintf("%08d", i) }
	big := func(i int) string { return strings.Repeat(val(i), 4096) } // 32 KiB: more than a single write is guaranteed to be atomic
	if _, err := p.project("v", proj("config", dir, "a", big(0), "b", big(0))); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	var wg sync.WaitGroup
	var bad atomic.Value
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				ver, err := os.Readlink(filepath.Join(dir, "..data"))
				if err != nil {
					bad.Store("..data unreadable: " + err.Error())
					return
				}
				a, errA := os.ReadFile(filepath.Join(dir, ver, "a"))
				b, errB := os.ReadFile(filepath.Join(dir, ver, "b"))
				if errA != nil || errB != nil {
					// The version may have been removed since the link was read (one swap later): that is the reader's retry, as in
					// Kubernetes; but a version that exists must be whole.
					if _, err := os.Stat(filepath.Join(dir, ver)); err == nil {
						bad.Store(fmt.Sprintf("version %s exists but a file is missing: %v %v", ver, errA, errB))
						return
					}
					continue
				}
				if !bytes.Equal(a, b) || len(a) != 8*4096 || strings.Count(string(a), string(a[:8])) != 4096 {
					bad.Store("a mixed or short read in " + ver)
					return
				}
				// A key opened through its link is whole too.
				c, err := os.ReadFile(filepath.Join(dir, "a"))
				if err != nil || len(c) != 8*4096 || strings.Count(string(c), string(c[:8])) != 4096 {
					bad.Store(fmt.Sprintf("a: %d bytes, %v", len(c), err))
					return
				}
			}
		}()
	}
	for i := 1; i <= 150; i++ {
		if _, err := p.project("v", proj("config", dir, "a", big(i), "b", big(i))); err != nil {
			t.Fatal(err)
		}
		if v := bad.Load(); v != nil {
			break
		}
	}
	stop.Store(true)
	wg.Wait()
	if v := bad.Load(); v != nil {
		t.Fatal(v)
	}
}

// What a crashed swap leaves behind (a half-written directory, the temporary link) is cleaned by the next projection, and the files
// that were in place stay readable until then.
func TestACrashedSwapLeavesTheOldSetAndIsCleanedUp(t *testing.T) {
	p, root := newTestProjector(t, &fakeTmpfs{})
	dir := filepath.Join(root, "crash")
	if _, err := p.project("v", proj("config", dir, "a", "old")); err != nil {
		t.Fatal(err)
	}
	// The agent died after it wrote a new directory and before the rename.
	half := filepath.Join(dir, "..20990101_000000.000000000_deadbeef")
	if err := os.Mkdir(half, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(half, "a"), []byte("ne"), 0o600)
	_ = os.Symlink("..20990101_000000.000000000_deadbeef", filepath.Join(dir, dataTmp))
	if got := readText(t, filepath.Join(dir, "a")); got != "old" {
		t.Fatalf("the set in place reads %q", got)
	}
	// A fresh agent (a new process) reads its state and projects again.
	p2 := newProjector(filepath.Join(root, "state"), (&fakeTmpfs{}).ops(false))
	if _, err := p2.project("v", proj("config", dir, "a", "new")); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, filepath.Join(dir, "a")); got != "new" {
		t.Fatalf("after the next projection: %q", got)
	}
	if _, err := os.Lstat(half); err == nil {
		t.Fatal("the half-written directory was not removed")
	}
	if _, err := os.Lstat(filepath.Join(dir, dataTmp)); err == nil {
		t.Fatal("the temporary link was not removed")
	}
}

func TestSecretIsOnATmpfsAndNeverInTheAgentsState(t *testing.T) {
	ft := &fakeTmpfs{}
	p, root := newTestProjector(t, ft)
	dir := filepath.Join(root, "secrets")
	const planted = "hunter2-PLANTED-VALUE"
	out, err := p.project("pw", proj("secret", dir, "token", planted))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Tmpfs || !ft.mounted[dir] || !strings.Contains(out.Protection, "tmpfs") {
		t.Fatalf("a secret must be on a tmpfs: %+v mounted=%v", out, ft.mounted)
	}
	fi, _ := os.Stat(filepath.Join(dir, "token"))
	if fi.Mode().Perm() != 0o400 {
		t.Fatalf("a secret's mode is %v, want 0400", fi.Mode().Perm())
	}
	// An owner and a mode of the member's.
	if out, err = p.project("pw", api.VolumeProjection{Kind: "secret", Path: dir, Mode: "0440", Owner: "root", Files: []api.VolumeProjectionFile{{Name: "token", Data: []byte(planted)}}}); err != nil || !out.Changed {
		t.Fatalf("a new mode is a change: %+v %v", out, err)
	}
	if fi, _ = os.Stat(filepath.Join(dir, "token")); fi.Mode().Perm() != 0o440 {
		t.Fatalf("mode %v, want 0440", fi.Mode().Perm())
	}
	// The agent's own state names the volume and its digest; the value is not in it.
	b, err := os.ReadFile(filepath.Join(root, "state", stateName))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(planted)) || bytes.Contains(b, []byte("hunter2")) {
		t.Fatalf("a secret's value is in the agent's state file: %s", b)
	}
	if err := p.remove("pw"); err != nil {
		t.Fatal(err)
	}
	if ft.mounted[dir] {
		t.Fatal("the tmpfs was not unmounted")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("the mount point the agent made is still there")
	}
}

func TestSecretFailsClosedWhenNoTmpfsCanBeMounted(t *testing.T) {
	ft := &fakeTmpfs{failOn: true}
	p, root := newTestProjector(t, ft)
	dir := filepath.Join(root, "s")
	_, err := p.project("pw", proj("secret", dir, "token", "v"))
	if err == nil || !strings.Contains(err.Error(), "tmpfs") {
		t.Fatalf("got %v, want a refusal that names tmpfs", err)
	}
	if _, err := os.Stat(dir); err == nil {
		ents, _ := os.ReadDir(dir)
		t.Fatalf("something was written: %v", ents)
	}
	var cod errCoded
	if !errors.As(err, &cod) || cod.code != api.CodeUnsupported {
		t.Fatalf("the refusal must be coded unsupported: %#v", err)
	}
}

func TestRevocationRemovesTheFilesAndKeepsWhatIsNotTheAgents(t *testing.T) {
	p, root := newTestProjector(t, &fakeTmpfs{})
	pre := filepath.Join(root, "pre")
	if err := os.Mkdir(pre, 0o755); err != nil { // a directory that was there before: it stays
		t.Fatal(err)
	}
	if _, err := p.project("a", proj("config", pre, "k", "v")); err != nil {
		t.Fatal(err)
	}
	made := filepath.Join(root, "x", "made")
	if _, err := p.project("b", proj("config", made, "k", "v")); err != nil {
		t.Fatal(err)
	}
	if err := p.remove("a"); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(pre); len(ents) != 0 {
		t.Fatalf("files remain in a directory that was there before: %v", ents)
	}
	if err := p.remove("b"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(made); err == nil {
		t.Fatal("the directory the agent made is still there")
	}
	if err := p.remove("never-was"); err != nil {
		t.Fatalf("removing what is not there: %v", err)
	}
	if len(p.list()) != 0 {
		t.Fatalf("still listed: %+v", p.list())
	}
}

func TestProjectionRefusesWhatItShouldNotTouch(t *testing.T) {
	p, root := newTestProjector(t, &fakeTmpfs{})
	own := filepath.Join(root, "has-files")
	_ = os.MkdirAll(own, 0o755)
	_ = os.WriteFile(filepath.Join(own, "mine.txt"), []byte("x"), 0o644)
	file := filepath.Join(root, "afile")
	_ = os.WriteFile(file, []byte("x"), 0o644)
	target := filepath.Join(root, "target")
	_ = os.Mkdir(target, 0o755)
	link := filepath.Join(root, "link")
	_ = os.Symlink(target, link)
	for name, c := range map[string]struct {
		in   api.VolumeProjection
		want string
	}{
		"a directory with files of its own": {proj("config", own, "k", "v"), "empty directory"},
		"a file":                            {proj("config", file, "k", "v"), "not a directory"},
		"a symbolic link":                   {proj("config", filepath.Join(link, "sub"), "k", "v"), "symbolic link"},
		"/etc":                              {proj("config", "/etc/app", "k", "v"), "system directory"},
		"a relative path":                   {proj("config", "rel/path", "k", "v"), "absolute"},
		"a dot dot":                         {proj("config", root+"/a/../b", "k", "v"), "plain absolute"},
		"a key with a slash":                {proj("config", filepath.Join(root, "ok"), "a/b", "v"), "file name"},
		"a key that is ..data":              {proj("config", filepath.Join(root, "ok"), "..data", "v"), "file name"},
		"a key with a bidi override":        {proj("config", filepath.Join(root, "ok"), "evil\u202etxt.exe", "v"), "format character"},
		"a key that is a Windows device":    {proj("config", filepath.Join(root, "ok"), "Con.txt", "v"), "device CON"},
		"a key that is not NFC":             {proj("config", filepath.Join(root, "ok"), "e\u0301.txt", "v"), "normalisation form C"},
		"a key with a trailing dot":         {proj("config", filepath.Join(root, "ok"), "a.", "v"), "ends with a dot"},
		"keys that differ in case only":     {proj("config", filepath.Join(root, "ok"), "A.yml", "v", "a.yml", "w"), "case only"},
		"a bad kind":                        {proj("shared", filepath.Join(root, "ok"), "k", "v"), "config or secret"},
		"a bad mode":                        {api.VolumeProjection{Kind: "config", Path: filepath.Join(root, "ok"), Mode: "999"}, "mode"},
	} {
		if _, err := p.project("t", c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", name, err, c.want)
		}
	}
	// Two volumes can't share a path.
	if _, err := p.project("one", proj("config", filepath.Join(root, "same"), "k", "v")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.project("two", proj("config", filepath.Join(root, "same"), "k", "v")); err == nil || !strings.Contains(err.Error(), "where volume one is") {
		t.Fatalf("a second volume at the same path: %v", err)
	}
	// Too large.
	big := api.VolumeProjection{Kind: "config", Path: filepath.Join(root, "big"), Files: []api.VolumeProjectionFile{{Name: "k", Data: make([]byte, api.MaxVolumeFileBytes+1)}}}
	if _, err := p.project("big", big); err == nil {
		t.Fatal("a file over the limit was taken")
	}
	// The pre-existing directory and its file are untouched by all of the above.
	if readText(t, filepath.Join(own, "mine.txt")) != "x" {
		t.Fatal("a file of the machine's own was changed")
	}
}

// Names that are not ASCII and have spaces are files like any other: written, linked through ..data, read back by the same name, and
// replaced and removed by it, on the Unix layout and on the Windows one.
func TestProjectionHoldsJapaneseNamesWithSpaces(t *testing.T) {
	names := []string{"レコーディング (2).m4a", "設定 ファイル.yml", "party \U0001F389.txt", "\u00e9cole.txt"}
	p, root := newTestProjector(t, &fakeTmpfs{})
	dir := filepath.Join(root, "jp")
	mk := func(suffix string) api.VolumeProjection {
		var kv []string
		for _, n := range names {
			kv = append(kv, n, "v"+suffix+n)
		}
		return proj("config", dir, kv...)
	}
	if _, err := p.project("jp", mk("1")); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if l, _ := os.Readlink(filepath.Join(dir, n)); l != "..data/"+n {
			t.Fatalf("%q links to %q", n, l)
		}
		if got := readText(t, filepath.Join(dir, n)); got != "v1"+n {
			t.Fatalf("%q holds %q", n, got)
		}
	}
	out, err := p.project("jp", mk("2"))
	if err != nil || !out.Changed {
		t.Fatalf("update: %+v %v", out, err)
	}
	for _, n := range names {
		if got := readText(t, filepath.Join(dir, n)); got != "v2"+n {
			t.Fatalf("%q holds %q after the swap", n, got)
		}
	}
	// A key that goes takes its link along.
	less := mk("3")
	less.Files = less.Files[1:]
	if _, err := p.project("jp", less); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, names[0])); err == nil {
		t.Fatalf("the link of %q is still there", names[0])
	}
	if err := p.remove("jp"); err != nil {
		t.Fatal(err)
	}
	// The Windows layout writes plain files under the same names.
	wp := newProjector("", (&fakeTmpfs{}).ops(true))
	wdir := filepath.Join(root, "jpw")
	_ = os.Mkdir(wdir, 0o755)
	win := mk("w")
	win.Path = wdir
	if err := wp.write(win, digestOf(win)); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if got := readText(t, filepath.Join(wdir, n)); got != "vw"+n {
			t.Fatalf("windows: %q holds %q", n, got)
		}
	}
}

func TestProjectionMovesWithItsPath(t *testing.T) {
	p, root := newTestProjector(t, &fakeTmpfs{})
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	if _, err := p.project("v", proj("config", a, "k", "v")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.project("v", proj("config", b, "k", "v")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a); err == nil {
		t.Fatal("the old mount point is still there")
	}
	if readText(t, filepath.Join(b, "k")) != "v" {
		t.Fatal("not at the new path")
	}
}

func TestAnAgentRestartKeepsWhatItProjectedAndRepairsAWipedTmpfs(t *testing.T) {
	ft := &fakeTmpfs{}
	p, root := newTestProjector(t, ft)
	dir := filepath.Join(root, "s")
	in := proj("secret", dir, "k", "v")
	if _, err := p.project("pw", in); err != nil {
		t.Fatal(err)
	}
	p2 := newProjector(filepath.Join(root, "state"), ft.ops(false))
	if len(p2.list()) != 1 {
		t.Fatalf("the restarted agent lost its list: %+v", p2.list())
	}
	out, err := p2.project("pw", in)
	if err != nil || out.Changed {
		t.Fatalf("same files after a restart: %+v %v", out, err)
	}
	// A reboot: the tmpfs is gone with its files; the same push writes them again.
	delete(ft.mounted, dir)
	_ = os.RemoveAll(filepath.Join(dir, dataLink))
	out, err = p2.project("pw", in)
	if err != nil || !out.Changed {
		t.Fatalf("after a reboot: %+v %v", out, err)
	}
	if readText(t, filepath.Join(dir, "k")) != "v" || !ft.mounted[dir] {
		t.Fatal("not restored")
	}
}

// The Windows way: plain files, and two renames. It is plain file code, so it is run here too (the ACL is the system's).
func TestWindowsStyleSwap(t *testing.T) {
	root := t.TempDir()
	var protected []string
	ops := (&fakeTmpfs{}).ops(true)
	ops.protect = func(p string) error { protected = append(protected, p); return nil }
	p := newProjector("", ops)
	dir := filepath.Join(root, "w")
	// checkMountPath wants a Windows path on Windows: call the writing part, which takes the path as it is.
	in := proj("secret", dir, "k", "v1")
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("fresh")
	}
	_ = os.Mkdir(dir, 0o755)
	if err := p.write(in, digestOf(in)); err != nil {
		t.Fatal(err)
	}
	if readText(t, filepath.Join(dir, "k")) != "v1" {
		t.Fatal("not written")
	}
	in2 := proj("secret", dir, "k", "v2", "j", "w")
	if err := p.write(in2, digestOf(in2)); err != nil {
		t.Fatal(err)
	}
	if readText(t, filepath.Join(dir, "k")) != "v2" || readText(t, filepath.Join(dir, "j")) != "w" {
		t.Fatal("not swapped")
	}
	for _, d := range []string{dir + ".new", dir + ".old"} {
		if _, err := os.Stat(d); err == nil {
			t.Fatalf("%s is left", d)
		}
	}
	if len(protected) != 2 {
		t.Fatalf("the folder of a secret is restricted before it is filled: %v", protected)
	}
	if err := checkMountPath(true, `C:\Windows\x`); err == nil {
		t.Fatal("a system folder was accepted")
	}
	if err := checkMountPath(true, `C:\ProgramData\app\secrets`); err != nil {
		t.Fatal(err)
	}
	if err := checkMountPath(true, `C:\a\..\b`); err == nil {
		t.Fatal("dot dot accepted")
	}
	if err := checkMountPath(true, "/mnt/x"); err == nil {
		t.Fatal("a Unix path on Windows")
	}
}
