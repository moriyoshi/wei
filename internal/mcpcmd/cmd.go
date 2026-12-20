// Package mcpcmd is the `mcp` command of wei: the stdio bridge
// that AI clients start (`wei mcp`), and the tokens for the HTTP
// endpoint (`wei mcp token create|list|revoke`).
package mcpcmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/product"
)

// Env is what the command needs from the outside, so tests can replace it.
type Env struct {
	// Prog is the name shown in messages (default "wei").
	Prog   string
	Getenv func(string) string
	Stdin  io.Reader
	// Now is the clock (tests).
	Now func() time.Time
}

// RealEnv is the environment of the running process.
func RealEnv() Env { return Env{Getenv: os.Getenv, Stdin: os.Stdin, Now: time.Now} }

const usage = `Usage: %[1]s mcp [--socket PATH]
       %[1]s mcp token create --environment NAME [--environment NAME ...] [--allow terminal,screen] [--expires 30d] [--name TEXT]
       %[1]s mcp token list
       %[1]s mcp token revoke ID

%[1]s mcp, with no further word, is the Model Context Protocol server that AI
clients such as Claude Code start: it talks MCP on its standard input and
output, and forwards to the daemon, which holds the tools and the terminals.
Standard output carries nothing but protocol.

Tokens open the daemon's /mcp endpoint on the web UI address, which is off
until a token exists. A token is limited to the environments and kinds of tool
it names and expires; it is shown once, here, and the daemon keeps only a hash.
Revoking a token ends the terminals it opened. Tokens can only be made on this
machine, through the daemon's socket.
`

// Run runs the command; args are what follows "mcp". It returns the exit
// status. stdout is protocol in bridge mode, so errors go to stderr.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer, env Env) int {
	if env.Prog == "" {
		env.Prog = "wei"
	}
	if env.Now == nil {
		env.Now = time.Now
	}
	// --socket may come first, for both forms.
	socket := ""
	if env.Getenv != nil {
		socket = env.Getenv(product.SocketEnv)
	}
	if socket == "" {
		socket = product.SocketPath
	}
	rest := args
	for len(rest) > 0 && (rest[0] == "--socket" || rest[0] == "-socket" || strings.HasPrefix(rest[0], "--socket=")) {
		if v, ok := strings.CutPrefix(rest[0], "--socket="); ok {
			socket, rest = v, rest[1:]
		} else if len(rest) >= 2 {
			socket, rest = rest[1], rest[2:]
		} else {
			fmt.Fprintf(stderr, "--socket needs a path\n")
			return 2
		}
	}
	if len(rest) > 0 && (rest[0] == "-h" || rest[0] == "--help" || rest[0] == "help") {
		fmt.Fprintf(stdout, usage, env.Prog)
		return 0
	}
	c := client.NewUnix(socket)
	if len(rest) == 0 {
		return runBridge(ctx, c, env, stderr, stdout)
	}
	if rest[0] != "token" || len(rest) < 2 {
		fmt.Fprintf(stderr, "%s mcp: unknown command %q\n\n", env.Prog, strings.Join(rest, " "))
		fmt.Fprintf(stderr, usage, env.Prog)
		return 2
	}
	switch rest[1] {
	case "create":
		return tokenCreate(ctx, c, rest[2:], stdout, stderr, env)
	case "list":
		return tokenList(ctx, c, stdout, stderr, env)
	case "revoke":
		return tokenRevoke(ctx, c, rest[2:], stdout, stderr, env)
	}
	fmt.Fprintf(stderr, "%s mcp token: unknown command %q\n\n", env.Prog, rest[1])
	fmt.Fprintf(stderr, usage, env.Prog)
	return 2
}

func runBridge(ctx context.Context, c *client.Client, env Env, stderr, stdout io.Writer) int {
	b := &Bridge{C: c, In: env.Stdin, Out: stdout, Logw: stderr}
	if err := b.Run(ctx); err != nil {
		fmt.Fprintf(stderr, "%s mcp: %v\n", env.Prog, err)
		return 1
	}
	return 0
}

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// ParseDuration reads a lifetime: Go's durations plus days ("30d").
func ParseDuration(s string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.ParseFloat(n, 64)
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("%q is not a number of days", s)
		}
		return time.Duration(days * 24 * float64(time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%q is not a duration such as 30d, 12h or 90m", s)
	}
	return d, nil
}

