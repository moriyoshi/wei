//go:build windows

package guest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The Windows agent has the proxy: it listens on the machine's loopback like the Linux agent (egress_proxy.go) and writes the
// machine's proxy settings (egress_winsettings.go has the logic and says what is written, where, and how it is put back; this
// file is the registry and the few system calls under it). Pure Go, no program is run and no file name comes from anywhere but
// the machine's own registry. UNPROVEN: none of this has run on a Windows yet; every function here is a thin layer over one
// documented call so that the logic on top is tested against a fake (egress_winsettings_test.go).

func init() { extraCapabilities = append(extraCapabilities, api.CapEgress, api.CapEgressListen) }

const egressCanRun = true

func newEgressSettings(stateDir string) egressSettings {
	return newWinEgressSettings(&realWinEgressSys{}, stateDir)
}

// newRootedEgressSettings: the tests that give the agent a directory to write settings under run on Linux; on Windows there is
// no such thing, and the agent then has no settings writer (the proxy runs, and says that programs must be pointed at it).
func newRootedEgressSettings(string) egressSettings { return nil }

// RemoveEgressSettings puts back what the agent wrote for the proxy and forgets the proxy: `wei-agent uninstall` calls it
// after the service is stopped.
func RemoveEgressSettings(stateDir string) error {
	err := newWinEgressSettings(&realWinEgressSys{}, stateDir).Remove()
	if e := os.Remove(filepath.Join(stateDir, "egress.json")); e != nil && !errors.Is(e, os.ErrNotExist) && err == nil {
		err = e
	}
	return err
}

var (
	winhttp                   = windows.NewLazySystemDLL("winhttp.dll")
	procRegSetValueExW        = advapi32.NewProc("RegSetValueExW")
	procRegLoadKeyW           = advapi32.NewProc("RegLoadKeyW")
	procRegUnLoadKeyW         = advapi32.NewProc("RegUnLoadKeyW")
	procWinHTTPSetDefaultConf = winhttp.NewProc("WinHttpSetDefaultProxyConfiguration")
)

// winRegStore is one root key (HKEY_LOCAL_MACHINE, or an open hive) and the paths under it.
type winRegStore struct{ root registry.Key }

func (s winRegStore) Get(key, name string) (regValue, bool, error) {
	k, err := registry.OpenKey(s.root, key, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return regValue{}, false, nil
		}
		return regValue{}, false, err
	}
	defer k.Close()
	buf := make([]byte, 256)
	for {
		n, typ, err := k.GetValue(name, buf)
		switch {
		case err == nil:
			return regValue{Type: typ, Data: append([]byte(nil), buf[:n]...)}, true, nil
		case errors.Is(err, registry.ErrNotExist):
			return regValue{}, false, nil
		case errors.Is(err, registry.ErrShortBuffer):
			buf = make([]byte, n+64)
		default:
			return regValue{}, false, err
		}
	}
}

