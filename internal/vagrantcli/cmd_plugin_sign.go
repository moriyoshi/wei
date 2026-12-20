package vagrantcli

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
	"github.com/moriyoshi/wei/internal/plugin/sshsig"
)

// This file is where a package comes from other than a file the person has (an address), and who signed it: the trust list, and the two commands
// of a publisher that attach an SSH signature. Everything in a package, a signature and an address is untrusted text.

// pkgFrom says where a package is: a file, or an https address (with the digest the person pinned, which an address needs).
type pkgFrom struct {
	Arg    string // the argument as given
	SHA256 string // the digest the person expects, in hexadecimal ("" when not given)
	Follow bool   // follow a redirect to another host
	Daemon bool   // have the daemon fetch an address
	As     string
}

// maxDownload is the most the command downloads: what the daemon takes by default.
var maxDownload int64 = 1 << 30

// downloadTimeout bounds one download.
const downloadTimeout = 10 * time.Minute

// isURL says whether an argument is an address (anything with a scheme).
func isURL(arg string) bool { return strings.Contains(arg, "://") }

// hostPort is an address's host and port, in lower case, with the port https has when none is written.
func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return strings.ToLower(u.Hostname()) + ":" + port
}

// checkAddress refuses what the commands do not fetch: not https, an address with a user name or password, a fragment, a missing host.
func checkAddress(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil, failf("FILE: %s is not an address", plainLine(raw, 100))
	case u.Scheme != "https":
		return nil, failf("FILE: %s: only https addresses are taken (not %s)", plainLine(raw, 100), plainLine(u.Scheme, 20))
	case u.User != nil:
		return nil, failf("FILE: the address has a user name or password in it, which is never sent")
	case u.Host == "" || u.Hostname() == "":
		return nil, failf("FILE: %s has no host", plainLine(raw, 100))
	case u.Fragment != "":
		return nil, failf("FILE: %s has a fragment, which is not part of what is fetched", plainLine(raw, 100))
	}
	return u, nil
}

