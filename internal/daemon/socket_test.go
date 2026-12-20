package daemon

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// Making the socket must not change the process's umask, not even briefly:
// every folder and file another goroutine creates meanwhile would get the
// tightened mode (a folder made 0600 can't be entered, which broke tests that
// start daemons in parallel).
func TestListenUnixLeavesTheUmaskAlone(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	root := t.TempDir()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	bad := make(chan int, 1)
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				// Setting the mask it already has tells what it was.
				if prev := syscall.Umask(0o022); prev != 0o022 {
					select {
					case bad <- prev:
					default:
					}
					return
				}
			}
		}()
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sock := filepath.Join(root, "s", "api.socket")
	for i := 0; i < 3000; i++ {
		ln, err := listenUnix(sock, "", false, 0o660, log)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if st, err := os.Stat(sock); err != nil || st.Mode().Perm() != 0o660 {
				t.Errorf("socket mode: %v %v", st, err)
			}
			if c, err := net.Dial("unix", sock); err != nil {
				t.Errorf("dial: %v", err)
			} else {
				c.Close()
			}
		}
		ln.Close()
		if _, err := os.Lstat(sock); err == nil {
			t.Fatal("the socket stays after Close")
		}
	}
	close(stop)
	wg.Wait()
	select {
	case m := <-bad:
		t.Fatalf("the umask was %#o while the socket was made", m)
	default:
	}
	if entries, _ := os.ReadDir(filepath.Dir(sock)); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
}

// longSocketDir makes a folder deep enough that a socket named name in it has
// a path of exactly 107 bytes, the longest a Unix socket can have on Linux, so
// a temporary path with a folder in between can't fit.
func longSocketDir(t *testing.T, name string) (dir, sock string) {
	t.Helper()
	root := t.TempDir()
	pad := 107 - len(name) - 1 - len(root) - 1
	if pad < 1 {
		// A long TMPDIR leaves no room: use a short place.
		var err error
		if root, err = os.MkdirTemp("/tmp", "w"); err != nil {
			t.Skipf("no short folder: %v", err)
		}
		t.Cleanup(func() { os.RemoveAll(root) })
		pad = 107 - len(name) - 1 - len(root) - 1
	}
	dir = filepath.Join(root, strings.Repeat("d", pad))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sock = filepath.Join(dir, name)
	if len(sock) != 107 {
		t.Fatalf("path length %d", len(sock))
	}
	return dir, sock
}

// A socket path that fits, but would not with a private folder in between,
// still works when the umask keeps others from writing to the socket while it
// is bound in place.
func TestListenUnixBindsInPlaceWhenThePrivatePathIsTooLong(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	dir, sock := longSocketDir(t, "s.sk")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ln, err := listenUnix(sock, "", false, 0o660, log)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(sock); err != nil || st.Mode().Perm() != 0o660 {
		t.Errorf("socket mode: %v %v", st, err)
	}
	if c, err := net.Dial("unix", sock); err != nil {
		t.Errorf("dial: %v", err)
	} else {
		c.Close()
	}
	ln.Close()
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
}

// The same path under a umask that would let others connect before the mode is
// set is refused, with the path and the reason, and nothing is made.
func TestListenUnixRefusesAnOpenUmaskWhenThePrivatePathIsTooLong(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, um := range []int{0o000, 0o002, 0o020} {
		old := syscall.Umask(um)
		dir, sock := longSocketDir(t, "s.sk")
		ln, err := listenUnix(sock, "", false, 0o660, log)
		syscall.Umask(old)
		if err == nil {
			ln.Close()
			t.Fatalf("umask %#o: no error", um)
		}
		if !strings.Contains(err.Error(), sock) || !strings.Contains(err.Error(), "umask") {
			t.Errorf("umask %#o: the error doesn't say what and why: %v", um, err)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("umask %#o: left behind: %v", um, entries)
		}
	}
}

// A umask that can't be read is no reason to risk it.
func TestListenUnixRefusesWhenTheUmaskIsUnknown(t *testing.T) {
	defer func(f func() (int, error)) { readUmask = f }(readUmask)
	readUmask = func() (int, error) { return 0, errors.New("no proc") }
	_, sock := longSocketDir(t, "s.sk")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ln, err := listenUnix(sock, "", false, 0o660, log)
	if err == nil {
		ln.Close()
		t.Fatal("no error")
	}
	if !strings.Contains(err.Error(), sock) {
		t.Errorf("the error doesn't name the socket: %v", err)
	}
}

// The umask is read as the process has it.
func TestProcUmask(t *testing.T) {
	old := syscall.Umask(0o027)
	defer syscall.Umask(old)
	m, err := procUmask()
	if err != nil || m != 0o027 {
		t.Fatalf("procUmask = %#o, %v", m, err)
	}
	if now := syscall.Umask(0o027); now != 0o027 {
		t.Fatalf("reading changed the umask to %#o", now)
	}
}

// The private folder takes 6 bytes of path (".abc/s"), so a name of 6 bytes or
// more, even at the longest path, still uses it and needs no umask.
func TestListenUnixTheLongestPathWithAUsualNameUsesThePrivateFolder(t *testing.T) {
	old := syscall.Umask(0) // would be refused if bound in place
	defer syscall.Umask(old)
	_, sock := longSocketDir(t, "a.sock")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ln, err := listenUnix(sock, "", false, 0o660, log)
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
}

// A path that nothing could connect to is refused, not linked into place.
func TestListenUnixRefusesAPathOverTheLimit(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	dir, _ := longSocketDir(t, "s.sk")
	sock := filepath.Join(dir, "s.soc")
	if len(sock) != 108 {
		t.Fatalf("path length %d", len(sock))
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ln, err := listenUnix(sock, "", false, 0o660, log)
	if err == nil {
		ln.Close()
		t.Fatal("no error")
	}
	if !strings.Contains(err.Error(), sock) {
		t.Errorf("the error doesn't name the socket: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("left behind: %v", entries)
	}
}
