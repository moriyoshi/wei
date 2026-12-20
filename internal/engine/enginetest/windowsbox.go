package enginetest

import (
	"context"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/winbox"
	"github.com/moriyoshi/wei/internal/winbox/winboxtest"
)

// WindowsBuilder returns the fake builder, for tests that read what its
// stages saw or change its delay.
func (f *Fake) WindowsBuilder() *winboxtest.Fake { return f.winBuilder }

// CreateWindowsBox implements engine.Engine with winbox.Fake: the stages run
// and report, nothing is installed, and the box appears in the list.
func (f *Fake) CreateWindowsBox(ctx context.Context, req api.WindowsBoxCreate, disc api.WindowsISO) (api.Operation, error) {
	f.mu.Lock()
	for _, b := range f.boxes {
		if b.Name == req.Name {
			f.mu.Unlock()
			return api.Operation{}, engine.Conflict("box %q exists already", req.Name)
		}
	}
	d := f.delay
	f.mu.Unlock()
	f.winBuilder.SetDelay(d)
	return winbox.Start(f.mgr, winbox.StartOptions{Builder: f.winBuilder, Gate: &f.winGate, Published: f.publishWindowsBox}, req, disc)
}

func (f *Fake) publishWindowsBox(b api.Box) {
	f.mu.Lock()
	f.boxes = append(f.boxes, b)
	f.mu.Unlock()
	f.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
}
