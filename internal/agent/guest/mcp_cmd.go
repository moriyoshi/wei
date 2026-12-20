package guest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// `wei-agent mcp`: the machine's MCP endpoint for an AI agent that runs here (docs/introspection.md). On its standard streams it speaks
// MCP's stdio transport (one JSON-RPC message per line), which is what an AI tool starts as a local server:
//
//	claude mcp add wei -- wei-agent mcp
//
// With --http SOCKET it serves the same over HTTP (Streamable HTTP, one POST for each message) on a Unix socket of the machine, for a
// client that takes a URL. Either way the messages go to the socket that the guest agent made (mcpManager) and from there to the daemon,
// which parses them, decides what the machine may use and answers. This command frames lines and checks their size; it reads no message
// and holds no secret and no policy, so a machine that rewrites it gains nothing: the daemon takes nothing from it that it does not
// check again.

// MCPMain is the command. args are what follows `mcp`; getenv reads the environment (os.Getenv).
func MCPMain(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sock := fs.String("socket", "", "the agent's MCP socket (default: $"+api.MCPSocketEnv+", else "+filepath.Join(api.DefaultMCPDir, api.MCPSocketName)+")")
	httpSock := fs.String("http", "", "serve Streamable HTTP on this Unix socket `path` instead of speaking MCP on the standard streams")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: wei-agent mcp [--socket PATH] [--http SOCKET]\n\nThe machine's MCP endpoint: the host's tools that this machine has been granted (wei introspect list).")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	path := *sock
	if path == "" {
		path = getenv(api.MCPSocketEnv)
	}
	if path == "" {
		path = filepath.Join(api.DefaultMCPDir, api.MCPSocketName)
	}
	if *httpSock != "" {
		return mcpServeHTTP(*httpSock, path, stderr)
	}
	return mcpStdio(path, stdin, stdout, stderr)
}

// mcpRPCError is the answer to a message that this side refuses: the reason is ours, never the machine's text.
func mcpRPCError(code int, msg string) []byte {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": code, "message": msg}})
	return append(b, '\n')
}

func mcpDial(path string, stderr io.Writer) (net.Conn, error) {
	c, err := net.DialTimeout("unix", path, 10*time.Second)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent mcp: this machine's MCP endpoint is not at %s: %v\n(the endpoint is off until a person or the Vagrantfile turns it on: wei introspect endpoint on ENV/MACHINE; it is for the machine's own user)\n", path, err)
		return nil, err
	}
	return c, nil
}

// mcpStdio carries standard input to the socket and the answers back, line by line.
func mcpStdio(path string, stdin io.Reader, stdout, stderr io.Writer) int {
	conn, err := mcpDial(path, stderr)
	if err != nil {
		return 1
	}
	defer conn.Close()
	uc := conn.(*net.UnixConn)
	var outMu sync.Mutex
	write := func(b []byte) error {
		outMu.Lock()
		defer outMu.Unlock()
		_, err := stdout.Write(b)
		return err
	}
	// The answers: one line each, whole, so that a local refusal never lands in the middle of one.
	replies := make(chan struct{})
	go func() {
		defer close(replies)
		br := bufio.NewReaderSize(conn, 64<<10)
		for {
			msg, _, err := api.ReadMCPMessage(br, api.MaxMCPReply)
			if err != nil {
				if errors.Is(err, api.ErrMCPTooLarge) {
					_ = write(mcpRPCError(-32603, "the host's answer is too large to carry"))
					continue
				}
				return
			}
			if write(append(msg, '\n')) != nil {
				return
			}
		}
	}()
	in := make(chan struct{})
	go func() {
		defer close(in)
		br := bufio.NewReaderSize(stdin, 64<<10)
		for {
			msg, n, err := api.ReadMCPMessage(br, api.MaxMCPRequest)
			if err != nil {
				if errors.Is(err, api.ErrMCPTooLarge) {
					_ = write(mcpRPCError(-32600, fmt.Sprintf("the message is too large (%d bytes; the limit is %d)", n, api.MaxMCPRequest)))
					continue
				}
				return
			}
			if _, err := conn.Write(append(msg, '\n')); err != nil {
				return
			}
		}
	}()
	select {
	case <-replies: // the host ended the connection
	case <-in:
		// The client is done sending: let the answers to what it asked arrive, then go.
		_ = uc.CloseWrite()
		select {
		case <-replies:
		case <-time.After(10 * time.Second):
		}
	}
	return 0
}

// mcpServeHTTP is Streamable HTTP on a Unix socket: a POST carries one message; a request is answered with the JSON-RPC answer, a
// notification with 202. There is no stream to hold open (GET is 405), as the daemon sends nothing on its own.
func mcpServeHTTP(listen, path string, stderr io.Writer) int {
	_ = os.Remove(listen)
	ln, err := net.Listen("unix", listen)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent mcp: %v\n", err)
		return 1
	}
	if err := os.Chmod(listen, 0o600); err != nil {
		fmt.Fprintf(stderr, "wei-agent mcp: %v\n", err)
		return 1
	}
	defer os.Remove(listen)
	srv := &http.Server{Handler: mcpHTTPHandler(path), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	fmt.Fprintf(stderr, "wei-agent mcp: serving MCP over HTTP on %s\n", listen)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(stderr, "wei-agent mcp: %v\n", err)
		return 1
	}
	return 0
}

func mcpHTTPHandler(path string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, "this endpoint takes POST only", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, api.MaxMCPRequest+1))
		if err != nil || len(body) > api.MaxMCPRequest {
			http.Error(w, "the message is too large", http.StatusRequestEntityTooLarge)
			return
		}
		for _, c := range body {
			if c == '\n' || c == '\r' {
				// A message is one line in the stream the daemon reads: re-encode it compactly (a newline outside strings is whitespace).
				var v json.RawMessage
				if json.Unmarshal(body, &v) != nil {
					http.Error(w, "the body is not JSON", http.StatusBadRequest)
					return
				}
				var buf bytes.Buffer
				if json.Compact(&buf, body) != nil {
					http.Error(w, "the body is not JSON", http.StatusBadRequest)
					return
				}
				body = buf.Bytes()
				break
			}
		}
		var probe struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(body, &probe)
		conn, err := net.DialTimeout("unix", path, 10*time.Second)
		if err != nil {
			http.Error(w, "this machine's MCP endpoint is not on", http.StatusBadGateway)
			return
		}
		defer conn.Close()
		if _, err := conn.Write(append(body, '\n')); err != nil {
			http.Error(w, "the endpoint did not take the message", http.StatusBadGateway)
			return
		}
		if len(probe.ID) == 0 || string(probe.ID) == "null" { // a notification: nothing to wait for
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
		msg, _, err := api.ReadMCPMessage(bufio.NewReaderSize(conn, 64<<10), api.MaxMCPReply)
		if err != nil {
			http.Error(w, "the endpoint gave no answer", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(msg)
	})
}
