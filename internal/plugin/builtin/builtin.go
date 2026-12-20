// Package builtin is the set of first-party plugins that ship with the daemon: their manifests (compiled in), and their images, which it
// generates in memory from the one static program cmd/wei-plugin that the Makefile builds into bin/ (make plugins).
//
// An image is a unified tarball (metadata.yaml and a rootfs/) that holds only that program twice (as /sbin/init and as the plugin), the
// accounts the agent needs to name a user, and the folders a container needs. The same binary makes the same tarball, byte for byte, so its
// digest is stable and an image that was imported before is found again by its alias.
package builtin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/certs"
	"github.com/moriyoshi/wei/internal/plugin/gossip"
	"github.com/moriyoshi/wei/internal/plugin/jobs"
	"github.com/moriyoshi/wei/internal/plugin/logsplugin"
)

// FileName is the program's name in bin/.
const FileName = "wei-plugin"

// ErrMissing is what an image says when the program was not built into this binary.
var ErrMissing = errors.New("the plugin program is not embedded in this build: build cmd/wei-plugin into internal/plugin/builtin/bin first (make plugins)")

// Binary returns the embedded program.
func Binary() ([]byte, error) {
	b, err := files.ReadFile(embedDir + "/" + FileName)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrMissing
		}
		return nil, err
	}
	if len(b) == 0 {
		return nil, ErrMissing
	}
	return b, nil
}

// Registry returns the plugins that ship with this daemon.
func Registry() (*plugin.Registry, error) {
	logs := logsplugin.Plugin(nil, nil)
	ps := []*plugin.Plugin{certs.Plugin(imageOf(certs.Name)), gossip.Plugin(nil, nil), logs, jobs.Plugin(imageOf(jobs.Name))}
	for _, n := range extraNames() {
		ps = append(ps, extraPlugin(n, imageOf(n)))
	}
	for _, p := range ps {
		p.Program, p.Recipe = program, recipeFor(runtime.GOARCH)
	}
	// The logs plugin's program is IMBH's, a glibc program that the package wei installs beside the daemon: not the static one of the other plugins.
	logs.Program, logs.ProgramDigest = logsProgram, LogsProgramDigest
	return plugin.NewRegistry(ps...)
}

// program is the program that a box image's plugin has pushed into its container: the one static program of the images, which does what its own
// name says (cmd/wei-plugin).
func program() ([]byte, string, error) {
	b, err := Binary()
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:]), nil
}

// ProgramBytes is program without the digest: what a third-party package's image is given as its init and its shim.
func ProgramBytes() ([]byte, error) { b, _, err := program(); return b, err }

// FakeProgramBytes is a stand-in for the fake engine, which builds no container: the image of a package is rewritten (and refused if it is
// hostile) all the same, with these bytes in the place of the program.
func FakeProgramBytes() ([]byte, error) { return []byte("fake program of the plugins"), nil }

// recipeFor says the recipe hash of the built-in catalogue's entry that is the image of a plugin, for an architecture: it is what the manifest of a
// box image pins (the hash covers it) and what the daemon builds the box from. An entry the catalogue lacks, one that is the image of another
// plugin, or one that is not built for the architecture is an error.
func recipeFor(arch string) func(plugin, entry string) (string, error) {
	return func(plugin, entry string) (string, error) {
		en, ok := catalog.Builtin().Get(entry)
		if !ok {
			return "", fmt.Errorf("the built-in catalogue has no entry %q", entry)
		}
		if en.PluginImage != plugin {
			return "", fmt.Errorf("the catalogue entry %s is not the image of the plugin %s (its plugin_image is %q)", entry, plugin, en.PluginImage)
		}
		plan, err := en.Plan("", "", arch)
		if err != nil {
			return "", err
		}
		return plan.RecipeHash, nil
	}
}

var (
	mu    sync.Mutex
	cache = map[string]built{}
)

type built struct {
	tar    []byte
	digest string
}

