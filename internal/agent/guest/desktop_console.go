//go:build !windows

package guest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/user"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/console"
	"github.com/moriyoshi/wei/internal/agent/desktop"
)

// The console is the machine's own screen, which a person (or an AI, with
// screen_input) signs in on: it is not the desktop this agent runs. A program
// is started in the graphical session that is on it, as the user signed in
// there, and its windows are not known (that would take a protocol of every
// desktop). See package console.

// consoleGrace is how long a start on the console is watched for ending at
// once: a program that fails does so at once, and one that hands over to a
// running instance ends a moment after.
const consoleGrace = 3 * time.Second

func (m *desktopManager) consoleManager() *console.Manager {
	if m.cons == nil {
		m.cons = &console.Manager{Logf: func(f string, a ...any) { m.log.Printf(f, a...) }}
	}
	return m.cons
}

// consoleErr turns a refusal of the console package into the API's.
func consoleErr(err error) error {
	var r *console.Refusal
	if errors.As(err, &r) {
		return errCoded{http.StatusConflict, r.Code, r.Msg}
	}
	return err
}

// appsEnv is the environment `desktop apps` runs in for a session's user: the
// user's own, and what decides which applications the session has.
func appsEnv(t *console.Target) []string {
	env := baseEnv(t.User, "")
	for _, k := range []string{"XDG_DATA_DIRS", "XDG_DATA_HOME", "XDG_CURRENT_DESKTOP", "LANG", "LANGUAGE", "LC_ALL", "LC_MESSAGES", "PATH"} {
		if v := t.Env[k]; v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func (m *desktopManager) consoleApps(ctx context.Context, q api.DesktopAppsQuery) (*api.DesktopApps, error) {
	t, err := m.consoleManager().Resolve(ctx, console.Options{Locked: true})
	if err != nil {
		return nil, consoleErr(err)
	}
	args := []string{"desktop", "apps", "--session", "--search", "--query", q.Query, "--limit", fmt.Sprint(q.Limit)}
	out, err := m.runApps(ctx, t.User, appsEnv(t), args...)
	if err != nil {
		return nil, err
	}
	var res api.DesktopApps
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("listing applications: %w", err)
	}
	return &res, nil
}

// consoleResolve says what to start for an application of the session's menu.
func (m *desktopManager) consoleResolve(ctx context.Context, u *user.User, t *console.Target, app string) (name string, argv []string, dir string, err error) {
	out, err := m.runApps(ctx, u, appsEnv(t), "desktop", "apps", "--session", "--resolve", app)
	if err != nil {
		return "", nil, "", err
	}
	var r desktop.Resolved
	if err := json.Unmarshal(out, &r); err != nil {
		return "", nil, "", fmt.Errorf("resolving the application: %w", err)
	}
	if r.Error != "" {
		if r.NotFound {
			return "", nil, "", errCoded{http.StatusNotFound, api.CodeNotFound, r.Error}
		}
		return "", nil, "", badf("%s", r.Error)
	}
	if len(r.Argv) == 0 {
		return "", nil, "", badf("the application has nothing to run")
	}
	return r.Name, r.Argv, r.Dir, nil
}

// consoleOpen starts an application, or a command, in the session on the
// screen (api.DesktopOpen with TargetConsole).
func (m *desktopManager) consoleOpen(ctx context.Context, req api.DesktopOpen) (*api.DesktopOpened, error) {
	command := len(req.Command) > 0
	opt := console.Options{Command: command, CommandUser: req.CommandUser}
	mgr := m.consoleManager()
	t, err := mgr.Resolve(ctx, opt)
	if err != nil {
		return nil, consoleErr(err)
	}
	var name string
	var argv []string
	var dir string
	if command {
		name, argv = cleanName(req.Command[0]), req.Command
	} else if name, argv, dir, err = m.consoleResolve(ctx, t.User, t, req.App); err != nil {
		return nil, err
	}
	// The session may have changed, or been locked, since it was found.
	if err := mgr.Recheck(ctx, t, opt); err != nil {
		return nil, consoleErr(err)
	}
	proc, err := mgr.Start(ctx, t, console.Spec{Name: name, Argv: argv, Dir: dir})
	if err != nil {
		return nil, badf("%v", err)
	}
	defer proc.Close()
	wait := time.Duration(req.WaitMS) * time.Millisecond
	if wait == 0 {
		wait = api.DefaultOpenWaitMS * time.Millisecond
	}
	deadline := time.Now().Add(min(wait, consoleGrace))
	var st console.Status
	for {
		st = proc.Status(ctx)
		if st.Exited || !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return consoleOpened(t.Name(), st), nil
}

// consoleOpened is the answer for what the program did within the wait, the
// same whichever way it was started (a unit of the user's manager, or a
// process in the session): still running is started, ended is exited with its
// status and what it printed.
func consoleOpened(user string, st console.Status) *api.DesktopOpened {
	o := &api.DesktopOpened{Outcome: api.OpenStarted, PID: st.PID, Running: st.Running, User: user}
	if st.Exited {
		o.Outcome, o.Running, o.Exited = api.OpenExited, false, true
		o.ExitCode, o.Signal = st.ExitCode, st.Signal
		o.Output = strings.TrimSpace(st.Output)
		if len(o.Output) > api.MaxOpenOutput {
			o.Output = o.Output[:api.MaxOpenOutput]
		}
	}
	return o
}

func cleanName(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 && i+1 < len(p) {
		p = p[i+1:]
	}
	if len(p) > 64 {
		p = p[:64]
	}
	return p
}
