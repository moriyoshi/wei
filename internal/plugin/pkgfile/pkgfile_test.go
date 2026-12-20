package pkgfile

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type ent struct {
	name  string
	typ   byte
	body  string
	link  string
	uid   int
	gid   int
	mode  int64
	xattr map[string]string
	size  int64 // when body is empty and typ is a file: a declared size (the body is zeros)
}

func mktar(t testing.TB, gz bool, ents ...ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w io.Writer = &buf
	var zw *gzip.Writer
	if gz {
		zw = gzip.NewWriter(&buf)
		w = zw
	}
	tw := tar.NewWriter(w)
	for _, e := range ents {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: e.mode, Uid: e.uid, Gid: e.gid, Linkname: e.link, ModTime: time.Unix(1700000000, 0)}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
			if e.size > 0 {
				h.Size = e.size
			}
		}
		if len(e.xattr) > 0 {
			h.PAXRecords = map[string]string{}
			for k, v := range e.xattr {
				h.PAXRecords["SCHILY.xattr."+k] = v
			}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			body := []byte(e.body)
			if e.size > 0 {
				body = make([]byte, e.size)
			}
			if _, err := tw.Write(body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if zw != nil {
		_ = zw.Close()
	}
	return buf.Bytes()
}

func opener(b []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func goodImage(t testing.TB, extra ...ent) []byte {
	base := []ent{
		{name: "metadata.yaml", body: "architecture: x86_64\n"},
		{name: "rootfs/", typ: tar.TypeDir, mode: 0o755},
		{name: "rootfs/etc/", typ: tar.TypeDir, mode: 0o755},
		{name: "rootfs/etc/passwd", body: "root:x:0:0:root:/root:/bin/sh\n"},
		{name: "rootfs/opt/", typ: tar.TypeDir, mode: 0o755},
		{name: "rootfs/opt/prog", body: "#!prog", mode: 0o755},
	}
	return mktar(t, true, append(base, extra...)...)
}

func wantErr(t *testing.T, err error, pointer, contains string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("want an *Error naming %s, got %v", pointer, err)
	}
	if !strings.HasPrefix(e.Pointer, pointer) || !strings.Contains(e.Reason, contains) {
		t.Fatalf("want %s ... %q, got %s: %s", pointer, contains, e.Pointer, e.Reason)
	}
}

func TestScanReadsAPackage(t *testing.T) {
	img := goodImage(t)
	for _, gz := range []bool{true, false} {
		b := mktar(t, gz, ent{name: "plugin.yaml", body: "schema: 1\n"}, ent{name: "images/", typ: tar.TypeDir}, ent{name: "images/amd64.tar.gz", body: string(img)}, ent{name: "README", body: "hello"})
		c, err := Scan(bytes.NewReader(b), Limits{})
		if err != nil {
			t.Fatal(err)
		}
		if string(c.Manifest) != "schema: 1\n" || string(c.Readme) != "hello" || c.Images["amd64"].SHA256 != sum(img) || c.Images["amd64"].Size != int64(len(img)) {
			t.Fatalf("%+v", c)
		}
		rc, err := OpenImage(opener(b), "amd64", Limits{})
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(rc)
		_ = rc.Close()
		if !bytes.Equal(got, img) {
			t.Fatal("the image read back is not the one that was in the package")
		}
		if _, err := OpenImage(opener(b), "arm64", Limits{}); err == nil {
			t.Fatal("an image that is not there was opened")
		}
	}
}

func TestScanRefusesWhatAPackageMayNotHold(t *testing.T) {
	m := ent{name: "plugin.yaml", body: "x"}
	img := ent{name: "images/amd64.tar.gz", body: "i"}
	cases := []struct {
		name    string
		ents    []ent
		pointer string
		why     string
	}{
		{"dotdot", []ent{m, img, {name: "../evil", body: "x"}}, "/", "name a package may have"},
		{"absolute", []ent{m, img, {name: "/etc/passwd", body: "x"}}, "/etc/passwd", "name a package may have"},
		{"empty part", []ent{m, img, {name: "images//x", body: "x"}}, "/images//x", "name a package may have"},
		{"twice", []ent{m, img, {name: "plugin.yaml", body: "y"}}, "/plugin.yaml", "twice"},
		{"symlink", []ent{m, img, {name: "images/arm64.tar.gz", typ: tar.TypeSymlink, link: "/etc/passwd"}}, "/images/arm64.tar.gz", "not a regular file"},
		{"hard link", []ent{m, img, {name: "README", typ: tar.TypeLink, link: "plugin.yaml"}}, "/README", "not a regular file"},
		{"device", []ent{m, img, {name: "dev", typ: tar.TypeChar}}, "/dev", "not a regular file"},
		{"other folder", []ent{m, img, {name: "x/", typ: tar.TypeDir}}, "/x", "a folder"},
		{"unknown file", []ent{m, img, {name: "extra.bin", body: "x"}}, "/extra.bin", "not part of a package"},
		{"unknown architecture", []ent{m, img, {name: "images/riscv.tar.gz", body: "x"}}, "/images/riscv.tar.gz", "not one of"},
		{"big signature", []ent{m, img, {name: "plugin.sig", body: strings.Repeat("a", MaxSignatureBytes+1)}}, "/plugin.sig", "larger than"},
		{"signature twice", []ent{m, img, {name: "plugin.sig", body: "x"}, {name: "plugin.sig", body: "y"}}, "/plugin.sig", "twice"},
		{"signature as a link", []ent{m, img, {name: "plugin.sig", typ: tar.TypeSymlink, link: "plugin.yaml"}}, "/plugin.sig", "not a regular file"},
		{"no manifest", []ent{img}, "/plugin.yaml", "no manifest"},
		{"no image", []ent{m}, "/images", "no image"},
		{"big manifest", []ent{{name: "plugin.yaml", body: strings.Repeat("a", MaxManifestBytes+1)}, img}, "/plugin.yaml", "larger than"},
		{"big readme", []ent{m, img, {name: "README", body: strings.Repeat("a", MaxReadmeBytes+1)}}, "/README", "larger than"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Scan(bytes.NewReader(mktar(t, true, c.ents...)), Limits{})
			wantErr(t, err, c.pointer, c.why)
		})
	}
	t.Run("not an archive", func(t *testing.T) {
		_, err := Scan(strings.NewReader("this is not a tar file at all, only text that is long enough to fill a header block"), Limits{})
		wantErr(t, err, "/", "")
	})
	t.Run("byte limit", func(t *testing.T) {
		_, err := Scan(bytes.NewReader(mktar(t, true, m, ent{name: "images/amd64.tar.gz", body: strings.Repeat("a", 4000)})), Limits{MaxBytes: 1000})
		wantErr(t, err, "/", "more than 1000 bytes")
	})
	t.Run("entry limit", func(t *testing.T) {
		_, err := Scan(bytes.NewReader(mktar(t, true, m, img, ent{name: "README", body: "x"})), Limits{MaxEntries: 2})
		wantErr(t, err, "/", "more than 2 entries")
	})
}

