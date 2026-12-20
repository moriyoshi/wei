package spice

import "unsafe"

// swizzleXRGB converts B,G,R,X pixels to R,G,B,255 (both slices w*4 bytes).
// It works on 32 bit words when the slices are aligned (always the case for
// slices from make), and bytewise otherwise.
func swizzleXRGB(dst, src []byte) {
	n := len(src) / 4
	if n == 0 {
		return
	}
	if uintptr(unsafe.Pointer(&dst[0]))&3 == 0 && uintptr(unsafe.Pointer(&src[0]))&3 == 0 {
		d := unsafe.Slice((*uint32)(unsafe.Pointer(&dst[0])), n)
		s := unsafe.Slice((*uint32)(unsafe.Pointer(&src[0])), n)
		for i, v := range s { // little endian host (amd64, wasm)
			d[i] = v&0xFF00 | v>>16&0xFF | v&0xFF<<16 | 0xFF000000
		}
		return
	}
	for x := 0; x < n; x++ {
		dst[x*4], dst[x*4+1], dst[x*4+2], dst[x*4+3] = src[x*4+2], src[x*4+1], src[x*4], 255
	}
}
