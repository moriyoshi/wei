package api

import "time"

// Logs of machines: what a machine writes to its journal, followed by the
// guest agent, sent to the daemon and kept in its store, when a person turned
// that on for the machine (.agents/docs/design/observability.md, step 2).
//
// The records are what the guest said. They are kept as the facts (control
// characters included, counted in Control); whoever shows one to a person makes
// those characters visible (package logtext does).

// LogSeverity is the syslog priority by name, most severe first.
type LogSeverity string

const (
	LogEmerg   LogSeverity = "emerg"
	LogAlert   LogSeverity = "alert"
	LogCrit    LogSeverity = "crit"
	LogErr     LogSeverity = "err"
	LogWarning LogSeverity = "warning"
	LogNotice  LogSeverity = "notice"
	LogInfo    LogSeverity = "info"
	LogDebug   LogSeverity = "debug"
)

// LogSeverities are the names in the order of their number (0 to 7).
var LogSeverities = [8]LogSeverity{LogEmerg, LogAlert, LogCrit, LogErr, LogWarning, LogNotice, LogInfo, LogDebug}

// Rank is the syslog number of a severity, -1 for a name that is none.
func (s LogSeverity) Rank() int {
	for i, n := range LogSeverities {
		if n == s {
			return i
		}
	}
	return -1
}

// LogKind says what a record is.
type LogKind string

const (
	LogKindEntry    LogKind = "entry"    // a record of the journal
	LogKindGap      LogKind = "gap"      // a stretch the journal no longer had
	LogKindDropped  LogKind = "dropped"  // records the machine's limits did not take
	LogKindRestored LogKind = "restored" // the machine was restored to an earlier state
	LogKindStarted  LogKind = "started"  // the daemon began to follow
)

// Limits of a record and of a machine's stream. The agent keeps them, and the
// daemon keeps them again: a guest is not trusted.
const (
	LogMaxMessage       = 64 << 10 // bytes of a message kept
	LogMaxOversize      = 16 << 10 // bytes of the message of an entry of over LogOversizeEntry
	LogOversizeEntry    = 1 << 20  // an entry this large (all its fields) is "oversize"
	LogMaxFields        = 16       // fields kept besides the message
	LogMaxFieldValue    = 1 << 10  // bytes of a field's value
	LogMaxUnit          = 256      // characters of a unit or identifier
	LogMaxFieldsSeen    = 256      // fields of an entry looked at; more are counted and dropped
	LogRatePerSecond    = 500      // records a second a machine may send, on average
	LogRateBurst        = 2000     // and in a burst
	LogBytesPerSecond   = 2 << 20  // bytes of messages a second a machine may send
	LogBytesBurst       = 8 << 20
	LogMaxQuery         = 256 // characters of a search text
	LogDefaultPageSize  = 200
	LogMaxPageSize      = 1000
	LogDefaultRetention = 7 * 24 * time.Hour
	LogDefaultMaxBytes  = 512 << 20
	// LogSkew: a time that the machine gives and that is further than this
	// from the host's is marked (TimeSkewed).
	LogSkew = time.Minute
)

// LogGapInfo says what a gap, or a restore, was.
type LogGapInfo struct {
	From   *time.Time `json:"from,omitempty"`
	To     *time.Time `json:"to,omitempty"`
	Reason string     `json:"reason,omitempty"`
	// Entries is how many records the journal numbered in the gap, when it says.
	Entries int64 `json:"entries,omitempty"`
}

// LogDropped counts what the limits on a machine left out.
type LogDropped struct {
	Rate      int64 `json:"rate,omitempty"`
	Oversize  int64 `json:"oversize,omitempty"`
	Fields    int64 `json:"fields,omitempty"`
	Truncated int64 `json:"truncated,omitempty"`
	Control   int64 `json:"control,omitempty"`
	Binary    int64 `json:"binary,omitempty"`
	Store     int64 `json:"store,omitempty"`
}

// Add adds b to d.
func (d *LogDropped) Add(b LogDropped) {
	d.Rate += b.Rate
	d.Oversize += b.Oversize
	d.Fields += b.Fields
	d.Truncated += b.Truncated
	d.Control += b.Control
	d.Binary += b.Binary
	d.Store += b.Store
}

// Zero reports whether nothing was left out.
func (d LogDropped) Zero() bool { return d == LogDropped{} }

