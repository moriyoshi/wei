package guest

// What the Windows agent checks about paths and names. It has no build tag so
// that the rules are tested on every platform: they are what stands between an
// archive from the supervisor (or a name from a guest-side file) and the file
// system.

import "strings"

// winAbsPath reports whether p is an absolute Windows path with a drive
// ("C:\x", "C:/x") or a UNC share (`\\server\share\x`). A path that is rooted
// but has no drive ("/x", `\x`) or is relative to a drive ("C:x") is not.
func winAbsPath(p string) bool {
	if len(p) >= 3 && isDriveLetter(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) {
		return false // device and extended-length paths are not for uploads
	}
	return strings.HasPrefix(p, `\\`) && len(p) > 4 && p[2] != '\\'
}

func isDriveLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// winReserved are the device names Windows resolves in any directory, with or
// without an extension.
var winReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true,
}

func isWinReserved(component string) bool {
	base, _, _ := strings.Cut(component, ".")
	base = strings.TrimRight(base, " ")
	up := strings.ToUpper(base)
	if winReserved[up] {
		return true
	}
	if len(up) == 4 && (strings.HasPrefix(up, "COM") || strings.HasPrefix(up, "LPT")) && up[3] >= '1' && up[3] <= '9' {
		return true
	}
	// COM¹, COM², COM³ and LPT¹...: superscript digits count too.
	for _, p := range []string{"COM", "LPT"} {
		for _, d := range []string{"¹", "²", "³"} {
			if up == p+d {
				return true
			}
		}
	}
	return false
}

// winEntryNameOK checks a cleaned, slash-separated archive entry name against
// what Windows would reinterpret: alternate data streams (':'), backslashes
// that would be separators, device names, characters it forbids, and names that
// end in a dot or a space (which it strips, so two names become one).
func winEntryNameOK(name string) error {
	if name == "." {
		return nil
	}
	for _, c := range strings.Split(name, "/") {
		switch {
		case c == "" || c == ".":
			continue
		case strings.ContainsAny(c, "\\:<>\"|?*"):
			return bad("entry %q has a character that Windows does not accept in a file name", name)
		case strings.IndexFunc(c, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0:
			return bad("entry %q has a control character in its name", name)
		case strings.HasSuffix(c, ".") || strings.HasSuffix(c, " "):
			return bad("entry %q ends in a dot or a space, which Windows removes", name)
		case isWinReserved(c):
			return bad("entry %q is a reserved device name on Windows", name)
		case len(c) > 255:
			return bad("entry %q has a name longer than 255 characters", name)
		}
	}
	return nil
}
