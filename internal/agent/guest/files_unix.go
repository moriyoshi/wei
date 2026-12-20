//go:build !windows

package guest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// destIsAbs reports whether a destination from the supervisor is absolute.
func destIsAbs(p string) bool { return strings.HasPrefix(p, "/") }

// destEndsInSep reports whether the destination names a directory by its
// trailing separator.
func destEndsInSep(p string) bool { return strings.HasSuffix(p, "/") }

// entryNameOK adds this system's rules to the portable checks of an archive
// entry name.
func entryNameOK(string) error { return nil }

// symlinksAllowed: archives may carry symlinks that stay inside the target.
const symlinksAllowed = true

// unpackAs runs Unpack with the identity of username, in a child process.
func (s *Server) unpackAs(username string, body io.Reader, q api.FilesQuery) (*api.FilesResult, error) {
	u, err := user.Lookup(username)
	if err != nil {
		return nil, bad("user %q does not exist", username)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if uid == os.Geteuid() {
		return Unpack(body, q, s.fileLimits())
	}
	if os.Geteuid() != 0 {
		return nil, fmt.Errorf("agent is not root and cannot write as %q", username)
	}
	cred := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	if ids, err := u.GroupIds(); err == nil {
		for _, g := range ids {
			if n, err := strconv.Atoi(g); err == nil {
				cred.Groups = append(cred.Groups, uint32(n))
			}
		}
	}
	if len(cred.Groups) == 0 {
		cred.Groups = []uint32{uint32(gid)}
	}
	lim := s.fileLimits()
	args := []string{"unpack-files", "--dest", q.Dest, "--kind", q.Kind,
		"--max-bytes", strconv.FormatInt(lim.MaxBytes, 10), "--max-entries", strconv.Itoa(lim.MaxEntries)}
	if q.Contents {
		args = append(args, "--contents")
	}
	cmd := s.opts.SelfCmd(args...)
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=" + toolPath, "HOME=" + u.HomeDir, "USER=" + username}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	cmd.Stdin = body
	var out, errb limitedBuffer
	out.max, errb.max = 64<<10, 8<<10
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(errb.String())
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 2 {
			return nil, bad("%s", msg)
		}
		return nil, fmt.Errorf("unpack as %s: %v: %s", username, err, msg)
	}
	var res api.FilesResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		return nil, fmt.Errorf("unpack helper returned garbage: %v", err)
	}
	return &res, nil
}

// setFileUmask makes files the helper creates readable by others, as an
// ordinary user's would be.
func setFileUmask() { syscall.Umask(0o022) }
