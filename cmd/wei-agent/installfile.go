package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Replacing the agent's file while it runs.
//
// Windows lets a running program's file be renamed but not overwritten or
// deleted. So the installed file is renamed aside (to a name ending in
// ".old-<n>"), the new one takes its name, and the service is restarted onto
// it. The old files are deleted when nothing runs from them any more, at the
// next install or start of the agent. The code has no build tag so that its
// steps are tested everywhere.

const oldMarker = ".old-"

// placeExe puts the file src at dst. If dst exists it is renamed aside first,
// and if the rename fails the install fails with dst untouched. A src in the
// folder of dst (the supervisor uploads it there) is moved; any other is
// copied. The returned name is where the old file went, or "".
func placeExe(src, dst string, n int) (aside string, err error) {
	if src == dst {
		return "", nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	if _, err := os.Stat(dst); err == nil {
		aside = fmt.Sprintf("%s%s%d", dst, oldMarker, n)
		_ = os.Remove(aside)
		if err := os.Rename(dst, aside); err != nil {
			return "", fmt.Errorf("move the running agent aside: %w", err)
		}
	}
	fail := func(err error) (string, error) {
		if aside != "" {
			_ = os.Rename(aside, dst) // put it back: no agent at all is worse
		}
		return "", err
	}
	if filepath.Dir(src) == filepath.Dir(dst) {
		if err := os.Rename(src, dst); err != nil {
			return fail(err)
		}
		return aside, nil
	}
	if err := copyExe(src, dst); err != nil {
		return fail(err)
	}
	return aside, nil
}

// removeOld deletes the files placeExe moved aside, those that nothing runs
// from any more. Failures are ignored: the file is in use and goes next time.
func removeOld(dst string) int {
	ents, err := os.ReadDir(filepath.Dir(dst))
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), filepath.Base(dst)+oldMarker) {
			if os.Remove(filepath.Join(filepath.Dir(dst), e.Name())) == nil {
				n++
			}
		}
	}
	return n
}

func copyExe(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
