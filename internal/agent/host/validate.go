package host

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"image"
	"image/png"
	"net/netip"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/kblayouts"
)

func itoa(n int) string { return strconv.Itoa(n) }

// sanitize makes guest-supplied text safe to log and display: valid UTF-8,
// no control characters, bounded length.
func sanitize(s string, max int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(' ')
		case unicode.IsControl(r) || r == 0x7f:
			b.WriteByte('?')
		default:
			b.WriteRune(r)
		}
		if b.Len() >= max {
			break
		}
	}
	out := b.String()
	if len(out) > max {
		out = out[:max]
		for !utf8.ValidString(out) {
			out = out[:len(out)-1]
		}
	}
	return out
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidReply, fmt.Sprintf(format, a...))
}

func checkHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func validAddrs(in []string, what string) ([]string, error) {
	if len(in) > 256 {
		return nil, invalid("too many addresses on %s", what)
	}
	out := make([]string, 0, len(in))
	for _, a := range in {
		p, err := netip.ParsePrefix(a)
		if err != nil {
			return nil, invalid("bad address %q on %s", sanitize(a, 64), what)
		}
		out = append(out, p.String())
	}
	return out, nil
}

func validInterfaces(in []api.Interface) ([]api.Interface, error) {
	if len(in) > 256 {
		return nil, invalid("too many interfaces")
	}
	out := make([]api.Interface, 0, len(in))
	for _, i := range in {
		name := sanitize(i.Name, 15)
		if i.MAC != "" {
			m, err := api.NormalizeMAC(i.MAC)
			if err != nil {
				return nil, invalid("bad MAC %q", sanitize(i.MAC, 32))
			}
			i.MAC = m
		}
		addrs, err := validAddrs(i.Addresses, name)
		if err != nil {
			return nil, err
		}
		// The MTU is only for display. Windows says 4294967295 (no limit) for
		// its loopback interface; a value that makes no sense is "unknown", not a
		// reason to refuse the whole reply (that once stopped every call to a
		// Windows machine).
		mtu := i.MTU
		if mtu < 0 || mtu > 1<<20 {
			mtu = 0
		}
		out = append(out, api.Interface{Name: name, MAC: i.MAC, Up: i.Up, Loopback: i.Loopback, MTU: mtu, Addresses: addrs})
	}
	return out, nil
}

func validInfo(in *api.Info) (*api.Info, error) {
	if in.APIVersion < 1 || in.APIVersion > 1<<16 {
		return nil, invalid("bad api_version")
	}
	if in.ExeSHA256 != "" && !checkHex(in.ExeSHA256, 64) {
		return nil, invalid("bad exe_sha256")
	}
	if in.InstalledSHA256 != "" && !checkHex(in.InstalledSHA256, 64) {
		return nil, invalid("bad installed_sha256")
	}
	if in.RunningJobs < 0 || in.RunningJobs > 1<<20 {
		return nil, invalid("bad running_jobs")
	}
	switch in.Init {
	case "systemd", "openrc", "none", "scm":
	default:
		return nil, invalid("unknown init %q", sanitize(in.Init, 32))
	}
	ifs, err := validInterfaces(in.Interfaces)
	if err != nil {
		return nil, err
	}
	return &api.Info{
		AgentVersion:    sanitize(in.AgentVersion, 64),
		APIVersion:      in.APIVersion,
		ExeSHA256:       in.ExeSHA256,
		ExePath:         sanitize(in.ExePath, 256),
		InstallPath:     sanitize(in.InstallPath, 256),
		InstalledSHA256: in.InstalledSHA256,
		PID:             in.PID,
		StartedAt:       in.StartedAt,
		Arch:            sanitize(in.Arch, 32),
		Hostname:        sanitize(in.Hostname, 253),
		Init:            in.Init,
		OS: api.OSInfo{
			ID: sanitize(in.OS.ID, 64), IDLike: sanitize(in.OS.IDLike, 128), Name: sanitize(in.OS.Name, 128),
			PrettyName: sanitize(in.OS.PrettyName, 256), Version: sanitize(in.OS.Version, 128),
			VersionID: sanitize(in.OS.VersionID, 64), Kernel: sanitize(in.OS.Kernel, 128),
		},
		Interfaces:   ifs,
		RunningJobs:  in.RunningJobs,
		Root:         in.Root,
		Capabilities: validCapabilities(in.Capabilities),
		Mux:          validMuxInfo(in.Mux),
		License:      validLicense(in.License, time.Now()),
	}, nil
}

// validLicense keeps a Windows guest's edition if it looks like one, and the end
// of an evaluation if it is not absurd (a year back to three years ahead): the
// page says "evaluation" without a time then. Never an error: what a guest
// says of its licence is a note for a person, nothing the daemon acts on.
func validLicense(in *api.License, now time.Time) *api.License {
	if in == nil || !api.ValidEditionID(in.EditionID) {
		return nil
	}
	out := &api.License{EditionID: in.EditionID}
	if in.ExpiresAt != nil && api.IsEvaluationEdition(in.EditionID) && in.ExpiresAt.After(now.AddDate(-1, 0, 0)) && in.ExpiresAt.Before(now.AddDate(3, 0, 0)) {
		t := in.ExpiresAt.UTC().Truncate(time.Second)
		out.ExpiresAt = &t
	}
	return out
}

