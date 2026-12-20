//go:build !windows

package guest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Seal is what `wei-agent seal` does: it takes out of a Linux machine what makes it *that* machine and not a box, so that an image made
// from it starts as a new machine (.agents/docs/design/box-from-environment.md). The daemon runs it, with its own build of the agent, in a
// temporary copy of the machine that has no network, and publishes the copy.
//
// It removes, and says what it removed:
//
//   - the agent's own state (jobs, network and link settings, the egress and resolver records, the records of the machine's certificates,
//     the marks of the lifecycle hooks, the plugin and gossip records, the OBI program): a new machine runs its first start again;
//   - the machine's certificates and keys that the agent made (the files of each record under StateDir/certs: cert.pem, key.pem, chain.pem,
//     fullchain.pem, root.pem);
//   - what the agent configured for the old environment: the proxy settings, the CA entries of the environment and of HTTPS inspection
//     (in the trust store and in the programs' own), the peers' lines of /etc/hosts, the resolver's pointing, the drop-ins that tell the boot
//     there is no network to wait for, the telemetry login script, and the managed block of authorized_keys;
//   - the SSH host keys, /etc/machine-id (emptied: systemd makes a new one at the next boot), /var/lib/dbus/machine-id (when it is a file),
//     the journal of the old machine id, systemd's random seed and host secret, the cloud-init instance data (so that its first boot runs
//     again; /var/lib/cloud/seed stays), and the state of a Tailscale the machine itself runs (its node key).
//
// What it leaves, on purpose: the agent's program and unit, the account of the SSH user and its sudoers drop-in (set up again when the machine
// starts), the box's own files (hooks, the application), the person's files and their Git remotes (a `gossip` remote of a working tree is
// the person's file; it names a zone that means nothing in another environment and `wei gossip` writes it again).
//
// Nothing here takes a path or a command from anywhere but this file and the agent's own records of what it wrote; a record that holds a
// path outside what it should is skipped, not followed.

// SealOptions says where Seal works and how.
type SealOptions struct {
	// Root is the file system's root ("" for the system itself; tests give a directory, and then no program is run).
	Root string
	// StateDir is the agent's state folder as the machine has it (api.StateDir by default), under Root.
	StateDir string
	// Stop stops the agent before its state is removed (the command's own: it has the service manager's words). Nil: nothing to stop.
	Stop func() error
	// Log gets one line for what was removed or could not be.
	Log func(format string, args ...any)
}

// Seal removes what the doc above lists. It goes on after a failure and returns them all together, so that one file that can't be removed
// does not leave the machine's keys in the image behind it.
func Seal(o SealOptions) error {
	s := &sealer{o: o}
	if s.o.StateDir == "" {
		s.o.StateDir = api.StateDir
	}
	if s.o.Log == nil {
		s.o.Log = func(string, ...any) {}
	}
	if o.Stop != nil {
		if err := o.Stop(); err != nil {
			// The agent keeps running and may write its state again: the sealed machine is not to be trusted to be clean.
			s.fail("stop the agent", err)
		}
	}
	s.certFiles()
	s.egressSettings()
	s.caEntries()
	s.hosts()
	s.resolver()
	s.dropIns()
	s.agentState()
	s.sshHostKeys()
	s.authorizedKeys()
	s.machineID()
	s.cloudInit()
	s.systemdSecrets()
	s.tailscale()
	if o.Root == "" {
		syncDisk()
	}
	return errors.Join(s.errs...)
}

// SealPaths is where the identity of a machine is, for the tests and the docs: a path of the system and what Seal does to it.
var SealPaths = []string{
	"/etc/machine-id", "/var/lib/dbus/machine-id", "/etc/ssh/ssh_host_*", "/var/lib/cloud/*", "/var/lib/tailscale/tailscaled.state",
	"/var/lib/systemd/random-seed", "/var/lib/systemd/credential.secret", api.StateDir,
}

type sealer struct {
	o    SealOptions
	errs []error
}

func (s *sealer) p(path string) string { return filepath.Join(s.o.Root, path) }

func (s *sealer) fail(what string, err error) {
	s.o.Log("seal: %s: %v", what, err)
	s.errs = append(s.errs, fmt.Errorf("%s: %w", what, err))
}

func (s *sealer) did(format string, args ...any) { s.o.Log("seal: "+format, args...) }

