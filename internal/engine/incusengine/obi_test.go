package incusengine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus/incustest"
	"github.com/moriyoshi/wei/internal/obi"
	"github.com/moriyoshi/wei/internal/obihost"
	"github.com/moriyoshi/wei/internal/otlprouter"
)

func init() { obiRetryUnsup = 50 * time.Millisecond }

func withOBI(c obihost.Controller) rigOpt { return func(o *Options) { o.OBI = c } }

// obiRig is a daemon with a sink that serves every machine of "shop" (it keeps what it was delivered) and a helper that is the test's.
func obiRig(t *testing.T, ctl obihost.Controller, specs ...api.MachineSpec) (*rig, *sinkSide) {
	t.Helper()
	rt := otlprouter.New(otlprouter.Options{Linger: -1})
	sinks := &sinkSide{}
	rt.Bind(sinks, sinks)
	r := newRig(t, withRouter(rt), withOBI(ctl))
	t.Cleanup(rt.Close)
	r.put("shop", specs...)
	r.ok(r.eng.Up(context.Background(), "shop", upReq()))
	for _, s := range specs {
		sinks.serve(string(s.Name), true)
	}
	return r, sinks
}

func ebpfSet(t *testing.T, r *rig, name string, on *bool) (api.TelemetryStatus, error) {
	t.Helper()
	return r.eng.SetMachineTelemetryEbpf(context.Background(), "shop", name, api.TelemetrySettings{Enabled: on})
}

