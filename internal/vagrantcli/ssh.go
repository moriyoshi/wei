package vagrantcli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/product"
)

// machineAccess is what it takes to reach a machine with ssh.
type machineAccess struct {
	Config  api.SSHConfig
	Key     string // private key file, mode 0600
	Hosts   string // known_hosts file
	Machine string
	// NoAgent leaves ssh -A out: a person turned agent forwarding off for the machine.
	NoAgent bool
}

// sshState is the folder where the CLI keeps what it fetches for a machine:
// the private key and the host keys. It is the project's own .wei
// folder, or, for a machine reached by ID, a folder under the user's state
// folder.
func (s *session) sshState(ts *targetSet, machine string) (string, error) {
	if ts.Proj != nil {
		if err := ts.Proj.stateDir(); err != nil {
			return "", err
		}
		return filepath.Join(ts.Proj.State, "machines", machine), nil
	}
	base := s.a.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := s.a.Home()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, product.CLIName, "machines", ts.Env, machine), nil
}

// noSSHServer marks a running machine that has none.
var errNoSSHServer = errors.New("the machine has no SSH server")

// noSSHServerError is errNoSSHServer with what the daemon says of the machine's SSH server (nil: it did not say).
type noSSHServerError struct{ ssh *api.SSHStatus }

func (e *noSSHServerError) Error() string        { return errNoSSHServer.Error() }
func (e *noSSHServerError) Is(target error) bool { return target == errNoSSHServer }

// noSSHServerWhy is the sentence for a machine without an SSH server that answers, from the daemon's `ssh` of the machine, and
// what to do: a machine whose agent watches finds one that appears by itself.
func noSSHServerWhy(err error) string {
	var st *api.SSHStatus
	var ne *noSSHServerError
	if errors.As(err, &ne) {
		st = ne.ssh
	}
	why := "the machine has no SSH server (images from cloud images have none)"
	if st != nil && st.State == api.SSHStopped {
		why = "the machine's SSH server is installed but isn't running"
	}
	if st != nil && st.Watching {
		why += "; install and start one in it and it is found by itself"
	}
	return why
}

// access fetches the SSH details of a running machine and writes the key and
// the known hosts. It returns errNoSSHServer for a machine without sshd
// (cloud images have none); the API's terminal is the way in then.
func (s *session) access(ctx context.Context, ts *targetSet, machine string) (*machineAccess, error) {
	// The state is read now: the targets were looked at before the command began.
	if cur, err := s.cl.GetMachine(ctx, ts.Env, machine); err == nil {
		switch cur.State {
		case api.StateNotCreated, "":
			return nil, failf("%s: the machine isn't created. Run `%s up` first.", machine, s.a.Prog)
		case api.StatePoweroff:
			return nil, failf("%s: the machine is powered off. Run `%s up` to start it.", machine, s.a.Prog)
		case api.StateSaved:
			return nil, failf("%s: the machine is suspended. Run `%s resume` to continue it.", machine, s.a.Prog)
		}
	}
	cfg, err := s.cl.SSHConfig(ctx, ts.Env, machine)
	if err != nil {
		if client.IsConflict(err) {
			// Not running (we may have been out of date), or running without sshd.
			m, merr := s.cl.GetMachine(ctx, ts.Env, machine)
			if merr == nil && m.State == api.StateRunning {
				return nil, &noSSHServerError{ssh: m.SSH}
			}
			return nil, failf("%s: the machine isn't running. Run `%s up` first.", machine, s.a.Prog)
		}
		return nil, err
	}
	k, err := s.cl.SSHKey(ctx, ts.Env, machine)
	if err != nil {
		return nil, err
	}
	dir, err := s.sshState(ts, machine)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("can't create %s: %w", dir, err)
	}
	a := &machineAccess{Config: cfg, Key: filepath.Join(dir, "private_key"), Hosts: filepath.Join(dir, "known_hosts"), Machine: machine}
	key := k.PrivateKey
	if !strings.HasSuffix(key, "\n") {
		key += "\n"
	}
	if err := writeFileAtomic(a.Key, []byte(key), 0o600); err != nil {
		return nil, fmt.Errorf("can't write the private key: %w", err)
	}
	if err := writeFileAtomic(a.Hosts, []byte(knownHosts(cfg)), 0o600); err != nil {
		return nil, fmt.Errorf("can't write the host keys: %w", err)
	}
	return a, nil
}

