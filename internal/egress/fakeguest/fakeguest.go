// Package fakeguest runs the real guest agent's half of the egress feature (its proxy and its settings files) in this process,
// on a loopback port, for the fakes that stand in for a machine: the tests of the egress service, and the fake engine of the
// end-to-end target. The host side talks to it through the agent's own HTTP routes and control stream, so what is tested is
// the code that runs in a machine. Never linked into the shipped daemon (scripts/check-release.sh).
package fakeguest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// Guest is the guest agent of a machine, behind a local HTTP server.
type Guest struct {
	Srv  *guest.Server
	Root string // where the settings files go
	// FSRoot is where the machine's own paths are: /mnt/volumes/x is FSRoot+"/mnt/volumes/x".
	FSRoot string
	Status *api.EgressStatus

	ln        net.Listener
	http      *http.Server
	stopCerts context.CancelFunc
	url       string

	// inflight counts the requests the agent is answering; Close waits for them (see Close). Add happens under hmu and only while open.
	hmu      sync.Mutex
	hclosed  bool
	inflight sync.WaitGroup

	mu   sync.Mutex
	sess *mux.Session
	noCA bool
}

// New starts a guest agent whose files are under dir. Its proxy listens on 127.0.0.1 with a port the system chooses.
func New(dir string) (*Guest, error) {
	root := filepath.Join(dir, "root")
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		return nil, err
	}
	srv, err := guest.NewServer(guest.Options{
		StateDir: filepath.Join(dir, "state"), Log: log.New(io.Discard, "", 0),
		EgressRoot: root, EgressListen: func(int) []string { return []string{"127.0.0.1:0"} },
		SSHAgentDir: filepath.Join(dir, "ssh"),
		RelayRoot:   filepath.Join(dir, "relay"),
		HostsFile:   filepath.Join(root, "etc", "hosts"),
		// The machine's volumes are files under the guest's own root (this process is not root, and a test must not write under /mnt).
		VolumesDir: filepath.Join(dir, "volumes"), VolumesRoot: filepath.Join(dir, "fs"),
		// The files of `wei-agent cert get`, where the machine's /run/wei-agent/certs is; its records are looked at often.
		CertsDir: filepath.Join(dir, "fs", "run", "wei-agent", "certs"), CertsTick: 200 * time.Millisecond,
		// The resolver binds a port of the loopback the system chooses (this process has no 127.0.0.57:53), and its files are under Root.
		ResolverListen: func(string) string { return "127.0.0.1:0" }, ResolverTick: 500 * time.Millisecond,
	})
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	g := &Guest{Srv: srv, Root: root, FSRoot: filepath.Join(dir, "fs"), ln: ln, url: "http://" + ln.Addr().String()}
	var cctx context.Context
	cctx, g.stopCerts = context.WithCancel(context.Background())
	go srv.RunCerts(cctx)
	g.http = &http.Server{Handler: g.track(srv.Handler())}
	go func() { _ = g.http.Serve(ln) }()
	return g, nil
}

// URL is where the agent's HTTP server is.
func (g *Guest) URL() string { return g.url }

// track counts the requests a handler is answering, so that Close can wait for them: a client that gave up (its context ended) leaves its
// request running in the agent, and the agent then writes its files (the egress settings, say) after Close would have returned, into a
// folder the test is about to remove.
func (g *Guest) track(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.hmu.Lock()
		if g.hclosed {
			g.hmu.Unlock()
			http.Error(w, "the agent is stopped", http.StatusServiceUnavailable)
			return
		}
		g.inflight.Add(1)
		g.hmu.Unlock()
		defer g.inflight.Done()
		h.ServeHTTP(w, r)
	})
}

// Close stops the agent's server and the session, and waits for the requests it was answering: when it returns, nothing of the agent
// writes into its folders any more.
func (g *Guest) Close() {
	g.stopCerts()
	g.DropHost()
	g.Srv.CloseResolver()
	g.Srv.CloseVolumes()
	g.Srv.CloseSSHAgent()
	g.Srv.CloseRelays()
	_ = g.http.Close()
	g.drain(10 * time.Second)
}

