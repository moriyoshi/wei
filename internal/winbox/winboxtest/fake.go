// Package winboxtest holds the fake Windows box builder of the fake engine and
// the tests. The shipped daemon must not link it (scripts/check-release.sh).
package winboxtest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/winbox"
)

// Fake is a Builder that installs nothing: each stage reads the ISO a little,
// reports, waits, and winbox.StagePublish makes a Box. For the fake engine and tests.
type Fake struct {
	// Delay is how long each stage takes (default none).
	Delay time.Duration
	// FailAt makes that stage fail with FailWith (default "build failed").
	FailAt   winbox.Stage
	FailWith error
	// Hook is asked at the start of each stage; an error fails the stage.
	Hook func(winbox.Stage) error
	// Now is the clock (default time.Now).
	Now func() time.Time

	mu       sync.Mutex
	runs     []FakeRun
	cleanups []winbox.Outcome
}

// FakeRun records one stage the fake ran.
type FakeRun struct {
	Stage winbox.Stage
	// HadKey says the job carried a product key (the key itself is not kept).
	HadKey bool
	// ISOBytes is how many bytes of the ISO file the stage could read.
	ISOBytes int
}

func (f *Fake) Available() error { return nil }

func (f *Fake) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *Fake) Run(ctx context.Context, st winbox.Stage, j *winbox.Job, rep winbox.Reporter) error {
	run := FakeRun{Stage: st, HadKey: j.ProductKey() != ""}
	if st == winbox.StagePrepare && j.ISOPath != "" {
		file, err := os.Open(j.ISOPath)
		if err != nil {
			return fmt.Errorf("the ISO can't be opened: %w", err)
		}
		buf := make([]byte, 4096)
		n, _ := io.ReadFull(file, buf)
		file.Close()
		run.ISOBytes = n
	}
	f.mu.Lock()
	f.runs = append(f.runs, run)
	f.mu.Unlock()
	if f.Hook != nil {
		if err := f.Hook(st); err != nil {
			return err
		}
	}
	steps := 4
	for i := 1; i <= steps; i++ {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(f.delay() / time.Duration(steps)):
		}
		rep.Progress(string(st), i*100/steps)
	}
	if f.FailAt == st {
		if f.FailWith != nil {
			return f.FailWith
		}
		return fmt.Errorf("build failed")
	}
	if st == winbox.StagePublish {
		sum := sha256.Sum256([]byte(string(j.Request.Name) + j.Edition.ID + string(j.Request.Upload)))
		now := f.now().UTC()
		b := api.Box{
			ID: hex.EncodeToString(sum[:])[:12], Name: j.Request.Name, Type: api.MachineVM,
			Description: j.Edition.Name, SizeBytes: int64(j.DiskGiB) << 28, AddedAt: now,
		}
		if j.Edition.Evaluation {
			until := now.AddDate(0, 0, winbox.EvaluationDays)
			b.EvaluationUntil = &until
		}
		j.Box = b
	}
	return nil
}

func (f *Fake) Cleanup(_ context.Context, _ *winbox.Job, o winbox.Outcome) {
	f.mu.Lock()
	f.cleanups = append(f.cleanups, o)
	f.mu.Unlock()
}

// Runs returns the stages that ran, in order.
func (f *Fake) Runs() []FakeRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeRun(nil), f.runs...)
}

// Cleanups returns how the builds ended.
func (f *Fake) Cleanups() []winbox.Outcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]winbox.Outcome(nil), f.cleanups...)
}

// SetDelay sets how long each stage takes; safe while a build runs.
func (f *Fake) SetDelay(d time.Duration) {
	f.mu.Lock()
	f.Delay = d
	f.mu.Unlock()
}

func (f *Fake) delay() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Delay
}
