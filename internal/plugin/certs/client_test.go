package certs

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/certauth"
	"github.com/moriyoshi/wei/internal/plugin"
)

type callRec struct {
	env, name, path string
	by              string
}

// recCaller is a plugin service that answers the certs plugin's rotation and records every call.
type recCaller struct {
	mu          sync.Mutex
	calls       []callRec
	gossip      bool  // the environment has the Gossip plugin on
	gossipError error // what a call to Gossip answers
}

func (r *recCaller) Call(_ context.Context, env, name string, c plugin.Caller, in api.PluginCallRequest) (api.PluginCallResult, error) {
	r.mu.Lock()
	r.calls = append(r.calls, callRec{env, name, in.Path, c.Kind})
	r.mu.Unlock()
	if name == api.GossipPlugin {
		return api.PluginCallResult{Status: 200, Body: "{}"}, r.gossipError
	}
	b, _ := json.Marshal(EnsureAnswer{Changed: true})
	return api.PluginCallResult{Status: 200, Body: string(b)}, nil
}

func (r *recCaller) State(_, name string) (bool, string, string) {
	if name == api.GossipPlugin {
		return r.gossip, api.PluginRunning, ""
	}
	return true, api.PluginRunning, ""
}

func (r *recCaller) renewals() []callRec {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []callRec
	for _, c := range r.calls {
		if c.name == api.GossipPlugin {
			out = append(out, c)
		}
	}
	return out
}

// Replacing the environment CA has Gossip, which holds a certificate signed under it, renew that certificate (as the daemon); replacing the inspection CA does
// not, nor does an environment that has no Gossip, and a Gossip that fails does not fail the rotation.
func TestRotatingTheEnvironmentCAHasGossipRenewItsCertificate(t *testing.T) {
	r := &recCaller{gossip: true}
	c := NewClient(r)
	if _, err := c.Rotate(context.Background(), "e", certauth.CAEnvironment, "alice"); err != nil {
		t.Fatal(err)
	}
	got := r.renewals()
	if len(got) != 1 || got[0].env != "e" || got[0].path != "/v1/renew" || got[0].by != api.PluginCallerDaemon {
		t.Fatalf("Gossip was asked: %+v", got)
	}
	if _, err := c.Rotate(context.Background(), "e", certauth.CAInspection, "alice"); err != nil {
		t.Fatal(err)
	}
	if n := len(r.renewals()); n != 1 {
		t.Fatalf("rotating the inspection CA asked Gossip to renew: %d calls", n)
	}
	r.gossipError = errors.New("not running")
	if _, err := c.Rotate(context.Background(), "e", certauth.CAEnvironment, "alice"); err != nil {
		t.Fatalf("a Gossip that does not answer failed the rotation: %v", err)
	}
	r2 := &recCaller{}
	if _, err := NewClient(r2).Rotate(context.Background(), "e", certauth.CAEnvironment, "alice"); err != nil {
		t.Fatal(err)
	}
	if len(r2.renewals()) != 0 {
		t.Fatal("an environment without Gossip had it asked to renew")
	}
}
