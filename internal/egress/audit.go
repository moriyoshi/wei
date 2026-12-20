package egress

import (
	"encoding/json"
	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Kinds of an audit entry.
const (
	LogPrompt   = "prompt"      // a question was raised
	LogDecide   = "decide"      // a person answered
	LogExpire   = "expire"      // nobody answered in time
	LogMute     = "mute"        // a machine asked too often
	LogUnmute   = "unmute"      //
	LogRefuse   = "refuse"      // never reachable, or a restriction closed the connection
	LogDeny     = "deny"        // a rule, the cap or the settings said no (counted per minute and destination)
	LogLimit    = "limit"       // a safety cap said no
	LogAttach   = "attach"      // the machine's proxy was attached or lost
	LogAllow    = "allow"       // a connection that a rule allowed (only the restrictions that closed one are logged one by one)
	LogRestrict = "restrict"    // an access restriction closed a connection
	LogClient   = "client_cert" // the host presented a client certificate to a server (one line for a certificate, a host and a UTC day)
	LogPeerDeny = "peer_deny"   // the host dropped connections between two machines (counted per sender, receiver, protocol, port and minute)
)

// Entry is one line of the audit log.
type Entry struct {
	At          time.Time `json:"at"`
	Kind        string    `json:"kind"`
	Env         string    `json:"env"`
	Machine     string    `json:"machine,omitempty"`
	Destination string    `json:"destination,omitempty"`
	Port        int       `json:"port,omitempty"`
	Proto       string    `json:"proto,omitempty"`
	Detail      string    `json:"detail,omitempty"`
	Rule        string    `json:"rule,omitempty"`
	By          string    `json:"by,omitempty"`
	Count       int       `json:"count,omitempty"`
}

const (
	auditMemory   = 500
	auditFileSize = 10 << 20
	auditFiles    = 3
)

// Audit keeps the log: slog lines, the last entries of each environment in memory, and a file of lines of JSON with a size
// limit. Destinations come from the guest; they are escaped (JSON does, and the slog text handler quotes) and never trusted.
type Audit struct {
	log  *slog.Logger
	path string
	now  func() time.Time
	// maxSize is the size at which the file is rotated, and files how many are kept (the file and files-1 older ones); tests make
	// them small.
	maxSize int64
	files   int

	mu     sync.Mutex
	mem    map[string][]Entry
	size   int64
	f      *os.File
	agg    map[string]*Entry // refusals aggregated per machine, destination and minute
	onNote func(Entry)
	// changes is the change log, where the changes of rules go (by the audit, so that every path that makes one has it).
	changes *changelog.Log
}

// NewAudit makes an audit log. path may be empty (memory and slog only).
func NewAudit(path string, lg *slog.Logger, now func() time.Time) *Audit {
	if lg == nil {
		lg = slog.New(slog.DiscardHandler)
	}
	if now == nil {
		now = time.Now
	}
	return &Audit{log: lg, path: path, now: now, maxSize: auditFileSize, files: auditFiles, mem: map[string][]Entry{}, agg: map[string]*Entry{}}
}

// Change writes a change of the settings of an environment's ways out to the change log (internal/changelog): the traffic's decisions
// stay in this audit, the changes that a person (or the Vagrantfile) made do not belong in it. subject names what changed.
func (a *Audit) Change(env, action, subject, machine, by, outcome, detail string) {
	e := provapi.ChangeEntry{Time: a.now().UTC(), Environment: env, Kind: provapi.ChangeEgressRule, Action: action, Subject: subject, By: by, Outcome: outcome, Detail: detail}
	if machine != "" {
		e.Machines = []string{machine}
	}
	a.changes.Add(e)
}

// Rule writes a change of one rule: its destination is the subject, its id is in the text (a rule's credentials are names, never values:
// describeRule says only the headers' names).
func (a *Audit) Rule(env, action string, r Rule, by, detail string) {
	a.Change(env, action, r.Host, r.Machine, by, provapi.OutcomeOK, detail+" [rule "+r.ID+"]")
}

// Close closes the file.
func (a *Audit) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.flushAggLocked(true)
	if a.f != nil {
		_ = a.f.Close()
		a.f = nil
	}
}

