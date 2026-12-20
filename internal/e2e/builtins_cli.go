package e2e

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.starlark.net/starlark"
)

// cliBuiltins run the wei command line, as a user would.
func cliBuiltins() []builtinDef {
	return []builtinDef{
		cliStartDef(), cliWaitDef(), cliOutputDef(), cliSignalDef(),
		{Name: "cli", Usage: `cli(*args, cwd="", stdin="", check=True, timeout=300, env=None, stdout_to="")`, CanFail: true,
			Doc: "Runs the wei command line (the Vagrant-compatible client) on the machine the daemon runs on, against the target's daemon, and returns {code, output}, stdout and stderr together. `cwd` is the folder to run in (a project folder with a Vagrantfile; make one with sh()); `stdin` is the text typed to it (there is no terminal, so destroy needs -f); `env` is a dict of environment variables. With `stdout_to` (a path on that machine) the command's standard output goes to that file, and only its standard error is in the result: for output that something else is to read, such as `ssh-config`. Environments the command makes are removed when the scenario ends. A non-zero exit fails unless check=False. The command line comes from --cli (bin/wei by default; inside the podman environment it is copied in).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				mine, rest, err := requestKw(kwargs, "cwd", "stdin", "check", "timeout", "env", "stdout_to")
				if len(rest) > 0 {
					return nil, fmt.Errorf("cli takes only positional arguments, then cwd=, stdin=, check=, timeout=, env= and stdout_to=")
				}
				if err != nil {
					return nil, err
				}
				list, err := stringArgs(args)
				if err != nil {
					return nil, err
				}
				str := func(k string) string {
					if v, ok := mine[k]; ok {
						if t, ok := starlark.AsString(v); ok {
							return t
						}
					}
					return ""
				}
				timeout := 300 * time.Second
				if v, ok := mine["timeout"]; ok {
					f, _ := starlark.AsFloat(v)
					timeout = time.Duration(f * float64(time.Second))
				}
				var envs []string
				if v, ok := mine["env"]; ok && v != starlark.None {
					g, err := fromStarlark(v)
					if err != nil {
						return nil, err
					}
					m, ok := g.(map[string]any)
					if !ok {
						return nil, fmt.Errorf("env must be a dict of strings")
					}
					for k, val := range m {
						envs = append(envs, k+"="+shQuote(fmt.Sprint(val)))
					}
					sort.Strings(envs)
				}
				bin := s.cfg.CLI
				if bin == "" {
					bin = "wei"
				}
				var sc strings.Builder
				if cwd := str("cwd"); cwd != "" {
					fmt.Fprintf(&sc, "cd %s || exit 97\n", shQuote(cwd))
				}
				before := s.cliEnvironments()
				s.noteBoxes(s.ctx) // boxes the command adds are the scenario's, and are removed with it
				stdin := "</dev/null"
				if in := str("stdin"); in != "" {
					stdin = "<<'INCUS_E2E_STDIN'\n" + strings.TrimRight(in, "\n") + "\nINCUS_E2E_STDIN"
				}
				redirect := ""
				if f := str("stdout_to"); f != "" {
					redirect = " > " + shQuote(f)
				}
				fmt.Fprintf(&sc, "WEI_SOCKET=%s NO_COLOR=1 %s %s %s %s%s", shQuote(s.target.Socket()), strings.Join(envs, " "), shQuote(bin), shJoin(list), stdin, redirect)
				res, hostErr := s.hostCmd(sc.String(), false, timeout)
				// Whatever the command made is removed at the end, even if it failed.
				for name := range s.cliEnvironments() {
					if !before[name] {
						s.trackEnv(name, "default")
					}
				}
				if hostErr != nil {
					return nil, hostErr
				}
				d := res.(*starlark.Dict)
				code, _, _ := d.Get(starlark.String("code"))
				if c, _ := starlark.AsInt32(code); c != 0 && boolOr(mine, "check", true) {
					out, _, _ := d.Get(starlark.String("output"))
					return nil, &failure{Msg: fmt.Sprintf("wei %s: exit status %d\n%s", strings.Join(list, " "), c, clipMiddle(strings.TrimSpace(plain(out)), 1500)), Value: d}
				}
				return d, nil
			}},
	}
}