// knownHosts makes known_hosts lines from the host keys the daemon reports.
func knownHosts(c api.SSHConfig) string {
	host := c.Host
	if c.Port != 22 {
		host = "[" + c.Host + "]:" + strconv.Itoa(c.Port)
	}
	var b strings.Builder
	for _, k := range c.HostKeys {
		f := strings.Fields(k)
		if len(f) >= 2 {
			fmt.Fprintf(&b, "%s %s %s\n", host, f[0], f[1])
		}
	}
	return b.String()
}

// sshOptions are the arguments that name the machine and how to verify it.
func (a *machineAccess) options(plain bool) []string {
	args := []string{
		"-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + a.Hosts,
		"-o", "LogLevel=ERROR", "-p", strconv.Itoa(a.Config.Port), "-l", a.Config.User,
	}
	if !plain {
		args = append(args, "-i", a.Key, "-o", "IdentitiesOnly=yes", "-o", "PasswordAuthentication=no")
	}
	if a.Config.ForwardAgent && !a.NoAgent {
		args = append(args, "-A")
	}
	return args
}

// sshConfigText is what `ssh-config` prints.
func (a *machineAccess) configText(host string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Host %s\n", host)
	fmt.Fprintf(&b, "  HostName %s\n  User %s\n  Port %d\n", a.Config.Host, a.Config.User, a.Config.Port)
	fmt.Fprintf(&b, "  UserKnownHostsFile %s\n  StrictHostKeyChecking yes\n  PasswordAuthentication no\n", sshQuote(a.Hosts))
	fmt.Fprintf(&b, "  IdentityFile %s\n  IdentitiesOnly yes\n  LogLevel ERROR\n", sshQuote(a.Key))
	if a.Config.ForwardAgent && !a.NoAgent {
		b.WriteString("  ForwardAgent yes\n")
	}
	return b.String()
}

func sshQuote(p string) string {
	if strings.ContainsAny(p, " \t\"") {
		return `"` + strings.ReplaceAll(p, `"`, `\"`) + `"`
	}
	return p
}

// shQuote quotes a word for a POSIX shell.
func shQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n'\"\\$`!*?[]{}()<>|&;#~") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// execSpec is something to run in a machine.
type execSpec struct {
	command    string // a command line, as given to `ssh -c`
	script     string // or a script, with args and env
	args       []string
	env        map[string]string
	privileged bool
	keepColor  bool
	// prefix shows the output as "    machine: line" instead of raw.
	prefix bool
	// tty asks ssh for a terminal.
	tty int // 0 never, 1 if stdin is one, 2 always
	// extra holds the arguments after `--`.
	extra []string
	plain bool
	x11   bool
	// sshArgs from config.ssh.extra_args.
	sshArgs []string
	// shell wraps a command: config.ssh.shell.
	shell string
}

// remoteLine builds the command line that runs the spec in the machine, and
// the input to give it. A script is passed on stdin to a temporary file, so
// that its #! line works and it doesn't need to fit in a command line.
func (e execSpec) remoteLine() (line string, stdin []byte) {
	if e.command != "" {
		line = e.command
		if e.shell != "" {
			line = e.shell + " -c " + shQuote(line)
		}
		return line, nil
	}
	var env []string
	for _, k := range sortedKeys(e.env) {
		env = append(env, shQuote(k+"="+e.env[k]))
	}
	args := make([]string, len(e.args))
	for i, a := range e.args {
		args[i] = shQuote(a)
	}
	run := `"$f"`
	if len(args) > 0 {
		run += " " + strings.Join(args, " ")
	}
	pre := ""
	if len(env) > 0 {
		pre = "env " + strings.Join(env, " ") + " "
	}
	if e.privileged {
		pre = "sudo -n " + pre
	}
	line = `f=$(mktemp) && cat > "$f" && chmod 700 "$f"; ` + pre + run + `; rc=$?; rm -f "$f"; exit $rc`
	if e.privileged {
		// sudo can't read the file the user made if it's in a place only the user can enter
		line = `f=$(mktemp) && cat > "$f" && chmod 755 "$f"; ` + pre + run + `; rc=$?; rm -f "$f"; exit $rc`
	}
	return "sh -c " + shQuote(line), []byte(e.script)
}