func tokenCreate(ctx context.Context, c *client.Client, args []string, stdout, stderr io.Writer, env Env) int {
	fs := flag.NewFlagSet("mcp token create", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var envs stringList
	fs.Var(&envs, "environment", "an environment the token may use (repeatable); '*' for every environment")
	allow := fs.String("allow", "terminal", "the kinds of tool the token may use, separated by commas: terminal, screen, observe (read logs, traces and metrics)")
	expires := fs.String("expires", "30d", "how long the token lasts (up to 365d): 30d, 12h, 90m")
	name := fs.String("name", "", "a label for the token")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s mcp token create: unexpected argument %q\n", env.Prog, fs.Arg(0))
		return 2
	}
	if len(envs) == 0 {
		fmt.Fprintf(stderr, "%s mcp token create: give --environment NAME (repeatable), or --environment '*' for every environment\n", env.Prog)
		return 2
	}
	ttl, err := ParseDuration(*expires)
	if err != nil {
		fmt.Fprintf(stderr, "%s mcp token create: --expires: %v\n", env.Prog, err)
		return 2
	}
	req := api.MCPTokenRequest{Name: *name, Environments: envs, ExpiresIn: int(ttl.Round(time.Second) / time.Second)}
	for _, a := range strings.Split(*allow, ",") {
		if a = strings.TrimSpace(a); a != "" {
			req.Allow = append(req.Allow, api.MCPAllow(a))
		}
	}
	tok, err := c.CreateMCPToken(ctx, req)
	if err != nil {
		return fail(stderr, env, "mcp token create", err)
	}
	fmt.Fprintf(stdout, "Token %s, for %s, allowed: %s, expires %s.\n\n", tok.ID, strings.Join(tok.Environments, ", "), joinAllow(tok.Allow), tok.ExpiresAt.Local().Format("2006-01-02 15:04"))
	fmt.Fprintf(stdout, "The token is shown once; the daemon keeps only a hash of it:\n\n    %s\n\n", tok.Token)
	if tok.MCPURL != "" {
		fmt.Fprintf(stdout, "It opens %s (the web UI's address) as a bearer token. For Claude Code:\n\n", tok.MCPURL)
		fmt.Fprintf(stdout, "    claude mcp add --transport http wei %s --header \"Authorization: Bearer %s\"\n\n", tok.MCPURL, tok.Token)
	} else {
		// The web UI is off, or the daemon could not say where it listens.
		fmt.Fprintf(stdout, "It opens the web UI's address followed by /mcp as a bearer token (the web UI is off, or its address is not known).\n\n")
	}
	fmt.Fprintf(stdout, "Without a token, %s mcp (on this machine, over the socket) needs none:\n\n    claude mcp add wei -- %s mcp\n\n", env.Prog, env.Prog)
	fmt.Fprintf(stdout, "End it with: %s mcp token revoke %s\n", env.Prog, tok.ID)
	return 0
}

func joinAllow(a []api.MCPAllow) string {
	s := make([]string, len(a))
	for i, v := range a {
		s[i] = string(v)
	}
	return strings.Join(s, ",")
}

func tokenList(ctx context.Context, c *client.Client, stdout, stderr io.Writer, env Env) int {
	toks, err := c.MCPTokens(ctx)
	if err != nil {
		return fail(stderr, env, "mcp token list", err)
	}
	if len(toks) == 0 {
		fmt.Fprintln(stdout, "There are no tokens. The /mcp endpoint on the web UI's address is off until one exists.")
		return 0
	}
	w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tNAME\tENVIRONMENTS\tALLOW\tEXPIRES\tLAST USED")
	for _, t := range toks {
		last := "never"
		if t.LastUsedAt != nil {
			last = t.LastUsedAt.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Name, strings.Join(t.Environments, ","), joinAllow(t.Allow), t.ExpiresAt.Local().Format("2006-01-02 15:04"), last)
	}
	_ = w.Flush()
	return 0
}

func tokenRevoke(ctx context.Context, c *client.Client, args []string, stdout, stderr io.Writer, env Env) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintf(stderr, "Usage: %s mcp token revoke ID\n", env.Prog)
		return 2
	}
	id := strings.TrimPrefix(args[0], "ipm_")
	if len(id) > 16 {
		id = id[:16] // a whole token was pasted: use its id, and don't echo the secret
	}
	if err := c.RevokeMCPToken(ctx, id); err != nil {
		return fail(stderr, env, "mcp token revoke", err)
	}
	fmt.Fprintf(stdout, "Token %s is revoked, and the terminals it opened are closed.\n", id)
	return 0
}

func fail(stderr io.Writer, env Env, cmd string, err error) int {
	if client.IsUnavailable(err) {
		fmt.Fprintf(stderr, "%s %s: the daemon is not running (or you may not use its socket): systemctl start weid\n", env.Prog, cmd)
		return 1
	}
	var ce *client.Error
	if errors.As(err, &ce) {
		fmt.Fprintf(stderr, "%s %s: %s\n", env.Prog, cmd, ce.Message)
		for _, f := range ce.Fields {
			fmt.Fprintf(stderr, "  %s: %s\n", f.Pointer, f.Reason)
		}
		return 1
	}
	fmt.Fprintf(stderr, "%s %s: %v\n", env.Prog, cmd, err)
	return 1
}
