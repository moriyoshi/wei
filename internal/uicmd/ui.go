// Package uicmd is the `ui` command: it asks the running daemon for a one-time
// login link to the web UI, prints it, and may open it in a browser. Both
// `weid ui` and `wei ui` run it.
package uicmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/product"
)

const uiUsage = `Usage: %[1]s ui [flags]

Asks the running daemon for a one-time login link to the web UI, prints it, and
may open it in a browser.

The link carries a token that is equivalent to a root login, and it works once,
for one minute. A program that is started with the link as an argument shows
the link to every local user, through /proc, for as long as it runs. On a
machine that other people can log in to, one of them could use the token before
your browser does. That is why the link is opened only when you have set
$BROWSER and are looking at a terminal, or when you say --open.

Opening: $BROWSER is a list of commands separated by colons, tried in order.
Each is split on whitespace only (no quoting, no shell), and runs directly.
A %%s in its arguments is replaced by the link; without one, the link is added
as the last argument. With --open and no $BROWSER, xdg-open is used.

The web UI accepts the loopback address and the public URLs: those listed in
ui.public_urls in the configuration, and those added for a while with
--public-url (for an SSH tunnel on another port, a reverse proxy, a tailnet
name). A link works only at the address it is made for. Without --url, the link
is at the first public URL if there is one, and a second link at the loopback
address is shown with it.

  %[1]s ui --public-url http://localhost:9000    after ssh -L 9000:127.0.0.1:8460 HOST

Flags:
`

// textBrowsers need the terminal to themselves. Everything else is treated as
// a graphical opener, which must not hold on to the terminal.
var textBrowsers = map[string]bool{
	"lynx": true, "w3m": true, "links": true, "links2": true, "elinks": true,
	"browsh": true, "www-browser": true, "retawq": true,
}

// Env is what the ui command needs from the outside, so tests can replace it.
type Env = uiEnv

type uiEnv struct {
	// Prog is the name the program was started as, for messages that show a
	// command. Empty means the daemon's name.
	Prog       string
	Getenv     func(string) string
	LookPath   func(string) (string, error)
	IsTerminal func(io.Writer) bool
	Stdin      io.Reader
	// CreateLink asks for a link at url ("" lets the daemon choose).
	CreateLink func(ctx context.Context, socket, url string) (api.LoginLink, error)
	// AddPublicURL, ListPublicURLs and RemovePublicURL manage the public
	// URLs that are added at run time.
	AddPublicURL    func(ctx context.Context, socket, url string, ttl time.Duration) (api.PublicURL, error)
	ListPublicURLs  func(ctx context.Context, socket string) ([]api.PublicURL, error)
	RemovePublicURL func(ctx context.Context, socket, url string) error
	// Grace is how long a graphical opener may run before it counts as
	// started: an opener that fails normally does so at once.
	Grace time.Duration
}

// RealEnv returns the environment of the running process.
func RealEnv() Env { return realUIEnv() }

// isTerminal reports whether w is a terminal. A character device is not
// enough: /dev/null is one too.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func realUIEnv() uiEnv {
	return uiEnv{
		Getenv:     os.Getenv,
		LookPath:   exec.LookPath,
		IsTerminal: isTerminal,
		Stdin:      os.Stdin,
		CreateLink: func(ctx context.Context, socket, url string) (api.LoginLink, error) {
			return client.NewUnix(socket).CreateLoginLinkFor(ctx, url)
		},
		AddPublicURL: func(ctx context.Context, socket, url string, ttl time.Duration) (api.PublicURL, error) {
			return client.NewUnix(socket).AddPublicURL(ctx, url, ttl)
		},
		ListPublicURLs: func(ctx context.Context, socket string) ([]api.PublicURL, error) {
			return client.NewUnix(socket).ListPublicURLs(ctx)
		},
		RemovePublicURL: func(ctx context.Context, socket, url string) error {
			return client.NewUnix(socket).RemovePublicURL(ctx, url)
		},
		Grace: 3 * time.Second,
	}
}

// candidate is one entry of $BROWSER (or xdg-open), found before the link
// exists, so that looking for openers doesn't use up the link's minute.
type candidate struct {
	name string   // for messages: never includes arguments, which may hold the link
	path string   // resolved program
	args []string // templates; %s not yet replaced
	text bool
	err  error
}

