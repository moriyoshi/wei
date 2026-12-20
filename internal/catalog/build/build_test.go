package build

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/catalog"
)

type rec struct {
	mu    sync.Mutex
	steps []string
}

func (r *rec) Step(m string)                           { r.mu.Lock(); r.steps = append(r.steps, m); r.mu.Unlock() }
func (r *rec) Progress(string, int)                    {}
func (r *rec) Output(string, api.OutputStream, []byte) {}
func (r *rec) text() string                            { r.mu.Lock(); defer r.mu.Unlock(); return strings.Join(r.steps, "\n") }

type stub struct {
	ran     []Stage
	cleaned []Outcome
	hook    func(ctx context.Context, st Stage, j *Job) error
	cacheAt bool
}

func (s *stub) Run(ctx context.Context, st Stage, j *Job, rep Reporter) error {
	s.ran = append(s.ran, st)
	if st == StageResolve && s.cacheAt {
		j.Cached = true
	}
	if s.hook != nil {
		return s.hook(ctx, st, j)
	}
	return nil
}

func (s *stub) Cleanup(ctx context.Context, j *Job, o Outcome) { s.cleaned = append(s.cleaned, o) }

func job(t *testing.T) *Job {
	t.Helper()
	e, ps := catalog.Parse([]byte(`
name: demo
title: Demo
description: D
licence: MIT
upstream: https://example.org/
versions: [{version: "1", default: true}]
type: container
base: images:debian/13/cloud
arch: [amd64]
egress: []
build:
  - name: x
    run: echo
`), "demo")
	if e == nil {
		t.Fatal(ps)
	}
	p, err := e.Plan("", "", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	return &Job{Plan: p}
}

func TestStagesRunInOrderAndThenCleanup(t *testing.T) {
	s, r := &stub{}, &rec{}
	if _, err := Run(context.Background(), s, job(t), r, nil); err != nil {
		t.Fatal(err)
	}
	want := []Stage{StageResolve, StageLaunch, StageIsolate, StageBuild, StageStop, StagePublish}
	if len(s.ran) != len(want) {
		t.Fatalf("%v", s.ran)
	}
	for i := range want {
		if s.ran[i] != want[i] {
			t.Fatalf("%v", s.ran)
		}
	}
	if len(s.cleaned) != 1 || s.cleaned[0].Err != nil {
		t.Errorf("%+v", s.cleaned)
	}
	for _, st := range append(want, StageCleanup) {
		if !strings.Contains(r.text(), StepPrefix+string(st)) {
			t.Errorf("no step announces %s:\n%s", st, r.text())
		}
	}
}

func TestACachedBuildStopsAfterResolveAndDoesNotAnnounceCleanup(t *testing.T) {
	s, r := &stub{cacheAt: true}, &rec{}
	j := job(t)
	if _, err := Run(context.Background(), s, j, r, nil); err != nil {
		t.Fatal(err)
	}
	if len(s.ran) != 1 || len(s.cleaned) != 1 {
		t.Fatalf("%v %v", s.ran, s.cleaned)
	}
	if strings.Contains(r.text(), StepPrefix+"cleanup") || strings.Contains(r.text(), StepPrefix+"launch") {
		t.Errorf("%s", r.text())
	}
}

func TestAFailedStageEndsTheBuildAndCleansUpWithTheOutcome(t *testing.T) {
	boom := errors.New("boom")
	s := &stub{hook: func(_ context.Context, st Stage, _ *Job) error {
		if st == StageBuild {
			return boom
		}
		return nil
	}}
	_, err := Run(context.Background(), s, job(t), &rec{}, nil)
	var se *StageError
	if !errors.As(err, &se) || se.Stage != StageBuild || !errors.Is(err, boom) {
		t.Fatalf("%v", err)
	}
	if len(s.ran) != 4 || len(s.cleaned) != 1 || s.cleaned[0].Stage != StageBuild || s.cleaned[0].Cancelled {
		t.Errorf("%v %+v", s.ran, s.cleaned)
	}
}

func TestEachStageHasItsLimit(t *testing.T) {
	s := &stub{hook: func(ctx context.Context, st Stage, _ *Job) error {
		if st == StageLaunch {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	start := time.Now()
	_, err := Run(context.Background(), s, job(t), &rec{}, map[Stage]time.Duration{StageLaunch: 50 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "launch") || !strings.Contains(err.Error(), "longer than 50ms") {
		t.Fatalf("%v", err)
	}
	if time.Since(start) > 5*time.Second || len(s.cleaned) != 1 {
		t.Errorf("%v %+v", time.Since(start), s.cleaned)
	}
}

func TestCancelEndsTheStageAndCleansUpWithAFreshContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var cleanCtxErr error
	s := &stub{hook: func(c context.Context, st Stage, _ *Job) error {
		if st == StageBuild {
			cancel()
			<-c.Done()
			return c.Err()
		}
		return nil
	}}
	cs := &cleanProbe{stub: s, err: &cleanCtxErr}
	_, err := Run(ctx, cs, job(t), &rec{}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if len(s.cleaned) != 1 || !s.cleaned[0].Cancelled || cleanCtxErr != nil {
		t.Errorf("%+v, the context of the cleanup was ended: %v", s.cleaned, cleanCtxErr)
	}
	var se *StageError
	if errors.As(err, &se) {
		t.Errorf("a cancel is not a failure of a stage: %v", err)
	}
}

type cleanProbe struct {
	*stub
	err *error
}

func (c *cleanProbe) Cleanup(ctx context.Context, j *Job, o Outcome) {
	*c.err = ctx.Err()
	c.stub.Cleanup(ctx, j, o)
}

func TestGateHoldsOneAtATime(t *testing.T) {
	var g Gate
	if !g.TryAcquire() || g.TryAcquire() {
		t.Fatal("the gate lets two in")
	}
	got := make(chan error, 1)
	go func() { got <- g.Acquire(context.Background()) }()
	select {
	case <-got:
		t.Fatal("acquired while held")
	case <-time.After(50 * time.Millisecond):
	}
	g.Release()
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	g.Release()
	ctx, cancel := context.WithCancel(context.Background())
	g.TryAcquire()
	cancel()
	if err := g.Acquire(ctx); err == nil {
		t.Error("a cancelled wait got the gate")
	}
}
