//go:build windows

package guest

import (
	"context"
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The system side of the console's automatic sign-in (decisions: signin.go).
//
// What Windows reads at boot: Winlogon's AutoAdminLogon (1), DefaultUserName and DefaultDomainName in the
// registry, and the password from the LSA secret DefaultPassword, which only SYSTEM can read. The password is
// never written to the registry: a DefaultPassword value there is readable by every user, so one that is
// found is deleted.
//
// UNPROVEN until the real-machine run is written up in the journal.

const winlogonKey = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon`

var (
	procLogonUser            = advapi32.NewProc("LogonUserW")
	procLsaOpenPolicy        = advapi32.NewProc("LsaOpenPolicy")
	procLsaStorePrivateData  = advapi32.NewProc("LsaStorePrivateData")
	procLsaClose             = advapi32.NewProc("LsaClose")
	procLsaNtStatusToWinErr  = advapi32.NewProc("LsaNtStatusToWinError")
	procNetUserSetInfo       = netapi32.NewProc("NetUserSetInfo")
	policyCreateSecret       = uint32(0x00000020)
	statusObjectNameNotFound = uintptr(0xC0000034)
)

const (
	logon32LogonInteractive = 2
	logon32LogonNetwork     = 3
	logon32ProviderDefault  = 0
)

type winSignIn struct{ s *Server }

func (s *Server) putSignIn(ctx context.Context, req api.SignInRequest) (*api.SignInStatus, error) {
	s.userMu.Lock()
	defer s.userMu.Unlock()
	if req.Enable {
		if _, err := lookupUserSID(req.Name); err != nil {
			return nil, badf("name: the account %s does not exist", req.Name)
		}
	}
	return applySignIn(ctx, winSignIn{s}, req)
}

// PasswordIs asks Windows to log the account on with pw. The answers that come after the password was
// checked (a restriction, a disabled account, a password that must change) count as "yes": the password is
// right and something else is not.
func (winSignIn) PasswordIs(name, pw string) (bool, error) {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return false, err
	}
	d, _ := windows.UTF16PtrFromString(".")
	p, err := windows.UTF16PtrFromString(pw)
	if err != nil {
		return false, err
	}
	for _, lt := range []uintptr{logon32LogonNetwork, logon32LogonInteractive} {
		var tok windows.Handle
		r, _, e := procLogonUser.Call(uintptr(unsafe.Pointer(n)), uintptr(unsafe.Pointer(d)), uintptr(unsafe.Pointer(p)),
			lt, logon32ProviderDefault, uintptr(unsafe.Pointer(&tok)))
		if r != 0 {
			windows.CloseHandle(tok)
			return true, nil
		}
		errno, _ := e.(windows.Errno)
		switch uint32(errno) {
		case 1326: // ERROR_LOGON_FAILURE: user name or password wrong
			return false, nil
		case 1385: // ERROR_LOGON_TYPE_NOT_GRANTED: try the other type
			continue
		case 1327, 1328, 1329, 1330, 1331, 1907: // restriction, hours, workstation, expired, disabled, must change
			return true, nil
		}
		return false, fmt.Errorf("could not check the account's password: LogonUser: %v", e)
	}
	return false, errors.New("could not check the account's password: no logon type is allowed for the account")
}

type userInfo1003 struct{ Password *uint16 }

func (winSignIn) SetPassword(name, pw string) error {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(pw)
	if err != nil {
		return err
	}
	ui := userInfo1003{Password: p}
	var parm uint32
	r, _, _ := procNetUserSetInfo.Call(0, uintptr(unsafe.Pointer(n)), 1003, uintptr(unsafe.Pointer(&ui)), uintptr(unsafe.Pointer(&parm)))
	switch r {
	case 0:
		return nil
	case 2245: // NERR_PasswordTooShort: the password policy says no
		return errors.New("Windows' password policy refused the password (NetUserSetInfo: error 2245)")
	}
	return fmt.Errorf("NetUserSetInfo: error %d", r)
}

func (winSignIn) Enable(name, pw string) error {
	if err := storeDefaultPassword(&pw); err != nil {
		return err
	}
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, winlogonKey, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open Winlogon's settings: %w", err)
	}
	defer k.Close()
	// A clear-text password left by an image would be read first and would be wrong.
	if err := k.DeleteValue("DefaultPassword"); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return fmt.Errorf("remove the clear-text DefaultPassword value: %w", err)
	}
	_ = k.DeleteValue("AutoLogonCount")
	domain, err := windows.ComputerName()
	if err != nil {
		domain = "."
	}
	for _, v := range [][2]string{{"DefaultUserName", name}, {"DefaultDomainName", domain}, {"AutoAdminLogon", "1"}} {
		if err := k.SetStringValue(v[0], v[1]); err != nil {
			return fmt.Errorf("set %s: %w", v[0], err)
		}
	}
	return nil
}

func (winSignIn) Disable() error {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, winlogonKey, registry.SET_VALUE)
	if err == nil {
		defer k.Close()
		if err := k.SetStringValue("AutoAdminLogon", "0"); err != nil {
			return fmt.Errorf("set AutoAdminLogon: %w", err)
		}
		_ = k.DeleteValue("DefaultPassword")
	}
	return storeDefaultPassword(nil)
}

// storeDefaultPassword keeps pw as the LSA secret DefaultPassword; nil deletes it.
func storeDefaultPassword(pw *string) error {
	oa := windows.OBJECT_ATTRIBUTES{}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var h windows.Handle
	r, _, _ := procLsaOpenPolicy.Call(0, uintptr(unsafe.Pointer(&oa)), uintptr(policyCreateSecret), uintptr(unsafe.Pointer(&h)))
	if r != 0 {
		return lsaError("LsaOpenPolicy", r)
	}
	defer procLsaClose.Call(uintptr(h))
	key, err := windows.NewNTUnicodeString("DefaultPassword")
	if err != nil {
		return err
	}
	var data *windows.NTUnicodeString
	if pw != nil {
		if data, err = windows.NewNTUnicodeString(*pw); err != nil {
			return err
		}
	}
	r, _, _ = procLsaStorePrivateData.Call(uintptr(h), uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(data)))
	if r == statusObjectNameNotFound && pw == nil {
		return nil // nothing to delete
	}
	if r != 0 {
		return lsaError("LsaStorePrivateData", r)
	}
	return nil
}

func lsaError(what string, status uintptr) error {
	w, _, _ := procLsaNtStatusToWinErr.Call(status)
	return fmt.Errorf("%s: status %#x (Windows error %d)", what, uint32(status), uint32(w))
}

// Initial: the agent made the account with a random password it forgot, and has not set another since.
func (w winSignIn) Initial(name string) bool {
	return contains(w.s.readAdminState().RandomPassword, name)
}

func (w winSignIn) MarkSet(name string) {
	st := w.s.readAdminState()
	if contains(st.RandomPassword, name) {
		st.RandomPassword = remove(st.RandomPassword, name)
		w.s.writeAdminState(st)
	}
}

func (w winSignIn) Forget(name string) error {
	pw, err := randomPassword()
	if err != nil {
		return err
	}
	if err := w.SetPassword(name, pw); err != nil {
		return err
	}
	st := w.s.readAdminState()
	if !contains(st.RandomPassword, name) {
		st.RandomPassword = append(st.RandomPassword, name)
		w.s.writeAdminState(st)
	}
	return nil
}
