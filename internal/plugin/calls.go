package plugin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
	"github.com/moriyoshi/wei/internal/relay"
)

// This file is how a call reaches a plugin: from a machine (over the relay of its agent), from a person (the API), and the plugin's own calls
// back to the daemon. In every case the daemon decides what the caller may do from the manifest and from who the caller is as the daemon
// knows it, and the plugin is told who is calling in headers that only the daemon sets.

// The headers the daemon sets, and the first line of a stream.
const (
	HeaderCaller      = "Wei-Caller"
	HeaderEnvironment = "Wei-Environment"
	HeaderMachine     = "Wei-Machine"
	HeaderPerson      = "Wei-Person"
	// HeaderRelayPort is the port the plugin's stream endpoint has in the machines at this moment (the person's setting, or the manifest's), for a
	// plugin whose endpoint has a port setting: the plugin can say the URLs machines use without holding the setting itself.
	HeaderRelayPort = "Wei-Relay-Port"
)

// Preamble is the first line of a stream, sent to the plugin by the daemon before any byte of the caller's.
type Preamble struct {
	Caller      string `json:"caller"`
	Environment string `json:"environment"`
	Machine     string `json:"machine,omitempty"`
	Endpoint    string `json:"endpoint"`
}

// gateFor returns the limiter of one caller of one endpoint.
func (s *Service) gateFor(r *rt, ep Endpoint, c Caller) *gate {
	k := ep.Name + "|" + c.who()
	s.mu.Lock()
	defer s.mu.Unlock()
	g := r.gates[k]
	if g == nil {
		if len(r.gates) > 4096 {
			clear(r.gates) // a flood of callers does not grow the table without end
		}
		g = newGate(ep.Rate, ep.Concurrent, s.now())
		r.gates[k] = g
	}
	return g
}

// newRelayServer makes the server of one relay of one machine: it admits the connection, and what runs on it is http or a stream.
func (s *Service) newRelayServer(r *rt, who relay.Who, rl Relay) *relay.Server {
	maxConns, rate := 1, 1
	for _, e := range rl.Endpoints {
		maxConns = max(maxConns, e.Concurrent)
		rate = max(rate, e.Rate)
	}
	o := relay.Options{Name: rl.Name, Who: who, Limits: relay.Limits{MaxConns: min(maxConns+4, agentapi.MaxRelayConns), OpensPerMinute: rate}}
	if rl.Stream {
		ep := rl.Endpoints[0]
		o.Admit = func(agentapi.RelayOpen) error { return s.admitStream(r) }
		o.Serve = func(ctx context.Context, who relay.Who, _ agentapi.RelayOpen, c relay.Conn) {
			s.serveStream(ctx, r, ep, who, c)
		}
	} else {
		o.Serve = func(ctx context.Context, who relay.Who, _ agentapi.RelayOpen, c relay.Conn) {
			s.serveHTTP(ctx, r, rl, who, c)
		}
	}
	return relay.NewServer(o)
}

func (s *Service) admitStream(r *rt) error {
	if st, _ := s.stateOf(r); st != api.PluginRunning {
		return errors.New("the plugin " + r.m.Name + " is not running")
	}
	return nil
}

func (s *Service) stateOf(r *rt) (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return r.state, r.reason
}

func (s *Service) count(r *rt, a *answer, ref *Refusal) {
	r.calls.Add(1)
	switch {
	case ref != nil && ref.Status == http.StatusServiceUnavailable:
		r.errs.Add(1)
	case ref != nil:
		r.refused.Add(1)
	case a != nil && a.Status >= 500:
		r.errs.Add(1)
	}
}

// serveHTTP reads one request from a machine's connection, decides, forwards it and writes the answer. One request for each connection: the
// agent opens a stream for each connection of the program, and a program that wants more opens more.
func (s *Service) serveHTTP(ctx context.Context, r *rt, rl Relay, who relay.Who, c relay.Conn) {
	done := make(chan struct{})
	defer close(done)
	// The header is read within a time; a connection that says nothing is closed.
	hdr := time.AfterFunc(headerTimeout, func() { _ = c.Close() })
	req, br, err := readRequest(c)
	if !hdr.Stop() {
		return
	}
	if err != nil {
		_ = writeAnswer(c, refusalAnswer(refuse(http.StatusBadRequest, api.CodeEndpointRefused, "the request is not understood: %s", oneLine(err.Error(), 100))))
		return
	}
	_ = br
	caller := Caller{Kind: api.PluginCallerMachine, Machine: who.Machine}
	a, ref := s.dispatch(ctx, r, rl.Endpoints, caller, req)
	s.count(r, a, ref)
	if ref != nil {
		a = refusalAnswer(ref)
	}
	_ = writeAnswer(c, a)
}