// drain refuses the requests that come from now on and waits, up to limit, for the ones being answered.
func (g *Guest) drain(limit time.Duration) {
	g.hmu.Lock()
	g.hclosed = true
	g.hmu.Unlock()
	done := make(chan struct{})
	go func() { g.inflight.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
	}
}

// Attach sets the proxy up and opens the control stream, as the daemon's engine does. The session is the host's end.
func (g *Guest) Attach(ctx context.Context, p api.EgressProxy, cfg mux.Config) (*mux.Session, *api.EgressStatus, error) {
	body, _ := json.Marshal(api.EgressConfig{Proxy: &p})
	req, _ := http.NewRequestWithContext(ctx, "PUT", g.url+api.PathEgress, bytes.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		var e api.Error
		_ = json.Unmarshal(b, &e)
		if resp.StatusCode == 409 && e.Code == api.CodeUnsupported {
			return nil, nil, fmt.Errorf("%w: %s", host.ErrEgressUnsupported, e.Message)
		}
		return nil, nil, fmt.Errorf("PUT %s: %s: %s", api.PathEgress, resp.Status, e.Message)
	}
	var st api.EgressStatus
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, nil, err
	}
	g.Status = &st
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", g.ln.Addr().String())
	if err != nil {
		return nil, nil, err
	}
	req2, _ := http.NewRequest("GET", "http://agent"+api.PathEgressControl, nil)
	req2.Header.Set("Connection", "Upgrade")
	req2.Header.Set("Upgrade", api.EgressUpgrade)
	if err := req2.Write(c); err != nil {
		c.Close()
		return nil, nil, err
	}
	br := bufio.NewReader(c)
	r2, err := http.ReadResponse(br, req2)
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	if r2.StatusCode != 101 {
		c.Close()
		return nil, nil, fmt.Errorf("the control stream answered %s", r2.Status)
	}
	sess, err := mux.Server(br, c, c, cfg)
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	g.mu.Lock()
	g.sess = sess
	g.mu.Unlock()
	return sess, &st, nil
}

