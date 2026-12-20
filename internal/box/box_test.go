package box

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"gopkg.in/yaml.v3"

	"github.com/moriyoshi/wei/api"
)

func TestNames(t *testing.T) {
	r, remote, alias, ok := SplitRemote("images:debian/13/cloud")
	if !ok || remote != "images" || alias != "debian/13/cloud" || r.Protocol != "simplestreams" || !strings.HasPrefix(r.URL, "https://") {
		t.Errorf("%v %q %q %v", r, remote, alias, ok)
	}
	if _, _, _, ok := SplitRemote("team/web"); ok {
		t.Error("a local name parsed as remote")
	}
	if _, _, _, ok := SplitRemote("evil:thing"); ok {
		t.Error("an unknown remote parsed")
	}
	if err := CheckName("evil:thing"); err == nil || !strings.Contains(err.Error(), "images") {
		t.Errorf("CheckName: %v", err)
	}
	if CheckName("images:x") != nil || CheckName("team/web") != nil {
		t.Error("valid names refused")
	}
	if LocalAlias("team/web", "1.0", api.MachineContainer) == LocalAlias("team/web", "1.0", api.MachineVM) ||
		LocalAlias("team/web", "", api.MachineContainer) == LocalAlias("team/web", "1.0", api.MachineContainer) {
		t.Error("aliases collide")
	}
	if ImageType(api.MachineVM) != "virtual-machine" || ImageType(api.MachineContainer) != "container" {
		t.Error("ImageType")
	}
}

type entry struct {
	name, link string
	typ        byte
	body       string
}

func makeTar(t *testing.T, gz bool, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	var w io.Writer = &b
	var g *gzip.Writer
	if gz {
		g = gzip.NewWriter(&b)
		w = g
	}
	tw := tar.NewWriter(w)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644, Linkname: e.link}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if typ == tar.TypeDir {
			h.Mode = 0o755
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	if g != nil {
		g.Close()
	}
	return b.Bytes()
}

func vagrantBox(t *testing.T, provider, lxcConfig string, rootfs []byte) []byte {
	return makeTar(t, true,
		entry{name: "./metadata.json", body: `{"provider":"` + provider + `","version":"1.0.0"}`},
		entry{name: "./lxc-config", body: lxcConfig},
		entry{name: "./rootfs.tar.gz", body: string(rootfs)},
	)
}

func convert(t *testing.T, box []byte) ([]string, map[string]string, error) {
	t.Helper()
	var out bytes.Buffer
	_, err := ConvertLXC(bytes.NewReader(box), &out, t.TempDir(), DefaultLimits)
	if err != nil {
		return nil, nil, err
	}
	gz, err := gzip.NewReader(&out)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	files := map[string]string{}
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
		if h.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			files[h.Name] = string(b)
		}
	}
	return names, files, nil
}

func TestConvertLXCBox(t *testing.T) {
	rootfs := makeTar(t, true,
		entry{name: "rootfs/", typ: tar.TypeDir},
		entry{name: "rootfs/etc/", typ: tar.TypeDir},
		entry{name: "rootfs/etc/hostname", body: "box\n"},
		entry{name: "rootfs/bin/sh", typ: tar.TypeSymlink, link: "/bin/dash"},
		entry{name: "rootfs/dev/null", typ: tar.TypeChar},
	)
	names, files, err := convert(t, vagrantBox(t, "lxc", "lxc.arch = x86_64\n", rootfs))
	if err != nil {
		t.Fatal(err)
	}
	if names[0] != "metadata.yaml" {
		t.Errorf("first entry %q", names[0])
	}
	var md struct {
		Architecture string `yaml:"architecture"`
		Created      int64  `yaml:"creation_date"`
	}
	if err := yaml.Unmarshal([]byte(files["metadata.yaml"]), &md); err != nil || md.Architecture != "x86_64" || md.Created == 0 {
		t.Errorf("metadata: %q %v", files["metadata.yaml"], err)
	}
	if files["rootfs/etc/hostname"] != "box\n" {
		t.Errorf("rootfs lost: %v", names)
	}
	for _, n := range names {
		if strings.Contains(n, "dev/null") {
			t.Error("device node kept")
		}
	}

	// A root file system packed without the rootfs/ prefix gets it.
	bare := makeTar(t, false, entry{name: "./etc/", typ: tar.TypeDir}, entry{name: "./etc/hostname", body: "x"})
	_, files, err = convert(t, vagrantBox(t, "lxc", "", bare))
	if err != nil || files["rootfs/etc/hostname"] != "x" {
		t.Errorf("unprefixed rootfs: %v %v", files, err)
	}
}

