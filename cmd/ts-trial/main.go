// Command ts-trial is the trial's client side: a tsnet device that stands in
// for a person's computer on the tailnet, and the services and measurements
// that run on it. It is not part of the product.
//
//	ts-trial nc    -control URL -state DIR HOST PORT     stdin/stdout to HOST:PORT (an ssh ProxyCommand)
//	ts-trial echo  ADDR                                   a TCP echo server, plain (not on the tailnet)
//	ts-trial bench -control URL -state DIR [-direct] HOST PORT BYTES   send BYTES to an echo server, report MB/s
//	ts-trial ping  -control URL -state DIR [-direct] HOST PORT COUNT   COUNT one-byte round trips, report latency
//	ts-trial wait  -control URL -state DIR HOST           wait until the peer HOST is in the netmap
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"golang.org/x/crypto/ssh"
	"io"
	"net"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"tailscale.com/logtail"
	"tailscale.com/net/netns"
	"tailscale.com/tsnet"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: ts-trial nc|echo|bench|ping|wait ...")
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	fl := flag.NewFlagSet(cmd, flag.ExitOnError)
	control := fl.String("control", "", "control server URL")
	state := fl.String("state", "", "state folder")
	direct := fl.Bool("direct", false, "dial HOST:PORT directly, not through the tailnet (the baseline)")
	mapSpec := fl.String("map", "", "fwd: LOCALPORT=HOST:PORT,...")
	name := fl.String("name", "laptop", "this device's name")
	_ = fl.Parse(args)
	rest := fl.Args()
	netns.SetEnabled(false)
	if os.Getenv("WEI_TS_TRIAL_KEEP_LOGTAIL") == "" {
		logtail.Disable()
	}
	ctx := context.Background()
	var err error
	switch cmd {
	case "echo":
		err = echo(rest[0])
	case "nc":
		err = withNode(ctx, *control, *state, *name, func(dial dialer) error {
			c, err := dial(ctx, net.JoinHostPort(rest[0], rest[1]))
			if err != nil {
				return err
			}
			return stdio(c)
		})
	case "bench":
		err = withDial(ctx, *direct, *control, *state, *name, func(dial dialer) error { return bench(ctx, dial, rest) })
	case "ping":
		err = withDial(ctx, *direct, *control, *state, *name, func(dial dialer) error { return ping(ctx, dial, rest) })
	case "sshsig":
		err = withNode(ctx, *control, *state, *name, func(dial dialer) error { return sshSignal(ctx, dial, rest) })
	case "sniff":
		err = sniff(rest[0])
	case "many":
		err = withDial(ctx, *direct, *control, *state, *name, func(dial dialer) error { return many(ctx, dial, rest) })
	case "fwd":
		err = withNode(ctx, *control, *state, *name, func(dial dialer) error { return fwd(ctx, dial, *mapSpec) })
	case "wait":
		err = withNode(ctx, *control, *state, *name, func(dial dialer) error { return nil })
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "ts-trial:", err)
		os.Exit(1)
	}
}

type dialer func(ctx context.Context, addr string) (net.Conn, error)

func withDial(ctx context.Context, direct bool, control, state, name string, f func(dialer) error) error {
	if direct {
		return f(func(ctx context.Context, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		})
	}
	return withNode(ctx, control, state, name, f)
}

func withNode(ctx context.Context, control, state, name string, f func(dialer) error) error {
	s := &tsnet.Server{Dir: state, Hostname: name, ControlURL: control, UserLogf: func(string, ...any) {}}
	defer func() { _ = s.Close() }()
	if _, err := s.Up(ctx); err != nil {
		return err
	}
	return f(func(ctx context.Context, addr string) (net.Conn, error) {
		// A device that has just started may not know the peer yet.
		var last error
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
			c, err := s.Dial(ctx, "tcp", addr)
			if err == nil {
				return c, nil
			}
			last = err
		}
		return nil, last
	})
}

func stdio(c net.Conn) error {
	signal.Ignore(syscall.SIGPIPE) // a closed ssh must end the copy, not this program without a word
	defer c.Close()
	// ssh ends its ProxyCommand with a signal: close the connection properly first,
	// as the kernel does for a killed ssh that has a plain socket. A tsnet device
	// that simply vanishes sends nothing, and the other side waits for keepalives.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sigs
		c.Close()
		time.Sleep(300 * time.Millisecond)
		os.Exit(0)
	}()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(os.Stdout, c)
		c.Close()
	}()
	_, _ = io.Copy(c, os.Stdin)
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	wg.Wait()
	return nil
}

func echo(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go func() {
			_, _ = io.Copy(c, c)
			c.Close()
		}()
	}
}

