package client_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// The web UI path: login link from the socket, session over loopback HTTP,
// bearer token for everything else, and a ticket for the terminal.
func TestWebTransport(t *testing.T) {
	r := startDaemon(t)
	ctx := ctxT(t)

	link, err := r.c.CreateLoginLink(ctx)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link.URL)
	if err != nil || u.Host != strings.TrimPrefix(r.d.UIBaseURL(), "http://") {
		t.Fatalf("%q %v", link.URL, err)
	}
	token := strings.TrimPrefix(u.Fragment, "login=")
	if len(token) != 43 {
		t.Fatalf("login link %q", link.URL)
	}

	web := client.NewHTTP(r.d.UIBaseURL())
	if _, err := web.Server(ctx); !client.IsUnauthorized(err) {
		t.Fatalf("no session: %v", err)
	}
	if _, err := web.CreateLoginLink(ctx); !client.IsForbidden(err) {
		t.Fatalf("login links must not be available over the web listener: %v", err)
	}
	sess, err := web.CreateSession(ctx, token)
	if err != nil || len(sess.Token) != 43 {
		t.Fatalf("%+v %v", sess, err)
	}
	if _, err := web.CreateSession(ctx, token); !client.IsUnauthorized(err) {
		t.Fatalf("a login token must work once: %v", err)
	}

	authed := client.NewHTTP(r.d.UIBaseURL(), client.WithToken(sess.Token))
	if _, err := authed.Server(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := authed.PutEnvironment(ctx, "shop", testSpec()); err != nil {
		t.Fatal(err)
	}
	req := api.NewProvisioningRequest()
	req.Machines, req.Provision = []api.Name{"web"}, api.ProvisionNever
	op, err := authed.Up(ctx, "shop", &req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Wait(ctx); err != nil {
		t.Fatal(err)
	}

	// The terminal needs a ticket on this listener.
	if _, err := authed.OpenTerminal(ctx, "shop", "web", client.TerminalOptions{}); err == nil {
		t.Fatal("terminal without a ticket")
	}
	tk, err := authed.TerminalTicket(ctx, "shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	term, err := authed.OpenTerminal(ctx, "shop", "web", client.TerminalOptions{Ticket: tk.Token})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(term, "exit\r")
	buf := make([]byte, 4096)
	for {
		if _, err := term.Read(buf); err != nil {
			break
		}
	}
	term.Close()
	if _, err := authed.OpenTerminal(ctx, "shop", "web", client.TerminalOptions{Ticket: tk.Token}); err == nil {
		t.Fatal("a ticket must work once")
	}

	if err := authed.DeleteSession(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := authed.Server(ctx); !client.IsUnauthorized(err) {
		t.Fatalf("after logout: %v", err)
	}
}

// A flaky server: every connection to the event stream is cut after two
// events. Following must deliver every event exactly once, in order.
func TestFollowReconnectsWithLastEventID(t *testing.T) {
	const total = 9
	var mu sync.Mutex
	var seen []string
	srv := httptestServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Last-Event-ID"))
		mu.Unlock()
		start := 1
		fmt.Sscan(r.Header.Get("Last-Event-ID"), &start)
		if r.Header.Get("Last-Event-ID") != "" {
			start++
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		fmt.Fprint(w, ": heartbeat\n\n")
		for id := start; id < start+2 && id <= total; id++ {
			if id == total {
				fmt.Fprintf(w, "id: %d\nevent: done\ndata: {\"kind\":\"done\",\"time\":\"2026-01-01T00:00:00Z\",\"operation\":{\"id\":\"op\",\"action\":\"up\",\"environment\":\"e\",\"machines\":[],\"status\":\"succeeded\",\"created_at\":\"2026-01-01T00:00:00Z\"}}\n\n", id)
			} else {
				fmt.Fprintf(w, "id: %d\nevent: step\ndata: {\"kind\":\"step\",\"time\":\"2026-01-01T00:00:00Z\",\"message\":\"step %d\"}\n\n", id, id)
			}
		}
		fl.Flush()
		// returning ends the response: the client sees a clean EOF mid-operation
	})
	c := client.NewHTTP(srv, client.WithRetryPolicy(client.RetryPolicy{InitialDelay: time.Millisecond, MaxDelay: 5 * time.Millisecond}))
	var got []string
	final, err := c.FollowOperation(ctxT(t), "op", func(ev api.OperationEvent) error {
		got = append(got, ev.Message)
		return nil
	})
	if err != nil || final.Status != api.OpSucceeded {
		t.Fatalf("%+v %v", final, err)
	}
	want := []string{"step 1", "step 2", "step 3", "step 4", "step 5", "step 6", "step 7", "step 8", ""}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 5 || seen[0] != "" || seen[1] != "2" || seen[4] != "8" {
		t.Fatalf("Last-Event-ID sequence %q", seen)
	}
}

func TestFollowGivesUpAndHonoursCallbackErrors(t *testing.T) {
	srv := httptestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "id: 1\nevent: step\ndata: {\"kind\":\"step\",\"time\":\"2026-01-01T00:00:00Z\",\"message\":\"x\"}\n\n")
	})
	pol := client.RetryPolicy{MaxAttempts: 2, InitialDelay: time.Millisecond, MaxDelay: time.Millisecond}
	c := client.NewHTTP(srv, client.WithRetryPolicy(pol))
	stop := fmt.Errorf("stop")
	if _, err := c.FollowOperation(ctxT(t), "op", func(api.OperationEvent) error { return stop }); err != stop {
		t.Fatalf("callback error: %v", err)
	}
	// Each connection gives the same (already seen) event: no progress, so it
	// must give up rather than loop forever.
	if _, err := c.FollowOperation(ctxT(t), "op", nil); err == nil {
		t.Fatal("expected to give up")
	}

	down := httptestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(404)
		fmt.Fprint(w, `{"type":"error","error_code":404,"error":"operation not found"}`)
	})
	start := time.Now()
	_, err := client.NewHTTP(down, client.WithRetryPolicy(pol)).FollowOperation(ctxT(t), "op", nil)
	if !client.IsNotFound(err) || time.Since(start) > time.Second {
		t.Fatalf("a 404 must not be retried: %v", err)
	}
}