func TestConvertRefusesWhatItShould(t *testing.T) {
	good := makeTar(t, false, entry{name: "rootfs/etc/hostname", body: "x"})
	for name, c := range map[string]struct {
		box  []byte
		want string
	}{
		"virtualbox":      {vagrantBox(t, "virtualbox", "", good), `"virtualbox"`},
		"arm":             {vagrantBox(t, "lxc", "lxc.arch = aarch64", good), "aarch64"},
		"not a box":       {makeTar(t, false, entry{name: "hello.txt", body: "x"}), "not a Vagrant lxc box"},
		"garbage":         {[]byte("this is not an archive at all, just text that is long enough to look at"), "not a readable archive"},
		"parent path":     {vagrantBox(t, "lxc", "", makeTar(t, false, entry{name: "rootfs/../../etc/passwd", body: "x"})), "unsafe path"},
		"absolute path":   {vagrantBox(t, "lxc", "", makeTar(t, false, entry{name: "/etc/passwd", body: "x"})), "unsafe path"},
		"through symlink": {vagrantBox(t, "lxc", "", makeTar(t, false, entry{name: "rootfs/etc", typ: tar.TypeSymlink, link: "/host"}, entry{name: "rootfs/etc/passwd", body: "x"})), "through a symlink"},
		"hard link out":   {vagrantBox(t, "lxc", "", makeTar(t, false, entry{name: "rootfs/a", typ: tar.TypeLink, link: "../../etc/shadow"})), "unsafe path"},
		"mixed prefix":    {vagrantBox(t, "lxc", "", makeTar(t, false, entry{name: "rootfs/a", body: "x"}, entry{name: "b", body: "y"})), "mixes paths"},
	} {
		_, _, err := convert(t, c.box)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, c.want)
		}
	}
}

func TestConvertBoundsTheUnpackedSize(t *testing.T) {
	rootfs := makeTar(t, true, entry{name: "rootfs/big", body: strings.Repeat("x", 4096)})
	var out bytes.Buffer
	_, err := ConvertLXC(bytes.NewReader(vagrantBox(t, "lxc", "", rootfs)), &out, t.TempDir(), Limits{MaxEntries: 100, MaxBytes: 1024})
	if err == nil {
		t.Error("an oversized box was accepted")
	}
	many := []entry{}
	for i := 0; i < 20; i++ {
		many = append(many, entry{name: "rootfs/f" + string(rune('a'+i)), body: "x"})
	}
	_, err = ConvertLXC(bytes.NewReader(vagrantBox(t, "lxc", "", makeTar(t, true, many...))), &out, t.TempDir(), Limits{MaxEntries: 5, MaxBytes: 1 << 20})
	if err == nil {
		t.Error("a box with too many entries was accepted")
	}
}

func TestIncusImagesPassThrough(t *testing.T) {
	img := makeTar(t, true, entry{name: "metadata.yaml", body: "architecture: x86_64\n"}, entry{name: "rootfs/x", body: "1"})
	_, _, err := convert(t, img)
	if !IsUnified(err) {
		t.Errorf("a unified image was not recognised: %v", err)
	}
}

func TestFetch(t *testing.T) {
	body := []byte(strings.Repeat("box data ", 5000))
	sum := sha256.Sum256(body)
	want := hex.EncodeToString(sum[:])
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "http://example.invalid/x", http.StatusFound)
		case "/missing":
			http.NotFound(w, r)
		default:
			w.Write(body)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	opts := FetchOptions{Client: srv.Client()}

	var last int // stays 0: a chunked response has no length to measure against
	opts.Progress = func(p int) { last = p }
	path, n, got, err := Fetch(context.Background(), srv.URL+"/box", want, dir, opts)
	if err != nil || n != int64(len(body)) || got != want {
		t.Fatalf("%v %d %q progress=%d", err, n, got, last)
	}
	if _, _, _, err := Fetch(context.Background(), srv.URL+"/box", strings.Repeat("0", 64), dir, opts); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("wrong checksum: %v", err)
	}
	if _, _, _, err := Fetch(context.Background(), srv.URL+"/redirect", "", dir, opts); err == nil {
		t.Error("redirect to http followed")
	}
	if _, _, _, err := Fetch(context.Background(), srv.URL+"/missing", "", dir, opts); err == nil {
		t.Error("404 accepted")
	}
	if _, _, _, err := Fetch(context.Background(), "http://example.com/x", "", dir, opts); err == nil {
		t.Error("plain http accepted")
	}
	opts.MaxBytes = 100
	if _, _, _, err := Fetch(context.Background(), srv.URL+"/box", "", dir, opts); err == nil {
		t.Error("oversized download accepted")
	}
	_ = path
	// Failed downloads leave no files behind except the successful one.
	entries, _ := readDir(dir)
	if len(entries) != 1 {
		t.Errorf("leftover files: %v", entries)
	}
}