func imageOf(name string) func() ([]byte, string, error) {
	return func() ([]byte, string, error) {
		mu.Lock()
		defer mu.Unlock()
		if b, ok := cache[name]; ok {
			return b.tar, b.digest, nil
		}
		bin, err := Binary()
		if err != nil {
			return nil, "", err
		}
		t, err := Image(name, bin)
		if err != nil {
			return nil, "", err
		}
		sum := sha256.Sum256(t)
		cache[name] = built{t, hex.EncodeToString(sum[:])}
		return t, cache[name].digest, nil
	}
}

// epoch is the time of every file of an image: a fixed one, so that the same program is the same image.
var epoch = time.Unix(1767225600, 0).UTC()

// Image builds the unified tarball of a plugin's image from the program.
func Image(name string, program []byte) ([]byte, error) {
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	zw.ModTime = time.Time{}
	tw := tar.NewWriter(zw)
	add := func(path string, mode int64, body []byte, dir bool) error {
		h := &tar.Header{Name: path, Mode: mode, ModTime: epoch, Uname: "root", Gname: "root", Format: tar.FormatPAX}
		if dir {
			h.Typeflag = tar.TypeDir
			h.Name += "/"
		} else {
			h.Typeflag = tar.TypeReg
			h.Size = int64(len(body))
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if !dir {
			_, err := tw.Write(body)
			return err
		}
		return nil
	}
	meta := fmt.Sprintf("architecture: x86_64\ncreation_date: %d\nproperties:\n  description: wei plugin %s\n  os: wei-plugin\n  release: %s\n", epoch.Unix(), name, name)
	steps := []struct {
		path string
		mode int64
		body []byte
		dir  bool
	}{
		{"metadata.yaml", 0o644, []byte(meta), false},
		{"rootfs", 0o755, nil, true},
		{"rootfs/dev", 0o755, nil, true},
		{"rootfs/proc", 0o555, nil, true},
		{"rootfs/sys", 0o555, nil, true},
		{"rootfs/run", 0o755, nil, true},
		{"rootfs/tmp", 0o1777, nil, true},
		{"rootfs/etc", 0o755, nil, true},
		{"rootfs/etc/passwd", 0o644, []byte("root:x:0:0:root:/root:/sbin/nologin\n"), false},
		{"rootfs/etc/group", 0o644, []byte("root:x:0:\n"), false},
		{"rootfs/root", 0o700, nil, true},
		{"rootfs/sbin", 0o755, nil, true},
		{"rootfs/sbin/init", 0o755, program, false},
		{"rootfs/usr", 0o755, nil, true},
		{"rootfs/usr/lib", 0o755, nil, true},
		{"rootfs/usr/lib/wei-plugin", 0o755, nil, true},
		{"rootfs/usr/lib/wei-plugin/" + name, 0o755, program, false},
		{"rootfs/var", 0o755, nil, true},
		{"rootfs/var/lib", 0o755, nil, true},
		{"rootfs/var/lib/wei-plugin", 0o755, nil, true},
	}
	for _, s := range steps {
		if err := add(s.path, s.mode, s.body, s.dir); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return gz.Bytes(), nil
}

// FakeRegistry returns the plugins with an image that is only a name: the fake engine runs a plugin's code in the daemon's process and
// builds no container, so a daemon that is made without the program (make daemon-fake) still has plugins that can be enabled.
func FakeRegistry() (*plugin.Registry, error) {
	fake := func(name string) func() ([]byte, string, error) {
		return func() ([]byte, string, error) {
			b := []byte("fake image of the plugin " + name)
			sum := sha256.Sum256(b)
			return b, hex.EncodeToString(sum[:]), nil
		}
	}
	ps := []*plugin.Plugin{certs.Plugin(fake(certs.Name)), gossip.Plugin(nil, nil), logsplugin.Plugin(nil, nil), jobs.Plugin(fake(jobs.Name))}
	for _, n := range extraNames() {
		ps = append(ps, extraPlugin(n, fake(n)))
	}
	for _, p := range ps {
		p.Program = func() ([]byte, string, error) {
			b := []byte("fake program of the plugins")
			sum := sha256.Sum256(b)
			return b, hex.EncodeToString(sum[:]), nil
		}
		p.Recipe = recipeFor("amd64")
	}
	return plugin.NewRegistry(ps...)
}
