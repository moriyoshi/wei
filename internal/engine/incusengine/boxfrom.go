package incusengine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/product"
)

// A box from a machine (.agents/docs/design/box-from-environment.md): the machine is copied (from a snapshot of it while it runs, or from the
// halted instance), the copy gets no network and no device but its root disk, starts, has the agent's `seal` command (the daemon's own build,
// written there for the purpose) take the machine's identity out of it, stops and is published; the copy and the snapshot are then deleted. The
// machine is never changed by any of it.

// sealPath is where the daemon writes its agent to run `seal`: next to the agent's own file (a directory that programs may run from; /run and
// /tmp are often mounted noexec), under another name so the running agent's file is not written over. `seal` removes the file when it is done.
const sealPath = agentapi.InstallPath + agentapi.SealSuffix

// boxTemps are the names of the temporary copies that operations of this daemon are using now: the sweep that removes the copies of operations
// that are gone leaves these.
type boxTemps struct{ m sync.Map }

func (b *boxTemps) add(name string)      { b.m.Store(name, true) }
func (b *boxTemps) done(name string)     { b.m.Delete(name) }
func (b *boxTemps) has(name string) bool { _, ok := b.m.Load(name); return ok }
func boxTempName(opID string) string {
	id := strings.ReplaceAll(opID, "-", "")
	return "wei-box-" + id[:min(12, len(id))]
}
func isBoxTemp(cfg map[string]string) bool { return cfg[machine.KeyBoxTemp] != "" }

// sweepBoxTemps removes the temporary copies that no operation of this daemon is using: a daemon that stopped in the middle of making a box
// leaves one (and a snapshot, which the reconcile pass removes). It looks at what the full read of the instances found.
func (e *Engine) sweepBoxTemps(all []iapi.InstanceFull) {
	for i := range all {
		in := &all[i]
		if !isBoxTemp(in.Config) || e.boxTemps.has(in.Name) || machine.IsManaged(&in.Instance) {
			continue
		}
		name := in.Name
		go func() {
			ctx, cancel := context.WithTimeout(e.ctx, 2*time.Minute)
			defer cancel()
			if e.boxTemps.has(name) {
				return
			}
			e.removeBoxTemp(ctx, name)
			e.log.Info("removed a temporary copy that a box was being made from", "instance", name)
		}()
	}
}

// removeBoxTemp stops (without ceremony: it is a copy that is to be thrown away) and deletes the temporary copy; not being there is no trouble.
func (e *Engine) removeBoxTemp(ctx context.Context, name string) {
	if in, _, err := e.o.Incus.GetInstanceLight(ctx, name); err == nil && in.StatusCode != iapi.Stopped {
		_ = e.o.Incus.SetState(ctx, name, iapi.InstanceStatePut{Action: "stop", Force: true})
	}
	e.o.Agents.Forget(name)
	if err := e.o.Incus.DeleteInstance(ctx, name); err != nil && !incus.IsNotFound(err) {
		e.log.Warn("couldn't remove a temporary copy of a machine", "instance", name, "error", err)
	}
}

// boxTempPut is what the copy is made with. Incus merges the source's own config and devices into a copy and lets the request win key by key, so
// what must not be carried over is named here and set to nothing: the keys that say the copy is a machine of ours, the autostart, the
// snapshot schedule, and every device but the root disk (set to type none, which hides a device of the profile as well). The copy has no
// network at all.
func boxTempPut(inst *iapi.InstanceFull, opID string) iapi.InstancePut {
	cfg := map[string]string{}
	for k := range inst.Config {
		if strings.HasPrefix(k, product.ConfigKeyPrefix) {
			cfg[k] = ""
		}
	}
	cfg["boot.autostart"] = "false"
	cfg["snapshots.schedule"] = ""
	cfg[machine.KeyBoxTemp] = opID
	if inst.Type == string(iapi.InstanceTypeVM) {
		// Incus's own default: enough to boot and run a command, and not a second machine's worth of the host's memory beside the first.
		cfg["limits.memory"] = "1GiB"
		cfg["limits.cpu"] = "1"
	}
	devs := map[string]map[string]string{}
	for n, d := range inst.ExpandedDevices {
		if d["type"] == "disk" && d["path"] == "/" {
			continue
		}
		devs[n] = map[string]string{"type": "none"}
	}
	return iapi.InstancePut{Config: cfg, Devices: devs, Profiles: append([]string{}, inst.Profiles...)}
}