// dispatch is the one path of an http call: the endpoint by method and path, the caller against the endpoint's, the limits, the request
// forwarded with the daemon's headers.
func (s *Service) dispatch(ctx context.Context, r *rt, eps []Endpoint, c Caller, req *http.Request) (*answer, *Refusal) {
	ep, ref := Match(eps, req.Method, req.URL.Path)
	if ref != nil {
		return nil, ref
	}
	if !slices.Contains(ep.Callers, c.Kind) {
		return nil, refuse(http.StatusForbidden, api.CodeEndpointRefused, "the endpoint %s is not for a %s", ep.Name, c.Kind)
	}
	if ref := s.permitted(r, ep, c); ref != nil {
		return nil, ref
	}
	release, ref := s.gateFor(r, ep, c).enter(s.now())
	if ref != nil {
		return nil, ref
	}
	defer release()
	body, ref := readBody(req, ep)
	if ref != nil {
		return nil, ref
	}
	if st, why := s.stateOf(r); st != api.PluginRunning {
		msg := "the plugin " + r.m.Name + " is " + st
		if why != "" {
			msg += ": " + why
		}
		return nil, refuse(http.StatusServiceUnavailable, api.CodePluginDown, "%s", msg)
	}
	c.RelayPort = s.relayPortOf(r)
	return forward(ctx, s.dialPlugin(r, r.m.Port), ep, c, r.env, req, body, s.dropper(r))
}

// relayPortOf is the port of the plugin's stream endpoint that has a port setting, as the machines have it now: the person's value when there is one
// (Set has checked it), else the manifest's. 0 when no endpoint has a port setting.
func (s *Service) relayPortOf(r *rt) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.data.Plugins[r.env][r.m.Name]
	for _, e := range r.m.Endpoints {
		if e.PortSetting == "" {
			continue
		}
		port := e.Listener.Port
		if rec != nil {
			if n, err := strconv.Atoi(rec.Config[e.PortSetting]); err == nil && n >= agentapi.MinRelayPort && n <= 65535 {
				port = n
			}
		}
		return port
	}
	return 0
}

// permitted refuses a call that the manifest allows and the person did not accept: the permissions stored with the record are what the plugin
// may do, and a manifest that changed since (a new daemon) is held to what was accepted until a person accepts it again. The daemon's own
// health probe is not held to it: it is how the daemon looks at the plugin.
func (s *Service) permitted(r *rt, ep Endpoint, c Caller) *Refusal {
	var id string
	switch c.Kind {
	case api.PluginCallerMachine:
		id = permMachines(ep.Name)
	case api.PluginCallerMCP:
		id = permAgents(ep.Name)
	case api.PluginCallerDaemon:
		if ep.Name == r.m.Health {
			return nil
		}
		if r.m.IsSinkEndpoint(ep.Name) && !s.granted(r, permOTLPSink(*r.m.OTLPSink)) {
			return refuse(http.StatusForbidden, api.CodeEndpointRefused, "%s", (&permissionError{permOTLPSink(*r.m.OTLPSink)}).Error())
		}
		id = s.missingFeature(r)
		if id == "" {
			return nil
		}
		return refuse(http.StatusForbidden, api.CodeEndpointRefused, "%s", (&permissionError{id}).Error())
	default:
		return nil
	}
	if !s.granted(r, id) {
		return refuse(http.StatusForbidden, api.CodeEndpointRefused, "the endpoint %s is not open to a %s: %s", ep.Name, c.Kind, (&permissionError{id}).Error())
	}
	if c.Kind == api.PluginCallerMachine && !s.machineInScope(r, c.Machine) {
		return refuse(http.StatusForbidden, api.CodeEndpointRefused, "the endpoint %s is not open to the machine %s: the person turned the plugin on for other machines (its scope)", ep.Name, clip(c.Machine))
	}
	return nil
}

