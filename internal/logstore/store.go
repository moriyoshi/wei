// Package logstore is what the daemon needs of a place to keep machines' logs:
// the interface Store, and a memory implementation for tests (Memory), which is
// not a store to ship. The real one is made on its own (IMBH, see
// .agents/docs/design/observability.md, step 2) and has to pass
// storetest.Run.
//
// A record's ID is assigned by the store and ascends in the order the records
// were appended (for all machines, so that an ID tells "kept before"): the IDs
// are of one width and compare as strings, which is how the daemon tells a
// record it has seen from a newer one.
package logstore

import (
	"context"
	"errors"
	"time"

	"github.com/moriyoshi/wei/api"
)

// Key names a machine: logs are kept by environment and machine.
type Key struct{ Env, Machine string }

// ErrUnavailable is what a store that lives in a program of its own answers when that
// program is not running or does not answer. The API says `503 log_store_unavailable`; the
// status of a machine with logs on says `failing`; what the machines write waits in their
// journals (the daemon keeps the position, and acknowledges nothing it has not stored).
var ErrUnavailable = errors.New("the log store is not running")

// NoStoreError is what the daemon's routing store (package pluginstore) answers when the environment has no store to ask: no plugin that keeps logs
// is turned on in it (or it is turned on and not answering). It is an ErrUnavailable with words for a person.
type NoStoreError struct {
	// Env is the environment that has none.
	Env string
	// Reason says what to do or what is wrong, as a sentence without a full stop.
	Reason string
	// Asleep says the store is turned on and stopped because no machine of the environment runs: nothing is wrong, and a person's read starts it.
	Asleep bool
}

func (e *NoStoreError) Error() string { return e.Reason }

// Is makes it an ErrUnavailable.
func (e *NoStoreError) Is(target error) bool { return target == ErrUnavailable }

// Asleep says whether err is a store that is turned on and stopped (NoStoreError.Asleep).
func Asleep(err error) bool {
	var ns *NoStoreError
	return errors.As(err, &ns) && ns.Asleep
}

// EnvUsage is what a store that keeps a separate store for each environment (the daemon's routing store) offers in place of Usage, which has no environment to ask.
type EnvUsage interface {
	UsageOf(ctx context.Context, env string) (api.LogStoreUsage, error)
}

// Forgetter is what a store that can be asleep offers for a destroyed machine: Forget returns at once, and the records go when the store can
// do it (the daemon keeps the request until then). A store without it is asked DeleteMachine.
type Forgetter interface {
	Forget(ctx context.Context, k Key)
}

// ErrClosed is what a store answers after Close.
var ErrClosed = errors.New("the log store is closed")

// ErrBadPage is a page token that is not the store's, or is of another query.
var ErrBadPage = errors.New("not a page of this query")

// Checkpoint is where the follower of a machine's journal had got to, kept with
// the records it covers so that both are stored or neither (a restart then
// neither loses nor doubles an entry).
type Checkpoint struct {
	// Cursor is the journal's cursor of the last item stored (opaque to the store).
	Cursor string `json:"cursor,omitempty"`
	// Boot is the machine's boot id of that item, Time its time (to size a gap,
	// never to decide anything: the guest says it).
	Boot string    `json:"boot,omitempty"`
	Time time.Time `json:"time,omitempty"`
	// Guest is the id of the machine the cursor belongs to (a machine that was
	// replaced under the same name has another).
	Guest string `json:"guest,omitempty"`
	// Generation is Incus's generation id of that machine (volatile.uuid.generation) when the cursor was
	// stored: it changes when the machine is restored to a snapshot, and the daemon, seeing another one with
	// the same Guest, writes a `restored` record.
	Generation string `json:"generation,omitempty"`
	// Mono is the monotonic time (microseconds in the boot Boot) of that item: the guest skips what of the same
	// boot it holds already when its cursor is gone. The wall clock (Time) is not used for it: it can be set back.
	Mono int64 `json:"mono,omitempty"`
}

// Filter selects records. A zero field selects everything.
type Filter struct {
	// Since and Until bound ReceivedAt: Since <= ReceivedAt < Until.
	Since, Until time.Time
	// Text is a plain string the message contains, not case sensitive.
	Text string
	// MinSeverity: records at least this severe (rank: 0 emerg to 7 debug);
	// nil selects every one. Records without a severity (a gap) pass.
	MinSeverity *int
	// Unit is the unit, or the identifier of a record that has no unit.
	Unit string
	// Boot is a boot id.
	Boot string
	// Trace is a trace id (hex): the records an application wrote inside it.
	Trace string
	// Source selects the records of the journal or those OTLP brought; empty selects both.
	Source api.LogRecordSource
	// After selects records kept after this ID (exclusive).
	After string
}