// sealedBox makes the box alias from the machine, as described above. live: the machine runs, so the copy is made from a snapshot of it.
func (m *mc) sealedBox(ctx context.Context, inst *iapi.InstanceFull, live bool, alias string, props map[string]string) error {
	e := m.e
	opID := m.op.ID()
	source := m.inst
	cleanCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	}
	if live {
		snap := tempSnapshot(opID)
		m.step("Taking a snapshot of the running machine (crash-consistent: as if its power had been cut)")
		if err := m.incus().CreateSnapshot(ctx, m.inst, iapi.InstanceSnapshotsPost{Name: snap}); err != nil {
			return wrap(err)
		}
		defer func() {
			cctx, cancel := cleanCtx()
			defer cancel()
			if err := m.incus().DeleteSnapshot(cctx, m.inst, snap); err != nil && !incus.IsNotFound(err) {
				e.log.Warn("couldn't remove the temporary snapshot of a machine that a box was made from", "instance", m.inst, "snapshot", snap, "error", err)
			}
		}()
		source = m.inst + "/" + snap
	}

	tmp := boxTempName(opID)
	e.boxTemps.add(tmp)
	defer e.boxTemps.done(tmp)
	m.step("Making a copy of the machine with no network, to take its identity out of")
	if err := m.incus().CopyInstance(ctx, tmp, source, boxTempPut(inst, opID)); err != nil {
		// A copy that was begun and cut short is not ours to keep.
		cctx, cancel := cleanCtx()
		defer cancel()
		e.removeBoxTemp(cctx, tmp)
		return wrap(err)
	}
	defer func() {
		cctx, cancel := cleanCtx()
		defer cancel()
		e.removeBoxTemp(cctx, tmp)
	}()

	m.step("Starting the copy")
	if err := m.incus().SetState(ctx, tmp, iapi.InstanceStatePut{Action: "start"}); err != nil {
		return wrap(err)
	}
	if err := m.sealCopy(ctx, tmp, inst); err != nil {
		return err
	}
	m.step("Stopping the copy")
	secs := max(int(e.o.StopTimeout/time.Second), 1)
	err := m.incus().SetState(ctx, tmp, iapi.InstanceStatePut{Action: "stop", Timeout: secs})
	if err != nil && ctx.Err() == nil && !incus.IsUnavailable(err) {
		m.step("The copy did not shut down cleanly (%v); forcing it off", err)
		err = m.incus().SetState(ctx, tmp, iapi.InstanceStatePut{Action: "stop", Force: true})
	}
	if err != nil {
		return wrap(err)
	}
	m.step("Packaging")
	_, err = m.incus().PublishInstance(ctx, tmp, alias, props, incus.PublishWithZstd())
	return wrap(err)
}

// sealCopy waits until the copy takes a file (a virtual machine's agent takes a while), writes the daemon's agent there and runs `seal`. What
// it says goes to the operation's log as the output of "seal". A failure fails the packaging: nothing is published with the identity in it.
func (m *mc) sealCopy(ctx context.Context, tmp string, inst *iapi.InstanceFull) error {
	e := m.e
	bin, err := e.o.Agents.Binary(agentapi.GuestOSOfConfig(inst.ExpandedConfig))
	if err != nil {
		return fmt.Errorf("the agent to take the machine's identity out with: %w", err)
	}
	limit := m.bootLimit(api.MachineSpec{}, inst)
	if spec, _, err := m.spec(); err == nil {
		limit = m.bootLimit(spec, inst)
	}
	deadline := time.Now().Add(limit)
	m.step("Waiting for the copy to answer")
	for {
		err := m.incus().WriteFile(ctx, tmp, sealPath, bytes.NewReader(bin), incus.FileMeta{Mode: 0o700})
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if incus.IsUnavailable(err) {
			return wrap(err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the copy did not answer within %s, so its identity was not taken out and nothing was published: %w", limit, err)
		}
		if !m.sleep(ctx, e.o.PollInterval) {
			return context.Cause(ctx)
		}
	}
	m.step("Taking the machine's identity, keys and settings out of the copy")
	var tail lastLines
	out := &opWriter{m: m, stream: api.StreamStdout, tail: &tail}
	errw := &opWriter{m: m, stream: api.StreamStderr, tail: &tail}
	code, err := m.incus().Exec(ctx, tmp, incus.ExecSpec{Argv: []string{sealPath, "seal"}}, incus.ExecIO{Stdout: out, Stderr: errw})
	out.flush()
	errw.flush()
	if err != nil {
		return wrap(err)
	}
	if code != 0 {
		return fmt.Errorf("taking the identity out of the copy failed (status %d), so nothing was published: %s", code, tail.String())
	}
	return nil
}

// opWriter sends what the sealing says to the operation, a line at a time.
type opWriter struct {
	m      *mc
	stream api.OutputStream
	tail   *lastLines
	buf    []byte
}

func (w *opWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.line(w.buf[:i+1])
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

func (w *opWriter) flush() {
	if len(w.buf) > 0 {
		w.line(w.buf)
		w.buf = nil
	}
}

func (w *opWriter) line(b []byte) {
	w.tail.add(strings.TrimRight(string(b), "\r\n"))
	if w.m.op != nil {
		w.m.op.Output(w.m.name, "seal", w.stream, b)
	}
}

// lastLines keeps the end of what a command said, for an error that has to say why.
type lastLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *lastLines) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, s)
	if len(l.lines) > 3 {
		l.lines = l.lines[1:]
	}
}

func (l *lastLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.lines) == 0 {
		return "it said nothing"
	}
	return strings.Join(l.lines, " / ")
}

// packageBox stores what the new box suggests, once the box is there.
func (e *Engine) storeNewBoxSuggestions(alias string, plugins []string) error {
	if len(plugins) == 0 || e.o.Store == nil {
		return nil
	}
	name, _, _, ok := box.ParseAlias(alias)
	if !ok {
		return errors.New("the new box's name could not be read back")
	}
	return e.o.Store.SetBoxSuggestions(name, plugins)
}
