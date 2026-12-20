//go:build linux

package guest

import (
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The tables are as the kernel prints them (little endian words); the port is in hex.
const tcpHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

func TestProcNetTCPListeners(t *testing.T) {
	tests := []struct {
		name  string
		table string
		port  int
		want  bool
	}{
		{"IPv4 wildcard", tcpHeader + "   0: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1 0000000000000000 100 0 0 10 0\n", 22, true},
		{"IPv4 loopback", tcpHeader + "   0: 0100007F:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1\n", 22, true},
		{"IPv4 on another address is not reached from inside", tcpHeader + "   0: 0500000A:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1\n", 22, false},
		{"another port", tcpHeader + "   0: 00000000:0050 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1\n", 22, false},
		{"IPv6 wildcard", tcpHeader + "   0: 00000000000000000000000000000000:0016 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1\n", 22, true},
		{"IPv6 loopback", tcpHeader + "   0: 00000000000000000000000001000000:0016 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1\n", 22, true},
		{"IPv4-mapped loopback", tcpHeader + "   0: 0000000000000000FFFF00000100007F:0016 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1\n", 22, true},
		{"IPv6 on a global address", tcpHeader + "   0: 20010DB8000000000000000000000001:0016 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 12345 1\n", 22, false},
		{"an established connection is not a listener", tcpHeader + "   0: 0100007F:0016 0100007F:D2F0 01 00000000:00000000 00:00000000 00000000     0        0 12345 1\n", 22, false},
		{"a connection in TIME_WAIT and one in SYN_SENT", tcpHeader + "   0: 0100007F:0016 0100007F:D2F0 06 00000000:00000000 00:00000000 00000000     0        0 0 1\n   1: 0100007F:0016 0100007F:D2F1 02 00000000:00000000 00:00000000 00000000     0        0 0 1\n", 22, false},
		{"a listener among others", tcpHeader + "   0: 0100007F:0035 00000000:0000 0A 0\n   1: 0100007F:0016 0100007F:D2F0 01 0\n   2: 00000000:0016 00000000:0000 0A 0\n", 22, true},
		{"a high port", tcpHeader + "   0: 00000000:08AE 00000000:0000 0A 0\n", 2222, true},
		{"empty", "", 22, false},
		{"header only", tcpHeader, 22, false},
		{"garbage lines are skipped", tcpHeader + "nonsense\n 0: xx:yy zz 0A\n   1: 00000000:0016 00000000:0000 0A 0\n", 22, true},
		{"a short address", tcpHeader + "   0: 0000:0016 00000000:0000 0A 0\n", 22, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseProcNetTCP(strings.NewReader(tc.table), tc.port); got != tc.want {
				t.Errorf("parseProcNetTCP = %v, want %v", got, tc.want)
			}
		})
	}
}

// A real listener is seen, and the look makes no connection to it: that is the point (sshd logs every connection, and an error for
// one that leaves before it was spoken to).
func TestListeningOnSeesARealListenerAndNeverConnects(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no loopback:", err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	var accepted atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = c.Close()
		}
	}()
	run := quietRunning()
	for i := 0; i < 20; i++ {
		if !run(port) {
			t.Fatalf("look %d: a listener on port %d was not seen", i, port)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if n := accepted.Load(); n != 0 {
		t.Errorf("the look connected %d times", n)
	}
	l.Close()
	if run(port) {
		t.Errorf("a closed listener is still seen")
	}
}

func TestListeningOnPortWithNoListener(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no loopback:", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	if ok, err := listeningOn(port); err != nil || ok {
		t.Errorf("listeningOn(%d) = %v, %v; want false, nil", port, ok, err)
	}
}

// bannerAt reads the whole identification line before it leaves, so that sshd has no error to log.
func TestBannerAtReadsTheWholeLineBeforeItLeaves(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no loopback:", err)
	}
	defer l.Close()
	got := make(chan bool, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Write([]byte("SSH-2.0-OpenSSH_9.2\r\n"))
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		b := make([]byte, 16)
		n, err := c.Read(b) // the client leaves: EOF, with no reset (a reset is what sshd logs as an error)
		got <- n == 0 && err != nil && !strings.Contains(err.Error(), "reset")
	}()
	if !bannerAt(l.Addr().(*net.TCPAddr).Port) {
		t.Fatal("no banner seen")
	}
	if ok := <-got; !ok {
		t.Errorf("the client's end of the connection was a reset, not a close")
	}
}

// A listener on the IPv6 wildcard (which takes IPv4 too, on a machine whose bindv6only is 0) is seen.
func TestListeningOnSeesADualStackListener(t *testing.T) {
	l, err := net.Listen("tcp6", "[::]:0")
	if err != nil {
		t.Skip("no IPv6:", err)
	}
	defer l.Close()
	if ok, err := listeningOn(l.Addr().(*net.TCPAddr).Port); err != nil || !ok {
		t.Errorf("listeningOn = %v, %v; want true, nil", ok, err)
	}
}