// Query is a read.
type Query struct {
	Filter
	// Desc: newest first.
	Desc  bool
	Limit int
	// Page is the Next of an earlier answer to the same query.
	Page string
}

// Page is an answer.
type Page struct {
	Records []api.LogRecord
	// Next is empty when there is no more. A page can hold fewer records than asked for, even none, and
	// still have a Next: a search that matches little may stop at the time it is allowed.
	Next string
	// SearchedTo is the ReceivedAt of the last record the search looked at, matching or not (the oldest
	// for a descending query, the newest for an ascending one): how far it has got. Zero when there is no
	// Next or the store can't tell.
	SearchedTo time.Time `json:"searched_to,omitempty"`
}

// Deleted is what DeleteMachine removed.
type Deleted struct{ Records, Bytes int64 }

// MachineUsage is what a store holds for a machine.
type MachineUsage struct {
	Records, Bytes int64
	Oldest, Newest time.Time // of ReceivedAt; zero when empty
}

// Options set the retention. Zero fields take the defaults of the product (7 days,
// 512 MiB).
type Options struct {
	Retention time.Duration
	MaxBytes  int64
	// Now is the clock (tests).
	Now func() time.Time
}

// WithDefaults fills the zero fields.
func (o Options) WithDefaults() Options {
	if o.Retention <= 0 {
		o.Retention = api.LogDefaultRetention
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = api.LogDefaultMaxBytes
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// Store keeps records. All methods are safe for concurrent use.
type Store interface {
	// Append keeps records of a machine, in order, and the checkpoint with them,
	// atomically. It sets each record's ID and returns the records as kept. A
	// store that is full for the machine's share keeps what it can and says how
	// many it did not in the second result (counted as dropped.store); that is
	// not an error.
	Append(ctx context.Context, k Key, recs []api.LogRecord, cp *Checkpoint) (kept []api.LogRecord, notKept int, err error)
	// Checkpoint is the last one appended for the machine.
	Checkpoint(ctx context.Context, k Key) (Checkpoint, bool, error)
	// Query reads records of one machine.
	Query(ctx context.Context, k Key, q Query) (Page, error)
	// DeleteMachine removes every record and the checkpoint of a machine.
	DeleteMachine(ctx context.Context, k Key) (Deleted, error)
	// MachineUsage is what the machine has stored.
	MachineUsage(ctx context.Context, k Key) (MachineUsage, error)
	// Usage is what the whole store holds, and its limits.
	Usage(ctx context.Context) (api.LogStoreUsage, error)
	// Close releases the store. Later calls give ErrClosed.
	Close() error
}

// Size is the bytes a record counts for in a store's limits: the text it holds
// and a fixed amount for the rest.
func Size(r api.LogRecord) int64 {
	n := int64(96 + len(r.Message) + len(r.Unit) + len(r.Identifier) + len(r.Boot))
	for k, v := range r.Fields {
		n += int64(len(k) + len(v) + 8)
	}
	if r.Gap != nil {
		n += int64(len(r.Gap.Reason)) + 48
	}
	return n
}

// Matches reports whether a record passes a filter (the severity, text, unit
// and boot parts and the times; not After). Stores may use their own index and
// must give the same answer.
func (f Filter) Matches(r api.LogRecord) bool {
	if !f.Since.IsZero() && r.ReceivedAt.Before(f.Since) {
		return false
	}
	if !f.Until.IsZero() && !r.ReceivedAt.Before(f.Until) {
		return false
	}
	if f.MinSeverity != nil && r.Severity != "" && r.Severity.Rank() > *f.MinSeverity {
		return false
	}
	if f.Unit != "" {
		u := r.Unit
		if u == "" {
			u = r.Identifier
		}
		if u != f.Unit {
			return false
		}
	}
	if f.Boot != "" && r.Boot != f.Boot {
		return false
	}
	if f.Trace != "" && r.TraceID != f.Trace {
		return false
	}
	if f.Source != "" && (r.Source == api.LogFromOTLP) != (f.Source == api.LogFromOTLP) {
		return false
	}
	if f.Text != "" && !containsFold(r.Message, f.Text) {
		return false
	}
	return true
}
