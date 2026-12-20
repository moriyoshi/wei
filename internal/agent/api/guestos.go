package api

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// GuestOS is the operating system of a machine, as the host knows it. The host
// decides it from the image's properties (see IsWindowsImageOS), which Incus
// set, and never from what the guest says about itself.
type GuestOS string

// The guest systems the agent runs on.
const (
	OSLinux   GuestOS = "linux"
	OSWindows GuestOS = "windows"
)

// IsWindowsImageOS applies Incus's own rule to an image's `os` property (the
// instance's `image.os`): a name that contains "windows", in any case.
func IsWindowsImageOS(imageOS string) bool {
	return strings.Contains(strings.ToLower(imageOS), "windows")
}

// GuestOSOfConfig tells the system of an instance from its (expanded) Incus
// configuration, where Incus keeps the properties of the image it was made
// from. This is the host's knowledge; nothing the guest says is used.
func GuestOSOfConfig(config map[string]string) GuestOS {
	if IsWindowsImageOS(config["image.os"]) {
		return OSWindows
	}
	return OSLinux
}

// Fixed guest paths on Windows. The agent runs there as a service of
// LocalSystem and installs into Program Files, where only administrators can
// write.
const (
	WindowsInstallDir  = `C:\Program Files\wei-agent`
	WindowsInstallPath = WindowsInstallDir + `\wei-agent.exe`
	WindowsStateDir    = `C:\ProgramData\wei-agent`
	// WindowsRunDir holds the local endpoint (an AF_UNIX socket) in a directory
	// that only SYSTEM and Administrators can enter.
	WindowsRunDir     = WindowsStateDir + `\run`
	WindowsSocketPath = WindowsRunDir + `\agent.sock`
)

// Layout is where the agent lives in a guest of one system.
type Layout struct {
	OS          GuestOS
	InstallDir  string
	InstallPath string
	StateDir    string
	// Sep is the guest's path separator.
	Sep string
	// Legacy is true for the paths of the agent under the name before wei (LegacyLayoutFor).
	Legacy bool
}

// LayoutFor returns the paths of a guest system. An unknown system gets the
// Linux layout, which is what every guest had before there were others.
func LayoutFor(os GuestOS) Layout {
	if os == OSWindows {
		return Layout{OS: OSWindows, InstallDir: WindowsInstallDir, InstallPath: WindowsInstallPath, StateDir: WindowsStateDir, Sep: `\`}
	}
	return Layout{OS: OSLinux, InstallDir: InstallDir, InstallPath: InstallPath, StateDir: StateDir, Sep: "/"}
}

// TempName returns the temporary name the host uploads a new agent under,
// next to the installed file. On Windows the name keeps the .exe extension,
// because the install command starts the file and Windows runs by extension.
func (l Layout) TempName(suffix string) string {
	if l.OS == OSWindows {
		return strings.TrimSuffix(l.InstallPath, ".exe") + ".new-" + suffix + ".exe"
	}
	return l.InstallPath + ".new-" + suffix
}

// FilePath is a guest path in the form Incus's file service takes: with
// forward slashes ("C:/Program Files/x"), which it makes absolute by a leading
// slash and the Windows agent's file server reads again as a drive path.
func (l Layout) FilePath(p string) string {
	if l.OS == OSWindows {
		return strings.ReplaceAll(p, `\`, "/")
	}
	return p
}

// RemoveCommand is the argument vector that deletes a file the host uploaded.
func (l Layout) RemoveCommand(path string) []string {
	if l.OS == OSWindows {
		// cmd's del has no -f; /f /q overrides read-only and never asks.
		return []string{`C:\Windows\System32\cmd.exe`, "/d", "/c", "del", "/f", "/q", path}
	}
	return []string{"rm", "-f", path}
}

// WindowsInterpreter names how a Windows guest runs a script. The zero value
// is PowerShell.
const (
	InterpreterPowerShell = "powershell"
	InterpreterCmd        = "cmd"
)

var (
	// Windows account names: local accounts are at most 20 characters in the
	// account database. Case is kept; spaces and the characters Windows
	// forbids are not accepted.
	winUserRe  = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_.-]{0,18}[A-Za-z0-9_-])?$`)
	winDriveRe = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
)

// ValidWindowsUserName reports whether name may name a local Windows account
// here. It is deliberately narrower than what Windows allows: names are
// passed to system calls and to command lines.
func ValidWindowsUserName(name string) bool { return winUserRe.MatchString(name) }

// ValidAccountName accepts a user name of either system; the agent that gets
// it applies its own, stricter, rule.
func ValidAccountName(name string) bool { return ValidUserName(name) || ValidWindowsUserName(name) }

// IsAbsGuestPath reports whether p is an absolute path of some guest system:
// "/x", "C:\x", "C:/x" or a UNC path.
func IsAbsGuestPath(p string) bool {
	return strings.HasPrefix(p, "/") || winDriveRe.MatchString(p) || strings.HasPrefix(p, `\\`)
}

// ValidInterpreter checks JobSpec.Interpreter and ShellProvisioner.Interpreter.
func ValidInterpreter(s string) error {
	switch s {
	case "", InterpreterPowerShell, InterpreterCmd:
		return nil
	}
	return fmt.Errorf("interpreter must be %q, %q or empty", InterpreterPowerShell, InterpreterCmd)
}

// Windows shared folders.

// MountTagPrefix and MountTagMax are the rule by which Incus names the mount tag
// of a virtiofs device: "incus_" and the device name, which is replaced by a
// hash when it is longer than 30 characters (instance.HashName: SHA-256 as
// unpadded URL base64, cut to the length). The rule is Incus's internal one
// (driver_qemu.go, mountTagName); a test in internal/machine reads it from the
// module's source, so that an update of Incus that changes it fails a test.
const (
	MountTagPrefix = "incus_"
	MountTagMax    = 30
)

// MountTag returns the tag Incus gives the virtiofs device named device.
func MountTag(device string) string {
	if len(device) > MountTagMax {
		sum := sha256.Sum256([]byte(device))
		device = base64.RawURLEncoding.EncodeToString(sum[:])[:MountTagMax]
	}
	return MountTagPrefix + device
}

var mountTagRe = regexp.MustCompile(`^incus_[A-Za-z0-9_.-]{1,30}$`)

// ValidMountTag reports whether tag can be the tag of a device of Incus.
func ValidMountTag(tag string) bool { return mountTagRe.MatchString(tag) }

// windows names that can't be a path component.
var winReserved = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true}

