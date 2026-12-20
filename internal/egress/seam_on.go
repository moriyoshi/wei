//go:build egress_test

package egress

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// TestSeam: this build of the daemon is for the end-to-end tests. It maps destinations that look public to listeners that the
// test started, after the refusal check ran on the address that was asked for, so that a scenario can run the whole path to
// "the internet" without touching a real site. Nothing else changes: the refusals, the rules and the caps are what they are in
// a shipped daemon. And nothing is ever dialed for real: a name or an address the file does not list is unreachable.
const TestSeam = true

// OriginsFileEnv names the file of the mapping (default OriginsFileDefault); it is read again at every dial, so a scenario
// can change it while the daemon runs.
const (
	OriginsFileEnv     = "WEI_EGRESS_TEST_ORIGINS_FILE"
	OriginsFileDefault = "/run/wei/egress-test-origins"
)

// parseOrigins reads the mapping: one entry a line, "NAME=ADDR" (a name that resolves to that address), "ADDR:PORT=HOST:PORT"
// (a connect to that address and port goes to that listener) or "ADDR=HOST" (every port of the address goes to that host, with
// the port the same). Empty lines and lines that begin with # are ignored.
func parseOrigins(text string) (names map[string][]netip.Addr, conn map[string]string) {
	names, conn, _ = parseOriginsRoots(text)
	return names, conn
}

// parseOriginsRoots is parseOrigins and the roots: a line "@root=<base64 of a DER certificate>" adds a root that the real servers of
// inspected connections are verified against (the origins of a scenario have certificates of a root of the scenario's own).
func parseOriginsRoots(text string) (names map[string][]netip.Addr, conn map[string]string, roots *x509.CertPool) {
	names, conn = map[string][]netip.Addr{}, map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if v, ok := strings.CutPrefix(line, "@root="); ok {
			if der, err := base64.StdEncoding.DecodeString(v); err == nil {
				if c, err := x509.ParseCertificate(der); err == nil {
					if roots == nil {
						roots = x509.NewCertPool()
					}
					roots.AddCert(c)
				}
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if a, err := netip.ParseAddr(v); err == nil {
			names[k] = append(names[k], a)
			continue
		}
		conn[k] = v
	}
	return names, conn, roots
}

func loadOrigins() (map[string][]netip.Addr, map[string]string) {
	n, c, _ := loadOriginsRoots()
	return n, c
}

func loadOriginsRoots() (map[string][]netip.Addr, map[string]string, *x509.CertPool) {
	path := os.Getenv(OriginsFileEnv)
	if path == "" {
		path = OriginsFileDefault
	}
	b, _ := os.ReadFile(path)
	return parseOriginsRoots(string(b))
}

// seamRoots are the roots of the scenario's origins, and only those (the host's own are not trusted by a build for tests, which
// reaches nothing real): read again at each use. With none listed the pool is empty, so nothing verifies.
func seamRoots() *x509.CertPool {
	_, _, r := loadOriginsRoots()
	if r == nil {
		r = x509.NewCertPool()
	}
	return r
}

// applySeam installs the seam.
func applySeam(d *Dialer, lg *slog.Logger) {
	if lg != nil {
		lg.Warn("egress: this daemon is a build for tests: destinations are mapped to the listeners that the origins file names, and nothing else is reachable", "file", os.Getenv(OriginsFileEnv))
	}
	d.Resolve = func(ctx context.Context, name string) ([]netip.Addr, error) {
		names, _ := loadOrigins()
		if as, ok := names[name]; ok {
			return as, nil
		}
		return nil, &net.DNSError{Err: "no such host (a build for tests resolves only the names it was given)", Name: name, IsNotFound: true}
	}
	d.Connect = func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
		_, conn := loadOrigins()
		target, ok := conn[to.String()]
		if !ok {
			if h, ok2 := conn[to.Addr().String()]; ok2 {
				target, ok = net.JoinHostPort(h, strconv.Itoa(int(to.Port()))), true
			}
		}
		if !ok {
			return nil, &DialError{Code: "unreachable", Reason: "nothing listens there (no test origin for " + to.String() + ")"}
		}
		var nd net.Dialer
		return nd.DialContext(ctx, "tcp", target)
	}
}
