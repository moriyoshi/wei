package vagrantcli

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
)

// CertsCmd is `certs`: the environment's certificate manager (docs/egress.md, "The certificate manager"): the authority that HTTPS inspection
// uses, what it issued, and what the environment trusts of the servers it talks to. A bare `certs` is `certs status`. Only a person changes
// the trust or answers a request: the commands refuse to run through a plain-http address of another computer.
type CertsCmd struct {
	Status   CertsStatusCmd   `cmd:"" default:"withargs" help:"Shows the certificate manager: the plugin, the authority, what is trusted, the requests that wait."`
	CA       CertsCACmd       `cmd:"" name:"ca" help:"The environment's two certificate authorities: show one or print its certificate (--pem), or make one again (rotate)."`
	Issued   CertsIssuedCmd   `cmd:"" help:"Shows what was issued: the leaves that inspection showed to machines, and changes of the authority and of the trust."`
	Trust    CertsTrustCmd    `cmd:"" help:"What the environment trusts of the servers it talks to: list, anchor, pin, remove."`
	Requests CertsRequestsCmd `cmd:"" help:"Requests to trust a server's authority, made by connections that failed: list, trust, dismiss."`
	Client   CertsClientCmd   `cmd:"" help:"Client certificates the host presents to servers that ask for one (a rule with --inspect --client-cert): import, list, show, rm."`
	List     CertsListCmd     `cmd:"" help:"The machines' own certificates that are live (--machine, --revoked, --live)."`
	Grants   CertsGrantsCmd   `cmd:"" help:"The machines that may hold certificates, and what their Vagrantfiles ask for."`
	Grant    CertsGrantCmd    `cmd:"" help:"Lets a machine hold certificates for its own names and more; --adopt, --decline or --revoke answers a Vagrantfile's request or takes the grant away."`
	Issue    CertsIssueCmd    `cmd:"" help:"Has a certificate made for a machine (a person's issue: from a request of yours, or with a key made once and shown once)."`
	Revoke   CertsRevokeCmd   `cmd:"" help:"Revokes a machine's certificate by its serial."`
	Policy   CertsPolicyCmd   `cmd:"" help:"How long the machines' certificates last (1 to 90 days; a week unless set)."`
	Outage   CertsOutageCmd   `cmd:"" help:"What inspected connections do while the certs plugin is not running: serve the certificates the daemon holds (the default) or refuse them all (--strict)."`
}

type certsEnvFlag struct {
	Env string `name:"env" help:"The environment (default: the project's)."`
}

type CertsStatusCmd struct{ certsEnvFlag }

type CertsIssuedCmd struct {
	Kind  string        `name:"kind" enum:"inspection,ca,trust,internal,grant," default:"" help:"Only lines of this kind: inspection, ca, trust, internal (the machines' own certificates) or grant."`
	Name  string        `name:"name" help:"Only lines for this name."`
	Since time.Duration `name:"since" help:"Only lines of this long ago or less (for example 24h)."`
	Limit int           `name:"limit" default:"50" help:"The most lines to show (the newest)."`
	certsEnvFlag
}

type CertsTrustCmd struct {
	List   CertsTrustListCmd   `cmd:"" default:"withargs" help:"Lists the anchors and pins."`
	Anchor CertsTrustAnchorCmd `cmd:"" help:"Trusts an authority (a PEM file) for the servers of some names."`
	Pin    CertsTrustPinCmd    `cmd:"" help:"Pins a key for a name: the server's chain must hold it."`
	Remove CertsTrustRemoveCmd `cmd:"" help:"Stops trusting an anchor, or removes a pin."`
}

type CertsTrustListCmd struct{ certsEnvFlag }

type CertsTrustAnchorCmd struct {
	File string   `arg:"" type:"existingfile" help:"The authority's certificate, PEM (a file)."`
	Host []string `name:"host" required:"" help:"A name it is trusted for: a host name or *.name for one label. Repeat for more (at most 16)."`
	Note string   `name:"note" help:"What it is for."`
	certsEnvFlag
}

type CertsTrustPinCmd struct {
	Host string `arg:"" help:"The name: a host name or *.name for one label."`
	Key  string `name:"spki-sha256" help:"The SHA-256 of the key's SubjectPublicKeyInfo (64 hex digits)."`
	From string `name:"from-cert" type:"existingfile" help:"Instead of --spki-sha256: a PEM certificate file whose key is pinned."`
	Note string `name:"note" help:"What it is for."`
	certsEnvFlag
}

