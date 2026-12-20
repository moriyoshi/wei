// Package build runs the building of a box of the catalog as a fixed series of named stages, each with a time limit, and
// cleans up when the build ends in any way. It is the sibling of package winbox, which does the same for a Windows box, and
// both are the operation `box_create`.
//
// What happens inside a stage is the Builder's business: the real one makes a temporary machine in Incus, isolates it,
// and runs the entry's scripts in it through the guest agent (internal/engine/incusengine/catalog.go); the fake one is in
// package buildtest.
package build

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/catalog"
	"github.com/moriyoshi/wei/internal/operation"
)

// Stage is a named part of the build.
type Stage string

// The stages, in order.
const (
	// StageResolve finds the base image's fingerprint, works out the build hash and says whether the box is built already (then
	// the build ends here).
	StageResolve Stage = "resolve"
	// StageLaunch makes the temporary machine from the base image, starts it and waits for the guest agent.
	StageLaunch Stage = "launch"
	// StageIsolate gives the machine the entry's destinations and nothing else, and waits until its way out works.
	StageIsolate Stage = "isolate"
	// StageBuild runs the entry's scripts, and takes out the settings that isolation put in the machine.
	StageBuild Stage = "build"
	// StageStop stops the machine.
	StageStop Stage = "stop"
	// StagePublish makes the image and gives it the box's alias and properties.
	StagePublish Stage = "publish"
	// StageCleanup removes the temporary machine and what the build left. It is Builder.Cleanup, and it runs however the others
	// ended; a build that was found built already has nothing to clean up and doesn't announce it.
	StageCleanup Stage = "cleanup"
)

// Stages lists the stages that Builder.Run does, in order (StageCleanup is Builder.Cleanup).
var Stages = []Stage{StageResolve, StageLaunch, StageIsolate, StageBuild, StageStop, StagePublish}

// StepPrefix starts the message of the step event that announces a stage: "Stage: build". It is what winbox uses too.
const StepPrefix = "Stage: "

// DefaultLimits are the time limits of the stages. A build's scripts may download packages for a while; the rest is quick.
var DefaultLimits = map[Stage]time.Duration{
	StageResolve: 5 * time.Minute,  // asks the image server
	StageLaunch:  15 * time.Minute, // fetches the base image (a few hundred MB) and boots the machine
	StageIsolate: 3 * time.Minute,
	StageBuild:   60 * time.Minute,
	StageStop:    5 * time.Minute,
	StagePublish: 15 * time.Minute,
	StageCleanup: 5 * time.Minute,
}

// Reporter is where a stage says how far it is. The operation implements it.
type Reporter interface {
	Step(message string)
	Progress(message string, percent int)
	// Output carries what a script printed: label names the script, and the stream is stdout or stderr.
	Output(label string, stream api.OutputStream, data []byte)
}

// OpReporter shows a build as the events of an operation.
type OpReporter struct{ Op *operation.Op }

// Step implements Reporter.
func (r OpReporter) Step(message string) { r.Op.Step("", message) }

// Progress implements Reporter.
func (r OpReporter) Progress(message string, percent int) { r.Op.Progress("", message, percent) }

// Output implements Reporter.
func (r OpReporter) Output(label string, stream api.OutputStream, data []byte) {
	r.Op.Output("", label, stream, data)
}

// Job is one build.
type Job struct {
	Plan *catalog.Plan
	// Force builds the box even when it is built already.
	Force bool
	// Box is set by the builder when the box exists (built now, or before).
	Box api.Box
	// Cached is set by StageResolve when the box is built already: the stages after it don't run.
	Cached bool
}

// String describes the job.
func (j *Job) String() string {
	return fmt.Sprintf("catalog box %s %s (%s)", j.Plan.Entry.BoxName(), j.Plan.Version, j.Plan.Type)
}

// Outcome tells Cleanup how the build ended.
type Outcome struct {
	// Err is nil on success.
	Err error
	// Cancelled says the person cancelled, or the daemon is stopping.
	Cancelled bool
	// Stage is the stage that was running when it failed or was cancelled.
	Stage Stage
}

// Builder does the work of the stages.
type Builder interface {
	// Run does one stage. It must stop soon after ctx ends.
	Run(ctx context.Context, stage Stage, j *Job, rep Reporter) error
	// Cleanup removes what the build made, whatever the outcome: the temporary machine, the rules of its way out, and, for a
	// build that failed, the image it may have published. It is called once, with a context that is not cancelled but has a
	// limit, and it doesn't fail: what it couldn't remove it logs.
	Cleanup(ctx context.Context, j *Job, o Outcome)
}

