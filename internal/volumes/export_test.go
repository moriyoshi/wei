package volumes_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/volumes"
)

// exportOf runs an export into memory.
func (r *rig) exportOf(name string) ([]byte, string, error) {
	var buf bytes.Buffer
	var file string
	err := r.s.Export(context.Background(), "shop", name, "person", func(f string) (io.Writer, error) { file = f; return &buf, nil })
	return buf.Bytes(), file, err
}

func (r *rig) importFrom(data []byte, name string) (api.Volume, error) {
	return r.s.Import(context.Background(), "shop", name, bytes.NewReader(data), 1<<30, "person")
}

func wantInvalid(t *testing.T, err error, pointer string) {
	t.Helper()
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindInvalid || len(ee.Fields) == 0 || ee.Fields[0].Pointer != pointer {
		t.Fatalf("want a refusal naming %s, got %v", pointer, err)
	}
}

// A config volume leaves as an archive with its files and its snapshots, and comes back as a volume of another name with both. It has no
// members: the machines of an environment are not the archive's business.
func TestAConfigVolumeIsExportedAndImported(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "web"}},
		Files: []api.VolumeFileRequest{{Key: "app.yml", Content: s("a: 1\n")}, {Key: "bin", ContentBase64: s("AAEC")}}})
	if _, err := r.s.SaveSnapshot(ctx, "shop", "app", "before", "person"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.Patch(ctx, "shop", "app", api.VolumePatch{Files: []api.VolumeFileRequest{{Key: "app.yml", Content: s("a: 2\n")}}}, "person"); err != nil {
		t.Fatal(err)
	}
	data, file, err := r.exportOf("app")
	if err != nil || file != "wei-volume-shop-app.tar.gz" || len(data) == 0 {
		t.Fatalf("export: %q %v", file, err)
	}
	v, err := r.importFrom(data, "app2")
	if err != nil || v.Name != "app2" || v.Kind != api.VolumeConfig || len(v.Members) != 0 || v.SnapshotCount != 1 || v.Source != "person" {
		t.Fatalf("import: %+v %v", v, err)
	}
	got, err := r.s.Files(ctx, "shop", "app2")
	if err != nil || len(got.Files) != 2 || *got.Files[0].Content != "a: 2\n" {
		t.Fatalf("files: %+v %v", got, err)
	}
	// The snapshot came too, and restores.
	if _, err := r.s.RestoreSnapshot(ctx, "shop", "app2", "before", "person"); err != nil {
		t.Fatal(err)
	}
	if got, _ = r.s.Files(ctx, "shop", "app2"); *got.Files[0].Content != "a: 1\n" {
		t.Fatalf("after the restore: %+v", got.Files)
	}
	// The archive's own name, when there is none given; and a name in use is refused, naming the way out.
	if _, err := r.importFrom(data, ""); err == nil || !strings.Contains(err.Error(), "--name") {
		t.Fatalf("the archive's own name is in use: %v", err)
	}
	if err := r.s.Delete(ctx, "shop", "app", "person"); err != nil {
		t.Fatal(err)
	}
	if v, err = r.importFrom(data, ""); err != nil || v.Name != "app" {
		t.Fatalf("under its own name: %+v %v", v, err)
	}
	// The change log has both.
	var acts []string
	for _, e := range r.changes().Entries {
		acts = append(acts, e.Action+":"+e.Outcome)
	}
	for _, want := range []string{"export:ok", "import:ok", "import:refused"} {
		if !strings.Contains(strings.Join(acts, " "), want) {
			t.Errorf("the change log has no %s: %v", want, acts)
		}
	}
	// Nothing is left of the upload.
	if left, _ := os.ReadDir(filepath.Join(r.dir, "volume-import")); len(left) != 0 {
		t.Errorf("the spool is not empty: %v", left)
	}
}