// serveStream carries a stream endpoint's connection: the plugin is sent one line that says who calls, and then the bytes go both ways until
// one side ends or nothing moves for the endpoint's idle time.
func (s *Service) serveStream(ctx context.Context, r *rt, ep Endpoint, who relay.Who, c relay.Conn) {
	caller := Caller{Kind: api.PluginCallerMachine, Machine: who.Machine}
	if !slices.Contains(ep.Callers, caller.Kind) {
		s.count(r, nil, refuse(http.StatusForbidden, api.CodeEndpointRefused, ""))
		return
	}
	if ref := s.permitted(r, ep, caller); ref != nil {
		s.count(r, nil, ref)
		return
	}
	release, ref := s.gateFor(r, ep, caller).enter(s.now())
	if ref != nil {
		s.count(r, nil, ref)
		return
	}
	defer release()
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	pc, err := s.o.Engine.PluginDial(dctx, r.env, r.m.Name, ep.PluginPort)
	cancel()
	if err != nil {
		s.count(r, nil, refuse(http.StatusServiceUnavailable, api.CodePluginDown, ""))
		return
	}
	defer pc.Close()
	line, _ := json.Marshal(Preamble{Caller: caller.Kind, Environment: r.env, Machine: who.Machine, Endpoint: ep.Name})
	if _, err := pc.Write(append(line, '\n')); err != nil {
		s.count(r, nil, refuse(http.StatusServiceUnavailable, api.CodePluginDown, ""))
		return
	}
	s.count(r, nil, nil)
	pipe(ctx, c, pc, time.Duration(ep.IdleSeconds)*time.Second)
}

// pipe copies both ways until either side ends or the idle time passes without a byte.
func pipe(ctx context.Context, a relay.Conn, b net.Conn, idle time.Duration) {
	var last int64
	var mu sync.Mutex
	touch := func() { mu.Lock(); last = time.Now().UnixNano(); mu.Unlock() }
	touch()
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(max(idle/4, 50*time.Millisecond))
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				_ = a.Close()
				_ = b.Close()
				return
			case <-t.C:
				mu.Lock()
				l := last
				mu.Unlock()
				if time.Since(time.Unix(0, l)) > idle {
					_ = a.Close()
					_ = b.Close()
					return
				}
			}
		}
	}()
	var wg sync.WaitGroup
	wg.Add(2)
	cp := func(dst io.Writer, src io.Reader, fin func()) {
		defer wg.Done()
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				touch()
				if _, werr := dst.Write(buf[:n]); werr != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		fin()
	}
	go cp(b, a, func() {
		if cw, ok := b.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = b.Close()
		}
	})
	go cp(a, b, func() { _ = a.CloseWrite() })
	wg.Wait()
	close(stop)
}

// ---- the callback: what a plugin may ask of the daemon ----

// startCallback returns the function that starts the callback relay of the plugin's container (r's lock is held by the caller).
func (s *Service) startCallback(ctx context.Context, r *rt) func() {
	srv := relay.NewServer(relay.Options{Name: CallbackRelay, Who: relay.Who{Env: r.env}, Limits: relay.Limits{MaxConns: 8, OpensPerMinute: 600},
		Serve: func(ctx context.Context, _ relay.Who, _ agentapi.RelayOpen, c relay.Conn) { s.serveCallback(ctx, r, c) }})
	rctx, cancel := context.WithCancel(ctx)
	ru := &runner{cancel: cancel, done: make(chan struct{})}
	r.cb = ru
	return func() {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer close(ru.done)
			// The socket is the plugin process's: a box image's program drops to its unprivileged account before it does anything else, an
			// embedded image has root alone.
			who := "root"
			if r.m.Image.IsBox() || r.p.Package != nil {
				who = imagecheck.Account
			}
			cfg := srv.Config(who, "http")
			delay := time.Second
			for rctx.Err() == nil {
				sess, err := s.o.Engine.PluginRelayAttach(rctx, r.env, r.m.Name, CallbackRelay, cfg)
				if err != nil {
					select {
					case <-rctx.Done():
						return
					case <-time.After(delay):
					}
					delay = min(delay*2, 15*time.Second)
					continue
				}
				delay = time.Second
				srv.Serve(rctx, sess)
				_ = sess.Close()
				select {
				case <-rctx.Done():
					return
				case <-time.After(time.Second):
				}
			}
		}()
	}
}

