//go:build !egress_test

package egress

import (
	"crypto/x509"
	"log/slog"
)

// TestSeam says whether this build can map destinations to listeners of the test (never in a shipped daemon: the build tag
// egress_test is not set, and cmd/weid's release test checks it).
const TestSeam = false

func applySeam(*Dialer, *slog.Logger) {}

// seamRoots are the roots the real servers of inspected connections are verified against: the host's own, in a shipped daemon.
func seamRoots() *x509.CertPool { return nil }
