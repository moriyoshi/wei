package logstore

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// OpenOptions is what the daemon's configuration says about the store (logs.* in config.yaml).
type OpenOptions struct {
	// Retention and MaxBytes are zero for the defaults. A store that lives in a program of its own
	// has its own, which these do not change.
	RetentionHours int
	MaxMiB         int
	// ScanBudget is for the memory store: see Memory.SetScanBudget.
	ScanBudget int
	// Socket is where that program listens (logs.socket).
	Socket string
}

// Opener makes a store of one kind.
type Opener func(OpenOptions) (Store, error)

var (
	regMu   sync.Mutex
	openers = map[string]Opener{}
)

// Register makes the store kind name available to the daemon (logs.store). The kinds are registered by the
// packages that implement them, from init: "memory" by internal/logstore/memstore, and "remote" by internal/logstore/remote (the store
// program of the packages), which the daemon links with a blank import.
func Register(name string, o Opener) {
	regMu.Lock()
	defer regMu.Unlock()
	openers[name] = o
}

// Open makes the store of that kind, or says which kinds this build has.
func Open(name string, o OpenOptions) (Store, error) {
	regMu.Lock()
	op := openers[name]
	var have []string
	for n := range openers {
		have = append(have, n)
	}
	regMu.Unlock()
	if op == nil {
		sort.Strings(have)
		return nil, fmt.Errorf("logs.store: this build has no store of kind %q (it has: %s)", name, strings.Join(have, ", "))
	}
	return op(o)
}

// Describer is what a store that can be down may offer: why it is, in words, to put in the machines'
// status instead of a bare "not running". Reason is empty when the store is up.
type Describer interface {
	Reason() string
}