// maxCapabilities is how many capabilities of an agent are kept. It was 16 until the agent reported 19 and the host stopped seeing its
// terminal, ssh-agent and relay (the last ones in the list); TestTheAgentsCapabilitiesFitWhatTheHostKeeps keeps it ahead of the agent.
const maxCapabilities = 64

func validCapabilities(in []string) []string {
	var out []string
	for _, c := range in {
		if len(out) >= maxCapabilities {
			break
		}
		out = append(out, sanitize(c, 32))
	}
	return out
}

func validMuxInfo(in *api.MuxInfo) *api.MuxInfo {
	if in == nil {
		return nil
	}
	return &api.MuxInfo{
		Sessions:        max(0, min(in.Sessions, 1<<16)),
		WatchdogEnabled: in.WatchdogEnabled,
		Restarts:        max(0, min(in.Restarts, 1<<16)),
		LastRestart:     in.LastRestart,
		GivenUp:         in.GivenUp,
	}
}

func validReady(in *api.Ready) (*api.Ready, error) {
	ifs, err := validInterfaces(in.Network.Interfaces)
	if err != nil {
		return nil, err
	}
	if len(in.Mounts) > 64 || len(in.Problems) > 64 || len(in.Network.Pending) > 64 {
		return nil, invalid("too many entries")
	}
	out := &api.Ready{
		Ready: in.Ready,
		Boot: api.BootState{
			Done: in.Boot.Done, Init: sanitize(in.Boot.Init, 16),
			State: sanitize(in.Boot.State, 64), Detail: sanitize(in.Boot.Detail, 256),
		},
		Network:      api.NetworkReadiness{Interfaces: ifs},
		DefaultRoute: api.RouteState{IPv4: in.DefaultRoute.IPv4, IPv6: in.DefaultRoute.IPv6},
	}
	if gw := in.DefaultRoute.Gateway; gw != "" {
		a, err := netip.ParseAddr(gw)
		if err != nil {
			return nil, invalid("bad gateway")
		}
		out.DefaultRoute.Gateway = a.String()
	}
	for _, p := range in.Network.Pending {
		out.Network.Pending = append(out.Network.Pending, sanitize(p, 256))
	}
	for _, m := range in.Mounts {
		out.Mounts = append(out.Mounts, api.MountState{Path: sanitize(m.Path, 4096), Mounted: m.Mounted, FSType: sanitize(m.FSType, 64)})
	}
	for _, p := range in.Problems {
		out.Problems = append(out.Problems, sanitize(p, 256))
	}
	return out, nil
}

func validNetworkStatus(in *api.NetworkStatus) (*api.NetworkStatus, error) {
	if len(in.Interfaces) > 256 || len(in.Warnings) > 64 {
		return nil, invalid("too many entries")
	}
	out := &api.NetworkStatus{Hostname: sanitize(in.Hostname, 253), Interfaces: []api.InterfaceStatus{}}
	for _, i := range in.Interfaces {
		mac, err := api.NormalizeMAC(i.MAC)
		if err != nil {
			return nil, invalid("bad MAC")
		}
		switch i.Mode {
		case api.ModeStatic, api.ModeDHCP, api.ModeUnmanaged:
		default:
			return nil, invalid("bad interface mode")
		}
		addrs, err := validAddrs(i.Addresses, mac)
		if err != nil {
			return nil, err
		}
		out.Interfaces = append(out.Interfaces, api.InterfaceStatus{
			MAC: mac, Name: sanitize(i.Name, 64), Mode: i.Mode, Found: i.Found, Up: i.Up,
			Addresses: addrs, Applied: i.Applied, Error: sanitize(i.Error, 256), Routed: i.Routed,
		})
	}
	out.DNS = sanitize(in.DNS, 64)
	for _, w := range in.Warnings {
		out.Warnings = append(out.Warnings, sanitize(w, 256))
	}
	return out, nil
}

// validShareStatus checks what the guest says of its shares. The text is the
// guest's and ends up in messages: it is cut and made printable. The mount point
// has to be a Windows path in its one form, else the reply is refused.
func validShareStatus(in *api.ShareStatus) (*api.ShareStatus, error) {
	if len(in.Shares) > 64 || len(in.Warnings) > 64 {
		return nil, invalid("too many entries")
	}
	out := &api.ShareStatus{Shares: []api.ShareState{}}
	for _, s := range in.Shares {
		if !api.ValidMountTag(s.Tag) {
			return nil, invalid("bad share tag")
		}
		mp, err := api.NormalizeWindowsMountPoint(s.MountPoint)
		if err != nil {
			return nil, invalid("bad share mount point")
		}
		out.Shares = append(out.Shares, api.ShareState{Tag: s.Tag, MountPoint: mp, Mounted: s.Mounted, Error: sanitize(s.Error, 512)})
	}
	for _, w := range in.Warnings {
		out.Warnings = append(out.Warnings, sanitize(w, 256))
	}
	return out, nil
}

