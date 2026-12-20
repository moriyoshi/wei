//go:build windows

package guest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func destIsAbs(p string) bool { return winAbsPath(p) }

func destEndsInSep(p string) bool { return len(p) > 0 && (p[len(p)-1] == '/' || p[len(p)-1] == '\\') }

func entryNameOK(name string) error { return winEntryNameOK(name) }

// symlinksAllowed is false: creating a symlink needs a privilege that
// archives from the supervisor have no business with, and the links would
// mean something else here.
const symlinksAllowed = false

// setFileUmask does nothing: Windows has no umask; new files take their
// folder's permissions.
func setFileUmask() {}

// unpackAs runs Unpack as username, in a child process that has that user's
// token (see token_windows.go), so that the system, not agent code, decides
// what the user may write. The agent itself is LocalSystem and writes
// anywhere, so an upload for the machine's user must not be done by it.
func (s *Server) unpackAs(username string, body io.Reader, q api.FilesQuery) (*api.FilesResult, error) {
	if !api.ValidWindowsUserName(username) {
		return nil, bad("user: %q is not a valid Windows account name", username)
	}
	if _, err := lookupUserSID(username); err != nil {
		return nil, bad("user %q does not exist", username)
	}
	id, err := openIdentity(username)
	if err != nil {
		return nil, err
	}
	defer id.Close()
	lim := s.fileLimits()
	args := []string{"unpack-files", "--dest", q.Dest, "--kind", q.Kind,
		"--max-bytes", strconv.FormatInt(lim.MaxBytes, 10), "--max-entries", strconv.Itoa(lim.MaxEntries)}
	if q.Contents {
		args = append(args, "--contents")
	}
	cmd := s.opts.SelfCmd(args...)
	cmd.Dir = id.Profile
	if cmd.Dir == "" {
		cmd.Dir = `C:\`
	}
	cmd.Env = id.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(id.Token), HideWindow: true}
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
