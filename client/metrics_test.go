package client_test

import (
	"math"
	"testing"
	"time"

	"github.com/moriyoshi/wei/client"
)

func TestMachineAndEnvironmentMetrics(t *testing.T) {
	r := startDaemon(t)
	ctx, c := ctxT(t), r.c
	if _, err := c.PutEnvironment(ctx, "shop", testSpec()); err != nil {
		t.Fatal(err)
	}
	op, err := c.Up(ctx, "shop", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.Follow(ctx, nil); err != nil {
		t.Fatal(err)
	}
	m, err := c.MachineMetrics(ctx, "shop", "web", client.MetricsQuery{Since: time.Now().Add(-2 * time.Hour), Step: 60})
	if err != nil || m.StepSeconds != 60 || len(m.Series) == 0 || len(m.Times) == 0 {
		t.Fatalf("%+v %v", m, err)
	}
	// A gap is a null on the wire and no number in Go.
	gaps := 0
	for _, v := range m.Series[0].Values {
		if !v.Has() {
			gaps++
			if !math.IsNaN(float64(v)) {
				t.Fatalf("%v", v)
			}
		}
	}
	if gaps == 0 {
		t.Errorf("a window of 2 hours has a part before the machine was made")
	}
	l, err := c.EnvironmentMetrics(ctx, "shop", "web")
	if err != nil || len(l.Machines) != 1 || l.Machines[0].Machine != "web" || len(l.Machines[0].Values) == 0 {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := c.MachineMetrics(ctx, "shop", "web", client.MetricsQuery{Since: time.Now().Add(-48 * time.Hour)}); err == nil {
		t.Error("a window older than what is kept")
	}
}