func readDir(dir string) ([]string, error) {
	es, err := os.ReadDir(dir)
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out, err
}

func TestAliasesRoundTripAndNeverCollide(t *testing.T) {
	type in struct {
		name, version string
		typ           api.MachineType
	}
	seen := map[string]in{}
	for _, c := range []in{
		{"team/web", "", api.MachineContainer}, {"team/web", "1.0", api.MachineContainer}, {"team/web", "1.0", api.MachineVM},
		{"team/web", "", api.MachineVM}, {"images:debian/13/cloud", "", api.MachineVM}, {"vm/x", "", api.MachineContainer},
		{"x", "1@2", api.MachineContainer}, {"x", "1#vm", api.MachineContainer}, {"x", "1", api.MachineVM},
	} {
		a := LocalAlias(c.name, c.version, c.typ)
		if other, dup := seen[a]; dup {
			t.Errorf("%+v and %+v share the alias %q", c, other, a)
		}
		seen[a] = c
		name, version, typ, ok := ParseAlias(a)
		if !ok || name != c.name || version != c.version || typ != c.typ {
			t.Errorf("ParseAlias(%q) = %q %q %q %v, want %+v", a, name, version, typ, ok, c)
		}
	}
	for _, bad := range []string{"", "other/x", "provision-box/", "provision-box/c/", "provision-box/z/x", "provision-box/x"} {
		if _, _, _, ok := ParseAlias(bad); ok {
			t.Errorf("ParseAlias(%q) accepted", bad)
		}
	}
	for _, n := range []string{"a@b", "a#vm", "#"} {
		if CheckName(n) == nil {
			t.Errorf("CheckName(%q) accepted", n)
		}
	}
}

func TestRedactURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:pw@example.com/boxes/web.box?token=SECRET#frag": "https://example.com/boxes/web.box",
		"https://example.com/a?x=1":                                   "https://example.com/a",
		"https://10.0.0.5:8443/b":                                     "https://10.0.0.5:8443/b",
		"::bad":                                                       "(invalid URL)",
	} {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// Errors reach events and the API's replies, so they never repeat what the
// URL carries.
func TestFetchErrorsLeakNoCredentialsOrQuery(t *testing.T) {
	dir := t.TempDir()
	for _, raw := range []string{
		"https://user:hunter2@127.0.0.1:1/box?token=SECRET", // connection refused
		"http://user:hunter2@example.com/box?token=SECRET",  // not https
		"https://user:hunter2@127.0.0.1:1/bo x?token=SECRET",
	} {
		_, _, _, err := Fetch(context.Background(), raw, "", dir, FetchOptions{})
		if err == nil {
			t.Fatalf("%s: no error", raw)
		}
		if s := err.Error(); strings.Contains(s, "SECRET") || strings.Contains(s, "hunter2") {
			t.Errorf("error leaks the URL's secrets: %v", err)
		}
	}
}

// Private addresses are fine: boxes are often served from the local network.
func TestFetchFromALoopbackServer(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "SECRET" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		w.Write([]byte("box"))
	}))
	defer srv.Close()
	_, n, _, err := Fetch(context.Background(), srv.URL+"/b?token=SECRET", "", t.TempDir(), FetchOptions{Client: srv.Client()})
	if err != nil || n != 3 {
		t.Fatalf("%d %v", n, err)
	}
}

