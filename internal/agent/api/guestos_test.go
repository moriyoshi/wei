package api

import (
	"crypto/sha256"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsWindowsImageOS(t *testing.T) {
	// Incus's rule (shared/osinfo.DetermineOS): the lower-cased property
	// contains "windows"; the project's test image says "windows".
	for s, want := range map[string]bool{
		"windows": true, "Windows": true, "Windows Server 2025": true, "microsoft windows 11": true, "WINDOWS": true,
		"": false, "debian": false, "Debian": false, "ubuntu": false, "macos": false, "wind0ws": false,
	} {
		if got := IsWindowsImageOS(s); got != want {
			t.Errorf("%q: %v", s, got)
		}
	}
}

func TestGuestOSOfConfigReadsOnlyIncusImageKey(t *testing.T) {
	if GuestOSOfConfig(map[string]string{"image.os": "windows"}) != OSWindows {
		t.Error("windows image")
	}
	// Nothing else decides: a user key, an `os` key or a release do not.
	for _, cfg := range []map[string]string{nil, {"image.os": "Debian"}, {"user.os": "windows"}, {"os": "windows"}, {"image.description": "windows"}} {
		if GuestOSOfConfig(cfg) != OSLinux {
			t.Errorf("%v", cfg)
		}
	}
}

func TestLayoutFor(t *testing.T) {
	w, l := LayoutFor(OSWindows), LayoutFor(OSLinux)
	if w.InstallPath != `C:\Program Files\wei-agent\wei-agent.exe` || w.Sep != `\` {
		t.Errorf("%+v", w)
	}
	if l.InstallPath != InstallPath || l.StateDir != StateDir || l.Sep != "/" {
		t.Errorf("%+v", l)
	}
	if LayoutFor("plan9").OS != OSLinux {
		t.Error("an unknown system must get the layout every guest had")
	}
	if got := w.TempName("ab12"); got != `C:\Program Files\wei-agent\wei-agent.new-ab12.exe` {
		t.Errorf("%q", got)
	}
	if got := l.TempName("ab12"); got != InstallPath+".new-ab12" {
		t.Errorf("%q", got)
	}
}

func TestIsAbsGuestPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/": true, "/x/y": true, `C:\x`: true, "C:/x": true, "c:/x": true, `\\srv\share`: true,
		"": false, "x": false, `C:`: false, `C:x`: false, `\x`: false, "./x": false, "1:/x": false,
	} {
		if got := IsAbsGuestPath(p); got != want {
			t.Errorf("%q: %v", p, got)
		}
	}
}

func TestValidWindowsUserName(t *testing.T) {
	for n, want := range map[string]bool{
		"vagrant": true, "admin": true, "a": true, "User_1": true, "first.last": true, "x-y": true,
		"": false, "has space": false, "a:b": false, `a\b`: false, "a/b": false, `a"b`: false, "a@b": false,
		".dot": false, "dot.": false, "123456789012345678901": false, "12345678901234567890": true, "con ": false,
	} {
		if got := ValidWindowsUserName(n); got != want {
			t.Errorf("%q: %v", n, got)
		}
	}
}

func TestJobSpecInterpreter(t *testing.T) {
	ok := JobSpec{Script: "echo", Interpreter: InterpreterCmd}
	if err := ok.Validate(); err != nil {
		t.Errorf("%v", err)
	}
	for _, s := range []JobSpec{{Script: "x", Interpreter: "perl"}, {Argv: []string{"/bin/true"}, Interpreter: InterpreterCmd}} {
		if err := s.Validate(); err == nil {
			t.Errorf("accepted %+v", s)
		}
	}
}

