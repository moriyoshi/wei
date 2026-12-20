package guest

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// The settings of the proxy in a Windows machine (design: .agents/docs/design/egress.md, "Guests"). The logic is here and has no
// build tag, so that a test on any system runs it against a fake registry; the registry and the system calls it stands on are
// in egress_settings_windows.go (winEgressSys).
//
// What makes the programs of a Windows machine use the proxy:
//
//   - WinHTTP, the machine's: services, .NET, PowerShell's Invoke-WebRequest in some versions, Windows Update. Set through the
//     documented function WinHttpSetDefaultProxyConfiguration; the registry value it writes (WinHttpSettings, a binary blob
//     with no public format) is only ever read and put back byte for byte.
//   - WinINet, the user's: Edge, Chrome, Internet Explorer's engine, and everything that asks "the system's proxy". It lives in
//     each user's hive (ProxyEnable, ProxyServer, ProxyOverride, and the connection blob DefaultConnectionSettings). The agent
//     is a service of SYSTEM and has no hive of its own for the users, so it writes into the hive of every profile: the loaded
//     ones (HKEY_USERS\<SID>, and .DEFAULT, the SYSTEM account's), the ones of users who are signed out (their NTUSER.DAT,
//     loaded for a moment), and the Default profile, which new users start from.
//   - HTTP_PROXY, HTTPS_PROXY and NO_PROXY in the machine's environment (the Session Manager's Environment key), for Go,
//     Python, Node, curl, git and the rest.
//
// Before the first value of each place is written, what was there (or that nothing was) is saved in a file in the agent's state
// folder; Remove puts it back, and only if the value is still the one the agent wrote (a person who changed it in the meantime
// keeps their change). Apply may be run any number of times, by a restarted or an upgraded agent too: a place that has a saved
// record keeps its original and is only brought to what is wanted now.

// regValue is a registry value as it is stored.
type regValue struct {
	Type uint32 `json:"type"`
	Data []byte `json:"data"`
}

const (
	regSZ     uint32 = 1
	regBinary uint32 = 3
	regDWord  uint32 = 4
)

func (v regValue) equal(o regValue) bool { return v.Type == o.Type && bytes.Equal(v.Data, o.Data) }

func regString(s string) regValue {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 0, 2*len(u)+2)
	for _, c := range u {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return regValue{Type: regSZ, Data: append(b, 0, 0)}
}

func regDword(n uint32) regValue {
	return regValue{Type: regDWord, Data: binary.LittleEndian.AppendUint32(nil, n)}
}

// regStore is a registry tree: the machine's (HKEY_LOCAL_MACHINE) or one user's hive.
type regStore interface {
	// Get reads a value; a key or a value that is not there is (zero, false, nil).
	Get(key, name string) (regValue, bool, error)
	// Set writes a value, making the key if it is not there.
	Set(key, name string, v regValue) error
	// Delete removes a value; one that is not there is not an error.
	Delete(key, name string) error
}

// winEgressSys is what the settings need of Windows.
type winEgressSys interface {
	Machine() regStore
	// Profiles lists the user hives: ".DEFAULT" (the SYSTEM account's), the SIDs of the profiles that exist, and "Default" (the
	// profile that new users start from).
	Profiles() ([]string, error)
	// WithUser calls fn with the hive of a profile, loading it from its file when nobody has it loaded, and unloading it again.
	WithUser(id string, fn func(regStore) error) error
	// SetWinHTTP sets the machine's default WinHTTP proxy (WinHttpSetDefaultProxyConfiguration).
	SetWinHTTP(server, bypass string) error
	// EnvironmentChanged tells the programs that can hear it that the machine's environment changed (WM_SETTINGCHANGE).
	EnvironmentChanged()
}

