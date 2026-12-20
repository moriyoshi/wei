package volumes

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"

	"github.com/moriyoshi/wei/api"
)

func xzOf(t *testing.T, data []byte, cfg xz.WriterConfig) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := cfg.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zstdOf(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gzipOf(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, _ = w.Write(data)
	_ = w.Close()
	return buf.Bytes()
}

// packings makes one tar in every packing the daemon takes.
func packings(t *testing.T, ents []ent) map[string][]byte {
	t.Helper()
	plain := tarOf(t, false, ents...)
	return map[string][]byte{
		"plain":      plain,
		"gzip":       gzipOf(t, plain),
		"xz":         xzOf(t, plain, xz.WriterConfig{}),
		"xz-crc32":   xzOf(t, plain, xz.WriterConfig{CheckSum: xz.CRC32}),
		"xz-sha256":  xzOf(t, plain, xz.WriterConfig{CheckSum: xz.SHA256}),
		"xz-nocheck": xzOf(t, plain, xz.WriterConfig{CheckSum: xz.None}),
		"zstd":       zstdOf(t, plain),
	}
}

// Every packing is taken, for a shared volume's backup and for a config volume's archive, and the kind is told from the unpacked tar.
func TestEveryPackingIsTaken(t *testing.T) {
	files := map[string][]byte{"app.yml": []byte("a: 1\n")}
	var cfg bytes.Buffer
	if err := writeConfigArchive(&cfg, "app", files, nil, testNow); err != nil {
		t.Fatal(err)
	}
	cfgTar, err := io.ReadAll(mustGunzip(t, cfg.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	cfgEnts := tarEntries(t, cfgTar)
	for name, data := range packings(t, goodBackup()) {
		t.Run("backup/"+name, func(t *testing.T) {
			info, err := scanBackup(bytes.NewReader(data))
			if err != nil || info.Name != "data" || info.Content != 6 || len(info.Snapshots) != 1 {
				t.Fatalf("%+v %v", info, err)
			}
			if k, err := sniffArchive(bytes.NewReader(data)); err != nil || k != api.VolumeShared {
				t.Fatalf("kind %q %v", k, err)
			}
		})
	}
	for name, data := range packings(t, cfgEnts) {
		t.Run("config/"+name, func(t *testing.T) {
			a, err := readConfigArchive(bytes.NewReader(data))
			if err != nil || a.Name != "app" || string(a.Files["app.yml"]) != "a: 1\n" {
				t.Fatalf("%+v %v", a, err)
			}
			if k, err := sniffArchive(bytes.NewReader(data)); err != nil || k != api.VolumeConfig {
				t.Fatalf("kind %q %v", k, err)
			}
		})
	}
}

func mustGunzip(t *testing.T, b []byte) io.Reader {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// tarEntries reads a tar back into ents (regular files only).
func tarEntries(t *testing.T, b []byte) []ent {
	t.Helper()
	var out []ent
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		out = append(out, ent{name: h.Name, data: string(data)})
	}
}

// Files that the xz tool itself made (single and many blocks; CRC64, CRC32, SHA-256 and no check) unpack to the tar they were made from.
func TestXZFilesFromTheXZTool(t *testing.T) {
	for _, name := range []string{"backup", "crc32", "sha256", "none", "blocks"} {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", name+".tar.xz"))
			if err != nil {
				t.Fatal(err)
			}
			src, closeSrc, err := tarSource(bytes.NewReader(data), 1<<30)
			if err != nil {
				t.Fatal(err)
			}
			defer closeSrc()
			h := sha256.New()
			n, err := io.Copy(h, src)
			if err != nil || n != 167424 || hex.EncodeToString(h.Sum(nil)) != "1fc0736191055869bd783ac64955db07ef5ab58167f81cf6899529deefbb50a2" {
				t.Fatalf("%d bytes, %x, %v", n, h.Sum(nil), err)
			}
			if _, err := scanBackup(bytes.NewReader(data)); err != nil {
				t.Fatalf("scan: %v", err)
			}
		})
	}
}

// bzip2, zip and 7z are refused, each by name; so is anything else.
func TestPackingsThatAreNotTaken(t *testing.T) {
	for name, tc := range map[string]struct {
		data string
		want string
	}{
		"bzip2": {"BZh91AY&SY....", "bzip2"},
		"zip":   {"PK\x03\x04\x14\x00....", "zip file"},
		"7z":    {"7z\xbc\xaf\x27\x1c\x00\x04....", "7z is not taken: it does not keep owners, permissions or symbolic links; make a tar"},
		"text":  {"hello", "not a tar file"},
	} {
		t.Run(name, func(t *testing.T) {
			for what, f := range map[string]func(io.Reader) error{
				"scan":   func(r io.Reader) error { _, err := scanBackup(r); return err },
				"config": func(r io.Reader) error { _, err := readConfigArchive(r); return err },
				"sniff":  func(r io.Reader) error { _, err := sniffArchive(r); return err },
			} {
				wantBad(t, f(strings.NewReader(tc.data)), tc.want)
				_ = what
			}
		})
	}
}

// A decompression bomb stops at the bound, in every packing: a config archive of a few kilobytes that would unpack to gigabytes, and a
// backup scanned with a low bound.
func TestADecompressionBombStopsAtTheBound(t *testing.T) {
	zeros := make([]byte, 40<<20)
	var big bytes.Buffer
	tw := tar.NewWriter(&big)
	_ = tw.WriteHeader(&tar.Header{Name: archiveManifest, Typeflag: tar.TypeReg, Mode: 0o600, Size: 2})
	_, _ = tw.Write([]byte("{}"))
	for i := 0; i < 40; i++ { // 40 MiB of files, where a config archive holds at most 16
		_ = tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("files/f%d", i), Typeflag: tar.TypeReg, Mode: 0o600, Size: 1 << 20})
		_, _ = tw.Write(zeros[:1<<20])
	}
	_ = tw.Close()
	for name, data := range map[string][]byte{
		"gzip": gzipOf(t, big.Bytes()),
		"xz":   xzOf(t, big.Bytes(), xz.WriterConfig{}),
		"zstd": zstdOf(t, big.Bytes()),
	} {
		t.Run("config/"+name, func(t *testing.T) {
			if len(data) > 1<<20 {
				t.Fatalf("the bomb is %d bytes: not small", len(data))
			}
			_, err := readConfigArchive(bytes.NewReader(data))
			wantBad(t, err, "unpacks to more than")
		})
	}
	good := tarOf(t, false, goodBackup(ent{name: "backup/volume/z", data: string(zeros[:4<<20])})...)
	for name, data := range map[string][]byte{
		"gzip": gzipOf(t, good),
		"xz":   xzOf(t, good, xz.WriterConfig{}),
		"zstd": zstdOf(t, good),
	} {
		t.Run("backup/"+name, func(t *testing.T) {
			if _, err := scanBackupLimit(bytes.NewReader(data), 1<<20); err == nil {
				t.Fatal("taken")
			} else {
				wantBad(t, err, "unpacks to more than")
			}
			if _, err := scanBackupLimit(bytes.NewReader(data), 64<<20); err != nil {
				t.Fatalf("with room: %v", err)
			}
		})
	}
}