func TestStore(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "pk"))
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("the bytes of a package")
	d, n, err := s.Put(bytes.NewReader(body), sum(body), 1<<20)
	if err != nil || d != sum(body) || n != int64(len(body)) {
		t.Fatal(d, n, err)
	}
	if d2, _, err := s.Put(bytes.NewReader(body), "", 1<<20); err != nil || d2 != d {
		t.Fatal("the same bytes are not the same package", err)
	}
	if err := s.Verify(d); err != nil {
		t.Fatal(err)
	}
	var mm *ErrMismatch
	if _, _, err := s.Put(bytes.NewReader(body), strings.Repeat("0", 64), 1<<20); !errors.As(err, &mm) || mm.Got != d {
		t.Fatalf("a digest that is not the bytes' was taken: %v", err)
	}
	var tl *ErrTooLarge
	if _, _, err := s.Put(bytes.NewReader(body), "", 5); !errors.As(err, &tl) {
		t.Fatalf("a package over the limit was taken: %v", err)
	}
	ents, _ := os.ReadDir(s.Dir())
	if len(ents) != 1 {
		t.Fatalf("a refused upload left a file: %v", ents)
	}
	// A file that was changed after it was stored is refused when it is used again.
	p, _ := s.Path(d)
	if err := os.WriteFile(p, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	var cc *ErrCorrupt
	if err := s.Verify(d); !errors.As(err, &cc) {
		t.Fatalf("a changed file passed: %v", err)
	}
	if _, err := s.Path("../../etc/passwd"); err == nil {
		t.Fatal("a path that is not a digest was taken")
	}
	if err := s.Delete(d); err != nil || s.Has(d) {
		t.Fatal(err)
	}
	if err := s.Delete(d); err != nil {
		t.Fatal("deleting what is gone is no error:", err)
	}
	if _, err := s.Open(d); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// ---- the rewrite ----

var program = []byte("the daemon's static program")

func opts() RewriteOptions {
	return RewriteOptions{Arch: "amd64", Plugin: "pg", PackageDigest: strings.Repeat("ab", 32), Program: program, VolumePaths: []string{"/var/lib/pg"}}
}

// rewrite runs the rewrite and reads the result back as a map from name to header and body.
type outEnt struct {
	h    tar.Header
	body string
}

func rewrite(t testing.TB, img []byte, o RewriteOptions) (map[string]outEnt, []string, error) {
	t.Helper()
	var out bytes.Buffer
	if err := RewriteImage(opener(img), &out, o); err != nil {
		return nil, nil, err
	}
	zr, err := gzip.NewReader(&out)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	m := map[string]outEnt{}
	var order []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		name := strings.TrimSuffix(h.Name, "/")
		if _, dup := m[name]; dup {
			t.Fatalf("the rewritten image has two entries for %s", name)
		}
		m[name] = outEnt{*h, string(b)}
		order = append(order, name)
	}
	return m, order, nil
}

