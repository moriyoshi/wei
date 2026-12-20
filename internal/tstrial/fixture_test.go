package tstrial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/daemon"
	_ "github.com/moriyoshi/wei/internal/daemon/fakeengine"
	"github.com/moriyoshi/wei/internal/narrow"
)

// TestServeDaemon runs the real daemon (fake engine for the rest of the API) with
// the narrow socket in front of the local engine, until it is interrupted.
//
//	TS_TRIAL_DIR     folder for the socket, the policy and the state
//	TS_TRIAL_HOME    the machine's home folder
//	TS_TRIAL_PORTS   comma separated ports to enable (default none)
//
// The policy file TS_TRIAL_DIR/policy.json is written once and may be edited
// while the fixture runs. The file TS_TRIAL_DIR/machine is "stopped" or "running":
// writing it changes what the machine does.
func TestServeDaemon(t *testing.T) {
	dir := os.Getenv("TS_TRIAL_DIR")
	if dir == "" {
		t.Skip("TS_TRIAL_DIR is not set")
	}
	home := os.Getenv("TS_TRIAL_HOME")
	l := &Local{Env: "shop", Machine: "web", User: "trial", Home: home, Many: os.Getenv("TS_TRIAL_MANY") != ""}
	var ports []int
	for _, p := range strings.Split(os.Getenv("TS_TRIAL_PORTS"), ",") {
		if n, err := strconv.Atoi(p); err == nil {
			ports = append(ports, n)
		}
	}
	policy := filepath.Join(dir, "policy.json")
	if _, err := os.Stat(policy); err != nil {
		rule := narrow.Rule{Env: "shop", Machine: "web", Instance: "local", Ports: ports, SSH: true}
		switch os.Getenv("TS_TRIAL_LINK") {
		case "both":
			rule.Link = &narrow.LinkRule{DNS: true}
		case "incoming":
			rule.Link = &narrow.LinkRule{IncomingOnly: true, DNS: true}
		}
		rules := []narrow.Rule{rule}
		if n, _ := strconv.Atoi(os.Getenv("TS_TRIAL_MANY")); n > 1 { // a lab with many members: web1 ... webN
			rules = nil
			for i := 1; i <= n; i++ {
				r := rule
				r.Machine = fmt.Sprintf("web%d", i)
				rules = append(rules, r)
			}
		}
		b, _ := json.Marshal(narrow.Policy{Machines: rules})
		if err := os.WriteFile(policy, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	go func() { // the machine's state follows a file
		for {
			b, _ := os.ReadFile(filepath.Join(dir, "machine"))
			l.SetStopped(strings.TrimSpace(string(b)) == "stopped")
			time.Sleep(200 * time.Millisecond)
		}
	}()
	logw := io.Writer(os.Stderr)
	if p := os.Getenv("TS_TRIAL_DAEMON_LOG"); p != "" {
		f, _ := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		logw = f
	}
	if sock := os.Getenv("TS_TRIAL_AGENT_SOCK"); sock != "" {
		l.OnLink = func(cfg agentapi.LinkConfig) (net.Conn, error) { return AgentLink(sock, cfg) }
		l.OnUnlink = func() { _ = AgentUnlink(sock) }
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	d, err := daemon.Start(ctx, daemon.Options{
		SocketPath: filepath.Join(dir, "api.sock"), StateDir: filepath.Join(dir, "state"),
		Config: tsConfig(), FakeEngine: true, NarrowSocket: filepath.Join(dir, "narrow.sock"), NarrowPolicy: filePolicy(policy),
		NarrowEngine: l, MarkerRoot: filepath.Join(dir, "root"), HostRoot: filepath.Join(dir, "root"),
		Logger: slog.New(slog.NewTextHandler(logw, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(os.Stderr, "daemon ready")
	_ = os.WriteFile(filepath.Join(dir, "ready"), nil, 0o600)
	<-d.Done()
}

// TestServeAgent runs the guest agent (its own network namespace is the
// caller's business: the lab starts it with unshare -rn) until it is interrupted.
//
//	TS_TRIAL_AGENT_DIR   folder for its state and its socket (agent.sock)
func TestServeAgent(t *testing.T) {
	dir := os.Getenv("TS_TRIAL_AGENT_DIR")
	if dir == "" {
		t.Skip("TS_TRIAL_AGENT_DIR is not set")
	}
	lg := log.New(os.Stderr, "agent: ", log.LstdFlags)
	s, err := guest.NewServer(guest.Options{StateDir: filepath.Join(dir, "state"), SocketPath: filepath.Join(dir, "agent.sock"), Log: lg})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if err := s.Serve(ctx); err != nil {
		t.Fatal(err)
	}
}

func tsConfig() config.Config {
	on := true
	c := config.Default()
	c.Tailscale.Enabled = &on
	return c
}

// filePolicy reads the trial's policy file afresh for every request.
func filePolicy(path string) narrow.PolicyFunc {
	return func() (narrow.Policy, error) {
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return narrow.Policy{}, nil
		}
		if err != nil {
			return narrow.Policy{}, err
		}
		var p narrow.Policy
		if err := json.Unmarshal(b, &p); err != nil {
			return narrow.Policy{}, fmt.Errorf("%s: %w", path, err)
		}
		return p, nil
	}
}
