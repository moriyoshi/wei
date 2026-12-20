//go:build windows

package guest

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Running something as the machine's user without a password.
//
// The agent is a service of LocalSystem and has no password for anyone. It
// gets a token for the user in one of two ways, tried in this order:
//
//  1. The user is signed in (a console or remote session): the session's own
//     token, WTSQueryUserToken. That is the user as they are signed in: with
//     their desktop's environment. For an administrator with UAC on that is
//     the filtered token, so it is swapped for the elevated one (its linked
//     token), see elevatedToken.
//  2. Nobody is signed in: an S4U logon (LsaLogonUser, MSV1_0_S4U_LOGON). It
//     needs SeTcbPrivilege, which LocalSystem has, and gives a token with no
//     network credentials.
//
// Either way the user's token is the elevated one: an administrator gets the
// full token whether or not somebody is signed in (an S4U logon of an
// administrator is elevated by itself). "Not privileged" (`privileged: false`)
// means the machine's user, not SYSTEM; it never meant a filtered token that
// appears only once someone has signed in on the console.
//
// If neither works, the job is refused with the reason; the agent never asks
// for, stores or invents a password to run anything.
//
// UNPROVEN: written from the documentation, not run on a Windows yet.

// winIdentity is a user a process can run as.
type winIdentity struct {
	Name    string
	Token   windows.Token // a primary token
	Env     []string
	Profile string
	Via     string // "session" or "s4u"
	closers []func()
}

func (id *winIdentity) Close() {
	for i := len(id.closers) - 1; i >= 0; i-- {
		id.closers[i]()
	}
	id.closers = nil
	if id.Token != 0 {
		id.Token.Close()
		id.Token = 0
	}
}

// lookupUserSID finds a local or domain account by name, and refuses
// anything that isn't a user (a group, an alias, a well-known SID).
func lookupUserSID(name string) (*windows.SID, error) {
	sid, _, typ, err := windows.LookupSID("", name)
	if err != nil {
		return nil, err
	}
	if typ != windows.SidTypeUser {
		return nil, fmt.Errorf("%q is not a user account", name)
	}
	return sid, nil
}

// openIdentity returns what is needed to start a process as name.
func openIdentity(name string) (*winIdentity, error) {
	sid, err := lookupUserSID(name)
	if err != nil {
		return nil, fmt.Errorf("user %q: %w", name, err)
	}
	id := &winIdentity{Name: name}
	tok, serr := sessionToken(sid)
	id.Via = "session"
	if serr != nil {
		var s4uErr error
		tok, s4uErr = s4uToken(name)
		id.Via = "s4u"
		if s4uErr != nil {
			return nil, fmt.Errorf("can't run as %s without a password: %s is not signed in (%v) and a password-less logon failed (%v)", name, name, serr, s4uErr)
		}
		// A profile has to exist and be loaded for HKCU, %APPDATA% and the
		// like; best effort.
		if unload, err := loadProfile(tok, name); err == nil {
			id.closers = append(id.closers, unload)
		}
	}
	if id.Via == "session" {
		etok, err := elevatedToken(tok)
		if err != nil {
			tok.Close()
			return nil, fmt.Errorf("user %q: %w", name, err)
		}
		tok = etok
	}
	id.Token = tok
	var blk *uint16
	if err := windows.CreateEnvironmentBlock(&blk, tok, false); err == nil {
		id.Env = envFromBlock(blk)
		windows.DestroyEnvironmentBlock(blk)
	} else {
		id.Env = nil
	}
	if p, err := tok.GetUserProfileDirectory(); err == nil {
		id.Profile = p
	}
	return id, nil
}

func envFromBlock(blk *uint16) []string {
	var out []string
	for p := unsafe.Pointer(blk); ; {
		s := windows.UTF16PtrToString((*uint16)(p))
		if s == "" {
			return out
		}
		out = append(out, s)
		p = unsafe.Add(p, (len(utf16Of(s))+1)*2)
	}
}

func utf16Of(s string) []uint16 { u, _ := windows.UTF16FromString(s); return u[:len(u)-1] }

