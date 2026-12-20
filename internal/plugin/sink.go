package plugin

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/otlprouter"
)

// This file is the plugin service's side of the daemon's OpenTelemetry router (internal/otlprouter): which plugins are sinks for a machine, and the
// delivery of a request to one (.agents/docs/design/observability-plugins.md, "O1 as built"). A delivery is the daemon calling an endpoint of the
// plugin's own manifest (an http POST for the daemon alone, at OTLP's path), by the one path every call takes (dispatch): the manifest's method, path
// and size limits, the endpoint's rate and the accepted permission all apply, and the plugin is told who calls and from which machine in headers that
// only the daemon sets. The body is the guest's, and nothing here reads it.

var (
	_ otlprouter.Sinks     = (*Service)(nil)
	_ otlprouter.Deliverer = (*Service)(nil)
)

// OTLPSinks implements otlprouter.Sinks: the enabled plugins of the environment that are sinks, whose OTLP permission a person accepted, that are not
// in the state error (they would not be tried again), and whose machine scope has the machine (a built-in plugin serves every machine; a third party
// the machines the person chose).
func (s *Service) OTLPSinks(env, machine string) []otlprouter.Target {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []otlprouter.Target
	for _, r := range s.rts {
		if r.env != env || r.m.OTLPSink == nil || s.data.Plugins[env][r.m.Name] == nil || r.state == api.PluginError {
			continue
		}
		if !s.grantedLocked(env, r.m.Name, permOTLPSink(*r.m.OTLPSink)) || !s.machineInScopeLocked(r, machine) {
			continue
		}
		t := otlprouter.Target{Plugin: r.m.Name, Signals: map[otlprouter.Signal]int64{}}
		for sig, name := range map[otlprouter.Signal]string{otlprouter.Logs: r.m.OTLPSink.Logs, otlprouter.Traces: r.m.OTLPSink.Traces, otlprouter.Metrics: r.m.OTLPSink.Metrics} {
			if ep, ok := r.m.EndpointNamed(name); ok && name != "" {
				t.Signals[sig] = ep.MaxRequest
			}
		}
		if len(t.Signals) > 0 {
			out = append(out, t)
		}
	}
	return out
}

// DeliverOTLP implements otlprouter.Deliverer.
func (s *Service) DeliverOTLP(ctx context.Context, d otlprouter.Delivery) otlprouter.Result {
	s.mu.Lock()
	r := s.rts[key(d.Env, d.Plugin)]
	on := s.data.Plugins[d.Env][d.Plugin] != nil
	var sink *OTLPSink
	if r != nil {
		sink = r.m.OTLPSink
	}
	ok := on && sink != nil && r.state != api.PluginError && s.grantedLocked(d.Env, d.Plugin, permOTLPSink(*sink)) && s.machineInScopeLocked(r, d.Machine)
	s.mu.Unlock()
	if !ok {
		return otlprouter.Result{Gone: true, Err: "the plugin " + clipText(d.Plugin) + " is not a sink for this machine now (turned off, or its permission or machines changed)"}
	}
	ep, found := r.m.EndpointNamed(sink.Endpoint(d.Signal.Name()))
	if !found {
		return otlprouter.Result{Gone: true, Err: "the plugin " + clipText(d.Plugin) + " takes no " + d.Signal.Name()}
	}
	ct := "application/x-protobuf"
	if d.JSON {
		ct = "application/json"
	}
	u, _ := url.ParseRequestURI(ep.Path)
	req := &http.Request{Method: http.MethodPost, URL: u, Header: http.Header{"Content-Type": {ct}}, ContentLength: int64(len(d.Body)), Body: io.NopCloser(bytes.NewReader(d.Body))}
	c := Caller{Kind: api.PluginCallerDaemon, Machine: d.Machine, Source: d.Source, Headers: sink.Headers}
	a, ref := s.dispatch(ctx, r, r.m.Endpoints, c, req)
	s.count(r, a, ref)
	switch {
	case ref != nil && ref.Code == api.CodePluginDown:
		return otlprouter.Result{Status: ref.Status, Down: true, Err: oneLine(ref.Message, 200)}
	case ref != nil:
		return otlprouter.Result{Status: ref.Status, Err: oneLine(ref.Message, 200)}
	}
	res := otlprouter.Result{Status: a.Status}
	if v := a.Header.Get("Retry-After"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < 3600 {
			res.RetryAfter = time.Duration(n) * time.Second
		}
	}
	return res
}
