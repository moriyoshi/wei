//go:build !windows

package guest

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func init() { extraCapabilities = append(extraCapabilities, api.CapEgressCA, api.CapEgressEnvCA) }

// caFamily is one way a Linux distribution takes extra CA certificates: a directory of anchors, and the program that rebuilds the
// system's bundles from them.
type caFamily struct {
	dir  string
	ext  string
	cmd  string
	args []string
	who  string
}

var caFamilies = []caFamily{
	{"/usr/local/share/ca-certificates", ".crt", "update-ca-certificates", nil, "Debian, Ubuntu, Alpine"},
	{"/etc/pki/ca-trust/source/anchors", ".pem", "update-ca-trust", []string{"extract"}, "Fedora, RHEL"},
	{"/etc/ca-certificates/trust-source/anchors", ".crt", "update-ca-trust", []string{"extract"}, "Arch"},
	{"/etc/pki/trust/anchors", ".pem", "update-ca-certificates", nil, "SUSE"},
}

// unixCAStore writes the certificate where the system's tool reads extra authorities, then runs that tool. It writes one file of its own for each CA
// (`wei-egress-<tag>` for the inspection CA, `wei-env-<tag>` for the environment CA) and removes only files of those names.
type unixCAStore struct {
	root string // "" for the real system (tests give a directory)
	run  func(name string, args ...string) (string, error)
	have func(name string) bool
}

func newCAStore(root string) caStore {
	if root != "" {
		// Tests: files under a directory, and the commands that would have run are written to a log in it.
		return &unixCAStore{root: root, have: func(string) bool { return true }, run: func(name string, args ...string) (string, error) {
			f, err := os.OpenFile(filepath.Join(root, "wei-ca-commands.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			if err != nil {
				return "", err
			}
			defer f.Close()
			_, err = fmt.Fprintln(f, strings.TrimSpace(name+" "+strings.Join(args, " ")))
			return "", err
		}}
	}
	return &unixCAStore{have: haveTool, run: func(name string, args ...string) (string, error) {
		return runCmd(context.Background(), 2*time.Minute, name, args...)
	}}
}

func (u *unixCAStore) p(path string) string { return filepath.Join(u.root, path) }

// family chooses the system's way: the one whose directory is there and whose program exists, else the first whose program exists.
func (u *unixCAStore) family() (caFamily, error) {
	for _, f := range caFamilies {
		if dirExists(u.p(f.dir)) && u.have(f.cmd) {
			return f, nil
		}
	}
	for _, f := range caFamilies {
		if u.have(f.cmd) {
			return f, nil
		}
	}
	return caFamily{}, errCANoStore{"this machine has neither update-ca-certificates nor update-ca-trust: the agent can't add a CA to its trust store (install the ca-certificates package in the machine)"}
}

func (u *unixCAStore) Install(name string, cert *x509.Certificate, certPEM []byte) ([]string, []string, error) {
	f, err := u.family()
	if err != nil {
		return nil, nil, err
	}
	path := u.p(filepath.Join(f.dir, name+f.ext))
	cur, rerr := os.ReadFile(path)
	changed := rerr != nil || !bytes.Equal(cur, certPEM)
	if changed {
		if rerr == nil && !bytes.Contains(cur, []byte("BEGIN CERTIFICATE")) {
			return nil, nil, fmt.Errorf("%s exists and is not a certificate: left as it is", path)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, nil, err
		}
		if err := writeFileAtomic(path, certPEM, 0o644); err != nil {
			return nil, nil, err
		}
		if out, err := u.run(f.cmd, f.args...); err != nil {
			_ = os.Remove(path)
			return nil, nil, fmt.Errorf("%s: %v: %s", f.cmd, err, lastLines(out, 3))
		}
	}
	return []string{f.dir + " (" + f.cmd + ")"}, nil, nil
}

func (u *unixCAStore) Remove(name string, cert *x509.Certificate) error {
	ranFor := map[string]caFamily{}
	var errs []error
	for _, f := range caFamilies {
		var paths []string
		if strings.Contains(name, "*") {
			paths, _ = filepath.Glob(u.p(filepath.Join(f.dir, name+f.ext)))
		} else {
			paths = []string{u.p(filepath.Join(f.dir, name+f.ext))}
		}
		for _, p := range paths {
			if err := os.Remove(p); err == nil {
				ranFor[f.cmd+" "+strings.Join(f.args, " ")] = f
			} else if !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	for _, f := range ranFor {
		if !u.have(f.cmd) {
			continue
		}
		if out, err := u.run(f.cmd, f.args...); err != nil {
			errs = append(errs, fmt.Errorf("%s: %v: %s", f.cmd, err, lastLines(out, 3)))
		}
	}
	return errors.Join(errs...)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}

// RemoveEgressCA is for the Windows uninstaller; elsewhere the agent's package takes the CAs out with `DELETE /v1/egress/ca` and `/v1/egress/env-ca`.
func RemoveEgressCA(stateDir string) error {
	insp, env := newEgressCAManagers(stateDir, nil, newCAStore(""))
	_, e1 := insp.remove()
	_, e2 := env.remove()
	return errors.Join(e1, e2)
}