type CertsTrustRemoveCmd struct {
	ID string `arg:"" name:"id" help:"The ID of an anchor or a pin (see 'certs trust')."`
	certsEnvFlag
}

type CertsRequestsCmd struct {
	List    CertsRequestsListCmd    `cmd:"" default:"withargs" help:"Lists the requests."`
	Trust   CertsRequestsTrustCmd   `cmd:"" help:"Trusts the authority the server showed, for the request's name."`
	Dismiss CertsRequestsDismissCmd `cmd:"" help:"Forgets a request (the same failure makes it again)."`
}

type CertsRequestsListCmd struct{ certsEnvFlag }

type CertsRequestsTrustCmd struct {
	ID   string   `arg:"" name:"id" help:"The request's ID (see 'certs requests')."`
	Host []string `name:"host" help:"Trust it for these names instead of the request's one."`
	certsEnvFlag
}

type CertsRequestsDismissCmd struct {
	ID string `arg:"" name:"id" help:"The request's ID."`
	certsEnvFlag
}

type CertsClientCmd struct {
	List   CertsClientListCmd   `cmd:"" default:"withargs" help:"Lists the client certificates: when each ends, which rules use it, when it was last presented."`
	Import CertsClientImportCmd `cmd:"" help:"Imports a client certificate and its key (PEM files) under a name; a rule names it with --client-cert."`
	Show   CertsClientShowCmd   `cmd:"" help:"Shows one client certificate (never its key); --pem prints the certificate chain."`
	Remove CertsClientRemoveCmd `cmd:"" name:"rm" help:"Removes a client certificate and erases its key."`
}

type CertsClientListCmd struct{ certsEnvFlag }

type CertsClientImportCmd struct {
	Name string `arg:"" help:"What rules call it (letters, digits, _ . -)."`
	Cert string `name:"cert" required:"" help:"The certificate chain, PEM (a file, or - for standard input): the client certificate first, then the certificates that issued it."`
	Key  string `name:"key" required:"" help:"The private key, PEM, not encrypted (a file, or - for standard input). It is never taken as an argument: arguments are visible to every program on the computer."`
	certsEnvFlag
}

type CertsClientShowCmd struct {
	Name string `arg:"" help:"The certificate's name."`
	PEM  bool   `name:"pem" help:"Print the certificate chain (PEM, public) and nothing else."`
	certsEnvFlag
}

type CertsClientRemoveCmd struct {
	Name  string `arg:"" help:"The certificate's name."`
	Force bool   `name:"force" help:"Remove it although rules name it: they then refuse their inspected connections until one of that name is imported."`
	certsEnvFlag
}

func (s *session) certsEnv(flag string) (string, error) {
	if err := s.daemon(false); err != nil {
		return "", err
	}
	return s.tailnetEnvOf(flag)
}

func (c *CertsStatusCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	o, err := s.cl.Certs(s.ctx, env)
	if err != nil {
		return err
	}
	if s.ui.mr {
		fp := ""
		if o.Authority.Environment != nil {
			fp = o.Authority.Environment.Fingerprint
		}
		s.ui.Record(env, "certs", o.Plugin.State, fmt.Sprint(o.Authority.Present), fp)
		return nil
	}
	state := o.Plugin.State
	if !o.Plugin.Enabled {
		state = "off (turn it on with `" + s.a.Prog + " plugin enable certs`)"
	} else if o.Plugin.Reason != "" {
		state += " (" + o.Plugin.Reason + ")"
	}
	s.ui.Say("The certs plugin of " + env + ": " + state)
	if o.Inspecting && o.Plugin.State != api.PluginRunning {
		if in, err := s.cl.EgressInspection(s.ctx, env); err == nil && in.ServeCachedLeaves && o.Plugin.Enabled {
			s.ui.Say("Rules inspect HTTPS here. Until the plugin runs, names whose certificate the daemon holds (and that is still valid) are still carried; the other connections that rules cover are refused (`" + s.a.Prog + " certs outage --strict` refuses all).")
		} else {
			s.ui.Say("Rules inspect HTTPS here, and connections that they cover are refused until the plugin runs.")
		}
	}
	a := o.Authority
	if !a.Present {
		s.ui.Say("No authorities yet: the plugin makes them when it first answers for a machine of the environment.")
	} else {
		sayRoot(s, "Environment CA", a.Environment, "signs only names under "+a.Zone+" and the peers range "+a.PeerRange+"; machines trust it while the plugin is on")
		sayRoot(s, "Inspection CA", a.Inspection, "signs HTTPS inspection's certificates, for names outside "+a.Zone+"; machines trust it while a rule inspects")
	}
	s.ui.Say(fmt.Sprintf("Trusted upstream: %d anchor(s), %d pin(s). Requests waiting: %d.", len(o.Trust.Anchors), len(o.Trust.Pins), len(o.Requests)))
	return nil
}

