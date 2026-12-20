package guest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/agent/api"
)

// The machine's own certificates, the machine's end: the agent makes a key here, sends the `certs` plugin a certificate request over the
// plugin's relay, writes what comes back and keeps it fresh. The key is made in the machine and never leaves it; the plugin decides the names
// from the machine's grant and not from the request, and checks every field of it (docs/egress.md, "Certificates for the machines").
//
// What the agent keeps up to date is a record per certificate in <state>/certs/NAME.json (root's, mode 0600): the names, the folder, the
// reload command and when it ends. `wei-agent cert get` writes the record and makes the first certificate; the running agent renews each
// when 2/3 of its life has gone, makes the files again when they are gone (the default folder is on tmpfs), makes it again at once (and runs the
// reload command) when the plugin says it was revoked because the environment CA was made again, and removes what the plugin says was revoked
// for another reason or no longer granted.

const (
	// certsTick is how often the agent looks at its records (and asks the plugin whether any was revoked).
	certsTick = 30 * time.Second
	// certsRetry is how long the agent waits after a failure before it tries again.
	certsRetry = 5 * time.Minute
	// certsMaxAnswer bounds what the plugin's answer may be.
	certsMaxAnswer = 1 << 20
	// certsHookTimeout bounds the reload command.
	certsHookTimeout = 60 * time.Second
	// certsHookOutput is how much of the reload command's output is kept in the record when it fails.
	certsHookOutput = 512
	// MaxCertRecords bounds what one machine keeps up to date.
	maxCertRecords = 64
)

