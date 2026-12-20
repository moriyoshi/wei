package system

import (
	"context"
	"encoding/json"
	"os"
	"testing"
)

// TestHostSmoke reads the real machine the test runs on, changing nothing. It
// is skipped unless WEI_HOST_SMOKE is set, because its output is
// only meaningful to a person.
func TestHostSmoke(t *testing.T) {
	if os.Getenv("WEI_HOST_SMOKE") == "" {
		t.Skip("set WEI_HOST_SMOKE=1 to read this host")
	}
	ctx := context.Background()
	h := New(Options{Version: "smoke"})
	show := func(name string, v any) {
		b, _ := json.MarshalIndent(v, "", "  ")
		if len(b) > 1500 {
			b = append(b[:1500], []byte("\n  ...")...)
		}
		t.Logf("%s: %s", name, b)
	}
	show("environment", h.Environment(ctx))
	show("network", h.Network())
	show("security", h.Security())
	show("storage", h.Storage())
	if r, err := h.Resources(); err != nil {
		t.Logf("resources: error %v", err)
	} else {
		t.Logf("resources: %d CPUs, %d bytes memory, %d GPUs, %d disks", r.CPU.Total, r.Memory.Total, len(r.GPU.Cards), len(r.Storage.Disks))
	}
	q, _ := ParseJournalQuery("", "0", "3", "", "")
	if e, err := h.Journal(ctx, q); err != nil {
		t.Logf("journal: error %v", err)
	} else {
		t.Logf("journal: %d entries", len(e))
	}
	if p, err := h.Processes(ctx); err != nil {
		t.Logf("processes: error %v", err)
	} else {
		t.Logf("processes: %d bytes", len(p))
	}
	rep := CheckHost(ctx, CheckOptions{})
	t.Logf("host check: dir=%s signals=%+v verify=%v", rep.Dir, rep.Signals, rep.Verify())
	used, err := h.UsedIPv4Prefixes()
	t.Logf("used prefixes: %v %v", used, err)
}