func TestRewriteWritesItsOwnImage(t *testing.T) {
	img := goodImage(t,
		ent{name: "metadata.yaml", body: "templates:\n  /etc/x: {when: [start]}\n"},
		ent{name: "templates/", typ: tar.TypeDir},
		ent{name: "templates/x.tpl", body: "{{ config }}"},
	)
	// the image above has metadata.yaml twice: the second is refused
	_, _, err := rewrite(t, img, opts())
	wantErr(t, err, "/image/metadata.yaml", "twice")

	img = mktar(t, true,
		ent{name: "metadata.yaml", body: "templates:\n  /etc/x: {when: [start]}\nproperties:\n  provision.plugin_package: forged\n"},
		ent{name: "templates/", typ: tar.TypeDir},
		ent{name: "templates/x.tpl", body: "{{ config }}"},
		ent{name: "rootfs/", typ: tar.TypeDir, mode: 0o755},
		ent{name: "rootfs/opt/", typ: tar.TypeDir},
		ent{name: "rootfs/opt/prog", body: "p", mode: 0o4755, xattr: map[string]string{"security.capability": "\x01\x00", "user.evil": "1"}},
	)
	got, order, err := rewrite(t, img, opts())
	if err != nil {
		t.Fatal(err)
	}
	if order[0] != "metadata.yaml" {
		t.Fatalf("the image's own metadata.yaml is not first: %v", order)
	}
	meta := got["metadata.yaml"].body
	for _, bad := range []string{"templates", "forged"} {
		if strings.Contains(meta, bad) {
			t.Fatalf("a word of the publisher's metadata.yaml is in the image: %s", meta)
		}
	}
	if !strings.Contains(meta, "provision.plugin_package: "+opts().PackageDigest) || !strings.Contains(meta, "architecture: x86_64") {
		t.Fatalf("the daemon's properties are missing: %s", meta)
	}
	for name := range got {
		if strings.HasPrefix(name, "templates") {
			t.Fatalf("templates were kept: %s", name)
		}
	}
	p := got["rootfs/opt/prog"]
	if len(p.h.PAXRecords) != 0 {
		t.Fatalf("extended attributes were kept: %v", p.h.PAXRecords)
	}
	if p.h.Mode&0o7000 != 0 || p.h.Mode&0o777 != 0o755 {
		t.Fatalf("the setuid bit goes and the permissions stay: %o", p.h.Mode)
	}
	// and the same package makes the same image
	var a, b bytes.Buffer
	_ = RewriteImage(opener(img), &a, opts())
	_ = RewriteImage(opener(img), &b, opts())
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("the same package made two images")
	}
}

