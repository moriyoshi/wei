package imbhstore

import (
	"testing"

	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/storetest"
)

// The conformance suite of traces and metrics, on IMBH.
func TestTelemetrySuite(t *testing.T) {
	storetest.RunTelemetry(t, func(t *testing.T, o logstore.Options) logstore.Store { return open(t, t.TempDir(), o) })
}
