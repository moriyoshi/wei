//go:build !windows

package guest

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

type ent struct {
	name, link string
	typ        byte
	body       string
	mode       int64
}

func mkTar(t *testing.T, ents ...ent) *bytes.Reader {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range ents {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: e.mode, Linkname: e.link, Size: int64(len(e.body))}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Mode == 0 {
			h.Mode = 0o644
			if h.Typeflag == tar.TypeDir {
				h.Mode = 0o755
			}
		}
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	return bytes.NewReader(b.Bytes())
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUnpackFileRules(t *testing.T) {
	d := t.TempDir()
	lim := FileLimits{}
	// destination is a new path: the file takes that name
	res, err := Unpack(mkTar(t, ent{name: "src.txt", body: "one"}), api.FilesQuery{Dest: d + "/a/b.txt", Kind: api.KindFile}, lim)
	if err != nil || res.Dest != d+"/a/b.txt" || read(t, d+"/a/b.txt") != "one" {
		t.Fatalf("new path: %v %+v", err, res)
	}
	// destination is an existing directory: file goes inside under its own name
	if _, err := Unpack(mkTar(t, ent{name: "src.txt", body: "two"}), api.FilesQuery{Dest: d + "/a", Kind: api.KindFile}, lim); err != nil {
		t.Fatal(err)
	}
	if read(t, d+"/a/src.txt") != "two" {
		t.Fatal("into existing dir")
	}
	// trailing slash means directory even if it does not exist yet
	if _, err := Unpack(mkTar(t, ent{name: "x.txt", body: "three"}), api.FilesQuery{Dest: d + "/new/", Kind: api.KindFile}, lim); err != nil {
		t.Fatal(err)
	}
	if read(t, d+"/new/x.txt") != "three" {
		t.Fatal("trailing slash")
	}
	// overwrite
	if _, err := Unpack(mkTar(t, ent{name: "s", body: "four", mode: 0o600}), api.FilesQuery{Dest: d + "/a/b.txt", Kind: api.KindFile}, lim); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(d + "/a/b.txt")
	if read(t, d+"/a/b.txt") != "four" || st.Mode().Perm() != 0o600 {
		t.Fatalf("overwrite: %v", st.Mode())
	}
	// more than one entry is refused
	if _, err := Unpack(mkTar(t, ent{name: "1", body: "x"}, ent{name: "2", body: "y"}), api.FilesQuery{Dest: d + "/two", Kind: api.KindFile}, lim); err == nil {
		t.Fatal("two entries accepted for a file upload")
	}
}

func TestUnpackDirRules(t *testing.T) {
	d := t.TempDir()
	lim := FileLimits{}
	tree := func() *bytes.Reader {
		return mkTar(t, ent{name: "proj/", typ: tar.TypeDir}, ent{name: "proj/f.txt", body: "f"}, ent{name: "proj/sub/", typ: tar.TypeDir, mode: 0o700},
			ent{name: "proj/sub/g.txt", body: "g"}, ent{name: "proj/link", typ: tar.TypeSymlink, link: "sub/g.txt"})
	}
	// dest does not exist: it takes the place of the top directory
	if _, err := Unpack(tree(), api.FilesQuery{Dest: d + "/one", Kind: api.KindDir}, lim); err != nil {
		t.Fatal(err)
	}
	if read(t, d+"/one/sub/g.txt") != "g" || read(t, d+"/one/link") != "g" {
		t.Fatal("rename semantics")
	}
	st, _ := os.Stat(d + "/one/sub")
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", st.Mode())
	}
	// dest exists: the top directory goes inside it
	if _, err := Unpack(tree(), api.FilesQuery{Dest: d + "/one", Kind: api.KindDir}, lim); err != nil {
		t.Fatal(err)
	}
	if read(t, d+"/one/proj/f.txt") != "f" {
		t.Fatal("nested semantics")
	}
	// contents: unpacked straight into dest
	if _, err := Unpack(mkTar(t, ent{name: "a.txt", body: "a"}, ent{name: "d/", typ: tar.TypeDir}, ent{name: "d/b.txt", body: "b"}),
		api.FilesQuery{Dest: d + "/flat", Kind: api.KindDir, Contents: true}, lim); err != nil {
		t.Fatal(err)
	}
	if read(t, d+"/flat/d/b.txt") != "b" {
		t.Fatal("contents")
	}
}