// serveCallback answers a plugin's call. Only what the manifest lists is answered, and only about the plugin's own environment.
func (s *Service) serveCallback(ctx context.Context, r *rt, c relay.Conn) {
	hdr := time.AfterFunc(headerTimeout, func() { _ = c.Close() })
	req, _, err := readRequest(c)
	if !hdr.Stop() {
		return
	}
	if err != nil {
		_ = writeAnswer(c, refusalAnswer(refuse(http.StatusBadRequest, api.CodeEndpointRefused, "the call is not understood")))
		return
	}
	if r.p.Package != nil {
		r.dropMu.Lock()
		if r.cbGate == nil {
			r.cbGate = newGate(ThirdPartyCallbacksPerMinute, 4, s.now())
		}
		g := r.cbGate
		r.dropMu.Unlock()
		release, ref := g.enter(s.now())
		if ref != nil {
			s.noteCallbackRefused(r, "too many calls")
			_ = writeAnswer(c, refusalAnswer(ref))
			return
		}
		defer release()
	}
	switch {
	case req.Method == "GET" && req.URL.Path == "/v1/machines" && s.callbackAllowed(r, CallbackMachinesList):
		ms, err := s.o.Engine.IntrospectMachines(ctx)
		if err != nil {
			_ = writeAnswer(c, refusalAnswer(refuse(http.StatusServiceUnavailable, api.CodePluginDown, "the machines could not be listed")))
			return
		}
		type mv struct {
			Name    string `json:"name"`
			Running bool   `json:"running"`
		}
		out := struct {
			Machines []mv `json:"machines"`
		}{Machines: []mv{}}
		for _, m := range ms {
			if m.Env == r.env {
				out.Machines = append(out.Machines, mv{m.Machine, m.Running})
			}
		}
		slices.SortFunc(out.Machines, func(a, b mv) int { return strings.Compare(a.Name, b.Name) })
		b, _ := json.Marshal(out)
		_ = writeAnswer(c, &answer{Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: append(b, '\n')})
	case req.Method == "POST" && req.URL.Path == "/v1/certs/issue-service" && s.callbackAllowed(r, CallbackCertsIssueService):
		_ = writeAnswer(c, s.issueService(ctx, r, req))
	case req.Method == "GET" && req.URL.Path == "/v1/gossip/machine-config" && r.m.Name == api.GossipPlugin && r.p.Package == nil && s.callbackAllowed(r, CallbackGossipMachineConfig):
		_ = writeAnswer(c, s.gossipMachineConfig(ctx, r, req))
	case req.Method == "GET" && req.URL.Path == "/v1/egress/trust-coverage" && r.m.Name == "certs" && r.p.Package == nil && s.callbackAllowed(r, CallbackEgressTrustCoverage):
		_ = writeAnswer(c, s.trustCoverage(ctx, r))
	case req.Method == "POST" && req.URL.Path == "/v1/sign/sshsig" && r.m.Name == api.GossipPlugin && r.p.Package == nil && s.callbackAllowed(r, CallbackSignSSHSIG):
		_ = writeAnswer(c, s.signSSHSIG(ctx, r, req))
	default:
		s.noteCallbackRefused(r, clip(req.Method)+" "+clip(req.URL.Path))
		_ = writeAnswer(c, refusalAnswer(refuse(http.StatusForbidden, api.CodeEndpointRefused, "the plugin %s may not ask for %s %s", r.m.Name, clip(req.Method), clip(req.URL.Path))))
	}
}