// StageError is the error of a stage that failed.
type StageError struct {
	Stage Stage
	Err   error
}

func (e *StageError) Error() string { return fmt.Sprintf("%s: %v", e.Stage, e.Err) }
func (e *StageError) Unwrap() error { return e.Err }

var errLimit = errors.New("stage time limit")

// Run builds the box: the stages in order, each with its limit (limits may be nil for DefaultLimits), then Cleanup. When
// StageResolve says the box is there already, the stages after it are skipped and the run is a success that did nothing
// (j.Cached). When ctx is cancelled, the build ends as cancelled and nothing is kept.
func Run(ctx context.Context, b Builder, j *Job, rep Reporter, limits map[Stage]time.Duration) (api.Box, error) {
	if limits == nil {
		limits = DefaultLimits
	}
	var runErr error
	var failed Stage
	for _, st := range Stages {
		if j.Cached {
			break
		}
		rep.Step(StepPrefix + string(st))
		limit := limits[st]
		if limit <= 0 {
			limit = DefaultLimits[st]
		}
		sctx, cancel := context.WithTimeoutCause(ctx, limit, errLimit)
		err := b.Run(sctx, st, j, rep)
		limitHit := errors.Is(context.Cause(sctx), errLimit)
		cancel()
		switch {
		case ctx.Err() != nil:
			runErr, failed = context.Cause(ctx), st
		case err != nil && limitHit:
			runErr, failed = fmt.Errorf("took longer than %s", limit), st
			if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) && !errors.Is(err, errLimit) {
				runErr = fmt.Errorf("took longer than %s: %w", limit, err) // what the stage was waiting for
			}
		case err != nil:
			runErr, failed = err, st
		}
		if runErr != nil {
			break
		}
	}
	out := Outcome{Err: runErr, Stage: failed, Cancelled: runErr != nil && ctx.Err() != nil}
	if !j.Cached {
		rep.Step(StepPrefix + string(StageCleanup))
	}
	limit := limits[StageCleanup]
	if limit <= 0 {
		limit = DefaultLimits[StageCleanup]
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	b.Cleanup(cctx, j, out)
	if runErr != nil {
		if out.Cancelled {
			return api.Box{}, runErr
		}
		return api.Box{}, &StageError{Stage: failed, Err: runErr}
	}
	return j.Box, nil
}

// Gate lets one build run at a time.
type Gate struct {
	mu   sync.Mutex
	busy bool
	wake chan struct{}
}

// TryAcquire takes the gate, or says it is taken.
func (g *Gate) TryAcquire() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.busy {
		return false
	}
	g.busy = true
	return true
}

// Acquire waits for the gate, or for ctx to end.
func (g *Gate) Acquire(ctx context.Context) error {
	for {
		g.mu.Lock()
		if !g.busy {
			g.busy = true
			g.mu.Unlock()
			return nil
		}
		if g.wake == nil {
			g.wake = make(chan struct{})
		}
		w := g.wake
		g.mu.Unlock()
		select {
		case <-w:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// Release gives the gate back.
func (g *Gate) Release() {
	g.mu.Lock()
	g.busy = false
	if g.wake != nil {
		close(g.wake)
		g.wake = nil
	}
	g.mu.Unlock()
}

// Start starts the operation `box_create` that builds a box of the catalog.
func Start(mgr *operation.Manager, b Builder, gate *Gate, limits map[Stage]time.Duration, req api.CatalogBoxCreate, plan *catalog.Plan, published func(api.Box, bool)) (api.Operation, error) {
	if !gate.TryAcquire() {
		return api.Operation{}, ErrBusy
	}
	job := &Job{Plan: plan, Force: req.Force}
	op, err := mgr.Start(operation.Spec{Action: api.ActionBoxCreate, Params: req, Run: func(ctx context.Context, op *operation.Op) error {
		defer gate.Release()
		box, err := Run(ctx, b, job, OpReporter{op}, limits)
		if err != nil {
			return err
		}
		if published != nil {
			published(box, job.Cached)
		}
		return nil
	}})
	if err != nil {
		gate.Release()
		return api.Operation{}, err
	}
	return op, nil
}

// ErrBusy says another build of the catalog runs.
var ErrBusy = errors.New("another box of the catalog is being built; wait for it or cancel it")
