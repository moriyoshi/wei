package udf

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	. "github.com/moriyoshi/wei/internal/udf/udftest"
	"io"
	"io/fs"
	"math/rand"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

func pseudo(n int, seed int64) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

// sampleTree has what a Windows disc has, and what makes names and files hard.
func sampleTree() *Node {
	big := pseudo(30000, 1)
	sparse := append(append(pseudo(4096, 2), make([]byte, 8192)...), pseudo(1000, 3)...)
	return DirNode("",
		FileNode("README.TXT", []byte("hello\r\n")),
		FileNode("empty", nil),
		DirNode("sources",
			FileNode("install.wim", big),
			FileNode("boot.wim", pseudo(5000, 4)),
			DirNode("Deep", DirNode("er", FileNode("x.dat", []byte("deep")))),
		),
		DirNode("Unicode",
			FileNode("café.txt", []byte("latin1")),
			FileNode("日本語.txt", []byte("cjk")),
			FileNode("emoji-😀.bin", []byte("pair")),
		),
		&Node{Name: "sparse.bin", Data: sparse, Size: int64(len(sparse)),
			Parts: []Part{{N: 4096}, {N: 8192, Kind: 1}, {N: 1000}}},
		&Node{Name: "gone.txt", Data: []byte("x"), Size: 1, Deleted: true},
	)
}

var layouts = map[string]Opts{
	"short":        {},
	"long":         {AD: "long"},
	"efe":          {EFE: true},
	"pieces":       {MaxPiece: 4096},
	"pieces-long":  {MaxPiece: 2048, AD: "long"},
	"continuation": {MaxPiece: 2048, ADsInEntry: 3},
	"cont-long":    {MaxPiece: 2048, ADsInEntry: 2, AD: "long", EFE: true},
	"embed":        {AD: "embed", EmbedDirs: true},
	"wide":         {Wide: true},
	"compact":      {Compact: true, EndAnchor: true},
	"rev260":       {Revision: 0x0260, EFE: true},
}