// execInMachine runs something in a machine, by ssh if it has an SSH server and
// by the API's terminal if it hasn't. It returns the exit status.
func (s *session) execInMachine(ctx context.Context, ts *targetSet, machine string, e execSpec) (int, error) {
	acc, err := s.access(ctx, ts, machine)
	if errors.Is(err, errNoSSHServer) {
		if ts.windows(machine) {
			// The command is typed into the terminal as a POSIX shell script;
			// PowerShell can't read it.
			return 0, failf("%s: running a command from the command line isn't supported on Windows machines yet; `%s ssh` without a command opens PowerShell, and provisioners, `provision` and triggers run scripts there.", machine, s.a.Prog)
		}
		s.ui.WarnOnce("no-sshd:"+machine, machine, "This machine has no SSH server (images from cloud images have none), so the API's terminal is used instead.")
		return s.terminalExec(ctx, ts, machine, e)
	}
	if err != nil {
		return 0, err
	}
	ssh, err := s.a.LookPath("ssh")
	if err != nil {
		s.ui.WarnOnce("no-ssh-binary", "", "The ssh program wasn't found (install openssh-client); the API's terminal is used instead.")
		return s.terminalExec(ctx, ts, machine, e)
	}
	line, stdin := e.remoteLine()
	offer := s.offerAgent(ctx, ts, machine, true)
	defer offer.Close()
	if offer != nil {
		acc.NoAgent = offer.noAgent
	}
	args := append(acc.options(e.plain), e.sshArgs...)
	if e.x11 {
		args = append(args, "-X")
	}
	switch {
	case e.tty == 2:
		args = append(args, "-tt")
	case e.tty == 1 && s.a.IsTerminal(s.a.Stdin) && stdin == nil:
		args = append(args, "-t")
	}
	args = append(args, e.extra...)
	args = append(args, acc.Config.Host, "--", line)
	cmd := s.a.Command(ctx, ssh, args...)
	cmd.Env = childEnv(offer.Env())
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	} else {
		cmd.Stdin = s.a.Stdin
	}
	if e.prefix {
		return s.runLines(cmd, machine, e.keepColor)
	}
	cmd.Stdout, cmd.Stderr = s.a.Stdout, s.a.Stderr
	return s.runChild(cmd)
}

// runChild runs a command that owns the terminal. Interrupts go to it, not to
// us.
func (s *session) runChild(cmd *exec.Cmd) (int, error) {
	s.sig.child(1)
	defer s.sig.child(-1)
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &ee):
		return ee.ExitCode(), nil
	}
	return 0, err
}

// --- The API's terminal ---------------------------------------------------

// terminalInteractive gives a login shell through the API's terminal. It
// returns the shell's exit status.
func (s *session) terminalInteractive(ctx context.Context, ts *targetSet, machine string) (int, error) {
	cols, rows := 80, 24
	in, haveTTY := s.a.Stdin.(*os.File)
	haveTTY = haveTTY && s.a.IsTerminal(in)
	if f, ok := s.a.Stdout.(*os.File); ok && s.a.IsTerminal(f) {
		if c, r, err := term.GetSize(int(f.Fd())); err == nil {
			cols, rows = c, r
		}
	}
	offer := s.offerAgent(ctx, ts, machine, false)
	defer offer.Close()
	t, err := s.cl.OpenTerminal(ctx, ts.Env, machine, client.TerminalOptions{Cols: cols, Rows: rows, SSHAgentLease: offer.Lease()})
	if err != nil {
		if client.IsConflict(err) {
			return 0, failf("%s: the machine isn't running. Run `%s up` first.", machine, s.a.Prog)
		}
		return 0, err
	}
	defer func() { _ = t.Close() }()
	if haveTTY {
		old, err := term.MakeRaw(int(in.Fd()))
		if err == nil {
			defer func() { _ = term.Restore(int(in.Fd()), old) }()
		}
		winch := make(chan os.Signal, 1)
		signal.Notify(winch, syscall.SIGWINCH)
		defer signal.Stop(winch)
		go func() {
			for range winch {
				if f, ok := s.a.Stdout.(*os.File); ok {
					if c, r, err := term.GetSize(int(f.Fd())); err == nil {
						_ = t.Resize(c, r)
					}
				}
			}
		}()
	}
	s.sig.child(1)
	defer s.sig.child(-1)
	go func() { // keystrokes; ends with the process or the connection
		_, _ = io.Copy(t, s.a.Stdin)
	}()
	_, err = io.Copy(s.a.Stdout, t)
	if err != nil && ctx.Err() == nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	code, _ := t.ExitCode()
	return code, nil
}