// Note writes an entry now.
func (a *Audit) Note(e Entry) {
	if e.At.IsZero() {
		e.At = a.now()
	}
	e.Destination = cleanLog(e.Destination, 300)
	e.Detail = cleanLog(e.Detail, 600)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.flushAggLocked(false)
	a.noteLocked(e)
}

// Aggregate counts refusals and denials: one entry per machine, destination, port and minute, with its count.
func (a *Audit) Aggregate(e Entry) { a.aggregateN(e, 1) }

// aggregateN counts n of them at once (the resolver of a machine counts the names it refused and the host sees the count change).
func (a *Audit) aggregateN(e Entry, n int) {
	e.At = a.now()
	e.Destination = cleanLog(e.Destination, 300)
	e.Detail = cleanLog(e.Detail, 600)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.flushAggLocked(false)
	k := strings.Join([]string{e.Kind, e.Env, e.Machine, e.Destination, string(rune(e.Port)), e.Proto, e.Detail}, "\x1f")
	if x, ok := a.agg[k]; ok {
		x.Count += n
		return
	}
	e.Count = n
	a.agg[k] = &e
}

func (a *Audit) flushAggLocked(all bool) {
	now := a.now()
	for k, e := range a.agg {
		if all || now.Sub(e.At) >= time.Minute {
			delete(a.agg, k)
			a.noteLocked(*e)
		}
	}
}

// FlushAll writes every aggregated entry now.
func (a *Audit) FlushAll() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.flushAggLocked(true)
}

// Flush writes the aggregated entries that are due.
func (a *Audit) Flush() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.flushAggLocked(false)
}

func (a *Audit) noteLocked(e Entry) {
	attrs := []any{"kind", e.Kind, "environment", e.Env}
	if e.Machine != "" {
		attrs = append(attrs, "machine", e.Machine)
	}
	if e.Destination != "" {
		attrs = append(attrs, "destination", e.Destination, "port", e.Port)
	}
	if e.Detail != "" {
		attrs = append(attrs, "detail", e.Detail)
	}
	if e.Rule != "" {
		attrs = append(attrs, "rule", e.Rule)
	}
	if e.By != "" {
		attrs = append(attrs, "by", e.By)
	}
	if e.Count > 1 {
		attrs = append(attrs, "count", e.Count)
	}
	a.log.Info("egress", attrs...)
	m := append(a.mem[e.Env], e)
	if len(m) > auditMemory {
		m = m[len(m)-auditMemory:]
	}
	a.mem[e.Env] = m
	if a.path != "" {
		a.writeFileLocked(e)
	}
	if a.onNote != nil {
		a.onNote(e)
	}
}

func (a *Audit) writeFileLocked(e Entry) {
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	b = append(b, '\n')
	if a.f == nil {
		if err := os.MkdirAll(filepath.Dir(a.path), 0o700); err != nil {
			return
		}
		f, err := os.OpenFile(a.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		a.f = f
		if st, err := f.Stat(); err == nil {
			a.size = st.Size()
		}
	}
	if a.size > 0 && a.size+int64(len(b)) > a.maxSize {
		_ = a.f.Close()
		a.f = nil
		for i := a.files - 1; i >= 1; i-- {
			from := a.path
			if i > 1 {
				from = a.path + "." + strconv.Itoa(i-1)
			}
			_ = os.Rename(from, a.path+"."+strconv.Itoa(i))
		}
		f, err := os.OpenFile(a.path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		a.f, a.size = f, 0
	}
	n, _ := a.f.Write(b)
	a.size += int64(n)
}

// Recent returns the entries of an environment in memory, the oldest first, after since (zero: all), at most limit (0: all).
func (a *Audit) Recent(env string, since time.Time, limit int) []Entry {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.flushAggLocked(false)
	var out []Entry
	for _, e := range a.mem[env] {
		if e.At.After(since) {
			out = append(out, e)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// Forget drops an environment's memory.
func (a *Audit) Forget(env string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.mem, env)
}

// cleanLog makes text from the guest fit for a log: printable, short.
func cleanLog(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == 0xfffd {
			return '?'
		}
		return r
	}, s)
}