func validUserStatus(in *api.UserStatus, want string) (*api.UserStatus, error) {
	if in.Name != want {
		return nil, invalid("reply is for user %q", sanitize(in.Name, 32))
	}
	if in.UID < 0 || in.GID < 0 || len(in.Warnings) > 64 || len(in.Notes) > 16 {
		return nil, invalid("bad user status")
	}
	ssh, err := ValidSSHState(in.SSH)
	if err != nil {
		return nil, err
	}
	out := &api.UserStatus{
		Name: in.Name, UID: in.UID, GID: in.GID, Created: in.Created,
		// Paths from the guest are information for the operator; the host never
		// opens, runs or mounts them.
		Home: sanitize(in.Home, 4096), Shell: sanitize(in.Shell, 4096),
		Sudo: api.SudoState{Available: in.Sudo.Available, Configured: in.Sudo.Configured, Detail: sanitize(in.Sudo.Detail, 256)},
		SSH:  ssh,
	}
	for _, w := range in.Warnings {
		out.Warnings = append(out.Warnings, sanitize(w, 256))
	}
	for _, n := range in.Notes {
		out.Notes = append(out.Notes, sanitize(n, 512))
	}
	return out, nil
}

// MaxSSHHostKeys is how many host keys the host takes from a guest.
const MaxSSHHostKeys = 16

