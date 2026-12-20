package vagrantcli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/rest/response"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func TestSSHConfigAndKeyFile(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(twoMachines())
	if res := p.do("ssh-config"); res.code != 1 {
		t.Errorf("ssh-config of machines that aren't running: exit %d", res.code)
	}
	p.must("up")
	one := p.must("ssh-config", "web", "--host", "alias")
	contains(t, "ssh-config", one.out, "Host alias", "HostName 127.0.0.1", "User vagrant", "IdentitiesOnly yes", "StrictHostKeyChecking")
	key := filepath.Join(p.dir, ".wei", "machines", "web", "private_key")
	st, err := os.Stat(key)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("private key: %v %v", st, err)
	}
	contains(t, "key path", one.out, key)
	all := p.must("ssh-config")
	if strings.Count(all.out, "\nHost ")+strings.Count(all.out, "Host web") < 2 {
		t.Errorf("ssh-config of every machine:\n%s", all.out)
	}
	mr := p.must("ssh-config", "web", "--machine-readable")
	contains(t, "machine-readable", mr.out, ",web,ssh-config,")
	lacks(t, "the key itself", all.out+mr.out, "FAKE-KEY")
	if !strings.Contains(string(mustRead(t, key)), "FAKE-KEY") {
		t.Error("the key file doesn't hold the key")
	}
	// the state folder keeps itself out of Git
	g, _ := os.ReadFile(filepath.Join(p.dir, ".wei", ".gitignore"))
	if !strings.Contains(string(g), "*") {
		t.Errorf("gitignore %q", g)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSSHRunsTheSystemSSH(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	logf := filepath.Join(t.TempDir(), "ssh.args")
	p.tweak = fakeBin(t, map[string]string{"ssh": `printf '%s\n' "$@" > ` + logf + `; echo "remote output"; case "$*" in *exit7*) exit 7;; esac`})
	res := p.must("ssh", "-c", "echo hi")
	contains(t, "output", res.out, "remote output")
	args := string(mustRead(t, logf))
	contains(t, "ssh arguments", args, "-i\n", "IdentitiesOnly=yes", "StrictHostKeyChecking=yes", "UserKnownHostsFile=", "echo hi")
	lacks(t, "ssh arguments", args, "FAKE-KEY")

	// the status of the command is ours
	bad := p.do("ssh", "-c", "exit7")
	if bad.code != 7 {
		t.Errorf("exit status %d, want 7", bad.code)
	}
	// extra arguments after --
	p.must("ssh", "--", "-o", "ForwardX11=yes")
	args = string(mustRead(t, logf))
	contains(t, "extra", args, "ForwardX11=yes")
	// -t and -p
	p.must("ssh", "-t", "-c", "ls")
	contains(t, "-t", string(mustRead(t, logf)), "-t")
	p.must("ssh", "-p")
	lacks(t, "-p", string(mustRead(t, logf)), "IdentitiesOnly")
}

func TestSSHWithoutSSHServerUsesTheTerminal(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	sock := r.proxy(func(w http.ResponseWriter, req *http.Request) bool {
		if strings.HasSuffix(req.URL.Path, "/ssh-config") {
			response.Error(w, http.StatusConflict, "machine has no SSH server", nil)
			return true
		}
		return false
	})
	p.env = map[string]string{"WEI_SOCKET": sock}
	p.tweak = fakeBin(t, map[string]string{"ssh": `echo SSH-WAS-RUN; exit 9`})
	cfg := p.do("ssh-config", "web")
	if cfg.code != 1 {
		t.Errorf("ssh-config exit %d", cfg.code)
	}
	contains(t, "ssh-config", cfg.errOut, "no SSH server", "terminal")
	// An interactive session through the API's terminal: the fake terminal echoes and ends at "exit".
	p.stdin = "exit\n"
	res := p.do("ssh")
	lacks(t, "ssh output", res.out, "SSH-WAS-RUN")
	contains(t, "interactive", res.out+res.errOut, "fake terminal")
	if strings.Count(res.errOut, "no SSH server") != 1 {
		t.Errorf("it must say so once:\n%s", res.errOut)
	}
}

func TestPortsWithTwoMachines(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web := machine("web")
	web.Networks = []vagrantfile.Network{{Kind: "forwarded_port", Guest: 80, Host: 8090, Line: 5, Protocol: "tcp"}}
	web.Primary = true
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, machine("db")}})
	p.must("up")
	mr := p.must("port", "--machine-readable")
	contains(t, "port MR", mr.out, ",web,forwarded_port,80,8090")
	if p.do("port", "db").code != 0 {
		t.Error("port of a machine without forwarded ports")
	}
}
