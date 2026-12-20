package incusengine

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/winbox"
	"github.com/moriyoshi/wei/internal/winbox/winbuild"
)

// windowsBuilder is the builder of Windows boxes: the one in the options (tests,
// the fake), or the real one, made on first use.
func (e *Engine) windowsBuilder() winbox.Builder {
	if e.o.WindowsBuilder != nil {
		return e.o.WindowsBuilder
	}
	e.winOnce.Do(func() {
		root := e.o.Store.Root()
		e.winReal = winbuild.New(winbuild.Options{
			Incus: e.o.Incus, StateDir: root, Log: e.log,
			Drivers: &winbuild.Drivers{Dir: filepath.Join(root, "drivers"), Free: e.o.FreeSpace},
			Console: &winbuild.SpiceConsole{Incus: e.o.Incus},
			Free:    e.o.FreeSpace,
			Check: func() error {
				if err := e.requireReady(); err != nil {
					return err
				}
				if !e.vmCapable() {
					return errors.New("this Incus can't run virtual machines (no KVM or no QEMU), which a Windows box needs")
				}
				return nil
			},
		})
	})
	return e.winReal
}

// reclaimWindowsBuilds removes what a build that a restart cut short left:
// once per run of the daemon, when Incus first answers.
func (e *Engine) reclaimWindowsBuilds() {
	if e.o.WindowsBuilder != nil {
		return
	}
	e.reclaimOnce.Do(func() {
		b, ok := e.windowsBuilder().(*winbuild.Builder)
		if !ok {
			return
		}
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			b.Reclaim(e.ctx)
		}()
	})
}

// buildMachine is the installation machine of a Windows build, as a machine
// of the environment winbox.BuildEnvironment, so that its console can be shown
// by the screen feature. It is only ever one the builder made (it has the
// builder's key), never another instance.
func (e *Engine) buildMachine(ctx context.Context, name string) (api.Machine, error) {
	none := engine.NotFound("no machine named %q in environment %q", name, winbox.BuildEnvironment)
	if e.o.WindowsBuilder != nil {
		return api.Machine{}, none
	}
	b, ok := e.windowsBuilder().(*winbuild.Builder)
	if !ok {
		return api.Machine{}, none
	}
	st, err := b.BuildMachine(ctx, name)
	if err != nil {
		if incus.IsNotFound(err) || errors.Is(err, winbuild.ErrNotBuildMachine) {
			return api.Machine{}, none
		}
		return api.Machine{}, wrap(err)
	}
	state := api.StatePoweroff
	if st == "Running" {
		state = api.StateRunning
	}
	return api.Machine{Name: api.Name(name), Instance: name, Type: api.MachineVM, State: state}, nil
}

// CreateWindowsBox implements engine.Engine. The build is the operation
// box_create. It refuses (501) on a server that can't build.
func (e *Engine) CreateWindowsBox(ctx context.Context, req api.WindowsBoxCreate, disc api.WindowsISO) (api.Operation, error) {
	b := e.windowsBuilder()
	if err := b.Available(); err != nil {
		return api.Operation{}, engine.Unsupported("%s", err.Error())
	}
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	if err := box.CheckReserved(string(req.Name)); err != nil {
		return api.Operation{}, engine.Invalid(api.FieldErrors{{Pointer: "/name", Reason: err.Error()}}, "%s", err.Error())
	}
	boxes, err := e.ListBoxes(ctx)
	if err != nil {
		return api.Operation{}, err
	}
	for _, x := range boxes {
		if x.Name == req.Name {
			return api.Operation{}, engine.Conflict("box %q exists already", req.Name)
		}
	}
	f, _, err := e.o.Store.OpenUpload(string(req.Upload))
	if err != nil {
		return api.Operation{}, engine.NotFound("no such upload")
	}
	path := f.Name()
	f.Close()
	opts := winbox.StartOptions{Builder: b, Gate: &e.winGate, ISOPath: path, Limits: winbuild.Limits,
		Published: func(api.Box) {
			// The ISO is not wanted any more: the box is made from it, and it is 5 GB or more.
			if !req.KeepISO {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					e.log.Warn("couldn't delete the uploaded ISO after the build", "error", err)
				}
			}
			e.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
		}}
	if e.o.WindowsBuilder != nil {
		opts.Limits = nil // the builder of a test brings its own pace
	}
	return winbox.Start(e.o.Ops, opts, req, disc)
}
