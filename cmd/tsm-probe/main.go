// Command tsm-probe measures a network path with the kernel's sockets. It is
// a trial's tool, run in a machine (or a namespace) and on the host.
//
//	tsm-probe serve ADDR                      TCP and UDP servers on ADDR (host:port)
//	tsm-probe up|down BYTES ADDR              TCP throughput, one direction
//	tsm-probe rtt N ADDR                      TCP one-byte round trips
//	tsm-probe urtt N SIZE ADDR                UDP round trips
//	tsm-probe tun attach NAME|flags       try to attach to a TUN interface as an attacker would
//	tsm-probe tun rawsock                 try to open a raw packet socket
//	tsm-probe udp MBIT SECONDS SIZE ADDR      UDP loss at an offered rate
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"

	"github.com/moriyoshi/wei/internal/tsprobe"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "tsm-probe:", err)
		os.Exit(1)
	}
}

func run(a []string) error {
	if len(a) >= 1 && a[0] == "tun" {
		return tunProbe(a[1:])
	}
	if len(a) < 2 {
		return fmt.Errorf("usage: see the source")
	}
	ctx := context.Background()
	var d net.Dialer
	switch a[0] {
	case "serve":
		ln, err := net.Listen("tcp", a[1])
		if err != nil {
			return err
		}
		pc, err := net.ListenPacket("udp", a[1])
		if err != nil {
			return err
		}
		go func() { _ = tsprobe.ServeUDP(pc) }()
		fmt.Println("serving", a[1])
		return tsprobe.ServeTCP(ln)
	case "up", "down":
		n, _ := strconv.ParseInt(a[1], 10, 64)
		f := tsprobe.TCPUp
		if a[0] == "down" {
			f = tsprobe.TCPDown
		}
		r, err := f(ctx, &d, a[2], n)
		if err != nil {
			return err
		}
		fmt.Println(r)
	case "rtt":
		n, _ := strconv.Atoi(a[1])
		l, err := tsprobe.TCPRTT(ctx, &d, a[2], n)
		if err != nil {
			return err
		}
		fmt.Println(l)
	case "urtt":
		n, _ := strconv.Atoi(a[1])
		size, _ := strconv.Atoi(a[2])
		l, lost, err := tsprobe.UDPRTT(ctx, &d, a[3], n, size)
		if err != nil {
			return err
		}
		fmt.Println(l, "lost:", lost)
	case "udp":
		mbit, _ := strconv.ParseFloat(a[1], 64)
		secs, _ := strconv.ParseFloat(a[2], 64)
		size, _ := strconv.Atoi(a[3])
		r, err := tsprobe.UDPLoss(ctx, &d, a[4], size, mbit, secs)
		if err != nil {
			return err
		}
		fmt.Println(r)
	default:
		return fmt.Errorf("unknown command %q", a[0])
	}
	return nil
}