func TestUnpackRefusesEscapes(t *testing.T) {
	cases := map[string][]ent{
		"dotdot":             {{name: "../evil", body: "x"}},
		"dotdot inside":      {{name: "a/../../evil", body: "x"}},
		"absolute":           {{name: "/tmp/evil", body: "x"}},
		"absolute symlink":   {{name: "l", typ: tar.TypeSymlink, link: "/etc"}},
		"escaping symlink":   {{name: "l", typ: tar.TypeSymlink, link: "../.."}},
		"nested escape":      {{name: "a/l", typ: tar.TypeSymlink, link: "../../x"}},
		"hardlink":           {{name: "h", typ: tar.TypeLink, link: "/etc/passwd"}},
		"device":             {{name: "n", typ: tar.TypeChar}},
		"fifo":               {{name: "p", typ: tar.TypeFifo}},
		"write through link": {{name: "ok/", typ: tar.TypeDir}, {name: "ok/l", typ: tar.TypeSymlink, link: "../ok"}, {name: "ok/l/../x", body: "x"}},
	}
	for name, ents := range cases {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			dest := filepath.Join(base, "dest")
			_, err := Unpack(mkTar(t, ents...), api.FilesQuery{Dest: dest, Kind: api.KindDir, Contents: true}, FileLimits{})
			var be errBadArchive
			if !errors.As(err, &be) {
				t.Fatalf("want a refusal, got %v", err)
			}
			if _, err := os.Lstat(filepath.Join(base, "evil")); err == nil {
				t.Fatal("file escaped")
			}
		})
	}
}

func TestUnpackSymlinkThenWriteThrough(t *testing.T) {
	// A link that is fine on its own (relative, inside) must not let a later
	// entry write beyond the root through a chain of links.
	base := t.TempDir()
	dest := filepath.Join(base, "dest")
	_, err := Unpack(mkTar(t,
		ent{name: "a/", typ: tar.TypeDir},
		ent{name: "a/up", typ: tar.TypeSymlink, link: ".."},
		ent{name: "a/up/up", typ: tar.TypeSymlink, link: ".."}, // resolves to base: outside
		ent{name: "a/up/up/evil", body: "x"},
	), api.FilesQuery{Dest: dest, Kind: api.KindDir, Contents: true}, FileLimits{})
	if err == nil {
		t.Fatal("expected failure")
	}
	if _, err := os.Lstat(filepath.Join(base, "evil")); err == nil {
		t.Fatal("file escaped through chained symlinks")
	}
}

func TestUnpackLimits(t *testing.T) {
	d := t.TempDir()
	_, err := Unpack(mkTar(t, ent{name: "big", body: string(make([]byte, 5000))}), api.FilesQuery{Dest: d + "/f", Kind: api.KindFile}, FileLimits{MaxBytes: 1000})
	if err == nil {
		t.Fatal("size limit not enforced")
	}
	var ents []ent
	for i := 0; i < 20; i++ {
		ents = append(ents, ent{name: "f" + string(rune('a'+i)), body: "x"})
	}
	_, err = Unpack(mkTar(t, ents...), api.FilesQuery{Dest: d + "/many", Kind: api.KindDir, Contents: true}, FileLimits{MaxEntries: 5})
	if err == nil {
		t.Fatal("entry limit not enforced")
	}
	if _, err := Unpack(mkTar(t), api.FilesQuery{Dest: "relative", Kind: api.KindDir}, FileLimits{}); err == nil {
		t.Fatal("relative destination accepted")
	}
}

func TestSetuidBitsStripped(t *testing.T) {
	d := t.TempDir()
	_, err := Unpack(mkTar(t, ent{name: "s", body: "x", mode: 0o4755}), api.FilesQuery{Dest: d + "/s", Kind: api.KindFile}, FileLimits{})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(d + "/s")
	if st.Mode()&os.ModeSetuid != 0 {
		t.Fatal("setuid bit kept")
	}
}

// The shape that went wrong: an ansible upload of one file into a provisioning
// path that doesn't exist yet. With the slash the file goes inside a new
// directory; and a FILE left at the path (by an earlier run, with the daemon
// that wrote the file there) is named and kept, not removed.
func TestUnpackFileIntoANewDirectoryAndOverAFile(t *testing.T) {
	d := t.TempDir()
	lim := FileLimits{}
	if _, err := Unpack(mkTar(t, ent{name: "play.yml", body: "- hosts: all"}), api.FilesQuery{Dest: d + "/vagrant/", Kind: api.KindFile, Contents: true}, lim); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(d + "/vagrant"); err != nil || !st.IsDir() || read(t, d+"/vagrant/play.yml") != "- hosts: all" {
		t.Fatalf("%v", err)
	}
	if err := os.WriteFile(d+"/left", []byte("from an earlier run"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, q := range []api.FilesQuery{
		{Dest: d + "/left/", Kind: api.KindFile, Contents: true},
		{Dest: d + "/left/", Kind: api.KindDir, Contents: true},
		{Dest: d + "/left", Kind: api.KindDir, Contents: true},
	} {
		body := mkTar(t, ent{name: "play.yml", body: "x"})
		if q.Kind == api.KindDir {
			body = mkTar(t, ent{name: "t", typ: tar.TypeDir}, ent{name: "t/play.yml", body: "x"})
		}
		_, err := Unpack(body, q, lim)
		var bad errBadArchive
		if !errors.As(err, &bad) || !strings.Contains(err.Error(), d+"/left exists and is a file") {
			t.Errorf("%+v: %v", q, err)
		}
	}
	if read(t, d+"/left") != "from an earlier run" {
		t.Error("the file was changed or removed")
	}
}
