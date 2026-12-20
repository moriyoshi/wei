package system

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func names(sigs []Signal) string {
	var s []string
	for _, x := range sigs {
		s = append(s, x.Name)
	}
	return strings.Join(s, ",")
}

func TestCheckHost(t *testing.T) {
	debian := "ID=debian\nNAME=\"Debian GNU/Linux\"\nPRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\n"
	incusos := "ID=incus-os\nNAME=\"IncusOS\"\nPRETTY_NAME=\"IncusOS\"\nIMAGE_ID=incus-os\n"
	live := func(ours bool, name string) func(context.Context, string) ProbeResult {
		return func(context.Context, string) ProbeResult { return ProbeResult{Live: true, Ours: ours, Name: name} }
	}
	tests := []struct {
		name    string
		files   map[string]string
		dirs    []string
		socket  bool
		probe   func(context.Context, string) ProbeResult
		dir     DirState
		refuse  bool
		signals string // genuine signal names
	}{
		{name: "plain Debian", files: map[string]string{"etc/os-release": debian}, dir: DirAbsent},
		{name: "IncusOS os-release in /etc", files: map[string]string{"etc/os-release": incusos}, dir: DirAbsent, refuse: true, signals: "os-release"},
		{name: "IncusOS os-release only in /usr/lib", files: map[string]string{"usr/lib/os-release": incusos, "etc/os-release": debian}, dir: DirAbsent, refuse: true, signals: "os-release"},
		{name: "spoofed name but incus-osd present", files: map[string]string{"etc/os-release": debian, "usr/sbin/incus-osd": ""}, dir: DirAbsent, refuse: true, signals: "incus-osd"},
		{name: "unit file only", files: map[string]string{"etc/os-release": debian, "usr/lib/systemd/system/incus-osd.service": "[Unit]"}, dir: DirAbsent, refuse: true, signals: "incus-osd"},
		{name: "renamed os-release but real state dir", files: map[string]string{"etc/os-release": debian, "var/lib/incus-os/state.txt": "{}"}, dir: DirForeign, refuse: true, signals: "state-dir"},
		{name: "real keys directory", files: map[string]string{"etc/os-release": debian, "var/lib/incus-os/keys/recovery.root.key": "k"}, dir: DirForeign, refuse: true, signals: "state-dir"},
		{name: "TPM auth file", files: map[string]string{"var/lib/incus-os/tpm-auth.pem": "k"}, dir: DirForeign, refuse: true, signals: "state-dir"},
		{name: "our marker alone", files: map[string]string{"etc/os-release": debian, "var/lib/incus-os/.wei": `{"product":"wei"}`}, dir: DirOurs},
		{name: "marker of another product", files: map[string]string{"var/lib/incus-os/.wei": `{"product":"something-else"}`}, dir: DirForeign, refuse: true, signals: "state-dir"},
		{name: "marker with garbage", files: map[string]string{"var/lib/incus-os/.wei": `not json`}, dir: DirForeign, refuse: true, signals: "state-dir"},
		{name: "our marker plus unknown file", files: map[string]string{"var/lib/incus-os/.wei": `{"product":"wei"}`, "var/lib/incus-os/other": "x"}, dir: DirForeign, refuse: true, signals: "state-dir"},
		{name: "our marker plus real state", files: map[string]string{"var/lib/incus-os/.wei": `{"product":"wei"}`, "var/lib/incus-os/state.txt": "{}"}, dir: DirForeign, refuse: true, signals: "state-dir"},
		{name: "empty dir, unmarked", dirs: []string{"var/lib/incus-os"}, dir: DirEmpty},
		{name: "foreign file in dir", files: map[string]string{"var/lib/incus-os/notes.txt": "hi"}, dir: DirForeign, refuse: true, signals: "state-dir"},
		{name: "real incus-osd answers on the socket", files: map[string]string{"etc/os-release": debian}, socket: true, probe: live(false, "IncusOS"), dir: DirAbsent, refuse: true, signals: "socket"},
		{name: "unknown listener on the socket", files: map[string]string{"etc/os-release": debian}, socket: true, probe: live(false, ""), dir: DirAbsent, refuse: true, signals: "socket"},
		{name: "our own daemon on the socket", files: map[string]string{"etc/os-release": debian}, socket: true, probe: live(true, "Debian GNU/Linux"), dir: DirAbsent},
		{name: "stale socket file", files: map[string]string{"etc/os-release": debian}, socket: true, probe: func(context.Context, string) ProbeResult { return ProbeResult{} }, dir: DirAbsent},
		{name: "several signals at once", files: map[string]string{"etc/os-release": incusos, "usr/sbin/incus-osd": "", "var/lib/incus-os/state.txt": "{}"}, dir: DirForeign, refuse: true, signals: "os-release,incus-osd,state-dir"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for f, c := range tt.files {
				writeFile(t, root, f, c)
			}
			for _, d := range tt.dirs {
				_ = os.MkdirAll(filepath.Join(root, d), 0o755)
			}
			if tt.socket {
				writeFile(t, root, strings.TrimPrefix(IncusOSSocket, "/"), "")
			}
			rep := CheckHost(context.Background(), CheckOptions{Root: root, Probe: tt.probe})
			if rep.Dir != tt.dir {
				t.Errorf("dir = %s, want %s", rep.Dir, tt.dir)
			}
			err := rep.Verify()
			if (err != nil) != tt.refuse {
				t.Fatalf("Verify = %v (signals %+v)", err, rep.Signals)
			}
			if tt.refuse {
				var re *RealIncusOSError
				if !asRealIncusOS(err, &re) || !strings.Contains(err.Error(), "refusing") {
					t.Fatalf("err = %v", err)
				}
				if got := names(rep.Genuine()); got != tt.signals {
					t.Fatalf("signals = %q, want %q", got, tt.signals)
				}
			}
		})
	}
}

