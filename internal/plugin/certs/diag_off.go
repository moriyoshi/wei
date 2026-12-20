//go:build !egress_test

package certs

import (
	"net/http"

	"github.com/moriyoshi/wei/internal/plugin"
)

// A daemon that is shipped has no endpoint that is only for tests.
func diagEndpoints() []plugin.Endpoint { return nil }

func (h *handler) diag(w http.ResponseWriter, r *http.Request) bool { return false }

// diagBuilt says whether this build has the endpoints that exist only for tests.
const diagBuilt = false
