package api

import "github.com/moriyoshi/wei/api"

// The machine's journal over the host's session (the target "logs", capability
// CapLogs).
//
// The host opens a stream of its own, so that it can't hold up a terminal or a
// screen (each stream has its own window), and sends one JSON line, LogsOpen.
// Both sides then send JSON lines of at most MaxLogsLine bytes:
//
//	guest to host: LogsMsg: hello, then entries, gaps, drops and positions
//	host to guest: LogsAck: the number of bytes of the guest's lines it has dealt
//	               with (stored, for entries)
//
// The guest sends no more than Window bytes beyond what has been acknowledged
// and then waits (reading the journal is stopped, and the journal is the
// buffer: nothing is held in the agent). The host keeps no state but what it
// stored with the records (the cursor of the last line), so that either side
// restarting neither loses nor repeats an entry. The agent ends the stream
// when the host does. Closing the stream from the host ends the follower and the
// journalctl it runs.
const (
	MuxTargetLogs = "logs"
	// CapLogs: the target "logs" follows the systemd journal (or says why it
	// can't).
	CapLogs = "logs/1"

	// MaxLogsLine bounds one line each way.
	MaxLogsLine = 1 << 20
	// DefaultLogsWindow is the unacknowledged bytes the guest may send.
	DefaultLogsWindow = 2 << 20
	MaxLogsWindow     = 16 << 20
	// LogsProto is the version of this protocol.
	LogsProto = 1
)

// LogsOpen is what the host sends first.
type LogsOpen struct {
	V int `json:"v"`
	// Cursor is the journal's cursor of the last item the host stored; empty for
	// a first start.
	Cursor string `json:"cursor,omitempty"`
	// Boot and Time are what the host stored with the cursor (a boot id, and
	// microseconds since 1970 of the last item), to say how large a gap is.
	// They decide nothing: the guest says them.
	Boot string `json:"boot,omitempty"`
	Time int64  `json:"time,omitempty"`
	// Mono is the monotonic time (microseconds in that boot) of the last item the host stored. When the cursor is no
	// use and the boot is the same, the entries of it up to Mono are not sent again: the monotonic clock only grows
	// within a boot, which the wall clock (set back by NTP) does not.
	Mono int64 `json:"mono,omitempty"`
	// FromStart: with no cursor, read what the journal holds; else start at its end.
	FromStart bool `json:"from_start,omitempty"`
	// Window: bytes the guest may have unacknowledged (0: DefaultLogsWindow).
	Window int `json:"window,omitempty"`
	// RatePerSecond and Burst lower the limits of the guest (0: the defaults).
	RatePerSecond int `json:"rate,omitempty"`
	Burst         int `json:"burst,omitempty"`
}

// LogsAck is what the host sends back, a line at a time.
type LogsAck struct {
	Ack int64 `json:"ack"`
}

// Types of a LogsMsg.
const (
	LogsHello = "hello" // first: what is read
	LogsState = "state" // the journal can't be followed (State, Reason); the stream ends
	LogsEntry = "entry" // a record
	LogsGap   = "gap"   // a stretch the journal no longer had, or a restored machine
	LogsDrop  = "drop"  // what the limits left out since the last one
	LogsPos   = "pos"   // nothing new: where it is, and whether it is at the end
)

// LogsMsg is a line from the guest. C is the cursor after the item: the host
// stores it with the item. Fields not used by a type are empty.
type LogsMsg struct {
	T string `json:"t"`
	C string `json:"c,omitempty"`

	// hello
	Reader string `json:"reader,omitempty"`
	Boot   string `json:"boot,omitempty"` // the machine's current boot id (also on entry)

	// state: "no_journal", "unsupported" or "failing"; gap: Reason too
	State  string `json:"state,omitempty"`
	Reason string `json:"reason,omitempty"`

	// entry
	TS    int64             `json:"ts,omitempty"`   // microseconds since 1970, as the journal says
	Mono  int64             `json:"mono,omitempty"` // microseconds since the boot began, as the journal says
	Pri   *int              `json:"p,omitempty"`
	Unit  string            `json:"unit,omitempty"`
	Ident string            `json:"id,omitempty"`
	PID   int               `json:"pid,omitempty"`
	Msg   string            `json:"m,omitempty"`
	Trunc bool              `json:"trunc,omitempty"`
	Ctl   int               `json:"ctl,omitempty"`
	Bin   bool              `json:"bin,omitempty"`
	Over  bool              `json:"over,omitempty"` // the entry was over api.LogOversizeEntry
	More  bool              `json:"more,omitempty"` // fields were left out
	F     map[string]string `json:"f,omitempty"`

	// gap: Kind is "gap" or "restored"; From and To are microseconds (0: not known)
	Kind    string `json:"kind,omitempty"`
	From    int64  `json:"from,omitempty"`
	To      int64  `json:"to,omitempty"`
	Entries int64  `json:"n,omitempty"`

	// drop
	D *api.LogDropped `json:"d,omitempty"`

	// pos: Up is true at the end of the journal; Behind is how many seconds
	// the last entry read is behind the guest's clock when that is over a
	// few seconds.
	Up     bool `json:"up,omitempty"`
	Behind int  `json:"behind,omitempty"`
}