// parseOpeners turns a $BROWSER value into candidates. It never involves a
// shell: entries are split on colons, then on whitespace, and the program is
// the first word.
func parseOpeners(list string, lookPath func(string) (string, error)) []candidate {
	var out []candidate
	for entry := range strings.SplitSeq(list, ":") {
		words := strings.Fields(entry)
		if len(words) == 0 {
			continue
		}
		c := candidate{name: filepath.Base(words[0]), args: words[1:]}
		switch {
		case strings.Contains(words[0], "%s"):
			c.name = words[0]
			c.err = errors.New("the program name can't contain %s")
		case strings.ContainsRune(entry, 0):
			c.err = errors.New("contains a NUL byte")
		default:
			path, err := lookPath(words[0])
			if err != nil {
				c.err = errors.New("not found")
			} else {
				c.path = path
				c.text = textBrowsers[filepath.Base(path)] || textBrowsers[c.name]
			}
		}
		out = append(out, c)
	}
	return out
}

// argv places link where %s stands, or last if no argument has it.
func (c candidate) argv(link string) []string {
	args := make([]string, 0, len(c.args)+1)
	placed := false
	for _, a := range c.args {
		if strings.Contains(a, "%s") {
			a, placed = strings.ReplaceAll(a, "%s", link), true
		}
		args = append(args, a)
	}
	if !placed {
		args = append(args, link)
	}
	return args
}

// safeLink checks what we're about to hand to another program: it must be an
// http(s) URL, so it can't be taken for an option or run as something else.
func safeLink(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("the link is not an http(s) address")
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return errors.New("the link contains control characters or spaces")
	}
	return nil
}

// Run runs the ui command with its arguments (after the word "ui") and returns
// the exit status.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer, env Env) int {
	return ui(ctx, args, stdout, stderr, env)
}

// flagVars are the variables of the flags of the command.
type flagVars struct {
	socket, linkURL, addURL, remove *string
	forceOpen, noOpen, list         *bool
	ttl                             *time.Duration
}

func defineFlags(flags *flag.FlagSet) flagVars {
	var v flagVars
	v.socket = flags.String("socket", product.SocketPath, "path of the API socket")
	v.forceOpen = flags.Bool("open", false, "open the link even when output is not a terminal, with $BROWSER, else xdg-open")
	v.noOpen = flags.Bool("no-open", false, "only print the link")
	v.linkURL = flags.String("url", "", "make the link for this address, which must be loopback or one of the public URLs (see --list-public-urls)")
	v.addURL = flags.String("public-url", "", "accept the web UI at this address (http or https, a host, an optional port) for --ttl, and make the link for it")
	v.ttl = flags.Duration("ttl", time.Duration(api.PublicURLDefaultTTL)*time.Second, "with --public-url: how long the address is accepted (1s to 24h); running the command again for it sets a new expiry")
	v.list = flags.Bool("list-public-urls", false, "list the public URLs, and when those added at run time expire")
	v.remove = flags.String("remove-public-url", "", "stop accepting this public URL (added with --public-url) now; sessions started at it end")
	return v
}

// Flags are the flags of the command, for the manual page.
func Flags() *flag.FlagSet {
	flags := flag.NewFlagSet("ui", flag.ContinueOnError)
	defineFlags(flags)
	return flags
}

// Description is what the command does, for the manual page: the help without its first line and its list of flags.
func Description(prog string) string {
	_, rest, _ := strings.Cut(fmt.Sprintf(uiUsage, prog), "\n\n")
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "Flags:"))
}

