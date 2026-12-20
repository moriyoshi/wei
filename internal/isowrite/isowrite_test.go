package isowrite

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

var when = time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)

// reader is an independent, minimal ISO 9660 reader for the tests. It reads
// either tree and the path tables, and checks that they agree with the
// directory records.
type reader struct {
	t   *testing.T
	img []byte
}

type rec struct {
	name     string
	lba, len uint32
	dir      bool
}

func (r *reader) sec(n uint32) []byte {
	if int(n+1)*sector > len(r.img) {
		r.t.Fatalf("extent %d is beyond the image (%d bytes)", n, len(r.img))
	}
	return r.img[int(n)*sector : int(n+1)*sector]
}

func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

func (r *reader) records(lba, size uint32, joliet bool) []rec {
	var out []rec
	data := r.img[int(lba)*sector : int(lba)*sector+int(size)]
	for off := 0; off < len(data); {
		l := int(data[off])
		if l == 0 {
			off = (off/sector + 1) * sector
			continue
		}
		b := data[off : off+l]
		if l%2 != 0 {
			r.t.Fatalf("odd record length %d", l)
		}
		// both-endian fields must agree
		if le32(b[2:]) != binary.BigEndian.Uint32(b[6:]) || le32(b[10:]) != binary.BigEndian.Uint32(b[14:]) {
			r.t.Fatalf("both-endian mismatch in a record")
		}
		id := b[33 : 33+int(b[32])]
		var name string
		switch {
		case len(id) == 1 && id[0] == 0:
			name = "."
		case len(id) == 1 && id[0] == 1:
			name = ".."
		case joliet:
			u := make([]uint16, len(id)/2)
			for i := range u {
				u[i] = binary.BigEndian.Uint16(id[2*i:])
			}
			name = string(utf16.Decode(u))
		default:
			name = string(id)
		}
		out = append(out, rec{name: name, lba: le32(b[2:]), len: le32(b[10:]), dir: b[25]&2 != 0})
		off += l
	}
	return out
}

// walk returns path -> content for files (and path+"/" for folders).
func (r *reader) walk(joliet bool) map[string][]byte {
	vd := r.sec(16 + 0)
	if joliet {
		vd = r.sec(17)
		if vd[0] != 2 || !bytes.Equal(vd[88:91], []byte("%/E")) {
			r.t.Fatalf("no Joliet descriptor")
		}
	} else if vd[0] != 1 {
		r.t.Fatalf("no primary descriptor")
	}
	if string(vd[1:6]) != "CD001" {
		r.t.Fatalf("bad magic")
	}
	root := vd[156:190]
	out := map[string][]byte{}
	var walk func(prefix string, lba, size uint32)
	walk = func(prefix string, lba, size uint32) {
		for _, e := range r.records(lba, size, joliet) {
			if e.name == "." || e.name == ".." {
				continue
			}
			name := e.name
			if !joliet && !e.dir {
				name = strings.TrimSuffix(name, ";1")
			}
			if e.dir {
				out[prefix+name+"/"] = nil
				walk(prefix+name+"/", e.lba, e.len)
			} else {
				out[prefix+name] = append([]byte{}, r.img[int(e.lba)*sector:int(e.lba)*sector+int(e.len)]...)
			}
		}
	}
	walk("", le32(root[2:]), le32(root[10:]))
	return out
}