func sayRoot(s *session, what string, r *api.CertRoot, role string) {
	if r == nil {
		return
	}
	s.ui.Say(fmt.Sprintf("%s %s, SHA-256 %s", what, r.Subject, r.Fingerprint))
	s.ui.Say("  valid until " + r.NotAfter.Local().Format("2006-01-02") + "; " + role)
	if r.Issuer != nil {
		s.ui.Say(fmt.Sprintf("  issuer %s, valid until %s", r.Issuer.Subject, r.Issuer.NotAfter.Local().Format("2006-01-02")))
	}
}

// CertsCACmd is `certs ca`: the two roots of the environment's certificate manager.
type CertsCACmd struct {
	Show   CertsCAShowCmd   `cmd:"" default:"withargs" help:"Shows an authority, or prints its certificate (--pem)."`
	Rotate CertsCARotateCmd `cmd:"" help:"Makes an authority and its issuer again."`
}

type CertsCAShowCmd struct {
	Environment bool `name:"environment" help:"The environment CA: the root of the environment's own names (Gossip, the machines' certificates). The default."`
	Inspection  bool `name:"inspection" help:"The inspection CA: the root of HTTPS inspection."`
	PEM         bool `name:"pem" help:"Print the certificate (PEM) and nothing else, for a program that has a trust store of its own."`
	certsEnvFlag
}

func (c *CertsCAShowCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	if c.Environment && c.Inspection {
		return failf("--environment and --inspection exclude each other: show one authority at a time.")
	}
	kind := api.CertCAEnvironment
	if c.Inspection {
		kind = api.CertCAInspection
	}
	r, err := s.cl.CertCA(s.ctx, env, kind)
	if err != nil {
		return err
	}
	if c.PEM {
		s.ui.Say(strings.TrimRight(r.Certificate, "\n"))
		return nil
	}
	if s.ui.mr {
		s.ui.Record(env, "cert-ca", kind, r.Fingerprint, r.NotAfter.UTC().Format(time.RFC3339))
		return nil
	}
	role := "signs only names under the environment's zone and the peers range; machines trust it while the certs plugin is on"
	if kind == api.CertCAInspection {
		role = "signs the certificates HTTPS inspection shows for names outside the zone; machines trust it while a rule inspects"
	}
	sayRoot(s, strings.ToUpper(kind[:1])+kind[1:]+" CA", &r, role)
	cons := r.Constraints
	if len(cons.PermittedDNS)+len(cons.PermittedIP) > 0 {
		s.ui.Say("  may sign only: " + strings.Join(append(slicesClone(cons.PermittedDNS), cons.PermittedIP...), ", "))
	}
	if len(cons.ExcludedDNS)+len(cons.ExcludedIP) > 0 {
		s.ui.Say("  signs none of: " + strings.Join(append(slicesClone(cons.ExcludedDNS), cons.ExcludedIP...), ", "))
	}
	s.ui.Say("The key stays in the environment's certs plugin. `" + s.a.Prog + " certs ca --" + kind + " --pem` prints the certificate for a program with a trust store of its own.")
	return nil
}

func slicesClone(s []string) []string { return append([]string(nil), s...) }

type CertsCARotateCmd struct {
	Kind string `arg:"" enum:"environment,inspection" help:"Which authority: environment or inspection."`
	certsEnvFlag
}

func (c *CertsCARotateCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	r, err := s.cl.RotateCertCA(s.ctx, env, c.Kind)
	if err != nil {
		return err
	}
	s.ui.Say("Environment " + env + " has a new " + c.Kind + " CA (SHA-256 " + r.Fingerprint + ").")
	if c.Kind == api.CertCAEnvironment {
		s.ui.Say("The machines' own certificates it signed are revoked; agents make them again, and a person's certificates are made again with `" + s.a.Prog + " certs issue`.")
	}
	return nil
}

