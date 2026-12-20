package incusengine

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agentupdate"
)

type stubSource struct{}

func (stubSource) Manifest() ([]byte, []byte, error) { return []byte("{}"), []byte("s"), nil }
func (stubSource) File(string) ([]byte, error)       { return nil, errors.New("no") }

// The engine keeps the endpoint on the bridges the daemon made, and the server object says how it stands.
func TestTheServerSaysWhereAgentUpdatesAreServed(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	svc := agentupdate.New(stubSource{}, port, true, nil)
	r := newRig(t, func(o *Options) { o.NetUpdate, o.NetUpdateEvery = svc, 20*time.Millisecond })
	until(t, "idle without a bridge of ours", func() bool {
		st := r.eng.serverView().AgentUpdates
		return st != nil && st.State == "idle" && st.Reason != ""
	})
	r.inc.SeedNetwork("incusbr7", map[string]string{"ipv4.address": "127.0.0.2/24", "user.wei.bootstrap": "true"}, true)
	until(t, "on", func() bool {
		st := r.eng.serverView().AgentUpdates
		return st != nil && st.State == "on" && len(st.Listen) == 1
	})
	r.inc.SeedNetwork("incusbr8", map[string]string{"ipv4.address": "127.0.0.3/24"}, true)
	time.Sleep(100 * time.Millisecond)
	if st := r.eng.serverView().AgentUpdates; len(st.Listen) != 1 {
		t.Fatalf("a bridge of somebody else is served: %+v", st)
	}
}