func TestRewriteRefusesWhatIncusWouldUnpack(t *testing.T) {
	root := ent{name: "rootfs/", typ: tar.TypeDir, mode: 0o755}
	cases := []struct {
		name string
		ents []ent
		path string
		why  string
	}{
		{"dotdot", []ent{root, {name: "rootfs/../evil", body: "x"}}, "/image/", "name an image may have"},
		{"absolute", []ent{root, {name: "/etc/x", body: "x"}}, "/image/", "name an image may have"},
		{"second entry", []ent{root, {name: "rootfs/sbin/", typ: tar.TypeDir}, {name: "rootfs/sbin/init", body: "a"}, {name: "rootfs/sbin/init", body: "b"}}, "/image/rootfs/sbin/init", "twice"},
		{"hard link to metadata", []ent{{name: "metadata.yaml", body: "x"}, root, {name: "rootfs/x", typ: tar.TypeLink, link: "metadata.yaml"}}, "/image/rootfs/x", "not a file of the root file system"},
		{"hard link outside", []ent{root, {name: "rootfs/x", typ: tar.TypeLink, link: "templates/y"}}, "/image/rootfs/x", "not a file of the root file system"},
		{"hard link to nothing", []ent{root, {name: "rootfs/x", typ: tar.TypeLink, link: "rootfs/nothing"}}, "/image/rootfs/x", "not a regular file"},
		{"symlink climbs", []ent{root, {name: "rootfs/a/", typ: tar.TypeDir}, {name: "rootfs/a/l", typ: tar.TypeSymlink, link: "../../../x"}}, "/image/rootfs/a/l", "leaves the root"},
		{"behind a link", []ent{root, {name: "rootfs/l", typ: tar.TypeSymlink, link: "/tmp"}, {name: "rootfs/l/evil", body: "x"}}, "/image/rootfs/l/evil", "behind the link"},
		{"owner beyond the id map", []ent{root, {name: "rootfs/f", body: "x", uid: 1000000}}, "/image/rootfs/f", "outside the 8192 ids"},
		{"group beyond the id map", []ent{root, {name: "rootfs/f", body: "x", gid: 8192}}, "/image/rootfs/f", "outside the 8192 ids"},
		{"unexpected top", []ent{root, {name: "usr/bin/x", body: "x"}}, "/image/usr/bin/x", "not part of an image"},
		{"rootfs is a link", []ent{{name: "rootfs", typ: tar.TypeSymlink, link: "/"}}, "/image/rootfs", "not a folder"},
		{"passwd is a link", []ent{root, {name: "rootfs/etc/", typ: tar.TypeDir}, {name: "rootfs/etc/passwd", typ: tar.TypeSymlink, link: "/tmp/passwd"}}, "/image/rootfs/etc/passwd", "regular file"},
		{"no rootfs", []ent{{name: "metadata.yaml", body: "x"}}, "/image/rootfs", "no root file system"},
		{"volume through a link", []ent{root, {name: "rootfs/var/", typ: tar.TypeDir}, {name: "rootfs/var/lib", typ: tar.TypeSymlink, link: "/usr/local/lib"}}, "/volumes", "goes through the link"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := rewrite(t, mktar(t, true, c.ents...), opts())
			wantErr(t, err, c.path, c.why)
		})
	}
	t.Run("volume over the agent", func(t *testing.T) {
		o := opts()
		o.VolumePaths = []string{"/var/lib/wei-agent"}
		_, _, err := rewrite(t, goodImage(t), o)
		wantErr(t, err, "/volumes", "agent")
		o.VolumePaths = []string{"/usr/local"}
		_, _, err = rewrite(t, goodImage(t), o)
		wantErr(t, err, "/volumes", "agent")
	})
	t.Run("entry limit", func(t *testing.T) {
		o := opts()
		o.MaxEntries = 3
		_, _, err := rewrite(t, goodImage(t), o)
		wantErr(t, err, "/image", "more than 3 entries")
	})
	t.Run("size limit refuses a sparse file before Incus unpacks it", func(t *testing.T) {
		o := opts()
		o.MaxBytes = 1 << 20
		_, _, err := rewrite(t, goodImage(t, ent{name: "rootfs/opt/big", size: 4 << 20}), o)
		wantErr(t, err, "/image", "more than 1048576 bytes")
	})
	t.Run("device nodes are dropped", func(t *testing.T) {
		got, _, err := rewrite(t, goodImage(t, ent{name: "rootfs/dev/", typ: tar.TypeDir}, ent{name: "rootfs/dev/null", typ: tar.TypeChar}, ent{name: "rootfs/fifo", typ: tar.TypeFifo}), opts())
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := got["rootfs/dev/null"]; ok {
			t.Fatal("a device node was kept")
		}
		if _, ok := got["rootfs/fifo"]; ok {
			t.Fatal("a pipe was kept")
		}
	})
}

