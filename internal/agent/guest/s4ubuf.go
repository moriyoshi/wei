package guest

import (
	"encoding/binary"
	"unicode/utf16"
	"unsafe"
)

// s4uLogonBuffer builds an MSV1_0_S4U_LOGON request:
//
//	ULONG MessageType (12), ULONG Flags, UNICODE_STRING UserPrincipalName, UNICODE_STRING DomainName
//
// followed by the two strings, all in ONE buffer, with the two Buffer fields
// pointing into it. LsaLogonUser copies the buffer into the security
// authority and the strings must travel with it: the first version gave each
// string its own allocation and a real Windows Server 2025 answered
// STATUS_INVALID_PARAMETER (0xc000000d) for every call (see JOURNAL.md). The
// caller keeps the returned slice alive during the call.
//
// The layout is the one of the platform's pointer size (a UNICODE_STRING is
// two uint16 plus a pointer, aligned).
func s4uLogonBuffer(user, domain string) []byte {
	const msv1_0S4ULogonType = 12
	ptr := int(unsafe.Sizeof(uintptr(0)))
	strSize := 2 * ptr // uint16 Length, uint16 MaximumLength, padding, pointer
	hdr := 8 + 2*strSize
	u, d := utf16Bytes(user), utf16Bytes(domain)
	b := make([]byte, hdr+len(u)+len(d))
	binary.LittleEndian.PutUint32(b[0:], msv1_0S4ULogonType)
	binary.LittleEndian.PutUint32(b[4:], 0)
	base := uintptr(unsafe.Pointer(&b[0]))
	putStr := func(at int, n int, off int) {
		binary.LittleEndian.PutUint16(b[at:], uint16(n))
		binary.LittleEndian.PutUint16(b[at+2:], uint16(n))
		p := uint64(base + uintptr(off))
		if ptr == 8 {
			binary.LittleEndian.PutUint64(b[at+ptr:], p)
		} else {
			binary.LittleEndian.PutUint32(b[at+ptr:], uint32(p))
		}
	}
	putStr(8, len(u), hdr)
	putStr(8+strSize, len(d), hdr+len(u))
	copy(b[hdr:], u)
	copy(b[hdr+len(u):], d)
	return b
}

func utf16Bytes(s string) []byte {
	w := utf16.Encode([]rune(s))
	b := make([]byte, 2*len(w))
	for i, c := range w {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	return b
}
