package volumes

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// Export and import archives (docs/volumes.md, "Export and import").
//
//   - A shared volume's archive is an Incus custom-volume backup tarball (gzip), with its snapshots: backup/index.yaml, backup/volume/...
//     and backup/volume-snapshots/NAME/.... Incus makes it and Incus reads it back. An import hands Incus the bytes only after the scan
//     in this file has looked at every entry: the archive is untrusted input.
//   - A config volume's archive is ours (gzip tar): wei-volume.json, files/KEY and snapshots/NAME/KEY.
//   - A secret volume has none.

// ErrTooLarge: an archive is larger than the daemon takes.
var ErrTooLarge = errors.New("the archive is larger than the daemon takes")

const (
	// ArchiveFormat is the format of a config volume's archive, written in its manifest.
	ArchiveFormat = "wei-volume/1"
	// archiveManifest is the first entry of a config volume's archive.
	archiveManifest = "wei-volume.json"

	maxManifestBytes = 1 << 20
	// maxConfigArchive bounds what a config volume's archive may unpack to, with room for the manifest and the headers.
	maxConfigArchive = api.MaxVolumeBytes + api.MaxConfigSnapshotBytes + 4<<20

	maxBackupEntries  = 2_000_000
	maxBackupSymlinks = 200_000
	maxBackupName     = 4096
	maxIndexBytes     = 1 << 20
	// maxBackupContent bounds the bytes of the files in a backup, snapshots included: a volume of the most size and a full set of snapshots.
	maxBackupContent = int64(api.MaxVolumeSize) * (1 + api.MaxVolumeSnapshots)
	// maxBackupStream bounds what a backup may unpack to, whatever its compression: the files, and a header and padding for each entry.
	maxBackupStream = maxBackupContent + maxBackupEntries*2048
	// maxSniffStream bounds what is unpacked to tell which kind of archive it is: the first header only.
	maxSniffStream = 1 << 20
)

// ---- a config volume's archive ---------------------------------------------------------------------------------------------

