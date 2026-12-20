package incusengine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/incus/incustest"
	"github.com/moriyoshi/wei/internal/logstore"
)

func init() {
	telReconcileEvery = 20 * time.Millisecond
	telBackoffMin = 10 * time.Millisecond
	telBackoffMax = 50 * time.Millisecond
}

const (
	traceJSON = `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}},{"key":"wei.machine","value":{"stringValue":"liar"}}]},"scopeSpans":[{"scope":{"name":"lib"},"spans":[{"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708","name":"GET /cart","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d"}]}]}]}`
	logJSON   = `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"shop"}}]},"scopeLogs":[{"logRecords":[{"timeUnixNano":"%d","severityNumber":9,"body":{"stringValue":"hello from the app"},"traceId":"0102030405060708090a0b0c0d0e0f10","spanId":"0102030405060708"}]}]}]}`
)

func telOn(t *testing.T, r *rig, name string) api.TelemetryStatus {
	t.Helper()
	on := true
	st, err := r.eng.SetMachineTelemetry(context.Background(), "shop", name, api.TelemetrySettings{Enabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func telStatus(t *testing.T, r *rig, name string) api.TelemetryStatus {
	t.Helper()
	st, err := r.eng.MachineTelemetryStatus(context.Background(), "shop", name)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func waitTel(t *testing.T, r *rig, name string, want api.TelemetryState) {
	t.Helper()
	waitLogs(t, "telemetry "+string(want), func() bool { return telStatus(t, r, name).State == want })
}

func jsonf(format string, n ...any) []byte {
	b := []byte(fmt.Sprintf(format, n...))
	return b
}

func TestTelemetryIsOffAndNothingListensUntilTurnedOn(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	inst := r.machine("shop", "a").Instance
	st := telStatus(t, r, "a")
	if st.Enabled || st.State != api.TelemetryOff || st.Source != api.LogSourceDefault {
		t.Fatalf("%+v", st)
	}
	time.Sleep(80 * time.Millisecond)
	if r.world.OTLPListening(inst) {
		t.Fatal("something listens while telemetry is off")
	}
	if err := r.world.OTLPSend(inst, agentapi.OTLPFrameLogs, agentapi.OTLPFlagJSON, nil); !errors.Is(err, incustest.ErrNothingListens) {
		t.Fatal(err)
	}
	if got := telOn(t, r, "a"); !got.Enabled || got.Source != api.LogSourcePerson {
		t.Fatalf("%+v", got)
	}
	waitTel(t, r, "a", api.TelemetryListening)
	if !r.world.OTLPListening(inst) {
		t.Fatal("nothing listens")
	}
	off := false
	if _, err := r.eng.SetMachineTelemetry(context.Background(), "shop", "a", api.TelemetrySettings{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	waitLogs(t, "the stream to end", func() bool { return !r.world.OTLPListening(inst) })
}

func TestTelemetryIsKeptAndFoundByTheMachineTheDaemonKnows(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	inst := r.machine("shop", "a").Instance
	telOn(t, r, "a")
	waitTel(t, r, "a", api.TelemetryListening)
	now := time.Now()
	if err := r.world.OTLPSend(inst, agentapi.OTLPFrameTraces, agentapi.OTLPFlagJSON, jsonf(traceJSON, now.UnixNano(), now.Add(time.Second).UnixNano())); err != nil {
		t.Fatal(err)
	}
	if err := r.world.OTLPSend(inst, agentapi.OTLPFrameLogs, agentapi.OTLPFlagJSON, jsonf(logJSON, now.UnixNano())); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	waitLogs(t, "the trace", func() bool {
		p, err := r.eng.SearchTraces(ctx, "shop", "a", logstore.TraceQuery{Limit: 10})
		return err == nil && len(p.Traces) == 1
	})
	tr, err := r.eng.GetTrace(ctx, "shop", "a", "0102030405060708090a0b0c0d0e0f10")
	if err != nil || len(tr.Spans) != 1 {
		t.Fatalf("%+v %v", tr, err)
	}
	if got := tr.Spans[0].Resource["wei.machine"]; got != "a" {
		t.Errorf("the machine on the span is %q: the guest's claim stood", got)
	}
	waitLogs(t, "the log record", func() bool {
		return len(entries(texts(t, r, "a", func(q logstore.Query) logstore.Query { q.Filter.Source = api.LogFromOTLP; return q }))) == 1
	})
	recs := texts(t, r, "a", func(q logstore.Query) logstore.Query { q.Filter.Trace = "0102030405060708090a0b0c0d0e0f10"; return q })
	if len(recs) != 1 || recs[0].TraceID == "" || recs[0].Source != api.LogFromOTLP {
		t.Fatalf("%+v", recs)
	}
	st := telStatus(t, r, "a")
	// The daemon counts frames and decodes nothing: the items are the sink's to count.
	if st.Taken.Requests < 2 || st.Taken.Spans != 0 || st.Taken.Logs != 0 {
		t.Errorf("%+v", st.Taken)
	}
	// Garbage is the sink's to refuse (here a sink that is the test's own intake), and does not end the stream.
	_ = r.world.OTLPSend(inst, agentapi.OTLPFrameTraces, agentapi.OTLPFlagJSON, []byte("{nope"))
	waitLogs(t, "the garbage to be taken", func() bool { return telStatus(t, r, "a").Taken.Requests >= 3 })
	if telStatus(t, r, "a").State != api.TelemetryListening {
		t.Error("garbage ended the stream")
	}
}

func TestAnAgentThatCannotListenIsFailingWithTheReason(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	inst := r.machine("shop", "a").Instance
	r.world.OTLPPortTaken(inst, true)
	telOn(t, r, "a")
	waitTel(t, r, "a", api.TelemetryFailing)
	if st := telStatus(t, r, "a"); st.Reason == "" {
		t.Errorf("%+v", st)
	}
}

func TestAnOldAgentIsUnsupported(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	r.world.OldOTLP(true)
	telOn(t, r, "a")
	waitTel(t, r, "a", api.TelemetryUnsupported)
}

func TestSettingLogsKeepsTheTelemetryChoice(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	telOn(t, r, "a")
	logsOn(t, r, "a", false)
	if st := telStatus(t, r, "a"); !st.Enabled || st.Source != api.LogSourcePerson {
		t.Fatalf("turning logs on lost the telemetry choice: %+v", st)
	}
	off := false
	if _, err := r.eng.SetMachineLogs(context.Background(), "shop", "a", api.LogSettings{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if st := telStatus(t, r, "a"); !st.Enabled {
		t.Fatalf("turning logs off lost the telemetry choice: %+v", st)
	}
}

func TestTheVagrantfilesTelemetryAppliesAtUp(t *testing.T) {
	on := true
	spec := machineSpec("a")
	spec.Telemetry = &on
	r, _ := logsRig(t, spec)
	st := telStatus(t, r, "a")
	if !st.Enabled || st.Source != api.LogSourceProject {
		t.Fatalf("%+v", st)
	}
	waitTel(t, r, "a", api.TelemetryListening)
}

// terminalEnv opens a terminal of the machine and returns the environment the shell was started with.
func terminalEnv(t *testing.T, r *rig, name string) map[string]string {
	t.Helper()
	var mu sync.Mutex
	var env map[string]string
	r.inc.SetExecHandler(func(c context.Context, inst string, spec incusExecSpec, eio incusExecIO) (int, error) {
		if spec.Interactive {
			mu.Lock()
			env = spec.Env
			mu.Unlock()
		}
		return 0, nil
	})
	pr, pw := io.Pipe()
	defer pw.Close()
	if _, err := r.eng.Terminal(context.Background(), "shop", name, api.TerminalSize{Cols: 80, Rows: 24}, &rw{r: pr, w: &syncBuf{}}, nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if env == nil {
		t.Fatal("no shell was started")
	}
	return env
}

func TestATerminalPointsOpenTelemetryAtTheAgentOnlyWhileTelemetryIsOn(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	off := terminalEnv(t, r, "a")
	for _, k := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_PROTOCOL"} {
		if v, has := off[k]; has {
			t.Errorf("telemetry is off and the shell has %s=%s", k, v)
		}
	}
	telOn(t, r, "a")
	waitTel(t, r, "a", api.TelemetryListening)
	on := terminalEnv(t, r, "a")
	if on["OTEL_EXPORTER_OTLP_ENDPOINT"] != "http://127.0.0.1:4318" || on["OTEL_EXPORTER_OTLP_PROTOCOL"] != "http/protobuf" {
		t.Errorf("telemetry is on: %v", on)
	}
	if on["HOME"] == "" || on["TERM"] == "" {
		t.Errorf("the rest of the environment is gone: %v", on)
	}
	disable := false
	if _, err := r.eng.SetMachineTelemetry(context.Background(), "shop", "a", api.TelemetrySettings{Enabled: &disable}); err != nil {
		t.Fatal(err)
	}
	if again := terminalEnv(t, r, "a"); again["OTEL_EXPORTER_OTLP_ENDPOINT"] != "" {
		t.Errorf("turned off again: %v", again)
	}
}

func TestATerminalOfAMachineWhoseAgentCannotTakeTelemetryGetsNoVariables(t *testing.T) {
	r, _ := logsRig(t, machineSpec("a"))
	r.world.OldOTLP(true)
	telOn(t, r, "a")
	waitTel(t, r, "a", api.TelemetryUnsupported)
	if env := terminalEnv(t, r, "a"); env["OTEL_EXPORTER_OTLP_ENDPOINT"] != "" || env["OTEL_EXPORTER_OTLP_PROTOCOL"] != "" {
		t.Errorf("%v", env)
	}
}
