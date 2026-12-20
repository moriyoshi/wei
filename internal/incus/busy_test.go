package incus_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/incus/incustest"
)

func TestIsBusy(t *testing.T) {
	if !incus.IsBusy(errors.New(`Failed to create instance delete operation: Instance is busy running a "restart" operation`)) {
		t.Error("Incus's busy answer wasn't recognised")
	}
	if incus.IsBusy(nil) || incus.IsBusy(errors.New("The instance is already stopped")) {
		t.Error("something else was taken for busy")
	}
}

func TestChangesWaitForABusyInstance(t *testing.T) {
	ctx := context.Background()
	f := incustest.New()
	f.Seed(api.Instance{Name: "vm", Type: "virtual-machine", StatusCode: api.Running})
	w := incus.WithBusyRetry(f, 2*time.Second, 5*time.Millisecond)

	f.Reboot("vm", 100*time.Millisecond)
	if err := f.SetState(ctx, "vm", api.InstanceStatePut{Action: "stop", Force: true}); !incus.IsBusy(err) {
		t.Fatalf("the fake doesn't hold the instance while it reboots: %v", err)
	}
	start := time.Now()
	if err := w.SetState(ctx, "vm", api.InstanceStatePut{Action: "stop", Force: true}); err != nil {
		t.Fatalf("the change should wait for the restart: %v", err)
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Error("it didn't wait")
	}
}

func TestWaitingForABusyInstanceIsBoundedAndCancellable(t *testing.T) {
	f := incustest.New()
	f.Seed(api.Instance{Name: "vm", Type: "virtual-machine", StatusCode: api.Running})
	f.Reboot("vm", time.Hour)

	w := incus.WithBusyRetry(f, 100*time.Millisecond, 5*time.Millisecond)
	start := time.Now()
	err := w.DeleteInstance(context.Background(), "vm")
	if !incus.IsBusy(err) || !strings.Contains(err.Error(), "restart") {
		t.Errorf("after the bound the busy answer should come back as it is: %v", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("waited %s", took)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	long := incus.WithBusyRetry(f, time.Hour, 5*time.Millisecond)
	start = time.Now()
	if err := long.DeleteInstance(ctx, "vm"); err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("a cancelled wait should end at once: %v after %s", err, time.Since(start))
	}
}
