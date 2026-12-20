//go:build windows

package guest

import (
	"encoding/json"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// A Windows machine has no SSH server of ours (see user_windows.go): the agent does not say CapSSHWatch, and a stream that is
// opened anyway is told so.
func sshWatchFeatures() []string { return nil }

func serveSSHWatch(st *mux.Stream, logf func(string, ...any)) {
	defer func() { _ = st.Close() }()
	b, _ := json.Marshal(api.SSHWatchEvent{Unsupported: "a Windows machine has no SSH server of ours"})
	_, _ = st.Write(append(b, '\n'))
	_ = st.CloseWrite()
}