func mustOpen(t testing.TB, im *Image) *FS {
	t.Helper()
	v, err := Open(im, im.Size())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestTree(t *testing.T) {
	for name, o := range layouts {
		t.Run(name, func(t *testing.T) {
			tree := sampleTree()
			im := Build(o, tree)
			v := mustOpen(t, im)
			want := o.Revision
			if want == 0 {
				want = 0x0102
			}
			if v.Revision() != want {
				t.Errorf("revision %x", v.Revision())
			}
			l, err := v.ReadDir("/")
			if err != nil {
				t.Fatal(err)
			}
			if got := listNames(l); !slices.Equal(got, []string{"README.TXT", "Unicode", "empty", "sources", "sparse.bin"}) {
				t.Fatalf("root: %q", got)
			}
			var walk func(path string, n *Node)
			walk = func(path string, n *Node) {
				for _, k := range n.Kids {
					if k.Deleted {
						if _, err := v.Stat(path + "/" + k.Name); !errors.Is(err, fs.ErrNotExist) {
							t.Errorf("deleted %s: %v", k.Name, err)
						}
						continue
					}
					p := path + "/" + k.Name
					st, err := v.Stat(p)
					if err != nil || st.IsDir != k.Dir || st.Name != k.Name || (!k.Dir && st.Size != k.Size) {
						t.Errorf("stat %s: %+v %v", p, st, err)
						continue
					}
					if k.Dir {
						walk(p, k)
						continue
					}
					// Upper and lower case find the same file.
					f, err := v.Open(strings.ToUpper(p))
					if err != nil {
						t.Errorf("open %s: %v", p, err)
						continue
					}
					checkFile(t, f, k.Data, p)
				}
			}
			walk("", tree)
		})
	}
}

// checkFile compares f with want at many offsets and lengths.
func checkFile(t *testing.T, f *File, want []byte, what string) {
	t.Helper()
	if f.Size() != int64(len(want)) {
		t.Errorf("%s: size %d, want %d", what, f.Size(), len(want))
		return
	}
	all := make([]byte, len(want))
	if n, err := f.ReadAt(all, 0); (err != nil && !(err == io.EOF && n == len(all))) || !bytes.Equal(all, want) {
		t.Errorf("%s: whole read: %d %v", what, n, err)
	}
	rng := rand.New(rand.NewSource(7))
	for range 200 {
		if len(want) == 0 {
			break
		}
		off := rng.Intn(len(want) + 1)
		n := rng.Intn(5000)
		buf := make([]byte, n)
		got, err := f.ReadAt(buf, int64(off))
		w := min(n, len(want)-off)
		if got != w || !bytes.Equal(buf[:got], want[off:off+w]) {
			t.Fatalf("%s: ReadAt(%d bytes, %d) = %d", what, n, off, got)
		}
		if w < n && err != io.EOF || w == n && err != nil && err != io.EOF {
			t.Fatalf("%s: ReadAt(%d bytes, %d): err %v with %d of %d", what, n, off, err, got, n)
		}
	}
}

func TestReadDirSizes(t *testing.T) {
	im := Build(Opts{}, sampleTree())
	v := mustOpen(t, im)
	l, err := v.ReadDir("sources")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Info{}
	for _, i := range l {
		got[i.Name] = i
	}
	if got["install.wim"].Size != 30000 || !got["Deep"].IsDir {
		t.Errorf("%+v", got)
	}
}

func TestUnicodeNames(t *testing.T) {
	im := Build(Opts{}, sampleTree())
	v := mustOpen(t, im)
	l, err := v.ReadDir("unicode")
	if err != nil {
		t.Fatal(err)
	}
	if got := listNames(l); !slices.Equal(got, []string{"café.txt", "emoji-😀.bin", "日本語.txt"}) {
		t.Fatalf("%q", got)
	}
	// Folding of case works beyond ASCII.
	for _, p := range []string{"UNICODE/CAFÉ.TXT", "unicode/Emoji-😀.BIN"} {
		if _, err := v.Open(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestExactNameWins(t *testing.T) {
	im := Build(Opts{}, DirNode("", FileNode("A.txt", []byte("upper")), FileNode("a.txt", []byte("lower"))))
	v := mustOpen(t, im)
	for name, want := range map[string]string{"A.txt": "upper", "a.txt": "lower", "A.TXT": "upper"} {
		f, err := v.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 5)
		f.ReadAt(b, 0)
		if string(b) != want {
			t.Errorf("%s: %q", name, b)
		}
	}
}

func TestPaths(t *testing.T) {
	v := mustOpen(t, Build(Opts{}, sampleTree()))
	for _, p := range []string{"", "/", ".", "./sources//", "//sources/./Deep/"} {
		if st, err := v.Stat(p); err != nil || !st.IsDir {
			t.Errorf("%q: %v %v", p, st, err)
		}
	}
	for p, want := range map[string]error{
		"nothing":                 fs.ErrNotExist,
		"sources/missing/x":       fs.ErrNotExist,
		"README.TXT/x":            ErrNotDir,
		"sources/../README.TXT":   fs.ErrInvalid,
		strings.Repeat("a/", 100): fs.ErrInvalid,
		strings.Repeat("a", 5000): fs.ErrInvalid,
	} {
		if _, err := v.Stat(p); !errors.Is(err, want) {
			t.Errorf("%.20q: %v, want %v", p, err, want)
		}
	}
	if _, err := v.Open("sources"); !errors.Is(err, ErrIsDir) {
		t.Errorf("open dir: %v", err)
	}
	if _, err := v.ReadDir("README.TXT"); !errors.Is(err, ErrNotDir) {
		t.Errorf("readdir file: %v", err)
	}
}

// A file of five pieces of about a gigabyte, as install.wim is on a Windows disc.
func TestBigFileFivePieces(t *testing.T) {
	gen := func(off int64) byte { return byte(off*31 + off>>11 + off>>29) }
	const piece = int64(0x3fffffff &^ (blockSize - 1))
	size := 4*piece + 500_000_000
	n := &Node{Name: "install.wim", Size: size, Gen: gen}
	im := Build(Opts{}, DirNode("", DirNode("sources", n), FileNode("after.txt", []byte("tail"))))
	if im.Size() < size {
		t.Fatalf("image of %d bytes", im.Size())
	}
	v := mustOpen(t, im)
	f, err := v.Open("sources/install.wim")
	if err != nil {
		t.Fatal(err)
	}
	if f.Size() != size || len(f.ext) != 5 {
		t.Fatalf("size %d in %d extents", f.Size(), len(f.ext))
	}
	rng := rand.New(rand.NewSource(1))
	offs := []int64{0, 1, piece - 3, piece, piece + 1, 2*piece - 10, 3*piece - 1, 4*piece - 5000, 4*piece + 7, size - 100}
	for range 50 {
		offs = append(offs, rng.Int63n(size))
	}
	for _, off := range offs {
		for _, n := range []int{1, 100, 9000} {
			buf := make([]byte, n)
			got, err := f.ReadAt(buf, off)
			w := int(min(int64(n), size-off))
			if got != w {
				t.Fatalf("ReadAt(%d, %d) = %d, %v", n, off, got, err)
			}
			for i := range w {
				if buf[i] != gen(off+int64(i)) {
					t.Fatalf("byte %d of read at %d is wrong", i, off)
				}
			}
		}
	}
	// A read across the whole boundary of two pieces.
	buf := make([]byte, 1<<20)
	if _, err := f.ReadAt(buf, piece-(1<<19)); err != nil {
		t.Fatal(err)
	}
	for i := range buf {
		if buf[i] != gen(piece-(1<<19)+int64(i)) {
			t.Fatalf("boundary byte %d", i)
		}
	}
	// The file that follows is still in its place.
	g, err := v.Open("after.txt")
	if err != nil {
		t.Fatal(err)
	}
	checkFile(t, g, []byte("tail"), "after")
}

func TestReadAtContract(t *testing.T) {
	data := pseudo(5000, 9)
	v := mustOpen(t, Build(Opts{MaxPiece: 2048}, DirNode("", FileNode("f", data))))
	f, _ := v.Open("f")
	buf := make([]byte, 100)
	if n, err := f.ReadAt(buf, 4950); n != 50 || err != io.EOF {
		t.Errorf("end: %d %v", n, err)
	}
	if n, err := f.ReadAt(buf, 5000); n != 0 || err != io.EOF {
		t.Errorf("at end: %d %v", n, err)
	}
	if n, err := f.ReadAt(buf, 1<<40); n != 0 || err != io.EOF {
		t.Errorf("far: %d %v", n, err)
	}
	if n, err := f.ReadAt(nil, 5000); n != 0 || err != nil {
		t.Errorf("empty at end: %d %v", n, err)
	}
	if _, err := f.ReadAt(buf, -1); err == nil {
		t.Error("negative offset")
	}
	if n, err := f.ReadAt(buf[:50], 4950); n != 50 || (err != nil && err != io.EOF) {
		t.Errorf("exact end: %d %v", n, err)
	}
}

func TestConcurrentReads(t *testing.T) {
	data := pseudo(200_000, 11)
	v := mustOpen(t, Build(Opts{MaxPiece: 4096, ADsInEntry: 5}, DirNode("", DirNode("d", FileNode("f", data)), FileNode("g", data[:10]))))
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(g)))
			for range 200 {
				f, err := v.Open("D/F")
				if err != nil {
					t.Error(err)
					return
				}
				off := rng.Intn(len(data))
				buf := make([]byte, rng.Intn(20000))
				n, _ := f.ReadAt(buf, int64(off))
				if !bytes.Equal(buf[:n], data[off:off+n]) {
					t.Error("wrong data")
					return
				}
				if _, err := v.ReadDir("/d"); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// Every refusal is by name, and is an ErrUnsupported.
func TestRefusals(t *testing.T) {
	setMaps := func(maps ...[]byte) func([]byte) {
		return func(b []byte) {
			var all []byte
			for _, m := range maps {
				all = append(all, m...)
			}
			put32(b[264:], uint32(len(all)))
			put32(b[268:], uint32(len(maps)))
			copy(b[440:], all)
		}
	}
	type2 := func(id string) []byte {
		m := make([]byte, 64)
		m[0], m[1] = 2, 64
		copy(m[4:], Regid(id, 0x0150))
		return m
	}
	type1 := []byte{1, 6, 1, 0, 0, 0}
	entry := func(f func([]byte)) Opts {
		return Opts{Mut: map[string]func([]byte){"fe:file": f}}
	}
	tests := []struct {
		name string
		o    Opts
		want string
	}{
		{"block size", Opts{Mut: map[string]func([]byte){"lvd": func(b []byte) { put32(b[212:], 4096) }}}, "logical block size 4096"},
		{"domain", Opts{Mut: map[string]func([]byte){"lvd": func(b []byte) { copy(b[216:], Regid("*Something else", 0)) }}}, "*OSTA UDF Compliant"},
		{"revision", Opts{Revision: 0x0300}, "UDF revision 3.00"},
		{"virtual", Opts{Mut: map[string]func([]byte){"lvd": setMaps(type1, type2("*UDF Virtual Partition"))}}, "virtual partition"},
		{"sparable", Opts{Mut: map[string]func([]byte){"lvd": setMaps(type2("*UDF Sparable Partition"))}}, "sparable partition"},
		{"metadata", Opts{Mut: map[string]func([]byte){"lvd": setMaps(type1, type2("*UDF Metadata Partition"))}}, "metadata partition"},
		{"type 2 other", Opts{Mut: map[string]func([]byte){"lvd": setMaps(type2("*Mine"))}}, "type 2 partition map"},
		{"two partitions", Opts{Mut: map[string]func([]byte){"lvd": setMaps(type1, type1)}}, "2 partitions"},
		{"map type 7", Opts{Mut: map[string]func([]byte){"lvd": setMaps([]byte{7, 6, 0, 0, 0, 0})}}, "partition map type 7"},
		{"partition contents", Opts{Mut: map[string]func([]byte){"pd": func(b []byte) { copy(b[24:], Regid("+CD001", 0)) }}}, "contents"},
		{"file set in other partition", Opts{Mut: map[string]func([]byte){"lvd": func(b []byte) { put16(b[256:], 1) }}}, "partition reference 1"},
		{"root in other partition", Opts{Mut: map[string]func([]byte){"fsd": func(b []byte) { put16(b[408:], 1) }}}, "partition reference 1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			im := Build(tc.o, DirNode("", FileNode("file", []byte("x"))))
			_, err := Open(im, im.Size())
			if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
		})
	}

	entries := []struct {
		name string
		f    func([]byte)
		want string
	}{
		{"strategy 4096", func(b []byte) { put16(b[20:], 4096) }, "ICB strategy type 4096"},
		{"strategy 0", func(b []byte) { put16(b[20:], 0) }, "ICB strategy type 0"},
		{"symlink", func(b []byte) { b[27] = 12 }, "symbolic link"},
		{"real-time", func(b []byte) { b[27] = 249 }, "real-time"},
		{"device", func(b []byte) { b[27] = 6 }, "file type 6"},
		{"transformed", func(b []byte) { put16(b[34:], le16(b[34:])|1<<11) }, "transformed"},
		{"extended ADs", func(b []byte) { put16(b[34:], le16(b[34:])&^7|2) }, "extended allocation"},
		{"AD type 5", func(b []byte) { put16(b[34:], le16(b[34:])&^7|5) }, "allocation descriptor type 5"},
		{"indirect entry", func(b []byte) { put16(b[0:], 259) }, "indirect entry"},
		{"extent in other partition", func(b []byte) { put16(b[34:], le16(b[34:])&^7|1); put16(b[176+8:], 1) }, "partition reference 1"},
	}
	for _, tc := range entries {
		t.Run(tc.name, func(t *testing.T) {
			o := entry(tc.f)
			if tc.name == "indirect entry" {
				// Only the tag identifier changes; the tag is made again after.
				o = Opts{Mut: map[string]func([]byte){"fe:file": func(b []byte) {}}}
			}
			im := Build(o, DirNode("", FileNode("file", []byte("x"))))
			if tc.name == "indirect entry" {
				retag(im, 260+2, 259)
			}
			v, err := Open(im, im.Size())
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "extent in other partition" {
				// A long_ad is needed for the partition reference: make it so.
				im = Build(Opts{AD: "long", Mut: map[string]func([]byte){"fe:file": func(b []byte) { put16(b[176+8:], 1) }}}, DirNode("", FileNode("file", []byte("x"))))
				v = mustOpen(t, im)
			}
			_, err = v.Open("file")
			if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
			// A listing of the directory names it too.
			if _, err := v.ReadDir("/"); !errors.Is(err, ErrUnsupported) {
				t.Errorf("ReadDir: %v", err)
			}
		})
	}
}

// retag changes the tag identifier of the descriptor at a block of the partition
// and makes its checksum again.
func retag(im *Image, sector int64, id uint16) {
	b := im.Block(sector)
	put16(b, id)
	var sum byte
	for i, x := range b[:16] {
		if i != 4 {
			sum += x
		}
	}
	b[4] = sum
}

func TestNotUDF(t *testing.T) {
	// A plain ISO 9660 disc, and nothing at all.
	iso := make([]byte, 300*blockSize)
	copy(iso[16*blockSize:], "\x01CD001\x01")
	copy(iso[17*blockSize:], "\xffCD001\x01")
	for name, b := range map[string][]byte{"iso9660": iso, "zeros": make([]byte, 300*blockSize), "tiny": {1, 2, 3}} {
		if _, err := Open(bytes.NewReader(b), int64(len(b))); !errors.Is(err, ErrNotUDF) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// NSR without BEA is not a UDF volume either.
	im := Build(Opts{}, DirNode(""))
	im.Block(17)[1] = 'X'
	if _, err := Open(im, im.Size()); !errors.Is(err, ErrNotUDF) {
		t.Errorf("no BEA01: %v", err)
	}
	if _, err := Open(nil, 10); err == nil {
		t.Error("nil reader")
	}
	if _, err := Open(bytes.NewReader(nil), 0); err == nil {
		t.Error("size 0")
	}
}

// Damage that the tags must show. Each case changes bytes of a good image.
func TestDamage(t *testing.T) {
	tree := func() *Node {
		return DirNode("", FileNode("f", pseudo(5000, 2)), DirNode("d", FileNode("g", []byte("g"))))
	}
	o := Opts{MaxPiece: 2048, ADsInEntry: 2}
	probe := func(im *Image) error {
		v, err := Open(im, im.Size())
		if err != nil {
			return err
		}
		if _, err := v.ReadDir("/"); err != nil {
			return err
		}
		if _, err := v.ReadDir("d"); err != nil {
			return err
		}
		f, err := v.Open("f")
		if err != nil {
			return err
		}
		_, err = f.ReadAt(make([]byte, 5000), 0)
		return err
	}
	if err := probe(Build(o, tree())); err != nil {
		t.Fatal(err)
	}
	base := Build(o, tree())
	part := base.PartStart()
	tests := []struct {
		name string
		at   int64 // byte offset
		do   func(b []byte)
	}{
		{"anchor checksum", 256 * blockSize, func(b []byte) { b[4]++ }},
		{"anchor crc", 256 * blockSize, func(b []byte) { b[8]++ }},
		{"anchor body", 256*blockSize + 20, func(b []byte) { b[0] ^= 1 }},
		{"anchor location", 256 * blockSize, func(b []byte) { b[12]++; b[4]++ }},
		{"anchor version", 256 * blockSize, func(b []byte) { b[2] = 9; b[4] -= 7 }},
		{"anchor crc length", 256 * blockSize, func(b []byte) { b[10] = 0xff; b[11] = 0xff; b[4] += 0xfe }},
		{"anchor id", 256 * blockSize, func(b []byte) { b[0] = 3; b[4]++ }},
		{"vds pd crc", 34 * blockSize, func(b []byte) { b[30]++ }},
		{"vds lvd body", 35*blockSize + 400, func(b []byte) { b[0] ^= 1 }},
		{"fsd crc", part * blockSize, func(b []byte) { b[100]++ }},
		{"root entry checksum", (part + 1) * blockSize, func(b []byte) { b[4]++ }},
		{"root entry crc", (part + 1) * blockSize, func(b []byte) { b[8]++ }},
		{"root entry location", (part + 1) * blockSize, func(b []byte) { b[12] = 9; b[4] += 9 - 1 }},
		{"directory entry crc", (part + 2) * blockSize, func(b []byte) { b[8]++ }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			im := Build(o, tree())
			// Both anchors must be damaged for the volume itself to be lost,
			// and both descriptor sequences for the descriptors.
			b := slices.Clone(im.Block(tc.at / blockSize))
			tc.do(b[tc.at%blockSize:])
			copy(im.Block(tc.at/blockSize), b)
			if strings.HasPrefix(tc.name, "vds") {
				copy(im.Block(tc.at/blockSize+16), b) // the reserve sequence is 16 sectors on
				im.Block(tc.at/blockSize + 16)[12] += 16
				im.Block(tc.at/blockSize + 16)[4] += 16
				// Tags at 48 + n carry location 48 + n; fix the one we copied.
				im.Block(tc.at/blockSize + 16)[12] = byte(tc.at/blockSize + 16)
			}
			err := probe(im)
			if err == nil {
				t.Fatal("no error")
			}
			if !errors.Is(err, ErrCorrupt) {
				t.Errorf("got %v", err)
			}
		})
	}
}

func TestReserveSequenceSavesDamagedMain(t *testing.T) {
	im := Build(Opts{}, DirNode("", FileNode("f", []byte("x"))))
	im.Block(34)[30]++ // main PD: bad CRC
	v, err := Open(im, im.Size())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Open("f"); err != nil {
		t.Fatal(err)
	}
}

func TestSecondAnchor(t *testing.T) {
	im := Build(Opts{EndAnchor: true, PadSectors: 1000}, DirNode("", FileNode("f", []byte("x"))))
	im.Block(256)[4]++
	if _, err := Open(im, im.Size()); err != nil {
		t.Fatalf("the anchor at the end should do: %v", err)
	}
}

func TestStructuralCorruption(t *testing.T) {
	tests := []struct {
		name string
		o    Opts
		root *Node
	}{
		{"extent outside partition", Opts{Mut: map[string]func([]byte){"fe:f": func(b []byte) { put32(b[180:], 100000) }}}, DirNode("", FileNode("f", []byte("x")))},
		{"size above extents", Opts{Mut: map[string]func([]byte){"fe:f": func(b []byte) { put64(b[56:], 99999) }}}, DirNode("", FileNode("f", []byte("x")))},
		{"size above 2^62", Opts{Mut: map[string]func([]byte){"fe:f": func(b []byte) { put64(b[56:], 1<<63) }}}, DirNode("", FileNode("f", []byte("x")))},
		{"embedded size above data", Opts{AD: "embed", Mut: map[string]func([]byte){"fe:f": func(b []byte) { put64(b[56:], 99) }}}, DirNode("", FileNode("f", []byte("x")))},
		{"descriptors beyond block", Opts{Mut: map[string]func([]byte){"fe:f": func(b []byte) { put32(b[172:], 5000) }}}, DirNode("", FileNode("f", []byte("x")))},
		{"extended attributes beyond block", Opts{Mut: map[string]func([]byte){"fe:f": func(b []byte) { put32(b[168:], 1<<31) }}}, DirNode("", FileNode("f", []byte("x")))},
		{"half a descriptor", Opts{Mut: map[string]func([]byte){"fe:f": func(b []byte) { put32(b[172:], 5) }}}, DirNode("", FileNode("f", []byte("x")))},
		{"not a block multiple before the last", Opts{MaxPiece: 3000, Mut: map[string]func([]byte){}}, DirNode("", FileNode("f", pseudo(8000, 1)))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			im := Build(tc.o, tc.root)
			v, err := Open(im, im.Size())
			if err == nil {
				_, err = v.Open("f")
			}
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestContinuationLoop(t *testing.T) {
	// The continuation extent points to itself.
	im := Build(Opts{MaxPiece: 2048, ADsInEntry: 2}, DirNode("", FileNode("f", pseudo(10000, 1))))
	v := mustOpen(t, im)
	e, err := v.readEntry(1 + 0)
	_ = e
	_ = err
	// Find the continuation block: the entry's last descriptor.
	ent := im.Block(im.Size()/blockSize - 1) // not reliable; search instead
	_ = ent
	var cont int64 = -1
	for s := v.partStart; s < v.partStart+v.partLen; s++ {
		if le16(im.Block(s)) == 258 {
			cont = s
			break
		}
	}
	if cont < 0 {
		t.Fatal("no continuation block")
	}
	// Make the last descriptor in the continuation point to the continuation.
	b := im.Block(cont)
	l := int(le32(b[20:]))
	put32(b[24+l-8:], uint32(24+8)|3<<30)
	put32(b[24+l-4:], uint32(cont-v.partStart))
	TagBlock(b, 258, uint32(cont-v.partStart), 8+l)
	_, err = v.Open("f")
	if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "loop") {
		t.Fatalf("got %v", err)
	}
}

func TestTooManyExtents(t *testing.T) {
	// maxExtents extents of a block each, chained through continuation extents.
	var parts []Part
	for range maxExtents + 10 {
		parts = append(parts, Part{N: blockSize})
	}
	n := &Node{Name: "f", Size: int64(len(parts)) * blockSize, Gen: func(int64) byte { return 1 }, Parts: parts}
	im := Build(Opts{ADsInEntry: 200}, DirNode("", n))
	v := mustOpen(t, im)
	_, err := v.Open("f")
	if !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "extents") {
		t.Fatalf("got %v", err)
	}
}

func TestTooManyContinuations(t *testing.T) {
	var parts []Part
	for range 3 * maxContinuation {
		parts = append(parts, Part{N: blockSize})
	}
	n := &Node{Name: "f", Size: int64(len(parts)) * blockSize, Gen: func(int64) byte { return 1 }, Parts: parts}
	im := Build(Opts{ADsInEntry: 2}, DirNode("", n))
	v := mustOpen(t, im)
	_, err := v.Open("f")
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("got %v", err)
	}
}

func TestDirectoryLimits(t *testing.T) {
	// A directory entry cut in the middle, and one whose length is wrong.
	for name, f := range map[string]func(dirBlock []byte){
		"length of name": func(b []byte) { b[19] = 250 },
		"tag id":         func(b []byte) { put16(b, 258) },
		"impl use":       func(b []byte) { put16(b[36:], 60000) },
	} {
		t.Run(name, func(t *testing.T) {
			im := Build(Opts{}, DirNode("", FileNode("aaa", []byte("x")), FileNode("bbb", []byte("y"))))
			v := mustOpen(t, im)
			// The root's data is the block after the last entry: find it.
			var blk []byte
			for s := v.partStart; s < v.partStart+v.partLen; s++ {
				if b := im.Block(s); le16(b) == 257 {
					blk = b
					break
				}
			}
			// The first entry is the parent (40 bytes); change the second.
			f(blk[40:])
			if _, err := v.ReadDir("/"); err == nil {
				t.Fatal("no error")
			}
		})
	}
}

func TestTruncatedDisc(t *testing.T) {
	data := pseudo(20000, 3)
	im := Build(Opts{MaxPiece: 4096}, DirNode("", FileNode("f", data), DirNode("d", FileNode("g", []byte("g")))))
	full := im.Size()
	cases := 0
	for cut := int64(0); cut <= full; cut += blockSize {
		v, err := Open(im, cut)
		if err != nil {
			if cut > 261*blockSize && !errors.Is(err, ErrTruncated) {
				// After the anchor, the structures that fail are cut off.
				t.Errorf("cut %d: %v", cut, err)
			}
			continue
		}
		cases++
		for _, p := range []string{"f", "d/g", "d"} {
			f, err := v.Open(p)
			if err != nil {
				if !errors.Is(err, ErrTruncated) && !errors.Is(err, ErrIsDir) {
					t.Errorf("cut %d, %s: %v", cut, p, err)
				}
				continue
			}
			buf := make([]byte, f.Size())
			if _, err := f.ReadAt(buf, 0); err != nil && err != io.EOF {
				t.Errorf("cut %d, %s: read %v", cut, p, err)
			}
		}
	}
	if cases == 0 {
		t.Fatal("no truncated image opened")
	}
	// A reader that holds fewer bytes than the size says.
	short := io.NewSectionReader(im, 0, 263*blockSize)
	v, err := Open(short, full)
	if err == nil {
		_, err = v.Open("f")
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("short reader: %v", err)
	}
}

func TestReaderErrorsPass(t *testing.T) {
	im := Build(Opts{}, DirNode("", FileNode("f", []byte("x"))))
	boom := errors.New("boom")
	r := readerFunc(func(p []byte, off int64) (int, error) {
		if off >= 261*blockSize {
			return 0, boom
		}
		return im.ReadAt(p, off)
	})
	v, err := Open(r, im.Size())
	if err == nil {
		_, err = v.ReadDir("/")
	}
	if !errors.Is(err, boom) {
		t.Errorf("got %v", err)
	}
}

type readerFunc func(p []byte, off int64) (int, error)

func (f readerFunc) ReadAt(p []byte, off int64) (int, error) { return f(p, off) }

func TestCRC(t *testing.T) {
	// The example of ECMA-167 3/7.2.6: #70 #6A #77 gives #3299.
	if got := crc16([]byte{0x70, 0x6a, 0x77}); got != 0x3299 {
		t.Fatalf("%#x", got)
	}
}

func TestDecodeName(t *testing.T) {
	for _, tc := range []struct {
		in   []byte
		want string
		err  bool
	}{
		{nil, "", false},
		{[]byte{8}, "", false},
		{[]byte{8, 'a', 0xe9}, "aé", false},
		{[]byte{16, 0x65, 0xe5, 0x67, 0x2c}, "日本", false},
		{[]byte{16, 0xd8, 0x3d, 0xde, 0x00}, "😀", false},
		{[]byte{16, 0xd8, 0x3d}, "�", false},
		{[]byte{16, 0x65}, "", true},
		{[]byte{9, 'a'}, "", true},
	} {
		got, err := decodeName(tc.in)
		if (err != nil) != tc.err || got != tc.want {
			t.Errorf("%x: %q %v", tc.in, got, err)
		}
	}
}

// Deleted entries use the compression IDs 254 and 255 and are skipped before
// their names are read, so such a name never reaches decodeName.
func TestDeletedWideName(t *testing.T) {
	im := Build(Opts{Wide: true}, DirNode("", &Node{Name: "gone", Deleted: true, Data: []byte("x"), Size: 1}, FileNode("kept", []byte("k"))))
	v := mustOpen(t, im)
	l, err := v.ReadDir("/")
	if err != nil || len(l) != 1 || l[0].Name != "kept" {
		t.Fatalf("%v %v", l, err)
	}
}

func TestEmptyAndEmbeddedFiles(t *testing.T) {
	im := Build(Opts{AD: "embed"}, DirNode("", FileNode("e", nil), FileNode("s", []byte("small")), FileNode("big", pseudo(3000, 1))))
	v := mustOpen(t, im)
	for _, n := range []string{"e", "s", "big"} {
		f, err := v.Open(n)
		if err != nil {
			t.Fatal(n, err)
		}
		buf := make([]byte, 10000)
		got, err := f.ReadAt(buf, 0)
		if int64(got) != f.Size() || (f.Size() > 0 && err != io.EOF) {
			t.Errorf("%s: %d %v", n, got, err)
		}
	}
}

// Real discs: set WEI_TEST_WINDOWS_ISO to a Windows installation ISO.
func TestRealDisc(t *testing.T) {
	path := os.Getenv("WEI_TEST_WINDOWS_ISO")
	if path == "" {
		t.Skip("WEI_TEST_WINDOWS_ISO is not set")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()
	v, err := Open(f, st.Size())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("UDF revision %x", v.Revision())
	l, err := v.ReadDir("/")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, i := range l {
		names = append(names, i.Name)
	}
	t.Logf("root: %v", names)
	wim, err := v.Open("sources/install.wim")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("install.wim: %d bytes in %d extents", wim.Size(), len(wim.ext))
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(wim, 0, 16<<20)); err != nil {
		t.Fatal(err)
	}
	t.Logf("first 16 MiB sha256 %s", hex.EncodeToString(h.Sum(nil)))
	if wim.Size() > 4<<30 && len(wim.ext) < 2 {
		t.Errorf("a file of %d bytes in one extent", wim.Size())
	}
	_ = fmt.Sprint
}

func put16(b []byte, v uint16) { b[0], b[1] = byte(v), byte(v>>8) }
func put32(b []byte, v uint32) { put16(b, uint16(v)); put16(b[2:], uint16(v>>16)) }
func put64(b []byte, v uint64) { put32(b, uint32(v)); put32(b[4:], uint32(v>>32)) }

func listNames(l []Info) []string {
	var out []string
	for _, i := range l {
		out = append(out, i.Name)
	}
	slices.Sort(out)
	return out
}
