package winbox

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/operation"
)

// opReporter shows a stage's progress as the operation's events.
type opReporter struct{ op *operation.Op }

func (r opReporter) Step(message string)                 { r.op.Step("", message) }
func (r opReporter) StepMachine(machine, message string) { r.op.Step(machine, message) }
func (r opReporter) Progress(message string, pct int)    { r.op.Progress("", message, pct) }

// StartOptions is what an engine brings to Start.
type StartOptions struct {
	Builder Builder
	// Gate lets one build run at a time; it must live as long as the engine.
	Gate *Gate
	// ISOPath is the uploaded file (may be empty for the fake).
	ISOPath string
	// Limits are the stage limits (nil: DefaultLimits).
	Limits map[Stage]time.Duration
	// Published is called with the box once it exists.
	Published func(api.Box)
}

// Start checks the request against the disc and starts the `box_create`
// operation. Refusals are *engine.Error: 501 when the builder can't build, 400
// for a request that doesn't fit the disc, 409 while another build runs. The
// operation's stored parameters and every message that leaves it are free of
// the product key.
func Start(mgr *operation.Manager, o StartOptions, req api.WindowsBoxCreate, disc api.WindowsISO) (api.Operation, error) {
	if err := o.Builder.Available(); err != nil {
		return api.Operation{}, engine.Unsupported("%s", err.Error())
	}
	ed, ref := Check(req, disc)
	if ref != nil {
		e := engine.Invalid(api.FieldErrors{{Pointer: ref.Pointer, Reason: ref.Reason}}, "%s", ref.Reason)
		e.Code = ref.Code
		return api.Operation{}, e
	}
	if p, ok := o.Builder.(Prechecker); ok {
		if ref := p.Precheck(req); ref != nil {
			e := engine.Invalid(api.FieldErrors{{Pointer: ref.Pointer, Reason: ref.Reason}}, "%s", ref.Reason)
			e.Code = ref.Code
			return api.Operation{}, e
		}
	}
	if !o.Gate.TryAcquire() {
		return api.Operation{}, engine.Conflict("another Windows box is being made; wait for it or cancel it")
	}
	job := NewJob(o.ISOPath, disc, ed, req)
	key := req.ProductKey
	op, err := mgr.Start(operation.Spec{Action: api.ActionBoxCreate, Environment: BuildEnvironment, Params: req.Redacted(), Run: func(ctx context.Context, op *operation.Op) error {
		defer o.Gate.Release()
		box, err := Run(ctx, o.Builder, job, opReporter{op}, o.Limits)
		if err != nil {
			return scrub(err, key)
		}
		if o.Published != nil {
			o.Published(box)
		}
		return nil
	}})
	if err != nil {
		o.Gate.Release()
		return api.Operation{}, err
	}
	return op, nil
}

// scrub is the last defence: whatever a builder put in an error, the key is not
// in the one that is stored and shown.
func scrub(err error, key string) error {
	if key == "" || !strings.Contains(err.Error(), key) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), key, api.RedactedValue))
}
