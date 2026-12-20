package guest

import (
	"encoding/binary"
	"testing"
	"unicode/utf16"
	"unsafe"
)

// The S4U request must be one buffer: both strings and both pointers inside it.
// (A real Windows Server 2025 rejected separately allocated strings with
// STATUS_INVALID_PARAMETER.)
func TestS4ULogonBufferIsOneBuffer(t *testing.T) {
	b := s4uLogonBuffer("vagrant", ".")
	ptr := int(unsafe.Sizeof(uintptr(0)))
	strSize := 2 * ptr
	if got := binary.LittleEndian.Uint32(b[0:]); got != 12 {
		t.Fatalf("MessageType = %d, want 12 (MsV1_0S4ULogon)", got)
	}
	base := uint64(uintptr(unsafe.Pointer(&b[0])))
	read := func(at int) (string, bool) {
		n := int(binary.LittleEndian.Uint16(b[at:]))
		max := int(binary.LittleEndian.Uint16(b[at+2:]))
		var p uint64
		if ptr == 8 {
			p = binary.LittleEndian.Uint64(b[at+ptr:])
		} else {
			p = uint64(binary.LittleEndian.Uint32(b[at+ptr:]))
		}
		if max != n || p < base+uint64(8+2*strSize) || p+uint64(n) > base+uint64(len(b)) {
			return "", false
		}
		off := int(p - base)
		w := make([]uint16, n/2)
		for i := range w {
			w[i] = binary.LittleEndian.Uint16(b[off+2*i:])
		}
		return string(utf16.Decode(w)), true
	}
	if s, ok := read(8); !ok || s != "vagrant" {
		t.Errorf("user string = %q, inside buffer: %v", s, ok)
	}
	if s, ok := read(8 + strSize); !ok || s != "." {
		t.Errorf("domain string = %q, inside buffer: %v", s, ok)
	}
}
