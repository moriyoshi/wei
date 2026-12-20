package catalog

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// A service entry (docs/catalog.md): besides a build, the entry says what runs in a machine made from its box: the `lifecycle` (how
// the application is launched, how it is told ready, its hooks: lifecycle.go), the `service` (ports, credentials, connection string)
// and the `parameters` a Vagrantfile may set. The guest agent runs the first start once per machine and checks the health check; the
// daemon makes the credentials volume. Nothing
// in an entry is a secret: the password is made by the daemon on the host (GeneratePassword) or given by the person (the
// `password` parameter, which every service has) and lives in the credentials volume only.

// Limits.
const (
	maxServicePorts = 8
	maxCredFiles    = 16
	maxPublished    = 4
	maxExecArgs     = 32
	maxExecArg      = 1024
)

// The generated password's alphabet and length: letters and digits only, so that it needs no quoting in a URL, a shell, a
// configuration file or SQL; 32 characters of 62 are about 190 bits.
const (
	passwordAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	passwordLength   = 32
)

// PasswordPattern is what a password that a person gives must match: 8 to 128 characters that need no quoting anywhere a
// credential goes (a URL, a shell word, a YAML scalar, SQL): the characters RFC 3986 calls unreserved.
var PasswordPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{8,128}$`)

// Service is what an entry says of the service its machines run.
type Service struct {
	Ports []api.ServicePort
	// CredentialsVolume is the name of the credentials volume; {{machine}} is the machine's name.
	CredentialsVolume string
	// CredentialsFiles are the files of the volume and the text of each, with {{...}} words (CredentialKeys lists the names).
	CredentialsFiles map[string]string
	// Connection is the connection string's shape; it has no {{password}}.
	Connection string
	// Published are the files of the credentials volume that the first start makes, and the daemon puts into the volume afterwards
	// (a kubeconfig, which the server writes only once it runs). The hook leaves each in $WEI_PUBLISH_DIR.
	Published []string `json:",omitempty"` // omitted when empty, so that the recipe hash of an entry that has none is what it was
}

type rawService struct {
	Ports       []rawPort      `yaml:"ports"`
	Credentials rawCredentials `yaml:"credentials"`
	Connection  string         `yaml:"connection"`
}

type rawPort struct {
	Guest int    `yaml:"guest"`
	Name  string `yaml:"name"`
}

type rawCredentials struct {
	Volume    string            `yaml:"volume"`
	Files     map[string]string `yaml:"files"`
	Published []string          `yaml:"published"`
}

var (
	portNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	credVolRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
)

// fixedVars are the words a credential file or the connection string may use besides the parameters: the machine and where it is.
// {{password}} is for the credential files only. A parameter's name is a word too.
var fixedVars = []string{"machine", "environment", "host", "port", "version"}

func parseService(raw *rawEntry, e *Entry, add func(ptr, format string, args ...any)) {
	e.Parameters = parseParameters(raw.Parameters, raw.Service != nil, add)
	if raw.Service == nil {
		if raw.Lifecycle != nil {
			add("/lifecycle", "a lifecycle belongs to a service in this version: add `service:` (or take `lifecycle` out)")
		}
		return
	}
	rs := raw.Service
	sv := &Service{Connection: rs.Connection, CredentialsVolume: rs.Credentials.Volume, CredentialsFiles: map[string]string{}}
	e.Service = sv
	if len(rs.Ports) == 0 {
		add("/service/ports", "required: at least one port the service listens on")
	}
	if len(rs.Ports) > maxServicePorts {
		add("/service/ports", "at most %d ports", maxServicePorts)
	}
	names := map[string]bool{}
	for i, p := range rs.Ports {
		ptr := fmt.Sprintf("/service/ports/%d", i)
		switch {
		case p.Guest < 1 || p.Guest > 65535:
			add(ptr+"/guest", "%d is not a port (1 to 65535)", p.Guest)
		case !portNameRe.MatchString(p.Name):
			add(ptr+"/name", "%q is not a port name: lowercase letters, digits and hyphens, beginning with a letter", p.Name)
		case names[p.Name]:
			add(ptr+"/name", "%q is used twice", p.Name)
		}
		names[p.Name] = true
		sv.Ports = append(sv.Ports, api.ServicePort{Name: p.Name, Port: p.Guest})
	}
	e.Lifecycle = parseLifecycle(raw.Lifecycle, sv.Ports, true, add)
	checkApply(e.Parameters, e.Lifecycle, add)

	known := append([]string{}, fixedVars...)
	connKnown := append([]string{}, fixedVars...) // a parameter with several lines can't be in a connection string
	for _, p := range e.Parameters {
		known = append(known, p.Name)
		if !p.Multiline {
			connKnown = append(connKnown, p.Name)
		}
	}
	if rs.Credentials.Volume == "" {
		sv.CredentialsVolume = "{{machine}}-credentials"
	} else if v, err := expandVars(rs.Credentials.Volume, []string{"machine"}, map[string]string{"machine": "m"}); err != nil {
		add("/service/credentials/volume", "%v", err)
	} else if !credVolRe.MatchString(v) || !api.ValidName(v) {
		add("/service/credentials/volume", "%q is not a volume name once the machine's name is in it", rs.Credentials.Volume)
	}
	if len(rs.Credentials.Files) == 0 {
		add("/service/credentials/files", "required: the files of the credentials volume and what each holds; one is `password: \"{{password}}\"`")
	}
	if len(rs.Credentials.Files) > maxCredFiles {
		add("/service/credentials/files", "at most %d files", maxCredFiles)
	}
	if _, ok := rs.Credentials.Files["password"]; !ok && len(rs.Credentials.Files) > 0 {
		add("/service/credentials/files/password", "required: the service's password is the file `password`")
	}
	for k, t := range rs.Credentials.Files {
		ptr := "/service/credentials/files/" + k
		if clean, why := api.CleanVolumeKey(k); why != "" || clean != k {
			if why == "" {
				why = "is not in normalisation form C"
			}
			add(ptr, "%q is not a file name of a volume: it %s", k, why)
			continue
		}
		if len(t) > 2048 {
			add(ptr, "too long")
		}
		if _, err := expandVars(t, withPassword(known), probeVars(known, true)); err != nil {
			add(ptr, "%v", err)
		}
		if k == "password" && t != "{{password}}" {
			add(ptr, "the password file is exactly {{password}}")
		}
		sv.CredentialsFiles[k] = t
	}
	for i, k := range rs.Credentials.Published {
		ptr := fmt.Sprintf("/service/credentials/published/%d", i)
		if clean, why := api.CleanVolumeKey(k); why != "" || clean != k {
			if why == "" {
				why = "is not in normalisation form C"
			}
			add(ptr, "%q is not a file name of a volume: it %s", k, why)
			continue
		}
		if _, dup := rs.Credentials.Files[k]; dup || slicesContains(sv.Published, k) {
			add(ptr, "%q is a file of the volume already (/service/credentials/files, or listed twice)", k)
			continue
		}
		sv.Published = append(sv.Published, k)
	}
	if len(sv.Published) > maxPublished {
		add("/service/credentials/published", "at most %d files", maxPublished)
	}
	if strings.TrimSpace(rs.Connection) == "" {
		add("/service/connection", "required: the connection string's shape, with no password: postgres://{{user}}@{{host}}:{{port}}/{{database}}")
	} else if _, err := expandVars(rs.Connection, connKnown, probeVars(connKnown, false)); err != nil {
		add("/service/connection", "%v (the connection string never has the password)", err)
	}
}

