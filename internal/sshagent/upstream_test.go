package sshagent

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh/agent"

	provapi "github.com/moriyoshi/wei/api"
)

// TestMain lets the test binary stand in for a relay program: with WEI_TEST_RELAY set it speaks the agent protocol on its standard
// input and output (an empty keyring) or fails as a relay does that finds no agent.
func TestMain(m *testing.M) {
	switch os.Getenv("WEI_TEST_RELAY") {
	case "serve":
		_ = agent.ServeAgent(agent.NewKeyring(), struct {
			io.Reader
			io.Writer
		}{os.Stdin, os.Stdout})
		os.Exit(0)
	case "fail":
		_, _ = os.Stderr.WriteString("the Windows OpenSSH Authentication Agent is not running\nstart the service\n")
		os.Exit(3)
	}
	os.Exit(m.Run())
}

func relayCommand(mode string) CommandUpstream {
	return CommandUpstream{Argv: []string{"/usr/bin/env", "WEI_TEST_RELAY=" + mode, os.Args[0]}}
}

func TestCommandUpstreamServes(t *testing.T) {
	if err := Probe(context.Background(), relayCommand("serve")); err != nil {
		t.Fatal(err)
	}
}

func TestCommandUpstreamSaysWhyItFailed(t *testing.T) {
	err := Probe(context.Background(), relayCommand("fail"))
	if err == nil {
		t.Fatal("a relay that exits is an agent")
	}
	if !strings.Contains(err.Error(), "Authentication Agent is not running") {
		t.Fatalf("the program's own message is lost: %v", err)
	}
}

func TestCommandUpstreamQuietFailureKeepsTheCause(t *testing.T) {
	err := Probe(context.Background(), CommandUpstream{Argv: []string{"/bin/true"}})
	if err == nil || !(errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || strings.Contains(err.Error(), "file already closed") || strings.Contains(err.Error(), "broken pipe")) {
		t.Fatalf("%v", err)
	}
}

// The audit line that a person sees says why the list is empty.
func TestAuditSaysWhyTheAgentGaveNoList(t *testing.T) {
	pol := policyOf(t, provapi.SSHAgentPolicy{Enabled: true, Confirm: "never"})
	var mu sync.Mutex
	var events []Event
	up := relayCommand("fail")
	c1, c2 := net.Pipe()
	conn := &Conn{
		Policy:   func() Policy { return pol },
		Upstream: func() Upstream { return up },
		Audit:    func(e Event) { mu.Lock(); events = append(events, e); mu.Unlock() },
	}
	go func() { _ = conn.Serve(context.Background(), c2); c2.Close() }()
	defer c1.Close()
	_ = c1.SetDeadline(time.Now().Add(10 * time.Second))
	_ = WriteMessage(c1, []byte{msgRequestIdentities})
	ans, err := ReadMessage(c1, MaxAnswer)
	if err != nil {
		t.Fatal(err)
	}
	if ids, _ := ParseIdentitiesAnswer(ans); len(ids) != 0 {
		t.Fatal("keys from a relay that failed")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, e := range events {
		if e.Kind == "list" && strings.Contains(e.Reason, "Authentication Agent is not running") {
			return
		}
	}
	t.Fatalf("no audit line says why: %+v", events)
}
