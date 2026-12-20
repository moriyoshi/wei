package guest

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// fakeReg is a registry tree as the real one behaves for what the settings use: values have a type and bytes, names and keys
// do not care about case, a value that is not there is not an error to read or to delete, and a write makes its key.
type fakeReg struct {
	vals   map[string]regValue
	writes int
	// failSet makes a write of that value name fail.
	failSet map[string]error
}

func newFakeReg() *fakeReg { return &fakeReg{vals: map[string]regValue{}} }

func fakeKey(key, name string) string { return strings.ToLower(key) + "\x00" + strings.ToLower(name) }

func (f *fakeReg) Get(key, name string) (regValue, bool, error) {
	v, ok := f.vals[fakeKey(key, name)]
	v.Data = slices.Clone(v.Data)
	return v, ok, nil
}

func (f *fakeReg) Set(key, name string, v regValue) error {
	if err := f.failSet[strings.ToLower(name)]; err != nil {
		return err
	}
	f.writes++
	v.Data = slices.Clone(v.Data)
	f.vals[fakeKey(key, name)] = v
	return nil
}

func (f *fakeReg) Delete(key, name string) error {
	f.writes++
	delete(f.vals, fakeKey(key, name))
	return nil
}

func (f *fakeReg) snapshot() map[string]regValue {
	out := map[string]regValue{}
	for k, v := range f.vals {
		out[k] = regValue{Type: v.Type, Data: slices.Clone(v.Data)}
	}
	return out
}

type fakeWinSys struct {
	machine *fakeReg
	users   map[string]*fakeReg
	order   []string
	// failLoad makes the hive of a profile unloadable (a hive file that is locked).
	failLoad map[string]error
	winhttp  int // calls of SetWinHTTP
	counter  uint32
	env      int // broadcasts
}

func newFakeWinSys() *fakeWinSys {
	return &fakeWinSys{machine: newFakeReg(), users: map[string]*fakeReg{}, failLoad: map[string]error{}}
}

func (f *fakeWinSys) addUser(id string) *fakeReg {
	r := newFakeReg()
	f.users[id] = r
	f.order = append(f.order, id)
	return r
}

func (f *fakeWinSys) Machine() regStore { return f.machine }
func (f *fakeWinSys) Profiles() ([]string, error) {
	return slices.Clone(f.order), nil
}
func (f *fakeWinSys) WithUser(id string, fn func(regStore) error) error {
	if err := f.failLoad[id]; err != nil {
		return err
	}
	r, ok := f.users[id]
	if !ok {
		return errNoProfile
	}
	return fn(r)
}

// SetWinHTTP stands for the system call: it rewrites the machine's WinHttpSettings with something that has a counter that
// grows (the real value does) and is not a format the settings know.
func (f *fakeWinSys) SetWinHTTP(server, bypass string) error {
	f.winhttp++
	f.counter++
	b := binary.LittleEndian.AppendUint32([]byte("WH"), f.counter)
	b = append(b, server+"|"+bypass...)
	f.machine.vals[fakeKey(winHTTPKey, winHTTPValue)] = regValue{Type: regBinary, Data: b}
	return nil
}
func (f *fakeWinSys) EnvironmentChanged() { f.env++ }

func (f *fakeWinSys) writes() int {
	n := f.machine.writes + f.winhttp
	for _, u := range f.users {
		n += u.writes
	}
	return n
}

func (f *fakeWinSys) snapshot() map[string]map[string]regValue {
	out := map[string]map[string]regValue{"machine": f.machine.snapshot()}
	for id, u := range f.users {
		out[id] = u.snapshot()
	}
	return out
}

