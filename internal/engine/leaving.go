package engine

import (
	"context"
	"errors"
	"time"

	"github.com/moriyoshi/wei/api"
)

// Leaving is why a machine's screens and shells are going away, as far as the
// engine knows. The channel to a screen, or a shell, ends before the machine's
// state says why, and by how much depends on how long the guest takes to shut
// down: what the engine was asked to do, or was told, is known at once.
type Leaving string

const (
	// NotLeaving: nothing is known. The guest may still power itself off.
	NotLeaving Leaving = ""
	// Stopping: a stop was asked for (by this daemon) or reported (by Incus),
	// and the machine has not been started since. Its state may still say it
	// runs for as long as the guest takes to shut down.
	Stopping Leaving = "stopping"
	// Restarting: the machine went down by itself and is expected back.
	Restarting Leaving = "restarting"
	// AgentReplaced: the guest agent is being replaced by another version,
	// which takes the screens and shells it served with it.
	AgentReplaced Leaving = "agent replaced"
)

// MachineReader is what WhyGone asks of an engine: the machine's state, and
// (if it is a LeavingReporter) why it is going away.
type MachineReader interface {
	GetMachine(ctx context.Context, env, machine string) (api.Machine, error)
}

// LeavingReporter is what an engine implements when it can tell why a machine
// is going away (the Incus engine and the fake do). Optional: without it, only
// the machine's state is known.
type LeavingReporter interface {
	Leaving(env, machine string) Leaving
}

// StopWait (a variable for the tests) bounds how long anything waits for the state of a machine that is
// being stopped to say so: the clean shutdown the engine allows (30 s by
// default) and the forced stop that follows it.
var StopWait = 40 * time.Second

// Words are what an ended screen or shell is told, for the reasons below.
const (
	WhyStopped       = "the machine stopped"
	WhyStopping      = "the machine is stopping"
	WhyRestarting    = "the machine is restarting"
	WhyAgentReplaced = "the guest agent was replaced"
	WhyRemoved       = "the machine was removed"
)

// WhyGone says why the machine's screens and shells are gone, from what the
// engine says now: "" if it can't be told or the machine runs and nothing is
// known to take it away. leaving is what the engine says about a machine that
// still reads as running.
func WhyGone(ctx context.Context, eng MachineReader, env, machine string) (why string, leaving Leaving) {
	mc, err := eng.GetMachine(ctx, env, machine)
	var ee *Error
	switch {
	case err == nil && mc.State != api.StateRunning:
		return WhyStopped, NotLeaving
	case errors.As(err, &ee) && ee.Kind == KindNotFound:
		return WhyRemoved, NotLeaving
	case err != nil:
		return "", NotLeaving
	}
	r, ok := eng.(LeavingReporter)
	if !ok {
		return "", NotLeaving
	}
	switch l := r.Leaving(env, machine); l {
	case Restarting:
		return WhyRestarting, l
	case AgentReplaced:
		return WhyAgentReplaced, l
	default:
		return "", l
	}
}

// WaitGone waits until the machine's state or the engine's word says why its
// screens or shells ended, asking every poll. It returns "" if ctx ends first
// or nothing explains it within grace.
//
// A machine that is being stopped is waited for longer, up to StopWait: its
// state says it stopped when the guest is done, however long that takes, and
// "the machine stopped" is what a person should be told. If it takes longer
// than that, the reason is "the machine is stopping". A guest that powers
// itself off without any stop event is not known to be leaving, so nothing
// is said for it: the state stream ends what depends on it when it does.
func WaitGone(ctx context.Context, eng MachineReader, env, machine string, grace, poll time.Duration) string {
	start := time.Now()
	for {
		rctx, stop := context.WithTimeout(ctx, 2*poll+time.Second)
		why, leaving := WhyGone(rctx, eng, env, machine)
		stop()
		if why != "" {
			return why
		}
		limit := grace
		if leaving == Stopping {
			limit = StopWait
		}
		if time.Since(start) >= limit {
			if leaving == Stopping {
				return WhyStopping
			}
			return ""
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(poll):
		}
	}
}
