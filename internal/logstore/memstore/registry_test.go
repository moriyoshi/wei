package memstore_test

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/logstore"
)

func TestOpenKnowsMemoryAndSaysWhichKindsABuildHas(t *testing.T) {
	s, err := logstore.Open("memory", logstore.OpenOptions{RetentionHours: 1, MaxMiB: 16})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	_, err = logstore.Open("nope", logstore.OpenOptions{})
	if err == nil || !strings.Contains(err.Error(), `"nope"`) || !strings.Contains(err.Error(), "memory") {
		t.Errorf("%v", err)
	}
}
