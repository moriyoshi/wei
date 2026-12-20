//go:build !windows

package guest

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// ---- the control route of the agent ----

func TestTheControlRouteNeedsTheUpgradeAndAResolverThatTakesEveryName(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	s := &Server{resolver: r.m}
	call := func() (int, string) {
		req, _ := http.NewRequest("GET", "http://agent"+api.PathResolverControl, nil)
		w := &ctlRecorder{h: http.Header{}}
		s.hResolverControl(w, req)
		return w.code, w.body.String()
	}
	if code, body := call(); code != 400 || !strings.Contains(body, api.ResolverUpgrade) {
		t.Errorf("no Upgrade header: %d %s", code, body)
	}
	// the right header, no resolver
	req, _ := http.NewRequest("GET", "http://agent"+api.PathResolverControl, nil)
	req.Header.Set("Upgrade", api.ResolverUpgrade)
	w := &ctlRecorder{h: http.Header{}}
	s.hResolverControl(w, req)
	if w.code != 409 || !strings.Contains(w.body.String(), "mode all") {
		t.Errorf("no resolver: %d %s", w.code, w.body.String())
	}
	// a machine that is not isolated has no names outside its zone
	r.set(machineCfg(api.ResolverModeZone))
	w = &ctlRecorder{h: http.Header{}}
	s.hResolverControl(w, req)
	if w.code != 409 {
		t.Errorf("mode zone: %d %s", w.code, w.body.String())
	}
}

type ctlRecorder struct {
	h    http.Header
	code int
	body strings.Builder
}

func (r *ctlRecorder) Header() http.Header         { return r.h }
func (r *ctlRecorder) WriteHeader(c int)           { r.code = c }
func (r *ctlRecorder) Write(b []byte) (int, error) { return r.body.Write(b) }

// The whole way: a program's query to the socket, through the engine and the forwarder, a session with the host, and back.
func TestAProgramsQueryGoesToTheHostAndComesBack(t *testing.T) {
	r := newResolverRig(t)
	defer r.m.close()
	st := r.set(machineCfg(api.ResolverModeAll))
	h := attachFwdHost(t, r.m.fwd, func(h *hostEnd, st *mux.Stream, q api.ResolverQuestion) {
		switch q.Name {
		case "ok.example.org":
			hostReply(st, api.ResolverAnswer{RCode: 0, Addrs: []string{"93.184.216.34"}})
		default:
			hostReply(st, api.ResolverAnswer{RCode: 3, EDE: api.ResolverEDEBlocked, Why: "wei: denied"})
		}
	})
	a := lookup(t, st.Listen, "ok.example.org", dnsmessage.TypeA)
	if a.h.RCode != dnsmessage.RCodeSuccess || len(addrsOf(a)) != 1 || addrsOf(a)[0] != "93.184.216.34" {
		t.Fatalf("%+v", a)
	}
	if a := lookup(t, st.Listen, "bad.example.org", dnsmessage.TypeA); a.h.RCode != dnsmessage.RCodeNameError {
		t.Fatalf("%v", a.h.RCode)
	}
	// the zone is still the agent's own
	if a := lookup(t, st.Listen, "api.web."+testZone, dnsmessage.TypeA); len(a.answers) != 1 {
		t.Fatalf("%+v", a)
	}
	h.mu.Lock()
	n := h.streams
	h.mu.Unlock()
	if n != 2 {
		t.Errorf("%d streams: the zone must cost the channel nothing", n)
	}
	c := r.m.status().Counters
	if c.Forwarded != 2 || c.Outward != 2 || c.DaemonAway != 0 {
		t.Errorf("%+v", c)
	}
	// Removing the resolver ends the session.
	if _, err := r.m.remove(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.sess.Done():
	case <-time.After(3 * time.Second):
		t.Error("the session outlived the resolver")
	}
}
