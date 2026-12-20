//go:build !windows

package guest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// Trust coverage (docs/egress.md, "Programs that do not trust the CA"). The system's trust store is read by most programs, but some keep a
// store of their own or look somewhere else: Node.js (NODE_EXTRA_CA_CERTS adds to its own list), Python's requests (its own bundle, or
// REQUESTS_CA_BUNDLE), Java (a cacerts file), Firefox (a database in a profile). What the agent can do safely it does, in files of its own
// name that it removes with the CAs. It is made over every CA the machine has (the environment CA, and the inspection CA while a rule inspects):
//
//   - /usr/local/share/wei-egress/ca.pem (the certificates) and ca-bundle.pem (the system's bundle with the CAs added), public files, and one
//     ca-<kind>.pem for each, for Java;
//   - the variables NODE_EXTRA_CA_CERTS and REQUESTS_CA_BUNDLE, in /etc/profile.d/wei-egress-ca.sh and in lines of /etc/environment that carry
//     the CA's own marker (a variable that something else already sets there is left alone, and the report says so);
//   - a Java cacerts file that the system does not rebuild, through keytool, under an alias of the agent's own for each CA.
//
// Programs already running keep the environment they have, and services started before the CA arrived do not have the variables until they
// are restarted: the report says so. The report is what the agent found on this machine, for a person to read; the host acts on none of it.

const (
	caCoverMarker    = "wei-egress-ca"
	caCoverDir       = "/usr/local/share/wei-egress"
	javaAliasBase    = "wei-egress-" // the inspection CA's alias is javaAliasBase + the tag; the environment CA's is javaEnvAliasBase + the tag
	javaEnvAliasBase = "wei-env-"
	javaStorePass    = "changeit"
)

var systemBundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",                // Debian, Ubuntu, Alpine, Arch
	"/etc/pki/tls/certs/ca-bundle.crt",                  // Fedora, RHEL
	"/etc/ssl/ca-bundle.pem",                            // SUSE
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem", // RHEL
}

// debianJava is the cacerts that Debian's ca-certificates-java rebuilds from the system's store whenever update-ca-certificates runs.
const debianJava = "/etc/ssl/certs/java/cacerts"

func (u *unixCAStore) javaStores() []string {
	var out []string
	for _, pat := range []string{"/usr/lib/jvm/*/lib/security/cacerts", "/usr/lib/jvm/*/jre/lib/security/cacerts", "/opt/*/lib/security/cacerts", "/opt/*/jre/lib/security/cacerts"} {
		m, _ := filepath.Glob(u.p(pat))
		out = append(out, m...)
	}
	sort.Strings(out)
	// A cacerts that is a link to Debian's (the package makes it so) is the system's, not ours to edit.
	var keep []string
	for _, p := range out {
		if dst, err := filepath.EvalSymlinks(p); err == nil && dst == u.p(debianJava) {
			continue
		}
		keep = append(keep, p)
	}
	return keep
}

func (u *unixCAStore) hasJava() bool {
	if fileExists(u.p(debianJava)) {
		return true
	}
	m, _ := filepath.Glob(u.p("/usr/lib/jvm/*"))
	return len(m) > 0 || u.have("java")
}

func (u *unixCAStore) hasFirefox() bool {
	for _, p := range []string{"/usr/lib/firefox", "/usr/lib/firefox-esr", "/usr/lib64/firefox", "/snap/firefox", "/opt/firefox", "/usr/bin/firefox"} {
		if _, err := os.Stat(u.p(p)); err == nil {
			return true
		}
	}
	return false
}

func javaAlias(c coverCA) string {
	if c.Kind == api.EgressCAEnvironment {
		return javaEnvAliasBase + c.Label
	}
	return javaAliasBase + c.Label
}

func (c coverCA) file() string { return "ca-" + c.Kind + ".pem" }