func asRealIncusOS(err error, target **RealIncusOSError) bool {
	re, ok := err.(*RealIncusOSError)
	if ok {
		*target = re
	}
	return ok
}

func TestProbeSocketAgainstARealListener(t *testing.T) {
	// Relative names keep the paths under the ~108-byte limit for unix sockets
	// however long the test directory is.
	t.Chdir(t.TempDir())
	n := 0
	serve := func(t *testing.T, h http.Handler) string {
		n++
		sock := fmt.Sprintf("s%d.sock", n)
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: h}
		go srv.Serve(ln)
		t.Cleanup(func() { srv.Close() })
		return sock
	}
	ours := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"environment": map[string]any{"os_name": "Debian", EnvironmentKey: "wei dev"}}})
	})
	real := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"environment": map[string]any{"os_name": "IncusOS"}}})
	})
	garbage := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) })

	if got := probeSocket(context.Background(), serve(t, ours)); !got.Live || !got.Ours || got.Name != "Debian" {
		t.Fatalf("ours: %+v", got)
	}
	if got := probeSocket(context.Background(), serve(t, real)); !got.Live || got.Ours || got.Name != "IncusOS" {
		t.Fatalf("real: %+v", got)
	}
	if got := probeSocket(context.Background(), serve(t, garbage)); !got.Live || got.Ours {
		t.Fatalf("garbage: %+v", got)
	}
	// A stale socket file: bound, then closed without unlinking.
	stale := "stale.sock"
	ln, _ := net.Listen("unix", stale)
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	if got := probeSocket(context.Background(), stale); got.Live {
		t.Fatalf("stale: %+v", got)
	}
}

func TestEnsureAndWithdrawMarker(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, IncusOSStateDir)
	check := func() HostReport { return CheckHost(context.Background(), CheckOptions{Root: root}) }

	if err := EnsureMarker(root, check()); err != nil {
		t.Fatal(err)
	}
	if r := check(); r.Dir != DirOurs || r.Verify() != nil {
		t.Fatalf("after ensure: %+v", r)
	}
	b, _ := os.ReadFile(filepath.Join(dir, markerName))
	if !strings.Contains(string(b), "wei") || !strings.Contains(string(b), "not a real IncusOS") {
		t.Fatalf("marker = %s", b)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
	// Idempotent.
	if err := EnsureMarker(root, check()); err != nil {
		t.Fatal(err)
	}
	// Withdraw removes exactly ours.
	if err := WithdrawMarker(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory still there: %v", err)
	}
	if err := WithdrawMarker(root); err != nil {
		t.Fatalf("withdraw of nothing: %v", err)
	}

	// An empty unmarked directory is adopted.
	_ = os.MkdirAll(dir, 0o755)
	if err := EnsureMarker(root, check()); err != nil || check().Dir != DirOurs {
		t.Fatalf("adopt: %v %+v", err, check())
	}
	_ = WithdrawMarker(root)

	// A real or foreign directory is never touched.
	_ = os.MkdirAll(dir, 0o755)
	writeFile(t, root, "var/lib/incus-os/state.txt", "{}")
	if err := EnsureMarker(root, check()); err == nil {
		t.Fatal("wrote a marker into a real IncusOS state directory")
	}
	if _, err := os.Stat(filepath.Join(dir, markerName)); err == nil {
		t.Fatal("marker exists")
	}
	if err := WithdrawMarker(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.txt")); err != nil {
		t.Fatal("withdraw removed a real file")
	}
	// Our marker next to anything else: not ours to remove either.
	writeFile(t, root, "var/lib/incus-os/.wei", `{"product":"wei"}`)
	if err := WithdrawMarker(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.txt")); err != nil {
		t.Fatal("withdraw removed state next to our marker")
	}
}
