package guest

import (
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func TestValidateShares(t *testing.T) {
	ok := api.ShareConfig{Shares: []api.Share{
		{Tag: "incus_provision-folder-0", MountPoint: "c:/vagrant/", UID: 1000, GID: 1000},
		{Tag: "incus_provision-folder-1", MountPoint: `Z:`, UID: 0, GID: 0},
	}}
	if err := validateShares(&ok); err != nil {
		t.Fatal(err)
	}
	if ok.Shares[0].MountPoint != `C:\vagrant` || ok.Shares[1].MountPoint != "Z:" {
		t.Errorf("%+v", ok.Shares)
	}
	bad := map[string]api.ShareConfig{
		"tag":       {Shares: []api.Share{{Tag: "provision-x", MountPoint: `C:\a`}}},
		"tag2":      {Shares: []api.Share{{Tag: "incus_a b", MountPoint: `C:\a`}}},
		"point":     {Shares: []api.Share{{Tag: "incus_a", MountPoint: `/data`}}},
		"uid":       {Shares: []api.Share{{Tag: "incus_a", MountPoint: `C:\a`, UID: -1}}},
		"dup tag":   {Shares: []api.Share{{Tag: "incus_a", MountPoint: `C:\a`}, {Tag: "incus_a", MountPoint: `C:\b`}}},
		"dup point": {Shares: []api.Share{{Tag: "incus_a", MountPoint: `C:\a`}, {Tag: "incus_b", MountPoint: `c:/A/`}}},
	}
	for name, cfg := range bad {
		if err := validateShares(&cfg); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := validateShares(&api.ShareConfig{Shares: make([]api.Share, 65)}); err == nil {
		t.Error("65 shares")
	}
}

func TestVirtiofsArgs(t *testing.T) {
	got := virtiofsArgs(api.Share{Tag: "incus_f", MountPoint: `C:\vagrant`, UID: 1000, GID: 1001})
	if strings.Join(got, " ") != `-t incus_f -m C:\vagrant -o 1000:1001` {
		t.Errorf("%q", got)
	}
}

func TestParseServiceBinary(t *testing.T) {
	for in, want := range map[string]string{
		`"C:\Program Files\Virtio-Win\VioFS\virtiofs.exe"`:    `C:\Program Files\Virtio-Win\VioFS\virtiofs.exe`,
		`"C:\Program Files\Virtio-Win\VioFS\VIRTIOFS.EXE" -x`: `C:\Program Files\Virtio-Win\VioFS\VIRTIOFS.EXE`,
		`C:\VioFS\virtiofs.exe -svc`:                          `C:\VioFS\virtiofs.exe`,
		`"C:\Windows\System32\cmd.exe" /c virtiofs.exe`:       "",
		`virtiofs.exe`:                    "",
		`"\\server\share\virtiofs.exe"`:   "",
		`"C:\a\..\virtiofs.exe"`:          `C:\a\..\virtiofs.exe`, // a path with .. is a path; the file must exist
		`"C:/Program Files/virtiofs.exe"`: "",
		`"C:\x\notvirtiofs.exe"`:          "",
		``:                                "",
		`"C:\unterminated\virtiofs.exe`:   "",
	} {
		got, ok := parseServiceBinary(in)
		if (want == "") == ok || got != want {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
}

func TestFindVirtiofsNeverUsesPATH(t *testing.T) {
	only := func(files ...string) func(string) bool {
		return func(p string) bool { return slices.Contains(files, p) }
	}
	svc := `"D:\drivers\virtiofs.exe" -s`
	if p, err := findVirtiofs(svc, only(`D:\drivers\virtiofs.exe`, virtiofsDefaultPath)); err != nil || p != `D:\drivers\virtiofs.exe` {
		t.Errorf("the registration comes first: %q %v", p, err)
	}
	if p, err := findVirtiofs(svc, only(virtiofsDefaultPath)); err != nil || p != virtiofsDefaultPath {
		t.Errorf("the known folder: %q %v", p, err)
	}
	if p, err := findVirtiofs("", only("virtiofs.exe", `C:\Windows\System32\virtiofs.exe`)); err == nil {
		t.Errorf("found %q by some other way", p)
	} else if !strings.Contains(err.Error(), "WinFsp") {
		t.Errorf("the message doesn't say what to install: %v", err)
	}
}

func TestMountAttempt(t *testing.T) {
	has := map[string]bool{`C:\data`: true, `C:\data\d`: true}
	exists := func(p string) bool { return has[p] }
	empty := func(string) bool { return true }
	fresh := func(string) bool { return false }
	if got := mountAttempt("Z:", 1, exists, empty, fresh); got != nil {
		t.Errorf("a drive letter: %v", got)
	}
	if got := mountAttempt(`C:\data\d`, 0, exists, empty, fresh); len(got) != 0 {
		t.Errorf("0: %v", got)
	}
	if got := mountAttempt(`C:\data\d`, 1, exists, empty, fresh); len(got) != 1 || got[0] != `remove C:\data\d` {
		t.Errorf("1: %v", got)
	}
	if got := mountAttempt(`C:\data\new`, 2, exists, empty, fresh); len(got) != 1 || got[0] != `mkdir C:\data\new` {
		t.Errorf("2: %v", got)
	}
	if got := mountAttempt(`C:\no\such\x`, 0, exists, empty, fresh); len(got) != 1 || got[0] != `mkdirall C:\no\such` {
		t.Errorf("parent: %v", got)
	}
	if got := mountAttempt(`C:\data\d`, 4, exists, empty, fresh); len(got) != 1 {
		t.Errorf("the tries go round: %v", got)
	}
}

func TestMountAttemptRemovesAStaleMountPointAtOnce(t *testing.T) {
	// A stale mount point reads as absent (exists is false), so the plain steps
	// would make it: it has to go on the first try, and before any other step.
	has := map[string]bool{`C:\`: true}
	exists := func(p string) bool { return has[p] }
	empty := func(string) bool { return false }
	stale := func(p string) bool { return p == `C:\vagrant` }
	for n := 0; n < 3; n++ {
		if got := mountAttempt(`C:\vagrant`, n, exists, empty, stale); len(got) != 1 || got[0] != `remove C:\vagrant` {
			t.Errorf("try %d: %v", n, got)
		}
	}
}

func TestTailBufferAndBackoff(t *testing.T) {
	b := &tailBuffer{max: 8}
	b.Write([]byte("hello "))
	b.Write([]byte("brave new world\n"))
	if b.String() != "w world" && b.String() != "ew world" {
		t.Errorf("%q", b.String())
	}
	if backoff(0) != 1 || backoff(1) != 2 || backoff(4) != 16 || backoff(9) != 30 {
		t.Error("backoff")
	}
}

// The service's command line comes from the registry of the machine: whatever
// it says, the result is an absolute path on a drive to a file called
// virtiofs.exe, or nothing.
func FuzzParseServiceBinary(f *testing.F) {
	for _, s := range []string{`"C:\Program Files\Virtio-Win\VioFS\virtiofs.exe" -x`, `C:\a\virtiofs.exe`, `"\\?\C:\virtiofs.exe"`, `"C:/virtiofs.exe"`, `cmd /c virtiofs.exe`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		p, ok := parseServiceBinary(s)
		if !ok {
			return
		}
		i := strings.LastIndexByte(p, '\\')
		if len(p) < 4 || p[1] != ':' || p[2] != '\\' || strings.ContainsAny(p, "/\x00") || !strings.EqualFold(p[i+1:], "virtiofs.exe") {
			t.Fatalf("%q -> %q", s, p)
		}
	})
}

func FuzzValidateShares(f *testing.F) {
	f.Add("incus_provision-folder-0", `C:/vagrant`, 1000, 1000)
	f.Add("incus_x", `Z:`, 0, 0)
	f.Add("../x", `C:\..\x`, -1, 1<<40)
	f.Fuzz(func(t *testing.T, tag, mp string, uid, gid int) {
		cfg := api.ShareConfig{Shares: []api.Share{{Tag: tag, MountPoint: mp, UID: uid, GID: gid}}}
		if validateShares(&cfg) != nil {
			return
		}
		s := cfg.Shares[0]
		if !api.ValidMountTag(s.Tag) || s.UID < 0 || s.GID < 0 {
			t.Fatalf("%+v", s)
		}
		// What is started is built from checked parts only.
		args := virtiofsArgs(s)
		for _, a := range args {
			if strings.ContainsAny(a, "\x00\n\r\"") {
				t.Fatalf("%q", args)
			}
		}
	})
}

// A shared volume that a Windows machine is a member of reaches the agent as a share like a folder: the tag of the volume's device (it
// is hashed when the name is long) and a mount point in the volumes folder or the one the member names.
func TestSharesOfVolumesAreValid(t *testing.T) {
	long := "provision-vol-" + strings.Repeat("v", 40)
	cfg := api.ShareConfig{Shares: []api.Share{
		{Tag: api.MountTag("provision-vol-data"), MountPoint: `C:\ProgramData\wei\volumes\data`},
		{Tag: api.MountTag(long), MountPoint: `d:/shared/long`},
	}}
	if err := validateShares(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Shares[1].MountPoint != `D:\shared\long` {
		t.Errorf("%q", cfg.Shares[1].MountPoint)
	}
	// What is not a place on Windows is refused by the agent too, though the host checks first.
	bad := api.ShareConfig{Shares: []api.Share{{Tag: api.MountTag("provision-vol-x"), MountPoint: "/mnt/volumes/x"}}}
	if err := validateShares(&bad); err == nil {
		t.Error("a Unix path was taken as a Windows mount point")
	}
}
