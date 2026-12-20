package incusengine

import (
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
)

// A guest that reboots passes through Stopped in Incus. From Incus's source
// (the stop hook of the qemu and lxc drivers):
//
//   - The hook takes an operation lock named "restart" for a reboot the guest
//     asked for, keeps it while the instance is down and starts it again, and
//     then sends instance-restarted. Anything that asks for a change meanwhile
//     is refused with `Instance is busy running a "restart" operation`. The
//     lock isn't visible through the API.
//   - No instance-stopped and no instance-shutdown event is sent for a
//     reboot. Every other way an instance stops sends one of them: stopped
//     when someone asked through the API (Stop(), including ours), shutdown
//     when the guest powered itself off or died. Incus also restarts an
//     instance by itself (boot.autorestart) on a "restart" lock, quietly.
//   - A VM's guest-initiated reset that QEMU can carry out itself never even
//     reaches Stopped; only instance-restarted tells of it.
//   - The window is the guest's shutdown plus a start: about 2 s for the VM
//     measured on Incus 7.7 (RUNNING with no agent for ~13 s, STOPPED for 2 s,
//     RUNNING again, the agent 12 s later), which is what a cloud image does
//     by itself during its first boot.
//
// Error is the same window seen a moment earlier: the status is Error when the
// QEMU process still exists but its monitor doesn't answer (statusCode in
// driver_qemu.go), which is what the first boot's restart of a VM does while
// QEMU is being replaced. Measured on a real VM: Error ~15 s after the start,
// then Stopped, then Running again.
//
// So a stopped instance is not a stopped machine until Incus said it was (a
// stop event after it was last seen running) or it has stayed stopped for
// longer than any restart takes (Options.RebootGrace).

// lifeInfo is what is remembered of one instance.
type lifeInfo struct {
	runningAt time.Time // the last read that saw it running
	stoppedAt time.Time // when a read first saw it stopped after that; zero while it runs
	stopEvent time.Time // the last stop event, or the last stop this daemon asked for
	// stopPending: this daemon asked for a stop and has not started the
	// machine since. Reads that still find it running (the request is on its
	// way, or the guest is shutting down) are not a later sighting of a
	// running machine: they would make the stop that follows look like a
	// reboot nobody reported.
	stopPending bool
}

// noteEvent records a lifecycle event.
func (e *Engine) noteEvent(ev incus.Event) {
	if ev.Instance == "" {
		return
	}
	switch ev.Action {
	case "instance-stopped", "instance-shutdown":
		e.mu.Lock()
		e.lifeLocked(ev.Instance).stopEvent = time.Now()
		e.mu.Unlock()
	case "instance-deleted":
		e.mu.Lock()
		delete(e.life, ev.Instance)
		e.mu.Unlock()
	}
}

// noteStop records that the instance is being stopped for good: by an event,
// or by this daemon about to ask for it. The request is recorded before the
// call so that the state read right after it never mistakes it for a reboot.
func (e *Engine) noteStop(name string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	li := e.lifeLocked(name)
	li.stopEvent, li.stopPending = time.Now(), true
}

// noteStart records that this daemon starts the machine: what it reads as
// running from now on is a new sighting.
func (e *Engine) noteStart(name string) {
	e.mu.Lock()
	e.lifeLocked(name).stopPending = false
	e.mu.Unlock()
}

func (e *Engine) lifeLocked(name string) *lifeInfo {
	li := e.life[name]
	if li == nil {
		li = &lifeInfo{}
		e.life[name] = li
	}
	return li
}

// noteStatusLocked records what a read of the instance saw. Only Running
// counts as running: the Stopping of a stop that was asked for must not look
// like a later sighting of a running machine.
func (e *Engine) noteStatusLocked(name string, code iapi.StatusCode) {
	li := e.lifeLocked(name)
	switch code {
	case iapi.Running, iapi.Ready:
		if !li.stopPending {
			li.runningAt, li.stoppedAt = time.Now(), time.Time{}
		}
	case iapi.Stopped, iapi.Error:
		if li.stoppedAt.IsZero() && !li.runningAt.IsZero() {
			li.stoppedAt = time.Now()
			// Nothing would look at the machine again if it never came back
			// and Incus never said why: the grace ending must be noticed.
			name := name
			time.AfterFunc(e.o.RebootGrace+50*time.Millisecond, func() {
				if e.ctx.Err() == nil {
					e.refresh(e.ctx, name)
				}
			})
		}
	}
}

// noteStatus records what a read of one instance saw.
func (e *Engine) noteStatus(name string, code iapi.StatusCode) {
	e.mu.Lock()
	e.noteStatusLocked(name, code)
	e.mu.Unlock()
}

// rebooting says whether the instance, which reads as stopped or in error, is probably
// restarting: it was running, no stop event has come since, and it has been
// down for less than the grace.
func (e *Engine) rebooting(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	li := e.life[name]
	if li == nil || li.stoppedAt.IsZero() || li.stopEvent.After(li.runningAt) {
		return false
	}
	return time.Since(li.stoppedAt) < e.o.RebootGrace
}

// stopEventSince says whether a stop event (or a stop this daemon asked for)
// came after t.
func (e *Engine) stopEventSince(name string, t time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	li := e.life[name]
	return li != nil && li.stopEvent.After(t)
}