// cliEnvironments is the set of environments the daemon knows. It is asked
// with a context that a cancelled or timed out scenario does not cancel: the
// environment a command made just before the scenario was cut short is the
// one that must be known, to be removed.
func (s *Session) cliEnvironments() map[string]bool {
	out := map[string]bool{}
	ac, err := s.api("")
	if err != nil {
		return out
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), 20*time.Second)
	defer cancel()
	envs, err := ac.c.ListEnvironments(ctx)
	if err != nil {
		return out
	}
	for _, e := range envs {
		out[string(e.Name)] = true
	}
	return out
}

func cliStartDef() builtinDef {
	return builtinDef{Name: "cli_start", Usage: `cli_start(*args, cwd="", stdin="", env=None, tty=False)`, CanFail: true,
		Doc: "Starts the command line in the background, as cli() would, and returns a handle for cli_output, cli_signal and cli_wait. `stdin` is typed to it after a second. With tty=True it runs on a pseudo-terminal (as `script` makes one), so that it behaves as in a terminal: colour is off (NO_COLOR) but `ssh` and `destroy` see a terminal. Environments it makes are removed when the scenario ends.",
		Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			mine, rest, err := requestKw(kwargs, "cwd", "stdin", "env", "tty")
			if len(rest) > 0 {
				return nil, fmt.Errorf("cli_start takes only positional arguments, then cwd=, stdin=, env= and tty=")
			}
			if err != nil {
				return nil, err
			}
			list, err := stringArgs(args)
			if err != nil {
				return nil, err
			}
			str := func(k string) string {
				if v, ok := mine[k]; ok {
					if t, ok := starlark.AsString(v); ok {
						return t
					}
				}
				return ""
			}
			envs, err := cliEnvList(mine)
			if err != nil {
				return nil, err
			}
			bin := s.cfg.CLI
			if bin == "" {
				bin = "wei"
			}
			s.noteBoxes(s.ctx)
			tty := boolOr(mine, "tty", false)
			cmd := fmt.Sprintf("WEI_SOCKET=%s NO_COLOR=1 %s %s %s", shQuote(s.target.Socket()), strings.Join(envs, " "), shQuote(bin), shJoin(list))
			var sc strings.Builder
			sc.WriteString("d=$(mktemp -d /tmp/incus-e2e-cli.XXXXXX) || exit 1\n")
			if cwd := str("cwd"); cwd != "" {
				fmt.Fprintf(&sc, "cd %s || exit 97\n", shQuote(cwd))
			}
			in := str("stdin")
			fmt.Fprintf(&sc, "cat > \"$d/in\" <<'INCUS_E2E_STDIN'\n%s\nINCUS_E2E_STDIN\n", strings.TrimRight(in, "\n"))
			if in == "" {
				sc.WriteString(": > \"$d/in\"\n")
			}
			var run string
			if tty {
				run = fmt.Sprintf("(sleep 1; cat \"$d/in\") | script -qefc %s /dev/null", shQuote(cmd))
			} else {
				run = fmt.Sprintf("%s < \"$d/in\"", cmd)
			}
			// The command is a child of a small shell that records its status; the pid is the command's own (job control keeps SIGINT enabled for it).
			fmt.Fprintf(&sc, "cat > \"$d/run.sh\" <<'INCUS_E2E_RUN'\nset -m\n%s &\np=$!\necho $p > \"$d/pid\"\nwait $p\necho $? > \"$d/code\"\nINCUS_E2E_RUN\n", run)
			sc.WriteString("export d\nsetsid -f bash \"$d/run.sh\" > \"$d/out\" 2>&1 < /dev/null\n")
			sc.WriteString("for i in $(seq 1 50); do [ -s \"$d/pid\" ] && break; sleep 0.1; done\necho $d\n")
			before := s.cliEnvironments()
			res, err := s.hostCmd(sc.String(), true, 60*time.Second)
			if err != nil {
				return nil, err
			}
			out, _, _ := res.(*starlark.Dict).Get(starlark.String("output"))
			dir := strings.TrimSpace(plain(out))
			if i := strings.LastIndex(dir, "\n"); i >= 0 {
				dir = dir[i+1:]
			}
			dir = strings.Trim(dir, "\"")
			s.cliWatch = append(s.cliWatch, before)
			s.addCleanup(cleanup{early: true, what: "the background command " + strings.Join(list, " "),
				script: cliKillScript(dir)})
			h := starlark.NewDict(3)
			_ = h.SetKey(starlark.String("dir"), starlark.String(dir))
			_ = h.SetKey(starlark.String("args"), starlark.String(strings.Join(list, " ")))
			_ = h.SetKey(starlark.String("tty"), starlark.Bool(tty))
			return h, nil
		}}
}