// A secret volume is not exported (its values are write-only), by any way; and an archive that says it is one is not taken.
func TestASecretVolumeIsNotExported(t *testing.T) {
	r := newRig(t, "web")
	r.create(api.VolumeRequest{Name: "tok", Kind: api.VolumeSecret, Files: []api.VolumeFileRequest{{Key: "t", Content: s("PLANTED-s3cret")}}})
	var began bool
	err := r.s.Export(context.Background(), "shop", "tok", "person", func(string) (io.Writer, error) { began = true; return io.Discard, nil })
	wantConflict(t, err, api.CodeVolumeNoExport)
	if began {
		t.Error("an export that was refused had begun")
	}
	for _, e := range r.changes().Entries {
		if e.Action == "export" && (e.Outcome != "refused" || strings.Contains(e.Detail, "PLANTED")) {
			t.Errorf("the change log: %+v", e)
		}
	}
	if _, _, err := r.exportOf("nosuch"); err == nil {
		t.Fatal("export of a volume that is not there")
	}
}

// A shared volume is exported with its snapshots and imported under another name; a kept volume (its environment removed) still exports.
func TestASharedVolumeIsExportedAndImportedWithItsSnapshots(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "data", SizeBytes: 16 << 20, Members: []api.VolumeMemberSpec{{Machine: "web"}}})
	for _, n := range []string{"one", "two"} {
		if _, err := r.s.SaveSnapshot(ctx, "shop", "data", n, "person"); err != nil {
			t.Fatal(err)
		}
	}
	data, file, err := r.exportOf("data")
	if err != nil || file != "wei-volume-shop-data.tar.gz" {
		t.Fatalf("export: %q %v", file, err)
	}
	v, err := r.importFrom(data, "copy")
	if err != nil || v.Kind != api.VolumeShared || v.SizeBytes != 16<<20 || v.SnapshotCount != 2 || len(v.Members) != 0 {
		t.Fatalf("import: %+v %v", v, err)
	}
	list, err := r.s.Snapshots(ctx, "shop", "copy")
	if err != nil || len(list) != 2 {
		t.Fatalf("snapshots of the copy: %+v %v", list, err)
	}
	// A name in use, a name that is not one, and the plugins' prefix.
	if _, err := r.importFrom(data, "data"); err == nil || !strings.Contains(err.Error(), "--name") {
		t.Fatalf("a name in use: %v", err)
	}
	_, err = r.importFrom(data, "bad name")
	wantInvalid(t, err, "/name")
	_, err = r.importFrom(data, api.PluginVolumePrefix+"x")
	wantInvalid(t, err, "/name")
	// Kept: the environment goes, the volume stays, and its data can still be got out.
	r.removeEnvironment()
	r.s.KeepEnvironment(ctx, "shop")
	if kept, _, err := r.exportOf("data"); err != nil || len(kept) == 0 {
		t.Fatalf("export of a kept volume: %v", err)
	}
}

// An import is refused, naming the cap, when the volume with its snapshots (each at the volume's size) would pass volumes.max_total_bytes;
// a snapshot is too; nothing is left of a refusal.
func TestAnImportRespectsTheCap(t *testing.T) {
	r := newRigWith(t, func(o *volumes.Options) { o.MaxTotalBytes = 100 << 20 }, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "data", SizeBytes: 20 << 20})
	for _, n := range []string{"one", "two"} {
		if _, err := r.s.SaveSnapshot(ctx, "shop", "data", n, "person"); err != nil {
			t.Fatal(err)
		}
	}
	data, _, err := r.exportOf("data") // counts 60 MiB: 20 + 2 * 20
	if err != nil {
		t.Fatal(err)
	}
	// 60 + 60 > 100
	_, err = r.importFrom(data, "copy")
	if ee := wantConflict(t, err, api.CodeVolumeCapReached); !strings.Contains(ee.Message, "volumes.max_total_bytes") || !strings.Contains(ee.Message, "2 snapshot") {
		t.Fatalf("the refusal must name the setting and the snapshots: %s", ee.Message)
	}
	if _, gerr := r.s.Get(ctx, "shop", "copy"); gerr == nil {
		t.Fatal("a refused import left a volume")
	}
	if err := r.s.DeleteSnapshot(ctx, "shop", "data", "one", "person"); err != nil {
		t.Fatal(err)
	}
	if err := r.s.DeleteSnapshot(ctx, "shop", "data", "two", "person"); err != nil {
		t.Fatal(err)
	}
	// 20 + 60 fits.
	if _, err := r.importFrom(data, "copy"); err != nil {
		t.Fatal(err)
	}
	if set := r.s.Settings(); set.TotalBytes != 80<<20 || set.SnapshotCount != 2 {
		t.Fatalf("%+v", set)
	}
}