func ui(ctx context.Context, args []string, stdout, stderr io.Writer, env uiEnv) int {
	prog := env.Prog
	if prog == "" {
		prog = product.DaemonName
	}
	flags := flag.NewFlagSet("ui", flag.ContinueOnError)
	flags.SetOutput(stderr)
	v := defineFlags(flags)
	socket, forceOpen, noOpen, linkURL, addURL, ttl, list, remove := v.socket, v.forceOpen, v.noOpen, v.linkURL, v.addURL, v.ttl, v.list, v.remove
	flags.Usage = func() {
		fmt.Fprintf(stderr, uiUsage, prog)
		printOptions(stderr, flags)
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "ui takes no arguments, got %q\n", flags.Arg(0))
		return 2
	}
	if *forceOpen && *noOpen {
		fmt.Fprintln(stderr, "--open and --no-open can't be used together")
		return 2
	}

	ttlSet := false
	flags.Visit(func(f *flag.Flag) { ttlSet = ttlSet || f.Name == "ttl" })
	switch {
	case *list && (*linkURL != "" || *addURL != "" || *remove != "" || ttlSet || *forceOpen):
		fmt.Fprintln(stderr, "--list-public-urls can't be used with other options")
		return 2
	case *remove != "" && (*linkURL != "" || *addURL != "" || ttlSet || *forceOpen):
		fmt.Fprintln(stderr, "--remove-public-url can't be used with other options")
		return 2
	case *linkURL != "" && *addURL != "":
		fmt.Fprintln(stderr, "--url and --public-url can't be used together: --public-url makes the link for its own address")
		return 2
	case ttlSet && *addURL == "":
		fmt.Fprintln(stderr, "--ttl is for --public-url")
		return 2
	case *addURL != "" && (*ttl <= 0 || *ttl > api.PublicURLMaxTTL*time.Second):
		fmt.Fprintf(stderr, "--ttl %s is not between 1s and %s\n", *ttl, api.PublicURLMaxTTL*time.Second)
		return 2
	}
	if *list || *remove != "" {
		return managePublicURLs(ctx, *socket, *list, *remove, stdout, stderr, env)
	}

	browser := env.Getenv("BROWSER")
	wantOpen := !*noOpen && (*forceOpen || (browser != "" && env.IsTerminal(stdout)))
	var cands []candidate
	if wantOpen {
		list := browser
		if list == "" {
			list = "xdg-open"
		}
		cands = parseOpeners(list, env.LookPath)
	}

	if *addURL != "" {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		e, err := env.AddPublicURL(cctx, *socket, *addURL, *ttl)
		cancel()
		if err != nil {
			return reportError(err, "could not add the public URL", *socket, stderr)
		}
		*linkURL = e.URL
		until := ""
		if e.ExpiresAt != nil {
			until = " until " + e.ExpiresAt.Local().Format(time.DateTime)
		}
		fmt.Fprintf(stderr, "The web UI accepts %s%s. Sessions started at it end then.\n", e.URL, until)
		fmt.Fprintf(stderr, "Open the link below in a browser at that address. If the page says the address is not allowed, or sign-in fails, %s logs which rule refused the request and what it saw: journalctl -u %s\n", product.DaemonName, product.DaemonName)
	}

	// As late as possible: the link lives for a minute.
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	link, err := env.CreateLink(cctx, *socket, *linkURL)
	if err != nil {
		return reportError(err, "could not get a login link", *socket, stderr)
	}
	// Printed first: a text browser takes over the screen, and a failed
	// opener must not leave the user without the link.
	fmt.Fprintln(stdout, link.URL)
	expiry := link.ExpiresAt.Local().Format(time.TimeOnly)
	// What is opened is the link that works where this command runs: the
	// loopback one when the printed link is at a public URL.
	openURL := link.URL
	if link.LoopbackURL != "" {
		fmt.Fprintf(stderr, "From this computer: %s\n", link.LoopbackURL)
		openURL = link.LoopbackURL
	}

	if !*noOpen && browser == "" && env.Getenv("SUDO_USER") != "" {
		// sudo normally drops $BROWSER, so nothing opens; sudo isn't needed anyway.
		fmt.Fprintf(stderr, "Under sudo, $BROWSER is usually not passed on. Members of %s don't need sudo for this command.\n", product.SocketGroup)
	}

	if wantOpen {
		opened, problems := tryOpen(cands, openURL, env, stdout, stderr)
		if opened != "" {
			fmt.Fprintf(stderr, "Opened with %s. This link works once; for another visit, run %s ui again to get a new link.\n", opened, prog)
			return 0
		}
		fmt.Fprintf(stderr, "Could not open a browser (%s). Open the link above yourself.\n", strings.Join(problems, "; "))
	}
	fmt.Fprintf(stderr, "This link works once and expires at %s.\n", expiry)
	return 0
}

func reportError(err error, what, socket string, stderr io.Writer) int {
	switch {
	case errors.Is(err, os.ErrPermission):
		fmt.Fprintf(stderr, "cannot use %s: permission denied (are you in the %s group?)\n", socket, product.SocketGroup)
	case client.IsUnavailable(err):
		fmt.Fprintf(stderr, "%s is not running or not listening on %s\n", product.DaemonName, socket)
	default:
		fmt.Fprintf(stderr, "%s: %v\n", what, err)
	}
	return 1
}