// A unified Incus image may list a great many files before its metadata.yaml
// turns up; that is no reason to call it a Vagrant box with too many files.
func TestLateMetadataYamlStillMeansAnIncusImage(t *testing.T) {
	entries := []entry{{name: "rootfs/", typ: tar.TypeDir}}
	for i := 0; i < 1500; i++ {
		entries = append(entries, entry{name: fmt.Sprintf("rootfs/f%d", i), body: "x"})
	}
	entries = append(entries, entry{name: "metadata.yaml", body: "architecture: x86_64\n"})
	_, _, err := convert(t, makeTar(t, true, entries...))
	if !IsUnified(err) {
		t.Fatalf("got %v", err)
	}
	// Many top-level files in what isn't an image are still refused.
	var flat []entry
	for i := 0; i < 1100; i++ {
		flat = append(flat, entry{name: fmt.Sprintf("f%d", i), body: "x"})
	}
	if _, _, err := convert(t, makeTar(t, true, flat...)); err == nil || !strings.Contains(err.Error(), "top-level") {
		t.Errorf("got %v", err)
	}
}

func TestHardLinksBehindASymlinkAreRefused(t *testing.T) {
	rootfs := makeTar(t, true,
		entry{name: "rootfs/d", typ: tar.TypeSymlink, link: "/etc"},
		entry{name: "rootfs/x", typ: tar.TypeLink, link: "rootfs/d/passwd"},
	)
	if _, _, err := convert(t, vagrantBox(t, "lxc", "", rootfs)); err == nil || !strings.Contains(err.Error(), "hard link") {
		t.Fatalf("a hard link through a symlinked parent was accepted: %v", err)
	}
}

func sanitize(t *testing.T, img []byte) (map[string]string, error) {
	t.Helper()
	var out bytes.Buffer
	if err := SanitizeImage(bytes.NewReader(img), &out, DefaultLimits); err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(&out)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	got := map[string]string{}
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		b, _ := io.ReadAll(tr)
		got[h.Name] = string(b)
	}
	return got, nil
}

// An image that is already in Incus's format is untrusted too.
func TestUnifiedImagesGetTheSameChecks(t *testing.T) {
	meta := entry{name: "metadata.yaml", body: "architecture: x86_64\n"}
	good, err := sanitize(t, makeTar(t, true, meta, entry{name: "./rootfs/etc/hostname", body: "box"},
		entry{name: "rootfs/dev/null", typ: tar.TypeChar}, entry{name: "templates/t.tpl", body: "t"}))
	if err != nil || good["rootfs/etc/hostname"] != "box" || good["metadata.yaml"] == "" || good["templates/t.tpl"] != "t" {
		t.Fatalf("a good image: %v %v", good, err)
	}
	if _, has := good["rootfs/dev/null"]; has {
		t.Error("a device node was kept")
	}
	for name, img := range map[string][]entry{
		"parent reference":   {meta, {name: "rootfs/../../etc/x", body: "x"}},
		"absolute":           {meta, {name: "/etc/x", body: "x"}},
		"through a symlink":  {meta, {name: "rootfs/d", typ: tar.TypeSymlink, link: "/etc"}, {name: "rootfs/d/passwd", body: "x"}},
		"hard link via link": {meta, {name: "rootfs/d", typ: tar.TypeSymlink, link: "/etc"}, {name: "rootfs/h", typ: tar.TypeLink, link: "rootfs/d/passwd"}},
		"unsafe hard link":   {meta, {name: "rootfs/h", typ: tar.TypeLink, link: "../../etc/passwd"}},
		"stray top-level":    {meta, {name: "boot/x", body: "x"}},
		"no metadata":        {{name: "rootfs/x", body: "x"}},
		"metadata as a dir":  {{name: "metadata.yaml/x", body: "x"}},
	} {
		if _, err := sanitize(t, makeTar(t, true, img...)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Late metadata.yaml is fine.
	if _, err := sanitize(t, makeTar(t, true, entry{name: "rootfs/x", body: "x"}, meta)); err != nil {
		t.Errorf("late metadata.yaml: %v", err)
	}
	lim := Limits{MaxEntries: 3, MaxBytes: 1 << 20}
	var out bytes.Buffer
	many := makeTar(t, true, meta, entry{name: "rootfs/a", body: "x"}, entry{name: "rootfs/b", body: "x"}, entry{name: "rootfs/c", body: "x"})
	if err := SanitizeImage(bytes.NewReader(many), &out, lim); err == nil {
		t.Error("too many entries accepted")
	}
}

func TestFetchChecksFreeSpaceFirst(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(make([]byte, 1<<20)) }))
	defer srv.Close()
	dir := t.TempDir()
	free := func(string) (uint64, error) { return 1 << 20, nil } // 1 MiB: not enough for 1 MiB plus conversion
	_, _, _, err := Fetch(context.Background(), srv.URL+"/b", "", dir, FetchOptions{Client: srv.Client(), FreeSpace: free})
	if err == nil || !strings.Contains(err.Error(), "free disk space") {
		t.Fatalf("got %v", err)
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Errorf("a file was written anyway: %v", es)
	}
	plenty := func(string) (uint64, error) { return 1 << 40, nil }
	if _, _, _, err := Fetch(context.Background(), srv.URL+"/b", "", dir, FetchOptions{Client: srv.Client(), FreeSpace: plenty}); err != nil {
		t.Fatal(err)
	}
}