// a machine as an image leaves it, with one person's own settings: a proxy in an expandable string, automatic detection on in
// the connection blob, a bypass list that was never set, and a value of an odd type.
func richWinSys(t *testing.T) *fakeWinSys {
	t.Helper()
	f := newFakeWinSys()
	f.machine.vals[fakeKey(winEnvKey, "HTTP_PROXY")] = regString("http://old.example:1")
	f.machine.vals[fakeKey(winEnvKey, "Path")] = regValue{Type: 2, Data: []byte{'P', 0, 0, 0}}
	f.machine.vals[fakeKey(winHTTPKey, winHTTPValue)] = regValue{Type: regBinary, Data: []byte{0x28, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}}
	alice := f.addUser(".DEFAULT")
	alice.vals[fakeKey(winINetKey, "ProxyEnable")] = regDword(0)
	f.addUser("S-1-5-21-1-2-3-1001")
	u := f.users["S-1-5-21-1-2-3-1001"]
	u.vals[fakeKey(winINetKey, "ProxyEnable")] = regDword(0)
	u.vals[fakeKey(winINetKey, "ProxyServer")] = regValue{Type: 2, Data: regString("corp.example:8080").Data}
	u.vals[fakeKey(winINetKey, "Unrelated")] = regDword(7)
	blob := &connBlob{version: 0x46, counter: 9, flags: 0x0b, pac: "http://wpad.example/wpad.dat", tail: bytes.Repeat([]byte{0}, 32)}
	u.vals[fakeKey(winINetConn, winINetBlob)] = regValue{Type: regBinary, Data: blob.marshal()}
	f.addUser("S-1-5-21-1-2-3-1002") // signed out, nothing set
	f.addUser("Default")
	return f
}

func newWinSettings(t *testing.T, sys winEgressSys, dir string) *winEgressSettings {
	t.Helper()
	w := newWinEgressSettings(sys, dir)
	w.logf = t.Logf
	return w
}

func TestWinApplyWritesEveryPlaceAndRemovePutsBackExactly(t *testing.T) {
	f := richWinSys(t)
	before := f.snapshot()
	dir := t.TempDir()
	w := newWinSettings(t, f, dir)
	what, warn, err := w.Apply(api.EgressProxy{Port: 3128})
	if err != nil || len(warn) != 0 {
		t.Fatalf("%v %v", err, warn)
	}
	if !slices.ContainsFunc(what, func(s string) bool { return strings.HasPrefix(s, "WinHTTP") }) || !slices.ContainsFunc(what, func(s string) bool { return strings.Contains(s, "4 user profiles") }) {
		t.Errorf("what: %v", what)
	}
	m := f.machine
	if v, _, _ := m.Get(winEnvKey, "HTTPS_PROXY"); v.Type != regSZ || !v.equal(regString("http://127.0.0.1:3128")) {
		t.Errorf("HTTPS_PROXY %+v", v)
	}
	if v, _, _ := m.Get(winEnvKey, "no_proxy"); !v.equal(regString("localhost,127.0.0.0/8,::1")) {
		t.Errorf("NO_PROXY %+v", v)
	}
	if v, _, _ := m.Get(winEnvKey, "http_proxy"); !v.equal(regString("http://127.0.0.1:3128")) {
		t.Errorf("an existing HTTP_PROXY was not replaced: %+v", v)
	}
	if f.winhttp != 1 {
		t.Errorf("WinHTTP set %d times", f.winhttp)
	}
	for id, u := range f.users {
		if v, _, _ := u.Get(winINetKey, "ProxyEnable"); !v.equal(regDword(1)) {
			t.Errorf("%s ProxyEnable %+v", id, v)
		}
		if v, _, _ := u.Get(winINetKey, "ProxyServer"); !v.equal(regString("127.0.0.1:3128")) {
			t.Errorf("%s ProxyServer %+v", id, v)
		}
		if v, _, _ := u.Get(winINetKey, "ProxyOverride"); !v.equal(regString("localhost;127.*;[::1]")) {
			t.Errorf("%s ProxyOverride %+v", id, v)
		}
	}
	// The blob keeps what it had and says "a proxy"; a person whose settings had no blob does not get one made.
	v, _, _ := f.users["S-1-5-21-1-2-3-1001"].Get(winINetConn, winINetBlob)
	b, err := parseConnBlob(v.Data)
	if err != nil || b.flags != 0x03 || b.counter != 10 || b.version != 0x46 || b.proxy != "127.0.0.1:3128" || b.pac != "http://wpad.example/wpad.dat" || len(b.tail) != 32 {
		t.Errorf("blob %+v %v", b, err)
	}
	if _, ok, _ := f.users["Default"].Get(winINetConn, winINetBlob); ok {
		t.Error("a blob was made where there was none")
	}
	if f.users["S-1-5-21-1-2-3-1001"].vals[fakeKey(winINetKey, "Unrelated")].Data[0] != 7 {
		t.Error("an unrelated value changed")
	}
	if f.env == 0 {
		t.Error("the environment change was not announced")
	}

	if err := w.Remove(); err != nil {
		t.Fatal(err)
	}
	after := f.snapshot()
	if !mapsEqual(before, after) {
		t.Errorf("not as it was.\nbefore %v\nafter  %v", before, after)
	}
	if _, err := os.Stat(filepath.Join(dir, "egress-settings.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the record stays: %v", err)
	}
	// Taking away what is not there is nothing.
	if err := w.Remove(); err != nil {
		t.Error(err)
	}
}

