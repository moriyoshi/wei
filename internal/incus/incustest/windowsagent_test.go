package incustest

import (
	"context"
	"errors"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
)

func TestWindowsAgentGoesDeafAfterSomeContacts(t *testing.T) {
	f := New()
	f.Seed(api.Instance{Name: "w", Type: "virtual-machine", StatusCode: api.Running, Status: "Running",
		Config: map[string]string{"image.os": "Windows Server 2025"}})
	f.Seed(api.Instance{Name: "l", Type: "virtual-machine", StatusCode: api.Running, Status: "Running",
		Config: map[string]string{"image.os": "Debian"}})
	f.StallWindowsAgentAfter(3)
	ctx := context.Background()
	run := func(name string) error {
		_, err := f.Exec(ctx, name, incus.ExecSpec{Argv: []string{"true"}}, incus.ExecIO{})
		return err
	}
	for i := 0; i < 3; i++ {
		if err := run("w"); err != nil {
			t.Fatalf("contact %d: %v", i+1, err)
		}
	}
	// A read of the full list is a contact too (incusd asks the agent for state), and does not fail.
	if _, err := f.ListInstances(ctx); err != nil {
		t.Fatal(err)
	}
	if !f.WindowsAgentDeaf("w") {
		t.Fatal("the agent should be deaf after the fourth contact")
	}
	if err := run("w"); !errors.Is(err, ErrWindowsAgentDeaf) {
		t.Fatalf("%v", err)
	}
	if err := f.WriteFile(ctx, "w", "/C:/x", nil, incus.FileMeta{}); !errors.Is(err, ErrWindowsAgentDeaf) {
		t.Fatalf("%v", err)
	}
	for i := 0; i < 50; i++ { // a Linux guest never stalls
		if err := run("l"); err != nil {
			t.Fatal(err)
		}
	}
	f.RestartIncusAgentOf("w")
	if err := run("w"); err != nil {
		t.Fatalf("after restarting the Incus agent: %v", err)
	}
}
