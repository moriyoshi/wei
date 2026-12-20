package volumes

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// A tarball as a test needs it: entries in order, gzip or not.
type ent struct {
	name   string
	typ    byte
	data   string
	target string
}

func tarOf(t *testing.T, gz bool, ents ...ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	var w interface {
		Write([]byte) (int, error)
		Close() error
	}
	w = nopCloser{&buf}
	if gz {
		w = gzip.NewWriter(&buf)
	}
	tw := tar.NewWriter(w)
	for _, e := range ents {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644, Linkname: e.target}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.data))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.data)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type nopCloser struct{ *bytes.Buffer }

func (nopCloser) Close() error { return nil }

const goodIndex = `name: obj
backend: dir
pool: p
snapshots:
  - s1
optimized: false
type: custom
config:
  volume:
    name: obj
    type: custom
    content_type: filesystem
    config:
      size: 64MiB
      user.wei.managed: "true"
      user.wei.environment: shop
      user.wei.volume: data
  volume_snapshots:
    - name: s1
      content_type: filesystem
      config:
        size: 64MiB
`

func goodBackup(extra ...ent) []ent {
	return append([]ent{
		{name: "backup/index.yaml", data: goodIndex},
		{name: "backup/volume", typ: tar.TypeDir},
		{name: "backup/volume/a.txt", data: "hello"},
		{name: "backup/volume/d", typ: tar.TypeDir},
		{name: "backup/volume/d/b", data: "x"},
		{name: "backup/volume/l", typ: tar.TypeSymlink, target: "a.txt"},
		{name: "backup/volume/d/up", typ: tar.TypeSymlink, target: "../a.txt"},
		{name: "backup/volume-snapshots/s1", typ: tar.TypeDir},
		{name: "backup/volume-snapshots/s1/a.txt", data: "old"},
	}, extra...)
}

func wantBad(t *testing.T, err error, sub string) {
	t.Helper()
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindInvalid || len(ee.Fields) == 0 || ee.Fields[0].Pointer != "/archive" {
		t.Fatalf("want a refusal naming /archive, got %v", err)
	}
	if !strings.Contains(strings.ToLower(ee.Fields[0].Reason), strings.ToLower(sub)) {
		t.Fatalf("the refusal %q does not say %q", ee.Fields[0].Reason, sub)
	}
}

func TestScanBackupTakesWhatIncusMakes(t *testing.T) {
	for _, gz := range []bool{true, false} {
		info, err := scanBackup(bytes.NewReader(tarOf(t, gz, goodBackup()...)))
		if err != nil {
			t.Fatalf("gzip=%v: %v", gz, err)
		}
		if info.Name != "data" || info.Size != 64<<20 || len(info.Snapshots) != 1 || info.Snapshots[0] != "s1" || info.Content != 6 || info.SnapContent != 3 {
			t.Fatalf("gzip=%v: %+v", gz, info)
		}
	}
}

