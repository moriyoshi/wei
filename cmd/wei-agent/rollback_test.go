package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// infoServer answers /v1/info on a Unix socket with a hash that the test can change; "" means it does not answer.
type infoServer struct {
	mu   sync.Mutex
	hash string
	ln   net.Listener
}

func newInfoServer(t *testing.T, sock string) *infoServer {
	t.Helper()
	s := &infoServer{}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	s.ln = ln
	go (&http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		h := s.hash
		s.mu.Unlock()
		if h == "" {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(api.Info{ExeSHA256: h})
	})}).Serve(ln)
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *infoServer) set(h string) { s.mu.Lock(); s.hash = h; s.mu.Unlock() }

func writeExe(t *testing.T, p, content string) string {
	t.Helper()
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	sum, _ := fileSum(p)
	return sum
}

// A new agent that does not answer: the previous file is back, the service is restarted onto it, and install ends with the
// rolled-back status.
func TestANewAgentThatNeverAnswersIsRolledBack(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "agent")
	sock := filepath.Join(dir, "s")
	oldSum := writeExe(t, exe, "old program")
	srv := newInfoServer(t, sock)
	prev, err := keepPrevious(exe)
	if err != nil || prev != exe+previousSuffix {
		t.Fatalf("%q %v", prev, err)
	}
	writeExe(t, exe, "new program") // the swap
	restarts := 0
	steps := swapSteps{installPath: exe, socket: sock, wait: 600 * time.Millisecond, hold: 50 * time.Millisecond,
		restart: func() error {
			restarts++
			b, _ := os.ReadFile(exe)
			if string(b) == "old program" {
				srv.set(oldSum) // the previous program serves again
			} // the new one never answers
			return nil
		}}
	verr := steps.verify()
	if verr == nil {
		t.Fatal("a program that does not answer passed")
	}
	err = steps.rollBack(prev, verr)
	var rb *rolledBackError
	if !errors.As(err, &rb) || installExit(err) != exitRolledBack {
		t.Fatalf("%v", err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "old program" {
		t.Fatalf("the installed file is %q", b)
	}
	if restarts != 1 || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("%d restarts: %v", restarts, err)
	}
}

// A program that answers once and ends is not healthy; one that goes on answering with its own hash is.
func TestAProgramMustGoOnAnsweringWithItsOwnHash(t *testing.T) {
	dir := t.TempDir()
	exe, sock := filepath.Join(dir, "agent"), filepath.Join(dir, "s")
	sum := writeExe(t, exe, "program")
	srv := newInfoServer(t, sock)
	steps := swapSteps{installPath: exe, socket: sock, wait: 500 * time.Millisecond, hold: 300 * time.Millisecond}
	srv.set("someotherhash")
	if err := steps.verify(); err == nil || !strings.Contains(err.Error(), "another program") {
		t.Fatalf("%v", err)
	}
	srv.set(sum)
	if err := steps.verify(); err != nil {
		t.Fatal(err)
	}
	// Answers for 100 ms and then ends: not enough for a hold of 300 ms.
	srv.set(sum)
	go func() { time.Sleep(100 * time.Millisecond); srv.set("") }()
	if err := steps.verify(); err == nil {
		t.Fatal("a program that ended after a moment passed")
	}
}

// With nothing to go back to (a first install) a failure is the failure.
func TestARollbackWithNothingKeptSaysWhatWentWrong(t *testing.T) {
	steps := swapSteps{}
	why := errors.New("boom")
	if err := steps.rollBack("", why); err != why {
		t.Fatalf("%v", err)
	}
	if installExit(why) != 1 {
		t.Fatal("an ordinary failure has status 1")
	}
}

func TestKeepPreviousWithoutAFileKeepsNothing(t *testing.T) {
	prev, err := keepPrevious(filepath.Join(t.TempDir(), "agent"))
	if prev != "" || err != nil {
		t.Fatalf("%q %v", prev, err)
	}
}
