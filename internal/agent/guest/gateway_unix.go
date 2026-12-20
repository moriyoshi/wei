//go:build !windows

package guest

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// DefaultGateway is the address of the default route's gateway ("a.b.c.d").
func DefaultGateway() (string, error) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return "", err
	}
	defer f.Close()
	return gatewayFromRoutes(f)
}

func gatewayFromRoutes(f *os.File) (string, error) {
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		// Iface Destination Gateway Flags ...; the default route has destination 0 and the gateway flag (2) and is up (1).
		if len(fs) < 4 || fs[1] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(fs[3], 16, 32)
		if err != nil || flags&3 != 3 {
			continue
		}
		g, err := strconv.ParseUint(fs[2], 16, 32)
		if err != nil || g == 0 {
			continue
		}
		// /proc prints the address as a host-order number of the little-endian bytes.
		return fmt.Sprintf("%d.%d.%d.%d", g&0xff, g>>8&0xff, g>>16&0xff, g>>24&0xff), nil
	}
	return "", errors.New("no default route")
}
