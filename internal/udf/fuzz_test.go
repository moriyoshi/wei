package udf

import (
	"bytes"
	"io"
	"testing"
	"time"

	. "github.com/moriyoshi/wei/internal/udf/udftest"
)

// The fuzz input is the compact form of an image (see udftest.Image.Compact): a
// list of sectors with their numbers and without their trailing zeros. That keeps
// the input small, so the fuzzer works on the structures and not on zeros.

func fuzzSeeds() [][]byte {
	small := func() *Node {
		return DirNode("",
			FileNode("a.txt", []byte("hello")),
			FileNode("Big.bin", bytes.Repeat([]byte("0123456789"), 900)),
			DirNode("Sub", FileNode("ü€😀.dat", []byte("unicode")), DirNode("Deeper", FileNode("x", nil))),
			&Node{Name: "hole", Size: 6000, Data: make([]byte, 6000), Parts: []Part{{N: 2048}, {N: 2048, Kind: 1}, {N: 1904}}},
		)
	}
	var seeds [][]byte
	for _, o := range []Opts{
		{},
		{AD: "long", EFE: true},
		{MaxPiece: 2048, ADsInEntry: 2},
		{AD: "embed", EmbedDirs: true, Wide: true},
		{MaxPiece: 4096, ADsInEntry: 3, AD: "long", EndAnchor: true, PadSectors: 700},
	} {
		seeds = append(seeds, Build(o, small()).Compact())
	}
	// A cut one, and one that is only zeros.
	s := seeds[0]
	seeds = append(seeds, s[:len(s)/2], s[:len(s)/5], make([]byte, 40))
	return seeds
}

// walk reads what it can of the volume, within limits, and checks what ReadAt
// promises.
func walk(t testing.TB, v *FS, readOff int64, readLen int) {
	t.Helper()
	budget := 300
	dirs := 8 // ReadDir calls; one may take long on a crafted volume
	var rec func(path string, depth int)
	rec = func(path string, depth int) {
		if dirs--; dirs < 0 {
			return
		}
		l, err := v.ReadDir(path)
		if err != nil {
			return
		}
		for _, i := range l {
			if budget--; budget < 0 {
				return
			}
			p := path + "/" + i.Name
			if i.IsDir {
				if depth < 4 {
					rec(p, depth+1)
				}
				continue
			}
			f, err := v.Open(p)
			if err != nil {
				continue
			}
			checkRead(t, f, 0, 100)
			checkRead(t, f, readOff, readLen)
			checkRead(t, f, f.Size()-10, 100)
		}
	}
	rec("", 0)
}

func checkRead(t testing.TB, f *File, off int64, n int) {
	t.Helper()
	buf := make([]byte, n)
	got, err := f.ReadAt(buf, off)
	size := f.Size()
	switch {
	case got < 0 || got > n:
		t.Fatalf("ReadAt returned %d for a buffer of %d", got, n)
	case got < n && err == nil:
		t.Fatalf("short read of %d bytes of %d without an error", got, n)
	case off >= 0 && err == io.EOF && off <= size && int64(got) != min(int64(n), size-off):
		t.Fatalf("EOF after %d bytes at %d, the file has %d bytes", got, off, size)
	case off >= 0 && n > 0 && err == nil && (off >= size || int64(n) > size-off):
		t.Fatalf("read of %d bytes at %d beyond the end (%d) without EOF", n, off, size)
	case off < 0 && err == nil:
		t.Fatalf("negative offset without an error")
	}
}

// inTime fails the test if f takes more than a few seconds, so that the fuzzer
// keeps the input that is slow, as it does one that crashes.
func inTime(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("takes more than 3 seconds")
	}
}

func FuzzOpen(f *testing.F) {
	for _, s := range fuzzSeeds() {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		inTime(t, func() {
			img := Expand(data)
			v, err := Open(img, img.Size())
			if err != nil {
				return
			}
			walk(t, v, 5, 3000)
		})
	})
}

func FuzzReadAt(f *testing.F) {
	for i, s := range fuzzSeeds() {
		f.Add(s, int64(i*7), uint16(1000+i*3000))
		f.Add(s, int64(-1), uint16(10))
		f.Add(s, int64(1)<<40, uint16(10))
	}
	f.Fuzz(func(t *testing.T, data []byte, off int64, n uint16) {
		inTime(t, func() {
			img := Expand(data)
			v, err := Open(img, img.Size())
			if err != nil {
				return
			}
			walk(t, v, off, int(n))
		})
	})
}

// The seeds must open, or the fuzzer would only ever see errors.
func TestFuzzSeedsOpen(t *testing.T) {
	opened := 0
	for i, s := range fuzzSeeds()[:5] {
		img := Expand(s)
		v, err := Open(img, img.Size())
		if err != nil {
			t.Errorf("seed %d: %v", i, err)
			continue
		}
		opened++
		if _, err := v.Open("sub/Deeper/x"); err != nil {
			t.Errorf("seed %d: %v", i, err)
		}
		if f, err := v.Open("Big.bin"); err != nil || f.Size() != 9000 {
			t.Errorf("seed %d: %v", i, err)
		}
	}
	if opened < 5 {
		t.Errorf("only %d seeds open", opened)
	}
}
