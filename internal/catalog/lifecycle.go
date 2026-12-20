package catalog

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// The lifecycle of an entry (docs/catalog.md; .agents/docs/design/box-lifecycle.md, phase 1): what a box knows of the application inside
// it. How it is launched (a systemd unit; a command that the agent makes a unit of comes later), how the agent tells it is ready, where
// its data is, and the hooks that the box ships as scripts, which the guest agent runs on the host's word. It replaces the
// `service.unit`, `service.ready` and `service.data` of the service and the `first_boot` steps: they are the same things in one place.
//
// A hook is a file of the entry's folder. The build copies it into the image (HooksDir/NAME), so that the daemon never sends script text:
// the box carries its own. The declaration is hostile input once a box is somebody else's, so every text is capped and every name matches
// a pattern; the same loader reads it wherever it comes from.

// Limits of a declaration.
const (
	maxHookFrom   = 16
	maxHookFromV  = 64
	maxRestartSec = 1800
	defRestartSec = 300
)

// hookOrder is the order of the hooks in every list the daemon makes (the recipe hash, the API).
var hookOrder = []string{agentapi.HookFirstStart, agentapi.HookConfigure, agentapi.HookBackup, agentapi.HookRestore, agentapi.HookUpgrade}

var hookFromRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]{0,63}$`)

// unitRe is a systemd service unit name.
var unitRe = regexp.MustCompile(`^[A-Za-z0-9@:._-]{1,128}\.service$`)

// hookFileRe is the name of a hook's script: a file of HooksDir, which is never a path.
var hookFileRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Lifecycle is what an entry says of the application in its machines.
type Lifecycle struct {
	// Launcher is how the application is launched; nil for a box that does not say (a service whose unit is not named: the agent asks the
	// port and the health command only).
	Launcher *Launcher
	// Ready is how the agent tells that the launched application answers.
	Ready Ready
	// Data is where the application keeps its state in the machine.
	Data string
	// Hooks are the scripts the box ships, in hookOrder.
	Hooks []Hook
}

// Launcher says how the application is launched.
type Launcher struct {
	// Unit is the systemd unit of the application; the agent asks whether it failed when the application does not answer.
	Unit string
	// RestartTimeout is the seconds the application may take to be ready again after a restart.
	RestartTimeout int
}

// Ready is the health check of an application. It is ready when it listens on TCP, if that is given, and the command has succeeded
// since, if that is given. The agent makes the check as quietly as the application allows: it reads the kernel's table of listening
// sockets and runs the command only while the application listens and has not answered yet.
type Ready struct {
	TCP  int
	Exec []string
}

// Hook is a script the box ships.
type Hook struct {
	// Name is the hook (first_start, configure, backup, restore, upgrade).
	Name string
	// Script is the file of the entry's folder that holds it, and the name it has in the image's HooksDir.
	Script string
	// Timeout is the seconds the hook may run, as declared (0: the hook's default); the daemon and the agent clamp it.
	Timeout int
	// From lists the versions an upgrade or a restore can take from; empty for the other hooks.
	From []string
}

type rawLifecycle struct {
	Launcher *rawLauncher       `yaml:"launcher"`
	Ready    *rawReady          `yaml:"ready"`
	Data     string             `yaml:"data"`
	Hooks    map[string]rawHook `yaml:"hooks"`
}

type rawLauncher struct {
	Unit           string   `yaml:"unit"`
	Exec           []string `yaml:"exec"`
	User           string   `yaml:"user"`
	Dir            string   `yaml:"dir"`
	RestartTimeout int      `yaml:"restart_timeout"`
}

type rawReady struct {
	TCP  int      `yaml:"tcp"`
	Exec []string `yaml:"exec"`
}

type rawHook struct {
	Script  string   `yaml:"script"`
	Timeout int      `yaml:"timeout"`
	From    []string `yaml:"from"`
}

// HookTimeout is the seconds a hook may run: its declaration clamped to what the host allows for that hook.
func (h Hook) HookTimeout() int { return agentapi.HookTimeout(h.Name, h.Timeout) }

// Hook returns the entry's hook of that name.
func (l *Lifecycle) Hook(name string) (Hook, bool) {
	if l == nil {
		return Hook{}, false
	}
	for _, h := range l.Hooks {
		if h.Name == name {
			return h, true
		}
	}
	return Hook{}, false
}

// ParseLifecycle reads the YAML (or JSON) of a `lifecycle` declaration on its own, as a box's metadata or a `--lifecycle` file would
// carry it, with the checks an entry's is given: a key it does not have is refused, and so is anything the pointers of the table in
// the design name. The pointers begin with /lifecycle. A hook's script is not read here (Load does, from the entry's folder); ports,
// when given, are the service's, so that `ready.tcp` can be checked against them (nil: not checked).
func ParseLifecycle(data []byte, ports []api.ServicePort) (*Lifecycle, []Problem) {
	var ps []Problem
	add := func(ptr, format string, args ...any) {
		ps = append(ps, Problem{Pointer: ptr, Reason: fmt.Sprintf(format, args...)})
	}
	if len(data) > 8<<10 {
		add("/lifecycle", "at most %d bytes", 8<<10)
		return nil, ps
	}
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			add("/lifecycle", "a lifecycle is a mapping, and this is empty")
		} else {
			add("/lifecycle", "not valid YAML: %s", trimYAMLErr(err))
		}
		return nil, ps
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		add("/lifecycle", "a lifecycle is a mapping")
		return nil, ps
	}
	checkKeys(doc.Content[0], reflect.TypeFor[rawLifecycle](), "/lifecycle", add)
	if len(ps) > 0 {
		return nil, ps
	}
	var raw rawLifecycle
	if err := doc.Content[0].Decode(&raw); err != nil {
		add("/lifecycle", "%s", trimYAMLErr(err))
		return nil, ps
	}
	l := parseLifecycle(&raw, ports, false, add)
	if len(ps) > 0 {
		return nil, ps
	}
	return l, nil
}

// parseLifecycle checks a declaration. A service entry must say how its readiness is told (`ready`, needReady); everything else is
// optional. What a later phase gives (an `exec` launcher) is refused naming the field.
func parseLifecycle(raw *rawLifecycle, ports []api.ServicePort, needReady bool, add func(ptr, format string, args ...any)) *Lifecycle {
	if raw == nil {
		add("/lifecycle", "required for a service: `lifecycle: {ready: {tcp: PORT}, hooks: {first_start: {script: first-start.sh}}}` says how the agent tells it answers and what sets it up")
		return nil
	}
	l := &Lifecycle{Data: raw.Data}
	if l.Data != "" && (!strings.HasPrefix(l.Data, "/") || strings.ContainsAny(l.Data, "\x00\r\n") || strings.Contains(l.Data, "..") || len(l.Data) > 1024) {
		add("/lifecycle/data", "an absolute path with no `..`")
	}
	if raw.Launcher != nil {
		lr := raw.Launcher
		switch {
		case len(lr.Exec) > 0 || lr.User != "" || lr.Dir != "":
			ptr := "/lifecycle/launcher/exec"
			switch {
			case len(lr.Exec) == 0:
				ptr = "/lifecycle/launcher/user"
				if lr.User == "" {
					ptr = "/lifecycle/launcher/dir"
				}
			}
			add(ptr, "not supported yet: a launcher that is a command (`exec`, `user`, `dir`) comes in a later version; give the `unit` of a systemd service the box has")
		case lr.Unit == "":
			add("/lifecycle/launcher/unit", "required: the systemd unit that launches the application (NAME.service)")
		case !unitRe.MatchString(lr.Unit):
			add("/lifecycle/launcher/unit", "%q is not a systemd service unit name (NAME.service)", lr.Unit)
		}
		rt := lr.RestartTimeout
		switch {
		case rt == 0:
			rt = defRestartSec
		case rt < 1 || rt > maxRestartSec:
			add("/lifecycle/launcher/restart_timeout", "%d is not from 1 to %d seconds", lr.RestartTimeout, maxRestartSec)
			rt = defRestartSec
		}
		l.Launcher = &Launcher{Unit: lr.Unit, RestartTimeout: rt}
	}
	switch {
	case raw.Ready == nil || raw.Ready.TCP == 0 && len(raw.Ready.Exec) == 0:
		if needReady {
			add("/lifecycle/ready", "required: `tcp: PORT` and/or `exec: [command, ...]`, how the agent tells that the application answers")
		}
	default:
		r := raw.Ready
		l.Ready = Ready{TCP: r.TCP, Exec: r.Exec}
		switch {
		case r.TCP != 0 && (r.TCP < 1 || r.TCP > 65535):
			add("/lifecycle/ready/tcp", "%d is not a port", r.TCP)
		case r.TCP != 0 && ports != nil && !hasPort(ports, r.TCP):
			add("/lifecycle/ready/tcp", "%d is not one of the service's ports (/service/ports)", r.TCP)
		}
		if len(r.Exec) > maxExecArgs {
			add("/lifecycle/ready/exec", "at most %d words", maxExecArgs)
		}
		for i, a := range r.Exec {
			if a == "" && i == 0 || len(a) > maxExecArg || strings.ContainsRune(a, 0) {
				add(fmt.Sprintf("/lifecycle/ready/exec/%d", i), "empty (the command), too long, or has a NUL byte")
			}
		}
	}

	names := make([]string, 0, len(raw.Hooks))
	for n := range raw.Hooks {
		names = append(names, n)
	}
	sort.Strings(names)
	files := map[string]string{}
	for _, n := range names {
		h := raw.Hooks[n]
		ptr := "/lifecycle/hooks/" + n
		if !contains(hookOrder, n) {
			add(ptr, "%q is not a hook (the hooks are: %s)", n, strings.Join(hookOrder, ", "))
			continue
		}
		hk := Hook{Name: n, Script: h.Script, Timeout: h.Timeout}
		switch {
		case h.Script == "":
			add(ptr+"/script", "required: the file of the entry's folder that is the hook (a plain name such as %s.sh)", strings.ReplaceAll(n, "_", "-"))
		case !hookFileRe.MatchString(h.Script):
			add(ptr+"/script", "%q is not a script name: letters, digits, dots, underscores and hyphens, beginning with a letter or a digit, at most 64 (a name, never a path)", svcText(h.Script))
		case files[h.Script] != "":
			add(ptr+"/script", "%q is the script of the hook %s as well; each hook has a file of its own", h.Script, files[h.Script])
		default:
			files[h.Script] = n
		}
		if most := agentapi.HookTimeout(n, 1<<30); h.Timeout != 0 && (h.Timeout < 1 || h.Timeout > most) {
			add(ptr+"/timeout", "%d is not from 1 to %d seconds (the most the host allows this hook)", h.Timeout, most)
			hk.Timeout = 0
		}
		if len(h.From) > 0 && n != agentapi.HookUpgrade && n != agentapi.HookRestore {
			add(ptr+"/from", "only the hooks upgrade and restore say which versions they can take")
		}
		if len(h.From) > maxHookFrom {
			add(ptr+"/from", "at most %d versions", maxHookFrom)
		}
		for i, v := range h.From {
			if !hookFromRe.MatchString(v) {
				add(fmt.Sprintf("%s/from/%d", ptr, i), "%q is not a version (letters, digits, dots, underscores, plus, tilde and hyphen; at most %d)", svcText(v), maxHookFromV)
				continue
			}
			hk.From = append(hk.From, v)
		}
		l.Hooks = append(l.Hooks, hk)
	}
	sort.SliceStable(l.Hooks, func(i, j int) bool { return indexOf(hookOrder, l.Hooks[i].Name) < indexOf(hookOrder, l.Hooks[j].Name) })
	return l
}

// svcText makes an untrusted word fit in a message: valid UTF-8, no control character, cut short.
func svcText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

func indexOf(l []string, s string) int {
	for i, x := range l {
		if x == s {
			return i
		}
	}
	return len(l)
}

// Describe is the lifecycle as the API gives it. nil for an entry that has none.
func (l *Lifecycle) Describe() *api.LifecycleDecl {
	if l == nil {
		return nil
	}
	d := &api.LifecycleDecl{Data: l.Data}
	if l.Launcher != nil {
		d.Launcher = &api.LifecycleLauncherDecl{Unit: l.Launcher.Unit, RestartTimeout: l.Launcher.RestartTimeout}
	}
	d.Ready = &api.LifecycleReadyDecl{TCP: l.Ready.TCP, Exec: append([]string(nil), l.Ready.Exec...)}
	if len(l.Hooks) > 0 {
		d.Hooks = map[string]api.LifecycleHookDecl{}
		for _, h := range l.Hooks {
			d.Hooks[h.Name] = api.LifecycleHookDecl{Script: h.Script, Timeout: h.Timeout, From: append([]string(nil), h.From...)}
		}
	}
	return d
}

// ReadyCheck is what the agent's watch is given: the port, the command and the unit.
func (e *Entry) ReadyCheck() (tcp int, exec []string, unit string) {
	if e.Lifecycle == nil {
		return 0, nil, ""
	}
	l := e.Lifecycle
	if l.Launcher != nil {
		unit = l.Launcher.Unit
	}
	return l.Ready.TCP, append([]string(nil), l.Ready.Exec...), unit
}

// DescribeLifecycle is the entry's lifecycle as the API gives it (nil when it has none).
func (e *Entry) DescribeLifecycle() *api.LifecycleDecl { return e.Lifecycle.Describe() }

// HookScript returns the text of a hook's script, read from the entry's folder.
func (e *Entry) HookScript(h Hook) ([]byte, error) {
	b, ok := e.scripts[h.Script]
	if !ok {
		return nil, fmt.Errorf("the entry %s has no script %q for the hook %s", e.Name, h.Script, h.Name)
	}
	return b, nil
}

// SecretCredentialKeys are the files of the credentials volume that hold the service's password (the ones whose text uses {{password}}):
// the agent takes their values out of a hook's output.
func (e *Entry) SecretCredentialKeys() []string {
	if e.Service == nil {
		return nil
	}
	var out []string
	for k, t := range e.Service.CredentialsFiles {
		for _, m := range templateRe.FindAllStringSubmatch(t, -1) {
			if m[1] == "password" {
				out = append(out, k)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// HooksArchive is the tar stream that puts the hooks of a build into the image's hooks directory: the directory itself 0755, each script
// 0700, owned by root. The names are the declaration's, which Parse checked to be names and not paths.
func HooksArchive(hooks []PlanHook) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "./", Mode: 0o755, Uname: "root", Gname: "root"}); err != nil {
		return nil, err
	}
	for _, h := range hooks {
		if !hookFileRe.MatchString(h.Script) {
			return nil, fmt.Errorf("%q is not a hook script name", h.Script)
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: h.Script, Mode: 0o700, Size: int64(len(h.Text)), Uname: "root", Gname: "root"}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(h.Text); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