func hasPort(ps []api.ServicePort, p int) bool {
	for _, x := range ps {
		if x.Port == p {
			return true
		}
	}
	return false
}

func slicesContains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// expandVars fills {{name}} from vars; a word not in allowed is an error naming it.
func expandVars(s string, allowed []string, vars map[string]string) (string, error) {
	var bad string
	out := templateRe.ReplaceAllStringFunc(s, func(m string) string {
		name := templateRe.FindStringSubmatch(m)[1]
		if !slicesContains(allowed, name) {
			if bad == "" {
				bad = name
			}
			return m
		}
		return vars[name]
	})
	if bad != "" {
		return "", fmt.Errorf("{{%s}} is not known here; this text may use: %s", bad, strings.Join(allowed, ", "))
	}
	if strings.Contains(out, "{{") {
		return "", fmt.Errorf("a {{ that is not a {{word}}")
	}
	return out, nil
}

func probeVars(names []string, password bool) map[string]string {
	m := map[string]string{}
	for _, n := range names {
		m[n] = "x"
	}
	if password {
		m["password"] = "x"
	}
	return m
}

// --- Credentials ---------------------------------------------------------------------------------------------------------

// Where says where a service's machine is: for the host in the credentials and the connection string.
type Where struct {
	Machine, Environment, Host, Version string
}

