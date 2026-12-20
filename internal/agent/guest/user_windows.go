//go:build windows

package guest

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The machine's user on Windows.
//
// The account is a local one, created without a usable password: the agent
// generates a long random one, hands it to the system and forgets it (it is
// never stored, logged or returned). Nobody can sign in to the account with a
// password; the agent runs things as it through a token (see token_windows.go).
// A person who needs to sign in to the console sets a password of their own.
//
// UNPROVEN: written from the documentation, not run on a Windows yet.

var (
	netapi32               = windows.NewLazySystemDLL("netapi32.dll")
	procNetUserAdd         = netapi32.NewProc("NetUserAdd")
	procNetLocalGroupAdd   = netapi32.NewProc("NetLocalGroupAddMembers")
	procNetLocalGroupDel   = netapi32.NewProc("NetLocalGroupDelMembers")
	errMemberInAlias       = uint32(1378) // ERROR_MEMBER_IN_ALIAS
	errMemberNotInAlias    = uint32(1377) // ERROR_MEMBER_NOT_IN_ALIAS
	errUserExists          = uint32(2224) // NERR_UserExists
	userPrivUser           = uint32(1)
	ufScript               = uint32(0x0001)
	ufDontExpirePasswd     = uint32(0x10000)
	userStateFile          = "users.json"
	passwordRandomAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"
)

type userInfo1 struct {
	Name        *uint16
	Password    *uint16
	PasswordAge uint32
	Priv        uint32
	HomeDir     *uint16
	Comment     *uint16
	Flags       uint32
	ScriptPath  *uint16
}

// localGroupMembers0 is LOCALGROUP_MEMBERS_INFO_0: the member as a SID.
type localGroupMembers0 struct{ Sid *windows.SID }

// adminState remembers the accounts whose membership in Administrators the
// agent granted, so that it removes only those.
type adminState struct {
	Granted []string `json:"granted_admin,omitempty"`
	// RandomPassword lists the accounts that the agent made and whose password is still the random one it
	// forgot: the host may set the first password of those (signin.go).
	RandomPassword []string `json:"random_password,omitempty"`
}

// ValidateWinUserRequest refuses what a Windows machine has no meaning for,
// naming the field.
func ValidateWinUserRequest(r *api.UserRequest) error {
	if !api.ValidWindowsUserName(r.Name) {
		return badf("name: %q is not a valid local account name", r.Name)
	}
	switch {
	case r.UID != nil:
		return badf("uid: ids don't exist on Windows")
	case r.GID != nil:
		return badf("gid: ids don't exist on Windows")
	case r.TakeIDs:
		return badf("take_ids: ids don't exist on Windows")
	case r.Home != "":
		return badf("home: the profile folder of a Windows account is chosen by Windows")
	case r.Shell != "":
		return badf("shell: not supported on Windows")
	case len(r.AuthorizedKeys) > 0:
		return badf("authorized_keys: SSH keys are not installed on Windows; the agent runs commands and terminals itself")
	case r.SSH:
		return badf("ssh: the agent does not start an SSH server on Windows")
	}
	return nil
}

func randomPassword() (string, error) {
	// Windows complexity rules want several classes; the fixed tail has them
	// and the random part is where the strength is.
	b := make([]byte, 40)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(passwordRandomAlphabet))))
		if err != nil {
			return "", err
		}
		b[i] = passwordRandomAlphabet[n.Int64()]
	}
	return string(b) + "-Aa1!", nil
}

func administratorsGroupName() (string, error) {
	sid, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return "", err
	}
	name, _, _, err := sid.LookupAccount("")
	return name, err
}