func (c *CertsIssuedCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	var since time.Time
	if c.Since > 0 {
		since = time.Now().Add(-c.Since)
	}
	l, err := s.cl.CertsIssued(s.ctx, env, c.Kind, c.Name, since, c.Limit)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, e := range l.Entries {
			s.ui.Record(e.Name, "cert-issued", e.Kind, e.At.UTC().Format(time.RFC3339), e.Machine, e.Serial)
		}
		return nil
	}
	if len(l.Entries) == 0 {
		s.ui.Say("Nothing was issued.")
		return nil
	}
	for _, e := range l.Entries {
		end := ""
		if e.NotAfter != nil {
			end = " until " + e.NotAfter.Local().Format("2006-01-02 15:04")
		}
		who := e.By
		if e.Machine != "" {
			who += " " + e.Machine
		}
		s.ui.Say(fmt.Sprintf("%s  %-10s %-32s %s%s %s", e.At.Local().Format("2006-01-02 15:04:05"), e.Kind, e.Name, who, end, e.Detail))
	}
	return nil
}

func (c *CertsTrustListCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	o, err := s.cl.Certs(s.ctx, env)
	if err != nil {
		return err
	}
	t := o.Trust
	if s.ui.mr {
		for _, a := range t.Anchors {
			s.ui.Record(a.ID, "cert-anchor", a.Fingerprint, strings.Join(a.Hosts, ","))
		}
		for _, p := range t.Pins {
			s.ui.Record(p.ID, "cert-pin", p.Host, p.SPKISHA256)
		}
		return nil
	}
	if len(t.Anchors)+len(t.Pins) == 0 {
		s.ui.Say("Nothing is trusted beyond the host's own roots, and no key is pinned.")
		return nil
	}
	for _, a := range t.Anchors {
		s.ui.Say(fmt.Sprintf("anchor %s  %s (SHA-256 %s, until %s) for %s", a.ID, a.Subject, a.Fingerprint[:16], a.NotAfter.Local().Format("2006-01-02"), strings.Join(a.Hosts, ", ")))
	}
	for _, p := range t.Pins {
		s.ui.Say(fmt.Sprintf("pin    %s  %s must have the key %s", p.ID, p.Host, p.SPKISHA256))
	}
	return nil
}

func (c *CertsTrustAnchorCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(c.File)
	if err != nil {
		return failf("The file %s can't be read: %v", c.File, err)
	}
	a, err := s.cl.AddCertAnchor(s.ctx, env, api.CertAnchorRequest{Certificate: string(b), Hosts: c.Host, Note: c.Note})
	if err != nil {
		return err
	}
	s.ui.Say(fmt.Sprintf("%s is trusted for %s in %s (anchor %s).", a.Subject, strings.Join(a.Hosts, ", "), env, a.ID))
	return nil
}

func (c *CertsTrustPinCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	key := c.Key
	if (key == "") == (c.From == "") {
		return failf("Say the key: --spki-sha256 gives its hash, --from-cert a certificate that has it.")
	}
	if c.From != "" {
		b, err := os.ReadFile(c.From)
		if err != nil {
			return failf("The file %s can't be read: %v", c.From, err)
		}
		blk, _ := pem.Decode(b)
		if blk == nil || blk.Type != "CERTIFICATE" {
			return failf("The file %s has no PEM certificate.", c.From)
		}
		cert, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return failf("The certificate in %s can't be read: %v", c.From, err)
		}
		// The same hash as certauth.SPKIHash; the command line does not import certauth (it would carry the daemon's libraries into it).
		sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
		key = hex.EncodeToString(sum[:])
	}
	p, err := s.cl.AddCertPin(s.ctx, env, api.CertPinRequest{Host: c.Host, SPKISHA256: key, Note: c.Note})
	if err != nil {
		return err
	}
	s.ui.Say(fmt.Sprintf("%s in %s must have the key %s (pin %s).", p.Host, env, p.SPKISHA256, p.ID))
	return nil
}

func (c *CertsTrustRemoveCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	if err := s.cl.RemoveCertTrust(s.ctx, env, c.ID); err != nil {
		return err
	}
	s.ui.Say("Removed " + c.ID + " from the trust of " + env + ".")
	return nil
}

func (c *CertsRequestsListCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	rs, err := s.cl.CertRequests(s.ctx, env)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, r := range rs {
			s.ui.Record(r.ID, "cert-request", r.Host, r.Fingerprint, fmt.Sprint(r.Attempts))
		}
		return nil
	}
	if len(rs) == 0 {
		s.ui.Say("No request waits.")
		return nil
	}
	for _, r := range rs {
		kind := "issued by " + r.Issuer
		if r.Selfsigned {
			kind = "self-signed"
		}
		s.ui.Say(fmt.Sprintf("%s  %s:%d showed %s (%s, SHA-256 %s, until %s); %d attempt(s) by %s", r.ID, r.Host, r.Port, r.Subject, kind, r.Fingerprint[:16],
			r.NotAfter.Local().Format("2006-01-02"), r.Attempts, strings.Join(r.Machines, ", ")))
	}
	return nil
}

