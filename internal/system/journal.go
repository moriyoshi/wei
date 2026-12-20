// The log query validation and journalctl invocation are adapted from
// apiDebugLog in lxc/incus-os (incus-osd/internal/rest/api_debug.go),
// Apache-2.0, with stricter validation: upstream passes request values to
// journalctl unchecked. See NOTICE.

package system

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// JournalQuery is a validated log request.
type JournalQuery struct {
	Unit    string
	Boot    string
	Entries int
	Since   string
	Until   string
}

const (
	// DefaultJournalEntries applies when the request names no count: upstream
	// returns the whole boot, which for a busy host is megabytes.
	DefaultJournalEntries = 1000
	// MaxJournalEntries is the most one request may ask for.
	MaxJournalEntries = 10000
)

var (
	unitRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_.@\\-]{0,255}$`)
	bootRe = regexp.MustCompile(`^(?:-?[0-9]{1,4}|[0-9a-fA-F]{32})$`)
	// Time specs journalctl accepts ("2012-10-30 18:17:16", "yesterday", "-1h",
	// "now") use letters, digits, space, colon, dash, plus, dot. Nothing else.
	timeRe = regexp.MustCompile(`^[A-Za-z0-9 :.+-]{1,40}$`)
)

// ParseJournalQuery validates raw request values. Empty means unset.
func ParseJournalQuery(unit, boot, entries, since, until string) (JournalQuery, error) {
	q := JournalQuery{Unit: unit, Boot: boot, Since: since, Until: until}
	if unit != "" && !unitRe.MatchString(unit) {
		return q, errors.New("invalid unit")
	}
	if boot == "" {
		q.Boot = "0"
	} else if !bootRe.MatchString(boot) {
		return q, errors.New("invalid boot")
	}
	switch {
	case entries == "":
		q.Entries = DefaultJournalEntries
	default:
		n, err := strconv.Atoi(entries)
		if err != nil || n < 1 || n > MaxJournalEntries {
			return q, fmt.Errorf("invalid entries: must be 1 to %d", MaxJournalEntries)
		}
		q.Entries = n
	}
	for name, v := range map[string]string{"since": since, "until": until} {
		// "--" never occurs in a time spec; refusing it keeps option-like values out.
		if v != "" && (!timeRe.MatchString(v) || strings.Contains(v, "--")) {
			return q, fmt.Errorf("invalid %s", name)
		}
	}
	return q, nil
}

// args builds the argument list. Every value is attached with "=" so that
// even a value that starts with "-" can't become an option of its own.
func (q JournalQuery) args() []string {
	a := []string{"--output=json", "--no-pager", "--boot=" + q.Boot, "--lines=" + strconv.Itoa(q.Entries)}
	if q.Unit != "" {
		a = append(a, "--unit="+q.Unit)
	}
	if q.Since != "" {
		a = append(a, "--since="+q.Since)
	}
	if q.Until != "" {
		a = append(a, "--until="+q.Until)
	}
	return a
}

// Journal returns journal entries as decoded JSON objects, with credentials
// redacted from every string field.
func (h *Host) Journal(ctx context.Context, q JournalQuery) ([]map[string]any, error) {
	out, err := h.runner.Run(ctx, "journalctl", q.args()...)
	if err != nil && !errors.Is(err, ErrOutputTruncated) {
		return nil, err
	}
	if errors.Is(err, ErrOutputTruncated) {
		// The cut is mid-line; drop the partial one.
		if i := bytes.LastIndexByte(out, '\n'); i >= 0 {
			out = out[:i+1]
		} else {
			out = nil
		}
	}
	entries := []map[string]any{}
	for _, line := range bytes.Split(out, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(line, &obj); err != nil {
			return nil, fmt.Errorf("journalctl: unreadable entry: %w", err)
		}
		redactValue(obj)
		entries = append(entries, obj)
	}
	return entries, nil
}

// Processes returns `ps fauxww` output, as upstream does, with credentials
// redacted.
func (h *Host) Processes(ctx context.Context) (string, error) {
	out, err := h.runner.Run(ctx, "ps", "fauxww")
	if err != nil && !errors.Is(err, ErrOutputTruncated) {
		return "", err
	}
	return Redact(string(out)), nil
}