func winReservedName(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	if winReserved[base] {
		return true
	}
	if len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '0' && base[3] <= '9' {
		return true
	}
	return false
}

// NormalizeWindowsMountPoint checks a guest path where a share is to appear and
// returns it in its one form: a drive letter and backslashes, upper-case drive.
// "C:/data" and `c:\data\` are the same place. It accepts a drive ("Z:") and a
// folder below a drive; "Z:/" is "Z:". It refuses a relative path, a path with
// ".." or "." parts, a UNC or device path, the root of C:, reserved names, names ending in a dot or a space, and characters Windows forbids.
func NormalizeWindowsMountPoint(p string) (string, error) {
	if len(p) < 2 || p[1] != ':' || !(p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z') {
		return "", fmt.Errorf("%q is not a Windows path: it must start with a drive such as C:/ (a path such as /data is a Linux path)", p)
	}
	if len(p) > 240 {
		return "", errors.New("the path is longer than 240 characters")
	}
	drive := strings.ToUpper(p[:2])
	rest := p[2:]
	if rest == "" {
		return drive, nil // a drive letter as the mount point
	}
	if rest[0] != '/' && rest[0] != '\\' {
		return "", fmt.Errorf("%q: a drive-relative path (C:dir) is not a place", p)
	}
	var parts []string
	for _, c := range strings.FieldsFunc(rest, func(r rune) bool { return r == '/' || r == '\\' }) {
		switch {
		case c == "." || c == "..":
			return "", fmt.Errorf("%q: . and .. are not allowed", p)
		case strings.ContainsAny(c, `<>:"|?*`) || strings.IndexFunc(c, func(r rune) bool { return r < ' ' || r == 0x7f }) >= 0:
			return "", fmt.Errorf("%q: %q has a character that Windows doesn't allow in a name", p, c)
		case strings.HasSuffix(c, ".") || strings.HasSuffix(c, " "):
			return "", fmt.Errorf("%q: %q ends in a dot or a space", p, c)
		case winReservedName(c):
			return "", fmt.Errorf("%q: %q is a reserved name", p, c)
		}
		parts = append(parts, c)
	}
	if len(parts) == 0 {
		// "Z:\" is the drive: the share appears as a drive of its own.
		if drive == "C:" {
			return "", fmt.Errorf("%q is the system drive: give a folder on it, or another drive letter (Z:)", p)
		}
		return drive, nil
	}
	if drive == "C:" && len(parts) == 1 && strings.EqualFold(parts[0], "Windows") {
		return "", fmt.Errorf("%q: the system folder can't be a mount point", p)
	}
	return drive + `\` + strings.Join(parts, `\`), nil
}
