// upstreamPatterns lists the routes registered in
// incus-osd/internal/rest/server.go in lxc/incus-os (Apache-2.0), copied so that
// this server can tell "IncusOS has it, this host doesn't" (501) from "nobody
// has it" (404). See NOTICE.

package osapi

import "net/http"

// upstreamPatterns is every route incus-osd registers (incus-osd/internal/rest/server.go).
// Each one this package doesn't implement answers 501 "not implemented"; a path
// that isn't here at all answers 404. Keeping the list explicit is what makes
// that difference observable: a client that gets 501 knows IncusOS has the
// feature and this host doesn't.
var upstreamPatterns = []string{
	"/internal/auth/:generate-registration",
	"/internal/auth/:generate-token",
	"/internal/secureboot",
	"/internal/services/lvm/:lockspace-lost",
	"/internal/tui/:write-message",
	"/1.0",
	"/1.0/applications",
	"/1.0/applications/{name}",
	"/1.0/applications/{name}/:action",
	"/1.0/applications/{name}/:backup",
	"/1.0/applications/{name}/:check-update",
	"/1.0/applications/{name}/:debug",
	"/1.0/applications/{name}/:factory-reset",
	"/1.0/applications/{name}/:remove",
	"/1.0/applications/{name}/:restart",
	"/1.0/applications/{name}/:restore",
	"/1.0/applications/{name}/:start",
	"/1.0/applications/{name}/:stop",
	"/1.0/applications/{name}/:switch-version",
	"/1.0/debug",
	"/1.0/debug/interrupts",
	"/1.0/debug/kernel",
	"/1.0/debug/log",
	"/1.0/debug/lvm",
	"/1.0/debug/network",
	"/1.0/debug/network/conntrack",
	"/1.0/debug/network/firewall",
	"/1.0/debug/network/routes",
	"/1.0/debug/network/sockets",
	"/1.0/debug/network/:dump-traffic",
	"/1.0/debug/network/:ping",
	"/1.0/debug/network/:speed-test",
	"/1.0/debug/network/:trace",
	"/1.0/debug/power",
	"/1.0/debug/processes",
	"/1.0/debug/report",
	"/1.0/debug/:run-script",
	"/1.0/debug/secureboot",
	"/1.0/debug/secureboot/event-log",
	"/1.0/debug/secureboot/:update",
	"/1.0/debug/storage",
	"/1.0/debug/storage/latency",
	"/1.0/debug/storage/:trace",
	"/1.0/licenses",
	"/1.0/licenses/{name}",
	"/1.0/metrics",
	"/1.0/services",
	"/1.0/services/{name}",
	"/1.0/services/{name}/:action",
	"/1.0/services/{name}/:reset",
	"/1.0/system",
	"/1.0/system/:backup",
	"/1.0/system/:factory-reset",
	"/1.0/system/:poweroff",
	"/1.0/system/:reboot",
	"/1.0/system/:restore",
	"/1.0/system/:suspend",
	"/1.0/system/fallback-listener",
	"/1.0/system/kernel",
	"/1.0/system/logging",
	"/1.0/system/network",
	"/1.0/system/network/:confirm",
	"/1.0/system/network/:flush-dns",
	"/1.0/system/network/:link-state",
	"/1.0/system/power",
	"/1.0/system/provider",
	"/1.0/system/resources",
	"/1.0/system/security",
	"/1.0/system/security/:retrieved",
	"/1.0/system/security/:tpm-rebind",
	"/1.0/system/storage",
	"/1.0/system/storage/:cleanup-root",
	"/1.0/system/storage/:create-volume",
	"/1.0/system/storage/:import-encrypted-drive",
	"/1.0/system/storage/:encrypt-drive",
	"/1.0/system/storage/:delete-pool",
	"/1.0/system/storage/:delete-volume",
	"/1.0/system/storage/:import-pool",
	"/1.0/system/storage/:wipe-drive",
	"/1.0/system/storage/:scrub-pool",
	"/1.0/system/storage/:trim-pool",
	"/1.0/system/storage/:rescan-scsi",
	"/1.0/system/update",
	"/1.0/system/update/:check",
}

func (s *Server) routes() {
	impl := map[string]http.HandlerFunc{
		"/1.0":                                   s.root10,
		"/1.0/applications":                      s.applications,
		"/1.0/applications/{name}":               s.application,
		"/1.0/applications/{name}/:check-update": s.applicationCheckUpdate,
		"/1.0/applications/{name}/:restart":      s.applicationRestart,
		"/1.0/applications/{name}/:start":        s.applicationStart,
		"/1.0/applications/{name}/:stop":         s.applicationStop,
		"/1.0/debug":                             s.debugIndex,
		"/1.0/debug/log":                         s.debugLog,
		"/1.0/debug/processes":                   s.debugProcesses,
		"/1.0/licenses":                          s.licenses,
		"/1.0/licenses/{name}":                   s.license,
		"/1.0/services":                          s.services,
		"/1.0/services/{name}":                   s.service,
		"/1.0/system":                            s.systemIndex,
		"/1.0/system/:poweroff":                  s.systemPoweroff,
		"/1.0/system/network":                    s.systemNetwork,
		"/1.0/system/resources":                  s.systemResources,
		"/1.0/system/security":                   s.systemSecurity,
		"/1.0/system/storage":                    s.systemStorage,
		"/1.0/system/update":                     s.systemUpdate,
		"/1.0/system/update/:check":              s.systemUpdateCheck,
	}
	for _, p := range upstreamPatterns {
		h, ok := impl[p]
		if !ok {
			h = func(w http.ResponseWriter, _ *http.Request) { notImplemented(w) }
		}
		s.mux.HandleFunc(p, h)
		delete(impl, p)
	}
	if len(impl) > 0 { // a typo here would silently serve 404 for a real endpoint
		panic("osapi: implemented route missing from upstreamPatterns")
	}
	s.mux.HandleFunc("/", s.root)
}