func TestMountTag(t *testing.T) {
	long := "provision-folder-with-a-very-long-name-0"
	sum := sha256.Sum256([]byte(long))
	want := "incus_" + base64.RawURLEncoding.EncodeToString(sum[:])[:30]
	for in, tag := range map[string]string{
		"provision-folder-0":    "incus_provision-folder-0",
		"provision-folder-12":   "incus_provision-folder-12",
		strings.Repeat("a", 30): "incus_" + strings.Repeat("a", 30),
		long:                    want,
		strings.Repeat("a", 31): "incus_" + func() string {
			h := sha256.Sum256([]byte(strings.Repeat("a", 31)))
			return base64.RawURLEncoding.EncodeToString(h[:])[:30]
		}(),
	} {
		if got := MountTag(in); got != tag || !ValidMountTag(got) {
			t.Errorf("%q: %q, want %q", in, got, tag)
		}
	}
	// The rule of Incus as of the day it was copied (a hash of a long name): a
	// fixed vector, so that a change of this file is noticed even without Incus.
	if got := MountTag(strings.Repeat("x", 40)); got != "incus_vZE_9oJD1BuWEbJpDfvysPbkLqFFNq" {
		t.Errorf("%q", got)
	}
	for _, bad := range []string{"", "incus_", "provision", "incus_a b", "incus_" + strings.Repeat("a", 31), "incus_a/b", "incus_a\x00"} {
		if ValidMountTag(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The tag is Incus's rule, which is internal to Incus and can't be imported. This
// reads it from the source of the Incus module that is built in, and checks the
// parts we copied: the prefix, the length for virtiofs, and the hash. When an
// update of Incus changes any of them this fails, and the tag, MountTag and
// the fake must change with it: until then a machine's folders are not found by
// the guest (virtiofs.exe says that the tag has no device, and `up` reports it
// with the tag). It skips, with its reason, where the module source or the go
// tool isn't there.
func TestMountTagIsIncusRule(t *testing.T) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("the go tool is not in PATH: the module source of Incus can't be found")
	}
	cmd := exec.Command(goTool, "list", "-m", "-f", "{{.Dir}}", "github.com/lxc/incus/v7")
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	out, err := cmd.Output()
	dir := strings.TrimSpace(string(out))
	if err != nil || dir == "" {
		t.Skipf("the module source of Incus is not available: %v", err)
	}
	qemu, err := os.ReadFile(filepath.Join(dir, "internal/server/instance/drivers/driver_qemu.go"))
	if err != nil {
		t.Skipf("no driver_qemu.go in %s: %v", dir, err)
	}
	hash, err := os.ReadFile(filepath.Join(dir, "internal/instance/hash.go"))
	if err != nil {
		t.Skipf("no hash.go in %s: %v", dir, err)
	}
	q, h := string(qemu), string(hash)
	for _, must := range []string{
		`const qemuMountTagMaxLength = 30`,
		`const qemuMountTagPrefix = "incus_"`,
		`return fmt.Sprintf("%s%s", qemuMountTagPrefix, internalInstance.HashName(name, maxLength))`,
		`d.mountTagName(driveConf.DevName, qemuMountTagMaxLength)`,
	} {
		if !strings.Contains(q, must) {
			t.Errorf("driver_qemu.go of Incus no longer has %q: the rule of MountTag changed", must)
		}
	}
	for _, must := range []string{
		`if len(value) > maxLength {`,
		`hash256 := sha256.New()`,
		`value = base64.RawURLEncoding.EncodeToString(binaryHash)`,
		`value = value[0:maxLength]`,
	} {
		if !strings.Contains(h, must) {
			t.Errorf("hash.go of Incus no longer has %q: the rule of MountTag changed", must)
		}
	}
	if MountTagPrefix != "incus_" || MountTagMax != 30 {
		t.Error("the constants differ from Incus's")
	}
}

func TestNormalizeWindowsMountPoint(t *testing.T) {
	for in, want := range map[string]string{
		"C:/data": `C:\data`, `c:\data`: `C:\data`, "C:/data/": `C:\data`, `C:\a/b\\c`: `C:\a\b\c`, "Z:": "Z:", "z:": "Z:",
		`Z:\`: "Z:", "d:/": "D:", "C:/Program Files/x": `C:\Program Files\x`, "C:/vagrant": `C:\vagrant`,
	} {
		if got, err := NormalizeWindowsMountPoint(in); err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{
		"", "C", "/vagrant", "/", `\\srv\share`, `\\?\C:\x`, `\\.\pipe\x`, "C:data", "C:", "C:/", `C:\`, "C:/a/../b", "C:/./a", "C:/a/..",
		"C:/a:b", "C:/a*", "C:/a?", `C:/a"b`, "C:/a<b", "C:/a|b", "C:/NUL", "C:/a/con.txt", "C:/COM1", "C:/lpt9", "C:/a.", "C:/a /b",
		"C:/Windows", "C:/a\x00b", "C:/a\nb", "1:/a", "CC:/a", "C:/" + strings.Repeat("a", 240),
	} {
		if got, err := NormalizeWindowsMountPoint(bad); err == nil && bad != "C:" {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

func FuzzNormalizeWindowsMountPoint(f *testing.F) {
	for _, s := range []string{"C:/data", `Z:\`, "Z:", `C:\a\..\b`, `\\?\C:\x`, "C:/a\x00", "é:/x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, err := NormalizeWindowsMountPoint(s)
		if err != nil {
			return
		}
		// The result is in its one form and never a path that leaves its place.
		again, err := NormalizeWindowsMountPoint(got)
		if err != nil || again != got {
			t.Fatalf("%q -> %q -> %q (%v)", s, got, again, err)
		}
		if len(got) > 2 && got[2] != '\\' || strings.ContainsAny(got, "/<>\"|?*\x00\n") || strings.Contains(got, `\\`) {
			t.Fatalf("%q -> %q", s, got)
		}
		for _, c := range strings.Split(got[2:], `\`) {
			if c == ".." || c == "." {
				t.Fatalf("%q -> %q", s, got)
			}
		}
		if len(got) > 2 && strings.HasSuffix(got, `\`) {
			t.Fatalf("%q -> %q", s, got)
		}
	})
}
