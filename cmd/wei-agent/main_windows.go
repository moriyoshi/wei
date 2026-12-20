//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
)

// The Windows agent: a service of LocalSystem that answers on a local
// endpoint only SYSTEM and Administrators can open (see guest.Server.Serve).
//
// UNPROVEN: written from the documentation, built and vetted for Windows but
// not run on one yet.

const socketPath = api.WindowsSocketPath

func cmdDesktop([]string) int {
	fmt.Fprintln(os.Stderr, "desktop: Windows machines have the console as their desktop; applications and windows are not built yet")
	return 2
}

func newLogger() (*log.Logger, io.Closer) {
	_ = os.MkdirAll(api.WindowsStateDir, 0o700)
	p := filepath.Join(api.WindowsStateDir, "agent.log")
	if st, err := os.Stat(p); err == nil && st.Size() > 1<<20 {
		_ = os.Truncate(p, 0)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return log.New(os.Stderr, "wei-agent: ", log.LstdFlags), io.NopCloser(nil)
	}
	return log.New(f, "wei-agent: ", log.LstdFlags), f
}

func cmdServe() int {
	isSvc, _ := svc.IsWindowsService()
	if isSvc {
		lg, c := newLogger()
		defer c.Close()
		if err := svc.Run(api.ServiceName, &service{log: lg}); err != nil {
			lg.Println("service:", err)
			return 1
		}
		return 0
	}
	// Run from a console or by a person: the same server, stopped with Ctrl-C.
	logger := log.New(os.Stderr, "wei-agent: ", log.LstdFlags)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveUntil(ctx, logger)
}

func serveUntil(ctx context.Context, logger *log.Logger) int {
	removeOld(api.WindowsInstallPath)
	s, err := guest.NewServer(guest.Options{WatchNetwork: true, Log: logger})
	if err != nil {
		logger.Println(err)
		return 1
	}
	startNetUpdate(ctx, logger.Printf) // netupdate.go
	if err := s.Serve(ctx); err != nil {
		if errors.Is(err, guest.ErrAlreadyRunning) {
			logger.Println(err)
			return 0
		}
		logger.Println(err)
		return 1
	}
	return 0
}

// service is the agent as the service control manager sees it.
type service struct{ log *log.Logger }

func (h *service) Execute(args []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- serveUntil(ctx, h.log) }()
	status <- svc.Status{State: svc.Running, Accepts: accepted}
	for {
		select {
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: 15000}
				cancel()
				select {
				case <-done:
				case <-time.After(10 * time.Second):
				}
				return false, 0
			}
		case code := <-done:
			// The server ended by itself: tell the manager it failed, so that its
			// recovery actions restart it.
			return true, uint32(code)
		}
	}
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
	deadline := time.Now().Add(20 * time.Second)
	wait := 50 * time.Millisecond
	for {
		c, err := dial()
		if err == nil {
			return c, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("agent did not start: %w", err)
		}
		time.Sleep(wait)
		wait = min(wait*2, 500*time.Millisecond)
	}
}

// startAgent starts the service. Without one (the agent was only copied
// here) it runs the installed file detached.
func startAgent() error {
	m, err := mgr.Connect()
	if err == nil {
		defer m.Disconnect()
		if s, err := m.OpenService(api.ServiceName); err == nil {
			defer s.Close()
			err := s.Start()
			if err == nil || errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
				return nil
			}
			return err
		}
	}
	exe := api.WindowsInstallPath
	if _, err := os.Stat(exe); err != nil {
		exe, _ = os.Executable()
	}
	cmd := exec.Command(exe, "serve")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP, HideWindow: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// ---- install and uninstall ----

func cmdInstall() int {
	if err := install(); err != nil {
		fmt.Fprintln(os.Stderr, "install:", err)
		return installExit(err)
	}
	return 0
}

func install() (err error) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("must run as Administrator or LocalSystem")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// An agent of the name before wei is moved to this one in the same swap (migrate_win.go).
	wm := &winMover{sys: realWinSys{}}
	legacyMoved := false
	if !strings.EqualFold(self, api.WindowsInstallPath) && wm.present() {
		if err := wm.begin(); err != nil {
			_ = wm.undo()
			return err
		}
		legacyMoved = true
	}
	removeOld(api.WindowsInstallPath)
	if err := os.MkdirAll(api.WindowsStateDir, 0o700); err != nil {
		return err
	}
	// The previous file is kept (rollback.go) and put back when the new program does not answer: the service runs as LocalSystem
	// and this runs in it too, so the guest does it by itself.
	var prev string
	if self != api.WindowsInstallPath {
		if prev, err = keepPrevious(api.WindowsInstallPath); err != nil {
			return err
		}
	}
	steps := swapSteps{installPath: api.WindowsInstallPath, socket: socketPath, wait: healthWait, hold: healthHold,
		stop:    func() { stopServiceByName(30 * time.Second) },
		restart: configureService}
	if legacyMoved {
		steps.undo, steps.undoInstallPath, steps.undoSocket = wm.undo, api.LegacyWindowsInstallPath, legacyWindowsSocket
	}
	defer func() {
		if err != nil && (prev != "" || legacyMoved) {
			err = steps.rollBack(prev, err)
		}
	}()
	if _, err := placeExe(self, api.WindowsInstallPath, int(time.Now().Unix())); err != nil {
		return err
	}
	if err := configureService(); err != nil {
		return err
	}
	if err := waitForAgent(60 * time.Second); err != nil {
		return err
	}
	if prev == "" && !legacyMoved {
		return nil
	}
	if err := steps.verify(); err != nil {
		return err
	}
	if legacyMoved {
		wm.finish()
	}
	return nil
}