// remove removes a file or a folder (and what is in it) of the machine; one that is not there is no trouble.
func (s *sealer) remove(path string) bool {
	full := s.p(path)
	if _, err := os.Lstat(full); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.fail(path, err)
		}
		return false
	}
	if err := os.RemoveAll(full); err != nil {
		s.fail(path, err)
		return false
	}
	s.did("removed %s", path)
	return true
}

// removeGlob removes what a pattern (under Root) matches.
func (s *sealer) removeGlob(pattern string) {
	m, err := filepath.Glob(s.p(pattern))
	if err != nil {
		s.fail(pattern, err)
		return
	}
	for _, f := range m {
		rel, err := filepath.Rel(s.o.Root, f)
		if err != nil {
			continue
		}
		s.remove("/" + rel)
	}
}

// certFiles removes the files that the agent made for each of the machine's certificates, named by its records. The files' names are the
// agent's own (certFile and the like): a folder the record names keeps anything else that is in it.
func (s *sealer) certFiles() {
	recs, _ := filepath.Glob(filepath.Join(s.p(s.o.StateDir), api.CertsStateName, "*.json"))
	for _, f := range recs {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var rec certRecord
		if json.Unmarshal(b, &rec) != nil || !filepath.IsAbs(rec.Dir) || filepath.Clean(rec.Dir) == "/" {
			continue
		}
		dir := s.p(filepath.Clean(rec.Dir))
		for _, n := range []string{certFile, certKeyFile, certChainFile, certFullFile, certRootFile} {
			p := filepath.Join(dir, n)
			if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() {
				if err := os.Remove(p); err != nil {
					s.fail(p, err)
				} else {
					s.did("removed the certificate file %s", filepath.Join(rec.Dir, n))
				}
			}
		}
		_ = os.Remove(dir) // only when it is empty now
	}
}

// egressSettings takes out the proxy settings of the old environment (the agent's own, by their marker).
func (s *sealer) egressSettings() {
	u := &unixEgressSettings{root: s.o.Root, systemd: func() bool { return false }, systemctl: func(...string) {}}
	if err := u.Remove(); err != nil {
		s.fail("the proxy settings", err)
		return
	}
	s.did("the proxy settings are out")
}

// caEntries takes the CA of the environment and the CA of HTTPS inspection out of the trust store, and out of the stores of programs that have
// their own. Both kinds go, whatever their tag: the new machine's environment has its own.
func (s *sealer) caEntries() {
	st := newCAStore(s.o.Root)
	// The prefixes are the managers' own, so a CA of another name that they come to write is taken out too.
	inspection, environment := newEgressCAManagers(os.DevNull, nil, st)
	for _, prefix := range []string{inspection.prefix, environment.prefix} {
		if err := st.Remove(prefix+"*", nil); err != nil {
			s.fail("the CA entries "+prefix+"*", err)
		}
	}
	if u, ok := st.(*unixCAStore); ok {
		if err := u.Uncover(nil); err != nil {
			s.fail("the CA coverage", err)
		}
	}
	s.did("the CA entries are out")
}

// hosts takes the agent's lines (the peers', and the resolver's fallback) out of /etc/hosts.
func (s *sealer) hosts() {
	err := editBlock(s.p("/etc/hosts"), func(cur string) string {
		return UpdateResolverHostsBlock(UpdateHostsBlock(cur, nil), nil)
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.fail("/etc/hosts", err)
	}
}

// resolver puts the machine's own resolver configuration back, as the agent does when the machine leaves its environment. It needs the
// agent's record of what it changed (StateDir), so it comes before the state is removed. Only for the system itself: the manager's
// files are the system's.
func (s *sealer) resolver() {
	if s.o.Root != "" {
		return
	}
	lg := log.New(os.Stderr, "", 0)
	m := newResolverManager(s.o.StateDir, "/etc/hosts", lg)
	if !m.supported() {
		return
	}
	if _, err := m.remove(); err != nil {
		s.fail("the resolver", err)
		return
	}
	s.did("the resolver is back to the machine's own")
}

// dropIns removes the files the agent put under systemd and the login scripts: only those that carry its marker.
func (s *sealer) dropIns() {
	for _, u := range waitOnlineUnits {
		file := filepath.Join(s.p("/etc/systemd/system"), u+".d", isolatedDropIn)
		if b, err := os.ReadFile(file); err == nil && strings.HasPrefix(string(b), isolatedMarker) {
			if os.Remove(file) == nil {
				_ = os.Remove(filepath.Dir(file))
				s.did("removed %s", file)
			}
		}
	}
	path := s.p(otlpProfileFile)
	if b, err := os.ReadFile(path); err == nil && strings.Contains(string(b[:min(len(b), 512)]), otlpProfileMarker) {
		if os.Remove(path) == nil {
			s.did("removed %s", otlpProfileFile)
		}
	}
}

// agentState empties the agent's state folder (the folder stays, empty and private, as the agent makes it).
func (s *sealer) agentState() {
	dir := s.p(s.o.StateDir)
	ents, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.fail(s.o.StateDir, err)
		}
		return
	}
	n := 0
	for _, e := range ents {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			s.fail(filepath.Join(s.o.StateDir, e.Name()), err)
			continue
		}
		n++
	}
	_ = os.Chmod(dir, 0o700)
	s.did("emptied %s (%d entries)", s.o.StateDir, n)
}

