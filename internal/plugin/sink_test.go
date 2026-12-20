package plugin_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/otlprouter"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/testsink"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcev1 "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"
)

// sinkRig is a plugin service with the test sink in its registry and a router bound to it: the daemon's pieces for OpenTelemetry, with the plugin's
// own code running in this process (the stub engine).
type sinkRig struct {
	*rig
	router *otlprouter.Router
}

func newSinkRig(t *testing.T) *sinkRig {
	t.Helper()
	p := testsink.Plugin(func() ([]byte, string, error) { return []byte("img"), "abcdef0123456789", nil })
	reg, err := plugin.NewRegistry(p)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, eng: newStub(t, reg), vol: &stubVolumes{}, reg: reg, dir: t.TempDir()}
	router := otlprouter.New(otlprouter.Options{Linger: -1, BackoffMin: 5 * time.Millisecond, BackoffMax: 20 * time.Millisecond})
	r.open(func(o *plugin.Options) { o.SinkStats = router.PluginStats })
	router.Bind(r.svc, r.svc)
	t.Cleanup(router.Close)
	return &sinkRig{rig: r, router: router}
}

func (s *sinkRig) enableSink() {
	s.t.Helper()
	m, _ := s.svc.Manifest(testsink.Name)
	if _, err := s.svc.Set(context.Background(), "shop", testsink.Name, api.PluginSetRequest{Enabled: true, Accept: m.Hash}, "person"); err != nil {
		s.t.Fatal(err)
	}
	s.eng.setMachines(running("web"), running("db"))
	s.wait("the sink running", func() bool {
		v, _ := s.svc.View(context.Background(), "shop", testsink.Name)
		return v.State == api.PluginRunning
	})
}

func (s *sinkRig) received() testsink.Received {
	s.t.Helper()
	res, err := s.svc.Call(context.Background(), "shop", testsink.Name, person, api.PluginCallRequest{Method: "GET", Path: "/v1/received"})
	if err != nil || res.Status != 200 {
		s.t.Fatalf("%+v %v", res, err)
	}
	var out testsink.Received
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil {
		s.t.Fatal(err)
	}
	return out
}

func (s *sinkRig) mode(m testsink.Mode) {
	s.t.Helper()
	b, _ := json.Marshal(m)
	if res, err := s.svc.Call(context.Background(), "shop", testsink.Name, person, api.PluginCallRequest{Method: "PUT", Path: "/v1/mode", Body: string(b)}); err != nil || res.Status != 200 {
		s.t.Fatalf("%+v %v", res, err)
	}
}