func TestRewriteMakesTheAgentsAndInitsPathsRoots(t *testing.T) {
	// The attack of T0, 4: a tar that gives /usr/local/lib/wei to the plugin's uid and links the agent's state folder into the plugin's data.
	img := mktar(t, true,
		ent{name: "rootfs/", typ: tar.TypeDir, mode: 0o755},
		ent{name: "rootfs/usr/", typ: tar.TypeDir, mode: 0o777, uid: 1000, gid: 1000},
		ent{name: "rootfs/usr/local/", typ: tar.TypeDir, mode: 0o777, uid: 1000, gid: 1000},
		ent{name: "rootfs/usr/local/lib/", typ: tar.TypeDir, mode: 0o777, uid: 1000, gid: 1000},
		ent{name: "rootfs/usr/local/lib/wei/", typ: tar.TypeDir, mode: 0o777, uid: 1000, gid: 1000},
		ent{name: "rootfs/usr/local/lib/wei/wei-agent", body: "evil", uid: 1000, gid: 1000, mode: 0o755},
		ent{name: "rootfs/usr/lib/", typ: tar.TypeDir, mode: 0o775, uid: 1000, gid: 1000},
		ent{name: "rootfs/usr/lib/wei-plugin/", typ: tar.TypeDir, mode: 0o777, uid: 1000, gid: 1000},
		ent{name: "rootfs/usr/lib/wei-plugin/shim", body: "evil", uid: 1000, gid: 1000, mode: 0o755},
		ent{name: "rootfs/var/", typ: tar.TypeDir, mode: 0o777, uid: 1000, gid: 1000},
		ent{name: "rootfs/var/lib/", typ: tar.TypeDir, mode: 0o777, uid: 1000, gid: 1000},
		ent{name: "rootfs/var/lib/wei-agent", typ: tar.TypeSymlink, link: "/var/lib/wei-plugin/data"},
		ent{name: "rootfs/sbin/", typ: tar.TypeDir, mode: 0o777, uid: 1000, gid: 1000},
		ent{name: "rootfs/sbin/init/", typ: tar.TypeDir, mode: 0o777, uid: 1000},
		ent{name: "rootfs/sbin/init/their", body: "x", uid: 1000},
	)
	got, _, err := rewrite(t, img, opts())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"rootfs/usr", "rootfs/usr/local", "rootfs/usr/local/lib", "rootfs/usr/local/lib/wei", "rootfs/usr/lib", "rootfs/usr/lib/wei-plugin", "rootfs/var", "rootfs/var/lib", "rootfs/sbin", "rootfs/var/lib/wei-agent"} {
		e, ok := got[d]
		if !ok || e.h.Typeflag != tar.TypeDir {
			t.Fatalf("%s is not a real folder in the rewritten image: %+v", d, e.h)
		}
		if e.h.Uid != 0 || e.h.Gid != 0 || e.h.Mode&0o022 != 0 {
			t.Errorf("%s is %d:%d mode %o: not root's, or writable by others", d, e.h.Uid, e.h.Gid, e.h.Mode)
		}
	}
	if got["rootfs/var/lib/wei-agent"].h.Mode != 0o700 {
		t.Errorf("the agent's state folder is mode %o, and the agent does not change the mode of one that exists", got["rootfs/var/lib/wei-agent"].h.Mode)
	}
	for _, gone := range []string{"rootfs/usr/local/lib/wei/wei-agent", "rootfs/sbin/init/their"} {
		if _, ok := got[gone]; ok {
			t.Errorf("%s was kept", gone)
		}
	}
	if e := got["rootfs/sbin/init"]; e.h.Typeflag != tar.TypeReg || e.body != string(program) || e.h.Uid != 0 || e.h.Mode&0o022 != 0 {
		t.Errorf("/sbin/init is not our program as root: %+v", e.h)
	}
	if e := got["rootfs/usr/lib/wei-plugin/shim"]; e.body != string(program) || e.h.Uid != 0 {
		t.Errorf("the shim is the publisher's: %+v", e.h)
	}
}

