package guest

import (
	"encoding/binary"
	"strings"
	"unicode/utf8"
)

// lnkTarget reads the program a Windows shortcut (.lnk, MS-SHLLINK) starts, from
// its LinkInfo: the local base path and the rest of the path. A shortcut that
// has no LinkInfo (the shell's own item list is all it has: a Store app, an
// installer's advertised shortcut) has no target here, and the application it
// starts can't be tied to its windows by file. The file is the user's and
// untrusted: every length is checked, and what comes out is a plain drive path
// or nothing.
func lnkTarget(b []byte) (string, bool) {
	if len(b) < 76 || len(b) > 1<<20 || binary.LittleEndian.Uint32(b[0:4]) != 0x4C {
		return "", false
	}
	flags := binary.LittleEndian.Uint32(b[20:24])
	pos := 76
	if flags&1 != 0 { // HasLinkTargetIDList
		if pos+2 > len(b) {
			return "", false
		}
		pos += 2 + int(binary.LittleEndian.Uint16(b[pos:]))
	}
	if flags&2 == 0 { // HasLinkInfo
		return "", false
	}
	if pos+28 > len(b) {
		return "", false
	}
	size := int(binary.LittleEndian.Uint32(b[pos:]))
	if size < 28 || pos+size > len(b) {
		return "", false
	}
	li := b[pos : pos+size]
	if binary.LittleEndian.Uint32(li[8:])&1 == 0 { // VolumeIDAndLocalBasePath
		return "", false
	}
	base, ok := cstring(li, int(binary.LittleEndian.Uint32(li[16:])))
	if !ok {
		return "", false
	}
	suffix, _ := cstring(li, int(binary.LittleEndian.Uint32(li[24:])))
	p := base
	if suffix != "" {
		p = strings.TrimRight(base, `\`) + `\` + suffix
	}
	if len(p) < 4 || p[1] != ':' || p[2] != '\\' || !isDriveLetter(p[0]) {
		return "", false
	}
	return p, true
}

// cstring reads a text ending in a zero byte at off in b, and accepts only
// what is valid UTF-8 without control characters (the system code page is not
// known here, and a path in it that is not ASCII is left unread).
func cstring(b []byte, off int) (string, bool) {
	if off <= 0 || off >= len(b) {
		return "", false
	}
	end := off
	for end < len(b) && b[end] != 0 {
		end++
	}
	if end == len(b) {
		return "", false
	}
	s := string(b[off:end])
	if !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return "", false
	}
	return s, true
}