// gossipMachineConfig is the callback `gossip.machine-config`: what the spec of a machine of the plugin's own environment says of gathering, and the guest paths
// of the folders it shares with the host. The machine is named by the plugin from the daemon's word about who is calling it (never a guest's); the answer is
// about that machine and no other field of the spec.
func (s *Service) gossipMachineConfig(ctx context.Context, r *rt, req *http.Request) *answer {
	name := req.URL.Query().Get("machine")
	if !api.ValidName(name) {
		return refusalAnswer(refuse(http.StatusBadRequest, api.CodeEndpointRefused, "machine: is the name of a machine"))
	}
	if s.o.Specs == nil {
		return refusalAnswer(refuse(http.StatusServiceUnavailable, api.CodePluginDown, "the daemon has no environment specs to read"))
	}
	spec, err := s.o.Specs.GetEnvironmentSpec(ctx, r.env)
	if err != nil {
		return refusalAnswer(refuse(http.StatusServiceUnavailable, api.CodePluginDown, "the environment's spec could not be read"))
	}
	for i := range spec.Machines {
		if strings.EqualFold(string(spec.Machines[i].Name), name) {
			b, _ := json.Marshal(api.GossipConfigFor(&spec.Machines[i]))
			return &answer{Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: append(b, '\n')}
		}
	}
	return refusalAnswer(refuse(http.StatusNotFound, api.CodeEndpointRefused, "the environment has no machine of that name"))
}

// MachineTrust is what the agent of one machine reported of the environment's two roots. State, Reason and Fingerprint are those of the environment CA (the root of
// the environment's own names, which the machine trusts while the plugin is on); Inspection* are those of the inspection CA (only while a rule inspects). Coverage is
// the lines of the report (targets and states, and the agent's own words), which cover both.
type MachineTrust struct {
	Machine               string               `json:"machine"`
	State                 string               `json:"state"`
	Reason                string               `json:"reason,omitempty"`
	Fingerprint           string               `json:"fingerprint,omitempty"`
	InspectionState       string               `json:"inspection_state,omitempty"`
	InspectionFingerprint string               `json:"inspection_fingerprint,omitempty"`
	Coverage              []api.EgressCoverage `json:"coverage"`
}

// TrustCoverageSource is what lists the trust coverage of an environment's machines: the egress service, which holds the agents' reports.
type TrustCoverageSource interface {
	TrustCoverage(env string) []MachineTrust
}

// trustCoverage is the callback `egress.trust-coverage`: the machines of the plugin's own environment and what their agents reported. The plugin
// is `certs` of the daemon (the case above says so); the environment is that of the socket, never a field of the request.
func (s *Service) trustCoverage(_ context.Context, r *rt) *answer {
	var src TrustCoverageSource
	if s.o.TrustCoverage != nil {
		src = s.o.TrustCoverage()
	}
	if src == nil {
		return refusalAnswer(refuse(http.StatusServiceUnavailable, api.CodePluginDown, "the daemon has no trust coverage to report"))
	}
	out := struct {
		Machines []MachineTrust `json:"machines"`
	}{Machines: src.TrustCoverage(r.env)}
	if out.Machines == nil {
		out.Machines = []MachineTrust{}
	}
	b, _ := json.Marshal(out)
	return &answer{Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: append(b, '\n')}
}

// GossipSigner is what has a commit signed for the Gossip plugin: the service of the environments' remotes, which knows which push a person or a rule let go,
// which trees were shown for it and which key it may use.
type GossipSigner interface {
	// SignCommit signs data (a commit's text) in the SSH signature format, in namespace, for the push of that id in the environment, and returns the
	// armored signature. An error that is a *SignRefusal says which answer to give; any other is a failure of the daemon.
	SignCommit(ctx context.Context, env, push, namespace string, data []byte) ([]byte, error)
}

// SignRefusal is a refusal of a signature: the status to answer and the sentence that says why (the plugin shows it to the daemon's log, a person sees it in the
// push's record).
type SignRefusal struct {
	Status int
	Msg    string
}

func (e *SignRefusal) Error() string { return e.Msg }

// MaxSignBytes bounds what a signature is asked for (a commit's text).
const MaxSignBytes = 256 << 10

// SignNamespace is the only namespace the daemon signs in for a plugin: the one Git uses for commits. A signature made in another (`file`, a package's, an
// SSH login's) would be one that the plugin could use for something else.
const SignNamespace = "git"

