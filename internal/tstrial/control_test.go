package tstrial

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"syscall"
	"testing"

	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

// control starts Tailscale's own test control server with its DERP and STUN
// servers, all on 127.0.0.1, and returns its URL.
func control(t testing.TB, logf logger.Logf) (string, *testcontrol.Server) {
	netns.SetEnabled(false)
	t.Cleanup(func() { netns.SetEnabled(true) })
	derpMap := integration.RunDERPAndSTUN(t, logf, "127.0.0.1")
	c := &testcontrol.Server{
		DERPMap:        derpMap,
		DNSConfig:      &tailcfg.DNSConfig{Proxied: true},
		MagicDNSDomain: "tail-scale.ts.net",
		RequireAuth:    os.Getenv("TS_TRIAL_REQUIRE_AUTH") != "",
		RequireAuthKey: os.Getenv("TS_TRIAL_REQUIRE_AUTHKEY"),
		Logf:           logf,
	}
	c.HTTPTestServer = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/trial/complete" { // a person visiting the sign-in link
			fmt.Fprintln(w, c.CompleteAuth(r.URL.Query().Get("url")))
			return
		}
		if r.URL.Path == "/trial/nodes" { // what the control server thinks exists
			for _, n := range c.AllNodes() {
				fmt.Fprintf(w, "%s\n", n.Name)
			}
			return
		}
		c.ServeHTTP(w, r)
	}))
	c.HTTPTestServer.Start()
	t.Cleanup(c.HTTPTestServer.Close)
	return c.HTTPTestServer.URL, c
}

// TestServeControl runs the control server until it is interrupted, so that
// other programs can use it: TS_TRIAL_CONTROL_FILE names the file that gets the URL.
func TestServeControl(t *testing.T) {
	path := os.Getenv("TS_TRIAL_CONTROL_FILE")
	if path == "" {
		t.Skip("TS_TRIAL_CONTROL_FILE is not set")
	}
	url, _ := control(t, t.Logf)
	if err := os.WriteFile(path, []byte(url), 0o600); err != nil {
		t.Fatal(err)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
}