func (s *Server) putUser(ctx context.Context, req api.UserRequest) (*api.UserStatus, error) {
	if err := ValidateWinUserRequest(&req); err != nil {
		return nil, err
	}
	s.userMu.Lock()
	defer s.userMu.Unlock()

	st := &api.UserStatus{Name: req.Name, Shell: "powershell"}
	if _, err := lookupUserSID(req.Name); err != nil {
		if err := createLocalUser(req.Name); err != nil {
			return nil, fmt.Errorf("create the account %s: %w", req.Name, err)
		}
		st.Created = true
		if as := s.readAdminState(); !contains(as.RandomPassword, req.Name) {
			as.RandomPassword = append(as.RandomPassword, req.Name)
			s.writeAdminState(as)
		}
		if _, err := lookupUserSID(req.Name); err != nil {
			return nil, fmt.Errorf("account %s missing after creation: %w", req.Name, err)
		}
	}
	st.Home = profilePath(req.Name)

	state := s.readAdminState()
	group, err := administratorsGroupName()
	if err != nil {
		return nil, fmt.Errorf("find the Administrators group: %w", err)
	}
	st.Sudo = api.SudoState{Available: true}
	switch {
	case req.Sudo:
		granted, err := changeGroupMember(procNetLocalGroupAdd, group, req.Name, errMemberInAlias)
		if err != nil {
			return nil, fmt.Errorf("add %s to %s: %w", req.Name, group, err)
		}
		if granted && !contains(state.Granted, req.Name) {
			state.Granted = append(state.Granted, req.Name)
			s.writeAdminState(state)
		}
		st.Sudo.Configured = true
		st.Sudo.Detail = "member of " + group
	case contains(state.Granted, req.Name):
		if _, err := changeGroupMember(procNetLocalGroupDel, group, req.Name, errMemberNotInAlias); err != nil {
			st.Warnings = append(st.Warnings, fmt.Sprintf("removing %s from %s: %v", req.Name, group, err))
		} else {
			state.Granted = remove(state.Granted, req.Name)
			s.writeAdminState(state)
		}
	}
	st.SSH = api.SSHState{Detail: "Windows machines are reached through the agent, not SSH"}
	return st, nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func remove(l []string, s string) []string {
	var out []string
	for _, x := range l {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}

func (s *Server) readAdminState() adminState {
	var st adminState
	if b, err := os.ReadFile(filepath.Join(s.opts.StateDir, userStateFile)); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

func (s *Server) writeAdminState(st adminState) {
	_ = writeJSONFile(filepath.Join(s.opts.StateDir, userStateFile), &st, 0o600)
}

func createLocalUser(name string) error {
	pw, err := randomPassword()
	if err != nil {
		return err
	}
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(pw)
	if err != nil {
		return err
	}
	c, _ := windows.UTF16PtrFromString("created by wei")
	ui := userInfo1{Name: n, Password: p, Priv: userPrivUser, Comment: c, Flags: ufScript | ufDontExpirePasswd}
	var parm uint32
	r, _, _ := procNetUserAdd.Call(0, 1, uintptr(unsafe.Pointer(&ui)), uintptr(unsafe.Pointer(&parm)))
	if r == uintptr(errUserExists) {
		return nil
	}
	if r != 0 {
		return fmt.Errorf("NetUserAdd: error %d (parameter %d)", r, parm)
	}
	return nil
}

// changeGroupMember adds or removes a local user; ok says whether it changed
// anything (the "already in" and "not in" answers are not failures).
func changeGroupMember(proc *windows.LazyProc, group, user string, benign uint32) (changed bool, err error) {
	g, err := windows.UTF16PtrFromString(group)
	if err != nil {
		return false, err
	}
	// The member is given as a SID (level 0). The first version gave `.\name`
	// at level 3 and the system answered error 1387 (no such member) for an
	// account that existed: the "." form is not understood here.
	sid, err := lookupUserSID(user)
	if err != nil {
		return false, err
	}
	info := localGroupMembers0{Sid: sid}
	r, _, _ := proc.Call(0, uintptr(unsafe.Pointer(g)), 0, uintptr(unsafe.Pointer(&info)), 1)
	runtime.KeepAlive(sid)
	switch uint32(r) {
	case 0:
		return true, nil
	case benign:
		return false, nil
	}
	return false, fmt.Errorf("error %d", r)
}

// profilePath is where the user's profile is, or would be.
func profilePath(name string) string {
	sid, err := lookupUserSID(name)
	if err == nil {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList\`+sid.String(), registry.QUERY_VALUE)
		if err == nil {
			defer k.Close()
			if p, _, err := k.GetStringValue("ProfileImagePath"); err == nil && p != "" {
				return p
			}
		}
	}
	root := os.Getenv("SystemDrive")
	if root == "" {
		root = "C:"
	}
	return root + `\Users\` + name
}