// signSSHSIG is the callback `sign.sshsig`: {push, namespace, data} to {signature}. The environment is the plugin's own (whose callback socket this is); the
// namespace is checked here and again by what signs; everything else is the signer's to judge.
func (s *Service) signSSHSIG(ctx context.Context, r *rt, req *http.Request) *answer {
	var signer GossipSigner
	if s.o.GossipSigner != nil {
		signer = s.o.GossipSigner()
	}
	if signer == nil {
		return refusalAnswer(refuse(http.StatusServiceUnavailable, api.CodePluginDown, "the daemon has nothing that signs for Gossip"))
	}
	if req.ContentLength < 0 || req.ContentLength > 2*MaxSignBytes {
		return refusalAnswer(refuse(http.StatusRequestEntityTooLarge, api.CodePluginLimit, "a commit to sign is at most %d bytes", MaxSignBytes))
	}
	raw, err := io.ReadAll(io.LimitReader(req.Body, req.ContentLength))
	if err != nil {
		return refusalAnswer(refuse(http.StatusBadRequest, api.CodeEndpointRefused, "the request can't be read"))
	}
	var in struct {
		Push      string `json:"push"`
		Namespace string `json:"namespace"`
		Data      string `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Push == "" || len(in.Push) > 64 {
		return refusalAnswer(refuse(http.StatusBadRequest, api.CodeEndpointRefused, "the request is {push, namespace, data}"))
	}
	if in.Namespace != SignNamespace {
		return refusalAnswer(refuse(http.StatusForbidden, api.CodeEndpointRefused, "a signature is made in the namespace %q and no other (asked for %q)", SignNamespace, oneLine(in.Namespace, 40)))
	}
	data, err := base64.StdEncoding.DecodeString(in.Data)
	if err != nil || len(data) == 0 || len(data) > MaxSignBytes {
		return refusalAnswer(refuse(http.StatusBadRequest, api.CodeEndpointRefused, "data is the commit's text in base64, at most %d bytes", MaxSignBytes))
	}
	sig, err := signer.SignCommit(ctx, r.env, in.Push, in.Namespace, data)
	var sr *SignRefusal
	switch {
	case errors.As(err, &sr):
		return refusalAnswer(refuse(sr.Status, api.CodeEndpointRefused, "%s", sr.Msg))
	case err != nil:
		return refusalAnswer(refuse(http.StatusServiceUnavailable, api.CodePluginDown, "the commit was not signed: %s", oneLine(err.Error(), 160)))
	}
	b, _ := json.Marshal(struct {
		Signature string `json:"signature"`
	}{string(sig)})
	return &answer{Status: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: append(b, '\n')}
}

// issueService is the callback `certs.issue-service`: the plugin's certificate request goes to the environment's `certs` plugin, which signs it for
// `<plugin>.<zone>` and for no other name. The daemon says which plugin asked (the one whose callback socket this is), so the request can't pick
// the name; `certs` checks the request again, field by field.
func (s *Service) issueService(ctx context.Context, r *rt, req *http.Request) *answer {
	if req.ContentLength > api.MaxCertCSR+1<<10 || req.ContentLength < 0 {
		return refusalAnswer(refuse(http.StatusRequestEntityTooLarge, api.CodePluginLimit, "the request is not a certificate request of at most %d bytes", api.MaxCertCSR))
	}
	raw, err := io.ReadAll(io.LimitReader(req.Body, req.ContentLength))
	if err != nil {
		return refusalAnswer(refuse(http.StatusBadRequest, api.CodeEndpointRefused, "the request can't be read"))
	}
	var in struct {
		CSR string `json:"csr"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.CSR == "" {
		return refusalAnswer(refuse(http.StatusBadRequest, api.CodeEndpointRefused, "csr: is a PEM certificate request"))
	}
	body, _ := json.Marshal(struct {
		Service string `json:"service"`
		CSR     string `json:"csr"`
	}{r.m.Name, in.CSR})
	res, err := s.Call(ctx, r.env, "certs", Caller{Kind: api.PluginCallerDaemon}, api.PluginCallRequest{Method: "POST", Path: "/v1/internal/service-issue", Body: string(body)})
	var ref *Refusal
	switch {
	case errors.Is(err, ErrNotEnabled):
		return refusalAnswer(refuse(http.StatusConflict, api.CodePluginOff, "the environment's certificate manager (the plugin certs) is not turned on, and %s's certificate comes from it: turn it on with `wei plugin enable certs`, or \"Turn on certs\" in the web UI", r.m.Name))
	case errors.As(err, &ref):
		return refusalAnswer(ref)
	case err != nil:
		return refusalAnswer(refuse(http.StatusServiceUnavailable, api.CodePluginDown, "the certificate manager did not answer: %s", oneLine(err.Error(), 160)))
	}
	return &answer{Status: res.Status, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(res.Body)}
}

// ---- a person's or the daemon's call ----

// ErrOff and the like are the errors of Call that are not a refusal of the endpoint.
var (
	// ErrUnknown: no plugin of that name ships with this daemon.
	ErrUnknown = errors.New("no such plugin")
	// ErrNotEnabled: the plugin is not enabled in the environment.
	ErrNotEnabled = errors.New("the plugin is not enabled in the environment")
)

// Call makes one call of an http endpoint as a person or as the daemon. The result is the plugin's answer; the error is a *Refusal when the
// daemon did not let it through or could not reach the plugin, ErrUnknown or ErrNotEnabled otherwise.
func (s *Service) Call(ctx context.Context, env, plugin string, c Caller, in api.PluginCallRequest) (api.PluginCallResult, error) {
	if s.o.Registry.Get(plugin) == nil {
		return api.PluginCallResult{}, ErrUnknown
	}
	s.mu.Lock()
	r := s.rts[key(env, plugin)]
	on := s.data.Plugins[env][plugin] != nil
	s.mu.Unlock()
	if !on || r == nil {
		return api.PluginCallResult{}, ErrNotEnabled
	}
	body := []byte(in.Body)
	if in.BodyBase64 != "" {
		b, err := base64.StdEncoding.DecodeString(in.BodyBase64)
		if err != nil {
			return api.PluginCallResult{}, refuse(http.StatusBadRequest, api.CodeEndpointRefused, "body_base64 is not base64")
		}
		body = b
	}
	u, err := url.ParseRequestURI(in.Path)
	if err != nil {
		return api.PluginCallResult{}, refuse(http.StatusBadRequest, api.CodeEndpointRefused, "path is not a path")
	}
	req := &http.Request{Method: in.Method, URL: u, Header: http.Header{}}
	for k, v := range in.Headers {
		req.Header.Set(k, v)
	}
	if len(body) > 0 {
		req.Body = io.NopCloser(bytes.NewReader(body))
		req.ContentLength = int64(len(body))
	}
	// The API is not a data path: the sizes are the smaller of the endpoint's and MaxPluginCallBody.
	eps := slices.Clone(r.m.Endpoints)
	for i := range eps {
		eps[i].MaxRequest = min(eps[i].MaxRequest, api.MaxPluginCallBody)
		eps[i].MaxResponse = min(eps[i].MaxResponse, api.MaxPluginCallBody)
	}
	a, ref := s.dispatch(ctx, r, eps, c, req)
	s.count(r, a, ref)
	if ref != nil {
		return api.PluginCallResult{}, ref
	}
	res := api.PluginCallResult{Status: a.Status, Headers: map[string]string{}}
	for k, vs := range a.Header {
		res.Headers[k] = strings.Join(vs, ", ")
	}
	if utf8.Valid(a.Body) {
		res.Body = string(a.Body)
	} else {
		res.BodyBase64 = base64.StdEncoding.EncodeToString(a.Body)
	}
	return res, nil
}

// ThirdPartyCallbacksPerMinute bounds what a third-party plugin may ask of the daemon.
const ThirdPartyCallbacksPerMinute = 60

// noteCallbackRefused counts a call of a third-party plugin that was refused, and says so in the change log: once in a minute at most, with how many
// there were (a plugin that floods can't make the log grow). A refused call from a plugin is logged; a refused call to a plugin is a counter.
func (s *Service) noteCallbackRefused(r *rt, what string) {
	if r.p.Package == nil {
		return
	}
	r.dropMu.Lock()
	r.cbRefused++
	n, last := r.cbRefused, r.cbRefusedT
	say := last.IsZero() || s.now().Sub(last) >= time.Minute
	if say {
		r.cbRefused, r.cbRefusedT = 0, s.now()
	}
	r.dropMu.Unlock()
	if say {
		s.note(r.env, "callback-refused", r.m.Name, "daemon", api.OutcomeFailed, fmt.Sprintf("%d call(s) the plugin may not make (the first: %s)", n, oneLine(what, 80)))
	}
}