func cliHandle(v starlark.Value) (dir, args string, err error) {
	d, ok := v.(*starlark.Dict)
	if !ok {
		return "", "", fmt.Errorf("a handle from cli_start is expected")
	}
	get := func(k string) string {
		x, _, _ := d.Get(starlark.String(k))
		t, _ := starlark.AsString(x)
		return t
	}
	dir = get("dir")
	if !strings.HasPrefix(dir, "/tmp/incus-e2e-cli.") {
		return "", "", fmt.Errorf("not a handle from cli_start")
	}
	return dir, get("args"), nil
}

func cliOutputDef() builtinDef {
	return builtinDef{Name: "cli_output", Usage: "cli_output(handle)", CanFail: true,
		Doc: "The output (stdout and stderr together) that a command started with cli_start has written so far.",
		Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var h starlark.Value
			if err := starlark.UnpackArgs("cli_output", args, kwargs, "handle", &h); err != nil {
				return nil, err
			}
			dir, _, err := cliHandle(h)
			if err != nil {
				return nil, err
			}
			res, err := s.hostCmd("cat "+shQuote(dir+"/out"), false, 30*time.Second)
			if err != nil {
				return nil, err
			}
			out, _, _ := res.(*starlark.Dict).Get(starlark.String("output"))
			return out, nil
		}}
}

func cliSignalDef() builtinDef {
	return builtinDef{Name: "cli_signal", Usage: `cli_signal(handle, signal="INT")`, CanFail: true,
		Doc: "Sends a signal to a command started with cli_start: INT is Ctrl-C. For a command on a terminal (tty=True) it is the command itself that gets it, not the terminal's own process.",
		Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var h starlark.Value
			sig := "INT"
			if err := starlark.UnpackArgs("cli_signal", args, kwargs, "handle", &h, "signal?", &sig); err != nil {
				return nil, err
			}
			dir, _, err := cliHandle(h)
			if err != nil {
				return nil, err
			}
			if sig != "INT" && sig != "TERM" && sig != "HUP" && sig != "KILL" {
				return nil, fmt.Errorf("signal must be INT, TERM, HUP or KILL")
			}
			// The command's own process, wherever it is below the small shell that started it
			// (under `script` it is a grandchild); failing that, the shell's direct children.
			bin := s.cfg.CLI
			if bin == "" {
				bin = "wei"
			}
			name := filepath.Base(bin)
			if len(name) > 15 { // the length of a process name in /proc
				name = name[:15]
			}
			script := fmt.Sprintf(`p=$(cat %s/pid) || exit 1
desc() { local c; for c in $(pgrep -P "$1"); do echo "$c"; desc "$c"; done; }
hit=0
for c in "$p" $(desc "$p"); do
  if [ "$(cat /proc/$c/comm 2>/dev/null)" = %s ]; then kill -%s "$c" && hit=1; fi
done
[ $hit = 1 ] || kill -%s "$p"
`, shQuote(dir), shQuote(name), sig, sig)
			_, err = s.hostCmd(script, false, 30*time.Second)
			return starlark.None, err
		}}
}

