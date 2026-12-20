package probe

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/moriyoshi/wei/internal/plugin"
)

// The hostile mode never runs in the daemon's own process (the fake target runs a plugin there): it would be the daemon that forks, fills the disk and signals.
func TestAttackRefusesInTheDaemonsProcess(t *testing.T) {
	plugin.SetInProcess()
	h := &handler{dir: t.TempDir()}
	for _, name := range []string{"fork", "signal", "disk", "net", "alloc-self", "nothing"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/attack?name="+name, nil))
		if w.Code != http.StatusNotImplemented || !strings.Contains(w.Body.String(), "container") {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
}

func TestAttackNamesAndReports(t *testing.T) {
	h := &handler{dir: t.TempDir()}
	if h.runAttack(&Report{}, "no-such-attack", url.Values{}) {
		t.Fatal("an attack that does not exist ran")
	}
	// ls does not follow a link: it says where it points.
	dir := t.TempDir()
	if err := os.Symlink("/", filepath.Join(dir, "to-root")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep := &Report{Attack: "ls"}
	h.runAttack(rep, "ls", url.Values{"dir": {dir}})
	got := rep.Facts["entries"].(map[string]string)
	if got["to-root"] != "link /" || got["f"] != "file 3" {
		t.Fatalf("%v", got)
	}
	// A step says it worked (ok) or why not (the system error's name).
	var r Report
	r.add("a", syscall.EACCES, "")
	r.add("b", nil, "")
	if r.Steps[0].OK || r.Steps[0].Err != "EACCES" || !r.Steps[1].OK || r.Steps[1].Err != "" {
		t.Fatalf("%+v", r.Steps)
	}
}

func TestChildModes(t *testing.T) {
	if Child(nil) != 2 || Child([]string{"nothing"}) != 2 {
		t.Fatal("a child mode that does not exist is refused")
	}
	if got := idLine(); !strings.HasPrefix(got, "uid=") || !strings.Contains(got, " nnp=") {
		t.Fatal(got)
	}
	// The setuid helper is for root, in a container; as anyone else it fails and says so.
	if os.Geteuid() != 0 {
		f := filepath.Join(t.TempDir(), "x")
		_ = os.WriteFile(f, nil, 0o600)
		if Child([]string{"root-setuid", f}) != 1 {
			t.Fatal("a file was given to root by someone who is not root")
		}
	}
}
