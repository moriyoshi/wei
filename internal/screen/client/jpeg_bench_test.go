package client

import (
	"bytes"
	"image/jpeg"
	"testing"
)

// BenchmarkJPEG measures the decode of photographic pictures: `GOOS=js GOARCH=wasm go test -bench JPEG -run xxx
// -exec "$(go env GOROOT)/lib/wasm/go_js_wasm_exec" ./internal/screen/client` runs it as the browser's wasm does (in node's engine).
func BenchmarkJPEG(b *testing.B) {
	for _, sz := range [][2]int{{256, 256}, {640, 390}, {1280, 720}} {
		w, h := sz[0], sz[1]
		data := jpegOf(b, photoImage(w, h), 72)
		out := make([]byte, w*h*4)
		b.Run("convert+decode/"+itoa(w)+"x"+itoa(h), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if err := jpegToRGBA(out, data, w, h, w, h); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("stdlib decode only/"+itoa(w)+"x"+itoa(h), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var s []byte
	for ; n > 0; n /= 10 {
		s = append([]byte{byte('0' + n%10)}, s...)
	}
	return string(s)
}