func (s winRegStore) Set(key, name string, v regValue) error {
	k, _, err := registry.CreateKey(s.root, key, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	pname, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	var p *byte
	if len(v.Data) > 0 {
		p = &v.Data[0]
	}
	r, _, _ := procRegSetValueExW.Call(uintptr(k), uintptr(unsafe.Pointer(pname)), 0, uintptr(v.Type), uintptr(unsafe.Pointer(p)), uintptr(len(v.Data)))
	if r != 0 {
		return fmt.Errorf("RegSetValueEx: %w", syscall.Errno(r))
	}
	return nil
}

func (s winRegStore) Delete(key, name string) error {
	k, err := registry.OpenKey(s.root, key, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

const profileListKey = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList`

type realWinEgressSys struct {
	mu sync.Mutex // one hive is loaded at a time
}

func (r *realWinEgressSys) Machine() regStore { return winRegStore{registry.LOCAL_MACHINE} }

// Profiles: the loaded hives of HKEY_USERS (".DEFAULT" is what services of SYSTEM use as their user's; "_Classes" are the
// file associations, not ours), the profiles that the machine lists and that belong to people (a local, a domain or a cloud
// account), whether their hive is loaded or not, and the Default profile.
func (r *realWinEgressSys) Profiles() ([]string, error) {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if !seen[strings.ToLower(id)] {
			seen[strings.ToLower(id)] = true
			ids = append(ids, id)
		}
	}
	if k, err := registry.OpenKey(registry.USERS, "", registry.ENUMERATE_SUB_KEYS); err == nil {
		names, _ := k.ReadSubKeyNames(-1)
		k.Close()
		for _, n := range names {
			if strings.HasSuffix(n, "_Classes") || strings.EqualFold(n, ".DEFAULT") || strings.HasPrefix(n, "wei-egress-") {
				continue
			}
			add(n)
		}
	}
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, profileListKey, registry.ENUMERATE_SUB_KEYS); err == nil {
		names, _ := k.ReadSubKeyNames(-1)
		k.Close()
		for _, n := range names {
			if strings.HasPrefix(n, "S-1-5-21-") || strings.HasPrefix(n, "S-1-12-1-") {
				add(n)
			}
		}
	}
	sort.Strings(ids)
	out := []string{".DEFAULT"}
	out = append(out, ids...)
	if _, err := r.hiveFile("Default"); err == nil {
		out = append(out, "Default")
	}
	return out, nil
}

// hiveFile is the NTUSER.DAT of a profile, from the machine's own list of profiles.
func (r *realWinEgressSys) hiveFile(id string) (string, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, profileListKey, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	var dir string
	if id == "Default" {
		dir, _, err = k.GetStringValue("Default")
	} else {
		sub, e := registry.OpenKey(k, id, registry.QUERY_VALUE)
		if e != nil {
			return "", errNoProfile
		}
		defer sub.Close()
		dir, _, err = sub.GetStringValue("ProfileImagePath")
	}
	if err != nil || dir == "" {
		return "", errNoProfile
	}
	if d, err := registry.ExpandString(dir); err == nil {
		dir = d
	}
	f := filepath.Join(dir, "NTUSER.DAT")
	if st, err := os.Stat(f); err != nil || st.IsDir() {
		return "", errNoProfile
	}
	return f, nil
}

const hiveAccess = registry.QUERY_VALUE | registry.SET_VALUE | registry.CREATE_SUB_KEY | registry.ENUMERATE_SUB_KEYS

func (r *realWinEgressSys) WithUser(id string, fn func(regStore) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Loaded: the person is signed in (or the hive is SYSTEM's).
	if k, err := registry.OpenKey(registry.USERS, id, hiveAccess); err == nil {
		defer k.Close()
		return fn(winRegStore{k})
	}
	if id == ".DEFAULT" {
		return errNoProfile
	}
	file, err := r.hiveFile(id)
	if err != nil {
		return err
	}
	if err := setPrivileges(true, "SeBackupPrivilege", "SeRestorePrivilege"); err != nil {
		return err
	}
	defer setPrivileges(false, "SeBackupPrivilege", "SeRestorePrivilege")
	name := "wei-egress-" + strings.NewReplacer(`\`, "_", "/", "_").Replace(id)
	pname, _ := syscall.UTF16PtrFromString(name)
	pfile, err := syscall.UTF16PtrFromString(file)
	if err != nil {
		return err
	}
	if rc, _, _ := procRegLoadKeyW.Call(uintptr(registry.USERS), uintptr(unsafe.Pointer(pname)), uintptr(unsafe.Pointer(pfile))); rc != 0 {
		return fmt.Errorf("load %s: %w", file, syscall.Errno(rc))
	}
	k, err := registry.OpenKey(registry.USERS, name, hiveAccess)
	if err == nil {
		err = fn(winRegStore{k})
		k.Close()
	}
	// The hive stays loaded while a handle is open somewhere; the unload is tried a few times.
	var rc uintptr
	for i := 0; i < 10; i++ {
		if rc, _, _ = procRegUnLoadKeyW.Call(uintptr(registry.USERS), uintptr(unsafe.Pointer(pname))); rc == 0 {
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.Join(err, fmt.Errorf("unload %s: %w", name, syscall.Errno(rc)))
}

func setPrivileges(enable bool, names ...string) error {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok); err != nil {
		return err
	}
	defer tok.Close()
	for _, n := range names {
		var luid windows.LUID
		pn, _ := syscall.UTF16PtrFromString(n)
		if err := windows.LookupPrivilegeValue(nil, pn, &luid); err != nil {
			return err
		}
		tp := windows.Tokenprivileges{PrivilegeCount: 1}
		tp.Privileges[0].Luid = luid
		if enable {
			tp.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
		}
		if err := windows.AdjustTokenPrivileges(tok, false, &tp, 0, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// SetWinHTTP is WinHttpSetDefaultProxyConfiguration with a named proxy, which writes the machine's WinHttpSettings.
func (r *realWinEgressSys) SetWinHTTP(server, bypass string) error {
	ps, err := syscall.UTF16PtrFromString(server)
	if err != nil {
		return err
	}
	pb, err := syscall.UTF16PtrFromString(bypass)
	if err != nil {
		return err
	}
	info := struct {
		AccessType uint32 // WINHTTP_ACCESS_TYPE_NAMED_PROXY
		Proxy      *uint16
		Bypass     *uint16
	}{3, ps, pb}
	ok, _, e := procWinHTTPSetDefaultConf.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		return fmt.Errorf("WinHttpSetDefaultProxyConfiguration: %w", e)
	}
	return nil
}

// EnvironmentChanged broadcasts WM_SETTINGCHANGE "Environment". The agent is a service in session 0, so only windows of that
// session hear it; programs started later by a signed-in user's shell get the new environment at the user's next sign-in, or
// when the shell restarts (the limit is in docs/egress.md).
func (r *realWinEgressSys) EnvironmentChanged() {
	const hwndBroadcast, wmSettingChange, smtoAbortIfHung = 0xffff, 0x001A, 0x0002
	p, _ := syscall.UTF16PtrFromString("Environment")
	var res uintptr
	_, _, _ = procSendMessageTimeoutW.Call(hwndBroadcast, wmSettingChange, 0, uintptr(unsafe.Pointer(p)), smtoAbortIfHung, 3000, uintptr(unsafe.Pointer(&res)))
}
