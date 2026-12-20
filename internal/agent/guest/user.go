//go:build !windows

package guest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

const (
	keysBegin = "# BEGIN wei managed keys"
	keysEnd   = "# END wei managed keys"
	// The markers the block had before the product was called wei: a block with them is replaced like ours.
	legacyKeysBegin = "# BEGIN incus-provision managed keys"
	legacyKeysEnd   = "# END incus-provision managed keys"
)

var keyTypeRe = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ssh-dss|ecdsa-sha2-nistp(256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com) [A-Za-z0-9+/=]+( [^\x00-\x1f\x7f]*)?$`)

// ValidateUserRequest checks and normalises a request.
func ValidateUserRequest(r *api.UserRequest) error {
	if !api.ValidUserName(r.Name) {
		return badf("invalid user name %q", r.Name)
	}
	if r.UID != nil && (*r.UID < 0 || *r.UID > 1<<31-2) {
		return badf("uid out of range")
	}
	if r.GID != nil && (*r.GID < 0 || *r.GID > 1<<31-2) {
		return badf("gid out of range")
	}
	if r.Home != "" {
		if !path.IsAbs(r.Home) || path.Clean(r.Home) != r.Home || r.Home == "/" || strings.ContainsAny(r.Home, ":\n\x00") {
			return badf("home must be a clean absolute path other than /")
		}
	}
	if r.Shell != "" && (!path.IsAbs(r.Shell) || strings.ContainsAny(r.Shell, ":\n\x00")) {
		return badf("shell must be an absolute path")
	}
	if len(r.AuthorizedKeys) > 64 {
		return badf("too many authorized keys")
	}
	seen := map[string]bool{}
	var keys []string
	for _, k := range r.AuthorizedKeys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		// Plain keys only: options such as command= or from= would change what
		// a login may do, and the supervisor never needs them.
		if len(k) > 16<<10 || !keyTypeRe.MatchString(k) {
			return badf("authorized_keys entries must be single-line public keys without options")
		}
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	r.AuthorizedKeys = keys
	return nil
}

func (s *Server) putUser(ctx context.Context, req api.UserRequest) (*api.UserStatus, error) {
	if err := ValidateUserRequest(&req); err != nil {
		return nil, err
	}
	if os.Geteuid() != 0 {
		return nil, badf("managing users requires the agent to run as root")
	}
	s.userMu.Lock()
	defer s.userMu.Unlock()

	st := &api.UserStatus{Name: req.Name}
	u, err := user.Lookup(req.Name)
	var unknown user.UnknownUserError
	switch {
	case err == nil:
		uid, _ := strconv.Atoi(u.Uid)
		gid, _ := strconv.Atoi(u.Gid)
		if req.UID != nil && *req.UID != uid {
			return nil, errState{fmt.Sprintf("user %s exists with uid %d, not %d", req.Name, uid, *req.UID)}
		}
		if req.GID != nil && *req.GID != gid {
			return nil, errState{fmt.Sprintf("user %s exists with gid %d, not %d", req.Name, gid, *req.GID)}
		}
	case errors.As(err, &unknown):
		if req.TakeIDs && (req.UID != nil || req.GID != nil) {
			st.Notes = systemIDDB().claimIDs(&req)
		}
		if err := createUser(ctx, &req); err != nil {
			return nil, err
		}
		st.Created = true
		if u, err = user.Lookup(req.Name); err != nil {
			return nil, fmt.Errorf("user %s missing after creation: %w", req.Name, err)
		}
		if err := unlockShadow(ctx, req.Name); err != nil {
			st.Warnings = append(st.Warnings, "unlocking the new account failed (key logins may be refused): "+err.Error())
		}
	default:
		return nil, err
	}
	st.UID, _ = strconv.Atoi(u.Uid)
	st.GID, _ = strconv.Atoi(u.Gid)
	st.Home = u.HomeDir
	st.Shell = userShell(req.Name)

	if err := ensureHome(st); err != nil {
		return nil, err
	}
	if len(req.AuthorizedKeys) > 0 || st.Created || req.SSH {
		changed, err := installKeys(st, req.AuthorizedKeys)
		_ = changed
		if err != nil {
			return nil, fmt.Errorf("authorized_keys: %w", err)
		}
	}
	st.Sudo = s.configureSudo(ctx, req.Name, req.Sudo)
	if req.SSH {
		st.SSH = manageSSH(ctx, true)
	} else {
		st.SSH = manageSSH(ctx, false)
	}
	return st, nil
}

func createUser(ctx context.Context, req *api.UserRequest) error {
	shell := req.Shell
	if shell == "" {
		shell = "/bin/sh"
		if _, err := os.Stat("/bin/bash"); err == nil {
			shell = "/bin/bash"
		}
	}
	home := req.Home
	if home == "" {
		home = "/home/" + req.Name
	}
	if err := os.MkdirAll(filepath.Dir(home), 0o755); err != nil {
		return err
	}
	_, gerr := user.LookupGroup(req.Name)
	groupExists := gerr == nil
	if haveTool("useradd") {
		args := []string{"-m", "-d", home, "-s", shell}
		if req.UID != nil {
			args = append(args, "-u", strconv.Itoa(*req.UID))
		}
		switch {
		case req.GID != nil:
			g, err := user.LookupGroupId(strconv.Itoa(*req.GID))
			if err != nil {
				if groupExists {
					return errState{fmt.Sprintf("group %s exists with a different gid than %d", req.Name, *req.GID)}
				}
				if _, err := runCmd(ctx, 30*time.Second, "groupadd", "-g", strconv.Itoa(*req.GID), req.Name); err != nil {
					return err
				}
				g, _ = user.LookupGroupId(strconv.Itoa(*req.GID))
			}
			args = append(args, "-g", strconv.Itoa(*req.GID))
			_ = g
		case groupExists:
			args = append(args, "-g", req.Name)
		default:
			args = append(args, "-U")
		}
		_, err := runCmd(ctx, 60*time.Second, "useradd", append(args, req.Name)...)
		return err
	}
	if haveTool("adduser") {
		// BusyBox adduser (Alpine). -D leaves the password unset.
		args := []string{"-D", "-h", home, "-s", shell}
		if req.UID != nil {
			args = append(args, "-u", strconv.Itoa(*req.UID))
		}
		if req.GID != nil {
			if _, err := user.LookupGroupId(strconv.Itoa(*req.GID)); err != nil {
				if groupExists {
					return errState{fmt.Sprintf("group %s exists with a different gid than %d", req.Name, *req.GID)}
				}
				if _, err := runCmd(ctx, 30*time.Second, "addgroup", "-g", strconv.Itoa(*req.GID), req.Name); err != nil {
					return err
				}
			}
			g, _ := user.LookupGroupId(strconv.Itoa(*req.GID))
			args = append(args, "-G", g.Name)
		} else if groupExists {
			args = append(args, "-G", req.Name)
		}
		_, err := runCmd(ctx, 60*time.Second, "adduser", append(args, req.Name)...)
		return err
	}
	return errors.New("neither useradd nor adduser is installed; cannot create the user")
}

// unlockShadow turns a locked "!" password into "*" for a newly created
// account. Both forbid password logins, but sshd without PAM (Alpine) also
// refuses key logins for an account that is locked.
//
// usermod does this under the shadow lock, so it cannot race with passwd or a
// package script; the direct rewrite is only for systems without usermod.
func unlockShadow(ctx context.Context, name string) error {
	usermod, _ := lookTool("usermod")
	return unlockShadowWith(name, "/etc/shadow", usermod, func(args ...string) error {
		_, err := runCmd(ctx, 30*time.Second, usermod, args...)
		return err
	})
}

func unlockShadowWith(name, shadow, usermod string, runUsermod func(args ...string) error) error {
	b, err := os.ReadFile(shadow)
	if err != nil {
		return nil // no shadow file, nothing is locked
	}
	locked := false
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.SplitN(l, ":", 3)
		if len(f) == 3 && f[0] == name && (f[1] == "!" || f[1] == "!!") {
			locked = true
		}
	}
	if !locked {
		return nil
	}
	if usermod != "" {
		return runUsermod("-p", "*", name)
	}
	st, err := os.Stat(shadow)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	for i, l := range lines {
		f := strings.SplitN(l, ":", 3)
		if len(f) == 3 && f[0] == name && (f[1] == "!" || f[1] == "!!") {
			lines[i] = f[0] + ":*:" + f[2]
		}
	}
	return writeFileAtomic(shadow, []byte(strings.Join(lines, "\n")), st.Mode().Perm())
}

// ensureHome makes sure the home directory exists, belongs to the user and is
// not writable by others, which sshd's StrictModes would otherwise reject.
func ensureHome(st *api.UserStatus) error {
	fi, err := os.Lstat(st.Home)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(st.Home, 0o750); err != nil {
			return err
		}
		return os.Chown(st.Home, st.UID, st.GID)
	case err != nil:
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		// A symlinked home is the administrator's decision, but only follow
		// it when it resolves to a directory the user owns.
		fi, err = os.Stat(st.Home)
		if err != nil {
			return err
		}
	}
	if !fi.IsDir() {
		return fmt.Errorf("home %s is not a directory", st.Home)
	}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok && int(sys.Uid) == st.UID && fi.Mode().Perm()&0o022 != 0 {
		return os.Chmod(st.Home, fi.Mode().Perm()&^0o022)
	}
	return nil
}

// installKeys replaces the managed block in ~/.ssh/authorized_keys. Everything
// is done through os.Root so a symlink the user planted cannot redirect a
// root-owned write to another file.
func installKeys(st *api.UserStatus, keys []string) (bool, error) {
	root, err := os.OpenRoot(st.Home)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()

	if fi, err := root.Lstat(".ssh"); err == nil {
		if !fi.IsDir() {
			return false, errors.New(".ssh is not a plain directory (symlinks are not followed)")
		}
	} else if errors.Is(err, fs.ErrNotExist) {
		if len(keys) == 0 {
			return false, nil
		}
		if err := root.Mkdir(".ssh", 0o700); err != nil {
			return false, err
		}
	} else {
		return false, err
	}
	if err := root.Chmod(".ssh", 0o700); err != nil {
		return false, err
	}
	if err := root.Lchown(".ssh", st.UID, st.GID); err != nil {
		return false, err
	}

	const name = ".ssh/authorized_keys"
	var cur []byte
	if fi, err := root.Lstat(name); err == nil {
		if !fi.Mode().IsRegular() {
			return false, errors.New("authorized_keys is not a regular file (symlinks are not followed)")
		}
		cur, err = root.ReadFile(name)
		if err != nil {
			return false, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	next := MergeKeys(string(cur), keys)
	if next == string(cur) {
		// Content is right; modes may still be wrong after manual edits.
		if len(cur) > 0 {
			_ = root.Chmod(name, 0o600)
			_ = root.Lchown(name, st.UID, st.GID)
		}
		return false, nil
	}
	tmp := ".ssh/.authorized_keys.wei.tmp"
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			_ = root.Remove(tmp)
		}
	}()
	if _, err := f.WriteString(next); err != nil {
		return false, err
	}
	if err := f.Chown(st.UID, st.GID); err != nil {
		return false, err
	}
	if err := f.Sync(); err != nil {
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	if err := root.Rename(tmp, name); err != nil {
		return false, err
	}
	ok = true
	return true, nil
}

// MergeKeys returns authorized_keys content with the managed block set to
// keys (or removed when there are none) and everything else untouched.
func MergeKeys(existing string, keys []string) string {
	var out []string
	lines := strings.Split(existing, "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	for i := 0; i < len(lines); i++ {
		first := strings.TrimSpace(lines[i])
		if first != keysBegin && first != legacyKeysBegin {
			out = append(out, lines[i])
			continue
		}
		end := -1
		for j := i + 1; j < len(lines); j++ {
			if last := strings.TrimSpace(lines[j]); (first == keysBegin && last == keysEnd) || (first == legacyKeysBegin && last == legacyKeysEnd) {
				end = j
				break
			}
		}
		if end < 0 {
			continue // unterminated: drop the marker only, keep the keys below as the user's
		}
		i = end
	}
	if len(keys) > 0 {
		out = append(out, keysBegin)
		out = append(out, keys...)
		out = append(out, keysEnd)
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\n") + "\n"
}

// ---- sudo ----

const sudoersDir = "/etc/sudoers.d"

func (s *Server) configureSudo(ctx context.Context, name string, want bool) api.SudoState {
	var st api.SudoState
	_, serr := lookTool("sudo")
	_, verr := lookTool("visudo")
	st.Available = serr == nil && verr == nil
	file := filepath.Join(sudoersDir, "90-wei-"+name)
	// The drop-in of before the product was called wei is replaced by this one, or removed with it.
	defer os.Remove(filepath.Join(sudoersDir, "90-incus-provision-"+name))
	if !want {
		if err := os.Remove(file); err == nil {
			st.Detail = "removed sudoers drop-in"
		}
		return st
	}
	if serr != nil {
		st.Detail = "sudo is not installed; privileged jobs run as root through the agent"
		return st
	}
	if verr != nil {
		st.Detail = "visudo is not installed, so the sudoers drop-in cannot be validated and was not written"
		return st
	}
	content := name + " ALL=(ALL) NOPASSWD:ALL\n"
	if b, err := os.ReadFile(file); err == nil && string(b) == content {
		if fi, err := os.Stat(file); err == nil && fi.Mode().Perm() == 0o440 {
			st.Configured = true
			st.Detail = sudoIncludeNote()
			return st
		}
	}
	if err := os.MkdirAll(sudoersDir, 0o750); err != nil {
		st.Detail = err.Error()
		return st
	}
	// A dot in the name makes sudo ignore the file, so the candidate is
	// invisible to it until validated and renamed.
	tmp := filepath.Join(sudoersDir, ".wei-"+name+".tmp")
	if err := os.WriteFile(tmp, []byte(content), 0o440); err != nil {
		st.Detail = err.Error()
		return st
	}
	defer os.Remove(tmp)
	if err := os.Chmod(tmp, 0o440); err != nil {
		st.Detail = err.Error()
		return st
	}
	if out, err := runCmd(ctx, 15*time.Second, "visudo", "-c", "-f", tmp); err != nil {
		st.Detail = "sudoers drop-in failed validation: " + out
		return st
	}
	if err := os.Rename(tmp, file); err != nil {
		st.Detail = err.Error()
		return st
	}
	st.Configured = true
	st.Detail = sudoIncludeNote()
	return st
}

// sudoIncludeNote warns when /etc/sudoers never reads the drop-in directory.
func sudoIncludeNote() string {
	b, err := os.ReadFile("/etc/sudoers")
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "#"))
		if strings.HasPrefix(l, "includedir /etc/sudoers.d") || strings.HasPrefix(l, "@includedir /etc/sudoers.d") {
			// "#includedir" is a directive, not a comment, so a leading # is fine;
			// "# includedir" with a space is not accepted by sudo but is rare.
			return ""
		}
	}
	return "/etc/sudoers does not include /etc/sudoers.d, so the drop-in has no effect"
}
