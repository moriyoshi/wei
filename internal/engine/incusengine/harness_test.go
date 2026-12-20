package incusengine

import (
	"context"
	"math/rand"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/incus/incustest"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/operation"
	"github.com/moriyoshi/wei/internal/state"
)

// rig is a daemon's worth of pieces over a fake Incus: the state directory,
// operation manager, guests (World) and engine. restart builds a new engine
// and operation manager on the same state directory, Incus and guests, as a
// daemon restart would.
type rig struct {
	t     *testing.T
	dir   string
	inc   *incustest.Fake
	world *incustest.World
	st    *state.Store
	ops   *operation.Manager
	eng   *Engine
	cl    *changelog.Log // the change log of the engine (in memory)

	mu   sync.Mutex
	busy map[string]bool // host ports something else listens on
	// sshBase is where this rig's engine starts to look for the SSH forward's port: a random one, so that the tests
	// do not depend on what listens at 2222 on the computer (another test binary, a developer's ssh).
	sshBase int
}

var hostProbe = machine.HostProbe(nil)

type rigOpt func(*Options)

func newRig(t *testing.T, opts ...rigOpt) *rig {
	t.Helper()
	r := &rig{t: t, dir: filepath.Join(t.TempDir(), "state"), inc: incustest.New(), busy: map[string]bool{}, sshBase: 20000 + rand.Intn(40000)}
	r.inc.AddRemoteImage(box.Remotes["images"].URL, "debian/13/cloud", "container")
	r.inc.AddRemoteImage(box.Remotes["images"].URL, "debian/13/cloud", "virtual-machine")
	r.world = incustest.NewWorld(r.inc)
	r.cl, _ = changelog.Open(changelog.Options{})
	r.start(opts...)
	t.Cleanup(r.stop)
	return r
}

func (r *rig) options(opts ...rigOpt) Options {
	o := Options{
		Incus: r.inc, Agents: r.world.Provider(), Ops: r.ops, Store: r.st,
		SSHPortBase: r.sshBase, Changes: r.cl, USBSerial: r.inc.USBSerialOf,
		Config:   config.Config{ForwardAddress: "127.0.0.1"},
		Reserved: func(ip string, port int, proto string) bool { return port == 8443 || port == 17000 },
		// The engine's forwards really listen on the host, so a port that
		// something else holds (another test binary, a developer's ssh at
		// 2222) must be seen as taken, as the real engine sees it, and the
		// engine plans another. Otherwise the tests need 2222 to be free.
		PortInUse: func(ip string, port int, proto string) bool {
			r.mu.Lock()
			busy := r.busy[ip+":"+itoa(port)]
			r.mu.Unlock()
			return busy || hostProbe.InUse(ip, port, proto)
		},
		PrepareFolder: func(api.SyncedFolder, api.Owner) error { return nil },
		StopTimeout:   time.Second, PollInterval: 5 * time.Millisecond, ResyncEvery: 300 * time.Millisecond,
		ServerEvery: 50 * time.Millisecond, RetryInterval: 20 * time.Millisecond,
		UndoWait: 300 * time.Millisecond, UndoPoll: 20 * time.Millisecond,
		RebootGrace: 500 * time.Millisecond, MinResyncGap: 5 * time.Millisecond, BusyWait: 2 * time.Second, BusyPoll: 10 * time.Millisecond,
		// The sampler of what the machines use is for the tests that want it
		// (metrics_test.go): the others count Incus's calls.
		MetricsEvery: -1,
	}
	for _, f := range opts {
		f(&o)
	}
	return o
}

func (r *rig) start(opts ...rigOpt) {
	r.t.Helper()
	var err error
	if r.st, err = state.Open(r.dir); err != nil {
		r.t.Fatal(err)
	}
	if r.ops, err = operation.Open(operation.Options{Store: r.st}); err != nil {
		r.t.Fatal(err)
	}
	if r.eng, err = New(r.options(opts...)); err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.eng.WaitSynced(ctx); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) stop() {
	if r.eng != nil {
		r.eng.BeginShutdown()
		// Operations still running at this point are left running on disk,
		// for the next start to resume; no need to wait long for them.
		sctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_ = r.ops.Shutdown(sctx)
		r.eng.Close()
		r.eng = nil
	}
}

// restart simulates the daemon stopping and starting again.
func (r *rig) restart(opts ...rigOpt) {
	r.t.Helper()
	r.stop()
	r.start(opts...)
	r.ops.Recover()
}

func (r *rig) setBusy(ip string, port int, v bool) {
	r.mu.Lock()
	r.busy[ip+":"+itoa(port)] = v
	r.mu.Unlock()
}

