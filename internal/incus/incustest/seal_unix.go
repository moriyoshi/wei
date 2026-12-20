//go:build !windows

package incustest

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	guestagent "github.com/moriyoshi/wei/internal/agent/guest"
	"github.com/moriyoshi/wei/internal/incus"
)

// sealMarker starts the program the fake provider hands out as the agent (provider.Binary): what runs when a test's daemon has an instance
// run it with the argument `seal`.
const sealMarker = "#!fake wei-agent"

// runSeal is `wei-agent seal` in a fake guest: the real guestagent.Seal over a folder made of the instance's files, and the folder read back, so
// what the fake instance holds afterwards is what the real command leaves (the test of the whole is the one in internal/agent/guest). It reports
// whether argv was that command.
func (f *Fake) runSeal(name string, spec incus.ExecSpec, io_ incus.ExecIO) (code int, ran bool) {
	if len(spec.Argv) != 2 || spec.Argv[1] != "seal" {
		return 0, false
	}
	f.mu.Lock()
	bin := f.files[name][spec.Argv[0]]
	f.mu.Unlock()
	if !strings.HasPrefix(string(bin), sealMarker) {
		return 127, true // a file that is not the agent
	}
	root, err := os.MkdirTemp("", "incustest-seal-")
	if err != nil {
		return 1, true
	}
	defer os.RemoveAll(root)
	f.mu.Lock()
	files := cloneFiles(f.files[name])
	f.mu.Unlock()
	for _, p := range sortedPaths(files) {
		if !filepath.IsAbs(p) || strings.HasPrefix(p, "/run/") {
			continue
		}
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return 1, true
		}
		if err := os.WriteFile(full, files[p], 0o600); err != nil {
			return 1, true
		}
	}
	out := io_.Stdout
	if out == nil {
		out = io.Discard
	}
	err = guestagent.Seal(guestagent.SealOptions{Root: root, Log: func(format string, a ...any) { fmt.Fprintf(out, format+"\n", a...) }})
	left := map[string][]byte{}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || !d.Type().IsRegular() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil || strings.HasPrefix(rel, "wei-ca-commands.log") {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr == nil {
			left["/"+filepath.ToSlash(rel)] = b
		}
		return nil
	})
	f.mu.Lock()
	for p := range f.files[name] {
		if strings.HasPrefix(p, "/run/") {
			left[p] = f.files[name][p]
		}
	}
	// The real command removes the program it runs from.
	delete(left, spec.Argv[0])
	f.files[name] = left
	f.mu.Unlock()
	if err != nil {
		if io_.Stderr != nil {
			fmt.Fprintln(io_.Stderr, "seal:", err)
		}
		return 1, true
	}
	return 0, true
}
