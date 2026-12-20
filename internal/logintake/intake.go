// Package logintake is how the daemon takes in what a machine's guest agent says
// about its journal: the guest is not trusted, so every limit of the API is
// checked again here, a machine's name is never taken from a line, control
// characters are counted, and a machine's rate is held to the limits.
package logintake

import (
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/logtext"
)

// A guest is not trusted: what its agent says about an entry is checked again here
// with the limits of the API, and the machine's name on the record is the one
// the daemon followed, never one from the line.

// CutBytes cuts s to at most n bytes at a character boundary.
func CutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s[max(0, len(s)-utf8.UTFMax):]) {
		s = s[:len(s)-1]
	}
	return s
}

// Label makes a unit, an identifier or a field's value a short plain text:
// valid, with control characters made into "?" and at most max bytes.
func Label(s string, max int) string {
	s = strings.ToValidUTF8(s, "�")
	if logtext.Count(s) != 0 || strings.ContainsRune(s, '\n') {
		var b strings.Builder
		for _, r := range s {
			if logtext.Hidden(r) || r == '\n' {
				r = '?'
			}
			b.WriteRune(r)
		}
		s = b.String()
	}
	return CutBytes(s, max)
}

func fieldNameOK(n string) bool {
	if n == "" || len(n) > 64 {
		return false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// microTime is a time given as microseconds since 1970; false when the guest's
// number is not a time worth having.
func microTime(us int64) (time.Time, bool) {
	if us <= 0 || us > 253402300799*1e6 { // year 9999
		return time.Time{}, false
	}
	return time.UnixMicro(us).UTC(), true
}

// EntryRecord makes the record of an entry line, checked. live says the machine
// is at the end of its journal, so that an old time is a wrong clock and not
// a catch-up. d gets what was cut or marked, for the status.
func EntryRecord(m agentapi.LogsMsg, now time.Time, live bool, d *api.LogDropped) api.LogRecord {
	r := api.LogRecord{Kind: api.LogKindEntry, ReceivedAt: now}
	r.Time = now
	if t, ok := microTime(m.TS); ok {
		r.Time = t
		diff := t.Sub(now)
		if diff > api.LogSkew || diff < -api.LogSkew && live {
			r.TimeSkewed = true
		}
	}
	if m.Pri != nil && *m.Pri >= 0 && *m.Pri < len(api.LogSeverities) {
		r.Severity = api.LogSeverities[*m.Pri]
	}
	r.Unit = Label(m.Unit, api.LogMaxUnit)
	r.Identifier = Label(m.Ident, api.LogMaxUnit)
	if m.PID > 0 && m.PID < 1<<31 {
		r.PID = m.PID
	}
	r.Boot = Label(m.Boot, 64)
	limit := api.LogMaxMessage
	if m.Over {
		limit = api.LogMaxOversize
		d.Oversize++
	}
	r.Message = strings.ToValidUTF8(m.Msg, "�")
	if len(r.Message) > limit {
		r.Message = CutBytes(r.Message, limit)
		r.Truncated = true
	}
	if m.Trunc || m.Over {
		r.Truncated = true
	}
	if r.Truncated {
		d.Truncated++
	}
	// Counted here, not taken from the line.
	r.Control = logtext.Count(r.Message)
	if r.Control > 0 {
		d.Control++
	}
	if m.Bin {
		d.Binary++
	}
	cut := m.More
	if len(m.F) > 0 {
		names := make([]string, 0, len(m.F))
		for k := range m.F {
			names = append(names, k)
		}
		sort.Strings(names) // which ones stay does not depend on the map
		for _, k := range names {
			if len(r.Fields) >= api.LogMaxFields || !fieldNameOK(k) {
				cut = true
				continue
			}
			if r.Fields == nil {
				r.Fields = map[string]string{}
			}
			r.Fields[k] = Label(m.F[k], api.LogMaxFieldValue)
		}
	}
	if cut {
		d.Fields++
	}
	return r
}

// RecordSize is what an entry costs a machine's byte budget.
func RecordSize(r api.LogRecord) int64 {
	n := int64(len(r.Message) + len(r.Unit) + len(r.Identifier) + 64)
	for k, v := range r.Fields {
		n += int64(len(k) + len(v))
	}
	return n
}

// GapRecord makes the record of a gap or of a restore.
func GapRecord(m agentapi.LogsMsg, now time.Time) api.LogRecord {
	kind := api.LogKindGap
	if m.Kind == "restored" {
		kind = api.LogKindRestored
	}
	g := &api.LogGapInfo{Reason: Label(m.Reason, 512), Entries: max(m.Entries, 0)}
	if t, ok := microTime(m.From); ok {
		g.From = &t
	}
	if t, ok := microTime(m.To); ok {
		g.To = &t
	}
	r := api.LogRecord{Kind: kind, Time: now, ReceivedAt: now, Gap: g, Boot: Label(m.Boot, 64)}
	return r
}

// Bucket is a token bucket.
type Bucket struct {
	tokens, rate, burst float64
	last                time.Time
}

func NewBucket(rate, burst float64, now time.Time) *Bucket {
	return &Bucket{tokens: burst, rate: rate, burst: burst, last: now}
}

func (b *Bucket) Take(n float64, now time.Time) bool {
	if dt := now.Sub(b.last).Seconds(); dt > 0 {
		b.tokens = min(b.burst, b.tokens+dt*b.rate)
		b.last = now
	}
	if b.tokens < n {
		return false
	}
	b.tokens -= n
	return true
}

// Recheck makes a record that is about to be stored fit the limits of the API, whoever made it: the log store plugin runs it on every record the daemon
// hands it to keep (the journal's records, which the daemon makes from the guest agent's frames), so that a bug in the daemon's conversion can't put an uncut
// line, a control character in a label or an unbounded set of fields in the store. It never fails: what does not fit is cut or made plain. It reports whether
// it changed anything. A record of the journal has no trace and span ids and no source of OTLP; those are the OTLP path's.
func Recheck(r *api.LogRecord) (changed bool) {
	before := *r
	beforeFields := len(r.Fields)
	switch r.Kind {
	case api.LogKindEntry, api.LogKindGap, api.LogKindDropped, api.LogKindRestored, api.LogKindStarted:
	default:
		r.Kind = api.LogKindEntry
	}
	r.Unit, r.Identifier, r.Boot = Label(r.Unit, api.LogMaxUnit), Label(r.Identifier, api.LogMaxUnit), Label(r.Boot, 64)
	if !utf8.ValidString(r.Message) {
		r.Message = strings.ToValidUTF8(r.Message, "�")
	}
	if len(r.Message) > api.LogMaxMessage {
		r.Message = CutBytes(r.Message, api.LogMaxMessage)
		r.Truncated = true
	}
	r.Control = logtext.Count(r.Message)
	if r.PID < 0 || r.PID >= 1<<31 {
		r.PID = 0
	}
	if r.Source != api.LogFromOTLP {
		r.Source, r.TraceID, r.SpanID = "", "", ""
	}
	if len(r.Fields) > 0 {
		names := make([]string, 0, len(r.Fields))
		for k := range r.Fields {
			names = append(names, k)
		}
		sort.Strings(names)
		out := map[string]string{}
		for _, k := range names {
			if len(out) >= api.LogMaxFields || (r.Source != api.LogFromOTLP && !fieldNameOK(k)) || len(k) > 256 {
				continue
			}
			out[Label(k, 256)] = Label(r.Fields[k], api.LogMaxFieldValue)
		}
		r.Fields = out
	}
	if r.Gap != nil {
		g := *r.Gap
		g.Reason = Label(g.Reason, 512)
		g.Entries = max(g.Entries, 0)
		r.Gap = &g
	}
	changed = r.Kind != before.Kind || r.Unit != before.Unit || r.Identifier != before.Identifier || r.Boot != before.Boot || r.Message != before.Message ||
		r.Control != before.Control || r.PID != before.PID || r.Source != before.Source || r.TraceID != before.TraceID || r.SpanID != before.SpanID ||
		len(r.Fields) != beforeFields || r.Truncated != before.Truncated
	return changed
}