func cliWaitDef() builtinDef {
	return builtinDef{Name: "cli_wait", Usage: "cli_wait(handle, timeout=300, check=True)", CanFail: true,
		Doc: "Waits for a command started with cli_start to end and returns {code, output}, as cli() does. A non-zero exit fails unless check=False; a command still running after `timeout` seconds fails the scenario.",
		Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var h starlark.Value
			timeout := number(300)
			check := true
			if err := starlark.UnpackArgs("cli_wait", args, kwargs, "handle", &h, "timeout?", &timeout, "check?", &check); err != nil {
				return nil, err
			}
			dir, name, err := cliHandle(h)
			if err != nil {
				return nil, err
			}
			deadline := time.Now().Add(time.Duration(float64(timeout) * float64(time.Second)))
			var code string
			for {
				res, err := s.hostCmd("cat "+shQuote(dir+"/code")+" 2>/dev/null", false, 30*time.Second)
				if err != nil {
					return nil, err
				}
				out, _, _ := res.(*starlark.Dict).Get(starlark.String("output"))
				code = strings.TrimSpace(plain(out))
				if code != "" {
					break
				}
				if time.Now().After(deadline) {
					res, _ := s.hostCmd("cat "+shQuote(dir+"/out"), false, 30*time.Second)
					o, _, _ := res.(*starlark.Dict).Get(starlark.String("output"))
					return nil, fmt.Errorf("wei %s was still running after %v s; its output so far:\n%s", name, float64(timeout), clipMiddle(strings.TrimSpace(plain(o)), 1500))
				}
				select {
				case <-s.ctx.Done():
					return nil, s.ctx.Err()
				case <-time.After(500 * time.Millisecond):
				}
			}
			res, err := s.hostCmd("cat "+shQuote(dir+"/out"), false, 30*time.Second)
			if err != nil {
				return nil, err
			}
			outv, _, _ := res.(*starlark.Dict).Get(starlark.String("output"))
			n := 0
			_, _ = fmt.Sscanf(code, "%d", &n)
			s.trackNewCLIEnvironments()
			d := starlark.NewDict(2)
			_ = d.SetKey(starlark.String("code"), starlark.MakeInt(n))
			_ = d.SetKey(starlark.String("output"), outv)
			if n != 0 && check {
				return nil, &failure{Msg: fmt.Sprintf("wei %s: exit status %d\n%s", name, n, clipMiddle(strings.TrimSpace(plain(outv)), 1500)), Value: d}
			}
			return d, nil
		}}
}

func cliEnvList(mine map[string]starlark.Value) ([]string, error) {
	var envs []string
	if v, ok := mine["env"]; ok && v != starlark.None {
		g, err := fromStarlark(v)
		if err != nil {
			return nil, err
		}
		m, ok := g.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("env must be a dict of strings")
		}
		for k, val := range m {
			envs = append(envs, k+"="+shQuote(fmt.Sprint(val)))
		}
		sort.Strings(envs)
	}
	return envs, nil
}

// trackNewCLIEnvironments removes at the end of the scenario the environments
// that background commands made.
func (s *Session) trackNewCLIEnvironments() {
	for _, before := range s.cliWatch {
		for name := range s.cliEnvironments() {
			if !before[name] {
				s.trackEnv(name, "default")
			}
		}
	}
	s.cliWatch = nil
}

// plain is the text of a Starlark string, not its quoted form.
func plain(v starlark.Value) string {
	if s, ok := starlark.AsString(v); ok {
		return s
	}
	return fmt.Sprint(v)
}

// cliKillScript ends everything that cli_start started in dir: the small
// shell, the command and whatever the command started, however deep (under
// `script` the command is a grandchild). TERM first, and KILL for what is
// still there after three seconds: a command that ignores TERM or is stuck
// must not outlive the scenario. The folder goes last.
func cliKillScript(dir string) string {
	return fmt.Sprintf(`d=%s
desc() { local c; for c in $(pgrep -P "$1" 2>/dev/null); do echo "$c"; desc "$c"; done; }
tree() { local r; for r in $(cat "$d/sid" "$d/pid" 2>/dev/null); do echo "$r"; desc "$r"; done | sort -un; }
alive() { local p s; for p in "$@"; do s=$(ps -o stat= -p "$p" 2>/dev/null); [ -n "$s" ] && [ "${s#Z}" = "$s" ] && return 0; done; return 1; }
pids=$(tree)
[ -n "$pids" ] && kill -TERM $pids 2>/dev/null
for i in $(seq 1 15); do alive $pids || break; sleep 0.2; done
pids="$pids $(tree)"
alive $pids && kill -KILL $pids 2>/dev/null
rm -rf "$d"
true
`, shQuote(dir))
}