func itoa(n int) string { return strings.TrimSpace(strings.Repeat(" ", 0) + intToString(n)) }

func intToString(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// machineSpec builds a container machine spec.
func machineSpec(name string, mut ...func(*api.MachineSpec)) api.MachineSpec {
	m := api.NewMachineSpec(api.Name(name), "images:debian/13/cloud")
	for _, f := range mut {
		f(&m)
	}
	return m
}

func shellProv(name, script string, mut ...func(*api.ShellProvisioner)) api.ProvisionerSpec {
	p := api.NewShellProvisioner(api.ProvisionerName(name), script)
	for _, f := range mut {
		f(&p)
	}
	return api.ProvisionerSpec{Shell: &p}
}

// put stores an environment of the given machines.
func (r *rig) put(env string, machines ...api.MachineSpec) {
	r.t.Helper()
	spec := api.EnvironmentSpec{ProjectPath: "/home/u/proj", Owner: api.Owner{UID: 1000, GID: 1000}, Machines: machines}
	if _, err := r.eng.PutEnvironment(context.Background(), env, spec); err != nil {
		r.t.Fatal(err)
	}
}

// wait waits for an operation to finish.
func (r *rig) wait(op api.Operation, err error) api.Operation {
	r.t.Helper()
	if err != nil {
		r.t.Fatalf("starting the operation: %v", err)
	}
	return r.waitID(op.ID)
}

func (r *rig) waitID(id string) api.Operation {
	r.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		op, err := r.ops.Get(id)
		if err != nil {
			r.t.Fatal(err)
		}
		if op.Status != api.OpRunning {
			return op
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.t.Fatalf("operation %s did not finish", id)
	return api.Operation{}
}

func (r *rig) ok(op api.Operation, err error) api.Operation {
	r.t.Helper()
	op = r.wait(op, err)
	if op.Status != api.OpSucceeded {
		r.t.Fatalf("operation %s %s: %s", op.Action, op.Status, op.Error)
	}
	return op
}

// until polls cond.
func until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (r *rig) machine(env, name string) api.Machine {
	r.t.Helper()
	m, err := r.eng.GetMachine(context.Background(), env, name)
	if err != nil {
		r.t.Fatal(err)
	}
	return m
}

// output returns what an operation printed for a provisioner.
func (r *rig) output(id, prov string) string {
	r.t.Helper()
	s, err := r.ops.Stream(id, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	defer s.Close()
	done, cancel := context.WithCancel(context.Background())
	cancel()
	var sb strings.Builder
	for {
		ev, err := s.Next(done)
		if err != nil {
			return sb.String()
		}
		if ev.Kind != "output" {
			continue
		}
		var oe api.OperationEvent
		if jsonUnmarshal(ev.Data, &oe) == nil && string(oe.Provisioner) == prov {
			sb.Write(oe.Data)
		}
	}
}

// steps returns the step messages of an operation, one per line.
func (r *rig) steps(id string) string {
	r.t.Helper()
	s, err := r.ops.Stream(id, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	defer s.Close()
	done, cancel := context.WithCancel(context.Background())
	cancel()
	var sb strings.Builder
	for {
		ev, err := s.Next(done)
		if err != nil {
			return sb.String()
		}
		var oe api.OperationEvent
		if ev.Kind == "step" && jsonUnmarshal(ev.Data, &oe) == nil {
			sb.WriteString(oe.Message + "\n")
		}
	}
}

// plantRunning leaves an operation that is running on disk, as if the daemon
// stopped partway through it, and restarts the engine so it is resumed. work
// runs in the old daemon, where it may change Incus as the real work would
// have before the stop.
func (r *rig) plantRunning(action api.OpAction, env string, machines []string, params any, work func()) string {
	r.t.Helper()
	return r.plantRunningAs(action, env, machines, params, false, func(string) {
		if work != nil {
			work()
		}
	})
}

// plantRunningAs is plantRunning for an operation that has or hasn't passed
// its commit point, and whose old-daemon work knows the operation's ID.
func (r *rig) plantRunningAs(action api.OpAction, env string, machines []string, params any, committed bool, work func(id string)) string {
	r.t.Helper()
	ready := make(chan struct{})
	op, err := r.ops.Start(operation.Spec{
		Action: action, Environment: env, Machines: machines, Params: params, Resumable: committed,
		Run: func(ctx context.Context, op *operation.Op) error {
			if committed {
				op.Commit()
			}
			close(ready)
			<-ctx.Done()
			return context.Cause(ctx)
		},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	<-ready
	r.stop()
	if work != nil {
		work(op.ID)
	}
	r.start()
	r.ops.Recover()
	return op.ID
}
