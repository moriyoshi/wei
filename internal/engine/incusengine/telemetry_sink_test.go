package incusengine

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
	"github.com/moriyoshi/wei/internal/otlpintake"
	"github.com/moriyoshi/wei/internal/otlprouter"
)

// sinkSide is the plugin service as the router sees it: the sink the test says serves a machine, and what was delivered to it.
type sinkSide struct {
	mu  sync.Mutex
	on  map[string]bool // machines served
	got []otlprouter.Delivery
}

func (s *sinkSide) serve(machine string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.on == nil {
		s.on = map[string]bool{}
	}
	s.on[machine] = on
}

func (s *sinkSide) OTLPSinks(env, machine string) []otlprouter.Target {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on[machine] {
		return nil
	}
	return []otlprouter.Target{{Plugin: "imbh", Signals: map[otlprouter.Signal]int64{otlprouter.Logs: 1 << 20, otlprouter.Traces: 1 << 20, otlprouter.Metrics: 1 << 20}}}
}

func (s *sinkSide) DeliverOTLP(_ context.Context, d otlprouter.Delivery) otlprouter.Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, d)
	return otlprouter.Result{Status: 200}
}

func (s *sinkSide) delivered() []otlprouter.Delivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]otlprouter.Delivery(nil), s.got...)
}

// storeSink is a sink that is the test's own log store plugin: it serves every machine, and parses what it is delivered with the package that the
// plugin parses with (otlpintake), into the store the test reads from. The daemon decodes nothing; this is the other side of the router.
type storeSink struct {
	st logstore.Store
	mu sync.Mutex
	in map[logstore.Key]*otlpintake.Intake
}

func (s *storeSink) OTLPSinks(env, machine string) []otlprouter.Target {
	return []otlprouter.Target{{Plugin: "logs", Signals: map[otlprouter.Signal]int64{otlprouter.Logs: 1 << 20, otlprouter.Traces: 1 << 20, otlprouter.Metrics: 1 << 20}}}
}

func (s *storeSink) DeliverOTLP(ctx context.Context, d otlprouter.Delivery) otlprouter.Result {
	k := logstore.Key{Env: d.Env, Machine: d.Machine}
	s.mu.Lock()
	if s.in == nil {
		s.in = map[logstore.Key]*otlpintake.Intake{}
	}
	in := s.in[k]
	if in == nil {
		in = otlpintake.New(d.Env, d.Machine, time.Now)
		s.in[k] = in
	}
	s.mu.Unlock()
	res, err := in.Take(byte(d.Signal), d.JSON, d.Body)
	if err != nil {
		return otlprouter.Result{Status: 400}
	}
	if byte(d.Signal) == otlpintake.Logs {
		if len(res.Logs) > 0 {
			_, _, _ = s.st.Append(ctx, k, res.Logs, nil)
		}
	} else if t, ok := s.st.(logstore.Telemetry); ok && res.Data != nil {
		_ = t.IngestTelemetry(ctx, k, byte(d.Signal), res.Data)
	}
	return otlprouter.Result{Status: 200}
}

func withRouter(rt *otlprouter.Router) rigOpt { return func(o *Options) { o.OTLP = rt } }