func mapsEqual(a, b map[string]map[string]regValue) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok || !maps.EqualFunc(av, bv, func(x, y regValue) bool { return x.equal(y) }) {
			return false
		}
	}
	return true
}

func TestWinApplyIsIdempotentAcrossRestartsAndKeepsTheOriginal(t *testing.T) {
	f := richWinSys(t)
	before := f.snapshot()
	dir := t.TempDir()
	if _, _, err := newWinSettings(t, f, dir).Apply(api.EgressProxy{Port: 3128}); err != nil {
		t.Fatal(err)
	}
	rec1, _ := os.ReadFile(filepath.Join(dir, "egress-settings.json"))
	w0 := f.writes()

	// An agent that started again (a reboot, an upgrade) has no memory but the file.
	w2 := newWinSettings(t, f, dir)
	if _, _, err := w2.Apply(api.EgressProxy{Port: 3128}); err != nil {
		t.Fatal(err)
	}
	if f.writes() != w0 {
		t.Errorf("the second Apply wrote %d more times", f.writes()-w0)
	}
	if rec2, _ := os.ReadFile(filepath.Join(dir, "egress-settings.json")); !bytes.Equal(rec1, rec2) {
		t.Error("the record changed though nothing did")
	}

	// A new port: every place is brought up to date, the originals are not replaced by ours.
	if _, _, err := newWinSettings(t, f, dir).Apply(api.EgressProxy{Port: 4000, NoProxy: []string{"db", ".corp.example", "10.1.0.0/16", "bücher.example"}}); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := f.users["Default"].Get(winINetKey, "ProxyServer"); !v.equal(regString("127.0.0.1:4000")) {
		t.Errorf("%+v", v)
	}
	if v, _, _ := f.users["Default"].Get(winINetKey, "ProxyOverride"); !v.equal(regString("localhost;127.*;[::1];db;*.corp.example;10.1.0.0/16")) {
		t.Errorf("%q", string(v.Data))
	}
	v, _, _ := f.users["S-1-5-21-1-2-3-1001"].Get(winINetConn, winINetBlob)
	if b, err := parseConnBlob(v.Data); err != nil || b.counter != 10 || b.proxy != "127.0.0.1:4000" {
		t.Errorf("the blob's counter drifts: %+v %v", b, err)
	}
	if f.winhttp != 2 {
		t.Errorf("WinHTTP set %d times: once for each of two configurations", f.winhttp)
	}
	if err := newWinSettings(t, f, dir).Remove(); err != nil {
		t.Fatal(err)
	}
	if !mapsEqual(before, f.snapshot()) {
		t.Error("not as it was after a change of port and a restart")
	}
}

func TestWinRemoveLeavesWhatAPersonChanged(t *testing.T) {
	f := richWinSys(t)
	before := f.snapshot()
	w := newWinSettings(t, f, t.TempDir())
	if _, _, err := w.Apply(api.EgressProxy{Port: 3128}); err != nil {
		t.Fatal(err)
	}
	// Somebody changes the proxy by hand while the machine is in proxy mode.
	u := f.users["S-1-5-21-1-2-3-1001"]
	_ = u.Set(winINetKey, "ProxyServer", regString("mine.example:1"))
	if err := w.Remove(); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := u.Get(winINetKey, "ProxyServer"); !v.equal(regString("mine.example:1")) {
		t.Errorf("their change was undone: %q", string(v.Data))
	}
	// Everything else is as it was.
	delete(before["S-1-5-21-1-2-3-1001"], fakeKey(winINetKey, "ProxyServer"))
	after := f.snapshot()
	delete(after["S-1-5-21-1-2-3-1001"], fakeKey(winINetKey, "ProxyServer"))
	if !mapsEqual(before, after) {
		t.Error("something else was not put back")
	}
}