func (c *CertsRequestsTrustCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	if err := s.cl.DecideCertRequest(s.ctx, env, c.ID, api.CertUpstreamDecision{Decision: api.CertDecisionTrust, Hosts: c.Host}); err != nil {
		return err
	}
	s.ui.Say("Trusted what the server showed, for the request's name. The next connection is verified against it.")
	return nil
}

func (c *CertsRequestsDismissCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	if err := s.cl.DecideCertRequest(s.ctx, env, c.ID, api.CertUpstreamDecision{Decision: api.CertDecisionDismiss}); err != nil {
		return err
	}
	s.ui.Say("Forgot request " + c.ID + ".")
	return nil
}

// clientCertWarning says in words that a certificate has ended or ends soon ("" when it does not).
func clientCertWarning(c api.ClientCert) string {
	switch {
	case c.Expired:
		return "EXPIRED on " + c.NotAfter.Local().Format("2006-01-02")
	case c.ExpiresSoon:
		days := int(time.Until(c.NotAfter).Hours()/24) + 1
		return fmt.Sprintf("ends in %d day(s), on %s", days, c.NotAfter.Local().Format("2006-01-02"))
	}
	return ""
}

func (c *CertsClientListCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	cs, err := s.cl.ClientCerts(s.ctx, env)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, c := range cs {
			s.ui.Record(string(c.Name), "client-cert", c.Fingerprint, c.NotAfter.UTC().Format(time.RFC3339), fmt.Sprint(len(c.Rules)))
		}
		return nil
	}
	if len(cs) == 0 {
		s.ui.Say("No client certificate is imported in " + env + " (`" + s.a.Prog + " certs client import NAME --cert FILE --key FILE`).")
		return nil
	}
	for _, c := range cs {
		line := fmt.Sprintf("%s  %s, issued by %s; serial %s, SHA-256 %s, %s key, until %s", c.Name, c.Subject, c.Issuer, c.Serial, c.Fingerprint[:16], c.KeyType, c.NotAfter.Local().Format("2006-01-02"))
		if len(c.Rules) > 0 {
			var hosts []string
			for _, r := range c.Rules {
				hosts = append(hosts, r.Host)
			}
			line += "; used by " + strings.Join(hosts, ", ")
		}
		if c.LastUsed != nil {
			line += "; last presented " + c.LastUsed.Local().Format("2006-01-02 15:04")
		}
		s.ui.Say(line)
		if w := clientCertWarning(c); w != "" {
			s.ui.Say("  WARNING: " + w)
		}
	}
	return nil
}

// readPEMFile reads a file, or standard input for "-" (once: the second one reads nothing).
func (s *session) readPEMFile(what, path string, limit int64) (string, error) {
	var b []byte
	var err error
	if path == "-" {
		b, err = io.ReadAll(io.LimitReader(s.a.Stdin, limit+1))
	} else {
		var f *os.File
		if f, err = os.Open(path); err == nil {
			b, err = io.ReadAll(io.LimitReader(f, limit+1))
			_ = f.Close()
		}
	}
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return "", failf("The %s file %s can't be read: %v.", what, path, err)
	}
	if int64(len(b)) > limit {
		return "", failf("The %s file %s is longer than %d bytes.", what, path, limit)
	}
	if len(b) == 0 {
		return "", failf("The %s file %s is empty.", what, path)
	}
	return string(b), nil
}

func (c *CertsClientImportCmd) Run(s *session) error {
	if c.Cert == "-" && c.Key == "-" {
		return failf("Standard input can hold only one of the certificate and the key: give the other as a file.")
	}
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	cert, err := s.readPEMFile("certificate", c.Cert, api.MaxClientCertPEM)
	if err != nil {
		return err
	}
	key, err := s.readPEMFile("key", c.Key, api.MaxClientKeyPEM)
	if err != nil {
		return err
	}
	s.ui.mask.Add(strings.TrimSpace(key)) // whatever is printed from here on does not show it
	r, err := s.cl.ImportClientCert(s.ctx, env, api.ClientCertRequest{Name: api.Name(c.Name), Certificate: cert, PrivateKey: key})
	if err != nil {
		return err
	}
	s.ui.Say(fmt.Sprintf("Client certificate %s is imported in %s: %s, issued by %s, SHA-256 %s, until %s.", r.Name, env, r.Subject, r.Issuer, r.Fingerprint[:16], r.NotAfter.Local().Format("2006-01-02")))
	s.ui.Say("A rule uses it with `" + s.a.Prog + " egress allow HOST --inspect --client-cert " + string(r.Name) + "`. The key stays in the daemon: no machine sees it, and nothing shows it again.")
	if w := clientCertWarning(r); w != "" {
		s.ui.Say("WARNING: it " + w + ".")
	}
	return nil
}

