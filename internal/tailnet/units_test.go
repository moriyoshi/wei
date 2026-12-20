package tailnet

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSystemctlStartsAndStopsBothUnits(t *testing.T) {
	var calls []string
	s := Systemctl{Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if args[0] == "is-active" {
			return []byte("active\n"), nil
		}
		return nil, nil
	}}
	ctx := context.Background()
	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if !s.Active(ctx) {
		t.Error("an active service is not reported as active")
	}
	if err := s.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"systemctl start -- wei-tailscale.path wei-tailscale.service",
		"systemctl is-active -- wei-tailscale.service",
		"systemctl stop -- wei-tailscale.service wei-tailscale.path",
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
}

func TestSystemctlErrorsSayWhy(t *testing.T) {
	s := Systemctl{Run: func(context.Context, string, ...string) ([]byte, error) {
		return []byte("Failed to start wei-tailscale.service: Unit wei-tailscale.service not found.\nsecond line"), errors.New("exit status 5")
	}}
	err := s.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "second line") {
		t.Errorf("error = %v", err)
	}
	if s.Active(context.Background()) {
		t.Error("a unit that is not there is not active")
	}
}