func ebpfOn(t *testing.T, r *rig, name string) api.TelemetryStatus {
	t.Helper()
	on := true
	st, err := ebpfSet(t, r, name, &on)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func waitEbpf(t *testing.T, r *rig, name string, want api.TelemetryEbpfState) api.TelemetryEbpf {
	t.Helper()
	var got api.TelemetryEbpf
	defer func() {
		if t.Failed() {
			t.Logf("eBPF status: %+v", got)
		}
	}()
	waitLogs(t, "eBPF tracing "+string(want), func() bool {
		st := telStatus(t, r, name)
		if st.Ebpf == nil {
			return false
		}
		got = *st.Ebpf
		return got.State == want
	})
	_ = got
	return got
}

func helperSet(f *obihost.Fake) []obihost.Instance { w, _ := f.Want(); return w }

func post(t *testing.T, port int, path, token, ct string, body []byte) int {
	t.Helper()
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d%s", port, path), bytes.NewReader(body))
	req.Header.Set("Content-Type", ct)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// eBPF tracing is refused, naming the field, while telemetry is off; once telemetry is on the daemon names the container to the helper, with the PID that Incus
// reports for its init process and a token, and the status follows what the helper says. Turning it off, stopping the machine, and the daemon's end each
// leave nothing for the helper to run.
func TestOBIContainerIsGivenToTheHelperAndStopsWithTheMachine(t *testing.T) {
	h := &obihost.Fake{}
	r, _ := obiRig(t, h, machineSpec("a"))
	on := true
	if _, err := ebpfSet(t, r, "a", &on); err == nil || !strings.Contains(err.Error(), "telemetry") {
		t.Fatalf("eBPF tracing with telemetry off must be refused, naming telemetry: %v", err)
	}
	if st := telStatus(t, r, "a"); st.Ebpf == nil || st.Ebpf.Enabled || st.Ebpf.State != api.TelemetryEbpfOff {
		t.Fatalf("%+v", st.Ebpf)
	}
	telOn(t, r, "a")
	waitTel(t, r, "a", api.TelemetryListening)
	inst := r.machine("shop", "a").Instance
	r.inc.SetPid(inst, 4242)
	if st := ebpfOn(t, r, "a"); st.Ebpf == nil || !st.Ebpf.Enabled || st.Ebpf.Source != api.LogSourcePerson {
		t.Fatalf("%+v", st.Ebpf)
	}
	e := waitEbpf(t, r, "a", api.TelemetryEbpfTracing)
	if e.Mode != api.TelemetryEbpfContainer || e.Version == "" {
		t.Fatalf("%+v", e)
	}
	waitLogs(t, "the instance to be given to the helper", func() bool { return len(helperSet(h)) == 1 && helperSet(h)[0].Pid == 4242 })
	in := helperSet(h)[0]
	if in.Name != inst || len(in.Token) != 32 || in.Port < 1024 || in.Validate() != nil {
		t.Fatalf("what the helper was given: %+v", in)
	}
	if h.Lease() <= 0 {
		t.Fatal("no lease")
	}

	// The container restarted: Incus says another init process, the helper is given it (and so stops the old OBI).
	r.inc.SetPid(inst, 5151)
	r.eng.SetMachineTelemetry(context.Background(), "shop", "a", api.TelemetrySettings{Enabled: &on}) // pokes the reconcile
	waitLogs(t, "the new PID", func() bool { return len(helperSet(h)) == 1 && helperSet(h)[0].Pid == 5151 })

	// A stopped machine has nothing running for it.
	r.ok(r.eng.Halt(context.Background(), "shop", api.StoppingRequest{Parallel: true}))
	waitLogs(t, "the machine to stop", func() bool { return len(helperSet(h)) == 0 })
	waitEbpf(t, r, "a", api.TelemetryEbpfWaiting)
}

func TestOBIStopsWhenTelemetryOrTheSwitchGoesOffAndWhenTheDaemonStops(t *testing.T) {
	h := &obihost.Fake{}
	r, _ := obiRig(t, h, machineSpec("a"))
	telOn(t, r, "a")
	ebpfOn(t, r, "a")
	waitEbpf(t, r, "a", api.TelemetryEbpfTracing)
	waitLogs(t, "one instance", func() bool { return len(helperSet(h)) == 1 })

	// telemetry off: the switch stays as the person set it, and nothing runs
	off := false
	if _, err := r.eng.SetMachineTelemetry(context.Background(), "shop", "a", api.TelemetrySettings{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	e := waitEbpf(t, r, "a", api.TelemetryEbpfWaiting)
	if !e.Enabled || !strings.Contains(e.Reason, "telemetry") {
		t.Fatalf("%+v", e)
	}
	waitLogs(t, "the helper's set to be empty", func() bool { return len(helperSet(h)) == 0 })

	// telemetry on again: it comes back by itself
	telOn(t, r, "a")
	waitEbpf(t, r, "a", api.TelemetryEbpfTracing)

	// the switch off
	if _, err := ebpfSet(t, r, "a", &off); err != nil {
		t.Fatal(err)
	}
	waitEbpf(t, r, "a", api.TelemetryEbpfOff)
	waitLogs(t, "the helper's set to be empty", func() bool { return len(helperSet(h)) == 0 })

	// the person's choice is forgotten: the Vagrantfile's (none) applies
	if st, err := ebpfSet(t, r, "a", nil); err != nil || st.Ebpf.Source != api.LogSourceDefault {
		t.Fatalf("%+v %v", st.Ebpf, err)
	}

	// and the daemon's end stops it too, however it was on
	ebpfOn(t, r, "a")
	waitEbpf(t, r, "a", api.TelemetryEbpfTracing)
	before := h.Stopped
	r.stop()
	if h.Stopped <= before {
		t.Fatal("the daemon ended and did not tell the helper to stop")
	}
	if len(helperSet(h)) != 0 {
		t.Fatalf("something is left for the helper to run: %+v", helperSet(h))
	}
}

func TestOBIFromTheVagrantfile(t *testing.T) {
	on := true
	h := &obihost.Fake{}
	r, _ := obiRig(t, h, machineSpec("a", func(m *api.MachineSpec) { m.Telemetry, m.TelemetryEbpf = &on, &on }))
	e := waitEbpf(t, r, "a", api.TelemetryEbpfTracing)
	if e.Source != api.LogSourceProject {
		t.Fatalf("%+v", e)
	}
}

// Without the package that holds OBI the switch is refused, with a code, naming the package: no helper at all, a helper that can't be reached, and (for a virtual
// machine) no program. The daemon looks at each request, so installing the package later needs no restart.
func TestOBISwitchIsRefusedNamingThePackageWhenItIsNotInstalled(t *testing.T) {
	check := func(t *testing.T, r *rig, name string) {
		t.Helper()
		on := true
		_, err := ebpfSet(t, r, name, &on)
		var ee *engine.Error
		if !errors.As(err, &ee) || ee.Kind != engine.KindConflict || ee.Code != api.CodeObiNotInstalled || !strings.Contains(ee.Message, "wei-obi") {
			t.Fatalf("%v", err)
		}
		if st := telStatus(t, r, name); st.Ebpf == nil || st.Ebpf.Enabled {
			t.Fatalf("a refused switch changed the state: %+v", st.Ebpf)
		}
	}
	// no helper in this daemon
	r, _ := obiRig(t, nil, machineSpec("a"))
	telOn(t, r, "a")
	check(t, r, "a")
	r.stop()

	// a helper that is not there, and then the package is installed (no restart)
	h := &obihost.Fake{Unreachable: fmt.Errorf("%w at /run/wei-obi/obi.sock (install the wei-obi package, or start wei-obi.service): connection refused", obihost.ErrUnreachable)}
	r2, _ := obiRig(t, h, machineSpec("a"))
	telOn(t, r2, "a")
	check(t, r2, "a")
	h.SetUnreachable(nil)
	ebpfOn(t, r2, "a")
	waitEbpf(t, r2, "a", api.TelemetryEbpfTracing)
	// and it goes away again while it is on: the state says so, with the package
	h.SetUnreachable(fmt.Errorf("%w at /run/wei-obi/obi.sock (install the wei-obi package, or start wei-obi.service): connection refused", obihost.ErrUnreachable))
	if e := waitEbpf(t, r2, "a", api.TelemetryEbpfUnsupported); !strings.Contains(e.Reason, "wei-obi") {
		t.Fatalf("%+v", e)
	}
	r2.stop()

	// a virtual machine with no program on this computer
	old := obiLocate
	obiLocate = func() (obi.Program, error) { return obi.Program{}, obi.ErrNoProgram }
	t.Cleanup(func() { obiLocate = old })
	r3, _ := obiRig(t, &obihost.Fake{}, vmSpec("v"))
	telOn(t, r3, "v")
	check(t, r3, "v")
	// the container next to it is not asked for the program
	obiLocate = func() (obi.Program, error) { return fakeProgramValue(t), nil }
	ebpfOn(t, r3, "v")
	waitEbpf(t, r3, "v", api.TelemetryEbpfTracing)
}

func TestOBIHostThatCannotSaysWhyInTheState(t *testing.T) {
	h3 := &obihost.Fake{SupportText: "the kernel has no BTF type information (/sys/kernel/btf/vmlinux is missing); OBI needs it"}
	r3, _ := obiRig(t, h3, machineSpec("a"))
	telOn(t, r3, "a")
	ebpfOn(t, r3, "a")
	if e := waitEbpf(t, r3, "a", api.TelemetryEbpfUnsupported); !strings.Contains(e.Reason, "BTF") {
		t.Fatalf("%+v", e)
	}
}

func TestOBIFailureReasonAndRestartsAreShown(t *testing.T) {
	h := &obihost.Fake{}
	r, _ := obiRig(t, h, machineSpec("a"))
	telOn(t, r, "a")
	ebpfOn(t, r, "a")
	waitEbpf(t, r, "a", api.TelemetryEbpfTracing)
	inst := r.machine("shop", "a").Instance
	h.SetState(inst, obihost.Status{State: obihost.StateFailing, Reason: "exited: required capabilities are missing\x1b[31m", Restarts: 3})
	e := waitEbpf(t, r, "a", api.TelemetryEbpfFailing)
	if e.Restarts != 3 || !strings.Contains(e.Reason, "capabilities") || strings.ContainsRune(e.Reason, 0x1b) {
		t.Fatalf("%+v", e)
	}
}

// The listener tells the machines apart by the token alone, and passes what OBI sent to the sinks unread, whatever the body says about itself.
func TestOBIExportIsAttributedByTheTokenAndNotByWhatItSays(t *testing.T) {
	h := &obihost.Fake{}
	r, sinks := obiRig(t, h, machineSpec("a"), machineSpec("b"))
	for _, n := range []string{"a", "b"} {
		telOn(t, r, n)
		ebpfOn(t, r, n)
		waitEbpf(t, r, n, api.TelemetryEbpfTracing)
	}
	waitLogs(t, "both instances", func() bool { return len(helperSet(h)) == 2 })
	tokens := map[string]string{}
	var port int
	for _, in := range helperSet(h) {
		port = in.Port
		for _, n := range []string{"a", "b"} {
			if in.Name == r.machine("shop", n).Instance {
				tokens[n] = in.Token
			}
		}
	}
	if tokens["a"] == "" || tokens["b"] == "" || tokens["a"] == tokens["b"] {
		t.Fatalf("%v", tokens)
	}
	// the guest says in its resource that it is "b", the other machine, and in another service: it is a's token that counts
	forged := []byte(`{"resourceSpans":[{"resource":{"attributes":[{"key":"wei.machine","value":{"stringValue":"b"}},{"key":"wei.environment","value":{"stringValue":"other"}},{"key":"service.name","value":{"stringValue":"billing"}}]}}]}`)
	if code := post(t, port, "/v1/traces", tokens["a"], "application/json", forged); code != 200 {
		t.Fatalf("%d", code)
	}
	// opaque protobuf bytes: not read
	junk := []byte{0xde, 0xad, 0xbe, 0xef, 0x00}
	if code := post(t, port, "/v1/metrics", tokens["b"], "application/x-protobuf", junk); code != 200 {
		t.Fatalf("%d", code)
	}
	waitLogs(t, "two deliveries", func() bool { return len(sinks.delivered()) == 2 })
	got := sinks.delivered()
	for _, d := range got {
		switch d.Signal {
		case otlprouter.Traces:
			if d.Env != "shop" || d.Machine != "a" || !bytes.Equal(d.Body, forged) || !d.JSON || d.Source != "otlp" {
				t.Errorf("%+v", d)
			}
		case otlprouter.Metrics:
			if d.Env != "shop" || d.Machine != "b" || !bytes.Equal(d.Body, junk) || d.JSON {
				t.Errorf("%+v", d)
			}
		default:
			t.Errorf("%+v", d)
		}
	}
	// refused: no token, another token, a path that is not OBI's, a compressed body
	if code := post(t, port, "/v1/traces", "", "application/json", forged); code != 401 {
		t.Errorf("no token: %d", code)
	}
	if code := post(t, port, "/v1/traces", strings.Repeat("0", 32), "application/json", forged); code != 401 {
		t.Errorf("a token nobody has: %d", code)
	}
	if code := post(t, port, "/v1/logs", tokens["a"], "application/json", forged); code != 404 {
		t.Errorf("logs: %d", code)
	}
	if len(sinks.delivered()) != 2 {
		t.Errorf("a refused request was delivered")
	}
	// the token goes away with the switch
	off := false
	if _, err := ebpfSet(t, r, "a", &off); err != nil {
		t.Fatal(err)
	}
	waitLogs(t, "the token to stop working", func() bool { return post(t, port, "/v1/traces", tokens["a"], "application/json", forged) == 401 })
}

// fakeProgram makes the "program" the daemon would send to a machine: some bytes in a file, as obi.Locate would describe it.
func fakeProgram(t *testing.T) obi.Program {
	t.Helper()
	p := fakeProgramValue(t)
	old := obiLocate
	obiLocate = func() (obi.Program, error) { return p, nil }
	t.Cleanup(func() { obiLocate = old })
	return p
}

func fakeProgramValue(t *testing.T) obi.Program {
	t.Helper()
	body := bytes.Repeat([]byte("not really OBI "), 1<<17)
	path := filepath.Join(t.TempDir(), "obi")
	if err := os.WriteFile(path, body, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return obi.Program{Path: path, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]), Arch: "amd64"}
}

// A virtual machine's OBI is the guest agent's: the daemon opens a stream, sends the program the agent does not have, and the state is what the agent says.
func TestOBIVirtualMachineRunsInTheGuestAndStopsWithTheSwitch(t *testing.T) {
	prog := fakeProgram(t)
	h := &obihost.Fake{}
	r, _ := obiRig(t, h, vmSpec("v"))
	inst := r.machine("shop", "v").Instance
	telOn(t, r, "v")
	waitTel(t, r, "v", api.TelemetryListening)
	ebpfOn(t, r, "v")
	e := waitEbpf(t, r, "v", api.TelemetryEbpfTracing)
	if e.Mode != api.TelemetryEbpfVM {
		t.Fatalf("%+v", e)
	}
	opens := r.world.OBIOpens(inst)
	if len(opens) != 1 || opens[0].SHA256 != prog.SHA256 || opens[0].Size != prog.Size || opens[0].Version != obi.Version {
		t.Fatalf("%+v", opens)
	}
	if got := r.world.OBIBytesReceived(inst); got != prog.Size {
		t.Fatalf("the program was sent in %d bytes, not %d", got, prog.Size)
	}
	if !r.world.OBIRunning(inst) {
		t.Fatal("OBI does not run in the machine")
	}
	// nothing went to the helper for containers: a virtual machine is not its business
	if len(helperSet(h)) != 0 {
		t.Fatalf("%+v", helperSet(h))
	}
	off := false
	if _, err := ebpfSet(t, r, "v", &off); err != nil {
		t.Fatal(err)
	}
	waitLogs(t, "OBI to stop in the machine", func() bool { return !r.world.OBIRunning(inst) })
	// on again: the machine has the program, and nothing is sent
	before := r.world.OBIBytesReceived(inst)
	ebpfOn(t, r, "v")
	waitEbpf(t, r, "v", api.TelemetryEbpfTracing)
	if r.world.OBIBytesReceived(inst) != before {
		t.Fatal("the program was sent again to a machine that has it")
	}
}

func TestOBIVirtualMachineThatCannotSaysWhyAndAnOldAgentIsUnsupported(t *testing.T) {
	fakeProgram(t)
	r, _ := obiRig(t, &obihost.Fake{}, vmSpec("v"))
	inst := r.machine("shop", "v").Instance
	r.world.SetOBI(inst, incustest.OBIScript{Unsupported: "the kernel is 5.4; OBI needs 5.8 or newer"})
	telOn(t, r, "v")
	ebpfOn(t, r, "v")
	if e := waitEbpf(t, r, "v", api.TelemetryEbpfUnsupported); !strings.Contains(e.Reason, "5.4") {
		t.Fatalf("%+v", e)
	}
	r.world.SetOBI(inst, incustest.OBIScript{Fail: "the program did not match its checksum"})
	if e := waitEbpf(t, r, "v", api.TelemetryEbpfFailing); !strings.Contains(e.Reason, "checksum") {
		t.Fatalf("%+v", e)
	}
	r.world.SetOBI(inst, incustest.OBIScript{})
	r.world.OldOBI(true)
	waitEbpf(t, r, "v", api.TelemetryEbpfUnsupported)
}