var (
	hostKeyTypeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9@._-]{0,63}$`)
	hostKeyBlobRe = regexp.MustCompile(`^[A-Za-z0-9+/]+={0,2}$`)
)

// ValidSSHState checks the SSH server's state a guest reported and returns it cleaned: the port in range (0 stays "not said"), at
// most MaxSSHHostKeys host keys of the form "type base64" in plain ASCII, a detail with no control characters. The host puts the
// port into a proxy device and the keys into a known_hosts file, so what does not look like one is refused, not trimmed.
func ValidSSHState(in api.SSHState) (api.SSHState, error) {
	if in.Port < 0 || in.Port > 65535 {
		return api.SSHState{}, invalid("bad ssh port")
	}
	if len(in.HostKeys) > MaxSSHHostKeys {
		return api.SSHState{}, invalid("too many host keys")
	}
	if in.Running && !in.Available {
		return api.SSHState{}, invalid("an SSH server runs that is not installed")
	}
	out := api.SSHState{Available: in.Available, Running: in.Running, Enabled: in.Enabled, Port: in.Port, Detail: sanitize(in.Detail, 512)}
	for _, k := range in.HostKeys {
		f := strings.Fields(k)
		if len(f) != 2 || len(k) > 2048 || strings.ContainsFunc(k, func(r rune) bool { return r < ' ' || r > '~' }) ||
			!hostKeyTypeRe.MatchString(f[0]) || !hostKeyBlobRe.MatchString(f[1]) {
			return api.SSHState{}, invalid("bad host key")
		}
		out.HostKeys = append(out.HostKeys, f[0]+" "+f[1])
	}
	return out, nil
}

func validFilesResult(in *api.FilesResult) (*api.FilesResult, error) {
	if in.Files < 0 || in.Dirs < 0 || in.Bytes < 0 {
		return nil, invalid("bad file counts")
	}
	return &api.FilesResult{Dest: sanitize(in.Dest, 4096), Files: in.Files, Dirs: in.Dirs, Bytes: in.Bytes}, nil
}

func validJob(in *api.Job, id string) (*api.Job, error) {
	if in.ID != id {
		return nil, invalid("reply is for job %q, not %q", sanitize(in.ID, 64), id)
	}
	if !in.State.Known() {
		return nil, invalid("unknown job state %q", sanitize(string(in.State), 32))
	}
	if in.ExitCode != nil && (*in.ExitCode < 0 || *in.ExitCode > 255) {
		return nil, invalid("bad exit code")
	}
	if in.OutputBytes < 0 {
		return nil, invalid("bad output size")
	}
	out := *in
	out.User = sanitize(in.User, 32)
	out.Signal = sanitize(in.Signal, 32)
	out.Error = sanitize(in.Error, 1024)
	if !in.State.Final() {
		out.ExitCode = nil
	}
	return &out, nil
}

func validDesktopStatus(in *api.DesktopStatus) (*api.DesktopStatus, error) {
	out := &api.DesktopStatus{Running: in.Running, Error: sanitize(in.Error, 2048), Enabled: in.Enabled}
	if len(in.Missing) > 8 || len(in.Notes) > 8 {
		return nil, invalid("too many entries")
	}
	for _, n := range in.Missing {
		if n != api.DesktopDepDBus {
			continue // something a newer agent wants that we do not know: nothing to offer
		}
		out.Missing = append(out.Missing, n)
	}
	for _, n := range in.Notes {
		out.Notes = append(out.Notes, sanitize(n, 512))
	}
	if in.ProfileScript != "" {
		if !validRuntimeDir(in.ProfileScript) {
			return nil, invalid("bad profile script path")
		}
		out.ProfileScript = in.ProfileScript
	}
	if in.LastKeymap != "" {
		if _, ok := kblayouts.Lookup(in.LastKeymap); !ok {
			return nil, invalid("unknown last_keymap %q", sanitize(in.LastKeymap, 64))
		}
		out.LastKeymap = in.LastKeymap
	}
	if !in.Running {
		return out, nil
	}
	if !api.ValidUserName(in.User) || in.User == "root" {
		return nil, invalid("bad desktop user")
	}
	if in.Width < 0 || in.Height < 0 || in.Width > api.DesktopMaxSize || in.Height > api.DesktopMaxSize {
		return nil, invalid("bad desktop size")
	}
	if in.Keymap != "" {
		if _, ok := kblayouts.Lookup(in.Keymap); !ok {
			return nil, invalid("unknown keymap %q", sanitize(in.Keymap, 64))
		}
	}
	if in.WaylandDisplay != "" && !validDisplayName(in.WaylandDisplay) {
		return nil, invalid("bad Wayland display name")
	}
	if in.RuntimeDir != "" && !validRuntimeDir(in.RuntimeDir) {
		return nil, invalid("bad runtime directory")
	}
	if in.ExeSHA256 != "" && (!checkHex(in.ExeSHA256, 64) || strings.ToLower(in.ExeSHA256) != in.ExeSHA256) {
		return nil, invalid("bad desktop exe_sha256")
	}
	out.ExeSHA256 = in.ExeSHA256
	out.User, out.Width, out.Height, out.Keymap = in.User, in.Width, in.Height, in.Keymap
	out.WaylandDisplay, out.RuntimeDir = in.WaylandDisplay, in.RuntimeDir
	if in.DBusAddress != "" {
		p, ok := strings.CutPrefix(in.DBusAddress, "unix:path=")
		if !ok || !validRuntimeDir(p) {
			return nil, invalid("bad session bus address")
		}
		out.DBusAddress = in.DBusAddress
	}
	env, err := validDesktopEnv(in.Env)
	if err != nil {
		return nil, err
	}
	out.Env = env
	return out, nil
}

// desktopEnvNames are the variables a desktop may ask a terminal to set.
var desktopEnvNames = map[string]bool{
	"WAYLAND_DISPLAY": true, "DBUS_SESSION_BUS_ADDRESS": true, "XDG_CURRENT_DESKTOP": true, "XDG_SESSION_TYPE": true,
	"GDK_BACKEND": true, "QT_QPA_PLATFORM": true, "MOZ_ENABLE_WAYLAND": true, "ELECTRON_OZONE_PLATFORM_HINT": true,
	"SDL_VIDEODRIVER": true, "CLUTTER_BACKEND": true, "GSK_RENDERER": true, "NO_AT_BRIDGE": true, "CHROMIUM_FLAGS": true, "PULSE_SERVER": true,
}

// validDesktopEnv keeps the variables that are known and well formed. A name
// that is not on the list is dropped (a newer agent may know more), a value
// that is not text is an error.
func validDesktopEnv(in map[string]string) (map[string]string, error) {
	if len(in) > 64 {
		return nil, invalid("too many variables")
	}
	var out map[string]string
	for k, v := range in {
		if !desktopEnvNames[k] {
			continue
		}
		if len(v) > 512 {
			return nil, invalid("variable %s is too long", k)
		}
		for _, r := range v {
			if r < 0x20 || r == 0x7f || r >= 0x80 {
				return nil, invalid("variable %s has a character that is not allowed", k)
			}
		}
		switch k {
		case "WAYLAND_DISPLAY":
			if !validRuntimeDir(v) {
				return nil, invalid("WAYLAND_DISPLAY is not an absolute path")
			}
		case "DBUS_SESSION_BUS_ADDRESS":
			if p, ok := strings.CutPrefix(v, "unix:path="); !ok || !validRuntimeDir(p) {
				return nil, invalid("bad session bus address")
			}
		case "PULSE_SERVER":
			if p, ok := strings.CutPrefix(v, "unix:"); !ok || !validRuntimeDir(p) {
				return nil, invalid("PULSE_SERVER is not a unix socket path")
			}
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v
	}
	return out, nil
}

func validDesktopInstall(in *api.DesktopInstall) (*api.DesktopInstall, error) {
	out := &api.DesktopInstall{Output: sanitizeLines(in.Output, 8192)}
	if len(in.Installed) > 8 {
		return nil, invalid("too many packages")
	}
	for _, n := range in.Installed {
		if n != api.DesktopDepDBus {
			return nil, invalid("unknown dependency %q", sanitize(n, 32))
		}
		out.Installed = append(out.Installed, n)
	}
	switch in.Manager {
	case "", "apt", "dnf", "yum", "apk", "pacman", "zypper":
		out.Manager = in.Manager
	default:
		return nil, invalid("unknown package manager %q", sanitize(in.Manager, 32))
	}
	return out, nil
}

// sanitizeLines is sanitize that keeps line breaks.
func sanitizeLines(s string, max int) string {
	parts := strings.Split(s, "\n")
	for i, p := range parts {
		parts[i] = sanitize(p, max)
	}
	out := strings.Join(parts, "\n")
	if len(out) > max {
		out = out[len(out)-max:]
		for !utf8.ValidString(out) {
			out = out[1:]
		}
	}
	return out
}

func validDisplayName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return s != "." && s != ".."
}

// validRuntimeDir accepts a clean absolute path of printable characters. It
// is shown to users and put into environments, so nothing else gets through.
func validRuntimeDir(s string) bool {
	if len(s) == 0 || len(s) > 256 || s[0] != '/' || s != path.Clean(s) || s == "/" {
		return false
	}
	for _, r := range s {
		if r < 0x21 || r == 0x7f || r == '\\' || r == '\'' || r == '"' || r == '$' || r == '`' || r == '%' || r == '*' || r == '?' || r >= 0x80 {
			return false
		}
	}
	return true
}

