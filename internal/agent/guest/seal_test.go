//go:build !windows

package guest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A machine that has all that Seal removes, and what it must leave.
func sealedFixture(t *testing.T) (root string, put func(path, content string), has func(path string) bool, read func(path string) string) {
	t.Helper()
	root = t.TempDir()
	put = func(path, content string) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	has = func(path string) bool { _, err := os.Lstat(filepath.Join(root, path)); return err == nil }
	read = func(path string) string {
		b, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	return
}

func TestSealTakesTheIdentityAndTheAgentsStateOutAndLeavesTheRest(t *testing.T) {
	root, put, has, read := sealedFixture(t)
	const id = "0123456789abcdef0123456789abcdef"
	// identity
	put("/etc/machine-id", id+"\n")
	put("/var/lib/dbus/machine-id", id+"\n")
	put("/var/log/journal/"+id+"/system.journal", "x")
	put("/var/log/journal/other/system.journal", "x")
	for _, f := range []string{"ssh_host_ed25519_key", "ssh_host_ed25519_key.pub", "ssh_host_rsa_key", "ssh_host_rsa_key-cert.pub"} {
		put("/etc/ssh/"+f, "k")
	}
	put("/etc/ssh/sshd_config", "Port 22\n")
	put("/var/lib/cloud/instances/i-1/user-data.txt", "x")
	put("/var/lib/cloud/instance", "x")
	put("/var/lib/cloud/data/instance-id", "i-1")
	put("/var/lib/cloud/seed/nocloud/user-data", "#cloud-config")
	put("/var/log/cloud-init.log", "x")
	put("/var/lib/systemd/random-seed", "x")
	put("/var/lib/systemd/credential.secret", "x")
	put("/var/lib/tailscale/tailscaled.state", "nodekey")
	put("/var/lib/tailscale/ssh/ssh_host_ed25519_key", "x")
	put("/var/lib/tailscale/files/keep", "x")
	// the agent's state, with a record of a certificate and where its files are
	put("/var/lib/wei-agent/jobs/a/status", "x")
	put("/var/lib/wei-agent/lifecycle/first_start", "x")
	rec, _ := json.Marshal(certRecord{Name: "web", Dir: "/srv/tls/web"})
	put("/var/lib/wei-agent/certs/web.json", string(rec))
	for _, f := range []string{certFile, certKeyFile, certChainFile, certFullFile, certRootFile, "mine.txt"} {
		put("/srv/tls/web/"+f, "x")
	}
	// what the agent configured
	put("/etc/environment", "LANG=C\nhttp_proxy=http://127.0.0.1:3128 # "+egressMarker+"\n")
	put("/etc/profile.d/wei-egress.sh", "# "+egressMarker+": written\nexport http_proxy=x\n")
	put("/etc/profile.d/mine.sh", "export A=1\n")
	put("/etc/apt/apt.conf.d/99wei-egress", "// "+egressMarker+": written\nAcquire::http::Proxy \"x\";\n")
	put("/usr/local/share/ca-certificates/wei-egress-abcd.crt", "-----BEGIN CERTIFICATE-----\n")
	put("/usr/local/share/ca-certificates/wei-env-abcd.crt", "-----BEGIN CERTIFICATE-----\n")
	put("/usr/local/share/ca-certificates/corporate.crt", "-----BEGIN CERTIFICATE-----\n")
	put("/etc/hosts", "127.0.0.1 localhost\n10.99.1.2 db.shop.wei.internal # wei-peers\n10.99.1.3 x.shop.wei.internal # wei-resolver\n")
	put("/etc/systemd/system/systemd-networkd-wait-online.service.d/"+isolatedDropIn, isolatedMarker+"\n[Service]\nExecStart=\n")
	put("/etc/systemd/system/NetworkManager-wait-online.service.d/mine.conf", "[Service]\n")
	put(otlpProfileFile, "# "+otlpProfileMarker+": written by the wei agent\n")
	put("/home/vagrant/.ssh/authorized_keys", "ssh-ed25519 AAAA mine\n"+keysBegin+"\nssh-ed25519 BBBB wei\n"+keysEnd+"\n")
	put("/home/vagrant/work/file.txt", "the person's work")
	put("/usr/local/bin/wei-agent", "binary")
	put("/usr/lib/wei/hooks/first_start", "#!/bin/sh")

	var log []string
	err := Seal(SealOptions{Root: root, Log: func(f string, a ...any) { log = append(log, f) }})
	if err != nil {
		t.Fatal(err)
	}

	gone := []string{
		"/var/lib/dbus/machine-id", "/var/log/journal/" + id, "/etc/ssh/ssh_host_ed25519_key", "/etc/ssh/ssh_host_ed25519_key.pub", "/etc/ssh/ssh_host_rsa_key",
		"/etc/ssh/ssh_host_rsa_key-cert.pub", "/var/lib/cloud/instances", "/var/lib/cloud/instance", "/var/lib/cloud/data", "/var/log/cloud-init.log",
		"/var/lib/systemd/random-seed", "/var/lib/systemd/credential.secret", "/var/lib/tailscale/tailscaled.state", "/var/lib/tailscale/ssh",
		"/var/lib/wei-agent/jobs", "/var/lib/wei-agent/lifecycle", "/var/lib/wei-agent/certs",
		"/srv/tls/web/" + certFile, "/srv/tls/web/" + certKeyFile, "/srv/tls/web/" + certChainFile, "/srv/tls/web/" + certFullFile, "/srv/tls/web/" + certRootFile,
		"/etc/profile.d/wei-egress.sh", "/etc/apt/apt.conf.d/99wei-egress", "/usr/local/share/ca-certificates/wei-egress-abcd.crt",
		"/usr/local/share/ca-certificates/wei-env-abcd.crt", "/etc/systemd/system/systemd-networkd-wait-online.service.d/" + isolatedDropIn, otlpProfileFile,
	}
	for _, p := range gone {
		if has(p) {
			t.Errorf("%s was not removed", p)
		}
	}
	kept := []string{
		"/etc/machine-id", "/var/log/journal/other/system.journal", "/etc/ssh/sshd_config", "/var/lib/cloud/seed/nocloud/user-data", "/var/lib/tailscale/files/keep",
		"/srv/tls/web/mine.txt", "/etc/profile.d/mine.sh", "/usr/local/share/ca-certificates/corporate.crt", "/etc/systemd/system/NetworkManager-wait-online.service.d/mine.conf",
		"/home/vagrant/work/file.txt", "/usr/local/bin/wei-agent", "/usr/lib/wei/hooks/first_start", "/var/lib/wei-agent", "/etc/environment", "/etc/hosts",
	}
	for _, p := range kept {
		if !has(p) {
			t.Errorf("%s was removed, and it is not the machine's identity", p)
		}
	}
	if got := read("/etc/machine-id"); got != "" {
		t.Errorf("/etc/machine-id is %q, want it empty (systemd makes a new one)", got)
	}
	if got := read("/etc/environment"); got != "LANG=C\n" {
		t.Errorf("/etc/environment = %q: the proxy lines go and the rest stays", got)
	}
	if got := read("/etc/hosts"); got != "127.0.0.1 localhost\n" {
		t.Errorf("/etc/hosts = %q: the agent's lines go and the rest stays", got)
	}
	if got := read("/home/vagrant/.ssh/authorized_keys"); got != "ssh-ed25519 AAAA mine\n" {
		t.Errorf("authorized_keys = %q: the agent's block goes and the person's key stays", got)
	}
	if ents, _ := os.ReadDir(filepath.Join(root, "/var/lib/wei-agent")); len(ents) != 0 {
		t.Errorf("the agent's state folder has %d entries left", len(ents))
	}
	if st, _ := os.Stat(filepath.Join(root, "/var/lib/wei-agent")); st.Mode().Perm() != 0o700 {
		t.Errorf("the agent's state folder is %v, want 0700", st.Mode().Perm())
	}
	if len(log) == 0 {
		t.Error("nothing was logged")
	}

	// A second run finds nothing to do and is no error: a machine sealed twice is sealed.
	if err := Seal(SealOptions{Root: root}); err != nil {
		t.Fatalf("the second seal: %v", err)
	}
}

// The CA files that the agent's own manager writes are the ones Seal takes out, whatever their label: the test writes them with the manager.
func TestSealTakesOutTheCAsTheAgentsManagerPut(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "usr/local/share/ca-certificates")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	st, _ := rootedStore(root, "update-ca-certificates")
	ins, env := newEgressCAManagers(filepath.Join(root, "state"), nil, st)
	for i, m := range []*egressCAManager{ins, env} {
		cfg := testCA(t, []string{"shop", "shop"}[i])
		cert, _, err := parseCA(cfg, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.Install(m.stem("shop"), cert, []byte(cfg.Certificate)); err != nil {
			t.Fatal(err)
		}
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.crt"))
	if len(files) != 2 {
		t.Fatalf("the managers' names: %v, want an inspection CA and an environment CA", files)
	}
	if err := Seal(SealOptions{Root: root}); err != nil {
		t.Fatal(err)
	}
	if files, _ = filepath.Glob(filepath.Join(dir, "*.crt")); len(files) != 0 {
		t.Fatalf("left in the trust store: %v", files)
	}
	b, _ := os.ReadFile(filepath.Join(root, "wei-ca-commands.log"))
	if !strings.Contains(string(b), "update-ca-certificates") {
		t.Errorf("the system's tool was not run to rebuild the bundle: %q", b)
	}
}

func TestSealOnAMachineWithNothingOfOursIsNoError(t *testing.T) {
	root := t.TempDir()
	if err := Seal(SealOptions{Root: root}); err != nil {
		t.Fatal(err)
	}
}

func TestSealIsStoppedByAnAgentThatWillNotStop(t *testing.T) {
	root, put, has, _ := sealedFixture(t)
	put("/var/lib/wei-agent/jobs/a", "x")
	err := Seal(SealOptions{Root: root, Stop: func() error { return os.ErrPermission }})
	if err == nil || !strings.Contains(err.Error(), "stop the agent") {
		t.Fatalf("a failed stop is the seal's error: %v", err)
	}
	if has("/var/lib/wei-agent/jobs") {
		t.Error("the state was left in place; the seal goes on after a failure so that no key stays behind")
	}
}