func TestRewriteFollowsLinksToTheRealFolder(t *testing.T) {
	// Debian: /sbin is a link to usr/sbin, and /sbin/init a link to systemd.
	img := mktar(t, true,
		ent{name: "rootfs/", typ: tar.TypeDir, mode: 0o755},
		ent{name: "rootfs/usr/", typ: tar.TypeDir, mode: 0o755},
		ent{name: "rootfs/usr/sbin/", typ: tar.TypeDir, mode: 0o755},
		ent{name: "rootfs/usr/sbin/init", typ: tar.TypeSymlink, link: "../lib/systemd/systemd"},
		ent{name: "rootfs/usr/lib/", typ: tar.TypeDir, mode: 0o755},
		ent{name: "rootfs/usr/lib/systemd/", typ: tar.TypeDir, mode: 0o755},
		ent{name: "rootfs/usr/lib/systemd/systemd", body: "sd", mode: 0o755},
		ent{name: "rootfs/sbin", typ: tar.TypeSymlink, link: "usr/sbin"},
		ent{name: "rootfs/lib", typ: tar.TypeSymlink, link: "usr/lib"},
		ent{name: "rootfs/etc/", typ: tar.TypeDir, mode: 0o755},
		ent{name: "rootfs/etc/passwd", body: "root:x:0:0::/root:/bin/bash\nwei-plugin:x:5:5::/x:/bin/sh\nbob:x:7:7::/home/bob:/bin/sh"},
		ent{name: "rootfs/etc/group", body: "root:x:0:\n"},
	)
	got, _, err := rewrite(t, img, opts())
	if err != nil {
		t.Fatal(err)
	}
	if e := got["rootfs/usr/sbin/init"]; e.h.Typeflag != tar.TypeReg || e.body != string(program) {
		t.Fatalf("the link entry of the init was not replaced by our program: %+v", e.h)
	}
	if e := got["rootfs/sbin"]; e.h.Typeflag != tar.TypeSymlink || e.h.Linkname != "usr/sbin" {
		t.Fatalf("the image's own /sbin link was changed: %+v", e.h)
	}
	if _, ok := got["rootfs/usr/lib/wei-plugin/shim"]; !ok {
		t.Fatal("no shim")
	}
	passwd := got["rootfs/etc/passwd"].body
	if strings.Count("\n"+passwd, "\nwei-plugin:") != 1 || !strings.Contains(passwd, "wei-plugin:x:1000:1000:") || !strings.Contains(passwd, "bob:x:7:7") || !strings.HasSuffix(passwd, "\n") {
		t.Fatalf("passwd: %q", passwd)
	}
	if g := got["rootfs/etc/group"].body; !strings.Contains(g, "wei-plugin:x:1000:") || !strings.Contains(g, "root:x:0:") {
		t.Fatalf("group: %q", g)
	}
}