// pathTable decodes one path table and checks it against the directory tree.
func (r *reader) checkPathTable(joliet, little bool) {
	vd := r.sec(16)
	if joliet {
		vd = r.sec(17)
	}
	size := le32(vd[132:])
	var lba uint32
	if little {
		lba = le32(vd[140:])
	} else {
		lba = binary.BigEndian.Uint32(vd[148:])
	}
	if size == 0 || lba == 0 {
		r.t.Fatalf("joliet=%v little=%v: the path table is empty (size %d, lba %d)", joliet, little, size, lba)
	}
	data := r.img[int(lba)*sector : int(lba)*sector+int(size)]
	type ent struct {
		name   string
		lba    uint32
		parent int
	}
	var ents []ent
	for off := 0; off < len(data); {
		n := int(data[off])
		var l uint32
		var p int
		if little {
			l, p = binary.LittleEndian.Uint32(data[off+2:]), int(binary.LittleEndian.Uint16(data[off+6:]))
		} else {
			l, p = binary.BigEndian.Uint32(data[off+2:]), int(binary.BigEndian.Uint16(data[off+6:]))
		}
		id := data[off+8 : off+8+n]
		name := string(id)
		if joliet && n > 1 {
			u := make([]uint16, n/2)
			for i := range u {
				u[i] = binary.BigEndian.Uint16(id[2*i:])
			}
			name = string(utf16.Decode(u))
		}
		ents = append(ents, ent{name, l, p})
		off += 8 + n + n%2
	}
	if len(ents) == 0 || ents[0].parent != 1 {
		r.t.Fatalf("the root entry of the path table is wrong: %+v", ents)
	}
	// every entry's extent must hold "." pointing at itself and ".." at the parent's extent
	rootRec := vd[156:190]
	if ents[0].lba != le32(rootRec[2:]) {
		r.t.Fatalf("the root in the path table is at %d, the descriptor says %d", ents[0].lba, le32(rootRec[2:]))
	}
	for i, e := range ents {
		if e.parent < 1 || e.parent > len(ents) || (i > 0 && e.parent > i) {
			r.t.Fatalf("entry %d (%q) has a bad parent %d", i+1, e.name, e.parent)
		}
		recs := r.records(e.lba, sector, joliet)
		if recs[0].name != "." || recs[0].lba != e.lba {
			r.t.Fatalf("entry %d (%q): its extent doesn't start with itself", i+1, e.name)
		}
		if recs[1].lba != ents[e.parent-1].lba {
			r.t.Fatalf("entry %d (%q): .. is at %d, the parent entry is at %d", i+1, e.name, recs[1].lba, ents[e.parent-1].lba)
		}
	}
}

func (r *reader) countDirs(m map[string][]byte) int {
	n := 1
	for k := range m {
		if strings.HasSuffix(k, "/") {
			n++
		}
	}
	return n
}

func mkimg(t *testing.T, label string, files []File) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := Write(&b, label, files, when); err != nil {
		t.Fatal(err)
	}
	if b.Len()%sector != 0 {
		t.Fatalf("the image is %d bytes, not whole sectors", b.Len())
	}
	return b.Bytes()
}

func sample() []File {
	return []File{
		{Name: "Autounattend.xml", Data: []byte("<unattend/>\n")},
		{Name: "winfsp-2.2.26323.msi", Data: bytes.Repeat([]byte{0xAB}, 5000)},
		{Name: "provision/build.ps1", Data: []byte("Write-Host 'hi'\r\n")},
		{Name: "provision/SetupComplete.cmd", Data: []byte("@echo off\r\n")},
		{Name: "provision/oobe-unattend.xml", Data: nil}, // empty file
		{Name: "provision/sub/deeper/æøå ünï.txt", Data: []byte("unicode")},
	}
}