// LogRecord is one record.
type LogRecord struct {
	ID         string      `json:"id"`
	Kind       LogKind     `json:"kind"`
	Time       time.Time   `json:"time"`
	ReceivedAt time.Time   `json:"received_at"`
	TimeSkewed bool        `json:"time_skewed,omitempty"`
	Severity   LogSeverity `json:"severity,omitempty"`
	Unit       string      `json:"unit,omitempty"`
	Identifier string      `json:"identifier,omitempty"`
	PID        int         `json:"pid,omitempty"`
	Boot       string      `json:"boot,omitempty"`
	Message    string      `json:"message,omitempty"`
	// Source is where the record came from: the journal (absent) or OTLP, sent by an application.
	Source LogRecordSource `json:"source,omitempty"`
	// TraceID and SpanID (hex) link a record of OTLP to the span it was written in.
	TraceID   string `json:"trace_id,omitempty"`
	SpanID    string `json:"span_id,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Control   int    `json:"control,omitempty"`
	// Fields are a few more journal fields: at most LogMaxFields, each value at
	// most LogMaxFieldValue bytes.
	Fields  map[string]string `json:"fields,omitempty"`
	Gap     *LogGapInfo       `json:"gap,omitempty"`
	Dropped *LogDropped       `json:"dropped,omitempty"`
}

// LogState says how following a machine's journal goes.
type LogState string

const (
	LogsOff         LogState = "off"
	LogsFollowing   LogState = "following"
	LogsBehind      LogState = "behind"
	LogsWaiting     LogState = "waiting"
	LogsNoJournal   LogState = "no_journal"
	LogsUnsupported LogState = "unsupported"
	LogsFailing     LogState = "failing"
)

// LogSource says where "logs are on" comes from.
type LogSource string

const (
	LogSourceProject LogSource = "project" // the Vagrantfile
	LogSourcePerson  LogSource = "person"  // setMachineLogs
	LogSourceDefault LogSource = "default" // neither: off
)

// LogStatus is the state of one machine's logs.
type LogStatus struct {
	Machine       Name        `json:"machine"`
	Enabled       bool        `json:"enabled"`
	Source        LogSource   `json:"source"`
	State         LogState    `json:"state"`
	Reason        string      `json:"reason,omitempty"`
	Reader        string      `json:"reader,omitempty"`
	BehindSeconds int         `json:"behind_seconds,omitempty"`
	LastRecordAt  *time.Time  `json:"last_record_at,omitempty"`
	Records       int64       `json:"records"`
	Bytes         int64       `json:"bytes"`
	Oldest        *time.Time  `json:"oldest,omitempty"`
	Dropped       *LogDropped `json:"dropped,omitempty"`
	Gaps          int64       `json:"gaps,omitempty"`
}

// LogStoreUsage is what the store holds.
type LogStoreUsage struct {
	Bytes          int64      `json:"bytes"`
	LimitBytes     int64      `json:"limit_bytes"`
	Records        int64      `json:"records"`
	RetentionHours int        `json:"retention_hours,omitempty"`
	Oldest         *time.Time `json:"oldest,omitempty"`
}

// EnvironmentLogStatus is the answer of getEnvironmentLogStatus.
type EnvironmentLogStatus struct {
	Machines []LogStatus   `json:"machines"`
	Store    LogStoreUsage `json:"store"`
}

// LogPage is the answer of queryMachineLogs.
type LogPage struct {
	Records []LogRecord `json:"records"`
	Next    string      `json:"next,omitempty"`
	// SearchedTo is how far the search has looked (see the schema); only with Next.
	SearchedTo *time.Time `json:"searched_to,omitempty"`
	Status     *LogStatus `json:"status,omitempty"`
}

// LogsDeleted is the answer of deleteMachineLogs.
type LogsDeleted struct {
	Records int64 `json:"records"`
	Bytes   int64 `json:"bytes"`
}

// LogSettings is the body of setMachineLogs. Enabled null forgets the person's
// choice.
type LogSettings struct {
	Enabled   *bool `json:"enabled"`
	FromStart bool  `json:"from_start,omitempty"`
}

// LogEvent names of the events of followMachineLogs.
const (
	LogEventRecord = "record"
	LogEventStatus = "status"
	LogEventLagged = "lagged"
)