func (s *sinkRig) waitFor(what string, ok func() bool) {
	s.t.Helper()
	for i := 0; i < 250; i++ {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.t.Fatalf("timed out waiting for %s", what)
}

func str(k, v string) *commonv1.KeyValue {
	return &commonv1.KeyValue{Key: k, Value: &commonv1.AnyValue{Value: &commonv1.AnyValue_StringValue{StringValue: v}}}
}

// logsBody is an application's OTLP logs request whose resource claims to be another machine and carries a `wei.` attribute of its own.
func logsBody(t *testing.T, service string) []byte {
	t.Helper()
	b, err := proto.Marshal(&logsv1.LogsData{ResourceLogs: []*logsv1.ResourceLogs{{
		Resource: &resourcev1.Resource{Attributes: []*commonv1.KeyValue{str("service.name", service), str("wei.machine", "somebody-else"), str("wei.environment", "elsewhere")}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestOnlyAnEnabledAcceptedSinkThatServesTheMachineIsATarget(t *testing.T) {
	s := newSinkRig(t)
	if got := s.svc.OTLPSinks("shop", "web"); len(got) != 0 {
		t.Fatalf("a sink that is off is a target: %+v", got)
	}
	s.enableSink()
	got := s.svc.OTLPSinks("shop", "web")
	if len(got) != 1 || got[0].Plugin != testsink.Name || len(got[0].Signals) != 3 || got[0].Signals[otlprouter.Logs] != 8<<20 {
		t.Fatalf("%+v", got)
	}
	if other := s.svc.OTLPSinks("another-env", "web"); len(other) != 0 {
		t.Fatalf("a sink of one environment serves another: %+v", other)
	}
	v, _ := s.svc.View(context.Background(), "shop", testsink.Name)
	if v.Manifest.OTLPSink == nil || v.Manifest.OTLPSink.Logs != "ingest-logs" {
		t.Fatalf("%+v", v.Manifest.OTLPSink)
	}
	var perm *api.PluginPermission
	for i := range v.Manifest.Permissions {
		if v.Manifest.Permissions[i].Kind == api.PermissionOTLPSink {
			perm = &v.Manifest.Permissions[i]
		}
	}
	if perm == nil || perm.ID != "otlp-sink:logs+traces+metrics" {
		t.Fatalf("%+v", v.Manifest.Permissions)
	}
	// Turned off, it is no target and a delivery is dropped as gone.
	if _, err := s.svc.Set(context.Background(), "shop", testsink.Name, api.PluginSetRequest{Enabled: false}, "person"); err != nil {
		t.Fatal(err)
	}
	if got := s.svc.OTLPSinks("shop", "web"); len(got) != 0 {
		t.Fatalf("a sink that was turned off is a target: %+v", got)
	}
	if res := s.svc.DeliverOTLP(context.Background(), otlprouter.Delivery{Env: "shop", Plugin: testsink.Name, Machine: "web", Source: "otlp", Signal: otlprouter.Logs, Body: []byte("x")}); !res.Gone {
		t.Fatalf("%+v", res)
	}
}

// The whole path of the contract: the router hands bytes the daemon did not read to the plugin service, which calls the plugin's endpoint as the
// daemon with the identity in headers; the sink stamps it and drops what the guest claimed.
func TestADeliveryCarriesTheIdentityInHeadersAndTheSinkStampsIt(t *testing.T) {
	s := newSinkRig(t)
	s.enableSink()
	body := logsBody(t, "shop-app")
	if n := s.router.Submit("shop", "web", "otlp", otlprouter.Logs, false, body); n != 1 {
		t.Fatal(n)
	}
	s.waitFor("the delivery", func() bool { return s.received().Total == 1 })
	got := s.received()
	d := got.Deliveries[0]
	if got.Violations != 0 || len(d.Violations) != 0 {
		t.Fatalf("the contract was not met: %+v", d.Violations)
	}
	if d.Caller != "daemon" || d.Environment != "shop" || d.Machine != "web" || d.Source != "otlp" || d.Signal != "logs" || d.ContentType != "application/x-protobuf" {
		t.Fatalf("%+v", d)
	}
	if d.Bytes != len(body) {
		t.Fatalf("the sink got %d bytes of %d", d.Bytes, len(body))
	}
	if d.GuestWei != 2 || len(d.Resources) != 1 {
		t.Fatalf("the guest's two wei.* attributes are dropped: %+v", d)
	}
	r := d.Resources[0]
	if r["service.name"] != "shop-app" || r["wei.machine"] != "web" || r["wei.environment"] != "shop" || r["wei.log.source"] != "otlp" || len(r) != 4 {
		t.Fatalf("the guest's claim of another machine survived, or the stamp is wrong: %+v", r)
	}
	// The card says what was delivered, by machine and signal.
	v, _ := s.svc.View(context.Background(), "shop", testsink.Name)
	if len(v.Sink) != 1 || v.Sink[0].Machine != "web" || v.Sink[0].Signal != "logs" || v.Sink[0].Sent != 1 || v.Sink[0].Bytes != int64(len(body)) {
		t.Fatalf("%+v", v.Sink)
	}
	// OTLP/JSON goes as JSON, and a body that is not OTLP is refused by the sink, which is the one that reads it: counted as failed, not retried.
	s.router.Submit("shop", "db", "otlp", otlprouter.Traces, true, []byte(`{"resourceSpans":[{"resource":{"attributes":[{"key":"wei.machine","value":{"stringValue":"x"}},{"key":"k","value":{"stringValue":"v"}}]}}]}`))
	s.router.Submit("shop", "db", "otlp", otlprouter.Metrics, false, []byte{0xff, 0xff, 0xff, 0xff, 0x0f})
	s.waitFor("both settled", func() bool { return s.received().Total == 3 })
	for _, c := range s.router.MachineStats("shop", "db") {
		switch c.Signal {
		case "traces":
			if c.Sent != 1 {
				t.Fatalf("%+v", c)
			}
		case "metrics":
			if c.Failed != 1 || c.Sent != 0 || c.Retries != 0 {
				t.Fatalf("%+v", c)
			}
		}
	}
	for _, d := range s.received().Deliveries {
		if d.ContentType == "application/json" && (d.GuestWei != 1 || d.Resources[0]["wei.machine"] != "db" || d.Resources[0]["k"] != "v") {
			t.Fatalf("%+v", d)
		}
	}
}

// A sink that is busy or away is tried again: nothing is lost while it is, and the counters say so.
func TestADeliveryIsRetriedWhileTheSinkIsBusyOrDown(t *testing.T) {
	s := newSinkRig(t)
	s.enableSink()
	s.mode(testsink.Mode{Status: 503, Count: 2})
	s.router.Submit("shop", "web", "otlp", otlprouter.Logs, false, logsBody(t, "a"))
	s.waitFor("the delivery after two refusals", func() bool {
		for _, c := range s.router.MachineStats("shop", "web") {
			return c.Sent == 1 && c.Retries == 2
		}
		return false
	})
	if got := s.received(); got.Refused != 2 || got.Total != 3 || got.Violations != 0 {
		t.Fatalf("%+v", got)
	}
	// The plugin stops (the machines stop): a call is plugin_down, which the router retries, and it is delivered when the plugin is back.
	s.eng.setMachines()
	s.waitFor("stopped", func() bool {
		v, _ := s.svc.View(context.Background(), "shop", testsink.Name)
		return v.State == api.PluginStopped
	})
	res := s.svc.DeliverOTLP(context.Background(), otlprouter.Delivery{Env: "shop", Plugin: testsink.Name, Machine: "web", Source: "otlp", Signal: otlprouter.Logs, Body: []byte("x")})
	if !res.Down || res.Status != 503 {
		t.Fatalf("%+v", res)
	}
	s.router.Submit("shop", "web", "otlp", otlprouter.Logs, false, logsBody(t, "b"))
	s.eng.setMachines(running("web"))
	s.waitFor("delivered after the plugin came back", func() bool {
		for _, c := range s.router.MachineStats("shop", "web") {
			return c.Sent == 2
		}
		return false
	})
}

// The permission a person accepted is what lets the daemon call the endpoint: without it a delivery is refused by the dispatcher, and the endpoint is
// the daemon's alone: no person, machine or AI agent can call it.
func TestTheSinkEndpointsAreForTheDaemonAndNeedThePermission(t *testing.T) {
	s := newSinkRig(t)
	s.enableSink()
	for _, c := range []plugin.Caller{person, {Kind: api.PluginCallerMachine, Machine: "web"}, {Kind: api.PluginCallerMCP, Machine: "web"}} {
		_, err := s.svc.Call(context.Background(), "shop", testsink.Name, c, api.PluginCallRequest{Method: "POST", Path: "/v1/logs", Body: "x"})
		ref, ok := err.(*plugin.Refusal)
		if !ok || ref.Status != 403 {
			t.Errorf("a %s called the sink's endpoint: %v", c.Kind, err)
		}
	}
	// A person who read the manifest before it grew a sink has not accepted the permission: the record's permissions are what is checked.
	v, _ := s.svc.View(context.Background(), "shop", testsink.Name)
	if !strings.Contains(strings.Join(v.AcceptedPermissions, ","), "otlp-sink:logs+traces+metrics") {
		t.Fatalf("%+v", v.AcceptedPermissions)
	}
}
