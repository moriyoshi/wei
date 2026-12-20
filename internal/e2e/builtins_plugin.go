package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.starlark.net/starlark"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
)

// The plugin scenarios (docs/plugins.md): a program in a machine reaches a plugin through the socket (or loopback port) that the machine's guest
// agent made, with `wei-agent plugin call` or `connect`. The scenario plays that program: on a real target it runs `wei-agent plugin ...` in the
// machine (through Incus, as root; the socket is the machine's user's, and root may use it too); on the fake target the machine's guest agent
// is the real one in the daemon's process, and the command runs here, against the socket (or port) that guest agent made.

// pluginPaths is implemented by a target that has its own place for the plugins' sockets of machines (the fake target).
type pluginPaths interface {
	// PluginDir is the folder in which the fake engine says where each relay of a plugin is in a machine ("<env>.<machine>.<relay>").
	PluginDir() string
}

func (s *Session) guestPlugin(env, machine, relay, stdin string, argv []string, check bool) (starlark.Value, error) {
	if len(argv) == 0 || (argv[0] != "call" && argv[0] != "connect") {
		return nil, errors.New("guest_plugin: the arguments of `wei-agent plugin` begin with call or connect")
	}
	if pp, ok := s.target.(pluginPaths); ok {
		if relay == "" {
			return nil, errors.New("guest_plugin: the fake target needs relay=, the name of the relay whose socket is used")
		}
		b, err := os.ReadFile(filepath.Join(pp.PluginDir(), env+"."+machine+"."+relay))
		if err != nil {
			// What the program would find: no socket. It is a result, not a failure of the scenario.
			res := dictOf("code", 1, "output", "wei-agent plugin: the plugin "+relay+" is not reachable here: no socket\n", "stdout", "", "stderr", "wei-agent plugin: the plugin "+relay+" is not reachable here: no socket\n")
			if check {
				return nil, &failure{Msg: "wei-agent plugin: no socket for " + relay + " in " + env + "/" + machine, Value: res}
			}
			return res, nil
		}
		where := strings.TrimSpace(string(b))
		flag := "-socket"
		if strings.HasPrefix(where, "127.0.0.1:") {
			flag = "-tcp"
		}
		var rest []string
		for i := 1; i < len(argv); i++ {
			if argv[i] == "-socket" || argv[i] == "-tcp" {
				i++
				continue
			}
			rest = append(rest, argv[i])
		}
		full := append([]string{argv[0], flag, where}, rest...)
		var so, se bytes.Buffer
		var in io.Reader = strings.NewReader(stdin)
		code := guest.PluginMain(full, in, &so, &se)
		res := dictOf("code", code, "output", so.String()+se.String(), "stdout", so.String(), "stderr", se.String())
		if check && code != 0 {
			return nil, &failure{Msg: fmt.Sprintf("wei-agent plugin %s exited with %d: %s", strings.Join(argv, " "), code, strings.TrimSpace(se.String())), Value: res}
		}
		return res, nil
	}
	inst, err := s.instanceOf(env, machine)
	if err != nil {
		return nil, err
	}
	// The standard input goes through base64, so that any bytes (and no final newline) reach the program as they are.
	script := "printf %s " + shQuote(base64.StdEncoding.EncodeToString([]byte(stdin))) + " | base64 -d | incus exec " + shQuote(inst) + " -- " + shQuote(agentapi.InstallPath) + " plugin " + shJoin(argv) + " 2>&1\n"
	v, err := s.hostCmd(script, false, 3*time.Minute)
	if err != nil {
		return nil, err
	}
	d := v.(*starlark.Dict)
	out := dictString(d, "output")
	code := 0
	if c, _, _ := d.Get(starlark.String("code")); c != nil {
		_, _ = fmt.Sscan(c.String(), &code)
	}
	// On a real target the two streams are one (what a person would see on a terminal): the status line of -i is first, then the body, then
	// what the command said of a status that was not a 2xx.
	res := dictOf("code", code, "output", out, "stdout", out, "stderr", "")
	if check && code != 0 {
		return nil, &failure{Msg: fmt.Sprintf("wei-agent plugin %s exited with %d: %s", strings.Join(argv, " "), code, strings.TrimSpace(out)), Value: res}
	}
	return res, nil
}