func (c *CertsClientShowCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	r, err := s.cl.ClientCert(s.ctx, env, c.Name)
	if err != nil {
		return err
	}
	if c.PEM {
		s.ui.Say(strings.TrimRight(r.Certificate, "\n"))
		return nil
	}
	s.ui.Say(fmt.Sprintf("%s in %s: %s", r.Name, env, r.Subject))
	s.ui.Say("  issued by " + r.Issuer + "; serial " + r.Serial + "; " + r.KeyType + " key; " + fmt.Sprint(r.Chain) + " certificate(s) held")
	s.ui.Say("  valid " + r.NotBefore.Local().Format("2006-01-02") + " to " + r.NotAfter.Local().Format("2006-01-02") + "; SHA-256 " + r.Fingerprint)
	if w := clientCertWarning(r); w != "" {
		s.ui.Say("  WARNING: " + w)
	}
	for _, ru := range r.Rules {
		s.ui.Say("  used by rule " + ru.ID + " for " + ru.Host)
	}
	if r.LastUsed != nil {
		s.ui.Say("  last presented " + r.LastUsed.Local().Format("2006-01-02 15:04:05"))
	}
	return nil
}

func (c *CertsClientRemoveCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	if err := s.cl.DeleteClientCert(s.ctx, env, c.Name, c.Force); err != nil {
		return err
	}
	s.ui.Say("Removed client certificate " + c.Name + " from " + env + "; its key is erased.")
	return nil
}

type CertsListCmd struct {
	Machine string `name:"machine" help:"Only this machine's."`
	Revoked bool   `name:"revoked" help:"Only the revoked ones."`
	Live    bool   `name:"live" help:"Only the ones that are not revoked."`
	certsEnvFlag
}

type CertsGrantsCmd struct{ certsEnvFlag }

type CertsGrantCmd struct {
	Machine string   `arg:"" help:"The machine."`
	Names   []string `arg:"" optional:"" help:"Names besides its own (<machine>.<zone>): a label under the zone (api), a name that ends in the zone, or an address of the peers range. At most 16."`
	Adopt   bool     `name:"adopt" help:"Grant what the machine's Vagrantfile asks for (its certificates setting)."`
	Decline bool     `name:"decline" help:"Decline what the machine's Vagrantfile asks for."`
	Revoke  bool     `name:"revoke" help:"Take the machine's grant away, and revoke every certificate it holds."`
	certsEnvFlag
}

type CertsIssueCmd struct {
	Machine string   `arg:"" help:"The machine the certificate is for."`
	Name    []string `name:"name" help:"A name (default: the machine's own): a label under the zone, or a name that ends in it. Repeat for more. With --csr they must be the request's."`
	CSR     string   `name:"csr" help:"A PEM certificate request (a file, or - for standard input): you hold its key, and nothing of it is kept. Without it the plugin makes a P-256 key and it is shown once."`
	Client  bool     `name:"client" help:"Also for client authentication."`
	Days    int      `name:"days" help:"Fewer days than the policy gives (1 to 90)."`
	Out     string   `name:"out" help:"A folder to write cert.pem, chain.pem, root.pem and, when the plugin made the key, key.pem (mode 0600) in; it must not hold them yet. Without --out the certificate is printed, and a key is refused."`
	certsEnvFlag
}

type CertsRevokeCmd struct {
	Serial string `arg:"" help:"The certificate's serial (hex; see 'certs list')."`
	certsEnvFlag
}

type CertsPolicyCmd struct {
	Days int `arg:"" optional:"" help:"How many days a certificate lasts when issued (1 to 90). Without it the policy is shown."`
	certsEnvFlag
}