// The archive is untrusted: every way it could write outside the volume, or be something other than a volume's backup, is refused with
// the entry named.
func TestScanBackupRefusesWhatIsNotOurs(t *testing.T) {
	cases := []struct {
		name string
		ents []ent
		want string
	}{
		{"a name that leaves the backup", goodBackup(ent{name: "backup/volume/../../x", data: "x"}), "not allowed"},
		{"an absolute name", goodBackup(ent{name: "/etc/passwd", data: "x"}), "not allowed"},
		{"a name outside backup/", goodBackup(ent{name: "etc/passwd", data: "x"}), "outside backup/"},
		{"a name with an empty part", goodBackup(ent{name: "backup/volume//x", data: "x"}), "not allowed"},
		{"a name in a place the format has none", goodBackup(ent{name: "backup/container/backup.yaml", data: "x"}), "not in backup/volume"},
		{"an absolute symlink", goodBackup(ent{name: "backup/volume/abs", typ: tar.TypeSymlink, target: "/etc"}), "absolute or leaves"},
		{"a symlink up out of the volume", goodBackup(ent{name: "backup/volume/up", typ: tar.TypeSymlink, target: "../x"}), "absolute or leaves"},
		{"a symlink up too far from a subdirectory", goodBackup(ent{name: "backup/volume/d/up2", typ: tar.TypeSymlink, target: "../../x"}), "absolute or leaves"},
		{"a symlink that goes down and up again", goodBackup(ent{name: "backup/volume/d/up3", typ: tar.TypeSymlink, target: "x/../../../y"}), "absolute or leaves"},
		{"a file below a symlink", goodBackup(ent{name: "backup/volume/l/inside", data: "x"}), "below the symbolic link"},
		{"a device", goodBackup(ent{name: "backup/volume/dev", typ: tar.TypeChar}), "character device"},
		{"a pipe", goodBackup(ent{name: "backup/volume/pipe", typ: tar.TypeFifo}), "named pipe"},
		{"a hard link out of the volume", goodBackup(ent{name: "backup/volume/h", typ: tar.TypeLink, target: "backup/index.yaml"}), "outside the volume"},
		{"a hard link into another snapshot", goodBackup(ent{name: "backup/volume-snapshots/s1/h", typ: tar.TypeLink, target: "backup/volume/a.txt"}), "outside the volume"},
		{"a snapshot of a bad name", goodBackup(ent{name: "backup/volume-snapshots/bad name/f", data: "x"}), "not a valid snapshot name"},
		{"snapshot files that the index does not list", goodBackup(ent{name: "backup/volume-snapshots/s9/f", data: "x"}), "does not list"},
		{"no index", []ent{{name: "backup/volume/a.txt", data: "x"}}, "no backup/index.yaml"},
		{"an index that is not YAML", []ent{{name: "backup/index.yaml", data: "a: [b"}}, "can't be read"},
		{"a backup of an instance", []ent{{name: "backup/index.yaml", data: strings.Replace(goodIndex, "type: custom\nconfig", "type: container\nconfig", 1)}}, "not of a custom volume"},
		{"an optimized backup", []ent{{name: "backup/index.yaml", data: strings.Replace(goodIndex, "optimized: false", "optimized: true", 1)}}, "optimized"},
		{"a volume that wei did not make", []ent{{name: "backup/index.yaml", data: strings.Replace(goodIndex, `user.wei.managed: "true"`, `user.other: x`, 1)}}, "user.wei.managed"},
		{"a volume that does not say its name", []ent{{name: "backup/index.yaml", data: strings.Replace(goodIndex, "user.wei.volume: data", "user.wei.volume: ../x", 1)}}, "user.wei.volume"},
		{"a setting wei never makes", []ent{{name: "backup/index.yaml", data: strings.Replace(goodIndex, "      size: 64MiB\n      user.wei.managed", "      size: 64MiB\n      security.shared: \"true\"\n      user.wei.managed", 1)}}, "security.shared"},
		{"a size that is not one", []ent{{name: "backup/index.yaml", data: strings.Replace(goodIndex, "      size: 64MiB\n      user.wei.managed", "      size: lots\n      user.wei.managed", 1)}}, "not a size"},
		{"a snapshot the index lists and does not describe", []ent{{name: "backup/index.yaml", data: strings.Replace(goodIndex, "  - s1\n", "  - s1\n  - s2\n", 1)}}, "carries no description"},
		{"an index twice", goodBackup(ent{name: "backup/index.yaml", data: goodIndex}), "twice"},
		{"an index that is a link", []ent{{name: "backup/index.yaml", typ: tar.TypeSymlink, target: "x"}}, "not a plain file"},
		{"nothing", nil, "no backup/index.yaml"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := scanBackup(bytes.NewReader(tarOf(t, true, tc.ents...)))
			wantBad(t, err, tc.want)
		})
	}
}

func TestScanBackupSaysWhatTheFileIs(t *testing.T) {
	for name, tc := range map[string]struct {
		data string
		want string
	}{
		"text":  {"hello", "not a tar file"},
		"xz":    {"\xfd7zXZ\x00....", "xz"},
		"zstd":  {"\x28\xb5\x2f\xfd....", "zstd"},
		"bzip2": {"BZh91AY", "bzip2"},
		"zip":   {"PK\x03\x04....", "zip"},
		"cut":   {"\x1f\x8b\x08", "gzip"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := scanBackup(strings.NewReader(tc.data))
			wantBad(t, err, tc.want)
		})
	}
	// A gzip whose tar is cut short, and one with garbage in the middle.
	whole := tarOf(t, true, goodBackup()...)
	_, err := scanBackup(bytes.NewReader(whole[:len(whole)/2]))
	wantBad(t, err, "can't be read")
}

func TestLinkTargets(t *testing.T) {
	for _, tc := range []struct {
		target string
		depth  int
		ok     bool
	}{
		{"a", 0, true}, {"a/b", 0, true}, {"./a", 0, true}, {"../a", 1, true}, {"../a", 0, false}, {"../../a", 1, false}, {"../../a", 2, true},
		{"a/../b", 3, false}, {"/a", 3, false}, {"", 3, false}, {"a//b", 3, false}, {"a/", 0, true}, {"..", 1, true}, {"..", 0, false},
	} {
		if got := linkTargetOK(tc.target, tc.depth); got != tc.ok {
			t.Errorf("linkTargetOK(%q, %d) = %v, want %v", tc.target, tc.depth, got, tc.ok)
		}
	}
}