func TestFollowStopsOnContextCancel(t *testing.T) {
	r := startDaemon(t)
	ctx := ctxT(t)
	r.c.PutEnvironment(ctx, "shop", testSpec())
	// Hold the operation open long enough to cancel mid-stream.
	r.d.Fake().SetStepDelay(30 * time.Second)
	op, err := r.c.Up(ctx, "shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	fctx, cancel := context.WithCancel(ctx)
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	if _, err := op.Follow(fctx, nil); err == nil || fctx.Err() == nil {
		t.Fatalf("got %v", err)
	}
	op.Cancel(ctx)
}

// A daemon that is restarted stops answering for as long as it lets running
// operations finish (up to 30 seconds), then starts again. Following must
// outlast that with the default policy: more failures in a row than the
// attempts of an earlier default.
func TestFollowOutlastsADaemonRestart(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	srv := httptestServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n <= 15 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "id: 1\nevent: done\ndata: {\"kind\":\"done\",\"time\":\"2026-01-01T00:00:00Z\",\"operation\":{\"id\":\"op\",\"action\":\"up\",\"environment\":\"e\",\"machines\":[],\"status\":\"succeeded\",\"created_at\":\"2026-01-01T00:00:00Z\"}}\n\n")
	})
	// Only the delays are shortened; the number of attempts is the default.
	c := client.NewHTTP(srv, client.WithRetryPolicy(client.RetryPolicy{InitialDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond}))
	final, err := c.FollowOperation(ctxT(t), "op", nil)
	if err != nil || final.Status != api.OpSucceeded {
		t.Fatalf("%+v %v", final, err)
	}
}
