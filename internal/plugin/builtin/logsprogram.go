package builtin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// LogsProgramPath is where the package wei puts the store program of the logs plugin (wei-logd: IMBH in Rust, linked into a Go program, glibc). It is not
// embedded in the daemon: it is 82 MB and needs the C library, which the plugin's box has and the daemon's own file does not. A daemon that runs from a
// build tree finds `wei-logd` beside its own executable instead.
var LogsProgramPath = "/usr/libexec/wei/wei-logd"

// ErrNoLogsProgram is what the plugin says when this computer has no store program.
var ErrNoLogsProgram = errors.New("this install has no store program for the logs plugin (wei-logd, which the package wei installs; its native database is built for amd64 only, so an arm64 computer keeps no logs yet)")

var logsMu sync.Mutex
var logsCache struct {
	path   string
	size   int64
	mtime  time.Time
	digest string
}

func logsProgramFile() (string, error) {
	if runtime.GOARCH != "amd64" {
		return "", ErrNoLogsProgram
	}
	cands := []string{LogsProgramPath}
	if exe, err := os.Executable(); err == nil {
		cands = append(cands, filepath.Join(filepath.Dir(exe), "wei-logd"))
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
			return c, nil
		}
	}
	return "", ErrNoLogsProgram
}

// LogsProgramDigest is the SHA-256 of the store program, read from the file in blocks (the file is not held in memory for the digest of the manifest), and
// kept until the file changes.
func LogsProgramDigest() (string, error) {
	path, err := logsProgramFile()
	if err != nil {
		return "", err
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", ErrNoLogsProgram
	}
	logsMu.Lock()
	defer logsMu.Unlock()
	if logsCache.path == path && logsCache.size == st.Size() && logsCache.mtime.Equal(st.ModTime()) {
		return logsCache.digest, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("the store program: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("the store program: %w", err)
	}
	d := hex.EncodeToString(h.Sum(nil))
	logsCache.path, logsCache.size, logsCache.mtime, logsCache.digest = path, st.Size(), st.ModTime(), d
	return d, nil
}

// logsProgram is the program that the logs plugin has pushed into its container: the file, and its digest.
func logsProgram() ([]byte, string, error) {
	path, err := logsProgramFile()
	if err != nil {
		return nil, "", err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("the store program: %w", err)
	}
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:]), nil
}