type archiveFile struct {
	Key    string `json:"key"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type archiveSnap struct {
	Name  string        `json:"name"`
	At    time.Time     `json:"at"`
	Files []archiveFile `json:"files"`
}

type archiveManifestDoc struct {
	Format     string        `json:"format"`
	Kind       string        `json:"kind"`
	Name       string        `json:"name"`
	ExportedAt time.Time     `json:"exported_at"`
	Files      []archiveFile `json:"files"`
	Snapshots  []archiveSnap `json:"snapshots,omitempty"`
}

func describeFiles(files map[string][]byte) []archiveFile {
	out := make([]archiveFile, 0, len(files))
	for k, v := range files {
		sum := sha256.Sum256(v)
		out = append(out, archiveFile{Key: k, Size: int64(len(v)), SHA256: hex.EncodeToString(sum[:])})
	}
	slices.SortFunc(out, func(a, b archiveFile) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// writeConfigArchive writes a config volume's files and snapshots as a gzip tar.
func writeConfigArchive(w io.Writer, name string, files map[string][]byte, snaps []snapRec, now time.Time) error {
	doc := archiveManifestDoc{Format: ArchiveFormat, Kind: string(api.VolumeConfig), Name: name, ExportedAt: now.UTC(), Files: describeFiles(files)}
	for _, sn := range snaps {
		doc.Snapshots = append(doc.Snapshots, archiveSnap{Name: sn.Name, At: sn.At.UTC(), Files: describeFiles(sn.Files)})
	}
	man, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	put := func(name string, data []byte, at time.Time) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), ModTime: at.UTC(), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := put(archiveManifest, man, now); err != nil {
		return err
	}
	for _, f := range doc.Files {
		if err := put("files/"+f.Key, files[f.Key], now); err != nil {
			return err
		}
	}
	for _, sn := range snaps {
		for _, f := range describeFiles(sn.Files) {
			if err := put("snapshots/"+sn.Name+"/"+f.Key, sn.Files[f.Key], sn.At); err != nil {
				return err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// configArchive is what a config volume's archive holds, checked.
type configArchive struct {
	Name  string
	Files map[string][]byte
	Snaps []snapRec
}

// tarErr is the refusal for a tar that could not be read: the stream's own (a bomb, a damaged xz or zstd file) when it has one.
func tarErr(err error) error {
	var refusal *engine.Error
	if errors.As(err, &refusal) {
		return err
	}
	return badArchive("can't be read as a tar file: %v", err)
}

func badArchive(format string, args ...any) error { return invalid("/archive", format, args...) }

// limitReader fails with err when more than n bytes are read (a decompression bomb ends here).
type limitReader struct {
	r   io.Reader
	n   int64
	err error
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, l.err
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	return n, err
}

// readConfigArchive reads and checks a config volume's archive: every entry is a regular file at a name that the format has, every
// file is within the limits of a volume and agrees with the manifest (size and sha256), and the volume's limits hold.
func readConfigArchive(r io.Reader) (*configArchive, error) {
	src, closeSrc, err := tarSource(r, maxConfigArchive)
	if err != nil {
		return nil, err
	}
	defer closeSrc()
	tr := tar.NewReader(src)
	var doc archiveManifestDoc
	have := map[string][]byte{} // "files/KEY" or "snapshots/NAME/KEY" -> bytes
	entries := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, tarErr(err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if entries++; entries > 1+api.MaxVolumeFiles*(1+api.MaxVolumeSnapshots) {
			return nil, badArchive("has more entries than a config volume and its snapshots can have")
		}
		if entries == 1 {
			if hdr.Name != archiveManifest || hdr.Typeflag != tar.TypeReg {
				if strings.HasPrefix(hdr.Name, "backup/") {
					return nil, badArchive("is an Incus backup (a shared volume's export), not a config volume's: the volume it came from is shared")
				}
				return nil, badArchive("does not begin with %s: not an export made by wei", archiveManifest)
			}
			if hdr.Size > maxManifestBytes {
				return nil, badArchive("has a manifest of %d bytes, more than the %d there may be", hdr.Size, maxManifestBytes)
			}
			dec := json.NewDecoder(io.LimitReader(tr, maxManifestBytes))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&doc); err != nil {
				return nil, badArchive("has a manifest that is not valid: %v", err)
			}
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, badArchive("entry %q is not a plain file (type %q): an export holds files only", hdr.Name, string(hdr.Typeflag))
		}
		if hdr.Size < 0 || hdr.Size > api.MaxVolumeFileBytes {
			return nil, badArchive("file %q is %d bytes; a file of a volume has at most %d", hdr.Name, hdr.Size, api.MaxVolumeFileBytes)
		}
		if _, dup := have[hdr.Name]; dup {
			return nil, badArchive("has the entry %q twice", hdr.Name)
		}
		data, err := io.ReadAll(io.LimitReader(tr, hdr.Size))
		var refusal *engine.Error
		if errors.As(err, &refusal) { // the stream is a bomb, or damaged: say that, not "cut short"
			return nil, err
		}
		if err != nil || int64(len(data)) != hdr.Size {
			return nil, badArchive("file %q is cut short", hdr.Name)
		}
		have[hdr.Name] = data
	}
	if entries == 0 {
		return nil, badArchive("is empty")
	}
	if err := finishStream(src); err != nil {
		return nil, err
	}
	if doc.Format != ArchiveFormat {
		return nil, badArchive("is of the format %q; this daemon reads %q", doc.Format, ArchiveFormat)
	}
	switch doc.Kind {
	case string(api.VolumeConfig):
	case string(api.VolumeSecret):
		return nil, badArchive("says it is a secret volume's: a secret volume is never exported, and one can't be imported")
	default:
		return nil, badArchive("says its kind is %q; only a config volume has an archive of this kind", doc.Kind)
	}
	if !api.ValidName(doc.Name) {
		return nil, badArchive("names the volume %q, which is not a valid volume name", doc.Name)
	}
	out := &configArchive{Name: doc.Name}
	var err2 error
	if out.Files, err2 = checkSet("files/", "the volume", doc.Files, have); err2 != nil {
		return nil, err2
	}
	if len(doc.Snapshots) > api.MaxVolumeSnapshots {
		return nil, badArchive("has %d snapshots, the most a volume has is %d", len(doc.Snapshots), api.MaxVolumeSnapshots)
	}
	seen := map[string]bool{}
	for _, sn := range doc.Snapshots {
		if !api.ValidName(sn.Name) {
			return nil, badArchive("has a snapshot named %q, which is not a valid snapshot name", sn.Name)
		}
		if seen[strings.ToLower(sn.Name)] {
			return nil, badArchive("has the snapshot %q twice", sn.Name)
		}
		seen[strings.ToLower(sn.Name)] = true
		files, err := checkSet("snapshots/"+sn.Name+"/", "snapshot "+sn.Name, sn.Files, have)
		if err != nil {
			return nil, err
		}
		out.Snaps = append(out.Snaps, snapRec{Name: sn.Name, At: sn.At.UTC(), Files: files, By: "import"})
	}
	snapBytes := int64(0)
	for i := range out.Snaps {
		snapBytes += out.Snaps[i].size()
	}
	if snapBytes > api.MaxConfigSnapshotBytes {
		return nil, badArchive("its snapshots hold %d bytes together, more than the %d there may be", snapBytes, api.MaxConfigSnapshotBytes)
	}
	// Nothing in the archive that the manifest did not name.
	named := len(out.Files)
	for _, sn := range out.Snaps {
		named += len(sn.Files)
	}
	if named != len(have) {
		return nil, badArchive("has %d file(s) that its manifest does not list", len(have)-named)
	}
	return out, nil
}

// checkSet takes the files of one set (the volume's, or a snapshot's) out of what was read, checking each against its manifest line.
func checkSet(prefix, what string, listed []archiveFile, have map[string][]byte) (map[string][]byte, error) {
	if len(listed) > api.MaxVolumeFiles {
		return nil, badArchive("%s has %d files, the most there are is %d", what, len(listed), api.MaxVolumeFiles)
	}
	out := make(map[string][]byte, len(listed))
	folds := map[string]string{}
	total := 0
	for _, f := range listed {
		key, why := api.CleanVolumeKey(f.Key)
		if why != "" || key != f.Key {
			if why == "" {
				why = "is not in its normal form (NFC)"
			}
			return nil, badArchive("%s has a file named %q that %s", what, f.Key, why)
		}
		if other, dup := folds[api.FoldVolumeKey(key)]; dup {
			return nil, badArchive("%s has the files %q and %q, which are one name apart from case", what, other, key)
		}
		folds[api.FoldVolumeKey(key)] = key
		data, ok := have[prefix+key]
		if !ok {
			return nil, badArchive("the manifest lists %s%s, which is not in the archive", prefix, key)
		}
		sum := sha256.Sum256(data)
		if int64(len(data)) != f.Size || hex.EncodeToString(sum[:]) != f.SHA256 {
			return nil, badArchive("file %s%s does not match its manifest line (size or sha256): the archive was changed or damaged", prefix, key)
		}
		total += len(data)
		out[key] = data
	}
	if total > api.MaxVolumeBytes {
		return nil, badArchive("%s holds %d bytes, the most a config volume holds is %d", what, total, api.MaxVolumeBytes)
	}
	return out, nil
}

// ---- an Incus backup tarball -------------------------------------------------------------------------------------------------

// backupInfo is what the scan of a backup tarball found.
type backupInfo struct {
	// Name is the name the volume had (user.wei.volume); Size its quota in bytes (0: none was set).
	Name string
	Size int64
	// Snapshots are the names of the snapshots the index lists.
	Snapshots []string
	// Content is the bytes of the files of the volume itself; SnapContent those of the snapshots.
	Content, SnapContent int64
	Entries              int
}

type backupIndexVolume struct {
	Name        string            `yaml:"name"`
	Type        string            `yaml:"type"`
	ContentType string            `yaml:"content_type"`
	Config      map[string]string `yaml:"config"`
}

type backupIndex struct {
	Name      string   `yaml:"name"`
	Snapshots []string `yaml:"snapshots"`
	Optimized bool     `yaml:"optimized"`
	Type      string   `yaml:"type"`
	Config    struct {
		Volume          *backupIndexVolume  `yaml:"volume"`
		VolumeSnapshots []backupIndexVolume `yaml:"volume_snapshots"`
	} `yaml:"config"`
}

// parseSize reads a size as Incus writes it: a number of bytes, or one with a binary or decimal unit after it.
func parseSize(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	i := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9') {
		i++
	}
	if i == 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(s[:i], 10, 64)
	if err != nil {
		return 0, false
	}
	mult := int64(1)
	switch strings.TrimSpace(s[i:]) {
	case "", "B":
	case "KiB":
		mult = 1 << 10
	case "MiB":
		mult = 1 << 20
	case "GiB":
		mult = 1 << 30
	case "TiB":
		mult = 1 << 40
	case "kB", "KB":
		mult = 1000
	case "MB":
		mult = 1000 * 1000
	case "GB":
		mult = 1000 * 1000 * 1000
	case "TB":
		mult = 1000 * 1000 * 1000 * 1000
	default:
		return 0, false
	}
	if n > (1<<62)/mult {
		return 0, false
	}
	return n * mult, true
}

// volumeConfigOK says whether the keys of a volume's configuration in an archive are ones the daemon would have given it: its quota, its
// labels, and the keys Incus keeps for itself. Anything else (a pool-specific setting, `initial.*`, `security.*`) is refused by name, so that an
// archive can't carry a setting that this daemon never asked for.
func volumeConfigOK(what string, cfg map[string]string) error {
	for k, v := range cfg {
		switch {
		case k == "size":
			if _, ok := parseSize(v); !ok && v != "" {
				return badArchive("%s has a size, %q, that is not a size", what, v)
			}
		case strings.HasPrefix(k, "user.wei."), strings.HasPrefix(k, "volatile."):
		default:
			return badArchive("%s has the setting %q, which wei does not make volumes with; the archive is not one of ours", what, k)
		}
	}
	return nil
}

// linkTargetOK says whether a symbolic link's target stays inside the volume it is in: relative, with ".." only at the start and no more of them
// than the link's directory is deep (depth, below backup/volume or backup/volume-snapshots/NAME).
func linkTargetOK(target string, depth int) bool {
	if target == "" || len(target) > maxBackupName || strings.ContainsRune(target, 0) || strings.HasPrefix(target, "/") {
		return false
	}
	parts := strings.Split(target, "/")
	up := 0
	for i, p := range parts {
		switch p {
		case "..":
			if i != up { // a ".." after a name is not followed
				return false
			}
			up++
		case "":
			if i == len(parts)-1 { // a trailing slash
				continue
			}
			return false
		}
	}
	return up <= depth
}

// validEntryName checks a tar entry name: relative, clean, without "." or ".." parts, not too long.
func validEntryName(name string) (string, bool) {
	name = strings.TrimSuffix(name, "/")
	if name == "" || len(name) > maxBackupName || !utf8.ValidString(name) || strings.ContainsRune(name, 0) || strings.HasPrefix(name, "/") {
		return "", false
	}
	for _, p := range strings.Split(name, "/") {
		if p == "" || p == "." || p == ".." {
			return "", false
		}
	}
	return name, true
}

// scanBackup reads a backup tarball to its end without unpacking anything, and says what is in it or why it is refused. It is the
// whole of what the daemon decides about an archive before Incus unpacks it: the names, the entry types, the links, the sizes, the
// index and the configuration the index carries.
func scanBackup(r io.Reader) (*backupInfo, error) {
	return scanBackupLimit(r, maxBackupStream)
}

// scanBackupLimit is scanBackup with a bound on the bytes the archive may unpack to.
func scanBackupLimit(r io.Reader, limit int64) (*backupInfo, error) {
	src, closeSrc, err := tarSource(r, limit)
	if err != nil {
		return nil, err
	}
	defer closeSrc()
	tr := tar.NewReader(src)
	info := &backupInfo{}
	var idx *backupIndex
	symlinks := map[string]bool{}
	snapSeen := map[string]bool{}
	var content int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, tarErr(err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if info.Entries++; info.Entries > maxBackupEntries {
			return nil, badArchive("has more than %d entries", maxBackupEntries)
		}
		name, ok := validEntryName(hdr.Name)
		if !ok {
			return nil, badArchive("has an entry whose name is not allowed (%q): a name is relative, has no empty, . or .. part, and is at most %d bytes", clip(hdr.Name), maxBackupName)
		}
		parts := strings.Split(name, "/")
		if parts[0] != "backup" {
			return nil, badArchive("entry %q is outside backup/: not an Incus volume backup", clip(name))
		}
		// Where the entry lies: the index, the volume, or a snapshot; and how deep below that root.
		var snap string
		depth := -1
		switch {
		case name == "backup":
		case name == "backup/index.yaml":
			if hdr.Typeflag != tar.TypeReg {
				return nil, badArchive("backup/index.yaml is not a plain file")
			}
			if hdr.Size > maxIndexBytes {
				return nil, badArchive("backup/index.yaml is %d bytes, more than the %d there may be", hdr.Size, maxIndexBytes)
			}
			if idx != nil {
				return nil, badArchive("has backup/index.yaml twice")
			}
			idx = &backupIndex{}
			if err := yaml.NewDecoder(io.LimitReader(tr, maxIndexBytes)).Decode(idx); err != nil {
				return nil, badArchive("has a backup/index.yaml that can't be read: %v", err)
			}
			continue
		case parts[1] == "volume":
			depth = len(parts) - 3
			if len(parts) == 2 {
				depth = -1
			}
		case parts[1] == "volume-snapshots" && len(parts) >= 3:
			snap = parts[2]
			if !api.ValidName(snap) {
				return nil, badArchive("has a snapshot directory named %q, which is not a valid snapshot name", clip(snap))
			}
			if len(parts) > 3 {
				snapSeen[snap] = true
			}
			depth = len(parts) - 4
			if len(parts) == 3 {
				depth = -1
			}
		case parts[1] == "volume-snapshots" && len(parts) == 2:
		default:
			return nil, badArchive("entry %q is not in backup/volume, backup/volume-snapshots or backup/index.yaml: not a custom volume's backup (an instance's, a bucket's?)", clip(name))
		}
		// Nothing lies below a link: an entry that names a path through a symlink would be written where the link points.
		for i := 1; i < len(parts); i++ {
			if symlinks[strings.Join(parts[:i], "/")] {
				return nil, badArchive("entry %q lies below the symbolic link %q", clip(name), clip(strings.Join(parts[:i], "/")))
			}
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
		case tar.TypeReg:
			if hdr.Size < 0 {
				return nil, badArchive("entry %q has a negative size", clip(name))
			}
			if content += hdr.Size; content > maxBackupContent {
				return nil, badArchive("holds more than %d bytes of files", maxBackupContent)
			}
			if snap != "" {
				info.SnapContent += hdr.Size
			} else if parts[1] == "volume" {
				info.Content += hdr.Size
			}
		case tar.TypeSymlink:
			if len(symlinks) >= maxBackupSymlinks {
				return nil, badArchive("has more than %d symbolic links", maxBackupSymlinks)
			}
			if !linkTargetOK(hdr.Linkname, max(depth, 0)) {
				return nil, badArchive("the symbolic link %q points to %q, which is absolute or leaves the volume", clip(name), clip(hdr.Linkname))
			}
			symlinks[name] = true
		case tar.TypeLink:
			target, ok := validEntryName(hdr.Linkname)
			if !ok {
				return nil, badArchive("the hard link %q names %q, which is not allowed", clip(name), clip(hdr.Linkname))
			}
			root := "backup/volume/"
			if snap != "" {
				root = "backup/volume-snapshots/" + snap + "/"
			}
			if !strings.HasPrefix(target, root) {
				return nil, badArchive("the hard link %q names %q, which is outside the volume it is in", clip(name), clip(hdr.Linkname))
			}
		default:
			return nil, badArchive("entry %q is a %s: a volume's backup holds files, directories and links only", clip(name), typeName(hdr.Typeflag))
		}
	}
	if err := finishStream(src); err != nil {
		return nil, err
	}
	if idx == nil {
		return nil, badArchive("has no backup/index.yaml: not an Incus volume backup")
	}
	if info.Entries == 0 {
		return nil, badArchive("is empty")
	}
	switch {
	case idx.Type != "custom":
		return nil, badArchive("is a backup of %s, not of a custom volume", orWord(idx.Type, "an instance"))
	case idx.Optimized:
		return nil, badArchive("is an optimized (pool-specific) backup, which the daemon does not read: export it as a plain tarball")
	case idx.Config.Volume == nil:
		return nil, badArchive("has no volume in its index")
	}
	v := idx.Config.Volume
	if v.Type != "custom" && v.Type != "" || v.ContentType != "filesystem" && v.ContentType != "" {
		return nil, badArchive("is a backup of a %s volume with content %s; only a custom filesystem volume is taken", orWord(v.Type, "custom"), orWord(v.ContentType, "filesystem"))
	}
	if v.Config["user.wei.managed"] != "true" {
		return nil, badArchive("is not an export made by wei: the volume has no user.wei.managed label (a backup of an Incus volume that wei did not make is not taken)")
	}
	if !api.ValidName(v.Config["user.wei.volume"]) {
		return nil, badArchive("does not say which volume it was (user.wei.volume is %q)", clip(v.Config["user.wei.volume"]))
	}
	info.Name = v.Config["user.wei.volume"]
	if err := volumeConfigOK("the volume", v.Config); err != nil {
		return nil, err
	}
	if s := v.Config["size"]; s != "" {
		info.Size, _ = parseSize(s)
	}
	if len(idx.Config.VolumeSnapshots) > api.MaxVolumeSnapshots || len(idx.Snapshots) > api.MaxVolumeSnapshots {
		return nil, badArchive("has more than %d snapshots, the most a volume has", api.MaxVolumeSnapshots)
	}
	listed := map[string]bool{}
	for _, sn := range idx.Config.VolumeSnapshots {
		if !api.ValidName(sn.Name) {
			return nil, badArchive("has a snapshot named %q, which is not a valid snapshot name", clip(sn.Name))
		}
		if listed[sn.Name] {
			return nil, badArchive("has the snapshot %q twice", sn.Name)
		}
		listed[sn.Name] = true
		if err := volumeConfigOK("snapshot "+sn.Name, sn.Config); err != nil {
			return nil, err
		}
		info.Snapshots = append(info.Snapshots, sn.Name)
	}
	for _, n := range idx.Snapshots {
		if !listed[n] {
			return nil, badArchive("lists the snapshot %q in its index and carries no description of it", clip(n))
		}
	}
	for n := range snapSeen {
		if !listed[n] {
			return nil, badArchive("has files of a snapshot, %q, that its index does not list", clip(n))
		}
	}
	slices.Sort(info.Snapshots)
	return info, nil
}

func clip(s string) string {
	if len(s) > 80 {
		return strings.ToValidUTF8(s[:80], "") + "..."
	}
	return strings.ToValidUTF8(s, "?")
}

func orWord(s, def string) string {
	if s == "" {
		return def
	}
	return clip(s)
}

func typeName(t byte) string {
	switch t {
	case tar.TypeChar:
		return "character device"
	case tar.TypeBlock:
		return "block device"
	case tar.TypeFifo:
		return "named pipe"
	}
	return fmt.Sprintf("special entry (type %q)", string(t))
}

// spool copies an archive into a private file under dir, refusing one over limit bytes. The caller closes it and removes it.
func spool(dir string, r io.Reader, limit int64) (*os.File, int64, error) {
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, 0, err
	}
	f, err := os.CreateTemp(dir, "import-*")
	if err != nil {
		return nil, 0, err
	}
	drop := func(err error) (*os.File, int64, error) {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, 0, err
	}
	n, err := io.Copy(f, io.LimitReader(r, limit+1))
	if err != nil {
		return drop(err)
	}
	if n > limit {
		return drop(ErrTooLarge)
	}
	if n == 0 {
		return drop(badArchive("is empty (nothing was sent)"))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return drop(err)
	}
	return f, n, nil
}