// openPackage gives the bytes of a package: a file is opened; an address is downloaded (to a file that is removed when done) after the checks above,
// with the digest the person pinned required before anything is downloaded, and checked against the bytes. got is the digest of the bytes.
func (s *session) openPackage(from pkgFrom) (f *os.File, got string, done func(), err error) {
	done = func() {}
	want := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(from.SHA256)), "sha256:")
	if from.SHA256 != "" && !sha256Hex.MatchString(want) {
		return nil, "", done, failf("--sha256: is not a SHA-256 (64 hexadecimal digits)")
	}
	if isURL(from.Arg) {
		if want == "" {
			return nil, "", done, failf("--sha256: needed for an address: say the SHA-256 of the file you expect, which the publisher gives")
		}
		return s.download(from, want)
	}
	if from.Follow {
		return nil, "", done, failf("--follow: is for an address")
	}
	f, err = os.Open(s.hostPath(from.Arg))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !strings.ContainsAny(from.Arg, `/\`) {
			return nil, "", done, failf("FILE: there is no file %s. 'plugin install' takes a package file made by 'plugin pack', not the name of a Vagrant plugin: %s", plainLine(from.Arg, 100), unsupportedWhy["why_plugin"])
		}
		return nil, "", done, failf("FILE: %s", plainLine(err.Error(), 300))
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, "", done, failf("FILE: %s is not a file (a folder of a plugin is made into one by 'plugin pack')", plainLine(from.Arg, 100))
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		_ = f.Close()
		return nil, "", done, failf("FILE: %s", plainLine(err.Error(), 300))
	}
	got = hex.EncodeToString(h.Sum(nil))
	if want != "" && want != got {
		_ = f.Close()
		return nil, "", done, failf("--sha256: the file hashes to %s, and you gave %s: nothing was sent", got, want)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, "", done, failf("FILE: %s", plainLine(err.Error(), 300))
	}
	return f, got, func() { _ = f.Close() }, nil
}

// download fetches an https address into a temporary file: no redirect to a host other than the one asked unless --follow (and never to http), no
// compression, only 200, at most maxDownload bytes, in at most downloadTimeout; then the digest must be the one pinned, or the file is dropped.
func (s *session) download(from pkgFrom, want string) (*os.File, string, func(), error) {
	nop := func() {}
	u, err := checkAddress(from.Arg)
	if err != nil {
		return nil, "", nop, err
	}
	base := s.a.HTTP
	if base == nil {
		base = &http.Client{}
	}
	c := *base
	c.Timeout = downloadTimeout
	tr := base.Transport
	if tr == nil {
		tr = http.DefaultTransport
	}
	if t, ok := tr.(*http.Transport); ok {
		t = t.Clone()
		t.DisableCompression = true
		t.Proxy = http.ProxyFromEnvironment
		tr = t
	}
	c.Transport = tr
	first := hostPort(u)
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		switch {
		case len(via) > 3:
			return fmt.Errorf("more than 3 redirects")
		case req.URL.Scheme != "https":
			return fmt.Errorf("a redirect to %s, which is not https", plainLine(req.URL.Scheme, 20))
		case req.URL.User != nil:
			return fmt.Errorf("a redirect to an address with a user name or password")
		case hostPort(req.URL) != first && !from.Follow:
			return fmt.Errorf("a redirect to another host (%s): --follow goes there", plainLine(req.URL.Host, 100))
		}
		return nil
	}
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", nop, failf("FILE: %s", plainLine(err.Error(), 300))
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := c.Do(req)
	if err != nil {
		return nil, "", nop, failf("FILE: %s: %s", plainLine(from.Arg, 100), plainLine(strings.TrimPrefix(err.Error(), "Get "), 300))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode != http.StatusOK:
		return nil, "", nop, failf("FILE: %s answered %d: nothing was kept", plainLine(from.Arg, 100), resp.StatusCode)
	case resp.ContentLength > maxDownload:
		return nil, "", nop, failf("FILE: %s is larger than %s: nothing was kept", plainLine(from.Arg, 100), humanBytes(maxDownload))
	case resp.Header.Get("Content-Encoding") != "" && !strings.EqualFold(resp.Header.Get("Content-Encoding"), "identity"):
		return nil, "", nop, failf("FILE: %s came encoded (%s), which a package is not", plainLine(from.Arg, 100), plainLine(resp.Header.Get("Content-Encoding"), 40))
	}
	tmp, err := os.CreateTemp("", "wei-plugin-*.tmp")
	if err != nil {
		return nil, "", nop, failf("FILE: %s", plainLine(err.Error(), 300))
	}
	drop := func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, maxDownload+1))
	if err != nil {
		drop()
		return nil, "", nop, failf("FILE: %s: %s", plainLine(from.Arg, 100), plainLine(err.Error(), 300))
	}
	if n > maxDownload {
		drop()
		return nil, "", nop, failf("FILE: %s is larger than %s: nothing was kept", plainLine(from.Arg, 100), humanBytes(maxDownload))
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		drop()
		return nil, "", nop, failf("--sha256: %s hashes to %s, and you gave %s: the file was dropped and nothing was sent", plainLine(from.Arg, 100), got, want)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		drop()
		return nil, "", nop, failf("FILE: %s", plainLine(err.Error(), 300))
	}
	return tmp, got, drop, nil
}

// pkgBytes is a package that is ready to be sent: the file (or the download) and its digest.
type pkgBytes struct {
	f    *os.File
	sum  string
	done func()
}

func (b *pkgBytes) Close() {
	if b != nil && b.done != nil {
		b.done()
	}
}

// preparePackage checks everything about where a package is that needs no daemon, and has the bytes ready: a file is hashed, an address is
// downloaded (--daemon-fetch downloads nothing here: the result is nil). It is run before the daemon is asked anything, so that a wrong argument
// is named whether the daemon is there or not.
func (s *session) preparePackage(from pkgFrom) (*pkgBytes, error) {
	if from.Daemon {
		if !isURL(from.Arg) {
			return nil, failf("--daemon-fetch: is for an address")
		}
		want := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(from.SHA256)), "sha256:")
		if !sha256Hex.MatchString(want) {
			return nil, failf("--sha256: needed for an address: say the SHA-256 of the file you expect, which the publisher gives")
		}
		if from.Follow {
			return nil, failf("--follow: the daemon follows redirects only inside the addresses its configuration lists")
		}
		if _, err := checkAddress(from.Arg); err != nil {
			return nil, err
		}
		return nil, nil
	}
	f, got, done, err := s.openPackage(from)
	if err != nil {
		return nil, err
	}
	return &pkgBytes{f: f, sum: got, done: done}, nil
}

// sendPackage stages what preparePackage prepared with the daemon: the bytes go by their digest, or (--daemon-fetch) the daemon fetches the address
// itself, as far as its configuration lists addresses (plugins.third_party.url_allow).
func (s *session) sendPackage(from pkgFrom, pb *pkgBytes) (pkg api.PluginPackage, created bool, err error) {
	if pb == nil {
		want := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(from.SHA256)), "sha256:")
		pkg, created, err = s.cl.FetchPluginPackage(s.ctx, api.PluginFetchRequest{URL: from.Arg, SHA256: want, As: from.As})
	} else {
		pkg, created, err = s.cl.StagePluginPackage(s.ctx, pb.f, pb.sum, from.As)
	}
	if err != nil {
		return pkg, false, s.packageError(err)
	}
	return pkg, created, nil
}

// ---- the trust list ----

type PluginTrustCmd struct {
	List   PluginTrustListCmd   `cmd:"" default:"withargs" help:"Lists the publishers' keys you trust."`
	Add    PluginTrustAddCmd    `cmd:"" help:"Trusts a publisher's SSH public key: a package signed by it is shown under the name you give."`
	Remove PluginTrustRemoveCmd `cmd:"" help:"Stops trusting a key (by its name, its fingerprint or the start of its id)."`
}

type PluginTrustListCmd struct {
	JSON bool `name:"json" help:"JSON, with control characters escaped."`
}

func (c *PluginTrustListCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	keys, err := s.cl.PluginTrust(s.ctx)
	if err != nil {
		return s.packageError(err)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Name < keys[j].Name })
	if c.JSON {
		b, err := json.Marshal(keys)
		if err != nil {
			return err
		}
		s.ui.Raw(escapeJSON(string(b)) + "\n")
		return nil
	}
	if s.ui.mr {
		for _, k := range keys {
			s.ui.Record(k.Name, "plugin-trust", k.Fingerprint, k.KeyType, k.ID)
		}
		return nil
	}
	if len(keys) == 0 {
		s.ui.Say("You trust no publisher's key. `" + s.a.Prog + " plugin trust add KEYFILE --name NAME` lists one.")
		return nil
	}
	for _, k := range keys {
		line := fmt.Sprintf("%-20s %-12s %s", plainLine(k.Name, api.MaxTrustName), plainLine(k.KeyType, 20), plainLine(k.Fingerprint, 60))
		if k.Comment != "" {
			line += "   comment: " + plainLine(k.Comment, 120)
		}
		s.ui.Say(line)
	}
	return nil
}

type PluginTrustAddCmd struct {
	Key  string `arg:"" help:"The publisher's public key: a file with one OpenSSH public key line (the .pub file of ssh-keygen), or - for the standard input."`
	Name string `name:"name" required:"" help:"What you call the publisher (up to 40 characters). It is shown in the review beside the key's fingerprint."`
	Yes  bool   `name:"yes" short:"y" help:"Don't ask: you have read the fingerprint, which is printed first."`
}

// readKeyLine reads a public key's one line from a file or the standard input, at most sshsig.MaxKeyLine bytes.
func (s *session) readKeyLine(arg string) (string, error) {
	var r io.Reader
	if arg == "-" {
		r = s.a.Stdin
	} else {
		f, err := os.Open(s.hostPath(arg))
		if err != nil {
			return "", failf("KEY: %s", plainLine(err.Error(), 300))
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, sshsig.MaxKeyLine+2))
	if err != nil {
		return "", failf("KEY: %s", plainLine(err.Error(), 300))
	}
	text := strings.TrimRight(string(b), "\r\n")
	if len(b) > sshsig.MaxKeyLine {
		return "", failf("KEY: is longer than %d bytes, which no public key line is", sshsig.MaxKeyLine)
	}
	if strings.ContainsAny(text, "\r\n") {
		return "", failf("KEY: has more than one line: give one public key (the .pub file of ssh-keygen)")
	}
	return text, nil
}

func (c *PluginTrustAddCmd) Run(s *session) error {
	line, err := s.readKeyLine(c.Key)
	if err != nil {
		return err
	}
	key, comment, perr := sshsig.ParseKey(line)
	if perr != nil {
		return failf("KEY: %s", plainLine(perr.Error(), 300))
	}
	if err := s.daemon(false); err != nil {
		return err
	}
	fpr := sshsig.Fingerprint(key)
	s.ui.Say(fmt.Sprintf("Key: %s %s", plainLine(key.Type(), 30), plainLine(fpr, 60)))
	if comment != "" {
		s.ui.Say("Key comment (the key's own text): " + plainLine(comment, 120))
	}
	if !c.Yes {
		in := bufio.NewReader(s.a.Stdin)
		if c.Key == "-" {
			return failf("--yes: the key came from the standard input, so there is no way to ask: say --yes once you have checked the fingerprint")
		}
		ok, err := s.confirm(in, fmt.Sprintf("Trust packages that this key signs, as %s? [y/N] ", plainLine(c.Name, api.MaxTrustName)))
		if err != nil {
			return err
		}
		if !ok {
			return failf("not added")
		}
	}
	k, err := s.cl.AddPluginTrust(s.ctx, api.PluginTrustRequest{Name: c.Name, Key: line})
	if err != nil {
		return s.packageError(err)
	}
	s.ui.Say("Trusted " + plainLine(k.Name, api.MaxTrustName) + ": " + plainLine(k.Fingerprint, 60) + ".")
	return nil
}

type PluginTrustRemoveCmd struct {
	Key string `arg:"" name:"key" help:"The key: the name you gave it, its fingerprint (SHA256:...), or the start of its id (at least 8 hexadecimal digits)."`
}

func (c *PluginTrustRemoveCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	keys, err := s.cl.PluginTrust(s.ctx)
	if err != nil {
		return s.packageError(err)
	}
	var hit []api.PluginTrustKey
	for _, k := range keys {
		if k.Name == c.Key || k.Fingerprint == c.Key || (len(c.Key) >= 8 && hexWord.MatchString(strings.ToLower(c.Key)) && strings.HasPrefix(k.ID, strings.ToLower(c.Key))) {
			hit = append(hit, k)
		}
	}
	switch len(hit) {
	case 0:
		return failf("KEY: no key on the trust list is called %s (`%s plugin trust list` shows them)", plainLine(c.Key, 100), s.a.Prog)
	case 1:
	default:
		return failf("KEY: %s is the name of %d keys: say a fingerprint", plainLine(c.Key, 100), len(hit))
	}
	if err := s.cl.RemovePluginTrust(s.ctx, hit[0].ID); err != nil {
		var ce *client.Error
		if errors.As(err, &ce) {
			return s.packageError(err)
		}
		return err
	}
	s.ui.Say("No longer trusted: " + plainLine(hit[0].Name, api.MaxTrustName) + " " + plainLine(hit[0].Fingerprint, 60) + ". A plugin that runs from a package it signed keeps running (unless plugins.third_party says otherwise), and shows the signer as not listed.")
	return nil
}

// ---- payload and sign: what a publisher does ----

type PluginPayloadCmd struct {
	File string `arg:"" help:"A package file (.weiplugin), signed or not."`
}

// Run writes what a signature of the package covers, to the standard output: `ssh-keygen -Y sign -n wei-plugin -f KEY` signs it.
func (c *PluginPayloadCmd) Run(s *session) error {
	f, err := os.Open(s.hostPath(c.File))
	if err != nil {
		return failf("FILE: %s", plainLine(err.Error(), 300))
	}
	defer f.Close()
	b, err := manifest.Payload(f)
	if err != nil {
		return failf("FILE: %s", mustRefusal(err))
	}
	s.ui.Raw(string(b))
	return nil
}

type PluginSignCmd struct {
	File   string `arg:"" help:"The package file (.weiplugin) to sign."`
	Sig    string `arg:"" name:"sig" help:"The signature, as 'ssh-keygen -Y sign -n wei-plugin' wrote it (a file, or - for the standard input). It is checked against the package before anything is written."`
	Output string `name:"output" short:"o" help:"The file to write (default: the package's name with .signed before .weiplugin)."`
	Force  bool   `name:"force" short:"f" help:"Overwrite the output file if it exists."`
}

func (c *PluginSignCmd) Run(s *session) error {
	f, err := os.Open(s.hostPath(c.File))
	if err != nil {
		return failf("FILE: %s", plainLine(err.Error(), 300))
	}
	defer f.Close()
	var sigR io.Reader = s.a.Stdin
	if c.Sig != "-" {
		sf, err := os.Open(s.hostPath(c.Sig))
		if err != nil {
			return failf("SIG: %s", plainLine(err.Error(), 300))
		}
		defer sf.Close()
		sigR = sf
	}
	sig, err := io.ReadAll(io.LimitReader(sigR, sshsig.MaxBytes+1))
	if err != nil {
		return failf("SIG: %s", plainLine(err.Error(), 300))
	}
	if len(sig) > sshsig.MaxBytes {
		return failf("SIG: is longer than %d bytes, which no signature is", sshsig.MaxBytes)
	}
	out := c.Output
	if out == "" {
		out = strings.TrimSuffix(c.File, ".weiplugin") + ".signed.weiplugin"
	}
	out = s.hostPath(out)
	if _, err := os.Lstat(out); err == nil && !c.Force {
		return failf("-o: %s exists: say --force to overwrite it", plainLine(out, 200))
	}
	tmp, err := os.CreateTemp(filepath.Dir(out), ".weiplugin-*.tmp")
	if err != nil {
		return failf("-o: %s", plainLine(err.Error(), 300))
	}
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	signer, err := manifest.Attach(f, sig, tmp)
	if err != nil {
		return failf("SIG: %s", mustRefusal(err))
	}
	if err := tmp.Chmod(0o644); err != nil {
		return failf("-o: %s", plainLine(err.Error(), 300))
	}
	if err := tmp.Close(); err != nil {
		return failf("-o: %s", plainLine(err.Error(), 300))
	}
	if err := os.Rename(tmp.Name(), out); err != nil {
		return failf("-o: %s", plainLine(err.Error(), 300))
	}
	ok = true
	b, _ := os.ReadFile(out)
	sum := sha256.Sum256(b)
	s.ui.Say("Signed " + plainLine(out, 300))
	s.ui.Say("Key: " + plainLine(signer.KeyType, 30) + " " + plainLine(signer.Fingerprint, 60))
	s.ui.Say("sha256:" + hex.EncodeToString(sum[:]) + "   " + humanBytes(int64(len(b))))
	return nil
}