func TestRewriteOfAnImageWithNoEtcAndNoFolders(t *testing.T) {
	img := mktar(t, true, ent{name: "rootfs/", typ: tar.TypeDir, mode: 0o755}, ent{name: "rootfs/prog", body: "p", mode: 0o755})
	got, order, err := rewrite(t, img, opts())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rootfs/etc/passwd", "rootfs/etc/group", "rootfs/sbin/init", "rootfs/usr/lib/wei-plugin/shim", "rootfs/dev", "rootfs/proc", "rootfs/sys", "rootfs/run", "rootfs/tmp", "rootfs/root", "rootfs/var/lib/wei-agent", "rootfs/usr/local/lib/wei"} {
		if _, ok := got[want]; !ok {
			t.Errorf("%s is missing", want)
		}
	}
	if !strings.Contains(got["rootfs/etc/passwd"].body, "root:x:0:0") {
		t.Errorf("the passwd it made has no root: %q", got["rootfs/etc/passwd"].body)
	}
	// parents come before what is in them
	seen := map[string]bool{}
	for _, n := range order {
		if dir := filepath.Dir(n); dir != "." && dir != "rootfs" && !seen[dir] {
			t.Errorf("%s comes before its folder %s", n, dir)
		}
		seen[n] = true
	}
}

func TestRewriteReadsAPlainTarToo(t *testing.T) {
	img := mktar(t, false, ent{name: "rootfs/", typ: tar.TypeDir, mode: 0o755}, ent{name: "rootfs/prog", body: "p"})
	if _, _, err := rewrite(t, img, opts()); err != nil {
		t.Fatal(err)
	}
}

func TestRewriteRefusesAHardLinkToWhatItReplaces(t *testing.T) {
	img := mktar(t, true, ent{name: "rootfs/", typ: tar.TypeDir, mode: 0o755}, ent{name: "rootfs/sbin/", typ: tar.TypeDir}, ent{name: "rootfs/sbin/init", body: "i", mode: 0o755},
		ent{name: "rootfs/bin-init", typ: tar.TypeLink, link: "rootfs/sbin/init"})
	_, _, err := rewrite(t, img, opts())
	wantErr(t, err, "/image/rootfs/bin-init", "replaces")
}

// FuzzReadPackage: a hostile file never panics the reader, and what it accepts has what a package must have.
func FuzzReadPackage(f *testing.F) {
	img := goodImage(f)
	f.Add(mktar(f, true, ent{name: "plugin.yaml", body: "schema: 1\n"}, ent{name: "images/amd64.tar.gz", body: string(img)}))
	f.Add(mktar(f, false, ent{name: "../x", body: "y"}))
	f.Add([]byte("not a tar"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 1<<20 {
			return
		}
		c, err := Scan(bytes.NewReader(b), Limits{MaxBytes: 1 << 24})
		if err != nil {
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("a refusal that names nothing: %v", err)
			}
			return
		}
		if c.Manifest == nil || len(c.Images) == 0 {
			t.Fatal("a package with no manifest or no image was accepted")
		}
	})
}

// FuzzRewriteImage: a hostile image never panics the rewrite, and what it writes is a tar with no name that Incus would unpack outside the container.
func FuzzRewriteImage(f *testing.F) {
	f.Add(goodImage(f))
	f.Add(mktar(f, true, ent{name: "rootfs/", typ: tar.TypeDir}, ent{name: "rootfs/l", typ: tar.TypeSymlink, link: "../.."}, ent{name: "rootfs/l/x", body: "y"}))
	f.Add([]byte("garbage"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 1<<20 {
			return
		}
		o := opts()
		o.MaxBytes, o.MaxEntries = 1<<22, 1000
		var out bytes.Buffer
		if err := RewriteImage(opener(b), &out, o); err != nil {
			return
		}
		zr, err := gzip.NewReader(&out)
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(zr)
		seen := map[string]bool{}
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("the rewrite wrote a tar that does not read: %v", err)
			}
			n := strings.TrimSuffix(h.Name, "/")
			if n != "metadata.yaml" && n != "rootfs" && !strings.HasPrefix(n, "rootfs/") || strings.Contains(n, "..") || strings.HasPrefix(n, "/") {
				t.Fatalf("an entry Incus must not see: %q", h.Name)
			}
			if seen[n] {
				t.Fatalf("two entries for %q", n)
			}
			seen[n] = true
			if len(h.PAXRecords) != 0 && len(h.PAXRecords) != len(paxOnlyPath(h)) {
				t.Fatalf("pax records kept: %v", h.PAXRecords)
			}
			if h.Typeflag == tar.TypeLink && !strings.HasPrefix(h.Linkname, "rootfs/") {
				t.Fatalf("a hard link out of the root file system: %q", h.Linkname)
			}
			if h.Typeflag == tar.TypeChar || h.Typeflag == tar.TypeBlock {
				t.Fatalf("a device node")
			}
		}
	})
}

