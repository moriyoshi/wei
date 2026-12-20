package fakeguest

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A request whose client gave up is still running in the agent, and the agent writes its files when it ends. Close waits for it: a test
// removes the agent's folder after Close, and "directory not empty" came from a write that landed during the removal.
func TestCloseWaitsForARequestStillRunning(t *testing.T) {
	g := &Guest{}
	started, release := make(chan struct{}), make(chan struct{})
	wrote := make(chan struct{})
	h := g.track(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		close(wrote) // stands for the write into the state folder
	}))
	go h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("PUT", "/v1/egress", nil))
	<-started

	closed := make(chan struct{})
	go func() { g.drain(10 * time.Second); close(closed) }()
	select {
	case <-closed:
		t.Fatal("Close returned while a request was still being answered")
	case <-time.After(100 * time.Millisecond):
	}
	// A request that comes after Close began is refused, not started.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("PUT", "/v1/egress", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a request after Close: %d", rec.Code)
	}
	close(release)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return once the request ended")
	}
	select {
	case <-wrote:
	default:
		t.Error("Close returned before the request finished its write")
	}
}

func TestCloseGivesUpOnARequestThatNeverEnds(t *testing.T) {
	g := &Guest{}
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	h := g.track(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); <-release }))
	go h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
	<-started
	begin := time.Now()
	g.drain(50 * time.Millisecond)
	if time.Since(begin) > 5*time.Second {
		t.Errorf("drain took %v", time.Since(begin))
	}
}