func (c *CertsListCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	if c.Revoked && c.Live {
		return failf("--revoked and --live exclude each other.")
	}
	l, err := s.cl.InternalCerts(s.ctx, env, c.Machine)
	if err != nil {
		return err
	}
	var shown []api.CertInternal
	for _, x := range l.Certificates {
		if c.Revoked && !x.Revoked || c.Live && x.Revoked {
			continue
		}
		shown = append(shown, x)
	}
	if s.ui.mr {
		for _, x := range shown {
			s.ui.Record(string(x.Machine), "cert-internal", x.Serial, strings.Join(x.Names, ","), x.NotAfter.UTC().Format(time.RFC3339), fmt.Sprint(x.Revoked))
		}
		return nil
	}
	if len(shown) == 0 {
		s.ui.Say("No certificate of the machines' own.")
		return nil
	}
	for _, x := range shown {
		state := "until " + x.NotAfter.Local().Format("2006-01-02 15:04")
		if x.Revoked {
			state = "REVOKED"
			if x.Reason != "" {
				state += " (" + x.Reason + ")"
			}
		}
		s.ui.Say(fmt.Sprintf("%s  %-12s %s  %s; asked by %s", x.Serial, x.Machine, strings.Join(x.Names, ", "), state, x.By))
	}
	return nil
}

func (c *CertsGrantsCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	g, err := s.cl.CertGrants(s.ctx, env)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, x := range g.Grants {
			s.ui.Record(string(x.Machine), "cert-grant", x.Own, strings.Join(x.Names, ","), x.Source)
		}
		for _, p := range g.Proposals {
			s.ui.Record(string(p.Machine), "cert-proposal", p.State, strings.Join(p.Names, ","), p.Problem)
		}
		return nil
	}
	if len(g.Grants)+len(g.Proposals) == 0 {
		s.ui.Say("No machine of " + env + " may hold certificates (`" + s.a.Prog + " certs grant MACHINE`).")
		return nil
	}
	for _, x := range g.Grants {
		own := x.Own
		if own == "" {
			own = "(no name of its own)"
		}
		line := fmt.Sprintf("%-12s %s", x.Machine, own)
		if len(x.Names) > 0 {
			line += " and " + strings.Join(x.Names, ", ")
		}
		s.ui.Say(line + "  (" + x.Source + ")")
	}
	for _, p := range g.Proposals {
		line := fmt.Sprintf("%-12s asks for %s (%s)", p.Machine, strings.Join(p.Names, ", "), p.State)
		if len(p.Names) == 0 {
			line = fmt.Sprintf("%-12s asks for certificates for its own names (%s)", p.Machine, p.State)
		}
		if p.Problem != "" {
			line += ": " + p.Problem
		}
		s.ui.Say(line + "; `" + s.a.Prog + " certs grant " + string(p.Machine) + " --adopt` grants it")
	}
	return nil
}

func (c *CertsGrantCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	n := 0
	for _, b := range []bool{c.Adopt, c.Decline, c.Revoke} {
		if b {
			n++
		}
	}
	if n > 1 || n == 1 && len(c.Names) > 0 {
		return failf("--adopt, --decline and --revoke are each alone, and take no names.")
	}
	switch {
	case c.Adopt:
		g, err := s.cl.AdoptCertGrant(s.ctx, env, c.Machine)
		if err != nil {
			return err
		}
		s.ui.Say(fmt.Sprintf("%s may hold certificates for %s%s.", c.Machine, g.Own, plus(g.Names)))
	case c.Decline:
		if err := s.cl.DeclineCertGrant(s.ctx, env, c.Machine); err != nil {
			return err
		}
		s.ui.Say("Declined what the Vagrantfile of " + c.Machine + " asks for; it asks again only if it changes.")
	case c.Revoke:
		if err := s.cl.RevokeCertGrant(s.ctx, env, c.Machine); err != nil {
			return err
		}
		s.ui.Say(c.Machine + " may hold no certificates now, and the ones it held are revoked (its agent removes them within a minute).")
	default:
		g, err := s.cl.SetCertGrant(s.ctx, env, c.Machine, c.Names)
		if err != nil {
			return err
		}
		own := g.Own
		if own == "" {
			own = "no name of its own"
		}
		s.ui.Say(fmt.Sprintf("%s may hold certificates for %s%s.", c.Machine, own, plus(g.Names)))
	}
	return nil
}

func plus(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return " and " + strings.Join(names, ", ")
}

