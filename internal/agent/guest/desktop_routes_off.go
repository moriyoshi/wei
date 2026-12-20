//go:build nodesktop && !windows

package guest

import "net/http"

func (s *Server) desktopRoutes(mux *http.ServeMux) {}