// What is not an archive of ours is refused naming /archive, a body over the limit is ErrTooLarge, and no refusal leaves the upload behind.
func TestAnImportOfSomethingElseIsRefused(t *testing.T) {
	r := newRig(t, "web")
	for name, data := range map[string]string{"text": "hello", "empty": "", "xz": "\xfd7zXZ\x00abcdef"} {
		_, err := r.s.Import(context.Background(), "shop", "x", strings.NewReader(data), 1<<20, "person")
		wantInvalid(t, err, "/archive")
		_ = name
	}
	_, err := r.s.Import(context.Background(), "shop", "x", strings.NewReader(strings.Repeat("x", 2000)), 1000, "person")
	if !errors.Is(err, volumes.ErrTooLarge) {
		t.Fatalf("over the limit: %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(r.dir, "volume-import")); len(left) != 0 {
		t.Errorf("the spool is not empty: %v", left)
	}
	if _, err := r.s.Import(context.Background(), "nosuchenv", "x", strings.NewReader("x"), 10, "person"); err == nil {
		t.Fatal("import into an environment that is not there")
	}
}

// What an import left in the spool when the daemon stopped is removed at the next start.
func TestTheSpoolOfAnInterruptedImportIsSweptAtStart(t *testing.T) {
	r := newRig(t, "web")
	spool := filepath.Join(r.dir, "volume-import")
	if err := os.MkdirAll(spool, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spool, "import-123"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.reopen()
	if left, _ := os.ReadDir(spool); len(left) != 0 {
		t.Fatalf("the spool still has %v", left)
	}
}

// repack decompresses a gzip export and compresses the tar again as the format says ("xz" or "zstd").
func repack(t *testing.T, gz []byte, format string) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	var w io.WriteCloser
	switch format {
	case "xz":
		w, err = xz.NewWriter(&out)
	default:
		w, err = zstd.NewWriter(&out)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// An export that was compressed again with xz or zstd, as a person with those tools does, imports as the gzip one does, for both
// kinds; a 7z file is refused by name.
func TestAnXZOrZstdArchiveImportsAsGzipDoes(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Files: []api.VolumeFileRequest{{Key: "app.yml", Content: s("a: 1\n")}}})
	r.create(api.VolumeRequest{Name: "data", SizeBytes: 16 << 20})
	if _, err := r.s.SaveSnapshot(ctx, "shop", "data", "one", "person"); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"app", "data"} {
		gz, _, err := r.exportOf(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, format := range []string{"xz", "zstd"} {
			name := src + "-" + format
			v, err := r.importFrom(repack(t, gz, format), name)
			if err != nil || string(v.Name) != name {
				t.Fatalf("%s: %+v %v", name, v, err)
			}
			if src == "data" && (v.Kind != api.VolumeShared || v.SnapshotCount != 1) {
				t.Fatalf("%s: %+v", name, v)
			}
		}
	}
	_, err := r.importFrom([]byte("7z\xbc\xaf\x27\x1c\x00\x04abcdefgh"), "x")
	wantInvalid(t, err, "/archive")
	if !strings.Contains(err.Error(), "7z is not taken") {
		t.Fatalf("7z: %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(r.dir, "volume-import")); len(left) != 0 {
		t.Errorf("the spool is not empty: %v", left)
	}
}
