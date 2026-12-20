package incustest

import (
	"errors"
	"strings"

	"github.com/lxc/incus/v7/shared/api"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// The Incus agent of a Windows guest, as the real one behaved on Windows
// Server 2025 with virtio-win 0.1.285 (JOURNAL.md 2026-12-17): it stops
// accepting connections after some of them (a lost wake-up in the socket
// driver) and stays deaf until the VM restarts or its service is restarted.
// Every call through which Incus talks to the guest agent is such a
// connection: exec, the file calls, and the reads of an instance's state
// (the full list and a full single read).
//
// It is off until a test asks for it (StallWindowsAgentAfter): a daemon that
// asks a running Windows machine anything beyond one long session runs into it.

type winStall struct {
	after    int            // contacts per boot before the agent goes deaf (0: never)
	contacts map[string]int // per instance, since its last boot or agent restart
	boot     map[string]int // the boot the count belongs to
	deaf     map[string]bool
	total    map[string]int // all contacts, for assertions
}

// ErrWindowsAgentDeaf is what exec and file calls return while the agent is deaf.
//
//nolint:staticcheck // ST1005: the text is what the real Incus says, verbatim
var ErrWindowsAgentDeaf = errors.New("Error: dial vsock vm(3876420597):8443: connect: connection timed out")

// StallWindowsAgentAfter makes the Incus agent of every running Windows VM go
// deaf after n contacts since its boot (0 turns it off).
func (f *Fake) StallWindowsAgentAfter(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.winStall = winStall{after: n, contacts: map[string]int{}, boot: map[string]int{}, deaf: map[string]bool{}, total: map[string]int{}}
}

// RestartIncusAgentOf makes a deaf Incus agent answer again, as restarting its
// service does.
func (f *Fake) RestartIncusAgentOf(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.winStall.deaf != nil {
		f.winStall.deaf[name] = false
		f.winStall.contacts[name] = 0
	}
}

// WindowsAgentContacts returns how many times Incus talked to the guest agent
// of a Windows VM (all boots).
func (f *Fake) WindowsAgentContacts(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.winStall.total[name]
}

// WindowsAgentDeaf reports whether the agent of the VM is deaf now.
func (f *Fake) WindowsAgentDeaf(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.winStall.deaf[name]
}

func (f *Fake) isRunningWindowsVM(fi *finst) bool {
	return fi != nil && fi.inst.StatusCode == api.Running && fi.inst.Type == string(api.InstanceTypeVM) &&
		(agentapi.GuestOSOfConfig(fi.inst.Config) == agentapi.OSWindows || agentapi.GuestOSOfConfig(fi.inst.ExpandedConfig) == agentapi.OSWindows)
}

// windowsContactLocked counts a call as a contact with the guest agent of the
// Windows VM(s) it concerns and fails it if that agent is deaf.
func (f *Fake) windowsContactLocked(method, name string) error {
	st := &f.winStall
	if st.after <= 0 {
		return nil
	}
	var names []string
	switch method {
	case "ListInstances":
		for n, fi := range f.insts {
			if f.isRunningWindowsVM(fi) {
				names = append(names, n)
			}
		}
	case "Metrics":
		// Incus asks the agent of every running VM for its figures, unless
		// security.agent.metrics is off for it.
		for n, fi := range f.insts {
			if f.isRunningWindowsVM(fi) && !strings.EqualFold(fi.inst.Config["security.agent.metrics"], "false") {
				names = append(names, n)
			}
		}
	case "Exec", "WriteFile", "ReadFile", "GetInstance":
		if f.isRunningWindowsVM(f.insts[name]) {
			names = []string{name}
		}
	}
	var deafErr error
	for _, n := range names {
		fi := f.insts[n]
		if st.boot[n] != fi.boots { // a new boot: the agent answers again
			st.boot[n], st.contacts[n], st.deaf[n] = fi.boots, 0, false
		}
		st.total[n]++
		if st.deaf[n] {
			if strings.HasPrefix(method, "Exec") || strings.HasSuffix(method, "File") {
				deafErr = ErrWindowsAgentDeaf
			}
			continue
		}
		st.contacts[n]++
		if st.contacts[n] > st.after {
			st.deaf[n] = true
			if strings.HasPrefix(method, "Exec") || strings.HasSuffix(method, "File") {
				deafErr = ErrWindowsAgentDeaf
			}
		}
	}
	return deafErr
}
