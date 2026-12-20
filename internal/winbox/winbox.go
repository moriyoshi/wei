// Package winbox runs the building of a Windows box from an installation ISO
// as a fixed series of named stages, each with a time limit, and cleans up
// when the build ends in any way.
//
// What happens inside a stage is the Builder's business. The real builder,
// a temporary virtual machine that installs Windows unattended, is package
// winbuild (see .agents/docs/design/windows-boxes.md, "The installation").
// winboxtest.Fake is what the fake engine and the tests use.
//
// The product key is the one secret here. It lives in the Job, which prints
// without it, and is read with Job.ProductKey by the builder alone; nothing in
// this package writes it anywhere.
package winbox

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
)

// Stage is a named part of the build.
type Stage string

// The stages, in order.
const (
	// StagePrepare checks the ISO, makes the answer file and the small disc
	// and the machine's disks.
	StagePrepare Stage = "prepare"
	// StageInstall starts the machine, lets Windows install itself, and waits for the build script (drivers, agent,
	// WinFsp) to shut the machine down.
	StageInstall Stage = "install"
	// StageFinish generalizes the system and shuts it down.
	StageFinish Stage = "finish"
	// StagePublish makes the image and the box and removes what was made.
	StagePublish Stage = "publish"
)

// Stages lists the stages in order.
var Stages = []Stage{StagePrepare, StageInstall, StageFinish, StagePublish}

// StepPrefix starts the message of the step event that announces a stage:
// "Stage: install". Clients that show stages look for it.
const StepPrefix = "Stage: "

// DefaultLimits are the time limits of the stages.
var DefaultLimits = map[Stage]time.Duration{
	StagePrepare: 60 * time.Minute, // includes fetching the drivers (about 790 MB, slow at times)
	StageInstall: 40 * time.Minute, // Setup and the first logon (30), then the rest of the build script (10)
	StageFinish:  15 * time.Minute, // second start, the check, sysprep
	StagePublish: 15 * time.Minute,
}

// KeepFailedFor is how long the machine of a failed build is kept for a look
// at its console.
const KeepFailedFor = time.Hour

// BuildEnvironment is the environment name that the operation of a build
// carries. It is not an environment of the user's: no spec has it. A step that
// names the installation machine (Step's machine, an instance of the daemon's
// own making) lets a client open that machine's console as
// /environments/winbuild/machines/<machine>.
const BuildEnvironment = "winbuild"

// MachineReporter is a Reporter that can say which machine a step is about.
// The operation is one; Machine falls back to a plain step for those that
// are not.
type MachineReporter interface {
	StepMachine(machine, message string)
}

// Machine announces a step about the installation machine.
func Machine(rep Reporter, machine, message string) {
	if m, ok := rep.(MachineReporter); ok {
		m.StepMachine(machine, message)
		return
	}
	rep.Step(message)
}

// Prechecker is a Builder that can refuse a request for a reason of its own
// (for instance: the drivers aren't here and the person didn't agree to fetch
// them) before an operation exists.
type Prechecker interface {
	Precheck(req api.WindowsBoxCreate) *Refusal
}

// EvaluationDays is how long an evaluation version of Windows Server runs.
const EvaluationDays = 180

// Job is one build.
type Job struct {
	// ISOPath is the uploaded file. It is read-only for the builder.
	ISOPath string
	Disc    api.WindowsISO
	Edition api.WindowsEdition
	// Request is what was asked, without the product key.
	Request api.WindowsBoxCreate
	DiskGiB int
	// Box is set by the builder in StagePublish.
	Box api.Box

	key string
}

// NewJob makes a Job from a validated request.
func NewJob(isoPath string, disc api.WindowsISO, edition api.WindowsEdition, req api.WindowsBoxCreate) *Job {
	j := &Job{ISOPath: isoPath, Disc: disc, Edition: edition, key: req.ProductKey, Request: req.Redacted()}
	j.Request.ProductKey = ""
	j.DiskGiB = req.DiskGiB
	if j.DiskGiB == 0 {
		j.DiskGiB = api.DefaultWindowsDiskGiB
	}
	return j
}

// ProductKey is for the builder, which puts it in the answer file.
func (j *Job) ProductKey() string { return j.key }

// String is the job without its key.
func (j *Job) String() string {
	return fmt.Sprintf("windows box %q from %s, edition %s", j.Request.Name, j.Edition.Name, j.Edition.ID)
}

// GoString is String, for %#v.
func (j *Job) GoString() string { return j.String() }

// Reporter is where a stage says how far it is. The operation implements it.
type Reporter interface {
	Step(message string)
	Progress(message string, percent int)
}