func zstdOf(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := zstd.NewWriter(&b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A box that is a zstd tar (an image made by `incus image export` has that form, and so can a Vagrant box) is read like a gzip one.
func TestZstdBoxesAreTaken(t *testing.T) {
	// A Vagrant box compressed as a whole, with a zstd root file system inside it.
	vb := zstdOf(t, makeTar(t, false,
		entry{name: "./metadata.json", body: `{"provider":"lxc","version":"1.0.0"}`},
		entry{name: "./lxc-config", body: "lxc.arch = x86_64\n"},
		entry{name: "./rootfs.tar.gz", body: string(zstdOf(t, makeTar(t, false,
			entry{name: "rootfs/", typ: tar.TypeDir},
			entry{name: "rootfs/etc/", typ: tar.TypeDir},
			entry{name: "rootfs/etc/hostname", body: "box\n"})))},
	))
	_, files, err := convert(t, vb)
	if err != nil {
		t.Fatalf("a zstd Vagrant box: %v", err)
	}
	if files["rootfs/etc/hostname"] != "box\n" {
		t.Errorf("files: %v", files)
	}

	// An Incus image: ConvertLXC says it is one, and SanitizeImage copies it, as gzip.
	img := zstdOf(t, makeTar(t, false,
		entry{name: "metadata.yaml", body: "architecture: x86_64\n"},
		entry{name: "rootfs/", typ: tar.TypeDir},
		entry{name: "rootfs/etc/", typ: tar.TypeDir},
		entry{name: "rootfs/etc/hostname", body: "box\n"},
	))
	var sink bytes.Buffer
	if _, err := ConvertLXC(bytes.NewReader(img), &sink, t.TempDir(), DefaultLimits); !IsUnified(err) {
		t.Fatalf("a zstd Incus image: %v", err)
	}
	got, err := sanitize(t, img)
	if err != nil {
		t.Fatalf("a zstd Incus image: %v", err)
	}
	if got["rootfs/etc/hostname"] != "box\n" || got["metadata.yaml"] == "" {
		t.Errorf("got %v", got)
	}
}

// A zstd stream that asks for a window over 128 MiB is refused with a message that says so, before anything is allocated, and a damaged
// one is refused too.
func TestZstdWindowIsBounded(t *testing.T) {
	// A frame header that asks for a 256 MiB window (and an empty raw block).
	frame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 18 << 3, 0x01, 0x00, 0x00}
	var sink bytes.Buffer
	_, err := ConvertLXC(bytes.NewReader(frame), &sink, t.TempDir(), DefaultLimits)
	if err == nil || !strings.Contains(err.Error(), "window is larger than the 128 MiB") {
		t.Fatalf("ConvertLXC: %v", err)
	}
	err = SanitizeImage(bytes.NewReader(frame), &sink, DefaultLimits)
	if err == nil || !strings.Contains(err.Error(), "window is larger than the 128 MiB") {
		t.Fatalf("SanitizeImage: %v", err)
	}
	// A window of 128 MiB is taken (it is not refused for its size).
	frame[5] = 17 << 3
	_, err = ConvertLXC(bytes.NewReader(frame), &sink, t.TempDir(), DefaultLimits)
	if err != nil && strings.Contains(err.Error(), "window") {
		t.Fatalf("a window of 128 MiB: %v", err)
	}
	// A cut-short stream is refused, and what is no archive is still refused.
	good := zstdOf(t, makeTar(t, false, entry{name: "metadata.yaml", body: "x"}))
	if _, err := ConvertLXC(bytes.NewReader(good[:len(good)-6]), &sink, t.TempDir(), DefaultLimits); err == nil {
		t.Error("a cut zstd box was taken")
	}
	if _, err := ConvertLXC(strings.NewReader("this is not a box at all"), &sink, t.TempDir(), DefaultLimits); err == nil {
		t.Error("a text file was taken")
	}
}
