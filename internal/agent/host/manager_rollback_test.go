package host

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The guest's install puts the previous agent back when the new one does not answer and says so with its exit status; Ensure
// reports that as ErrRolledBack with the guest's words, and does not take the old agent that still answers for a failure of
// the machine: the previous agent keeps serving.
func TestEnsureReportsARollbackOfTheGuest(t *testing.T) {
	shortInstallWait(t)
	old := hashOf([]byte("the old agent"))
	b := newOldBox(old)
	b.installStatus = installExitRolledBack
	m := strayManager(b)
	_, res, err := m.Ensure(context.Background(), "m")
	if err == nil || !errors.Is(err, ErrRolledBack) || res != nil {
		t.Fatalf("%v %+v", err, res)
	}
	if !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("the guest's reason is lost: %v", err)
	}
	if errors.Is(err, ErrUnreachable) {
		t.Fatal("a rollback is not an unreachable agent")
	}
	if b.proc != old || b.file != old {
		t.Fatal("the previous agent is not what runs")
	}
}
