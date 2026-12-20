package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// winExec is a Windows guest as the host sees it through Incus: it records
// what was run and written, and answers like a machine without the agent.
type winExec struct {
	mu      sync.Mutex
	execs   [][]string
	writes  []winWrite
	install int
}

type winWrite struct {
	Path string
	Data []byte
	Meta FileMeta
}

func (e *winExec) Exec(_ context.Context, _ string, cmd Command, _ IO) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.execs = append(e.execs, cmd.Argv)
	if len(cmd.Argv) > 1 && cmd.Argv[1] == "install" {
		return e.install, nil
	}
	return 127, nil
}

func (e *winExec) WriteFile(_ context.Context, _ string, path string, r io.Reader, meta FileMeta) error {
	b, _ := io.ReadAll(r)
	e.mu.Lock()
	e.writes = append(e.writes, winWrite{path, b, meta})
	e.mu.Unlock()
	return nil
}

func (e *winExec) ReadFile(context.Context, string, string, int64) ([]byte, error) {
	return nil, ErrNotExist
}

func winManager(ex Executor, os api.GuestOS) *Manager {
	return NewManager(ex,
		WithBinaryFor(func(g api.GuestOS) ([]byte, error) { return []byte("binary for " + string(g)), nil }),
		WithGuestOS(func(context.Context, string) (api.GuestOS, error) { return os, nil }))
}