// Detach asks the agent to put its settings back.
func (g *Guest) Detach(ctx context.Context) error {
	req, _ := http.NewRequestWithContext(ctx, "DELETE", g.url+api.PathEgress, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// NoCA makes this agent one that has no egress-ca/1 and no egress-env-ca/1 (an agent of an older build): PutCA and DeleteCA answer host.ErrAgentTooOld.
func (g *Guest) NoCA(v bool) { g.mu.Lock(); g.noCA = v; g.mu.Unlock() }

// PutCA has the agent put a CA certificate in its (rooted) trust store; kind is api.EgressCAInspection or api.EgressCAEnvironment.
func (g *Guest) PutCA(ctx context.Context, kind string, cfg api.EgressCAConfig) (*api.EgressCAStatus, error) {
	g.mu.Lock()
	old := g.noCA
	g.mu.Unlock()
	if old {
		return nil, fmt.Errorf("%w: the agent in the machine has no egress-ca/1", host.ErrAgentTooOld)
	}
	body, _ := json.Marshal(cfg)
	req, _ := http.NewRequestWithContext(ctx, "PUT", g.url+api.EgressCAPath(kind), bytes.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		var e api.Error
		_ = json.Unmarshal(b, &e)
		if resp.StatusCode == 409 && e.Code == api.CodeUnsupported {
			return nil, fmt.Errorf("%w: %s", host.ErrEgressUnsupported, e.Message)
		}
		return nil, fmt.Errorf("PUT %s: %s: %s", api.EgressCAPath(kind), resp.Status, e.Message)
	}
	var st api.EgressCAStatus
	return &st, json.Unmarshal(b, &st)
}

// DeleteCA has the agent take the CA of the kind out.
func (g *Guest) DeleteCA(ctx context.Context, kind string) error {
	g.mu.Lock()
	old := g.noCA
	g.mu.Unlock()
	if old {
		return fmt.Errorf("%w: the agent in the machine has no egress-ca/1", host.ErrAgentTooOld)
	}
	req, _ := http.NewRequestWithContext(ctx, "DELETE", g.url+api.EgressCAPath(kind), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("DELETE %s: %s", api.EgressCAPath(kind), resp.Status)
	}
	return nil
}

// GetStatus asks the agent what its proxy is.
func (g *Guest) GetStatus() (api.EgressStatus, error) {
	resp, err := http.Get(g.url + api.PathEgress)
	if err != nil {
		return api.EgressStatus{}, err
	}
	defer resp.Body.Close()
	var st api.EgressStatus
	err = json.NewDecoder(resp.Body).Decode(&st)
	return st, err
}

// ProxyAddr is the address the machine's programs would use.
func (g *Guest) ProxyAddr() (string, error) {
	st, err := g.GetStatus()
	if err != nil {
		return "", err
	}
	if len(st.Listening) == 0 {
		return "", errors.New("the proxy does not listen")
	}
	return st.Listening[0], nil
}

// DropHost stops the agent's session as a daemon that went away would.
func (g *Guest) DropHost() {
	g.mu.Lock()
	s := g.sess
	g.mu.Unlock()
	if s != nil {
		_ = s.Close()
	}
}

// SetResolver has the agent set its resolver up, as the daemon's engine does. host.ErrResolverUnsupported is the answer of a 409 unsupported.
func (g *Guest) SetResolver(ctx context.Context, cfg api.ResolverConfig) (*api.ResolverStatus, error) {
	return g.resolverCall(ctx, "PUT", cfg)
}

// ResolverStatus asks the agent how its resolver is.
func (g *Guest) ResolverStatus(ctx context.Context) (*api.ResolverStatus, error) {
	return g.resolverCall(ctx, "GET", nil)
}

// RemoveResolver has the agent stop its resolver.
func (g *Guest) RemoveResolver(ctx context.Context) error {
	_, err := g.resolverCall(ctx, "DELETE", nil)
	return err
}

// ResolverAddr is where the agent's resolver listens (host:port on this computer's loopback), or "" while it has none.
func (g *Guest) ResolverAddr() string {
	st, err := g.ResolverStatus(context.Background())
	if err != nil {
		return ""
	}
	return st.Listen
}

func (g *Guest) resolverCall(ctx context.Context, method string, cfg any) (*api.ResolverStatus, error) {
	var body io.Reader
	if cfg != nil {
		b, _ := json.Marshal(cfg)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, g.url+api.PathResolver, body)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		var e api.Error
		_ = json.Unmarshal(b, &e)
		if resp.StatusCode == 409 && e.Code == api.CodeUnsupported {
			return nil, fmt.Errorf("%w: %s", host.ErrResolverUnsupported, e.Message)
		}
		return nil, fmt.Errorf("%s %s: %s: %s", method, api.PathResolver, resp.Status, e.Message)
	}
	if method == "DELETE" {
		return nil, nil
	}
	var st api.ResolverStatus
	return &st, json.Unmarshal(b, &st)
}

// AttachResolver opens the resolver's control stream, as the daemon's engine does. The session is the host's end.
func (g *Guest) AttachResolver(ctx context.Context, cfg mux.Config) (*mux.Session, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", g.ln.Addr().String())
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequest("GET", "http://agent"+api.PathResolverControl, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", api.ResolverUpgrade)
	if err := req.Write(c); err != nil {
		c.Close()
		return nil, err
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		c.Close()
		return nil, err
	}
	if resp.StatusCode != 101 {
		defer c.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		var e api.Error
		_ = json.Unmarshal(b, &e)
		if resp.StatusCode == 409 && e.Code == api.CodeUnsupported {
			return nil, fmt.Errorf("%w: %s", host.ErrResolverUnsupported, e.Message)
		}
		return nil, fmt.Errorf("the resolver's control stream answered %s: %s", resp.Status, e.Message)
	}
	cfg.Agent = "wei"
	sess, err := mux.Server(br, c, c, cfg)
	if err != nil {
		c.Close()
		return nil, err
	}
	return sess, nil
}
