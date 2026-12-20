//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/desktop"
	"github.com/moriyoshi/wei/internal/agent/guest"
)

// socketPath is where the agent listens.
const socketPath = api.SocketPath

func cmdUninstall([]string) int {
	fmt.Fprintln(os.Stderr, "uninstall: only for Windows guests; on Linux remove the service and the files with the guest's own tools")
	return 2
}

func cmdServe() int {
	logger := log.New(os.Stderr, "wei-agent: ", log.LstdFlags)
	s, err := guest.NewServer(guest.Options{WatchNetwork: true, Log: logger})
	if err != nil {
		logger.Println(err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	startNetUpdate(ctx, logger.Printf) // netupdate.go
	if err := s.Serve(ctx); err != nil {
		if errors.Is(err, guest.ErrAlreadyRunning) {
			// Not a failure: two starters raced and one of them won.
			logger.Println(err)
			return 0
		}
		logger.Println(err)
		return 1
	}
	return 0
}

// ---- desktop ----

// cmdDesktop runs the desktop subcommands. `run` and `apps` refuse to run as
// root; `connect` starts as root (it is run by exec) and becomes the
// desktop's user at once.
func cmdDesktop(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: wei-agent desktop run|connect|apps")
		return 2
	}
	switch args[0] {
	case "run":
		return desktop.Main(args[1:], os.Stderr)
	case "apps":
		return desktop.AppsMain(args[1:], os.Stdout, os.Stderr)
	case "connect":
		return guest.DesktopConnect(os.Stdin, os.Stdout, os.Stderr, "")
	}
	fmt.Fprintf(os.Stderr, "desktop: unknown subcommand %q\n", args[0])
	return 2
}

// ---- connect ----

func dialOrStart() (*net.UnixConn, error) {
	dial := func() (*net.UnixConn, error) {
		c, err := net.DialTimeout("unix", socketPath, 2*time.Second)
		if err != nil {
			return nil, err
		}
		return c.(*net.UnixConn), nil
	}
	if c, err := dial(); err == nil {
		return c, nil
	}
	if err := startAgent(); err != nil {
		fmt.Fprintln(os.Stderr, "starting agent:", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	wait := 25 * time.Millisecond
	for {
		c, err := dial()
		if err == nil {
			return c, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("agent did not start: %w", err)
		}
		time.Sleep(wait)
		wait = min(wait*2, 250*time.Millisecond)
	}
}

// startAgent starts the agent through whatever supervises services here, and
// as a detached process otherwise. Using the service manager when a unit
// exists avoids a second copy running outside it. A second copy is not
// harmless: it holds the lock, so the unit's own start (and an upgrade's
// restart) ends at once with "already running" and the copy goes on serving
// the old program. So when the machine has our unit and is still starting
// (systemd is PID 1 but not ready), this waits a bounded time for it instead
// of detaching.
func startAgent() error {
	if unitExists() && initIsSystemd() {
		waitSystemdReady(20 * time.Second)
	}
	switch guest.DetectInit() {
	case "systemd":
		if unitExists() {
			// A start can fail while the machine is still coming up (no bus
			// yet): try again for a while before giving up on the unit.
			deadline := time.Now().Add(20 * time.Second)
			for {
				if err := run(15*time.Second, "systemctl", "start", api.ServiceName); err == nil {
					return nil
				}
				if time.Now().After(deadline) {
					break
				}
				time.Sleep(500 * time.Millisecond)
			}
		}
	case "openrc":
		if _, err := os.Stat(openrcPath); err == nil {
			if err := run(15*time.Second, "rc-service", api.ServiceName, "start"); err == nil {
				return nil
			}
		}
	}
	return spawnDetached()
}

func unitExists() bool {
	_, err := os.Stat(systemdUnitPath)
	return err == nil
}

// initIsSystemd says that PID 1 is systemd, which may not have made its run
// directory yet.
func initIsSystemd() bool {
	b, err := os.ReadFile("/proc/1/comm")
	return err == nil && strings.TrimSpace(string(b)) == "systemd"
}

// waitSystemdReady waits until systemd has set up /run/systemd/system, the
// mark that detectInit goes by, or the time is up.
func waitSystemdReady(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if st, err := os.Stat("/run/systemd/system"); err == nil && st.IsDir() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func spawnDetached() error {
	exe := "/proc/self/exe"
	if _, err := os.Stat(api.InstallPath); err == nil {
		exe = api.InstallPath
	}
	if err := os.MkdirAll(api.StateDir, 0o700); err != nil {
		return err
	}
	logPath := filepath.Join(api.StateDir, "agent.log")
	if st, err := os.Stat(logPath); err == nil && st.Size() > 1<<20 {
		_ = os.Truncate(logPath, 0)
	}
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	cmd := exec.Command(exe, "serve")
	cmd.Stdin = nil
	cmd.Stdout, cmd.Stderr = lf, lf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func run(timeout time.Duration, name string, args ...string) error {
	_, err := output(timeout, name, args...)
	return err
}

func output(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// ---- install ----

const (
	systemdUnitPath = "/etc/systemd/system/" + api.ServiceName + ".service"
	openrcPath      = "/etc/init.d/" + api.ServiceName
	openrcPidfile   = "/run/" + api.ServiceName + ".pid" // as in openrcScript
)

// KillMode=process is essential: jobs run in detached runners that belong to
// this unit's cgroup, and restarting the agent for an upgrade must not kill
// them.
const systemdUnit = `[Unit]
Description=wei guest agent
Documentation=https://github.com/lxc/incus
After=local-fs.target

[Service]
Type=simple
ExecStart=` + api.InstallPath + ` serve
Restart=on-failure
RestartSec=2
KillMode=process
SendSIGKILL=no

[Install]
WantedBy=multi-user.target
`

// OpenRC's start-stop-daemon signals only the pid in the pidfile, so job
// runners (which are in their own sessions) are left alone on restart.
const openrcScript = `#!/sbin/openrc-run
name="wei-agent"
description="wei guest agent"
command="` + api.InstallPath + `"
command_args="serve"
command_background=true
pidfile="/run/wei-agent.pid"
output_log="/var/log/wei-agent.log"
error_log="/var/log/wei-agent.log"

depend() {
	need localmount
}
`

func cmdInstall() int {
	if err := install(); err != nil {
		fmt.Fprintln(os.Stderr, "install:", err)
		return installExit(err)
	}
	return 0
}

func install() (err error) {
	if os.Geteuid() != 0 {
		return errors.New("must run as root")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	self = strings.TrimSuffix(self, " (deleted)")
	// An agent of the name before wei (incus-provision-agent) is moved to this one in the same swap
	// (migrate_unix.go): stopped, its state moved here, and put back if this one does not answer.
	lm := newLegacyMover("", realGuestSys{}, guest.DetectInit())
	legacyMoved := false
	if self != api.InstallPath && lm.present() {
		if err := lm.begin(); err != nil {
			_ = lm.undo()
			return err
		}
		legacyMoved = true
	}
	if err := os.MkdirAll(api.InstallDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(api.StateDir, 0o700); err != nil {
		return err
	}
	var prev string // the file this install replaces, kept for rollBack (rollback.go)
	steps := swapSteps{installPath: api.InstallPath, socket: socketPath, restart: restartService, wait: healthWait, hold: healthHold}
	if legacyMoved {
		steps.undo, steps.undoInstallPath, steps.undoSocket = lm.undo, api.LegacyInstallPath, api.LegacySocketPath
	}
	defer func() {
		if err != nil && (prev != "" || legacyMoved) {
			err = steps.rollBack(prev, err)
		}
	}()
	if self != api.InstallPath {
		if prev, err = keepPrevious(api.InstallPath); err != nil {
			return err
		}
		if filepath.Dir(self) == api.InstallDir {
			// Uploaded next to its final name: a rename is atomic, and the
			// running agent keeps its old inode.
			if err := os.Chmod(self, 0o755); err != nil {
				return err
			}
			if err := os.Rename(self, api.InstallPath); err != nil {
				return err
			}
		} else if err := copyExe(self, api.InstallPath); err != nil {
			return err
		}
	}
	// SELinux guests label files by path; best effort, harmless elsewhere.
	_ = run(10*time.Second, "restorecon", "-F", api.InstallDir, api.InstallPath)

	// What serves now. The service manager's restart replaces only the
	// process it started: an agent that was started by `connect` while the
	// machine was still booting (no service manager yet) is a stray that holds
	// the lock, and the new binary would find it taken and end, leaving the old
	// one serving for good.
	before := agentPID()
	switch init := guest.DetectInit(); init {
	case "systemd":
		if err := os.WriteFile(systemdUnitPath, []byte(systemdUnit), 0o644); err != nil {
			return err
		}
		mine, _ := output(10*time.Second, "systemctl", "show", "-p", "MainPID", "--value", api.ServiceName)
		stopStray(before, mine)
		for _, a := range [][]string{{"daemon-reload"}, {"enable", api.ServiceName}, {"restart", api.ServiceName}} {
			if err := run(60*time.Second, "systemctl", a...); err != nil {
				return err
			}
		}
	case "openrc":
		if err := os.WriteFile(openrcPath, []byte(openrcScript), 0o755); err != nil {
			return err
		}
		if err := run(30*time.Second, "rc-update", "add", api.ServiceName, "default"); err != nil {
			return err
		}
		pf, _ := os.ReadFile(openrcPidfile)
		stopStray(before, strings.TrimSpace(string(pf)))
		if err := run(60*time.Second, "rc-service", api.ServiceName, "restart"); err != nil {
			// OpenRC present but not booting this guest (a container): fall back
			// to running the agent ourselves.
			if err2 := restartDetached(); err2 != nil {
				return fmt.Errorf("%v; %v", err, err2)
			}
		}
	default:
		if err := restartDetached(); err != nil {
			return err
		}
	}
	if err := waitForAgent(15 * time.Second); err != nil {
		return err
	}
	if err := waitReplaced(before, 15*time.Second); err != nil {
		return err
	}
	if prev == "" && !legacyMoved {
		return nil // nothing to go back to: the file was in place already
	}
	if err := steps.verify(); err != nil {
		return err
	}
	if legacyMoved {
		lm.finish() // the old agent answered nowhere any more and the new one does: its files go
	}
	return nil
}

// restartService restarts the agent onto the file at the install path, by the init system that runs here (what rollBack uses; install
// does the same steps inline, with the unit and the script written first).
func restartService() error {
	switch guest.DetectInit() {
	case "systemd":
		mine, _ := output(10*time.Second, "systemctl", "show", "-p", "MainPID", "--value", api.ServiceName)
		stopStray(agentPID(), mine)
		_ = run(10*time.Second, "systemctl", "reset-failed", api.ServiceName) // a program that crashed often is out of its start limit
		return run(60*time.Second, "systemctl", "restart", api.ServiceName)
	case "openrc":
		pf, _ := os.ReadFile(openrcPidfile)
		stopStray(agentPID(), strings.TrimSpace(string(pf)))
		if err := run(60*time.Second, "rc-service", api.ServiceName, "restart"); err != nil {
			return restartDetached()
		}
		return nil
	}
	return restartDetached()
}

// agentPID is the process serving now, from the pid file the server writes
// once it listens, or 0 if there is none (or the file is stale).
func agentPID() int {
	b, err := os.ReadFile(filepath.Join(api.RunDir, "agent.pid"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 || !isAgent(pid) || !runsInstalledFile(pid) {
		return 0
	}
	return pid
}

// runsInstalledFile says that pid runs the file we install: pids are reused
// after a reboot, and a pid file can be left in a /run that was not cleared,
// so the name in the command line is not enough to signal a process. The file
// may have been replaced since it started, which shows as " (deleted)".
func runsInstalledFile(pid int) bool {
	exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	return err == nil && strings.TrimSuffix(exe, " (deleted)") == api.InstallPath
}

// stopStray ends the serving agent pid unless the service manager started it
// (mine is the pid it reports for the service, "" or "0" if none).
func stopStray(pid int, mine string) {
	if pid == 0 || mine == strconv.Itoa(pid) {
		return
	}
	stopAgent(pid)
}

// stopAgent asks an agent to stop with SIGTERM and waits for it; one that does
// not leave in time is killed, because it holds the lock that the next agent
// needs. Jobs are separate processes (their own sessions) and keep running,
// and so does the desktop.
func stopAgent(pid int) {
	_ = syscall.Kill(pid, syscall.SIGTERM)
	gone := func(wait time.Duration) bool {
		deadline := time.Now().Add(wait)
		for time.Now().Before(deadline) {
			if syscall.Kill(pid, 0) != nil {
				return true
			}
			if st, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil && strings.Contains(string(st), ") Z ") {
				return true
			}
			time.Sleep(50 * time.Millisecond)
		}
		return false
	}
	if gone(10 * time.Second) {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	gone(5 * time.Second)
}

// waitReplaced waits until the agent that serves is not the one that served
// before the install (0: there was none). An old agent that goes on serving
// is an error here, so that the caller does not take its answers for the new
// agent's.
func waitReplaced(before int, timeout time.Duration) error {
	if before == 0 {
		return nil
	}
	deadline := time.Now().Add(timeout)
	for {
		if now := agentPID(); now != 0 && now != before {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the agent that was running (process %d) is still serving after the install", before)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// restartDetached replaces a directly started agent. The old one is told to
// stop with SIGTERM; jobs are separate processes and keep running.
func restartDetached() error {
	if pid := agentPID(); pid != 0 {
		stopAgent(pid)
	}
	return spawnDetached()
}

// isAgent guards against a stale pid file naming an unrelated process.
func isAgent(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return false
	}
	args := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
	return len(args) >= 2 && strings.HasSuffix(args[0], "wei-agent") && args[1] == "serve"
}

func waitForAgent(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		c, err := net.DialTimeout("unix", socketPath, time.Second)
		if err == nil {
			c.Close()
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("agent did not start listening on %s: %w", socketPath, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// cmdDesktopHelper is for the Windows agent only.
func cmdDesktopHelper() int {
	fmt.Fprintln(os.Stderr, "desktop-helper: only for Windows")
	return 2
}

// cmdInputHelper is for the Windows agent only.
func cmdInputHelper() int {
	fmt.Fprintln(os.Stderr, "input-helper: only for Windows")
	return 2
}

// cmdConPTYHost is for the Windows agent only.
func cmdConPTYHost([]string) int {
	fmt.Fprintln(os.Stderr, "conpty-host: only for Windows")
	return 2
}