// A Windows machine gets the Windows agent, in the Windows folder, written with
// no owner (the file service there can't set one), and the install run from the
// file it was written to. A failed install removes the file with Windows's own
// command.
func TestEnsureOnWindowsUsesItsLayout(t *testing.T) {
	ex := &winExec{install: 126}
	_, _, err := winManager(ex, api.OSWindows).Ensure(context.Background(), "win")
	if !errors.Is(err, ErrCannotRun) || !strings.Contains(err.Error(), "security software") {
		t.Fatalf("%v", err)
	}
	if len(ex.writes) != 1 {
		t.Fatalf("writes: %+v", ex.writes)
	}
	w := ex.writes[0]
	if string(w.Data) != "binary for windows" {
		t.Errorf("wrote %q", w.Data)
	}
	if !strings.HasPrefix(w.Path, "C:/Program Files/wei-agent/wei-agent.new-") || !strings.HasSuffix(w.Path, ".exe") || strings.Contains(w.Path, `\`) {
		t.Errorf("path %q", w.Path)
	}
	if w.Meta.UID != -1 || w.Meta.GID != -1 {
		t.Errorf("owner %d:%d: a Windows file has none", w.Meta.UID, w.Meta.GID)
	}
	lay := api.LayoutFor(api.OSWindows)
	// A Windows machine first tries the long session (`mux`); a machine
	// without the agent answers 127 and the file itself is asked.
	if got := ex.execs[0]; len(got) != 2 || got[0] != lay.InstallPath || got[1] != "mux" {
		t.Errorf("session start %q", got)
	}
	if got := ex.execs[1]; len(got) != 3 || got[0] != lay.InstallPath || got[1] != "version" {
		t.Errorf("version check %q", got)
	}
	tmp := strings.ReplaceAll(w.Path, "/", `\`)
	// After the probe of the layout of the name before wei (its mux and version).
	leg := api.LegacyLayoutFor(api.OSWindows)
	if got := ex.execs[2]; len(got) != 2 || got[0] != leg.InstallPath || got[1] != "mux" {
		t.Errorf("legacy session start %q", got)
	}
	if got := ex.execs[3]; len(got) != 3 || got[0] != leg.InstallPath || got[1] != "version" {
		t.Errorf("legacy version check %q", got)
	}
	if got := ex.execs[4]; len(got) != 2 || got[0] != tmp || got[1] != "install" {
		t.Errorf("install %q, want %q", got, tmp)
	}
	last := ex.execs[len(ex.execs)-1]
	if len(last) != 7 || !strings.HasSuffix(strings.ToLower(last[0]), `\cmd.exe`) || last[len(last)-1] != tmp {
		t.Errorf("clean-up %q", last)
	}
	if strings.Contains(strings.Join(last, " "), "rm") {
		t.Errorf("clean-up uses rm: %q", last)
	}
}

// A Linux machine is unchanged by the Windows work: the same paths, the same
// owner, rm.
func TestEnsureOnLinuxIsUnchanged(t *testing.T) {
	ex := &winExec{install: 126}
	_, _, err := winManager(ex, api.OSLinux).Ensure(context.Background(), "web")
	if !errors.Is(err, ErrCannotRun) {
		t.Fatalf("%v", err)
	}
	w := ex.writes[0]
	if !strings.HasPrefix(w.Path, api.InstallPath+".new-") || w.Meta.UID != 0 || w.Meta.GID != 0 || string(w.Data) != "binary for linux" {
		t.Errorf("%+v", w)
	}
	last := ex.execs[len(ex.execs)-1]
	if len(last) != 3 || last[0] != "rm" || last[1] != "-f" {
		t.Errorf("clean-up %q", last)
	}
}

// The system is Incus's to say. If the host can't find out, nothing is written:
// guessing Linux would put an ELF file on a Windows machine.
func TestEnsureWithoutKnowingTheSystemWritesNothing(t *testing.T) {
	ex := &winExec{}
	m := NewManager(ex, WithGuestOS(func(context.Context, string) (api.GuestOS, error) {
		return "", errors.New("incus is away")
	}))
	if _, _, err := m.Ensure(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "incus is away") {
		t.Fatalf("%v", err)
	}
	if len(ex.writes)+len(ex.execs) != 0 {
		t.Errorf("did something: %+v %v", ex.writes, ex.execs)
	}
}

// What the guest says about itself never changes which agent is written.
func TestTheGuestCannotChooseItsOwnSystem(t *testing.T) {
	ex := &winExec{install: 126}
	m := winManager(ex, api.OSLinux)
	if _, _, err := m.Ensure(context.Background(), "web"); !errors.Is(err, ErrCannotRun) {
		t.Fatal(err)
	}
	// Even a reply that claims to be Windows doesn't matter: no reply is read
	// to decide this.
	info := `{"api_version":1,"init":"scm","os":{"id":"windows"}}`
	var in api.Info
	if err := json.Unmarshal([]byte(info), &in); err != nil {
		t.Fatal(err)
	}
	if _, err := validInfo(&in); err != nil {
		t.Fatal(err)
	}
	if string(ex.writes[0].Data) != "binary for linux" {
		t.Errorf("%q", ex.writes[0].Data)
	}
}

func TestFilePathIsWithForwardSlashesOnlyOnWindows(t *testing.T) {
	w, l := api.LayoutFor(api.OSWindows), api.LayoutFor(api.OSLinux)
	if got := w.FilePath(`C:\a b\c.exe`); got != "C:/a b/c.exe" {
		t.Errorf("%q", got)
	}
	if got := l.FilePath(`/a\b`); got != `/a\b` {
		t.Errorf("%q", got)
	}
}

// What a Windows guest says is bounded and printable like the rest, whatever
// the bytes, and the host never opens a path from it. Seeds are the real shapes.
func FuzzWindowsGuestReplies(f *testing.F) {
	for _, seed := range []string{`{"agent_version":"1","api_version":1,"exe_sha256":"` + strings.Repeat("a", 64) + `","exe_path":"C:\\Program Files\\wei-agent\\wei-agent.exe","init":"scm","hostname":"WIN-ABC","os":{"id":"windows","name":"Windows Server 2025 Standard","version":"10.0.26100","kernel":"10.0.26100.1"},"interfaces":[{"name":"Ethernet","mac":"10:66:6a:00:00:01","addresses":["10.0.0.5/24"]}]}`,
		`{"name":"vagrant","uid":0,"gid":0,"home":"C:\\Users\\vagrant","shell":"powershell","sudo":{"available":true,"configured":true,"detail":"member of Administrators"}}`,
		`{"dest":"C:\\Users\\vagrant\\x","files":1,"dirs":0,"bytes":5}`,
		`{"width":1920,"height":1080,"revision":3,"windows":[{"id":1,"title":"Untitled - Notepad","app_id":"notepad","x":10,"y":10,"width":800,"height":600,"process":"notepad.exe","pid":4242,"app":"lnk.0123456789abcdef01234567","app_match":"exe"},{"id":2,"parent_id":1,"modal":true,"title":"Save as","x":50,"y":50,"width":400,"height":300,"focused":true,"last_use":2,"process":"notepad.exe","pid":4242,"app_also":["lnk.aa","lnk.bb"],"app_match":"exe"}]}`,
		`{"shares":[{"tag":"incus_provision-folder-0","mount_point":"C:\\vagrant","mounted":true},{"tag":"incus_x","mount_point":"Z:","error":"stopped"}]}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		var info api.Info
		if json.Unmarshal([]byte(s), &info) == nil {
			if out, err := validInfo(&info); err == nil {
				for _, v := range []string{out.ExePath, out.Hostname, out.Arch, out.OS.Name, out.OS.PrettyName, out.OS.Version, out.OS.Kernel} {
					checkPrintable(t, v)
				}
			}
		}
		var us api.UserStatus
		if json.Unmarshal([]byte(s), &us) == nil {
			if out, err := validUserStatus(&us, us.Name); err == nil {
				for _, v := range []string{out.Home, out.Shell, out.Sudo.Detail, out.SSH.Detail} {
					checkPrintable(t, v)
				}
			}
		}
		var ss api.ShareStatus
		if json.Unmarshal([]byte(s), &ss) == nil {
			if out, err := validShareStatus(&ss); err == nil {
				for _, sh := range out.Shares {
					checkPrintable(t, sh.Error)
					if !api.ValidMountTag(sh.Tag) {
						t.Fatalf("tag %q", sh.Tag)
					}
					if again, err := api.NormalizeWindowsMountPoint(sh.MountPoint); err != nil || again != sh.MountPoint {
						t.Fatalf("mount point %q is not in its one form", sh.MountPoint)
					}
				}
			}
		}
		var dw api.DesktopWindows
		if json.Unmarshal([]byte(s), &dw) == nil {
			if out, err := validDesktopWindows(&dw); err == nil {
				for _, w := range out.Windows {
					checkPrintable(t, w.Title)
					checkPrintable(t, w.Process)
				}
			}
		}
		var fr api.FilesResult
		if json.Unmarshal([]byte(s), &fr) == nil {
			if out, err := validFilesResult(&fr); err == nil {
				checkPrintable(t, out.Dest)
			}
		}
	})
}