// elevatedToken returns the token to run an administrator as: the linked (full)
// token when the session's token is the filtered one of UAC, else the token
// itself. It closes tok when it returns another one.
func elevatedToken(tok windows.Token) (windows.Token, error) {
	var et uint32
	var n uint32
	if err := windows.GetTokenInformation(tok, windows.TokenElevationType, (*byte)(unsafe.Pointer(&et)), 4, &n); err != nil {
		return 0, fmt.Errorf("token elevation type: %w", err)
	}
	if !needsLinkedToken(et) {
		return tok, nil
	}
	linked, err := tok.GetLinkedToken()
	if err != nil {
		return 0, fmt.Errorf("the elevated token of the signed-in session: %w", err)
	}
	defer linked.Close()
	var primary windows.Token
	if err := windows.DuplicateTokenEx(linked, windows.TOKEN_ALL_ACCESS, nil, windows.SecurityImpersonation, windows.TokenPrimary, &primary); err != nil {
		return 0, fmt.Errorf("DuplicateTokenEx: %w", err)
	}
	tok.Close()
	return primary, nil
}

// sessionToken returns a primary token of the signed-in session of the user.
func sessionToken(want *windows.SID) (windows.Token, error) {
	var infos *windows.WTS_SESSION_INFO
	var n uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &infos, &n); err != nil {
		return 0, fmt.Errorf("listing sessions: %w", err)
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(infos)))
	list := unsafe.Slice(infos, n)
	for _, s := range list {
		if s.State != windows.WTSActive && s.State != windows.WTSDisconnected {
			continue
		}
		var t windows.Token
		if err := windows.WTSQueryUserToken(s.SessionID, &t); err != nil {
			continue
		}
		u, err := t.GetTokenUser()
		if err == nil && u.User.Sid.Equals(want) {
			return t, nil
		}
		t.Close()
	}
	return 0, errors.New("no session of the user")
}

// ---- S4U ----

var (
	secur32                = windows.NewLazySystemDLL("secur32.dll")
	advapi32               = windows.NewLazySystemDLL("advapi32.dll")
	userenv                = windows.NewLazySystemDLL("userenv.dll")
	procLsaRegisterLogon   = secur32.NewProc("LsaRegisterLogonProcess")
	procLsaDeregister      = secur32.NewProc("LsaDeregisterLogonProcess")
	procLsaLookupAuthPkg   = secur32.NewProc("LsaLookupAuthenticationPackage")
	procLsaLogonUser       = secur32.NewProc("LsaLogonUser")
	procLsaFreeReturn      = secur32.NewProc("LsaFreeReturnBuffer")
	procAllocateLUID       = advapi32.NewProc("AllocateLocallyUniqueId")
	procLoadUserProfile    = userenv.NewProc("LoadUserProfileW")
	procUnloadUserProfile  = userenv.NewProc("UnloadUserProfile")
	msv1_0PackageName      = "MICROSOFT_AUTHENTICATION_PACKAGE_V1_0"
	lsaOriginName          = "wei-agent"
	logonProcessName       = "Wei"
	logonTypeBatch         = uint32(4)
	logonTypeNetwork       = uint32(3)
	securityLogonMaxSource = 8
)

type lsaString struct {
	Length, MaximumLength uint16
	Buffer                *byte
}

func newLsaString(s string) (*lsaString, []byte) {
	b := append([]byte(s), 0)
	return &lsaString{Length: uint16(len(s)), MaximumLength: uint16(len(b)), Buffer: &b[0]}, b
}

type tokenSource struct {
	SourceName       [8]byte
	SourceIdentifier windows.LUID
}