func TestWinAHiveThatCannotBeLoadedIsAWarningAndIsRetried(t *testing.T) {
	f := richWinSys(t)
	before := f.snapshot()
	f.failLoad["S-1-5-21-1-2-3-1002"] = errors.New("the hive file is in use")
	dir := t.TempDir()
	w := newWinSettings(t, f, dir)
	what, warn, err := w.Apply(api.EgressProxy{Port: 3128})
	if err != nil {
		t.Fatal(err)
	}
	if len(warn) != 1 || !strings.Contains(warn[0], "S-1-5-21-1-2-3-1002") || !strings.Contains(warn[0], "in use") {
		t.Errorf("warnings %v", warn)
	}
	if !slices.ContainsFunc(what, func(s string) bool { return strings.Contains(s, "3 user profiles") }) {
		t.Errorf("%v", what)
	}
	// Leaving proxy mode while it is still locked: the error says so, and what could be put back is.
	if err := w.Remove(); err != nil {
		t.Fatalf("a profile that was never written to needs nothing: %v", err)
	}
	if !mapsEqual(before, f.snapshot()) {
		t.Error("not as it was")
	}

	// A hive that fails on the way out is kept in the record and retried.
	if _, _, err := w.Apply(api.EgressProxy{Port: 3128}); err != nil {
		t.Fatal(err)
	}
	delete(f.failLoad, "S-1-5-21-1-2-3-1002")
	if _, _, err := w.Apply(api.EgressProxy{Port: 3128}); err != nil {
		t.Fatal(err)
	}
	f.failLoad["S-1-5-21-1-2-3-1002"] = errors.New("locked again")
	if err := w.Remove(); err == nil || !strings.Contains(err.Error(), "locked again") {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "egress-settings.json")); err != nil {
		t.Errorf("the record must stay while a place is not put back: %v", err)
	}
	delete(f.failLoad, "S-1-5-21-1-2-3-1002")
	if err := w.Remove(); err != nil {
		t.Fatal(err)
	}
	if !mapsEqual(before, f.snapshot()) {
		t.Error("not as it was after the retry")
	}
}

func TestWinAFailedWriteLeavesARecordThatPutsBack(t *testing.T) {
	f := richWinSys(t)
	before := f.snapshot()
	f.machine.failSet = map[string]error{"https_proxy": errors.New("access denied")}
	w := newWinSettings(t, f, t.TempDir())
	_, _, err := w.Apply(api.EgressProxy{Port: 3128})
	if err == nil || !strings.Contains(err.Error(), "HTTPS_PROXY") || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("%v", err)
	}
	f.machine.failSet = nil
	if err := w.Remove(); err != nil {
		t.Fatal(err)
	}
	if !mapsEqual(before, f.snapshot()) {
		t.Error("not as it was")
	}
}

func TestWinAProfileThatWasDeletedIsForgotten(t *testing.T) {
	f := richWinSys(t)
	dir := t.TempDir()
	w := newWinSettings(t, f, dir)
	if _, _, err := w.Apply(api.EgressProxy{Port: 3128}); err != nil {
		t.Fatal(err)
	}
	delete(f.users, "S-1-5-21-1-2-3-1002")
	f.order = slices.DeleteFunc(f.order, func(s string) bool { return s == "S-1-5-21-1-2-3-1002" })
	if _, _, err := w.Apply(api.EgressProxy{Port: 3128}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "egress-settings.json"))
	if strings.Contains(string(b), "1002") {
		t.Error("the record still has the deleted profile")
	}
	if err := w.Remove(); err != nil {
		t.Fatal(err)
	}
}

