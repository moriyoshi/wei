// Package provisioner runs a machine's provisioners as guest-agent jobs.
//
// Everything here is built on the job IDs being derived from the operation,
// machine and provisioner: starting a job twice with the same ID returns the
// job that already runs, so a daemon that restarts mid-provisioner reattaches
// to its job instead of running the script again.
package provisioner

import (
	"bytes"
	"sort"
)

// Mask is the text that replaces a secret in output.
const Mask = "***"

// Masker hides secrets in a stream of output that arrives in arbitrary pieces.
// A secret split across two writes is still found: the tail of a write that
// could be the start of a secret is held back until the next write shows
// whether it is one. The masked stream does not depend on how the input was
// cut, which is what lets a restarted daemon replay a job's output and skip
// exactly the part it already delivered.
type Masker struct {
	secrets [][]byte
	pending []byte
}

// NewMasker returns a masker for the non-empty values among secrets.
func NewMasker(secrets []string) *Masker {
	m := &Masker{}
	seen := map[string]bool{}
	for _, s := range secrets {
		if s != "" && !seen[s] {
			seen[s] = true
			m.secrets = append(m.secrets, []byte(s))
		}
	}
	// Longest first, so that where two secrets start at the same place the
	// longer one wins.
	sort.Slice(m.secrets, func(i, j int) bool { return len(m.secrets[i]) > len(m.secrets[j]) })
	return m
}

// Write adds output and returns what is safe to show now.
func (m *Masker) Write(p []byte) []byte {
	if len(m.secrets) == 0 {
		return p
	}
	m.pending = append(m.pending, p...)
	out, rest := m.scan(m.pending, false)
	m.pending = append(m.pending[:0], rest...)
	return out
}

// Flush returns what was held back, at the end of the stream.
func (m *Masker) Flush() []byte {
	if len(m.secrets) == 0 {
		return nil
	}
	out, _ := m.scan(m.pending, true)
	m.pending = m.pending[:0]
	return out
}

func (m *Masker) scan(buf []byte, final bool) (out, rest []byte) {
	for i := 0; i < len(buf); {
		tail := buf[i:]
		if !final && m.couldExtend(tail) {
			return out, tail
		}
		if s := m.matchAt(tail); s != nil {
			out = append(out, Mask...)
			i += len(s)
			continue
		}
		out = append(out, buf[i])
		i++
	}
	return out, nil
}

// couldExtend reports whether tail, which ends the buffer, is a proper prefix
// of a secret and so may turn into one with more input.
func (m *Masker) couldExtend(tail []byte) bool {
	for _, s := range m.secrets {
		if len(tail) < len(s) && bytes.HasPrefix(s, tail) {
			return true
		}
	}
	return false
}

func (m *Masker) matchAt(tail []byte) []byte {
	for _, s := range m.secrets {
		if bytes.HasPrefix(tail, s) {
			return s
		}
	}
	return nil
}