func validDesktopApps(in []api.DesktopApp) ([]api.DesktopApp, error) {
	if len(in) > api.MaxDesktopApps {
		return nil, invalid("too many applications")
	}
	out := make([]api.DesktopApp, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, a := range in {
		if !validAppID(a.ID) {
			return nil, invalid("bad application id %q", sanitize(a.ID, 64))
		}
		if seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		name := strings.TrimSpace(sanitize(a.Name, api.MaxDesktopTextLen))
		if name == "" {
			name = a.ID
		}
		out = append(out, api.DesktopApp{ID: a.ID, Name: name, Comment: strings.TrimSpace(sanitize(a.Comment, api.MaxDesktopTextLen))})
	}
	return out, nil
}

func validAppID(id string) bool {
	if id == "" || len(id) > 200 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._+-", r)) {
			return false
		}
	}
	return true
}

func validDesktopWindows(in *api.DesktopWindows) (*api.DesktopWindows, error) {
	if in.Width < 0 || in.Height < 0 || in.Width > api.DesktopMaxSize || in.Height > api.DesktopMaxSize {
		return nil, invalid("bad desktop size")
	}
	if len(in.Windows) > api.MaxDesktopWindows {
		return nil, invalid("too many windows")
	}
	out := &api.DesktopWindows{Width: in.Width, Height: in.Height, Truncated: in.Truncated, Revision: in.Revision, Windows: make([]api.DesktopWindow, 0, len(in.Windows))}
	seen := make(map[uint32]bool, len(in.Windows))
	focused := 0
	for _, w := range in.Windows {
		if w.ID == 0 || seen[w.ID] {
			return nil, invalid("bad window id %d", w.ID)
		}
		seen[w.ID] = true
		if err := cleanWindow(&w); err != nil {
			return nil, err
		}
		if w.Focused {
			if focused++; focused > 1 {
				return nil, invalid("more than one window has the focus")
			}
		}
		out.Windows = append(out.Windows, w)
	}
	// a parent that is not listed (it may have been left out or closed) is no parent
	for i := range out.Windows {
		if p := out.Windows[i].ParentID; p != 0 && !seen[p] {
			out.Windows[i].ParentID = 0
		}
	}
	return out, nil
}

// cleanWindow checks one window of a reply and cleans its text. Everything
// but the numbers is guest text.
func cleanWindow(w *api.DesktopWindow) error {
	if w.ID == 0 {
		return invalid("a window without an id")
	}
	if w.ParentID == w.ID {
		return invalid("window %d is its own parent", w.ID)
	}
	if abs(w.X) > api.MaxDesktopCoord || abs(w.Y) > api.MaxDesktopCoord ||
		w.Width < 0 || w.Height < 0 || w.Width > api.MaxDesktopCoord || w.Height > api.MaxDesktopCoord {
		return invalid("bad rectangle for window %d", w.ID)
	}
	if w.PID < 0 || w.PID > 1<<31-1 {
		return invalid("bad process id for window %d", w.ID)
	}
	w.Title = strings.TrimSpace(sanitize(w.Title, api.MaxDesktopTextLen))
	w.AppID = strings.TrimSpace(sanitize(w.AppID, api.MaxDesktopTextLen))
	w.Process = strings.TrimSpace(sanitize(w.Process, 64))
	switch w.AppMatch {
	case "", api.MatchID, api.MatchLaunch, api.MatchNear, api.MatchExe:
	default:
		return invalid("window %d: unknown way of matching its application", w.ID)
	}
	if w.App != "" && !validAppID(w.App) {
		return invalid("window %d: bad application id", w.ID)
	}
	if len(w.AppAlso) > api.MaxAppAlso {
		return invalid("window %d: too many applications that fit", w.ID)
	}
	for _, a := range w.AppAlso {
		if !validAppID(a) {
			return invalid("window %d: bad application id", w.ID)
		}
	}
	if w.App != "" && len(w.AppAlso) > 0 {
		return invalid("window %d: an application and others that fit alike", w.ID)
	}
	if (w.App != "" || len(w.AppAlso) > 0) != (w.AppMatch != "") {
		return invalid("window %d: an application link without a level, or a level without a link", w.ID)
	}
	return nil
}

// validArranged checks the answer to an arrange request: one window, the one
// asked for, with a rectangle that makes sense.
func validArranged(in *api.DesktopWindow, req api.WindowArrange) (*api.DesktopWindow, error) {
	if in.ID != req.ID {
		return nil, invalid("the answer is for window %d, not %d", in.ID, req.ID)
	}
	if abs(in.X) > api.MaxDesktopCoord || abs(in.Y) > api.MaxDesktopCoord ||
		in.Width < 1 || in.Height < 1 || in.Width > api.MaxDesktopCoord || in.Height > api.MaxDesktopCoord {
		return nil, invalid("bad rectangle for window %d", in.ID)
	}
	if in.ParentID == in.ID {
		return nil, invalid("window %d is its own parent", in.ID)
	}
	if err := cleanWindow(in); err != nil {
		return nil, err
	}
	return in, nil
}