// A config volume's archive carries its files and snapshots, and each thing about it is checked: the format, the names, the manifest's
// size and hash for every file, nothing the manifest does not list, the limits of a volume.
func TestConfigArchiveRoundTripAndRefusals(t *testing.T) {
	files := map[string][]byte{"app.yml": []byte("a: 1\n"), "blob": {0, 1, 2}}
	snaps := []snapRec{{Name: "before", Files: map[string][]byte{"app.yml": []byte("a: 0\n")}}}
	var buf bytes.Buffer
	if err := writeConfigArchive(&buf, "app", files, snaps, testNow); err != nil {
		t.Fatal(err)
	}
	a, err := readConfigArchive(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "app" || string(a.Files["app.yml"]) != "a: 1\n" || len(a.Files["blob"]) != 3 || len(a.Snaps) != 1 || a.Snaps[0].Name != "before" || string(a.Snaps[0].Files["app.yml"]) != "a: 0\n" {
		t.Fatalf("%+v", a)
	}
	man := func(mut func(*archiveManifestDoc)) []byte {
		doc := archiveManifestDoc{Format: ArchiveFormat, Kind: "config", Name: "app", Files: describeFiles(files)}
		if mut != nil {
			mut(&doc)
		}
		return []byte(marshal(t, doc))
	}
	good := []ent{{name: archiveManifest, data: string(man(nil))}, {name: "files/app.yml", data: "a: 1\n"}, {name: "files/blob", data: "\x00\x01\x02"}}
	if _, err := readConfigArchive(bytes.NewReader(tarOf(t, true, good...))); err != nil {
		t.Fatalf("the hand-made good archive: %v", err)
	}
	for name, tc := range map[string]struct {
		ents []ent
		want string
	}{
		"no manifest first":         {[]ent{good[1], good[0], good[2]}, "does not begin with"},
		"a wrong format":            {[]ent{{name: archiveManifest, data: string(man(func(d *archiveManifestDoc) { d.Format = "wei-volume/9" }))}, good[1], good[2]}, "format"},
		"a secret":                  {[]ent{{name: archiveManifest, data: string(man(func(d *archiveManifestDoc) { d.Kind = "secret" }))}, good[1], good[2]}, "secret"},
		"a shared kind":             {[]ent{{name: archiveManifest, data: string(man(func(d *archiveManifestDoc) { d.Kind = "shared" }))}, good[1], good[2]}, "kind"},
		"a bad volume name":         {[]ent{{name: archiveManifest, data: string(man(func(d *archiveManifestDoc) { d.Name = "../x" }))}, good[1], good[2]}, "valid volume name"},
		"a changed file":            {[]ent{good[0], {name: "files/app.yml", data: "a: 2\n"}, good[2]}, "does not match"},
		"a file the manifest lacks": {[]ent{good[0], good[1], good[2], {name: "files/more", data: "x"}}, "does not list"},
		"a file that is missing":    {[]ent{good[0], good[1]}, "not in the archive"},
		"a file twice":              {[]ent{good[0], good[1], good[1], good[2]}, "twice"},
		"a bad key":                 {[]ent{{name: archiveManifest, data: string(man(func(d *archiveManifestDoc) { d.Files[0].Key = ".hidden" }))}, good[1], good[2]}, "starts with a dot"},
		"a link":                    {[]ent{good[0], good[1], {name: "files/blob", typ: tar.TypeSymlink, target: "/etc/passwd"}}, "not a plain file"},
		"an Incus backup":           {goodBackup(), "Incus backup"},
		"too many snapshots": {[]ent{{name: archiveManifest, data: string(man(func(d *archiveManifestDoc) {
			for i := 0; i <= api.MaxVolumeSnapshots; i++ {
				d.Snapshots = append(d.Snapshots, archiveSnap{Name: fmt.Sprintf("s%d", i)})
			}
		}))}, good[1], good[2]}, "snapshots"},
		"a snapshot twice": {[]ent{{name: archiveManifest, data: string(man(func(d *archiveManifestDoc) {
			d.Snapshots = []archiveSnap{{Name: "s"}, {Name: "S"}}
		}))}, good[1], good[2]}, "twice"},
		"too much": {[]ent{good[0], {name: "files/big", data: strings.Repeat("x", api.MaxVolumeFileBytes+1)}}, "at most"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readConfigArchive(bytes.NewReader(tarOf(t, true, tc.ents...)))
			wantBad(t, err, tc.want)
		})
	}
}

func marshal(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var testNow = time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
