// Command tsm-peer is a tailnet node of the trial that stands in for the
// user's other computers: it serves and measures over tsnet's own network
// stack, against a control server on this computer. Not part of the product.
//
//	tsm-peer [-control URL] [-state DIR] [-name NAME] serve [-tcp PORT] [-udp PORT]
//	    joins, serves the probe protocols on PORT (default 7000), writes its addresses
//	    to STATE/addrs, and stays until it is interrupted
//	tsm-peer ... run COMMAND ARGS...   joins and runs one measurement (up, down, rtt, urtt, udp; as tsm-probe, ADDR is a tailnet address)
//	tsm-peer ... ping HOST             pings a tailnet address (ICMP through the tunnel)
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"time"

	"tailscale.com/logtail"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"

	"github.com/moriyoshi/wei/internal/tsprobe"
)

func main() {
	fl := flag.NewFlagSet("tsm-peer", flag.ExitOnError)
	control := fl.String("control", "", "control server URL")
	state := fl.String("state", "", "state folder")
	name := fl.String("name", "peer", "device name")
	port := fl.Int("port", 7000, "the port of the probe servers")
	_ = fl.Parse(os.Args[1:])
	rest := fl.Args()
	if len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "usage: tsm-peer [flags] serve|run|ping ...")
		os.Exit(2)
	}
	netns.SetEnabled(false) // against a control server on 127.0.0.1, as Tailscale's own tests do
	logtail.Disable()
	if err := run(*control, *state, *name, *port, rest); err != nil {
		fmt.Fprintln(os.Stderr, "tsm-peer:", err)
		os.Exit(1)
	}
}

func run(control, state, name string, port int, a []string) error {
	s := &tsnet.Server{Dir: state, Hostname: name, ControlURL: control, UserLogf: func(string, ...any) {}}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	if _, err := s.Up(ctx); err != nil {
		return err
	}
	switch a[0] {
	case "serve":
		v4, v6 := s.TailscaleIPs()
		_ = os.WriteFile(state+"/addrs", []byte(v4.String()+"\n"+v6.String()+"\n"), 0o600)
		ln, err := s.Listen("tcp", ":"+strconv.Itoa(port))
		if err != nil {
			return err
		}
		pc, err := s.ListenPacket("udp", net.JoinHostPort(v4.String(), strconv.Itoa(port)))
		if err != nil {
			return err
		}
		go func() { _ = tsprobe.ServeUDP(pc) }()
		fmt.Println("serving", v4, v6, port)
		go acceptWho(s, port+1)
		return tsprobe.ServeTCP(ln)
	case "run":
		d := tsprobe.DialFunc(func(ctx context.Context, n, addr string) (net.Conn, error) { return s.Dial(ctx, n, addr) })
		return measure(ctx, d, a[1:])
	case "ping":
		lc, err := s.LocalClient()
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(a[1])
		if err != nil {
			return err
		}
		for i := 0; i < 5; i++ {
			t0 := time.Now()
			pr, err := lc.Ping(ctx, ip, tailcfg.PingICMP)
			if err != nil {
				fmt.Println("ping:", err)
				continue
			}
			fmt.Printf("ping %s: err=%q latency=%.2fms (measured %s)\n", ip, pr.Err, pr.LatencySeconds*1000, time.Since(t0).Round(10*time.Microsecond))
		}
	}
	return nil
}

// acceptWho serves a line that says who the connection comes from, as the
// node sees it (the source address a service in a machine would see).
func acceptWho(s *tsnet.Server, port int) {
	ln, err := s.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() { fmt.Fprintf(c, "%s\n", c.RemoteAddr()); c.Close() }()
	}
}

func measure(ctx context.Context, d tsprobe.Dialer, a []string) error {
	switch a[0] {
	case "up", "down":
		n, _ := strconv.ParseInt(a[1], 10, 64)
		f := tsprobe.TCPUp
		if a[0] == "down" {
			f = tsprobe.TCPDown
		}
		r, err := f(ctx, d, a[2], n)
		if err != nil {
			return err
		}
		fmt.Println(r)
	case "rtt":
		n, _ := strconv.Atoi(a[1])
		l, err := tsprobe.TCPRTT(ctx, d, a[2], n)
		if err != nil {
			return err
		}
		fmt.Println(l)
	case "urtt":
		n, _ := strconv.Atoi(a[1])
		size, _ := strconv.Atoi(a[2])
		l, lost, err := tsprobe.UDPRTT(ctx, d, a[3], n, size)
		if err != nil {
			return err
		}
		fmt.Println(l, "lost:", lost)
	case "udp":
		mbit, _ := strconv.ParseFloat(a[1], 64)
		secs, _ := strconv.ParseFloat(a[2], 64)
		size, _ := strconv.Atoi(a[3])
		r, err := tsprobe.UDPLoss(ctx, d, a[4], size, mbit, secs)
		if err != nil {
			return err
		}
		fmt.Println(r)
	}
	return nil
}