func checkPrintable(t *testing.T, s string) {
	t.Helper()
	if !utf8.ValidString(s) || bytes.ContainsFunc([]byte(s), func(r rune) bool { return r < ' ' || r == 0x7f }) {
		t.Fatalf("not printable: %q", s)
	}
}

// What the Windows helper says of windows (a dialog that blocks its parent, a
// window that fits two start menu entries) is accepted as it is, and the numbers
// the guest makes up are checked.
func TestWindowsDesktopRepliesAreAccepted(t *testing.T) {
	var dw api.DesktopWindows
	if err := json.Unmarshal([]byte(`{"width":1920,"height":1080,"revision":3,"windows":[
	  {"id":1,"title":"Untitled - Notepad","app_id":"notepad","x":10,"y":10,"width":800,"height":600,"process":"notepad.exe","pid":4242,"app":"lnk.0123456789abcdef01234567","app_match":"exe"},
	  {"id":4294967295,"parent_id":1,"modal":true,"title":"Save as\u0000","x":-8,"y":50,"width":400,"height":300,"focused":true,"process":"notepad.exe","pid":4242,"app_also":["lnk.aa","lnk.bb"],"app_match":"exe"}]}`), &dw); err != nil {
		t.Fatal(err)
	}
	out, err := validDesktopWindows(&dw)
	if err != nil || len(out.Windows) != 2 || !out.Windows[1].Modal || out.Windows[1].ParentID != 1 || out.Windows[1].ID != 4294967295 {
		t.Fatalf("%+v %v", out, err)
	}
	if strings.ContainsRune(out.Windows[1].Title, 0) {
		t.Error("a NUL in a title")
	}
	// A link to applications without a level is refused: the guest must say how sure it is.
	dw.Windows[1].AppMatch = ""
	if _, err := validDesktopWindows(&dw); err == nil {
		t.Error("accepted")
	}
}