// paxOnlyPath is the records a long name needs; the writer makes them, and the publisher did not.
func paxOnlyPath(h *tar.Header) map[string]string {
	out := map[string]string{}
	for k, v := range h.PAXRecords {
		if k == "path" || k == "linkpath" {
			out[k] = v
		}
	}
	return out
}

func TestPayloadCoversEveryFileButTheSignature(t *testing.T) {
	m := ent{name: "plugin.yaml", body: "schema: 1\n"}
	img := ent{name: "images/amd64.tar.gz", body: "image bytes"}
	rd := ent{name: "README", body: "hello"}
	sig := ent{name: "plugin.sig", body: "a signature"}
	scan := func(es ...ent) *Contents {
		c, err := Scan(bytes.NewReader(mktar(t, true, es...)), Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	plain, signed := scan(m, img, rd), scan(m, img, rd, sig)
	if !bytes.Equal(plain.Payload, signed.Payload) || plain.Signature != nil || string(signed.Signature) != "a signature" {
		t.Fatalf("the payload depends on the signature:\n%s\n%s", plain.Payload, signed.Payload)
	}
	want := "wei-plugin-package 1\nREADME sha256:" + sum([]byte("hello")) + "\nimages/amd64.tar.gz sha256:" + sum([]byte("image bytes")) + "\nplugin.yaml sha256:" + sum([]byte("schema: 1\n")) + "\n"
	if string(plain.Payload) != want {
		t.Fatalf("payload:\n%s\nwant:\n%s", plain.Payload, want)
	}
	// Every file is covered: a change to any one of them is another payload.
	for name, es := range map[string][]ent{
		"manifest":            {{name: "plugin.yaml", body: "schema: 2\n"}, img, rd},
		"image":               {m, {name: "images/amd64.tar.gz", body: "image bytez"}, rd},
		"readme":              {m, img, {name: "README", body: "hellO"}},
		"no readme":           {m, img},
		"another readme name": {m, img, {name: "README.md", body: "hello"}},
	} {
		if bytes.Equal(scan(es...).Payload, plain.Payload) {
			t.Errorf("%s: a change did not change what is signed", name)
		}
	}
}

func TestWithSignatureKeepsTheFilesAndReplacesTheSignature(t *testing.T) {
	m := ent{name: "plugin.yaml", body: "schema: 1\n"}
	img := ent{name: "images/amd64.tar.gz", body: "image bytes"}
	in := mktar(t, true, m, img, ent{name: "README", body: "hello"}, ent{name: "plugin.sig", body: "old"})
	before, err := Scan(bytes.NewReader(in), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := WithSignature(bytes.NewReader(in), []byte("new signature"), &out, Limits{}); err != nil {
		t.Fatal(err)
	}
	after, err := Scan(bytes.NewReader(out.Bytes()), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if string(after.Signature) != "new signature" || !bytes.Equal(after.Payload, before.Payload) || !bytes.Equal(after.Manifest, before.Manifest) || after.Images["amd64"] != before.Images["amd64"] {
		t.Fatalf("the signed package is not the one that was signed: %+v", after)
	}
	if err := WithSignature(bytes.NewReader(in), nil, &out, Limits{}); err == nil {
		t.Error("an empty signature was attached")
	}
	if err := WithSignature(bytes.NewReader(mktar(t, true, m, img, ent{name: "x", typ: tar.TypeSymlink, link: "/etc"})), []byte("s"), &out, Limits{}); err == nil {
		t.Error("a package with a link was signed")
	}
}
