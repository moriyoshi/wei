package daemon

import (
	"testing"

	"github.com/moriyoshi/wei/internal/config"
	"github.com/moriyoshi/wei/internal/egress"
)

func TestEgressConfigCarriesTheByteRateAndTheDNSGate(t *testing.T) {
	c, err := config.Parse([]byte("egress:\n  limits:\n    bytes_per_second: 2000000\n  dns:\n    gate: connect\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := egressConfig(c.Egress)
	if got.Limits.BytesPerSecond != 2000000 || got.DNSGate != egress.GateConnect {
		t.Errorf("%+v", got)
	}
	c, _ = config.Parse(nil)
	if got := egressConfig(c.Egress); got.Limits.BytesPerSecond != 0 || got.DNSGate != "strict" {
		t.Errorf("defaults: %+v", got)
	}
}