func TestRoundTripBothTrees(t *testing.T) {
	files := sample()
	img := mkimg(t, "PROVISION", files)
	r := &reader{t: t, img: img}
	want := map[string][]byte{"provision/": nil, "provision/sub/": nil, "provision/sub/deeper/": nil}
	for _, f := range files {
		want[f.Name] = f.Data
	}
	jol := r.walk(true)
	if len(jol) != len(want) {
		t.Fatalf("Joliet tree has %d entries, want %d: %v", len(jol), len(want), keys(jol))
	}
	for k, v := range want {
		got, ok := jol[k]
		if !ok || !bytes.Equal(got, v) {
			t.Errorf("Joliet %q: found=%v, content differs=%v", k, ok, !bytes.Equal(got, v))
		}
	}
	// The ISO 9660 tree has the same shape with short names, and the same bytes.
	iso := r.walk(false)
	if len(iso) != len(want) {
		t.Fatalf("ISO 9660 tree has %d entries, want %d: %v", len(iso), len(want), keys(iso))
	}
	var a, b []string
	for k, v := range iso {
		if !strings.HasSuffix(k, "/") {
			a = append(a, string(v))
		}
	}
	for k, v := range want {
		if !strings.HasSuffix(k, "/") {
			b = append(b, string(v))
		}
	}
	sort.Strings(a)
	sort.Strings(b)
	if strings.Join(a, "\x00") != strings.Join(b, "\x00") {
		t.Errorf("the contents of the ISO 9660 tree differ")
	}
	for _, j := range []bool{false, true} {
		for _, l := range []bool{false, true} {
			r.checkPathTable(j, l)
		}
	}
	// The path table has one entry per folder (the point of this package).
	vd := r.sec(17)
	data := r.img[int(le32(vd[140:]))*sector : int(le32(vd[140:]))*sector+int(le32(vd[132:]))]
	n := 0
	for off := 0; off < len(data); n++ {
		l := int(data[off])
		off += 8 + l + l%2
	}
	if n != r.countDirs(jol) {
		t.Errorf("the Joliet path table has %d entries, the tree %d folders", n, r.countDirs(jol))
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestVolumeLabelAndSize(t *testing.T) {
	img := mkimg(t, "PROVISION", sample())
	pvd, svd := img[16*sector:], img[17*sector:]
	if got := strings.TrimSpace(string(pvd[40:72])); got != "PROVISION" {
		t.Errorf("primary label %q", got)
	}
	var u []uint16
	for i := 0; i < 32; i += 2 {
		u = append(u, binary.BigEndian.Uint16(svd[40+i:]))
	}
	if got := strings.TrimSpace(string(utf16.Decode(u))); got != "PROVISION" {
		t.Errorf("Joliet label %q", got)
	}
	if got := int(le32(pvd[80:])) * sector; got != len(img) {
		t.Errorf("the descriptor says %d bytes, the image has %d", got, len(img))
	}
}

func TestManyFilesSpanSeveralSectors(t *testing.T) {
	var files []File
	want := map[string]string{}
	for i := 0; i < 300; i++ {
		n := fmt.Sprintf("provision/file-with-a-longer-name-%04d.txt", i)
		files = append(files, File{Name: n, Data: []byte(n)})
		want[n] = n
	}
	img := mkimg(t, "MANY", files)
	r := &reader{t: t, img: img}
	for _, j := range []bool{true, false} {
		got := r.walk(j)
		if j {
			for n, c := range want {
				if string(got[n]) != c {
					t.Fatalf("%q lost", n)
				}
			}
		} else if len(got) != 301 {
			t.Fatalf("ISO 9660 tree has %d entries", len(got))
		}
		r.checkPathTable(j, true)
		r.checkPathTable(j, false)
	}
}

func TestShortNamesDoNotCollide(t *testing.T) {
	files := []File{
		{Name: "winfsp-2.2.26323.msi"}, {Name: "winfsp-2.2.26324.msi"}, {Name: "winfsp-2.3.msi"},
		{Name: "a b.txt"}, {Name: "a_b.txt"}, {Name: "provision"},
	}
	img := mkimg(t, "X", files)
	r := &reader{t: t, img: img}
	if got := r.walk(false); len(got) != len(files) {
		t.Fatalf("the ISO 9660 tree has %d entries for %d files: %v", len(got), len(files), keys(got))
	}
	if got := r.walk(true); len(got) != len(files) {
		t.Fatalf("Joliet tree has %d entries for %d files", len(got), len(files))
	}
}

func TestDeterministic(t *testing.T) {
	a, b := mkimg(t, "PROVISION", sample()), mkimg(t, "PROVISION", sample())
	if !bytes.Equal(a, b) {
		t.Fatal("the same input gives different discs")
	}
}

func TestRefusals(t *testing.T) {
	ok := []byte("x")
	long := strings.Repeat("n", 65)
	deep := "a/b/c/d/e/f/g/h/i.txt"
	cases := []struct {
		name  string
		label string
		files []File
		want  string
	}{
		{"empty label", "", nil, "label"},
		{"long label", strings.Repeat("A", 17), nil, "label"},
		{"lowercase label", "prov", nil, "label"},
		{"empty name", "X", []File{{Name: "a//b", Data: ok}}, "bad name"},
		{"dotdot", "X", []File{{Name: "../b", Data: ok}}, "bad name"},
		{"long name", "X", []File{{Name: long, Data: ok}}, "too long"},
		{"colon", "X", []File{{Name: "a:b", Data: ok}}, "forbids"},
		{"semicolon", "X", []File{{Name: "a;1", Data: ok}}, "forbids"},
		{"backslash", "X", []File{{Name: `a\b`, Data: ok}}, "forbids"},
		{"control", "X", []File{{Name: "a\nb", Data: ok}}, "forbids"},
		{"twice", "X", []File{{Name: "a", Data: ok}, {Name: "A", Data: ok}}, "twice"},
		{"file and folder", "X", []File{{Name: "a", Data: ok}, {Name: "a/b", Data: ok}}, "file and a folder"},
		{"deep", "X", []File{{Name: deep, Data: ok}}, "deep"},
	}
	for _, c := range cases {
		var b bytes.Buffer
		err := Write(&b, c.label, c.files, when)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one with %q", c.name, err, c.want)
		}
		if b.Len() != 0 {
			t.Errorf("%s: wrote %d bytes before refusing", c.name, b.Len())
		}
	}
	var many []File
	for i := 0; i <= MaxEntries; i++ {
		many = append(many, File{Name: fmt.Sprintf("f%d", i)})
	}
	if err := Write(&bytes.Buffer{}, "X", many, when); err == nil || !strings.Contains(err.Error(), "entries") {
		t.Errorf("too many entries: %v", err)
	}
}

// TestBytesFileOnDiskSizeLimit: MaxBytes counts file data.
func TestMaxBytes(t *testing.T) {
	big := make([]byte, MaxBytes/2+1)
	err := Write(&bytes.Buffer{}, "X", []File{{Name: "a", Data: big}, {Name: "b", Data: big}}, when)
	if err == nil || !strings.Contains(err.Error(), "bytes of files") {
		t.Fatalf("err = %v", err)
	}
}

// TestKernelAndTools checks the disc with tools that exist on the machine: the
// kernel can't be asked without root, but isoinfo or 7z read both trees.
func TestWithExternalReaders(t *testing.T) {
	img := mkimg(t, "PROVISION", sample())
	p := filepath.Join(t.TempDir(), "d.iso")
	if err := os.WriteFile(p, img, 0o600); err != nil {
		t.Fatal(err)
	}
	if isoinfo, err := exec.LookPath("isoinfo"); err == nil {
		for _, flags := range [][]string{{"-l"}, {"-J", "-l"}} {
			out, err := exec.Command(isoinfo, append(flags, "-i", p)...).CombinedOutput()
			if err != nil {
				t.Fatalf("isoinfo %v: %v\n%s", flags, err, out)
			}
			if !strings.Contains(string(out), "provision") && !strings.Contains(strings.ToLower(string(out)), "provision") {
				t.Errorf("isoinfo %v doesn't list the folder:\n%s", flags, out)
			}
		}
		return
	}
	if sz, err := exec.LookPath("7z"); err == nil {
		out, err := exec.Command(sz, "l", p).CombinedOutput()
		if err != nil {
			t.Fatalf("7z: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "build.ps1") {
			t.Errorf("7z doesn't list build.ps1:\n%s", out)
		}
		return
	}
	t.Skip("no isoinfo or 7z on this machine")
}