// managePublicURLs lists or removes public URLs.
func managePublicURLs(ctx context.Context, socket string, list bool, remove string, stdout, stderr io.Writer, env uiEnv) int {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if !list {
		if err := env.RemovePublicURL(cctx, socket, remove); err != nil {
			return reportError(err, "could not remove the public URL", socket, stderr)
		}
		fmt.Fprintf(stderr, "Removed %s. Sessions that were started at it have ended.\n", remove)
		return 0
	}
	urls, err := env.ListPublicURLs(cctx, socket)
	if err != nil {
		return reportError(err, "could not list the public URLs", socket, stderr)
	}
	for _, u := range urls {
		switch {
		case u.ExpiresAt != nil:
			fmt.Fprintf(stdout, "%s\t%s\texpires %s\n", u.URL, u.Source, u.ExpiresAt.Local().Format(time.DateTime))
		default:
			fmt.Fprintf(stdout, "%s\t%s\n", u.URL, u.Source)
		}
	}
	if len(urls) == 0 {
		fmt.Fprintln(stderr, "No public URLs: only the loopback address is accepted.")
	}
	return 0
}

// tryOpen tries each candidate in turn. It returns the name of the one that
// worked, or the reasons the others didn't.
func tryOpen(cands []candidate, link string, env uiEnv, stdout, stderr io.Writer) (string, []string) {
	if err := safeLink(link); err != nil {
		return "", []string{err.Error()}
	}
	var problems []string
	for _, c := range cands {
		if c.err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", c.name, c.err))
			continue
		}
		if err := launch(c, link, env, stdout, stderr); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", c.name, err))
			continue
		}
		return c.name, nil
	}
	if len(problems) == 0 {
		problems = []string{"$BROWSER names no command"}
	}
	return "", problems
}

// launch runs one opener, never through a shell.
//
// A text browser gets the terminal and is waited for: it is the user's
// session, and returning to the shell under it would corrupt the screen.
// Anything else is treated as a graphical opener. It gets no stdin, its output
// goes to a file, and it runs in its own session. We wait only for the grace
// period: openers that fail do so quickly, while a browser started directly
// can keep running for hours, and `ui` must not wait for that. One that is
// still running after the grace period counts as started and is left alone.
func launch(c candidate, link string, env uiEnv, stdout, stderr io.Writer) error {
	cmd := exec.Command(c.path, c.argv(link)...)
	if c.text {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = env.Stdin, stdout, stderr
		if !env.IsTerminal(stdout) {
			// --open with output piped to a script: the screen is stderr's.
			cmd.Stdout = stderr
		}
		start := time.Now()
		err := cmd.Run()
		if err != nil && time.Since(start) < env.Grace {
			return describe(err, "")
		}
		return nil
	}

	out, err := os.CreateTemp("", "weid-open-*")
	if err != nil {
		return err
	}
	defer out.Close()
	// Unlinked at once: the child keeps its descriptor, we keep ours to read
	// from, and nothing is left behind.
	_ = os.Remove(out.Name())
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return describe(err, "")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return nil
		}
		return describe(err, readTail(out))
	case <-time.After(env.Grace):
		return nil
	}
}

func describe(err error, output string) error {
	var ee *exec.ExitError
	msg := err.Error()
	if errors.As(err, &ee) {
		msg = fmt.Sprintf("exited with status %d", ee.ExitCode())
	}
	if output != "" {
		msg += ": " + output
	}
	return errors.New(msg)
}

// readTail returns the first line of what the opener said, which is usually
// the reason it failed.
func readTail(f *os.File) string {
	buf := make([]byte, 512)
	n, _ := f.ReadAt(buf, 0)
	line, _, _ := strings.Cut(strings.TrimSpace(string(buf[:n])), "\n")
	return strings.TrimSpace(line)
}

// printOptions lists the options as the rest of the command line writes them, with two dashes
// (the flag package's PrintDefaults writes one).
func printOptions(w io.Writer, flags *flag.FlagSet) {
	flags.VisitAll(func(f *flag.Flag) {
		name, usage := flag.UnquoteUsage(f)
		line := "  --" + f.Name
		if name != "" {
			line += " " + name
		}
		fmt.Fprintln(w, line)
		fmt.Fprintf(w, "    \t%s", usage)
		if f.DefValue != "" && f.DefValue != "false" && f.DefValue != "0" {
			fmt.Fprintf(w, " (default %s)", f.DefValue)
		}
		fmt.Fprintln(w)
	})
}
