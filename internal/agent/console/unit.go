//go:build linux

package console

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	systemd1  = "org.freedesktop.systemd1"
	sdManager = "/org/freedesktop/systemd1"
)

type unitProc struct {
	c    *Conn
	name string
	pid  int
	out  *output
	// settled: the unit was seen active or ended, so the program has opened
	// its output file and the file's name can go
	settled bool
	last    Status
	ended   bool
}

// startUnit starts the program as a transient service of the user's own
// systemd, reached on its private socket (which takes root and the user, and
// needs no session bus daemon). A refusal of a property (a systemd that
// predates what is asked) is tried again with less.
func (m *Manager) startUnit(ctx context.Context, t *Target, sp Spec, path, dir string, env []string, out *output) (Proc, error) {
	uid, _ := strconv.Atoi(t.User.Uid)
	sock := filepath.Join(m.userDir(), t.User.Uid, "systemd", "private")
	st, err := os.Lstat(sock)
	if err != nil || st.Mode()&os.ModeSocket == 0 || !ownedBy(st, uid) {
		return nil, errors.New("the user has no systemd of their own running")
	}
	c, err := Dial(ctx, sock, os.Getuid(), false)
	if err != nil {
		return nil, err
	}
	name := "wei-app-" + randHex(4) + ".service"
	for _, full := range []bool{true, false} {
		props := unitProps(sp, path, dir, env, full, out)
		_, err = c.Call(ctx, systemd1, sdManager, systemd1+".Manager", "StartTransientUnit", "ssa(sv)a(sa(sv))",
			name, "fail", props, []any{})
		var de *Error
		if err == nil || !errors.As(err, &de) || !strings.HasSuffix(de.Name, ".InvalidArgs") {
			break
		}
		m.logf("console: the user's systemd refused a property (%v); trying with fewer", err)
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return &unitProc{c: c, name: name, out: out}, nil
}

func prop(name, sig string, v any) []any { return []any{name, Variant{Sig: sig, Val: v}} }

func unitProps(sp Spec, path, dir string, env []string, full bool, out *output) []any {
	argv := make([]any, len(sp.Argv))
	for i, a := range sp.Argv {
		argv[i] = a
	}
	envs := make([]any, len(env))
	for i, e := range env {
		envs[i] = e
	}
	props := []any{
		prop("Description", "s", "wei: "+clip(sp.Name, 60)),
		prop("ExecStart", "a(sasb)", []any{[]any{path, argv, false}}),
		prop("Environment", "as", envs),
		prop("WorkingDirectory", "s", dir),
		prop("Slice", "s", "app.slice"),
		prop("CollectMode", "s", "inactive"),
	}
	if full {
		props = append(props, prop("Type", "s", "exec"))
		if out != nil && out.path != "" {
			props = append(props, prop("StandardOutputFileToAppend", "s", out.path), prop("StandardErrorFileToAppend", "s", out.path))
		}
	}
	return props
}

// getAll reads the properties of one interface of an object as a map.
func (p *unitProc) getAll(ctx context.Context, path, iface string) map[string]any {
	r, err := p.c.Call(ctx, systemd1, path, "org.freedesktop.DBus.Properties", "GetAll", "s", iface)
	if err != nil || len(r) != 1 {
		return nil
	}
	items, _ := r[0].([]any)
	out := map[string]any{}
	for _, it := range items {
		kv, ok := it.([2]any)
		if !ok {
			continue
		}
		k, _ := kv[0].(string)
		v, _ := kv[1].(Variant)
		out[k] = v.Val
	}
	return out
}

func (p *unitProc) Status(ctx context.Context) Status {
	if p.ended {
		return p.last
	}
	s := Status{Where: "user-manager", PID: p.pid}
	r, err := p.c.Call(ctx, systemd1, sdManager, systemd1+".Manager", "GetUnit", "s", p.name)
	var de *Error
	if err != nil {
		if errors.As(err, &de) && strings.HasSuffix(de.Name, ".NoSuchUnit") {
			// a unit that ended well is let go of at once: exit status 0
			return p.end(s)
		}
		s.Running = true // can't tell: the program was started
		return s
	}
	path, _ := r[0].(string)
	if !strings.HasPrefix(path, sdManager+"/unit/") || len(path) > 300 {
		s.Running = true
		return s
	}
	u := p.getAll(ctx, path, systemd1+".Unit")
	sv := p.getAll(ctx, path, systemd1+".Service")
	if pid, ok := sv["MainPID"].(uint32); ok && pid > 0 && pid < 1<<30 {
		p.pid = int(pid)
		s.PID = p.pid
	}
	state, _ := u["ActiveState"].(string)
	switch state {
	case "activating", "reloading":
		s.Running = true
	case "active":
		s.Running = true
		p.settle()
	case "failed", "inactive", "deactivating":
		code, _ := sv["ExecMainCode"].(int32)
		status, _ := sv["ExecMainStatus"].(int32)
		if state == "inactive" && code == 0 {
			// no process has ended (there would be a code): the start job is
			// still queued, StartTransientUnit doesn't wait for it
			s.Running = true
			return s
		}
		s.Exited = true
		switch code {
		case 2, 3: // CLD_KILLED, CLD_DUMPED
			s.ExitCode, s.Signal = -1, syscall.Signal(status).String()
		default:
			s.ExitCode = int(status)
		}
		if state == "failed" {
			_, _ = p.c.Call(ctx, systemd1, sdManager, systemd1+".Manager", "ResetFailedUnit", "s", p.name)
		}
		return p.end(s)
	default:
		s.Running = true
	}
	return s
}

// settle drops the output file's name once the program has been exec'd (the
// unit is active: it has opened it).
func (p *unitProc) settle() {
	if !p.settled {
		p.settled = true
		p.out.release()
	}
}

func (p *unitProc) end(s Status) Status {
	p.ended = true
	s.Running, s.Exited = false, true
	s.Output = p.out.text()
	p.last = s
	return s
}

func (p *unitProc) Close() {
	_ = p.c.Close()
	if p.settled || p.ended {
		p.out.discard()
		return
	}
	// still starting: its output file keeps its name for the unit to open; it
	// is in the runtime directory, which goes with the user's login
	if p.out != nil {
		p.out.mu.Lock()
		_ = p.out.f.Close()
		p.out.mu.Unlock()
	}
}