func (s *sealer) sshHostKeys() {
	s.removeGlob("/etc/ssh/ssh_host_*")
}

// authorizedKeys takes the agent's managed block out of the authorized_keys of root and of each account under /home. A file that is not a plain
// file is left (the agent never follows a link there either).
func (s *sealer) authorizedKeys() {
	homes := []string{s.p("/root")}
	if ents, err := os.ReadDir(s.p("/home")); err == nil {
		for _, e := range ents {
			if e.IsDir() {
				homes = append(homes, filepath.Join(s.p("/home"), e.Name()))
			}
		}
	}
	sort.Strings(homes)
	for _, h := range homes {
		f := filepath.Join(h, ".ssh", "authorized_keys")
		st, err := os.Lstat(f)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		next := MergeKeys(string(b), nil)
		if next == string(b) {
			continue
		}
		if err := writeFileAtomic(f, []byte(next), st.Mode().Perm()); err != nil {
			s.fail(f, err)
			continue
		}
		uid, gid := fileOwner(st)
		if err := os.Lchown(f, uid, gid); err != nil {
			s.fail(f, err)
		}
		s.did("took the agent's keys out of %s", f)
	}
}

// machineID empties /etc/machine-id (systemd makes a new id at the next boot when the file is there and empty) and removes what carried the old
// one.
func (s *sealer) machineID() {
	path := s.p("/etc/machine-id")
	old := ""
	if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() {
		if b, err := os.ReadFile(path); err == nil {
			old = strings.TrimSpace(string(b))
		}
		if err := os.Truncate(path, 0); err != nil {
			s.fail("/etc/machine-id", err)
		} else {
			s.did("emptied /etc/machine-id")
		}
	}
	// /var/lib/dbus/machine-id is a link to the file above on a machine with systemd; a file of its own is the old id.
	if st, err := os.Lstat(s.p("/var/lib/dbus/machine-id")); err == nil && st.Mode().IsRegular() {
		s.remove("/var/lib/dbus/machine-id")
	}
	if old != "" && len(old) == 32 && !strings.ContainsAny(old, "/.") {
		s.remove("/var/log/journal/" + old)
	}
}

// cloudInit forgets what cloud-init knows of this instance, as `cloud-init clean --logs` does, so that the next boot is a first boot.
func (s *sealer) cloudInit() {
	dir := s.p("/var/lib/cloud")
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if e.Name() == "seed" {
				continue
			}
			s.remove("/var/lib/cloud/" + e.Name())
		}
	}
	s.remove("/var/log/cloud-init.log")
	s.remove("/var/log/cloud-init-output.log")
}

// systemdSecrets removes what systemd keeps for this one machine: its random seed and the secret of its credentials.
func (s *sealer) systemdSecrets() {
	s.remove("/var/lib/systemd/random-seed")
	s.remove("/var/lib/systemd/credential.secret")
}

// tailscale removes the node key of a Tailscale that the machine itself runs (the machine's membership of a tailnet that the daemon gives is on
// the daemon's side and is not here). A cloned node key would make two machines one device.
func (s *sealer) tailscale() {
	s.removeGlob("/var/lib/tailscale/tailscaled.state*")
	s.remove("/var/lib/tailscale/ssh")
}

func syncDisk() {
	if p, err := exec.LookPath("sync"); err == nil {
		c := exec.Command(p)
		_ = c.Start()
		done := make(chan struct{})
		go func() { _ = c.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
		}
	}
}
