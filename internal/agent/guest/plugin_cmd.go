package guest

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// `wei-agent plugin`: how a program in the machine reaches a plugin of its environment (docs/plugins.md). A plugin's endpoint is a socket in
// the machine (/run/wei-agent-<plugin>/<plugin>.sock, the machine's user's) or a port of its loopback; the guest agent carries each
// connection to the daemon, which decides what the plugin hears and who it says is calling. This command is a client of that socket for
// the programs that have no HTTP client at hand, and it reads nothing it should not: the answer is printed as it came.
//
//	wei-agent plugin call [-socket PATH | -tcp HOST:PORT] [-H 'Name: value']... [-data TEXT|-] [-i] PLUGIN METHOD PATH
//	wei-agent plugin connect [-socket PATH | -tcp HOST:PORT] [PLUGIN-ENDPOINT]
//
// call prints the answer's body (with -i, the whole answer) and exits 0 for a 2xx, 22 for another status; connect copies standard input to the
// endpoint and the endpoint to standard output (for a stream endpoint).

// pluginMaxAnswer bounds what `call` reads.
const pluginMaxAnswer = 300 << 20

// PluginMain is the command. args follow `plugin`.
func PluginMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "call" && args[0] != "connect") {
		fmt.Fprintln(stderr, "usage: wei-agent plugin call|connect ...")
		return 2
	}
	fs := flag.NewFlagSet("plugin "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	sock := fs.String("socket", "", "the plugin's socket `path` (default /run/wei-agent-PLUGIN/PLUGIN.sock)")
	tcp := fs.String("tcp", "", "connect to this `host:port` of the machine instead (a loopback endpoint)")
	var hdrs headerFlags
	fs.Var(&hdrs, "H", "a header `'Name: value'` (repeatable); a Wei- header is refused by the daemon")
	data := fs.String("data", "", "the request's body: `text`, or - for standard input")
	include := fs.Bool("i", false, "print the status line and the headers too")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	rest := fs.Args()
	dial := func(plugin string) (net.Conn, error) {
		if *tcp != "" {
			return net.DialTimeout("tcp", *tcp, 10*time.Second)
		}
		p := *sock
		if p == "" {
			if plugin == "" {
				return nil, fmt.Errorf("no plugin named")
			}
			if err := CheckPluginName(plugin); err != nil {
				return nil, err
			}
			p = api.RelaySocket(api.RelayDir(plugin), plugin)
		}
		return net.DialTimeout("unix", p, 10*time.Second)
	}
	if args[0] == "connect" {
		plugin := ""
		if len(rest) > 0 {
			plugin = rest[0]
		}
		c, err := dial(plugin)
		if err != nil {
			fmt.Fprintf(stderr, "wei-agent plugin: %v\n", err)
			return 1
		}
		defer c.Close()
		done := make(chan struct{})
		go func() {
			_, _ = io.Copy(stdout, c)
			close(done)
		}()
		go func() {
			_, _ = io.Copy(c, stdin)
			if cw, ok := c.(interface{ CloseWrite() error }); ok {
				_ = cw.CloseWrite()
			}
		}()
		<-done
		return 0
	}
	if len(rest) != 3 {
		fmt.Fprintln(stderr, "usage: wei-agent plugin call [-socket PATH | -tcp HOST:PORT] [-H 'Name: value'] [-data TEXT|-] [-i] PLUGIN METHOD PATH")
		return 2
	}
	plugin, method, path := rest[0], strings.ToUpper(rest[1]), rest[2]
	u, err := url.ParseRequestURI(path)
	if err != nil || !strings.HasPrefix(path, "/") {
		fmt.Fprintf(stderr, "wei-agent plugin: %q is not a path that begins with /\n", path)
		return 2
	}
	var body io.Reader
	n := int64(-1)
	switch *data {
	case "":
	case "-":
		b, err := io.ReadAll(io.LimitReader(stdin, 64<<20))
		if err != nil {
			fmt.Fprintf(stderr, "wei-agent plugin: %v\n", err)
			return 1
		}
		body, n = strings.NewReader(string(b)), int64(len(b))
	default:
		body, n = strings.NewReader(*data), int64(len(*data))
	}
	req, err := http.NewRequest(method, "http://plugin"+u.RequestURI(), body)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent plugin: %v\n", err)
		return 2
	}
	if n >= 0 {
		req.ContentLength = n
	}
	for _, h := range hdrs {
		k, v, ok := strings.Cut(h, ":")
		if !ok {
			fmt.Fprintf(stderr, "wei-agent plugin: -H %q: want 'Name: value'\n", h)
			return 2
		}
		req.Header.Add(strings.TrimSpace(k), strings.TrimSpace(v))
	}
	c, err := dial(plugin)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent plugin: the plugin %s is not reachable here: %v\n(a plugin has a socket in a machine of an environment where it is turned on: wei plugin enable %s)\n", plugin, err, plugin)
		return 1
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(60 * time.Second))
	req.Header.Set("Connection", "close")
	if err := req.Write(c); err != nil {
		fmt.Fprintf(stderr, "wei-agent plugin: %v\n", err)
		return 1
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent plugin: no answer: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if *include {
		fmt.Fprintf(stdout, "HTTP/1.1 %s\r\n", resp.Status)
		_ = resp.Header.Write(stdout)
		fmt.Fprint(stdout, "\r\n")
	}
	if _, err := io.Copy(stdout, io.LimitReader(resp.Body, pluginMaxAnswer)); err != nil {
		fmt.Fprintf(stderr, "wei-agent plugin: the answer was cut short: %v\n", err)
		return 1
	}
	if resp.StatusCode/100 != 2 {
		fmt.Fprintf(stderr, "wei-agent plugin: HTTP %d\n", resp.StatusCode)
		return 22
	}
	return 0
}

type headerFlags []string

func (h *headerFlags) String() string     { return strings.Join(*h, "; ") }
func (h *headerFlags) Set(v string) error { *h = append(*h, v); return nil }

// CheckPluginName says why a name can't be a plugin's socket folder's.
func CheckPluginName(name string) error { return api.CheckRelayName(name) }