// Whatever follows the tar's end is part of what is scanned: only zeros may.
func TestDataAfterTheEndOfTheTarIsRefused(t *testing.T) {
	plain := tarOf(t, false, goodBackup()...)
	tail := append(bytes.Clone(plain), []byte("more entries that nobody scanned")...)
	for name, data := range map[string][]byte{"plain": tail, "gzip": gzipOf(t, tail), "xz": xzOf(t, tail, xz.WriterConfig{}), "zstd": zstdOf(t, tail)} {
		t.Run(name, func(t *testing.T) {
			_, err := scanBackup(bytes.NewReader(data))
			wantBad(t, err, "after the end of its tar")
		})
	}
	padded := append(bytes.Clone(plain), make([]byte, 10240)...)
	if _, err := scanBackup(bytes.NewReader(xzOf(t, padded, xz.WriterConfig{}))); err != nil {
		t.Fatalf("zero padding: %v", err)
	}
}

// A dictionary or window past the bound is refused before anything is allocated for it.
func TestDecoderMemoryIsBounded(t *testing.T) {
	// xz: a good file whose block header is changed to ask for a 256 MiB dictionary (and its CRC32 made right).
	good := xzOf(t, tarOf(t, false, goodBackup()...), xz.WriterConfig{})
	big := bytes.Clone(good)
	hlen := (int(big[12]) + 1) * 4
	hdr := big[12 : 12+hlen]
	if hdr[2] != 0x21 || hdr[3] != 1 {
		t.Fatalf("unexpected block header % x", hdr)
	}
	hdr[4] = 32 // 2 << (11 + 32/2) = 256 MiB
	binary.LittleEndian.PutUint32(hdr[hlen-4:], crc32.ChecksumIEEE(hdr[:hlen-4]))
	_, err := scanBackup(bytes.NewReader(big))
	wantBad(t, err, "dictionary is 256 MiB")
	// zstd: a frame header that asks for a 256 MiB window (and an empty raw block).
	frame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 18 << 3, 0x01, 0x00, 0x00}
	_, err = scanBackup(bytes.NewReader(frame))
	wantBad(t, err, "window is larger")
	// ... and one that asks for what is allowed is not refused for its window.
	frame[5] = 17 << 3 // 128 MiB
	_, err = scanBackup(bytes.NewReader(frame))
	if err != nil && strings.Contains(err.Error(), "window") {
		t.Fatalf("a window of 128 MiB: %v", err)
	}
}

