//go:build egress_test

package certs

import (
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
)

var errCrash = errors.New("crashed on request")

// The end-to-end tests' daemons have one more endpoint, for what a scenario can't do from outside the plugin's container: end its process, as
// a crash does (the scenarios of fail-closed inspection). scripts/check-release.sh looks for it in a daemon that is shipped.
func diagEndpoints() []plugin.Endpoint {
	return []plugin.Endpoint{{Name: "crash", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerPerson}, Methods: []string{"POST"}, Path: "/v1/crash",
		Listener: plugin.Listener{Kind: plugin.ListenSocket}}}
}

func (h *handler) diag(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/v1/crash" {
		return false
	}
	writeJSON(w, 202, map[string]string{"crashing": "now"})
	go func() {
		time.Sleep(100 * time.Millisecond)
		if plugin.InProcess() {
			select {
			case h.crash <- errCrash:
			default:
			}
			return
		}
		os.Exit(3)
	}()
	return true
}

// diagBuilt says whether this build has the endpoints that exist only for tests.
const diagBuilt = true