func TestWinAStateOfAnotherFormatIsLeftAlone(t *testing.T) {
	f := richWinSys(t)
	before := f.snapshot()
	dir := t.TempDir()
	for _, content := range []string{`{"v":99,"saved":[]}`, `not json`} {
		if err := os.WriteFile(filepath.Join(dir, "egress-settings.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		w := newWinSettings(t, f, dir)
		if _, _, err := w.Apply(api.EgressProxy{Port: 3128}); err == nil {
			t.Errorf("%s: applied over a record that is not understood", content)
		}
		if err := w.Remove(); err == nil {
			t.Errorf("%s: removed", content)
		}
		if !mapsEqual(before, f.snapshot()) {
			t.Errorf("%s: something was written", content)
		}
	}
}

func TestWinNothingToDoOnAMachineWithNoHives(t *testing.T) {
	f := newFakeWinSys()
	w := newWinSettings(t, f, t.TempDir())
	what, _, err := w.Apply(api.EgressProxy{Port: 3128})
	if err != nil || len(what) != 2 {
		t.Fatalf("%v %v", what, err)
	}
	if err := w.Remove(); err != nil {
		t.Fatal(err)
	}
	if len(f.machine.vals) != 0 {
		t.Errorf("left: %v", f.machine.vals)
	}
}

func TestRegValueEncodings(t *testing.T) {
	v := regString("Aé\U0001F600")
	want := []byte{'A', 0, 0xe9, 0, 0x3d, 0xd8, 0x00, 0xde, 0, 0}
	if v.Type != regSZ || !bytes.Equal(v.Data, want) {
		t.Errorf("%x", v.Data)
	}
	if d := regDword(0x01020304); d.Type != regDWord || !bytes.Equal(d.Data, []byte{4, 3, 2, 1}) {
		t.Errorf("%x", d.Data)
	}
}

func TestConnBlobRoundTripAndRefusals(t *testing.T) {
	// The layout as found in real values: version, counter, flags, then three strings with a length, then 32 zero bytes.
	raw := []byte{0x46, 0, 0, 0, 0x03, 0, 0, 0, 0x03, 0, 0, 0}
	raw = append(raw, 0x0e, 0, 0, 0)
	raw = append(raw, "127.0.0.1:3128"...)
	raw = append(raw, 0x07, 0, 0, 0)
	raw = append(raw, "<local>"...)
	raw = append(raw, 0, 0, 0, 0)
	raw = append(raw, make([]byte, 32)...)
	b, err := parseConnBlob(raw)
	if err != nil || b.version != 0x46 || b.counter != 3 || b.flags != 3 || b.proxy != "127.0.0.1:3128" || b.bypass != "<local>" || b.pac != "" || len(b.tail) != 32 {
		t.Fatalf("%+v %v", b, err)
	}
	if !bytes.Equal(b.marshal(), raw) {
		t.Errorf("round trip: %x", b.marshal())
	}
	n := b.withProxy("127.0.0.1:1", "x")
	if n.counter != 4 || n.flags != 3 || n.proxy != "127.0.0.1:1" || n.bypass != "x" || !bytes.Equal(n.tail, b.tail) {
		t.Errorf("%+v", n)
	}
	// "Detect automatically" and a script address are switched off; flags nobody here knows stay.
	if d := (&connBlob{flags: 0x0d | 0x100}).withProxy("a:1", ""); d.flags != 0x103 {
		t.Errorf("flags %#x", d.flags)
	}
	for name, bad := range map[string][]byte{
		"short":        raw[:20],
		"cut string":   raw[:30],
		"huge string":  append(append([]byte(nil), raw[:12]...), 0xff, 0xff, 0xff, 0x7f, 'a', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0),
		"negative len": append(append([]byte(nil), raw[:12]...), 0xff, 0xff, 0xff, 0xff, 'a', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0),
	} {
		if _, err := parseConnBlob(bad); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestBlobThatDoesNotParseIsNotTouched(t *testing.T) {
	f := newFakeWinSys()
	u := f.addUser("S-1-5-21-9-9-9-1000")
	odd := regValue{Type: regBinary, Data: []byte{1, 2, 3}}
	u.vals[fakeKey(winINetConn, winINetBlob)] = odd
	w := newWinSettings(t, f, t.TempDir())
	_, warn, err := w.Apply(api.EgressProxy{Port: 3128})
	if err != nil {
		t.Fatal(err)
	}
	if len(warn) != 1 || !strings.Contains(warn[0], winINetBlob) {
		t.Errorf("%v", warn)
	}
	if v, _, _ := u.Get(winINetConn, winINetBlob); !v.equal(odd) {
		t.Error("the blob was changed")
	}
}

func TestWinBypass(t *testing.T) {
	got := strings.Join(winBypass(api.EgressProxy{Port: 3128, NoProxy: []string{"localhost", "127.0.0.0/8", ".a.example", "b.example", "ü.example"}}), ";")
	if got != "localhost;127.*;[::1];*.a.example;b.example" {
		t.Error(got)
	}
}

// ---- the table of connections ----

func tcp4Row(local netip.AddrPort, remote netip.AddrPort, pid uint32) []byte {
	b := make([]byte, 24)
	binary.LittleEndian.PutUint32(b[0:], 5) // established
	copy(b[4:], local.Addr().AsSlice())
	b[8], b[9] = byte(local.Port()>>8), byte(local.Port())
	copy(b[12:], remote.Addr().AsSlice())
	b[16], b[17] = byte(remote.Port()>>8), byte(remote.Port())
	binary.LittleEndian.PutUint32(b[20:], pid)
	return b
}

func tcp6Row(local netip.AddrPort, remote netip.AddrPort, pid uint32) []byte {
	b := make([]byte, 56)
	copy(b[0:], local.Addr().AsSlice())
	b[20], b[21] = byte(local.Port()>>8), byte(local.Port())
	copy(b[24:], remote.Addr().AsSlice())
	b[44], b[45] = byte(remote.Port()>>8), byte(remote.Port())
	binary.LittleEndian.PutUint32(b[48:], 5)
	binary.LittleEndian.PutUint32(b[52:], pid)
	return b
}

func table(rows ...[]byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(rows)))
	for _, r := range rows {
		b = append(b, r...)
	}
	return b
}

func TestTCPTableFindsTheOwnerOfTheClientsEnd(t *testing.T) {
	proxy := netip.MustParseAddrPort("127.0.0.1:3128")
	client := netip.MustParseAddrPort("127.0.0.1:50321")
	other := netip.MustParseAddrPort("127.0.0.1:50322")
	rows := parseTCPTable(table(
		tcp4Row(proxy, client, 4),    // the agent's end of the same connection
		tcp4Row(other, proxy, 7001),  // another client
		tcp4Row(client, proxy, 6120), // the one asked about
		tcp4Row(netip.MustParseAddrPort("10.0.0.5:50321"), proxy, 9),
	), false)
	if len(rows) != 4 || rows[2].PID != 6120 || rows[2].LocalPort != 50321 || rows[2].Remote != proxy.Addr() {
		t.Fatalf("%+v", rows)
	}
	if pid := ownerOfConnection(rows, client, proxy); pid != 6120 {
		t.Errorf("owner %d", pid)
	}
	if pid := ownerOfConnection(rows, netip.MustParseAddrPort("127.0.0.1:1"), proxy); pid != 0 {
		t.Errorf("owner %d of a connection that is not there", pid)
	}
	// An address that arrives mapped into IPv6 is the IPv4 one.
	mapped := netip.AddrPortFrom(netip.AddrFrom16(client.Addr().As16()), client.Port())
	if pid := ownerOfConnection(rows, mapped, proxy); pid != 6120 {
		t.Errorf("mapped: %d", pid)
	}

	p6 := netip.MustParseAddrPort("[::1]:3128")
	c6 := netip.MustParseAddrPort("[::1]:51000")
	rows6 := parseTCPTable(table(tcp6Row(p6, c6, 4), tcp6Row(c6, p6, 812)), true)
	if len(rows6) != 2 || ownerOfConnection(rows6, c6, p6) != 812 {
		t.Errorf("%+v", rows6)
	}
	// A table that is cut, or says more rows than it has, gives the rows it has.
	whole := table(tcp4Row(client, proxy, 6120))
	if r := parseTCPTable(whole[:20], false); len(r) != 0 {
		t.Errorf("%+v", r)
	}
	over := slices.Clone(whole)
	over[0] = 9
	if r := parseTCPTable(over, false); len(r) != 1 {
		t.Errorf("%+v", r)
	}
	if r := parseTCPTable(nil, false); r != nil {
		t.Error("rows from nothing")
	}
}

func TestCleanProgramText(t *testing.T) {
	if got := cleanProgramText("  na\x01me\x7f.exe ", 64); got != "na?me?.exe" {
		t.Error(got)
	}
	if got := cleanProgramText(strings.Repeat("a", 100), 10); len(got) != 10 {
		t.Error(got)
	}
	_ = fmt.Sprint
}