// guestCert plays a program of the machine that runs `wei-agent cert ...` (as root). On the fake target the machine's guest agent is the real one in
// the daemon's process, and the command runs here against that agent's own folders; a --dir is a path of the machine, which is a folder of the
// machine's under the target.
func (s *Session) guestCert(env, machine, stdin string, argv []string, check bool) (starlark.Value, error) {
	if len(argv) == 0 {
		return nil, errors.New("guest_cert: the arguments of `wei-agent cert` are get, list or rm, and what they take")
	}
	if root, _, ok := s.fakeVolumes(env, machine); ok {
		d := filepath.Dir(root) // <env>.<machine>: fs, state, relay
		args := append([]string(nil), argv...)
		for i, a := range args {
			if a == "--dir" && i+1 < len(args) && strings.HasPrefix(args[i+1], "/") {
				args[i+1] = filepath.Join(root, args[i+1])
			}
		}
		var so, se bytes.Buffer
		code := guest.CertMain(args, &so, &se, guest.CertOptions{StateDir: filepath.Join(d, "state"), RunDir: filepath.Join(root, "run", "wei-agent", "certs"), RelayRoot: filepath.Join(d, "relay"), NotRoot: true})
		res := dictOf("code", code, "output", so.String()+se.String(), "stdout", so.String(), "stderr", se.String())
		if check && code != 0 {
			return nil, &failure{Msg: fmt.Sprintf("wei-agent cert %s exited with %d: %s", strings.Join(argv, " "), code, strings.TrimSpace(se.String())), Value: res}
		}
		return res, nil
	}
	inst, err := s.instanceOf(env, machine)
	if err != nil {
		return nil, err
	}
	script := "printf %s " + shQuote(base64.StdEncoding.EncodeToString([]byte(stdin))) + " | base64 -d | incus exec " + shQuote(inst) + " -- " + shQuote(agentapi.InstallPath) + " cert " + shJoin(argv) + " 2>&1\n"
	v, err := s.hostCmd(script, false, 3*time.Minute)
	if err != nil {
		return nil, err
	}
	d := v.(*starlark.Dict)
	out := dictString(d, "output")
	code := 0
	if c, _, _ := d.Get(starlark.String("code")); c != nil {
		_, _ = fmt.Sscan(c.String(), &code)
	}
	res := dictOf("code", code, "output", out, "stdout", out, "stderr", "")
	if check && code != 0 {
		return nil, &failure{Msg: fmt.Sprintf("wei-agent cert %s exited with %d: %s", strings.Join(argv, " "), code, strings.TrimSpace(out)), Value: res}
	}
	return res, nil
}

// gossipMachine is what a machine of the fake target has for Gossip: where its agent keeps the stream relay's info file and the plugin's socket, a home
// folder, and the environment Git runs in (a home of its own, no system or global configuration of the host's, and the machine's name for the
// repository mapped to the loopback port of its relay, which is what the machine's hosts file does in a real machine).
type gossipMachine struct {
	info, sock, home string
	env              []string
}