// terminalExec runs a command through the API's terminal and returns its exit
// status. The terminal is an interactive shell, so the command is wrapped
// between two marks, and only what lies between them is shown. The shell's
// output is one stream: standard error and standard output are not separated.
func (s *session) terminalExec(ctx context.Context, ts *targetSet, machine string, e execSpec) (int, error) {
	if len(e.extra) > 0 {
		return 0, failf("%s: extra ssh arguments can't be used on a machine without an SSH server.", machine)
	}
	offer := s.offerAgent(ctx, ts, machine, false)
	defer offer.Close()
	t, err := s.cl.OpenTerminal(ctx, ts.Env, machine, client.TerminalOptions{Cols: 200, Rows: 50, SSHAgentLease: offer.Lease()})
	if err != nil {
		if client.IsConflict(err) {
			return 0, failf("%s: the machine isn't running. Run `%s up` first.", machine, s.a.Prog)
		}
		return 0, err
	}
	defer func() { _ = t.Close() }()
	return s.runInTerminal(ctx, t, machine, e)
}

// termConn is the part of a terminal that running a command needs.
type termConn interface {
	io.ReadWriteCloser
	ExitCode() (int, bool)
}

// runInTerminal types the command into the terminal's shell and reads its
// output and status between marks.
func (s *session) runInTerminal(ctx context.Context, t termConn, machine string, e execSpec) (int, error) {
	nonce := make([]byte, 6)
	_, _ = rand.Read(nonce)
	id := hex.EncodeToString(nonce)
	script := terminalScript(e, id)
	// The shell reads the script through the terminal's line discipline, which
	// holds a few thousand characters per line, so it is sent in lines.
	go func() {
		for _, l := range script {
			if _, err := io.WriteString(t, l+"\n"); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	begin := "INCUSPROV-BEGIN-" + id + "\n"
	end := regexp.MustCompile(`INCUSPROV-END-` + id + `-(\d+)`)
	var raw bytes.Buffer
	shown := 0
	// look shows what has arrived between the marks, and reports the end.
	look := func(final bool) (done bool, code int) {
		text := strings.ReplaceAll(raw.String(), "\r\n", "\n")
		i := strings.Index(text, begin)
		if i < 0 {
			return false, 0
		}
		body := text[i+len(begin):]
		if m := end.FindStringSubmatchIndex(body); m != nil {
			code, _ = strconv.Atoi(body[m[2]:m[3]])
			body, done = body[:m[0]], true
		} else if !final {
			// hold back an unfinished last line, and the start of a mark
			if j := strings.LastIndexByte(body, '\n'); j >= 0 {
				body = body[:j+1]
			} else {
				body = ""
			}
		}
		if len(body) > shown {
			s.emit(machine, body[shown:], e)
			shown = len(body)
		}
		return done, code
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := t.Read(buf)
		raw.Write(buf[:n])
		if done, code := look(false); done {
			return code, nil
		}
		if err != nil {
			break
		}
	}
	if done, code := look(true); done {
		return code, nil
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if code, ok := t.ExitCode(); ok && shown > 0 {
		return code, nil
	}
	return 0, failf("%s: the terminal closed before the command finished.", machine)
}

// emit shows terminal output: raw when the command is the user's, prefixed
// per line for triggers.
func (s *session) emit(machine, text string, e execSpec) {
	if !e.prefix {
		s.ui.Raw(cleanText(text, true))
		return
	}
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		s.ui.Detail(machine, cleanText(l, e.keepColor), false)
	}
}

// terminalScript is what is typed into the terminal's shell. The first lines
// replace the login shell by a plain one without line editing or prompts, so
// that nothing but the output comes back. The marks are built from parts, so
// that the typed text itself (which the shell may echo) never contains one.
func terminalScript(e execSpec, id string) []string {
	lines := []string{
		`exec bash --norc --noprofile --noediting || exec sh`,
		`stty -echo 2>/dev/null; PS1=; PS2=; PS4=`,
		fmt.Sprintf(`printf '%%s%%s\n' INCUSPROV-BEGIN- %s`, id),
	}
	line, stdin := e.remoteLine()
	if stdin == nil {
		// A command that calls exit must end itself, not the shell that reports its status.
		lines = append(lines, `${BASH:-sh} -c `+shQuote(line), `rc=$?`)
	} else {
		// The script goes in as base64 lines to a file, which then feeds the command.
		lines = append(lines, `g=$(mktemp)`)
		enc := base64.StdEncoding.EncodeToString(stdin)
		for len(enc) > 0 {
			n := min(len(enc), 2000)
			lines = append(lines, fmt.Sprintf(`printf %%s %s >> "$g"`, enc[:n]))
			enc = enc[n:]
		}
		lines = append(lines, `base64 -d "$g" | `+line, `rc=$?`, `rm -f "$g"`)
	}
	return append(lines, fmt.Sprintf(`printf '%%s%%s-%%d\n' INCUSPROV-END- %s "$rc"; exit $rc`, id))
}