// Cover is called after a certificate went into the system's store, or went out while another stays: it makes the programs with a store of their own
// trust every CA in cas, and takes away what was made for the CAs in gone.
func (u *unixCAStore) Cover(cas, gone []coverCA) []api.EgressCACoverage {
	names := caNames(cas)
	out := []api.EgressCACoverage{{Target: "Programs that use the system's trust store (curl, git, Go, the system's Python and OpenSSL, browsers of the system)", State: api.CoverageCovered,
		Detail: names + ": in the system's store"}}
	dir := u.p(caCoverDir)
	own := "# " + egressMarker + ": written by the wei agent; removed with the CAs of the environment.\n"
	caPath := filepath.Join(dir, "ca.pem")
	var all strings.Builder
	for _, c := range cas {
		all.Write(c.PEM)
	}
	var env [][2]string

	// Node.js: its extra file, which is added to its own list.
	node := api.EgressCACoverage{Target: "Node.js (NODE_EXTRA_CA_CERTS)"}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		node.State, node.Detail = api.CoverageNot, "the agent could not make "+caCoverDir+": "+err.Error()
	} else if _, err := writeOwned(caPath, own+all.String(), 0o644); err != nil {
		node.State, node.Detail = api.CoverageNot, err.Error()
	} else {
		env = append(env, [2]string{"NODE_EXTRA_CA_CERTS", filepath.Join(caCoverDir, "ca.pem")})
		node.State, node.Detail = api.CoverageCovered, "set for new sessions and services in /etc/environment and /etc/profile.d; programs and services already running need a restart"
	}
	out = append(out, node)

	// Python's requests (and pip, the AWS CLI's botocore uses another one): the system's bundle with the CAs added.
	py := api.EgressCACoverage{Target: "Python requests and pip (REQUESTS_CA_BUNDLE)"}
	sys := ""
	for _, b := range systemBundles {
		if data, err := os.ReadFile(u.p(b)); err == nil && bytes.Contains(data, []byte("BEGIN CERTIFICATE")) {
			sys = string(data)
			break
		}
	}
	switch {
	case node.State != api.CoverageCovered:
		py.State, py.Detail = api.CoverageNot, "not set: the directory for the agent's files is not usable"
	case sys == "":
		py.State, py.Detail = api.CoverageUnknown, "the system's bundle of authorities was not found, so no bundle with the CAs added was made"
	default:
		bundle := own + strings.TrimRight(sys, "\n") + "\n" + all.String()
		if _, err := writeOwned(filepath.Join(dir, "ca-bundle.pem"), bundle, 0o644); err != nil {
			py.State, py.Detail = api.CoverageNot, err.Error()
		} else {
			env = append(env, [2]string{"REQUESTS_CA_BUNDLE", filepath.Join(caCoverDir, "ca-bundle.pem")})
			py.State, py.Detail = api.CoverageCovered, "the system's bundle with "+names+" added (made when the CAs were put: it does not follow later changes of the system's store); new sessions"
		}
	}
	out = append(out, py)
	if len(env) > 0 {
		out = append(out, u.writeCoverEnv(env)...)
	}

	// Java: its own cacerts, unless the system rebuilds it. A file for each CA, which keytool imports.
	for _, c := range cas {
		if node.State == api.CoverageCovered {
			_, _ = writeOwned(filepath.Join(dir, c.file()), own+string(c.PEM), 0o644)
		}
	}
	if u.hasJava() {
		out = append(out, u.coverJava(cas, gone, dir))
	}
	for _, g := range gone {
		if !containsKind(cas, g.Kind) {
			_, _ = removeOwned(filepath.Join(dir, g.file()))
		}
	}
	if u.hasFirefox() {
		out = append(out, api.EgressCACoverage{Target: "Firefox", State: api.CoverageNot,
			Detail: "Firefox keeps its own store in each profile and does not use the system's: its pages for names these CAs sign fail, unless it is set to trust the system's roots (the policy ImportEnterpriseRoots)"})
	}
	out = append(out, api.EgressCACoverage{Target: "Programs that pin a certificate or carry their own bundle", State: api.CoverageNot,
		Detail: "they refuse the certificates these CAs sign and fail their handshake; the egress log of the environment names an inspected connection"})
	return out
}

func containsKind(cas []coverCA, kind string) bool {
	for _, c := range cas {
		if c.Kind == kind {
			return true
		}
	}
	return false
}