func bench(ctx context.Context, dial dialer, a []string) error {
	var n int64
	_, _ = fmt.Sscan(a[2], &n)
	c, err := dial(ctx, net.JoinHostPort(a[0], a[1]))
	if err != nil {
		return err
	}
	defer c.Close()
	buf := make([]byte, 64<<10)
	start := time.Now()
	go func() {
		for sent := int64(0); sent < n; {
			k := min(int64(len(buf)), n-sent)
			if _, err := c.Write(buf[:k]); err != nil {
				return
			}
			sent += k
		}
		if cw, ok := c.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	got, err := io.Copy(io.Discard, c)
	if err != nil {
		return err
	}
	el := time.Since(start)
	// bytes cross twice (to the echo and back); report the rate of the data sent
	fmt.Printf("bytes=%d seconds=%.3f MB/s=%.1f\n", got, el.Seconds(), float64(got)/1e6/el.Seconds())
	return nil
}

func ping(ctx context.Context, dial dialer, a []string) error {
	var n int
	_, _ = fmt.Sscan(a[2], &n)
	c, err := dial(ctx, net.JoinHostPort(a[0], a[1]))
	if err != nil {
		return err
	}
	defer c.Close()
	var ds []time.Duration
	b := []byte{1}
	for range n {
		t0 := time.Now()
		if _, err := c.Write(b); err != nil {
			return err
		}
		if _, err := io.ReadFull(c, b); err != nil {
			return err
		}
		ds = append(ds, time.Since(t0))
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	fmt.Printf("n=%d min=%s median=%s p95=%s max=%s\n", n, ds[0], ds[len(ds)/2], ds[len(ds)*95/100], ds[len(ds)-1])
	return nil
}

// sshSignal runs CMD over SSH to HOST (through the tailnet), sends SIGNAL after
// a second, and prints how the session ended.
func sshSignal(ctx context.Context, dial dialer, a []string) error {
	c, err := dial(ctx, net.JoinHostPort(a[0], "22"))
	if err != nil {
		return err
	}
	cc, chans, reqs, err := ssh.NewClientConn(c, a[0], &ssh.ClientConfig{User: "trial", HostKeyCallback: ssh.InsecureIgnoreHostKey()})
	if err != nil {
		return err
	}
	cl := ssh.NewClient(cc, chans, reqs)
	defer func() { _ = cl.Close() }()
	sess, err := cl.NewSession()
	if err != nil {
		return err
	}
	var out bytes.Buffer
	sess.Stdout, sess.Stderr = &out, &out
	if err := sess.Start(a[1]); err != nil {
		return err
	}
	time.Sleep(time.Second)
	t0 := time.Now()
	if err := sess.Signal(ssh.Signal(a[2])); err != nil {
		return err
	}
	err = sess.Wait()
	fmt.Printf("ended %s after the signal: err=%v output=%q\n", time.Since(t0).Round(10*time.Millisecond), err, out.String())
	return nil
}

// many opens N connections at once to HOST:PORT, sends a byte on each and
// counts the echoes.
func many(ctx context.Context, dial dialer, a []string) error {
	var n int
	_, _ = fmt.Sscan(a[2], &n)
	var mu sync.Mutex
	ok, failed := 0, map[string]int{}
	var wg sync.WaitGroup
	var hold sync.WaitGroup
	hold.Add(1)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			c, err := dial(dctx, net.JoinHostPort(a[0], a[1]))
			if err == nil {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(10 * time.Second))
				b := []byte{1}
				if _, err = c.Write(b); err == nil {
					_, err = io.ReadFull(c, b)
				}
			}
			mu.Lock()
			if err == nil {
				ok++
			} else {
				failed[err.Error()]++
			}
			mu.Unlock()
			if err == nil {
				hold.Wait() // keep it open until all have tried
			}
		}()
	}
	time.Sleep(4 * time.Second)
	hold.Done()
	wg.Wait()
	fmt.Printf("connections=%d echoed=%d failures=%v\n", n, ok, failed)
	return nil
}

// fwd keeps one tailnet device up and forwards local ports to peers:
// "-map 2200=web-shop:22,2201=web-shop:18083". Unlike nc it is one long-lived
// device, so that the other side can be tested while the control server is away.
func fwd(ctx context.Context, dial dialer, spec string) error {
	for _, m := range strings.Split(spec, ",") {
		local, target, _ := strings.Cut(m, "=")
		ln, err := net.Listen("tcp", "127.0.0.1:"+local)
		if err != nil {
			return err
		}
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					t, err := dial(ctx, target)
					if err != nil {
						return
					}
					defer t.Close()
					done := make(chan struct{}, 2)
					go func() { _, _ = io.Copy(t, c); done <- struct{}{} }()
					go func() { _, _ = io.Copy(c, t); done <- struct{}{} }()
					<-done
				}()
			}
		}()
	}
	fmt.Println("fwd ready")
	select {}
}