// validClipboard checks the answer to a clipboard request. The text is the
// guest's and is not trusted: it is checked for size and for being text, and
// every outcome must be one that the action can have.
func validClipboard(in *api.ClipboardReply, req api.ClipboardRequest) (*api.ClipboardReply, error) {
	if req.Action != api.ClipRead {
		if in.Outcome != api.ClipDone || in.Text != "" || in.Size != 0 || in.Cut || in.Unbounded || (in.Cleared && req.Action != api.ClipGuard) {
			return nil, invalid("a clipboard %s was answered with more than done", req.Action)
		}
		return in, nil
	}
	switch in.Outcome {
	case api.ClipText:
	case api.ClipEmpty, api.ClipPicture, api.ClipFiles, api.ClipOther, api.ClipPrivate, api.ClipNoReply, api.ClipGone, api.ClipBadText:
		if in.Text != "" || in.Size != 0 || in.Cut || in.Unbounded || in.Cleared {
			return nil, invalid("a clipboard read of outcome %s came with text", in.Outcome)
		}
		return in, nil
	default:
		return nil, invalid("a clipboard read has the outcome %q", sanitize(in.Outcome, 24))
	}
	limit := req.Max
	if limit == 0 || limit > api.MaxClipboardText {
		limit = api.MaxClipboardText
	}
	switch {
	case in.Cleared, len(in.Text) > limit, in.Size < 0, in.Size > api.MaxClipboardText:
		return nil, invalid("a clipboard read came with %d bytes of text for a limit of %d", len(in.Text), limit)
	case !utf8.ValidString(in.Text):
		return nil, invalid("the clipboard text is not UTF-8")
	case in.Unbounded && in.Size != 0:
		return nil, invalid("a clipboard read of more than %d bytes has a size", api.MaxClipboardText)
	case !in.Unbounded && in.Size != 0 && in.Size < len(in.Text):
		return nil, invalid("a clipboard read is %d bytes and says %d", len(in.Text), in.Size)
	case !in.Unbounded && !in.Cut && in.Size != 0 && in.Size != len(in.Text):
		return nil, invalid("a clipboard read is %d bytes and says %d", len(in.Text), in.Size)
	case !in.Unbounded && in.Cut && in.Size <= len(in.Text):
		return nil, invalid("a clipboard text was cut at %d bytes of %d", len(in.Text), in.Size)
	}
	return in, nil
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// validDesktopCapture checks the answer to req and returns it with the PNG
// decoded and encoded again. The size in the PNG's header is checked before
// any pixel is decoded.
func validDesktopCapture(in *api.DesktopCapture, req api.DesktopCaptureRequest) (*api.DesktopCapture, error) {
	if in.ScreenWidth < 1 || in.ScreenHeight < 1 || in.ScreenWidth > api.DesktopMaxSize || in.ScreenHeight > api.DesktopMaxSize ||
		in.ScreenWidth*in.ScreenHeight > api.DesktopMaxPixels {
		return nil, invalid("bad desktop size")
	}
	if in.Width < 1 || in.Height < 1 || in.Width > in.ScreenWidth || in.Height > in.ScreenHeight {
		return nil, invalid("bad picture size %dx%d", in.Width, in.Height)
	}
	if in.X < 0 || in.Y < 0 || in.X+in.Width > in.ScreenWidth || in.Y+in.Height > in.ScreenHeight {
		return nil, invalid("the picture is not inside the desktop")
	}
	if in.Window != req.Window {
		return nil, invalid("the picture is of window %d, not %d", in.Window, req.Window)
	}
	if g := req.Region; g != nil {
		if in.Width != g.Width || in.Height != g.Height {
			return nil, invalid("the picture is %dx%d, the region %dx%d", in.Width, in.Height, g.Width, g.Height)
		}
		if req.Window == 0 && (in.X != g.X || in.Y != g.Y) {
			return nil, invalid("the picture is not at the region's position")
		}
	} else if req.Window == 0 && (in.X != 0 || in.Y != 0 || in.Width != in.ScreenWidth || in.Height != in.ScreenHeight) {
		return nil, invalid("the picture is not the whole desktop")
	}
	if len(in.PNG) == 0 || len(in.PNG) > api.MaxCapturePNG {
		return nil, invalid("the PNG is %d bytes", len(in.PNG))
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(in.PNG))
	if err != nil {
		return nil, invalid("the picture is not a PNG: %v", err)
	}
	if cfg.Width != in.Width || cfg.Height != in.Height {
		return nil, invalid("the PNG is %dx%d, the answer says %dx%d", cfg.Width, cfg.Height, in.Width, in.Height)
	}
	img, err := png.Decode(bytes.NewReader(in.PNG))
	if err != nil {
		return nil, invalid("the picture is not a PNG: %v", err)
	}
	// 8 bits, opaque, nothing else: what the guest sent may be anything a PNG can be
	flat := image.NewRGBA(image.Rect(0, 0, in.Width, in.Height))
	for y := 0; y < in.Height; y++ {
		for x := 0; x < in.Width; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			o := flat.PixOffset(x, y)
			flat.Pix[o], flat.Pix[o+1], flat.Pix[o+2], flat.Pix[o+3] = byte(r>>8), byte(g>>8), byte(b>>8), 255
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, flat); err != nil {
		return nil, err
	}
	out := *in
	out.PNG = buf.Bytes()
	return &out, nil
}

// ---- apps, open, switch, close ----

func validSearch(in *api.DesktopApps, q api.DesktopAppsQuery) (*api.DesktopApps, error) {
	if len(in.Apps) > api.MaxAppsLimit+api.MaxDesktopWindows {
		return nil, invalid("too many applications")
	}
	limit := q.Limit
	if limit == 0 {
		limit = api.DefaultAppsLimit
	}
	if len(in.Apps) > limit {
		return nil, invalid("%d applications, %d asked for", len(in.Apps), limit)
	}
	out := &api.DesktopApps{Apps: make([]api.DesktopApp, 0, len(in.Apps)), Searched: true, Total: in.Total}
	seen := map[string]bool{}
	unlisted := map[string]bool{}
	for _, a := range in.Apps {
		if q.Target == api.TargetConsole && (len(a.Windows) > 0 || a.Unlisted) {
			return nil, invalid("a console's application with windows")
		}
		c := api.DesktopApp{Running: len(a.Windows) > 0, Unlisted: a.Unlisted}
		if a.Unlisted {
			c.Process = strings.TrimSpace(sanitize(a.Process, 64))
			if a.ID != "" || c.Process == "" || !c.Running || unlisted[c.Process] {
				return nil, invalid("bad program that is not in the menu")
			}
			unlisted[c.Process] = true
			c.Name = c.Process
		} else {
			if !validAppID(a.ID) {
				return nil, invalid("bad application id %q", sanitize(a.ID, 64))
			}
			if seen[a.ID] {
				continue
			}
			seen[a.ID] = true
			c.ID = a.ID
			c.Name = strings.TrimSpace(sanitize(a.Name, api.MaxDesktopTextLen))
			if c.Name == "" {
				c.Name = a.ID
			}
			c.Comment = strings.TrimSpace(sanitize(a.Comment, api.MaxDesktopTextLen))
			c.GenericName = strings.TrimSpace(sanitize(a.GenericName, api.MaxDesktopTextLen))
			if len(a.Categories) > 12 || len(a.Keywords) > 16 {
				return nil, invalid("too many categories or keywords")
			}
			for _, x := range a.Categories {
				if x = strings.TrimSpace(sanitize(x, 40)); x != "" {
					c.Categories = append(c.Categories, x)
				}
			}
			for _, x := range a.Keywords {
				if x = strings.TrimSpace(sanitize(x, 64)); x != "" {
					c.Keywords = append(c.Keywords, x)
				}
			}
		}
		if len(a.Windows) > 16 {
			return nil, invalid("too many windows for one application")
		}
		ids := map[uint32]bool{}
		for _, id := range a.Windows {
			if id == 0 || ids[id] {
				return nil, invalid("bad window id %d", id)
			}
			ids[id] = true
		}
		c.Windows = a.Windows
		out.Apps = append(out.Apps, c)
	}
	if out.Total < len(out.Apps) || out.Total > api.MaxDesktopApps+api.MaxDesktopWindows {
		return nil, invalid("bad number of matches")
	}
	return out, nil
}

func validOpened(in *api.DesktopOpened, req api.DesktopOpen) (*api.DesktopOpened, error) {
	switch in.Outcome {
	case api.OpenWindow, api.OpenExisting, api.OpenNothing, api.OpenExited:
		if req.Target == api.TargetConsole && in.Outcome != api.OpenExited {
			// a console's windows are not known: an agent that says otherwise
			// started it on its own desktop, not on the screen
			return nil, invalid("outcome %q for a program started on the console", in.Outcome)
		}
	case api.OpenStarted:
		if req.Target != api.TargetConsole {
			return nil, invalid("outcome %q for a program started on the desktop", in.Outcome)
		}
	default:
		return nil, invalid("unknown outcome %q", sanitize(in.Outcome, 32))
	}
	switch in.Via {
	case "", api.ViaToken, api.ViaProcess, api.ViaApp:
	default:
		return nil, invalid("unknown way of finding the window")
	}
	if in.PID < 0 || in.PID > 1<<31-1 || in.ExitCode < -1<<31 || in.ExitCode > 1<<31-1 {
		return nil, invalid("bad process id or exit status")
	}
	if len(in.Windows) > api.MaxOpenWindows {
		return nil, invalid("too many windows")
	}
	out := &api.DesktopOpened{Outcome: in.Outcome, Via: in.Via, PID: in.PID, Running: in.Running, Exited: in.Exited,
		ExitCode: in.ExitCode, Signal: strings.TrimSpace(sanitize(in.Signal, 32)), Output: sanitizeLines(in.Output, api.MaxOpenOutput)}
	if in.Running && in.Exited {
		return nil, invalid("the program is both running and ended")
	}
	if req.Target == api.TargetConsole {
		if !api.ValidUserName(in.User) || in.User == "root" {
			return nil, invalid("a console start without the user it was started for, or as root")
		}
		out.User = in.User
	}
	if in.Outcome == api.OpenStarted && !in.Running {
		return nil, invalid("started, but the program is not running")
	}
	if !in.Exited {
		out.ExitCode, out.Signal, out.Output = 0, "", ""
	}
	seen := map[uint32]bool{}
	for _, w := range in.Windows {
		w := w
		if seen[w.ID] {
			return nil, invalid("window %d twice", w.ID)
		}
		seen[w.ID] = true
		if err := cleanWindow(&w); err != nil {
			return nil, err
		}
		out.Windows = append(out.Windows, w)
	}
	switch in.Outcome {
	case api.OpenWindow:
		if in.Window == nil || !seen[in.Window.ID] || in.Via == "" {
			return nil, invalid("a new window that is not among the windows, or no way of finding it")
		}
	case api.OpenExisting:
		if in.Window == nil || len(in.Windows) > 0 || in.Via == "" {
			return nil, invalid("a window that was shown must be one window, found some way")
		}
	default:
		if in.Window != nil || len(in.Windows) > 0 || in.Via != "" {
			return nil, invalid("%s with a window", in.Outcome)
		}
		if in.Outcome == api.OpenExited && !in.Exited {
			return nil, invalid("exited, but the program is not marked as ended")
		}
	}
	if in.Window != nil {
		w := *in.Window
		if err := cleanWindow(&w); err != nil {
			return nil, err
		}
		out.Window = &w
		if in.Outcome == api.OpenWindow {
			for i := range out.Windows {
				if out.Windows[i].ID == w.ID {
					out.Window = &out.Windows[i]
				}
			}
		}
	}
	return out, nil
}

func validSwitched(in *api.DesktopSwitched, req api.WindowSwitch) (*api.DesktopSwitched, error) {
	if in.Window.ID != req.ID {
		return nil, invalid("the answer is for window %d, not %d", in.Window.ID, req.ID)
	}
	if len(in.Children) > api.MaxSwitchChildren || len(in.Raised) > api.MaxDesktopWindows || in.Popups < 0 || in.Popups > 1000 {
		return nil, invalid("too many windows or menus")
	}
	out := &api.DesktopSwitched{Window: in.Window, Focus: in.Focus, Popups: in.Popups}
	if err := cleanWindow(&out.Window); err != nil {
		return nil, err
	}
	if err := cleanWindow(&out.Focus); err != nil {
		return nil, err
	}
	seen := map[uint32]bool{req.ID: true}
	for _, c := range in.Children {
		if seen[c.ID] {
			return nil, invalid("window %d twice", c.ID)
		}
		seen[c.ID] = true
		if err := cleanWindow(&c); err != nil {
			return nil, err
		}
		out.Children = append(out.Children, c)
	}
	if out.Focus.ID != req.ID && !seen[out.Focus.ID] {
		return nil, invalid("the keyboard is in window %d, which is neither the window nor one below it", out.Focus.ID)
	}
	rs := map[uint32]bool{}
	for _, id := range in.Raised {
		if id == 0 || rs[id] {
			return nil, invalid("bad window id %d", id)
		}
		rs[id] = true
	}
	out.Raised = in.Raised
	return out, nil
}

func validClosed(in *api.DesktopClosed, req api.WindowClose) (*api.DesktopClosed, error) {
	out := &api.DesktopClosed{Outcome: in.Outcome}
	switch in.Outcome {
	case api.CloseClosed:
		if in.Window != nil || len(in.Dialogs) > 0 {
			return nil, invalid("closed, with a window")
		}
		return out, nil
	case api.CloseNothing, api.CloseDialog:
	default:
		return nil, invalid("unknown outcome %q", sanitize(in.Outcome, 32))
	}
	if in.Window == nil || in.Window.ID != req.ID {
		return nil, invalid("the window that is still open is not window %d", req.ID)
	}
	w := *in.Window
	if err := cleanWindow(&w); err != nil {
		return nil, err
	}
	out.Window = &w
	if len(in.Dialogs) > api.MaxOpenWindows || (in.Outcome == api.CloseDialog) != (len(in.Dialogs) > 0) {
		return nil, invalid("bad number of windows that appeared")
	}
	seen := map[uint32]bool{req.ID: true}
	for _, d := range in.Dialogs {
		if seen[d.ID] {
			return nil, invalid("window %d twice", d.ID)
		}
		seen[d.ID] = true
		if err := cleanWindow(&d); err != nil {
			return nil, err
		}
		out.Dialogs = append(out.Dialogs, d)
	}
	return out, nil
}

func validSignInStatus(in *api.SignInStatus, want string) (*api.SignInStatus, error) {
	if in.Name != want {
		return nil, invalid("reply is for user %q", sanitize(in.Name, 32))
	}
	switch in.State {
	case api.SignInOn, api.SignInOff, api.SignInChanged:
	default:
		return nil, invalid("bad sign-in state %q", sanitize(in.State, 32))
	}
	return &api.SignInStatus{Name: in.Name, State: in.State, PasswordIsSet: in.PasswordIsSet, Detail: sanitize(in.Detail, 512)}, nil
}