// A daemon with no log store still takes a machine's OpenTelemetry for a sink plugin that serves it; with no sink it has no destination, and
// nothing listens in the machine (an application's connection is refused).
func TestTelemetryWithNoStoreNeedsASinkAndGoesToItUnread(t *testing.T) {
	rt := otlprouter.New(otlprouter.Options{Linger: -1})
	defer rt.Close()
	sinks := &sinkSide{}
	rt.Bind(sinks, sinks)
	r := newRig(t, withRouter(rt))
	r.put("shop", machineSpec("a"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "a").Instance

	telOn(t, r, "a")
	waitTel(t, r, "a", api.TelemetryNoDestination)
	st := telStatus(t, r, "a")
	if st.Reason == "" || len(st.Listen) != 0 {
		t.Fatalf("%+v", st)
	}
	if r.world.OTLPListening(inst) {
		t.Fatal("something listens in a machine nothing would keep the telemetry of")
	}
	if env := r.eng.telemetryShellEnv("shop", "a"); env != nil {
		t.Fatalf("a terminal is pointed at a receiver that is not there: %v", env)
	}
	if _, err := r.eng.SearchTraces(context.Background(), "shop", "a", logstore.TraceQuery{Limit: 1}); err == nil {
		t.Fatal("this daemon keeps no traces itself")
	}

	// A sink that serves the machine is a destination: the agent listens, and what the application sent is delivered as it was, even when it is no OTLP.
	sinks.serve("a", true)
	waitTel(t, r, "a", api.TelemetryListening)
	if env := r.eng.telemetryShellEnv("shop", "a"); env[telEndpointEnv] == "" {
		t.Fatalf("%v", env)
	}
	hostile := []byte{0xde, 0xad, 0xbe, 0xef, 0x00, 0xff, '{', '"'}
	if err := r.world.OTLPSend(inst, agentapi.OTLPFrameLogs, 0, hostile); err != nil {
		t.Fatal(err)
	}
	if err := r.world.OTLPSend(inst, agentapi.OTLPFrameTraces, agentapi.OTLPFlagJSON, []byte(`{"resourceSpans":[]}`)); err != nil {
		t.Fatal(err)
	}
	waitLogs(t, "two deliveries", func() bool { return len(sinks.delivered()) == 2 })
	got := sinks.delivered()
	if got[0].Env != "shop" || got[0].Machine != "a" || got[0].Source != "otlp" || got[0].Signal != otlprouter.Logs || got[0].JSON || !bytes.Equal(got[0].Body, hostile) {
		t.Fatalf("%+v", got[0])
	}
	if got[1].Signal != otlprouter.Traces || !got[1].JSON || string(got[1].Body) != `{"resourceSpans":[]}` {
		t.Fatalf("%+v", got[1])
	}
	waitLogs(t, "the counters", func() bool {
		st := telStatus(t, r, "a")
		n := int64(0)
		for _, c := range st.Sinks {
			n += c.Sent
		}
		return n == 2
	})
	st = telStatus(t, r, "a")
	if st.Taken.Requests != 2 || st.Taken.Bytes != int64(len(hostile)+len(`{"resourceSpans":[]}`)) || st.Taken.Logs != 0 {
		t.Fatalf("what was taken is counted from the frames, and nothing was decoded: %+v", st.Taken)
	}
	if st.Dropped != nil && st.Dropped.Invalid != 0 {
		t.Fatalf("the daemon decoded what it should not have: %+v", st.Dropped)
	}
	if len(st.Sinks) != 2 || st.Sinks[0].Plugin != "imbh" || st.Sinks[0].Machine != "a" {
		t.Fatalf("%+v", st.Sinks)
	}

	// The sink is no longer there: the agent stops listening.
	sinks.serve("a", false)
	waitTel(t, r, "a", api.TelemetryNoDestination)
	waitLogs(t, "the receiver to close", func() bool { return !r.world.OTLPListening(inst) })
}

// What a sink that is the log store keeps is what its own intake let through, and the daemon has nothing to do with it: the router hands it the bytes as they were
// sent, the guest's claim of another machine is the sink's to drop, and the reads of the daemon go to the same store.
func TestTelemetryGoesToTheSinkThatIsTheStoreAndIsReadBack(t *testing.T) {
	st := memstore.New(logstore.Options{})
	t.Cleanup(func() { _ = st.Close() })
	rt := otlprouter.New(otlprouter.Options{Linger: -1})
	defer rt.Close()
	sink := &storeSink{st: st}
	rt.Bind(sink, sink)
	r := newRig(t, withLogStore(st), withRouter(rt))
	r.put("shop", machineSpec("a"))
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	inst := r.machine("shop", "a").Instance
	telOn(t, r, "a")
	waitTel(t, r, "a", api.TelemetryListening)
	now := time.Now()
	body := jsonf(traceJSON, now.UnixNano(), now.Add(time.Second).UnixNano())
	if err := r.world.OTLPSend(inst, agentapi.OTLPFrameTraces, agentapi.OTLPFlagJSON, body); err != nil {
		t.Fatal(err)
	}
	waitLogs(t, "the store", func() bool {
		p, err := r.eng.SearchTraces(context.Background(), "shop", "a", logstore.TraceQuery{Limit: 10})
		return err == nil && len(p.Traces) == 1
	})
}
