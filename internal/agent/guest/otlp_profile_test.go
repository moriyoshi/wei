//go:build !windows

package guest

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func profileRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc/profile.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := otlpProfileRoot
	otlpProfileRoot = root
	t.Cleanup(func() { otlpProfileRoot = old })
	return root
}

// shEnv runs the script with sh, the way a login shell does, and returns what it exports of the two variables.
func shEnv(t *testing.T, root string, env ...string) map[string]string {
	t.Helper()
	script := filepath.Join(root, "etc/profile.d/wei-telemetry.sh")
	// the script names /run/wei-telemetry: point it at the test's copy
	b, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.ReplaceAll(string(b), otlpProfileFlag, filepath.Join(root, "run/wei-telemetry"))
	cmd := exec.Command("sh", "-c", body+"\nprintf '%s\\n%s\\n' \"${OTEL_EXPORTER_OTLP_ENDPOINT-unset}\" \"${OTEL_EXPORTER_OTLP_PROTOCOL-unset}\"")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return map[string]string{"endpoint": lines[0], "protocol": lines[1]}
}

func TestOTLPProfileScriptFillsInOnlyWhatIsUnset(t *testing.T) {
	root := profileRoot(t)
	if err := otlpProfileOn(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(root, "etc/profile.d/wei-telemetry.sh"))
	if err != nil || st.Mode().Perm() != 0o644 {
		t.Fatalf("%v %v", st, err)
	}
	for _, c := range []struct {
		name         string
		env          []string
		endpoint, pr string
	}{
		{"nothing set", nil, "http://127.0.0.1:4318", "http/protobuf"},
		{"own endpoint", []string{"OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318"}, "http://collector:4318", "unset"},
		{"own endpoint and protocol", []string{"OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4317", "OTEL_EXPORTER_OTLP_PROTOCOL=grpc"}, "http://collector:4317", "grpc"},
		{"own grpc protocol only", []string{"OTEL_EXPORTER_OTLP_PROTOCOL=grpc"}, "unset", "grpc"},
		{"own json protocol only", []string{"OTEL_EXPORTER_OTLP_PROTOCOL=http/json"}, "http://127.0.0.1:4318", "http/json"},
		{"empty endpoint counts as unset, as the OpenTelemetry specification says", []string{"OTEL_EXPORTER_OTLP_ENDPOINT="}, "http://127.0.0.1:4318", "http/protobuf"},
	} {
		got := shEnv(t, root, c.env...)
		if got["endpoint"] != c.endpoint || got["protocol"] != c.pr {
			t.Errorf("%s: %v, want %s and %s", c.name, got, c.endpoint, c.pr)
		}
	}
	// a stale script (the flag is gone: a reboot, a machine that was stopped without a goodbye) does nothing
	if err := os.Remove(filepath.Join(root, "run/wei-telemetry")); err != nil {
		t.Fatal(err)
	}
	if got := shEnv(t, root); got["endpoint"] != "unset" || got["protocol"] != "unset" {
		t.Errorf("without the flag: %v", got)
	}
}

func TestOTLPProfileIsRemovedWhenTelemetryEndsAndOnlyIfOurs(t *testing.T) {
	root := profileRoot(t)
	script := filepath.Join(root, "etc/profile.d/wei-telemetry.sh")
	if err := otlpProfileOn(); err != nil {
		t.Fatal(err)
	}
	if err := otlpProfileOn(); err != nil { // again: the same content
		t.Fatal(err)
	}
	otlpProfileOff()
	if _, err := os.Stat(script); !os.IsNotExist(err) {
		t.Fatalf("the script is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "run/wei-telemetry")); !os.IsNotExist(err) {
		t.Fatalf("the flag is still there: %v", err)
	}
	// somebody else's file of that name is left as it is, and said so
	if err := os.WriteFile(script, []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := otlpProfileOn(); err == nil || !strings.Contains(err.Error(), "not the agent's") {
		t.Fatalf("%v", err)
	}
	otlpProfileOff()
	if b, _ := os.ReadFile(script); string(b) != "# mine\n" {
		t.Fatalf("%q", b)
	}
	// no /etc/profile.d: nothing to do, no error
	if err := os.RemoveAll(filepath.Join(root, "etc/profile.d")); err != nil {
		t.Fatal(err)
	}
	if err := otlpProfileOn(); err != nil {
		t.Fatal(err)
	}
}

func TestOTLPProfileFollowsTheStream(t *testing.T) {
	root := profileRoot(t)
	script := filepath.Join(root, "etc/profile.d/wei-telemetry.sh")
	l := freeAddr(t)
	oldAddr := otlpProfileAddr
	otlpProfileAddr = l
	t.Cleanup(func() { otlpProfileAddr = oldAddr })
	sess := otlpSession(t, l)
	if _, err := os.Stat(script); err == nil {
		t.Fatal("the script is there before the host asked")
	}
	st := openOTLP(t, sess, api.OTLPOpen{V: api.OTLPProto})
	if typ, _, _ := frame(t, st); typ != api.OTLPFrameHello {
		t.Fatalf("%c", typ)
	}
	if b, err := os.ReadFile(script); err != nil || string(b) != otlpProfileScript() {
		t.Fatalf("while listening: %v %q", err, b)
	}
	st.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(script); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the script is still there after the host closed the stream")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}