// certNameRe is what a certificate is called in the machine (the name of its record and of its folder).
var certNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?$`)

// CheckCertName says why a name can't be a certificate's.
func CheckCertName(n string) error {
	if !certNameRe.MatchString(n) || strings.Contains(n, "..") {
		return fmt.Errorf("%q is not a certificate's name: lower-case letters, digits, dots, dashes and underscores, 1 to 63 characters, starting and ending with a letter or digit", n)
	}
	return nil
}

// certRecord is what the agent keeps of one certificate.
type certRecord struct {
	Name     string    `json:"name"`
	Names    []string  `json:"names"` // the names in the request (as the plugin will check them)
	Dir      string    `json:"dir"`   // where the files are
	Owner    string    `json:"owner,omitempty"`
	Reload   string    `json:"reload,omitempty"`
	Client   bool      `json:"client_auth,omitempty"`
	Serial   string    `json:"serial,omitempty"`
	NotAfter time.Time `json:"not_after,omitempty"`
	// NotBefore is when the certificate begins (the plugin dates it a few hours back); renewal is counted from it.
	NotBefore time.Time `json:"not_before,omitempty"`
	// Error is why the last attempt failed ("" when it did not); Tried is when.
	Error string    `json:"error,omitempty"`
	Tried time.Time `json:"tried,omitempty"`
}

// renewAt is when the certificate is made again: 2/3 of its life after it began.
func (r *certRecord) renewAt() time.Time {
	life := r.NotAfter.Sub(r.NotBefore)
	return r.NotBefore.Add(life * api.CertsRenewAfterNum / api.CertsRenewAfterDen)
}

type certAsk func(ctx context.Context, method, path string, body []byte) (status int, answer []byte, err error)

// certHook runs the reload command and returns its (cut) output.
type certHook func(ctx context.Context, script string, env []string) (string, error)

// certManager is the machine's certificates. It is used by the running agent (run) and by the command (get, list, remove): both change the
// records under the lock of the records' folder, so that one never undoes the other.
type certManager struct {
	dir    string // <state>/certs
	runDir string // the default folder of the files
	now    func() time.Time
	ask    certAsk
	hook   certHook
	log    *log.Logger
	// chown gives a file to a user (tests do not run as root).
	chown func(path, owner string) error
	// tick_ is how often run looks at the records (0: certsTick).
	tick_ time.Duration
}

func newCertManager(stateDir, runDir string, ask certAsk, lg *log.Logger) *certManager {
	if runDir == "" {
		runDir = api.CertsRunDir
	}
	return &certManager{dir: filepath.Join(stateDir, api.CertsStateName), runDir: runDir, now: time.Now, ask: ask, hook: runCertHook, log: lg, chown: chownTo}
}

func (m *certManager) logf(f string, a ...any) {
	if m.log != nil {
		m.log.Printf("certs: "+f, a...)
	}
}

func (m *certManager) path(name string) string { return filepath.Join(m.dir, name+".json") }

// load reads the records (not under the lock: a record is replaced whole, by a rename).
func (m *certManager) load() ([]*certRecord, error) {
	es, err := os.ReadDir(m.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*certRecord
	for _, e := range es {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		if CheckCertName(name) != nil {
			continue
		}
		r, err := m.read(name)
		if err != nil {
			m.logf("the record of %s can't be read: %v", name, err)
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *certManager) read(name string) (*certRecord, error) {
	b, err := os.ReadFile(m.path(name))
	if err != nil {
		return nil, err
	}
	var r certRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	if r.Name != name || r.Dir == "" || len(r.Names) == 0 {
		return nil, errors.New("not a record of this agent")
	}
	return &r, nil
}

func (m *certManager) save(r *certRecord) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeCertFile(m.path(r.Name), b, 0o600, nil)
}

// writeCertFile writes the file beside its place and renames it over it, so a reader never sees half of it. chown, when set, runs on the
// new file before it is put in place.
func writeCertFile(path string, data []byte, mode os.FileMode, chown func(string) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if chown != nil {
		if err := chown(tmp); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// ---- the plugin ----

// relayAsk is how the agent reaches the plugin: its relay's socket in the machine (root can open it whoever it is for).
func relayAsk(socket string) certAsk {
	return func(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
		// The relay opens at most a burst of connections and then a few each second, and closes the ones it refuses: a connection that is
		// closed with no answer is asked again, a little later, twice.
		var st int
		var b []byte
		var err error
		for try := 0; try < 3; try++ {
			if try > 0 {
				select {
				case <-ctx.Done():
					return 0, nil, ctx.Err()
				case <-time.After(time.Duration(try) * time.Second):
				}
			}
			if st, b, err = relayAskOnce(ctx, socket, method, path, body); err == nil || errors.Is(err, errNoSocket) {
				break
			}
		}
		return st, b, err
	}
}

var errNoSocket = errors.New("no socket")

func relayAskOnce(ctx context.Context, socket, method, path string, body []byte) (int, []byte, error) {
	d := net.Dialer{Timeout: 10 * time.Second}
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return 0, nil, fmt.Errorf("the plugin %s is not reachable here (it has a socket in a machine of an environment where it is turned on): %w", api.CertsPlugin, errors.Join(errNoSocket, err))
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(60 * time.Second))
	req, err := http.NewRequest(method, "http://plugin"+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.ContentLength = int64(len(body))
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Connection", "close")
	if err := req.Write(c); err != nil {
		return 0, nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		return 0, nil, fmt.Errorf("no answer from the plugin: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, certsMaxAnswer+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if len(b) > certsMaxAnswer {
		return resp.StatusCode, nil, errors.New("the plugin's answer is too long")
	}
	return resp.StatusCode, b, nil
}

// refusal is what the plugin said when it refused, in its words.
func certRefusal(status int, b []byte) error {
	var e struct {
		Error string `json:"error"`
		Field string `json:"field"`
	}
	_ = json.Unmarshal(b, &e)
	msg := cleanReply(e.Error)
	if msg == "" {
		msg = http.StatusText(status)
	}
	if e.Field != "" {
		msg = cleanReply(e.Field) + ": " + msg
	}
	return fmt.Errorf("the plugin refused (HTTP %d): %s", status, msg)
}

// mine asks the plugin what it knows of this machine.
func (m *certManager) mine(ctx context.Context) (provapi.CertMine, error) {
	st, b, err := m.ask(ctx, http.MethodGet, api.CertsPathMine, nil)
	if err != nil {
		return provapi.CertMine{}, err
	}
	if st != http.StatusOK {
		return provapi.CertMine{}, certRefusal(st, b)
	}
	var out provapi.CertMine
	if err := json.Unmarshal(b, &out); err != nil {
		return provapi.CertMine{}, fmt.Errorf("the plugin's answer is not what it should be: %w", err)
	}
	return out, nil
}

// ---- making a certificate ----

// oidExtKeyUsage and the two uses a request may ask for.
var (
	oidExtKeyUsage = asn1.ObjectIdentifier{2, 5, 29, 37}
	oidServerAuth  = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 1}
	oidClientAuth  = asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 7, 3, 2}
)

// request makes a key and the certificate request for the record: the key stays here, the request is what is sent.
func certRequest(r *certRecord) (key *ecdsa.PrivateKey, csrPEM []byte, err error) {
	key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.CertificateRequest{Subject: pkix.Name{CommonName: r.Names[0]}}
	for _, n := range r.Names {
		if a, err := netip.ParseAddr(n); err == nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, net.IP(a.AsSlice()))
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	if r.Client {
		// the use is a field of the request, and the plugin looks at it: server and client authentication
		ext, err := asn1.Marshal([]asn1.ObjectIdentifier{oidServerAuth, oidClientAuth})
		if err != nil {
			return nil, nil, err
		}
		tmpl.ExtraExtensions = []pkix.Extension{{Id: oidExtKeyUsage, Value: ext}}
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	if err != nil {
		return nil, nil, err
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), nil
}

// issue makes the certificate for the record: a key, a request, the plugin's answer, the files. The record is updated (not saved).
func (m *certManager) issue(ctx context.Context, r *certRecord) error {
	key, csr, err := certRequest(r)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"csr": string(csr)})
	st, b, err := m.ask(ctx, http.MethodPost, api.CertsPathIssue, body)
	if err != nil {
		return err
	}
	if st != http.StatusOK {
		return certRefusal(st, b)
	}
	var res provapi.CertIssueResult
	if err := json.Unmarshal(b, &res); err != nil {
		return fmt.Errorf("the plugin's answer is not what it should be: %w", err)
	}
	leaf, err := firstCert(res.Certificate)
	if err != nil {
		return fmt.Errorf("the plugin's certificate: %w", err)
	}
	// What came back must be for the key made here: a certificate for another key is of no use, and not one to put in place.
	if pub, ok := leaf.PublicKey.(*ecdsa.PublicKey); !ok || !pub.Equal(&key.PublicKey) {
		return errors.New("the plugin's certificate is not for the key made here")
	}
	if res.Serial != "" && !strings.EqualFold(res.Serial, leaf.SerialNumber.Text(16)) {
		return errors.New("the plugin's serial is not the certificate's")
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	if err := m.write(r, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), res); err != nil {
		return err
	}
	r.Serial, r.NotBefore, r.NotAfter = leaf.SerialNumber.Text(16), leaf.NotBefore.UTC(), leaf.NotAfter.UTC()
	r.Error, r.Tried = "", time.Time{}
	return nil
}

func firstCert(p string) (*x509.Certificate, error) {
	blk, _ := pem.Decode([]byte(p))
	if blk == nil || blk.Type != "CERTIFICATE" {
		return nil, errors.New("is not a PEM certificate")
	}
	return x509.ParseCertificate(blk.Bytes)
}

// The files of a certificate, in the record's folder.
const (
	certFile      = "cert.pem"      // the certificate
	certKeyFile   = "key.pem"       // its key, 0600
	certChainFile = "chain.pem"     // the internal issuer's certificate
	certFullFile  = "fullchain.pem" // the certificate and the issuer's
	certRootFile  = "root.pem"      // the environment's root (public)
)

// write puts the files in place, the key first and the certificate last: a program that reads the certificate finds the key it goes with.
func (m *certManager) write(r *certRecord, keyPEM []byte, res provapi.CertIssueResult) error {
	if err := os.MkdirAll(r.Dir, 0o755); err != nil {
		return err
	}
	var own func(string) error
	if r.Owner != "" {
		own = func(p string) error { return m.chown(p, r.Owner) }
	}
	files := []struct {
		name string
		data string
		mode os.FileMode
		own  func(string) error
	}{
		{certKeyFile, string(keyPEM), 0o600, own},
		{certChainFile, res.Chain, 0o644, nil},
		{certRootFile, res.Root, 0o644, nil},
		{certFullFile, res.Certificate + res.Chain, 0o644, nil},
		{certFile, res.Certificate, 0o644, nil},
	}
	for _, f := range files {
		if f.name == certRootFile && f.data == "" {
			continue
		}
		if err := writeCertFile(filepath.Join(r.Dir, f.name), []byte(f.data), f.mode, f.own); err != nil {
			return err
		}
	}
	return nil
}

// removeFiles takes the certificate's files away.
func (r *certRecord) removeFiles() {
	for _, f := range []string{certFile, certKeyFile, certChainFile, certFullFile, certRootFile} {
		_ = os.Remove(filepath.Join(r.Dir, f))
	}
	_ = os.Remove(r.Dir) // only when it is empty: what else a person keeps there stays
}

func (r *certRecord) filesThere() bool {
	for _, f := range []string{certFile, certKeyFile} {
		if _, err := os.Stat(filepath.Join(r.Dir, f)); err != nil {
			return false
		}
	}
	return true
}

// chownTo gives a file to a user (by name or number).
func chownTo(path, who string) error {
	u, err := user.Lookup(who)
	if err != nil {
		u, err = user.LookupId(who)
	}
	if err != nil {
		return fmt.Errorf("no user %q here", who)
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return fmt.Errorf("the user %q has no numeric id", who)
	}
	return os.Chown(path, uid, gid)
}

// runCertHook runs the reload command with the shell, in the machine, as the agent's user (root).
func runCertHook(ctx context.Context, script string, env []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, certsHookTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.Dir = "/"
	cmd.Env = append([]string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}, env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &limitedBuf{b: &out, max: certsHookOutput}, &limitedBuf{b: &out, max: certsHookOutput}
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

type limitedBuf struct {
	b   *bytes.Buffer
	max int
}

func (l *limitedBuf) Write(p []byte) (int, error) {
	if room := l.max - l.b.Len(); room > 0 {
		if len(p) > room {
			l.b.Write(p[:room])
		} else {
			l.b.Write(p)
		}
	}
	return len(p), nil
}

// reload runs the record's reload command, if it has one; a failure is kept in the record and logged, and undoes nothing.
func (m *certManager) reload(ctx context.Context, r *certRecord) {
	if r.Reload == "" {
		return
	}
	out, err := m.hook(ctx, r.Reload, []string{"WEI_CERT_NAME=" + r.Name, "WEI_CERT_DIR=" + r.Dir})
	if err != nil {
		r.Error = cleanReply("the reload command failed: " + err.Error() + " " + out)
		m.logf("%s: %s", r.Name, r.Error)
	}
}

// ---- what the agent does while it runs ----

// run looks at the records every certsTick until ctx ends.
func (m *certManager) run(ctx context.Context) {
	every := m.tick_
	if every <= 0 {
		every = certsTick
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		m.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// tick does one round: what the plugin says was revoked goes (files and record, and no reload: the certificate must not be used); what is
// at 2/3 of its life, or has no files, is made again and the reload command runs.
func (m *certManager) tick(ctx context.Context) {
	if _, err := os.Stat(m.dir); err != nil {
		return // nothing was ever asked for
	}
	unlock, err := lockCerts(m.dir)
	if err != nil {
		m.logf("the records can't be locked: %v", err)
		return
	}
	defer unlock()
	recs, err := m.load()
	if err != nil {
		m.logf("the records can't be read: %v", err)
		return
	}
	if len(recs) == 0 {
		return
	}
	now := m.now()
	mine, mineErr := m.mine(ctx)
	revoked := map[string]bool{}
	// rotated is what was revoked because the environment CA that signed it was made again: the machine may hold a certificate still, and it is
	// made again at once (a certificate of the old CA is not trusted by anything that has the new one).
	rotated := map[string]bool{}
	known := map[string]bool{}
	if mineErr == nil {
		for _, c := range mine.Certificates {
			known[strings.ToLower(c.Serial)] = true
			if c.Revoked {
				revoked[strings.ToLower(c.Serial)] = true
				rotated[strings.ToLower(c.Serial)] = c.Rotated
			}
		}
	}
	for _, r := range recs {
		if ctx.Err() != nil {
			return
		}
		serial := strings.ToLower(r.Serial)
		// The plugin says the machine may hold no certificate any more, or this one was revoked (or it does not know it: it was made again
		// or lost its volume, and what it did not make can't be trusted): the files go, and nothing reloads.
		// (A certificate that has ended and that the plugin has forgotten is no sign of that: the machine was off, and it is made again.)
		reissue := mineErr == nil && mine.Granted && serial != "" && revoked[serial] && rotated[serial]
		if mineErr == nil && !reissue && (!mine.Granted || serial != "" && (revoked[serial] || !known[serial] && now.Before(r.NotAfter))) {
			why := "the certificate was revoked"
			if !mine.Granted {
				why = "the machine's grant of certificates was taken away"
			}
			m.logf("%s: %s: its files are removed", r.Name, why)
			r.removeFiles()
			_ = os.Remove(m.path(r.Name))
			continue
		}
		due := serial == "" || reissue || !now.Before(r.renewAt()) || !r.filesThere()
		if !due {
			continue
		}
		if !r.Tried.IsZero() && now.Sub(r.Tried) < certsRetry {
			continue
		}
		if mineErr != nil && !r.filesThere() {
			// nothing to renew with, and the plugin is not there: wait
			continue
		}
		if err := m.issue(ctx, r); err != nil {
			r.Error, r.Tried = cleanReply(err.Error()), now
			m.logf("%s: %s", r.Name, r.Error)
			_ = m.save(r)
			continue
		}
		if reissue {
			m.logf("%s: the environment CA that signed it was made again", r.Name)
		}
		m.logf("%s: a new certificate (serial %s, until %s)", r.Name, r.Serial, r.NotAfter.Format(time.RFC3339))
		m.reload(ctx, r)
		_ = m.save(r)
	}
}

// ---- the command's operations ----

// get makes the certificate for the record and keeps the record: the first certificate is made here, and the running agent renews it.
func (m *certManager) get(ctx context.Context, r *certRecord) error {
	unlock, err := lockCerts(m.dir)
	if err != nil {
		return err
	}
	defer unlock()
	recs, err := m.load()
	if err != nil {
		return err
	}
	have := false
	for _, o := range recs {
		have = have || o.Name == r.Name
	}
	if !have && len(recs) >= maxCertRecords {
		return fmt.Errorf("this machine keeps %d certificates up to date already; remove one (wei-agent cert rm NAME)", maxCertRecords)
	}
	if err := m.issue(ctx, r); err != nil {
		return err
	}
	return m.save(r)
}

// remove forgets a certificate and removes its files; it says whether there was one.
func (m *certManager) remove(name string) (bool, error) {
	unlock, err := lockCerts(m.dir)
	if err != nil {
		return false, err
	}
	defer unlock()
	r, err := m.read(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	r.removeFiles()
	return true, os.Remove(m.path(name))
}
