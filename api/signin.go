package api

// The console's automatic sign-in of a Windows machine: the daemon gives the machine's user a password of its
// own making, keeps it on the host, and has Windows sign that user in at boot, so the machine's screen shows
// the desktop. See docs/windows.md.

// SignInState says how it stands.
type SignInState string

const (
	// SignInOn: the user's password is the one the daemon keeps, and Windows signs the user in at boot.
	SignInOn SignInState = "on"
	// SignInOff: the machine's setting says no (auto_sign_in false), or it was never turned on.
	SignInOff SignInState = "off"
	// SignInChanged: the password was changed in the machine, so the daemon left the account alone and
	// sign-in is off. `wei password --reset` takes it back.
	SignInChanged SignInState = "changed"
	// SignInUnavailable: the machine's agent could not do it (too old, or an error); `up` went on. Detail says why.
	SignInUnavailable SignInState = "unavailable"
)

// ConsoleSignIn is the state of a Windows machine's automatic console sign-in. It never holds the password.
type ConsoleSignIn struct {
	User  string      `json:"user"`
	State SignInState `json:"state"`
	// HasPassword: the daemon keeps a password for the user, which `GET .../sign-in` gives out.
	HasPassword bool `json:"has_password"`
	// Detail is a sentence for a person, for a state that needs one.
	Detail string `json:"detail,omitempty"`
}

// SignInPassword is the answer of GET /environments/{env}/machines/{machine}/sign-in: the only place that holds the
// password. It is sent with `Cache-Control: no-store`.
type SignInPassword struct {
	User     string `json:"user"`
	Password string `json:"password"`
	// State is the machine's: a password is kept also when sign-in is off or changed (then it may not be the account's).
	State SignInState `json:"state"`
}