// writeCoverEnv writes the variables, and says for each variable that something else sets whether it was left alone.
func (u *unixCAStore) writeCoverEnv(env [][2]string) []api.EgressCACoverage {
	var out []api.EgressCACoverage
	var lines []string
	var shell strings.Builder
	shell.WriteString("# " + egressMarker + ": written by the wei agent; removed with the CAs of the environment.\n")
	for _, kv := range env {
		lines = append(lines, kv[0]+"="+kv[1])
		shell.WriteString("[ -n \"${" + kv[0] + "-}\" ] || export " + kv[0] + "=" + kv[1] + "\n")
	}
	if err := editBlock(u.p("/etc/environment"), func(cur string) string { return setMarkedLinesFor(cur, caCoverMarker, lines) }); err != nil {
		out = append(out, api.EgressCACoverage{Target: "/etc/environment", State: api.CoverageNot, Detail: "the agent could not write it: " + err.Error()})
	}
	if dirExists(u.p("/etc/profile.d")) {
		if _, err := writeOwned(u.p("/etc/profile.d/wei-egress-ca.sh"), shell.String(), 0o644); err != nil {
			out = append(out, api.EgressCACoverage{Target: "/etc/profile.d", State: api.CoverageNot, Detail: err.Error()})
		}
	}
	return out
}

func (u *unixCAStore) coverJava(cas, gone []coverCA, dir string) api.EgressCACoverage {
	java := api.EgressCACoverage{Target: "Java (cacerts)"}
	stores := u.javaStores()
	debian := fileExists(u.p(debianJava))
	if len(stores) == 0 {
		if debian {
			java.State, java.Detail = api.CoverageCovered, debianJava+" is rebuilt from the system's store by Debian's ca-certificates-java"
		} else {
			java.State, java.Detail = api.CoverageUnknown, "Java is here but no cacerts file was found for the agent to change"
		}
		return java
	}
	if !u.have("keytool") {
		java.State, java.Detail = api.CoverageNot, "Java has its own cacerts and the agent found no keytool to add the CAs to it"
		return java
	}
	var bad, aliases []string
	for _, g := range gone {
		for _, st := range stores {
			_, _ = u.run("keytool", "-delete", "-alias", javaAlias(g), "-keystore", st, "-storepass", javaStorePass) // an earlier one of ours: gone
		}
	}
	for _, c := range cas {
		alias := javaAlias(c)
		aliases = append(aliases, alias)
		for _, st := range stores {
			_, _ = u.run("keytool", "-delete", "-alias", alias, "-keystore", st, "-storepass", javaStorePass) // an earlier one of ours: replaced
			if out, err := u.run("keytool", "-importcert", "-noprompt", "-trustcacerts", "-alias", alias, "-file", filepath.Join(dir, c.file()), "-keystore", st, "-storepass", javaStorePass); err != nil {
				bad = append(bad, fmt.Sprintf("%s: %v %s", st, err, lastLines(out, 1)))
			}
		}
	}
	if len(bad) > 0 {
		java.State, java.Detail = api.CoverageNot, "keytool could not add the CAs: "+strings.Join(bad, "; ")
		return java
	}
	java.State, java.Detail = api.CoverageCovered, fmt.Sprintf("added to %d cacerts file(s) under the alias %s; a Java program that was started earlier keeps what it read", len(stores), strings.Join(aliases, ", "))
	return java
}

// Uncover takes away what Cover made.
func (u *unixCAStore) Uncover(gone []coverCA) error {
	var errs []error
	if err := editBlock(u.p("/etc/environment"), func(cur string) string { return setMarkedLinesFor(cur, caCoverMarker, nil) }); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}
	if _, err := removeOwned(u.p("/etc/profile.d/wei-egress-ca.sh")); err != nil {
		errs = append(errs, err)
	}
	files := []string{"ca.pem", "ca-bundle.pem"}
	for _, g := range gone {
		files = append(files, g.file())
	}
	for _, f := range files {
		if _, err := removeOwned(filepath.Join(u.p(caCoverDir), f)); err != nil {
			errs = append(errs, err)
		}
	}
	_ = os.Remove(u.p(caCoverDir)) // only when it is empty
	if u.have("keytool") {
		for _, g := range gone {
			for _, st := range u.javaStores() {
				if _, err := os.Stat(st); err == nil {
					_, _ = u.run("keytool", "-delete", "-alias", javaAlias(g), "-keystore", st, "-storepass", javaStorePass) // not there: fine
				}
			}
		}
	}
	return errors.Join(errs...)
}