// Damaged, cut short and several-streams files are refused, not half-read.
func TestDamagedXZAndZstdAreRefused(t *testing.T) {
	plain := tarOf(t, false, goodBackup()...)
	for _, kind := range []string{"xz", "zstd"} {
		var data []byte
		if kind == "xz" {
			data = xzOf(t, plain, xz.WriterConfig{})
		} else {
			data = zstdOf(t, plain)
		}
		cut := data[:len(data)-len(data)/3]
		_, err := scanBackup(bytes.NewReader(cut))
		wantBad(t, err, "")
		flipped := bytes.Clone(data)
		flipped[len(flipped)/2] ^= 0x55
		if _, err := scanBackup(bytes.NewReader(flipped)); err == nil {
			t.Errorf("%s: a flipped byte was taken", kind)
		}
	}
	data := xzOf(t, plain, xz.WriterConfig{})
	_, err := scanBackup(bytes.NewReader(append(bytes.Clone(data), data...)))
	wantBad(t, err, "several streams")
	if _, err := scanBackup(bytes.NewReader(append(bytes.Clone(data), 0, 0, 0, 0))); err != nil {
		t.Fatalf("stream padding: %v", err)
	}
	// A block that has a filter other than LZMA2 (delta, BCJ) is not taken: the header says so.
	bad := bytes.Clone(data)
	hlen := (int(bad[12]) + 1) * 4
	bad[12+2] = 0x03 // the delta filter
	binary.LittleEndian.PutUint32(bad[12+hlen-4:], crc32.ChecksumIEEE(bad[12:12+hlen-4]))
	_, err = scanBackup(bytes.NewReader(bad))
	wantBad(t, err, "not LZMA2")
}

// Incus is given what the scan saw: gzip and plain tar as they are, xz and zstd as gzip.
func TestHandoffGivesIncusGzipOrPlain(t *testing.T) {
	for name, data := range packings(t, goodBackup()) {
		t.Run(name, func(t *testing.T) {
			f, err := os.CreateTemp(t.TempDir(), "spool")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.Write(data); err != nil {
				t.Fatal(err)
			}
			rc, err := handoff(f, maxBackupStream)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(rc)
			if err != nil {
				t.Fatal(err)
			}
			if err := rc.Close(); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(name, "xz") || name == "zstd" {
				if len(got) < 2 || got[0] != 0x1f || got[1] != 0x8b {
					t.Fatalf("Incus would be given % x, not gzip", got[:min(len(got), 6)])
				}
			} else if !bytes.Equal(got, data) {
				t.Fatalf("%s went through changed", name)
			}
			if _, err := scanBackup(bytes.NewReader(got)); err != nil {
				t.Fatalf("what Incus gets does not scan: %v", err)
			}
		})
	}
	// A reader that stops early (Incus failed) does not leave the decoder running.
	f, _ := os.CreateTemp(t.TempDir(), "spool")
	defer f.Close()
	_, _ = f.Write(xzOf(t, bytes.Repeat([]byte("abc"), 1<<20), xz.WriterConfig{}))
	rc, err := handoff(f, maxBackupStream)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rc.Read(make([]byte, 10))
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
}