const (
	winEnvKey      = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`
	winHTTPKey     = `SOFTWARE\Microsoft\Windows\CurrentVersion\Internet Settings\Connections`
	winHTTPValue   = "WinHttpSettings"
	winINetKey     = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	winINetConn    = winINetKey + `\Connections`
	winINetBlob    = "DefaultConnectionSettings"
	winScopeSystem = "machine"
	winStateFormat = 1
)

// winSaved is one place that the agent wrote: what was there before, and what the agent left.
type winSaved struct {
	Scope   string    `json:"scope"` // "machine", or the id of a user hive
	Key     string    `json:"key"`
	Name    string    `json:"name"`
	Existed bool      `json:"existed"`
	Before  regValue  `json:"before"`
	Wrote   *regValue `json:"wrote,omitempty"` // nil: not known yet (WinHTTP, between the intent and the call)
	Param   string    `json:"param,omitempty"` // what WinHTTP was asked for
}

func (s *winSaved) is(scope, key, name string) bool {
	return s.Scope == scope && strings.EqualFold(s.Key, key) && strings.EqualFold(s.Name, name)
}

type winState struct {
	V     int         `json:"v"`
	Saved []*winSaved `json:"saved"`
}

func (st *winState) find(scope, key, name string) *winSaved {
	for _, s := range st.Saved {
		if s.is(scope, key, name) {
			return s
		}
	}
	return nil
}

func (st *winState) drop(s *winSaved) {
	for i, o := range st.Saved {
		if o == s {
			st.Saved = append(st.Saved[:i], st.Saved[i+1:]...)
			return
		}
	}
}

type winEgressSettings struct {
	sys  winEgressSys
	path string // the state file
	logf func(format string, a ...any)
}

func newWinEgressSettings(sys winEgressSys, stateDir string) *winEgressSettings {
	return &winEgressSettings{sys: sys, path: filepath.Join(stateDir, "egress-settings.json"), logf: log.Printf}
}

func (w *winEgressSettings) load() (*winState, error) {
	b, err := os.ReadFile(w.path)
	if errors.Is(err, os.ErrNotExist) {
		return &winState{V: winStateFormat}, nil
	}
	if err != nil {
		return nil, err
	}
	var st winState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("%s is not readable (%v): what the agent saved of the proxy settings can't be put back until it is repaired", w.path, err)
	}
	if st.V != winStateFormat {
		return nil, fmt.Errorf("%s is of format %d, which this agent does not know: it leaves the proxy settings as they are", w.path, st.V)
	}
	return &st, nil
}

func (w *winEgressSettings) save(st *winState) error {
	if len(st.Saved) == 0 {
		if err := os.Remove(w.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeFileAtomic(w.path, b, 0o600)
}

// winBypass is what programs must not send to the proxy, in the form of WinHTTP and WinINet: a list with semicolons, host
// names with * for a part, and addresses ([::1] with its brackets).
func winBypass(p api.EgressProxy) []string {
	out := []string{"localhost", "127.*", "[::1]"}
	for _, e := range noProxyList(p) {
		if e == "localhost" || e == "127.0.0.0/8" || e == "::1" {
			continue
		}
		if strings.HasPrefix(e, ".") {
			e = "*" + e
		}
		ascii := true
		for i := 0; i < len(e); i++ {
			ascii = ascii && e[i] > 0x20 && e[i] < 0x7f && e[i] != ';'
		}
		if !ascii {
			continue
		}
		out = append(out, e)
	}
	return out
}

// Apply brings every place to what the proxy needs, saving what was there first.
func (w *winEgressSettings) Apply(p api.EgressProxy) ([]string, []string, error) {
	st, err := w.load()
	if err != nil {
		return nil, nil, err
	}
	server := "127.0.0.1:" + strconv.Itoa(p.Port)
	url := "http://" + server
	bypass := strings.Join(winBypass(p), ";")
	var what, warn []string
	var errs []error

	// The machine: the environment, and WinHTTP.
	m := w.sys.Machine()
	envChanged, envOK := false, true
	for _, kv := range [][2]string{{"HTTP_PROXY", url}, {"HTTPS_PROXY", url}, {"NO_PROXY", strings.Join(noProxyList(p), ",")}} {
		_, ch, err := w.put(st, winScopeSystem, m, winEnvKey, kv[0], regString(kv[1]))
		if err != nil {
			errs = append(errs, fmt.Errorf("environment %s: %w", kv[0], err))
			envOK = false
			continue
		}
		envChanged = envChanged || ch
	}
	if envOK {
		what = append(what, "machine environment (HTTP_PROXY, HTTPS_PROXY, NO_PROXY)")
	}
	if envChanged {
		w.sys.EnvironmentChanged()
	}
	if err := w.putWinHTTP(st, m, server, bypass); err != nil {
		errs = append(errs, fmt.Errorf("WinHTTP: %w", err))
	} else {
		what = append(what, "WinHTTP (machine)")
	}

	// The users: WinINet, in the hive of each profile.
	profiles, err := w.sys.Profiles()
	if err != nil {
		errs = append(errs, fmt.Errorf("the user profiles: %w", err))
	}
	done := 0
	for _, id := range profiles {
		err := w.sys.WithUser(id, func(s regStore) error { return w.putUser(st, id, s, server, bypass) })
		if err != nil {
			warn = append(warn, fmt.Sprintf("WinINet, profile %s: %v", id, err))
			continue
		}
		done++
	}
	if done > 0 {
		what = append(what, fmt.Sprintf("WinINet (%d user profiles)", done))
	}

	// What an earlier run wrote into the hive of a profile that has been deleted went with it.
	if profiles != nil {
		for _, s := range append([]*winSaved(nil), st.Saved...) {
			if !w.scopeMentioned(profiles, s.Scope) {
				st.drop(s)
			}
		}
	}
	if err := w.save(st); err != nil {
		errs = append(errs, fmt.Errorf("keep what was there: %w", err))
	}
	if len(what) == 0 && len(errs) == 0 {
		warn = append(warn, "no place to write the proxy settings was found")
	}
	return what, warn, errors.Join(errs...)
}

func (w *winEgressSettings) scopeMentioned(profiles []string, scope string) bool {
	if scope == winScopeSystem {
		return true
	}
	for _, p := range profiles {
		if p == scope {
			return true
		}
	}
	return false
}

// put makes one value what is wanted. The first time, what was there is saved first (and the intent with it, so that a crash
// between the two steps leaves a record that Remove understands).
func (w *winEgressSettings) put(st *winState, scope string, s regStore, key, name string, want regValue) (*winSaved, bool, error) {
	cur, ok, err := s.Get(key, name)
	if err != nil {
		return nil, false, err
	}
	rec := st.find(scope, key, name)
	if rec == nil {
		rec = &winSaved{Scope: scope, Key: key, Name: name, Existed: ok, Before: cur}
		st.Saved = append(st.Saved, rec)
	}
	if rec.Wrote == nil || !rec.Wrote.equal(want) {
		w2 := want
		rec.Wrote = &w2
		if err := w.save(st); err != nil {
			return rec, false, fmt.Errorf("keep what was there: %w", err)
		}
	}
	if ok && cur.equal(want) {
		return rec, false, nil
	}
	if err := s.Set(key, name, want); err != nil {
		return rec, false, err
	}
	return rec, true, nil
}

// putWinHTTP sets the machine's WinHTTP proxy through the system's function, after saving the raw value that was there.
func (w *winEgressSettings) putWinHTTP(st *winState, m regStore, server, bypass string) error {
	cur, ok, err := m.Get(winHTTPKey, winHTTPValue)
	if err != nil {
		return err
	}
	rec := st.find(winScopeSystem, winHTTPKey, winHTTPValue)
	if rec == nil {
		rec = &winSaved{Scope: winScopeSystem, Key: winHTTPKey, Name: winHTTPValue, Existed: ok, Before: cur}
		st.Saved = append(st.Saved, rec)
		if err := w.save(st); err != nil {
			return fmt.Errorf("keep what was there: %w", err)
		}
	}
	param := server + "|" + bypass
	if rec.Wrote != nil && rec.Param == param && ok && cur.equal(*rec.Wrote) {
		return nil
	}
	if err := w.sys.SetWinHTTP(server, bypass); err != nil {
		return err
	}
	now, ok, err := m.Get(winHTTPKey, winHTTPValue)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("WinHTTP took the setting but the registry has no value for it")
	}
	rec.Wrote, rec.Param = &now, param
	return w.save(st)
}

// putUser sets WinINet in one hive.
func (w *winEgressSettings) putUser(st *winState, id string, s regStore, server, bypass string) error {
	for _, kv := range []struct {
		name string
		v    regValue
	}{{"ProxyEnable", regDword(1)}, {"ProxyServer", regString(server)}, {"ProxyOverride", regString(bypass)}} {
		if _, _, err := w.put(st, id, s, winINetKey, kv.name, kv.v); err != nil {
			return fmt.Errorf("%s: %w", kv.name, err)
		}
	}
	// The connection blob, when there is one and it is the shape that is known: WinINet reads it before the three values
	// above, and it carries "automatically detect" and a script address, which an isolated machine can't use.
	cur, ok, err := s.Get(winINetConn, winINetBlob)
	if err != nil || !ok || cur.Type != regBinary {
		return err
	}
	base := cur
	if rec := st.find(id, winINetConn, winINetBlob); rec != nil && rec.Wrote != nil && cur.equal(*rec.Wrote) {
		base = rec.Before // our own value: work from the original, so that the counter does not grow on each run
	}
	blob, err := parseConnBlob(base.Data)
	if err != nil {
		return fmt.Errorf("%s: %w (left as it is)", winINetBlob, err)
	}
	_, _, err = w.put(st, id, s, winINetConn, winINetBlob, regValue{Type: regBinary, Data: blob.withProxy(server, bypass).marshal()})
	return err
}

// Remove puts back what Apply found. A place that has changed since the agent wrote it is left as it is.
func (w *winEgressSettings) Remove() error {
	st, err := w.load()
	if err != nil {
		return err
	}
	var errs []error
	envChanged := false
	byScope := map[string][]*winSaved{}
	var order []string
	for _, s := range st.Saved {
		if _, ok := byScope[s.Scope]; !ok {
			order = append(order, s.Scope)
		}
		byScope[s.Scope] = append(byScope[s.Scope], s)
	}
	for _, scope := range order {
		recs := byScope[scope]
		restore := func(s regStore) error {
			var errs []error
			for _, r := range recs {
				changed, err := w.restoreOne(s, r)
				if err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", r.Name, err))
					continue
				}
				envChanged = envChanged || (changed && r.Key == winEnvKey)
				st.drop(r)
			}
			return errors.Join(errs...)
		}
		var err error
		if scope == winScopeSystem {
			err = restore(w.sys.Machine())
		} else {
			err = w.sys.WithUser(scope, restore)
			if err != nil && errors.Is(err, errNoProfile) {
				// The profile is gone, and what was written went with it.
				for _, r := range recs {
					st.drop(r)
				}
				err = nil
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", scope, err))
		}
	}
	if err := w.save(st); err != nil {
		errs = append(errs, err)
	}
	if envChanged {
		w.sys.EnvironmentChanged()
	}
	return errors.Join(errs...)
}

// errNoProfile is the answer of WithUser for a hive that does not exist any more.
var errNoProfile = errors.New("the profile does not exist")

func (w *winEgressSettings) restoreOne(s regStore, r *winSaved) (changed bool, err error) {
	cur, ok, err := s.Get(r.Key, r.Name)
	if err != nil {
		return false, err
	}
	switch {
	case r.Wrote != nil && ok && cur.equal(*r.Wrote):
		if r.Existed {
			return true, s.Set(r.Key, r.Name, r.Before)
		}
		return true, s.Delete(r.Key, r.Name)
	case ok == r.Existed && (!ok || cur.equal(r.Before)):
		return false, nil // as it was
	}
	w.logf("egress: %s of %s was changed after the agent wrote it: left as it is", r.Name, r.Scope)
	return false, nil
}

// ---- the connection blob ----

// connBlob is the "connection settings" value of WinINet (DefaultConnectionSettings, and WinHTTP's own is of the same family):
// a version, a counter that grows with each change, flags (1 direct, 2 proxy, 4 script address, 8 detect automatically), then
// three strings (the proxy, what bypasses it, the script address) each with a four-byte length in front, then bytes that the
// agent keeps as they are. Microsoft has not published it; this is what is known from reading real values. A value that does
// not parse is never changed.
type connBlob struct {
	version uint32
	counter uint32
	flags   uint32
	proxy   string
	bypass  string
	pac     string
	tail    []byte
}

const connBlobMaxString = 4096

func parseConnBlob(b []byte) (*connBlob, error) {
	if len(b) < 24 {
		return nil, errors.New("the connection settings are shorter than any known form")
	}
	c := &connBlob{
		version: binary.LittleEndian.Uint32(b[0:]),
		counter: binary.LittleEndian.Uint32(b[4:]),
		flags:   binary.LittleEndian.Uint32(b[8:]),
	}
	off := 12
	str := func() (string, error) {
		if off+4 > len(b) {
			return "", errors.New("the connection settings end inside a length")
		}
		n := int(binary.LittleEndian.Uint32(b[off:]))
		off += 4
		if n < 0 || n > connBlobMaxString || off+n > len(b) {
			return "", errors.New("the connection settings have a string that does not fit")
		}
		s := string(b[off : off+n])
		off += n
		return s, nil
	}
	var err error
	if c.proxy, err = str(); err != nil {
		return nil, err
	}
	if c.bypass, err = str(); err != nil {
		return nil, err
	}
	if c.pac, err = str(); err != nil {
		return nil, err
	}
	c.tail = append([]byte(nil), b[off:]...)
	return c, nil
}

func (c *connBlob) marshal() []byte {
	b := binary.LittleEndian.AppendUint32(nil, c.version)
	b = binary.LittleEndian.AppendUint32(b, c.counter)
	b = binary.LittleEndian.AppendUint32(b, c.flags)
	for _, s := range []string{c.proxy, c.bypass, c.pac} {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(s)))
		b = append(b, s...)
	}
	return append(b, c.tail...)
}

// withProxy is the blob that uses a manual proxy: the proxy and direct flags on (as the settings page of Windows writes them),
// "detect automatically" and "use a script" off, the counter one more, everything else as it was.
func (c *connBlob) withProxy(server, bypass string) *connBlob {
	n := *c
	n.flags = (c.flags &^ 0x0c) | 0x03
	n.counter = c.counter + 1
	n.proxy, n.bypass = server, bypass
	return &n
}
