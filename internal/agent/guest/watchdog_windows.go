//go:build windows

package guest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// incusAgentService is the name Incus's install.ps1 gives the service.
const incusAgentService = "Incus-Agent"

func defaultIncusAgentControl() (func(context.Context) error, func() (string, error)) {
	return restartIncusAgent, incusAgentBusy
}

func waitState(ctx context.Context, s *mgr.Service, want svc.State, d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == want {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the service did not reach state %d in %s", want, d)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// restartIncusAgent stops the Incus agent service and starts it again.
func restartIncusAgent(ctx context.Context) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(incusAgentService)
	if err != nil {
		return fmt.Errorf("open the service %s: %w", incusAgentService, err)
	}
	defer s.Close()
	st, err := s.Query()
	if err != nil {
		return err
	}
	if st.State != svc.Stopped {
		if _, err := s.Control(svc.Stop); err != nil {
			return fmt.Errorf("stop %s: %w", incusAgentService, err)
		}
		if err := waitState(ctx, s, svc.Stopped, 40*time.Second); err != nil {
			return err
		}
	}
	if err := s.Start(); err != nil {
		return fmt.Errorf("start %s: %w", incusAgentService, err)
	}
	return waitState(ctx, s, svc.Running, 40*time.Second)
}

// incusAgentBusy names a program that runs through the Incus agent (a child of
// its process) other than ours: restarting the service would cut it.
func incusAgentBusy() (string, error) {
	m, err := mgr.Connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	s, err := m.OpenService(incusAgentService)
	if err != nil {
		return "", err
	}
	defer s.Close()
	st, err := s.Query()
	if err != nil {
		return "", err
	}
	if st.State != svc.Running || st.ProcessId == 0 {
		return "", nil
	}
	self := ""
	if exe, err := os.Executable(); err == nil {
		self = strings.ToLower(filepath.Base(exe))
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	if err := windows.Process32First(snap, &e); err != nil {
		return "", err
	}
	for {
		if e.ParentProcessID == st.ProcessId {
			name := strings.ToLower(windows.UTF16ToString(e.ExeFile[:]))
			if name != self && name != "conhost.exe" && name != "" {
				return fmt.Sprintf("%s, pid %d", name, e.ProcessID), nil
			}
		}
		if err := windows.Process32Next(snap, &e); err != nil {
			break
		}
	}
	return "", nil
}