// s4uToken logs name on without a password and returns a primary token.
func s4uToken(name string) (windows.Token, error) {
	domain, user := ".", name
	if d, u, ok := strings.Cut(name, `\`); ok {
		domain, user = d, u
	}
	proc, pb := newLsaString(logonProcessName)
	var lsa windows.Handle
	var mode uint32
	if r, _, _ := procLsaRegisterLogon.Call(uintptr(unsafe.Pointer(proc)), uintptr(unsafe.Pointer(&lsa)), uintptr(unsafe.Pointer(&mode))); r != 0 {
		return 0, fmt.Errorf("LsaRegisterLogonProcess (needs SeTcbPrivilege): status %#x", r)
	}
	_ = pb
	defer procLsaDeregister.Call(uintptr(lsa))

	pkgName, pkb := newLsaString(msv1_0PackageName)
	var pkg uint32
	if r, _, _ := procLsaLookupAuthPkg.Call(uintptr(lsa), uintptr(unsafe.Pointer(pkgName)), uintptr(unsafe.Pointer(&pkg))); r != 0 {
		return 0, fmt.Errorf("LsaLookupAuthenticationPackage: status %#x", r)
	}
	_ = pkb

	req := s4uLogonBuffer(user, domain)

	var src tokenSource
	copy(src.SourceName[:], "incusprv")
	procAllocateLUID.Call(uintptr(unsafe.Pointer(&src.SourceIdentifier)))
	origin, ob := newLsaString(lsaOriginName)
	_ = ob

	var (
		profile    uintptr
		profileLen uint32
		logonID    windows.LUID
		token      windows.Handle
		quotas     [64]byte
		subStatus  int32
	)
	// Batch first (it makes a token like a scheduled task's); an account that
	// isn't allowed to log on as a batch job (a plain user, not an
	// administrator) gets a network-type token instead, which is what the
	// OpenSSH server for Windows uses for local accounts too. The first
	// answer on a real Windows Server 2025 for a non-administrator was
	// STATUS_LOGON_TYPE_NOT_GRANTED (0xc000015b) for batch.
	var r uintptr
	var firstErr error
	for _, lt := range []uint32{logonTypeBatch, logonTypeNetwork} {
		r, _, _ = procLsaLogonUser.Call(
			uintptr(lsa), uintptr(unsafe.Pointer(origin)), uintptr(lt), uintptr(pkg),
			uintptr(unsafe.Pointer(&req[0])), uintptr(len(req)), 0, uintptr(unsafe.Pointer(&src)),
			uintptr(unsafe.Pointer(&profile)), uintptr(unsafe.Pointer(&profileLen)),
			uintptr(unsafe.Pointer(&logonID)), uintptr(unsafe.Pointer(&token)),
			uintptr(unsafe.Pointer(&quotas[0])), uintptr(unsafe.Pointer(&subStatus)))
		if profile != 0 {
			procLsaFreeReturn.Call(profile)
			profile = 0
		}
		if r == 0 {
			break
		}
		e := fmt.Errorf("LsaLogonUser(type %d): status %#x (substatus %#x)", lt, r, uint32(subStatus))
		if firstErr == nil {
			firstErr = e
		} else {
			firstErr = fmt.Errorf("%v; %v", firstErr, e)
		}
	}
	runtime.KeepAlive(req)
	if r != 0 {
		return 0, firstErr
	}
	defer windows.CloseHandle(token)
	var primary windows.Token
	if err := windows.DuplicateTokenEx(windows.Token(token), windows.TOKEN_ALL_ACCESS, nil, windows.SecurityImpersonation, windows.TokenPrimary, &primary); err != nil {
		return 0, fmt.Errorf("DuplicateTokenEx: %w", err)
	}
	return primary, nil
}

type profileInfo struct {
	Size        uint32
	Flags       uint32
	UserName    *uint16
	ProfilePath *uint16
	DefaultPath *uint16
	ServerName  *uint16
	PolicyPath  *uint16
	Profile     windows.Handle
}

// loadProfile loads (creating it if the user never signed in) the user's
// profile, and returns the function that unloads it.
func loadProfile(tok windows.Token, name string) (func(), error) {
	u, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	pi := profileInfo{Flags: 1 /* PI_NOUI */, UserName: u}
	pi.Size = uint32(unsafe.Sizeof(pi))
	if r, _, e := procLoadUserProfile.Call(uintptr(tok), uintptr(unsafe.Pointer(&pi))); r == 0 {
		return nil, fmt.Errorf("LoadUserProfile: %v", e)
	}
	return func() { procUnloadUserProfile.Call(uintptr(tok), uintptr(pi.Profile)) }, nil
}