func (e *Entry) vars(w Where, o Resolved) map[string]string {
	m := map[string]string{"machine": w.Machine, "environment": w.Environment, "host": w.Host, "version": w.Version}
	if e.Service != nil && len(e.Service.Ports) > 0 {
		m["port"] = fmt.Sprint(e.Service.Ports[0].Port)
	}
	for k, v := range o.Values {
		m[k] = v
	}
	return m
}

func (e *Entry) allowed() []string {
	out := append([]string{}, fixedVars...)
	for _, p := range e.Parameters {
		out = append(out, p.Name)
	}
	return out
}

// CredentialsVolumeName is the name of a machine's credentials volume.
func (e *Entry) CredentialsVolumeName(machine string) string {
	v, _ := expandVars(e.Service.CredentialsVolume, []string{"machine"}, map[string]string{"machine": machine})
	return v
}

// CredentialKeys lists the files that the daemon puts into the credentials volume before the first boot, sorted: the ones that the
// first boot waits for. The files the first boot makes itself are PublishedKeys.
func (e *Entry) CredentialKeys() []string {
	var ks []string
	for k := range e.Service.CredentialsFiles {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// PublishedKeys lists the files of the credentials volume that the first boot makes (Service.Published).
func (e *Entry) PublishedKeys() []string {
	if e.Service == nil {
		return nil
	}
	return append([]string(nil), e.Service.Published...)
}

// Credentials makes the contents of the credentials volume: every file of the entry with its words filled in. password is the
// service's password (GeneratePassword, or the one the person gave). The result holds the password: it goes to the secret
// volume and nowhere else.
func (e *Entry) Credentials(w Where, o Resolved, password string) (map[string][]byte, error) {
	vars := e.vars(w, o)
	vars["password"] = password
	allowed := append(e.allowed(), "password")
	out := map[string][]byte{}
	for k, t := range e.Service.CredentialsFiles {
		v, err := expandVars(t, allowed, vars)
		if err != nil {
			return nil, fmt.Errorf("credentials file %s: %w", k, err)
		}
		out[k] = []byte(v)
	}
	return out, nil
}

// Connection is the connection string, with no password.
func (e *Entry) Connection(w Where, o Resolved) string {
	v, err := expandVars(e.Service.Connection, e.allowed(), e.vars(w, o))
	if err != nil {
		return ""
	}
	return v
}

// GeneratePassword makes a password from the system's random numbers: 32 letters and digits.
func GeneratePassword() (string, error) {
	max := big.NewInt(int64(len(passwordAlphabet)))
	b := make([]byte, passwordLength)
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("the system's random numbers failed: %w", err)
		}
		b[i] = passwordAlphabet[n.Int64()]
	}
	return string(b), nil
}

// Describe is the entry's service as the API gives it, with no value that could be a secret.
func (e *Entry) Describe() *api.CatalogService {
	if e.Service == nil {
		return nil
	}
	return &api.CatalogService{Ports: append([]api.ServicePort{}, e.Service.Ports...),
		CredentialsVolume: e.Service.CredentialsVolume, CredentialsKeys: append(e.CredentialKeys(), e.Service.Published...), Connection: e.Service.Connection}
}

func withPassword(known []string) []string { return append(append([]string{}, known...), "password") }