func (s *Session) fakeGossip(env, machine string) (*gossipMachine, bool) {
	root, _, ok := s.fakeVolumes(env, machine)
	if !ok {
		return nil, false
	}
	d := filepath.Dir(root)
	g := &gossipMachine{info: filepath.Join(d, "relay", "gossip-git", agentapi.RelayInfoFile), sock: filepath.Join(d, "relay", "gossip", "gossip.sock"), home: filepath.Join(d, "home")}
	_ = os.MkdirAll(g.home, 0o755)
	var base []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_") || strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_") {
			continue
		}
		base = append(base, kv)
	}
	g.env = append(base, "HOME="+g.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(g.home, ".gitconfig"), "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=wei", "GIT_AUTHOR_EMAIL=wei@example.invalid", "GIT_COMMITTER_NAME=wei", "GIT_COMMITTER_EMAIL=wei@example.invalid")
	if b, err := os.ReadFile(g.info); err == nil {
		var ri agentapi.RelayInfo
		if json.Unmarshal(b, &ri) == nil && ri.Host != "" {
			g.env = append(g.env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.curloptResolve", "GIT_CONFIG_VALUE_0="+ri.Host+":"+strconv.Itoa(ri.Port)+":127.0.0.1")
		}
	}
	return g, true
}

// guestGossip plays `wei-agent gossip ...` in the machine (as root on a real target, where it is the machine's own agent; on the fake target the command
// of the machine's real guest agent, with the machine's own folders, as a user that is not root: the trust setting goes to the machine's own home).
func (s *Session) guestGossip(env, machine string, argv []string, check bool) (starlark.Value, error) {
	if len(argv) == 0 {
		return nil, errors.New("guest_gossip: the arguments of `wei-agent gossip` are setup, push, fetch, gather or status, and what they take")
	}
	if g, ok := s.fakeGossip(env, machine); ok {
		args := append([]string(nil), argv...)
		for i, a := range args {
			if (a == "-repo" || a == "--repo" || a == "-dir" || a == "--dir" || a == "-C" || a == "-skip") && i+1 < len(args) {
				args[i+1] = filepath.Join(g.home, args[i+1])
			}
			if a == "-notes" && i+1 < len(args) { // PATH=NAME: the path is relative to the home too
				if p, n, ok := strings.Cut(args[i+1], "="); ok {
					args[i+1] = filepath.Join(g.home, p) + "=" + n
				}
			}
		}
		var so, se bytes.Buffer
		code := guest.GossipMain(args, &so, &se, guest.GossipOptions{InfoFile: g.info, PluginSocket: g.sock, Euid: 1, Home: g.home, Env: g.env})
		res := dictOf("code", code, "output", so.String()+se.String(), "stdout", so.String(), "stderr", se.String())
		if check && code != 0 {
			return nil, &failure{Msg: fmt.Sprintf("wei-agent gossip %s exited with %d: %s", strings.Join(argv, " "), code, strings.TrimSpace(se.String())), Value: res}
		}
		return res, nil
	}
	inst, err := s.instanceOf(env, machine)
	if err != nil {
		return nil, err
	}
	v, err := s.hostCmd("incus exec "+shQuote(inst)+" --env HOME=/root --cwd /root -- "+shQuote(agentapi.InstallPath)+" gossip "+shJoin(argv)+" 2>&1 </dev/null", false, 5*time.Minute)
	if err != nil {
		return nil, err
	}
	return finishGuest(v, "wei-agent gossip "+strings.Join(argv, " "), check)
}

