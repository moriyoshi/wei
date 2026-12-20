//go:build !windows

package guest

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheDefaultGatewayIsReadFromTheRouteTable(t *testing.T) {
	p := filepath.Join(t.TempDir(), "route")
	// 0100030A is 10.3.0.1 as /proc prints it.
	table := "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
		"eth0\t0000030A\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n" +
		"eth0\t00000000\t0100030A\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"
	if err := os.WriteFile(p, []byte(table), 0o644); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(p)
	defer f.Close()
	if g, err := gatewayFromRoutes(f); err != nil || g != "10.3.0.1" {
		t.Fatalf("%q %v", g, err)
	}
	if err := os.WriteFile(p, []byte("Iface\tDestination\tGateway\tFlags\neth0\t0000030A\t00000000\t0001\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f2, _ := os.Open(p)
	defer f2.Close()
	if _, err := gatewayFromRoutes(f2); err == nil {
		t.Fatal("a table without a default route gave a gateway")
	}
}
