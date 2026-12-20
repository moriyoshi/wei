//go:build !windows

package guest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The agent of a Linux machine doesn't mount the host's folders (Incus's agent
// does), so a request for it is refused, naming the field.
func TestSharesRefusedOnLinux(t *testing.T) {
	s, err := NewServer(Options{StateDir: t.TempDir(), SocketPath: t.TempDir() + "/r/a.sock"})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("PUT", "/v1/shares", strings.NewReader(`{"shares":[{"tag":"incus_a","mount_point":"Z:"}]}`))
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "shares:") {
		t.Errorf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestOpenPortsRefusedOnLinux(t *testing.T) {
	s, err := NewServer(Options{StateDir: t.TempDir(), SocketPath: t.TempDir() + "/r/a.sock"})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("PUT", "/v1/network", strings.NewReader(`{"open_ports":[{"port":80,"protocol":"tcp"}]}`))
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "open_ports") {
		t.Errorf("%d %s", rec.Code, rec.Body.String())
	}
}