func (c *CertsIssueCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	req := api.CertIssueRequest{Machine: api.Name(c.Machine), Names: c.Name, ClientAuth: c.Client, LifetimeDays: c.Days}
	if c.CSR != "" {
		if req.CSR, err = s.readPEMFile("certificate request", c.CSR, api.MaxCertCSR); err != nil {
			return err
		}
	} else if c.Out == "" {
		return failf("Without --csr the plugin makes the key and shows it once: say where it goes with --out FOLDER.")
	}
	// The folder is checked before the key is made: a key that has nowhere to go is not made.
	if c.Out != "" {
		for _, f := range []string{"cert.pem", "chain.pem", "root.pem", "key.pem"} {
			if _, err := os.Lstat(c.Out + string(os.PathSeparator) + f); err == nil {
				return failf("%s holds %s already; it is not overwritten.", c.Out, f)
			}
		}
		if err := os.MkdirAll(c.Out, 0o755); err != nil {
			return failf("The folder %s can't be made: %v.", c.Out, err)
		}
	}
	res, err := s.cl.IssueCertificate(s.ctx, env, req)
	if err != nil {
		return err
	}
	if c.Out == "" {
		_, _ = io.WriteString(s.a.Stdout, res.Certificate)
		s.ui.Say(fmt.Sprintf("Serial %s for %s, until %s.", res.Serial, strings.Join(res.Names, ", "), res.NotAfter.Local().Format("2006-01-02 15:04")))
		return nil
	}
	files := []struct {
		name, data string
		mode       os.FileMode
	}{{"cert.pem", res.Certificate, 0o644}, {"chain.pem", res.Chain, 0o644}, {"root.pem", res.Root, 0o644}}
	if res.PrivateKey != "" {
		files = append([]struct {
			name, data string
			mode       os.FileMode
		}{{"key.pem", res.PrivateKey, 0o600}}, files...)
	}
	for _, f := range files {
		if f.data == "" {
			continue
		}
		fh, err := os.OpenFile(c.Out+string(os.PathSeparator)+f.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.mode)
		if err != nil {
			return failf("%s can't be written: %v. The certificate is issued (serial %s) and %s", f.name, err, res.Serial, map[bool]string{true: "its key is lost with this answer: revoke it and issue again.", false: "you hold its key."}[res.PrivateKey != ""])
		}
		_, werr := fh.WriteString(f.data)
		if cerr := fh.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return failf("%s can't be written: %v.", f.name, werr)
		}
	}
	s.ui.Say(fmt.Sprintf("Serial %s for %s, until %s; the files are in %s.", res.Serial, strings.Join(res.Names, ", "), res.NotAfter.Local().Format("2006-01-02 15:04"), c.Out))
	return nil
}

func (c *CertsRevokeCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	if err := s.cl.RevokeCertificate(s.ctx, env, strings.ToLower(c.Serial)); err != nil {
		return err
	}
	s.ui.Say("Revoked " + c.Serial + "; the machine's agent removes it within a minute and does not renew it. (There is no CRL: certificates are short-lived instead.)")
	return nil
}

func (c *CertsPolicyCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	var p api.CertPolicy
	if c.Days == 0 {
		p, err = s.cl.CertPolicy(s.ctx, env)
	} else {
		p, err = s.cl.SetCertPolicy(s.ctx, env, c.Days)
	}
	if err != nil {
		return err
	}
	s.ui.Say(fmt.Sprintf("The machines' certificates last %d day(s) when issued (the agent renews them after two thirds of that).", p.LifetimeDays))
	return nil
}

type CertsOutageCmd struct {
	Strict      bool `name:"strict" xor:"mode" help:"Refuse every inspected connection while the plugin is not running, the names with a certificate in the daemon's cache included."`
	ServeCached bool `name:"serve-cached" xor:"mode" help:"Carry the connections to names whose certificate the daemon holds, still valid, while the plugin is not running (the default)."`
	certsEnvFlag
}

func (c *CertsOutageCmd) Run(s *session) error {
	env, err := s.certsEnv(c.Env)
	if err != nil {
		return err
	}
	var in api.EgressInspectionSettings
	if c.Strict || c.ServeCached {
		in, err = s.cl.SetEgressInspection(s.ctx, env, c.ServeCached)
	} else {
		in, err = s.cl.EgressInspection(s.ctx, env)
	}
	if err != nil {
		return err
	}
	if s.ui.mr {
		s.ui.Record(env, "certs-outage", map[bool]string{true: "serve-cached", false: "strict"}[in.ServeCachedLeaves])
		return nil
	}
	if in.ServeCachedLeaves {
		s.ui.Say("While the certs plugin of " + env + " is not running, connections that rules inspect are carried for the names whose certificate the daemon holds and that is still valid (nothing is renewed meanwhile); the others are refused. `" + s.a.Prog + " certs outage --strict` refuses all.")
	} else {
		s.ui.Say("While the certs plugin of " + env + " is not running, every connection that rules inspect is refused, the names whose certificate the daemon holds included (strict). `" + s.a.Prog + " certs outage --serve-cached` goes back to serving them.")
	}
	return nil
}