// Outcome tells Cleanup how the build ended.
type Outcome struct {
	// Err is nil on success.
	Err error
	// Cancelled says the person cancelled.
	Cancelled bool
	// Stage is the stage that was running when it failed or was cancelled.
	Stage Stage
	// KeepFor, when positive, asks to keep the installation machine that
	// long for a look at its console, then remove it. It is set for a failure
	// and not for a cancellation or a success.
	KeepFor time.Duration
}

// Builder does the work of the stages.
type Builder interface {
	// Available is nil when this server can build, or says why not.
	Available() error
	// Run does one stage. It must stop soon after ctx ends.
	Run(ctx context.Context, stage Stage, j *Job, rep Reporter) error
	// Cleanup removes what the build made (the machine, the discs, the
	// image of a failed build) according to how it ended; it is called once,
	// with a context that is not cancelled but has a limit. It doesn't fail:
	// what it couldn't remove it logs.
	Cleanup(ctx context.Context, j *Job, o Outcome)
}

// StageError is the error of a stage that failed.
type StageError struct {
	Stage Stage
	Err   error
}

func (e *StageError) Error() string { return fmt.Sprintf("%s: %v", e.Stage, e.Err) }
func (e *StageError) Unwrap() error { return e.Err }

// Run builds the box: the stages in order, each with its limit (limits may be
// nil for DefaultLimits), then Cleanup. It returns the box that StagePublish
// set. When ctx is cancelled, the build ends as cancelled and nothing is kept.
func Run(ctx context.Context, b Builder, j *Job, rep Reporter, limits map[Stage]time.Duration) (api.Box, error) {
	if limits == nil {
		limits = DefaultLimits
	}
	var runErr error
	var failed Stage
	for _, st := range Stages {
		rep.Step(StepPrefix + string(st))
		sctx, cancel := context.WithTimeoutCause(ctx, limits[st], errLimit)
		err := b.Run(sctx, st, j, rep)
		limitHit := errors.Is(context.Cause(sctx), errLimit)
		cancel()
		switch {
		case ctx.Err() != nil:
			runErr, failed = context.Cause(ctx), st
		case err != nil && limitHit:
			runErr, failed = fmt.Errorf("took longer than %s", limits[st]), st
		case err != nil:
			runErr, failed = err, st
		}
		if runErr != nil {
			break
		}
	}
	out := Outcome{Err: runErr, Stage: failed}
	if runErr != nil {
		out.Cancelled = ctx.Err() != nil
		if !out.Cancelled {
			out.KeepFor = KeepFailedFor
		}
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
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

var errLimit = errors.New("stage time limit")

// Gate lets one build run at a time.
type Gate struct {
	mu   sync.Mutex
	busy bool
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

// Release gives the gate back.
func (g *Gate) Release() {
	g.mu.Lock()
	g.busy = false
	g.mu.Unlock()
}

// Refusal is a request that doesn't fit the disc.
type Refusal struct {
	Pointer string
	Code    string
	Reason  string
}

func (r *Refusal) Error() string { return r.Reason }

// Check matches a request against the inspection of its upload: the edition
// must exist, the licence accepted with the hash of its text, and the product
// key present exactly when the edition isn't an evaluation. It returns the
// edition. The key is never put in a message.
func Check(req api.WindowsBoxCreate, disc api.WindowsISO) (api.WindowsEdition, *Refusal) {
	ed, ok := disc.Edition(req.Edition)
	if !ok {
		return ed, &Refusal{Pointer: "/edition", Reason: "no such edition on this ISO"}
	}
	if !req.AcceptLicence {
		return ed, &Refusal{Pointer: "/accept_licence", Code: api.CodeLicenceNotAccepted, Reason: "the licence terms must be accepted"}
	}
	if req.LicenceSHA256 != ed.LicenceSHA256 {
		return ed, &Refusal{Pointer: "/licence_sha256", Code: api.CodeLicenceNotAccepted,
			Reason: "this is not the hash of the licence text of that edition; show the text that GET /uploads/{id}/windows returns and send its hash"}
	}
	if ed.Architecture != "x64" {
		return ed, &Refusal{Pointer: "/edition", Reason: "only x64 editions are supported"}
	}
	switch {
	case ed.Evaluation && req.ProductKey != "":
		return ed, &Refusal{Pointer: "/product_key", Reason: "an evaluation edition takes no product key"}
	case !ed.Evaluation && req.ProductKey == "":
		return ed, &Refusal{Pointer: "/product_key", Reason: "this edition needs a product key"}
	}
	return ed, nil
}
