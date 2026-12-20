package guest

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// `wei-agent connect HOST PORT`: standard input and output become a TCP connection to HOST:PORT through the machine's proxy, for
// `ProxyCommand` of ssh (and anything else that takes a command that speaks to a destination on its standard streams). It asks the
// proxy for CONNECT as any program would, so the host judges the connection like every other one: the rules, a question to a person
// when no rule covers it, R1 (an SSH banner on port 22), R2. It is no way round the proxy and holds no secret.

// connectProxyEnv are the variables that name a proxy, in the order they are looked at.
var connectProxyEnv = []string{"https_proxy", "HTTPS_PROXY", "all_proxy", "ALL_PROXY", "http_proxy", "HTTP_PROXY"}

// ProxyConnectMain is the command. args are what follows `connect`; getenv reads the environment (os.Getenv).
func ProxyConnectMain(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	proxy := fs.String("proxy", "", "the proxy `host:port` (default: the one the environment names, or 127.0.0.1:3128)")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: wei-agent connect [--proxy HOST:PORT] HOST PORT\n\nConnects standard input and output to HOST:PORT through the machine's proxy (for ssh's ProxyCommand).")
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 2 {
		fs.Usage()
		return 2
	}
	host := strings.Trim(fs.Arg(0), "[]")
	port, err := strconv.Atoi(fs.Arg(1))
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent connect: %q is not a port\n", fs.Arg(1))
		return 2
	}
	addr := *proxy
	if addr == "" {
		addr = proxyFromEnv(getenv)
	}
	return proxyConnect(addr, host, port, stdin, stdout, stderr)
}

// proxyFromEnv is the address of the proxy the environment names, or the default one.
func proxyFromEnv(getenv func(string) string) string {
	for _, k := range connectProxyEnv {
		v := strings.TrimSpace(getenv(k))
		if v == "" {
			continue
		}
		if !strings.Contains(v, "://") {
			v = "http://" + v
		}
		u, err := url.Parse(v)
		if err != nil || u.Hostname() == "" {
			continue
		}
		// Only a proxy on this machine's loopback is the agent's: another address is somebody else's proxy, and this command talks
		// to the agent's only.
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsLoopback() || u.Hostname() == "localhost" {
			port := u.Port()
			if port == "" {
				port = strconv.Itoa(api.DefaultProxyPort)
			}
			return net.JoinHostPort(u.Hostname(), port)
		}
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(api.DefaultProxyPort))
}

func proxyConnect(proxyAddr, host string, port int, stdin io.Reader, stdout, stderr io.Writer) int {
	if _, err := (api.EgressOpen{Kind: api.EgressConnect, Host: bracket(host), Port: port}).Check(); err != nil {
		fmt.Fprintf(stderr, "wei-agent connect: %s:%d is not a destination the proxy takes: %v\n", host, port, err)
		return 2
	}
	conn, err := net.DialTimeout("tcp", proxyAddr, 10*time.Second)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent connect: the proxy of this machine is not at %s: %v\n(is the machine isolated with the proxy as its way out? `--proxy HOST:PORT` says another address)\n", proxyAddr, err)
		return 1
	}
	defer conn.Close()
	tc := conn.(*net.TCPConn)
	authority := net.JoinHostPort(host, strconv.Itoa(port))
	// The host may keep the connection waiting for a person, so the answer is waited for as long as the daemon holds a question,
	// and a little more.
	_ = tc.SetDeadline(time.Now().Add(connectAnswerWait))
	if _, err := fmt.Fprintf(tc, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", authority, authority); err != nil {
		fmt.Fprintf(stderr, "wei-agent connect: %v\n", err)
		return 1
	}
	br := bufio.NewReader(tc)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent connect: the proxy did not answer as a proxy does: %v\n", err)
		return 1
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		why := strings.TrimSpace(sanitizeReason(string(body)))
		fmt.Fprintf(stderr, "wei-agent connect: %s:%d was refused by the host (%d %s): %s\n", host, port, resp.StatusCode, resp.Header.Get("X-Wei-Egress"), why)
		return 1
	}
	_ = tc.SetDeadline(time.Time{})

	// The two directions. The connection ends when the destination closes it. When the program that runs this command is done
	// sending (its standard input ended), the end is passed on, and the destination gets a little time to finish its answer.
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		_, _ = io.Copy(stdout, br)
	}()
	inDone := make(chan struct{})
	go func() {
		defer close(inDone)
		_, _ = io.Copy(tc, stdin)
		_ = tc.CloseWrite()
	}()
	select {
	case <-outDone:
	case <-inDone:
		select {
		case <-outDone:
		case <-time.After(5 * time.Second):
		}
	}
	return 0
}

func bracket(h string) string {
	if strings.Contains(h, ":") {
		return "[" + h + "]"
	}
	return h
}

// connectAnswerWait is the longest the command waits for the proxy's answer: the proxy answers when the host has decided, or when
// the hold time is over (it is up to an hour), and says so itself.
const connectAnswerWait = time.Hour
