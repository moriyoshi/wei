// Package volumes is the daemon's volume service (docs/volumes.md): files shared between the machines of an environment. A volume
// of kind shared is an Incus custom storage volume attached to the machines that are its members; the service keeps the records
// (which volumes an environment has, who the members are, which dynamic mounts were asked for), makes and removes the Incus objects,
// and has the engine bring each member machine's disk devices to what the member list says.
package volumes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
)

// Errors a Storage returns.
var (
	// ErrForeign: an object of the name exists in Incus and this daemon did not make it.
	ErrForeign = errors.New("an Incus volume of that name exists that this daemon did not make")
	// ErrInUse: Incus refuses to remove the volume, an instance has it.
	ErrInUse = errors.New("an instance still has the volume")
	// ErrNoEnvironment: the Host knows no such environment.
	ErrNoEnvironment = errors.New("no such environment")
	// ErrNoVolume: the Incus volume is not there.
	ErrNoVolume = errors.New("the Incus volume is not there")
	// ErrSnapshotExists: the volume has a snapshot of that name.
	ErrSnapshotExists = errors.New("the volume has a snapshot of that name")
	// ErrNoSnapshot: the volume has no snapshot of that name.
	ErrNoSnapshot = errors.New("the volume has no snapshot of that name")
	// ErrExists: an Incus volume of that name exists and this daemon made it (a volume it has no record of).
	ErrExists = errors.New("an Incus volume of that name exists already")
	// ErrRunning: Incus refuses to restore a volume that a running instance has.
	ErrRunning = errors.New("a running instance has the volume")
)

// Snap is a snapshot of an Incus volume.
type Snap struct {
	Name      string
	CreatedAt time.Time
}

// Labels are the keys that mark an Incus volume as ours.
const (
	LabelManaged     = "user.wei.managed"
	LabelEnvironment = "user.wei.environment"
	LabelVolume      = "user.wei.volume"
	// LabelInitialMode is Incus's own key for the mode of a volume's root folder at its creation; it travels with the labels to Storage.Ensure.
	LabelInitialMode = "initial.mode"
)

// Storage is where the files of shared volumes are kept: Incus's custom volumes (incusstore.go), or memory in the fake daemon.
type Storage interface {
	// Pool is the storage pool volumes go to.
	Pool(ctx context.Context) (string, error)
	// Ensure makes the volume if it does not exist, and says whether the pool holds it to size (when size > 0). One that exists
	// and is ours is left as it is (its size is Resize's business); one that is not ours is ErrForeign.
	Ensure(ctx context.Context, pool, name string, size int64, labels map[string]string) (enforced bool, err error)
	// Resize changes the quota of a volume of ours.
	Resize(ctx context.Context, pool, name string, size int64) (enforced bool, err error)
	// Remove deletes a volume of ours. Gone already is no error; not ours is ErrForeign; used by an instance, ErrInUse.
	Remove(ctx context.Context, pool, name string) error
	// Usage is what the volume holds in bytes (0 when it can't say).
	Usage(ctx context.Context, pool, name string) int64
	// Snapshots lists the snapshots of a volume of ours, oldest first; Snapshot takes one (ErrSnapshotExists when the name is in use);
	// DeleteSnapshot removes one (ErrNoSnapshot when there is none); Restore puts the volume back to one (ErrRunning when a running
	// instance has the volume, ErrNoSnapshot). All of them: ErrNoVolume when the volume is not there, ErrForeign when it is not ours.
	Snapshots(ctx context.Context, pool, name string) ([]Snap, error)
	Snapshot(ctx context.Context, pool, name, snap string) error
	DeleteSnapshot(ctx context.Context, pool, name, snap string) error
	Restore(ctx context.Context, pool, name, snap string) error
	// Export streams a backup tarball (gzip) of a volume of ours, with its snapshots, to w. The volume may be in use.
	Export(ctx context.Context, pool, name string, w io.Writer) error
	// Import makes the volume name from a backup tarball that the caller has scanned (scanBackup): the volume has the labels and, when
	// size > 0, that quota, whatever the tarball said, and none of the other settings it carried. ErrExists when a volume of ours is
	// there; ErrForeign when one that is not ours is.
	Import(ctx context.Context, pool, name string, size int64, labels map[string]string, r io.Reader) (enforced bool, err error)
}

// MachineInfo is a machine of an environment as the service needs to know it.
type MachineInfo struct {
	Name    string
	Type    api.MachineType
	Running bool
}

// Host is the engine as the service sees it.
type Host interface {
	// Machines lists the machines of the environment that exist (are created). ErrNoEnvironment when there is no such
	// environment; any other error means the answer can't be had now (nothing is concluded from it).
	Machines(ctx context.Context, env string) ([]MachineInfo, error)
	// Apply brings the volume devices of one machine's instance to the member list (engine.Volumer.VolumeApply).
	Apply(ctx context.Context, env, machine string) ([]engine.VolumeAttach, error)
	// Support says why a machine can't be a member of a shared volume ("" when it can).
	Support(ctx context.Context, env, machine string) string
}

// Refusal is an answer of the service that is neither a request error nor a conflict: a 403 or a 429.
type Refusal struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration
}

func (r *Refusal) Error() string { return r.Message }

func notMember(machine, volume string) error {
	return &Refusal{Status: http.StatusForbidden, Code: api.CodeVolumeNotMember,
		Message: fmt.Sprintf("machine %s is not a member of volume %s, and a machine mounts only the volumes it is a member of: a person adds it (wei volume member add)", machine, volume)}
}

func invalid(pointer, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	return engine.Invalid(api.FieldErrors{{Pointer: pointer, Reason: msg}}, "%s: %s", pointer, msg)
}

func conflict(code, format string, args ...any) error {
	e := engine.Conflict(format, args...)
	e.Code = code
	return e
}
