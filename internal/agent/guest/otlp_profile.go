//go:build !windows

package guest

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/otlp"
)

// The OpenTelemetry variables of a machine's login shells (ssh, a terminal, su -l): while telemetry is on, the agent
// listens on 127.0.0.1:4318, and a profile script points the exporters of programs started from a shell at it, the way
// the desktop's script gives a shell its display. The script is POSIX sh with fixed content (no value comes from the
// guest or the host), and it only fills in what the user did not set.
//
// It is written when the listener is open and removed when it closes. Two things make a stale file harmless: the
// script acts only while /run/wei-telemetry exists, and /run is cleared at boot; and the process that writes it is
// the one that listens, so a machine that was stopped without a goodbye and now has telemetry off never has the
// variables in a shell for a port nobody listens on.

const (
	otlpProfileMarker = "wei-telemetry"
	otlpProfileFile   = "/etc/profile.d/wei-telemetry.sh"
	otlpProfileFlag   = "/run/wei-telemetry"
	otlpProfileEnd    = api.OTLPExportEndpoint
	otlpProfileProto  = api.OTLPExportProtocol
)

// otlpProfileRoot is "" for the real system (tests give a directory), and otlpProfileAddr the address the script
// stands for: a receiver on another address (a test's) does not write it.
var (
	otlpProfileRoot string
	otlpProfileAddr = otlp.Addr
)

func otlpProfilePath(p string) string { return filepath.Join(otlpProfileRoot, p) }

// otlpProfileScript is the content of /etc/profile.d/wei-telemetry.sh. The endpoint is ours to set only when the user
// has none and their protocol, if any, is one of the HTTP forms (the agent has no gRPC); the protocol only when it is
// unset, so a user's own value always wins.
func otlpProfileScript() string {
	return "# " + otlpProfileMarker + ": written by the wei agent while telemetry is on for this machine; removed when it is turned off. Do not edit it.\n" +
		"# It fills in the OpenTelemetry exporter variables only when they are not set; unset or set them in your own profile to change that.\n" +
		"if [ -e " + otlpProfileFlag + " ] && [ -z \"${OTEL_EXPORTER_OTLP_ENDPOINT-}\" ]; then\n" +
		"\tcase \"${OTEL_EXPORTER_OTLP_PROTOCOL-http/protobuf}\" in\n" +
		"\thttp/protobuf | http/json)\n" +
		"\t\texport OTEL_EXPORTER_OTLP_ENDPOINT=" + otlpProfileEnd + "\n" +
		"\t\t[ -n \"${OTEL_EXPORTER_OTLP_PROTOCOL-}\" ] || export OTEL_EXPORTER_OTLP_PROTOCOL=" + otlpProfileProto + "\n" +
		"\t\t;;\n" +
		"\tesac\n" +
		"fi\n"
}

// otlpProfileOn writes the script, and the flag that lets it act. It returns a note when it could not (the telemetry
// itself works without it), and never replaces a file of that name that is not the agent's.
func otlpProfileOn() error {
	dir := otlpProfilePath("/etc/profile.d")
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil // no login scripts in this machine
	}
	path := otlpProfilePath(otlpProfileFile)
	if cur, err := os.ReadFile(path); err == nil && !bytes.Contains(cur[:min(len(cur), 512)], []byte(otlpProfileMarker)) {
		return errors.New(path + " exists and is not the agent's: left as it is")
	}
	if err := os.WriteFile(otlpProfilePath(otlpProfileFlag), nil, 0o644); err != nil {
		return err
	}
	return writeFileAtomic(path, []byte(otlpProfileScript()), 0o644)
}

// otlpProfileOff removes the script, when it is the agent's, and the flag.
func otlpProfileOff() {
	_ = os.Remove(otlpProfilePath(otlpProfileFlag))
	path := otlpProfilePath(otlpProfileFile)
	if cur, err := os.ReadFile(path); err == nil && bytes.Contains(cur[:min(len(cur), 512)], []byte(otlpProfileMarker)) {
		_ = os.Remove(path)
	}
}