// guestSkills plays `wei-agent skills ...` in the machine (as root on a real target; on the fake target the command of the machine's real guest agent
// over the folder where the daemon's projection put the machine's skills, with the machine's own home folder: a -repo is relative to that home, as it is
// to /root on a real target).
func (s *Session) guestSkills(env, machine string, argv []string, check bool) (starlark.Value, error) {
	if len(argv) == 0 {
		return nil, errors.New("guest_skills: the arguments of `wei-agent skills` are list, link or unlink, and what they take")
	}
	if g, ok := s.fakeGossip(env, machine); ok {
		root, _, _ := s.fakeVolumes(env, machine)
		args := append([]string(nil), argv...)
		for i, a := range args {
			if (a == "-repo" || a == "--repo") && i+1 < len(args) {
				args[i+1] = filepath.Join(g.home, args[i+1])
			}
		}
		var so, se bytes.Buffer
		code := guest.SkillsMainAt(filepath.Join(root, agentapi.SkillsDirUnix), args, &so, &se, func(k string) string {
			if k == "HOME" {
				return g.home
			}
			return ""
		})
		res := dictOf("code", code, "output", so.String()+se.String(), "stdout", so.String(), "stderr", se.String())
		if check && code != 0 {
			return nil, &failure{Msg: fmt.Sprintf("wei-agent skills %s exited with %d: %s", strings.Join(argv, " "), code, strings.TrimSpace(se.String())), Value: res}
		}
		return res, nil
	}
	inst, err := s.instanceOf(env, machine)
	if err != nil {
		return nil, err
	}
	v, err := s.hostCmd("incus exec "+shQuote(inst)+" --env HOME=/root --cwd /root -- "+shQuote(agentapi.InstallPath)+" skills "+shJoin(argv)+" 2>&1 </dev/null", false, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	return finishGuest(v, "wei-agent skills "+strings.Join(argv, " "), check)
}

// guestGit runs a shell script in the machine with Git as the machine has it (a real target: as root in /root, through Incus; the fake target: the
// host's own Git and shell in the machine's home folder, with the machine's Git configuration and the repository's name mapped to its relay). The
// script is where a scenario makes commits and pushes them; what it does to the repository is Git's.
func (s *Session) guestGit(env, machine, script string, check bool, timeout time.Duration) (starlark.Value, error) {
	if g, ok := s.fakeGossip(env, machine); ok {
		ctx, cancel := ctxTimeout(s.ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-c", script)
		cmd.Dir, cmd.Env = g.home, g.env
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		code := 0
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if !errors.As(err, &ee) {
				return nil, err
			}
			code = ee.ExitCode()
		}
		res := dictOf("code", code, "output", out.String())
		if check && code != 0 {
			return nil, &failure{Msg: fmt.Sprintf("the script exited with %d: %s", code, strings.TrimSpace(out.String())), Value: res}
		}
		return res, nil
	}
	inst, err := s.instanceOf(env, machine)
	if err != nil {
		return nil, err
	}
	v, err := s.hostCmd("incus exec "+shQuote(inst)+" --env HOME=/root --env GIT_AUTHOR_NAME=wei-test --env GIT_AUTHOR_EMAIL=wei-test@example.invalid --env GIT_COMMITTER_NAME=wei-test --env GIT_COMMITTER_EMAIL=wei-test@example.invalid --cwd /root -- sh -c "+shQuote(script)+" 2>&1 </dev/null", check, timeout)
	return v, err
}

// finishGuest turns a host command's {code, output} into the command's answer (one stream), failing when check is set and the code is not 0.
func finishGuest(v starlark.Value, what string, check bool) (starlark.Value, error) {
	d := v.(*starlark.Dict)
	out := dictString(d, "output")
	code := 0
	if c, _, _ := d.Get(starlark.String("code")); c != nil {
		_, _ = fmt.Sscan(c.String(), &code)
	}
	res := dictOf("code", code, "output", out, "stdout", out, "stderr", "")
	if check && code != 0 {
		return nil, &failure{Msg: fmt.Sprintf("%s exited with %d: %s", what, code, strings.TrimSpace(out)), Value: res}
	}
	return res, nil
}

func stringOr(m map[string]starlark.Value, k, def string) string {
	if v, ok := m[k]; ok {
		if s, ok := starlark.AsString(v); ok {
			return s
		}
	}
	return def
}

func pluginBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "guest_gossip", Usage: "guest_gossip(env, machine, *args, check=True)", API: true, CanFail: true,
			Doc: "Plays a program of the machine that runs `wei-agent gossip setup|push|fetch|gather|status ...` (docs/gossip.md): Git set up for the environment's own repository at https://gossip.<zone>:<port>/. `setup [-repo DIR] [-dir DIR] [-scope system|global]` fetches the environment's root through the plugin's socket, saves it, and tells Git to trust it for that URL only (and with -repo adds the remote `gossip`: fetch from /all.git, push to /me.git); `push ARGS` and `fetch ARGS` are `git push gossip ARGS` and `git fetch gossip ARGS`; `status` says the URL and whether the repository answers; `gather [-C DIR]... [-notes PATH=NAME]... [-private NAME]... [-skip PATH]... [-dry-run]` makes the snapshots of the trees and notes sources (the machine's spec says which when none is given), sends them to the machine's own place and has the plugin compose `wei/notes` (a path of -C, -notes or -skip is relative to the home, as it is to /root on a real target; a spec's paths are what `guest_home` says). On a real target it runs in the machine as root through Incus; on the fake target it is the command of the machine's real guest agent, as a user that is not root with a home folder of the machine's own (a path of -repo, -dir or -C is relative to that home, as it is to /root on a real target), and Git is the host's. Returns {code, output, stdout, stderr}. A non-zero exit fails unless check=False.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				mine, rest, err := requestKw(kwargs, "check")
				if len(rest) > 0 {
					return nil, errors.New("guest_gossip takes the machine's environment and name, then the arguments of wei-agent gossip, then check=")
				}
				if err != nil {
					return nil, err
				}
				list, err := stringArgs(args)
				if err != nil {
					return nil, err
				}
				if len(list) < 3 {
					return nil, errors.New("guest_gossip(env, machine, *args): the arguments of wei-agent gossip follow the machine")
				}
				return s.guestGossip(list[0], list[1], list[2:], boolOr(mine, "check", true))
			}},
		{Name: "guest_skills", Usage: "guest_skills(env, machine, *args, check=True)", API: true, CanFail: true,
			Doc: "Plays a program of the machine that runs `wei-agent skills list|link|unlink ...` (docs/guest-agent.md): the skills that a plugin gives the machines' coding agents are folders at /usr/share/wei/skills/PLUGIN/SKILL, and `link -repo DIR` makes the links DIR/.agents/skills/PLUGIN-SKILL and DIR/.claude/skills/PLUGIN-SKILL to them (`-home` does the same in ~/.claude/skills), `unlink` takes away the links it made and no other file. On a real target it runs in the machine as root through Incus; on the fake target it is the command of the machine's real guest agent over the machine's own folders, with a home folder of the machine's own (a path of -repo is relative to that home, as it is to /root on a real target). Returns {code, output, stdout, stderr}. A non-zero exit fails unless check=False.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				mine, rest, err := requestKw(kwargs, "check")
				if len(rest) > 0 {
					return nil, errors.New("guest_skills takes the machine's environment and name, then the arguments of wei-agent skills, then check=")
				}
				if err != nil {
					return nil, err
				}
				list, err := stringArgs(args)
				if err != nil {
					return nil, err
				}
				if len(list) < 3 {
					return nil, errors.New("guest_skills(env, machine, *args): the arguments of wei-agent skills follow the machine")
				}
				return s.guestSkills(list[0], list[1], list[2:], boolOr(mine, "check", true))
			}},
		{Name: "guest_home", Usage: "guest_home(env, machine)", API: true, CanFail: true,
			Doc: "The home folder of the programs that `guest_gossip` and `guest_git` run in the machine: where a scenario's files are, and the absolute path that a machine's `gossip` settings (paths, notes) name. A real target: /root; the fake target: a folder of the machine's own.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine string
				if err := starlark.UnpackArgs("guest_home", args, kwargs, "env", &env, "machine", &machine); err != nil {
					return nil, err
				}
				if g, ok := s.fakeGossip(env, machine); ok {
					return starlark.String(g.home), nil
				}
				if _, err := s.instanceOf(env, machine); err != nil {
					return nil, err
				}
				return starlark.String("/root"), nil
			}},
		{Name: "guest_git", Usage: "guest_git(env, machine, script, check=True, timeout=180)", API: true, CanFail: true,
			Doc: "Runs a shell script in the machine's home folder where Git is: what a scenario does with the repository there (init, commit, push, fetch, ls-remote). On a real target it is a shell in the machine as root through Incus (Git must be installed there); on the fake target it is the host's shell and Git, in a home folder of the machine's own, with the machine's Git configuration (the trust that `guest_gossip(env, machine, \"setup\")` set) and the name of the repository mapped to the machine's relay, as the machine's hosts file does. Returns {code, output} (both streams); a non-zero code fails unless check=False.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, machine, script string
				check := true
				timeout := number(180)
				if err := starlark.UnpackArgs("guest_git", args, kwargs, "env", &env, "machine", &machine, "script", &script, "check?", &check, "timeout?", &timeout); err != nil {
					return nil, err
				}
				return s.guestGit(env, machine, script, check, time.Duration(float64(timeout)*float64(time.Second)))
			}},
		{Name: "guest_cert", Usage: "guest_cert(env, machine, *args, check=True)", API: true, CanFail: true,
			Doc: "Plays a program of the machine that runs `wei-agent cert get|list|rm ...` (as root, in the machine, through Incus on a real target; on the fake target here, the command of the machine's real guest agent, with the machine's own folders, and a `--dir` is a path inside the machine's file system). `get NAME [--name N]... [--dir DIR] [--owner USER] [--reload CMD] [--client]` makes a key in the machine, has the environment's `certs` plugin issue a certificate for the machine's own names and writes cert.pem, key.pem, chain.pem, fullchain.pem and root.pem in /run/wei-agent/certs/NAME (or DIR); the agent renews it at 2/3 of its life. `list [--json]`, `rm NAME`. Returns {code, output, stdout, stderr}. A non-zero exit fails unless check=False.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				mine, rest, err := requestKw(kwargs, "check")
				if len(rest) > 0 {
					return nil, errors.New("guest_cert takes the machine's environment and name, then the arguments of wei-agent cert, then check=")
				}
				if err != nil {
					return nil, err
				}
				list, err := stringArgs(args)
				if err != nil {
					return nil, err
				}
				if len(list) < 3 {
					return nil, errors.New("guest_cert(env, machine, *args): the arguments of wei-agent cert follow the machine")
				}
				return s.guestCert(list[0], list[1], "", list[2:], boolOr(mine, "check", true))
			}},
		{Name: "guest_plugin", Usage: "guest_plugin(env, machine, *args, relay=\"\", stdin=\"\", check=True)", API: true, CanFail: true,
			Doc: "Plays a program of the machine that runs `wei-agent plugin call|connect ...` (as root, in the machine, through Incus on a real target; on the fake target here, against the socket or loopback port that the machine's real guest agent made for the relay named by `relay`, and a -socket or -tcp among the arguments is dropped). `call [-H 'Name: value'] [-data TEXT|-] [-i] PLUGIN METHOD PATH` prints the answer's body (with -i the status line and headers first) and exits 0 for a 2xx, 22 for another status, 1 when there is no socket; `connect [-tcp HOST:PORT] [PLUGIN]` copies `stdin` to a stream endpoint and the endpoint to the output. Returns {code, output, stdout, stderr}. A non-zero exit fails unless check=False.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				mine, rest, err := requestKw(kwargs, "check", "relay", "stdin")
				if len(rest) > 0 {
					return nil, errors.New("guest_plugin takes the machine's environment and name, then the arguments of wei-agent plugin, then relay=, stdin=, check=")
				}
				if err != nil {
					return nil, err
				}
				list, err := stringArgs(args)
				if err != nil {
					return nil, err
				}
				if len(list) < 3 {
					return nil, errors.New("guest_plugin(env, machine, *args): the arguments of wei-agent plugin follow the machine")
				}
				return s.guestPlugin(list[0], list[1], stringOr(mine, "relay", ""), stringOr(mine, "stdin", ""), list[2:], boolOr(mine, "check", true))
			}},
	}
}
