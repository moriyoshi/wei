package guest

import (
	"context"
	"net/http"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The console's automatic sign-in of the machine's user (Windows).
//
// The decision is here, free of the system calls, so that Linux tests can run it with a fake system
// (signin_test.go); signin_windows.go has the real one: LogonUser, NetUserSetInfo, Winlogon's registry
// values and the LSA secret DefaultPassword.
//
// The password is only in the request and in the arguments of these functions. It is never put into an
// error, a log line or a reply: every message below is written without it, and errors from the system
// calls (which never contain it) are passed on as they are.

// signInSystem is what applySignIn needs of the machine.
type signInSystem interface {
	// PasswordIs says whether the account's password is pw. unknown is true when the system couldn't tell
	// (an error other than a wrong password).
	PasswordIs(name, pw string) (ok bool, err error)
	// SetPassword gives the account a new password (NetUserSetInfo).
	SetPassword(name, pw string) error
	// Enable makes Winlogon sign the account in at boot, with pw kept as the LSA secret (never in the registry).
	Enable(name, pw string) error
	// Disable switches automatic sign-in off and deletes the secret.
	Disable() error
	// Initial says that the account still has the random password the agent gave it when it made the
	// account, which nobody knows: the host may set the first one.
	Initial(name string) bool
	// Forget gives the account a random password nobody knows and marks it initial (the state of a new account).
	Forget(name string) error
	// MarkSet records that the agent set a password on the account, so the account is no longer initial.
	MarkSet(name string)
}

func unsupportedSignIn(msg string) error {
	return errCoded{status: http.StatusConflict, code: api.CodeUnsupported, msg: msg}
}

func validateSignIn(r *api.SignInRequest) error {
	if !api.ValidWindowsUserName(r.Name) {
		return badf("name: %q is not a valid local account name", r.Name)
	}
	if r.Enable {
		if r.Password == "" {
			return badf("password: required to turn automatic sign-in on")
		}
		if len(r.Password) > 127 {
			return badf("password: longer than the 127 characters Windows accepts")
		}
	} else if r.Password != "" || r.Previous != "" || r.Reset || len(r.Earlier) > 0 {
		return badf("enable: password, previous, earlier and reset only go with enable")
	}
	if r.Forget && r.Enable {
		return badf("forget: only goes with enable false")
	}
	if len(r.Previous) > 127 || len(r.Earlier) > 8 {
		return badf("previous: longer than the 127 characters Windows accepts, or too many earlier passwords")
	}
	for _, e := range r.Earlier {
		if len(e) > 127 {
			return badf("earlier: longer than the 127 characters Windows accepts")
		}
	}
	return nil
}

func applySignIn(ctx context.Context, sys signInSystem, req api.SignInRequest) (*api.SignInStatus, error) {
	if err := validateSignIn(&req); err != nil {
		return nil, err
	}
	st := &api.SignInStatus{Name: req.Name}
	if !req.Enable {
		if err := sys.Disable(); err != nil {
			return nil, err
		}
		if req.Forget {
			if err := sys.Forget(req.Name); err != nil {
				return nil, err
			}
		}
		st.State = api.SignInOff
		st.Detail = "automatic sign-in is off"
		return st, nil
	}
	// The account is the host's to set when it still has the random password the agent made (also what a disk
	// restored from before the first set has), when its password is the one the host holds, or when it is one the
	// host set earlier (a snapshot from before a reset). Not knowing is not a licence to overwrite.
	mayChange := req.Reset || sys.Initial(req.Name)
	matched := false
	if !mayChange && req.Previous != "" {
		ok, err := sys.PasswordIs(req.Name, req.Previous)
		if err != nil {
			return nil, err
		}
		mayChange, matched = ok, ok
	}
	if !mayChange {
		for _, e := range req.Earlier {
			ok, err := sys.PasswordIs(req.Name, e)
			if err != nil {
				return nil, err
			}
			if ok {
				mayChange = true
				break
			}
		}
	}
	if !mayChange {
		// Somebody changed the password (or the agent can't tell that it didn't change): leave the account
		// alone. A secret that this program stored no longer fits, so sign-in is switched off; where this
		// program stored none (Previous is empty), what the machine has is not ours to touch.
		if req.Previous != "" {
			if err := sys.Disable(); err != nil {
				return nil, err
			}
		}
		st.State = api.SignInChanged
		if req.Previous == "" {
			st.Detail = "the password of the account was not set by this program, so it was left as it is"
		} else {
			st.Detail = "the password of the account was changed in the machine, so it was left as it is"
		}
		return st, nil
	}
	if !(matched && req.Previous == req.Password) {
		if err := sys.SetPassword(req.Name, req.Password); err != nil {
			return nil, err
		}
		sys.MarkSet(req.Name)
	}
	if err := sys.Enable(req.Name, req.Password); err != nil {
		return nil, err
	}
	st.State = api.SignInOn
	st.PasswordIsSet = true
	st.Detail = "the console signs " + req.Name + " in at boot"
	return st, nil
}

func (s *Server) hSignIn(w http.ResponseWriter, r *http.Request) {
	var req api.SignInRequest
	if err := readBody(w, r, &req); err != nil {
		fail(w, err)
		return
	}
	st, err := s.putSignIn(r.Context(), req)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, st)
}
