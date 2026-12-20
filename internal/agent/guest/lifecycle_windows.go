//go:build windows

package guest

import (
	"encoding/json"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// A box of the catalog is a Linux machine: the agent of a Windows machine does not say CapLifecycle, and a stream that is opened
// anyway is told so.
func lifecycleFeatures() []string { return nil }

func serveLifecycle(st *mux.Stream, logf func(string, ...any)) {
	defer func() { _ = st.Close() }()
	b, _ := json.Marshal(api.LifecycleEvent{Unsupported: "a Windows machine has no lifecycle of a box"})
	_, _ = st.Write(append(b, '\n'))
	_ = st.CloseWrite()
}