// legacyWindowsSocket is where the old agent listened.
const legacyWindowsSocket = api.LegacyWindowsStateDir + `ungent.sock`

// stopServiceByName stops the agent's service so that its file can be replaced.
func stopServiceByName(wait time.Duration) {
	m, err := mgr.Connect()
	if err != nil {
		return
	}
	defer m.Disconnect()
	if s, err := m.OpenService(api.ServiceName); err == nil {
		defer s.Close()
		_ = stopService(s, wait)
	}
}

// configureService creates or updates the service and (re)starts it.
func configureService() error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("service manager: %w", err)
	}
	defer m.Disconnect()
	cfg := mgr.Config{
		StartType:   mgr.StartAutomatic,
		DisplayName: "wei guest agent",
		Description: "Runs the commands, files, network settings and terminals that wei asks of this machine.",
	}
	s, err := m.OpenService(api.ServiceName)
	if err != nil {
		s, err = m.CreateService(api.ServiceName, api.WindowsInstallPath, cfg, "serve")
		if err != nil {
			return fmt.Errorf("create the service: %w", err)
		}
	} else {
		old, err := s.Config()
		if err != nil {
			s.Close()
			return err
		}
		old.StartType, old.DisplayName, old.Description = cfg.StartType, cfg.DisplayName, cfg.Description
		old.BinaryPathName = windows.ComposeCommandLine([]string{api.WindowsInstallPath, "serve"})
		if err := s.UpdateConfig(old); err != nil {
			s.Close()
			return fmt.Errorf("update the service: %w", err)
		}
	}
	defer s.Close()
	_ = s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 2 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
	}, 86400)
	if err := stopService(s, 30*time.Second); err != nil {
		return err
	}
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return fmt.Errorf("start the service: %w", err)
	}
	return nil
}

// stopService stops a running service and waits for it. Jobs are separate
// processes of their own and keep running.
func stopService(s *mgr.Service, wait time.Duration) error {
	st, err := s.Query()
	if err != nil {
		return err
	}
	if st.State == svc.Stopped {
		return nil
	}
	if st.State != svc.StopPending {
		if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return fmt.Errorf("stop the service: %w", err)
		}
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		st, err := s.Query()
		if err != nil || st.State == svc.Stopped {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("the service did not stop in time")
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
		time.Sleep(200 * time.Millisecond)
	}
}

// cmdUninstall stops and deletes the service and removes the installed files.
// The state folder (jobs and their output) stays unless --purge is given.
// Jobs that are running are left running.
func cmdUninstall(args []string) int {
	purge := false
	for _, a := range args {
		if a == "--purge" {
			purge = true
		} else {
			fmt.Fprintf(os.Stderr, "uninstall: unknown argument %q\n", a)
			return 2
		}
	}
	if err := uninstall(purge); err != nil {
		fmt.Fprintln(os.Stderr, "uninstall:", err)
		return 1
	}
	return 0
}

func uninstall(purge bool) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("must run as Administrator or LocalSystem")
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("service manager: %w", err)
	}
	defer m.Disconnect()
	if s, err := m.OpenService(api.ServiceName); err == nil {
		if err := stopService(s, 30*time.Second); err != nil {
			s.Close()
			return err
		}
		err := s.Delete()
		s.Close()
		if err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
			return fmt.Errorf("delete the service: %w", err)
		}
	}
	var errs []string
	// Our own file may be this very process: move it aside and have Windows
	// delete it at the next start.
	if self, err := os.Executable(); err == nil && strings.EqualFold(filepath.Dir(self), api.WindowsInstallDir) {
		aside := self + oldMarker + "uninstall"
		if os.Rename(self, aside) == nil {
			p, _ := windows.UTF16PtrFromString(aside)
			_ = windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
		}
	}
	if err := os.RemoveAll(api.WindowsInstallDir); err != nil {
		errs = append(errs, err.Error())
	}
	if purge {
		if err := os.RemoveAll(api.WindowsStateDir); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("some files stay until the next restart: %s", strings.Join(errs, "; "))
	}
	return nil
}

// cmdDesktopHelper answers the service on standard input and output, in the
// session of the signed-in user that the service started it in.
func cmdDesktopHelper() int { return guest.DesktopHelperMain(os.Stdin, os.Stdout) }

// cmdInputHelper moves the console's pointer as SYSTEM in the console session, for the service (guest/windesk_pointer.go).
func cmdInputHelper() int { return guest.InputHelperMain(os.Stdin, os.Stdout) }

func cmdConPTYHost(args []string) int { return guest.ConPTYHostMain(args, os.Stdin, os.Stdout) }
