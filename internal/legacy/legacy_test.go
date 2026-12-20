package legacy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, root, p, body string, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, root, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(root, p string) bool { _, err := os.Lstat(filepath.Join(root, p)); return err == nil }

func TestAdoptRenamesOldLabelsAndNewOnesWin(t *testing.T) {
	in := map[string]string{
		"user.provision.managed": "true", "user.provision.environment": "e", "user.wei.environment": "new",
		"user.incus-provision.bootstrap": "true", "limits.cpu": "2", "user.mine": "x",
	}
	out, changed := Adopt(in)
	if !changed {
		t.Fatal("not changed")
	}
	want := map[string]string{"user.wei.managed": "true", "user.wei.environment": "new", "user.wei.bootstrap": "true", "limits.cpu": "2", "user.mine": "x"}
	if len(out) != len(want) {
		t.Fatalf("got %v", out)
	}
	for k, v := range want {
		if out[k] != v {
			t.Errorf("%s = %q, want %q (%v)", k, out[k], v, out)
		}
	}
	if in["user.provision.managed"] != "true" {
		t.Error("the input was changed")
	}
	if _, ch := Adopt(want); ch {
		t.Error("new labels reported as old")
	}
}

func TestMigrateMovesStateOnceAndKeepsEverything(t *testing.T) {
	root := t.TempDir()
	write(t, root, "/var/lib/incus-provision/specs/e.json", `{"a":1}`, 0o600)
	write(t, root, "/var/lib/incus-provision/keys/id_ed25519", "SECRET", 0o600)
	write(t, root, "/var/lib/incus-provision-logd/db/x", "logs", 0o600)
	write(t, root, "/var/lib/incus-provision-tailscale/state", "ts", 0o600)
	os.MkdirAll(filepath.Join(root, "/var/lib/wei"), 0o755) // a unit made it empty
	rep, err := Migrate(root)
	if err != nil || len(rep.Lines) != 3 {
		t.Fatalf("%v %v", rep, err)
	}
	if read(t, root, "/var/lib/wei/keys/id_ed25519") != "SECRET" || read(t, root, "/var/lib/wei-logd/db/x") != "logs" || read(t, root, "/var/lib/wei-tailscale/state") != "ts" {
		t.Fatal("data missing")
	}
	if st, _ := os.Stat(filepath.Join(root, "/var/lib/wei/keys/id_ed25519")); st.Mode().Perm() != 0o600 {
		t.Error("mode lost")
	}
	if exists(root, "/var/lib/incus-provision") || exists(root, "/var/lib/incus-provision-logd") {
		t.Fatal("old directories remain")
	}
	rep, err = Migrate(root) // again: nothing to do
	if err != nil || len(rep.Lines) != 0 {
		t.Fatalf("second run: %v %v", rep, err)
	}
	if err := CheckState(root); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateRefusesWhenBothHoldData(t *testing.T) {
	root := t.TempDir()
	write(t, root, "/var/lib/incus-provision/a", "old", 0o600)
	write(t, root, "/var/lib/wei/b", "new", 0o600)
	_, err := Migrate(root)
	var ce *ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("got %v", err)
	}
	if read(t, root, "/var/lib/incus-provision/a") != "old" || read(t, root, "/var/lib/wei/b") != "new" {
		t.Fatal("something moved")
	}
	if CheckState(root) == nil {
		t.Fatal("the daemon would start on it")
	}
}

func TestCheckStateRefusesUnmovedState(t *testing.T) {
	root := t.TempDir()
	if err := CheckState(root); err != nil {
		t.Fatal(err)
	}
	write(t, root, "/var/lib/incus-provision/x", "1", 0o600)
	if err := CheckState(root); err == nil || !strings.Contains(err.Error(), "weid migrate") {
		t.Fatalf("got %v", err)
	}
}

func TestMigrateSettings(t *testing.T) {
	root := t.TempDir()
	// The package has just unpacked its defaults.
	write(t, root, "/etc/wei/config.yaml", "# default\n# ui:\n", 0o644)
	write(t, root, "/etc/wei/tailscale.env", "# default\nTAILSCALE_ARGS=\n", 0o644)
	// An edited config, an unedited env, a key file, a WSL file.
	write(t, root, "/etc/incus-provision/config.yaml", "# x\nlogs:\n  socket: /run/incus-provision-logd/logd.sock\ntailscale:\n  authkey_file: /etc/incus-provision/tailscale.authkey\n", 0o640)
	write(t, root, "/etc/incus-provision/tailscale.env", "# only comments\n#TAILSCALE_ARGS=--x\n", 0o644)
	write(t, root, "/etc/incus-provision/tailscale.authkey", "tskey-abc", 0o600)
	write(t, root, "/etc/incus-provision/storage.conf", "STORAGE_SIZE=50G\n", 0o644)
	if _, err := Migrate(root); err != nil {
		t.Fatal(err)
	}
	got := read(t, root, "/etc/wei/config.yaml")
	if !strings.Contains(got, "/run/wei-logd/logd.sock") || !strings.Contains(got, "/etc/wei/tailscale.authkey") || strings.Contains(got, "incus-provision") {
		t.Fatalf("config not carried over and rewritten:\n%s", got)
	}
	if st, _ := os.Stat(filepath.Join(root, "/etc/wei/config.yaml")); st.Mode().Perm() != 0o640 {
		t.Error("mode")
	}
	if read(t, root, "/etc/wei/tailscale.env") != "# default\nTAILSCALE_ARGS=\n" {
		t.Error("an unedited file replaced the package's")
	}
	if read(t, root, "/etc/wei/tailscale.authkey") != "tskey-abc" {
		t.Error("key lost")
	}
	if !exists(root, "/etc/incus-provision/storage.conf") {
		t.Error("the WSL storage setting moved away from the unit that reads it")
	}
}
