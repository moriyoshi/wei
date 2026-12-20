//go:build !nodesktop && !windows

package guest

import (
	"net/http"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func init() { extraCapabilities = append(extraCapabilities, api.CapConsoleLaunch, api.CapClipboard) }

// desktopRoutes registers the desktop endpoints. The build tag nodesktop
// leaves them out, which gives an agent like the ones that predate the
// desktop: the tests of the host side use such a binary (see
// internal/agent/host/podman_desktop_test.go).
func (s *Server) desktopRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+api.PathDesktop, s.hDesktopGet)
	mux.HandleFunc("POST "+api.PathDesktop, s.hDesktopStart)
	mux.HandleFunc("DELETE "+api.PathDesktop, s.hDesktopStop)
	mux.HandleFunc("GET "+api.PathDesktopApps, s.hDesktopApps)
	mux.HandleFunc("POST "+api.PathDesktopLaunch, s.hDesktopLaunch)
	mux.HandleFunc("POST "+api.PathDesktopInstallDeps, s.hDesktopInstallDeps)
	mux.HandleFunc("GET "+api.PathDesktopWindows, s.hDesktopWindows)
	mux.HandleFunc("POST "+api.PathDesktopArrange, s.hDesktopArrange)
	mux.HandleFunc("POST "+api.PathDesktopClipboard, s.hDesktopClipboard)
	mux.HandleFunc("POST "+api.PathDesktopCapture, s.hDesktopCapture)
	mux.HandleFunc("POST "+api.PathDesktopOpen, s.hDesktopOpen)
	mux.HandleFunc("POST "+api.PathDesktopSwitch, s.hDesktopSwitch)
	mux.HandleFunc("POST "+api.PathDesktopClose, s.hDesktopClose)
}
