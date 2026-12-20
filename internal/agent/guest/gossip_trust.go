package guest

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// What Git trusts of Gossip's certificate (docs/gossip.md, "The certificate"). Gossip's certificate chains to the environment CA. While the environment's
// `certs` plugin is on, the agent puts that CA in the machine's system trust store (egress_ca.go: the trust file `wei-env-<tag>`), replaced when it is
// rotated, and Git reads that store, so `git clone https://gossip.<zone>:<port>/all.git` needs no setting at all. A per-URL `http.<url>.sslCAInfo` that names a
// copy of the root would break at the first rotation, so `setup` sets none when the store has the CA, and takes away one that an earlier setup made.
//
// Where the store does not have it (the machine is not one the daemon delivers the CA to: no isolation, `via none`, an agent that is too old for it, a
// system whose store the agent can't write) `setup` still sets the per-URL setting, but to a file that the agent keeps (gossipRootFile): the agent's own loop
// (RunGossip) looks at the plugin's root once a tick and rewrites the file when it changed, so a rotation does not break Git.

// defaultGossipRootFile is the file the agent keeps: the root of the plugin, public, readable by every account.
const defaultGossipRootFile = "/etc/wei/gossip/root.pem"

// gossipRootFile is the file the agent keeps up to date ("" in the options: defaultGossipRootFile).
func (o GossipOptions) gossipRootFile() string {
	if o.ManagedRoot != "" {
		return o.ManagedRoot
	}
	return defaultGossipRootFile
}

// rootCerts parses the certificates of a root (checkRootPEM has said that it is only certificates).
func rootCerts(rootPEM string) []*x509.Certificate {
	var out []*x509.Certificate
	rest := []byte(rootPEM)
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			return out
		}
		if c, err := x509.ParseCertificate(b.Bytes); err == nil {
			out = append(out, c)
		}
	}
}

// anchorsHaveAll says whether the files (the agent's trust files of the environment CA) hold every certificate of the root.
func anchorsHaveAll(files []string, want []*x509.Certificate) bool {
	if len(want) == 0 {
		return false
	}
	have := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, c := range rootCerts(string(b)) {
			have[string(c.Raw)] = true
		}
	}
	for _, c := range want {
		if !have[string(c.Raw)] {
			return false
		}
	}
	return true
}

// keepGossipRoot is the agent's part of the fallback: it keeps the file that `setup` points Git at equal to the root the plugin has now. It makes the file
// when the system's store does not have the CA, and rewrites it, where it is, whatever the store has (a machine that got the CA later still has a Git
// setting that names it). Nothing is done when the plugin does not answer, uses the mount, or has no certificate yet. It reports a change to lg.
func keepGossipRoot(o GossipOptions, lg *log.Logger) {
	setup, err := gossipGetSetup(o)
	if err != nil || setup.Transport == api.GossipMount || checkRootPEM(setup.Root) != nil {
		return
	}
	file := o.gossipRootFile()
	cur, rerr := os.ReadFile(file)
	if rerr == nil && bytes.Equal(cur, []byte(setup.Root)) {
		return
	}
	if rerr != nil && envCAInSystemTrust(o.TrustRoot, setup.Root) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return
	}
	if err := writeFileAtomic(file, []byte(setup.Root), 0o644); err != nil {
		if lg != nil {
			lg.Printf("gossip: the root file %s could not be written: %v", file, err)
		}
		return
	}
	if lg != nil {
		lg.Printf("gossip: the root file %s is the plugin's root now", file)
	}
}

// gitConfigGet reads one value of Git's configuration in a scope ("" when it is not set there).
func (o GossipOptions) gitConfigGet(ctx context.Context, scope, key string) (string, bool) {
	var out bytes.Buffer
	if err := o.runGit(ctx, "", &out, io.Discard, "config", "--"+scope, "--get", key); err != nil {
		return "", false
	}
	v := strings.TrimSpace(out.String())
	return v, v != ""
}

// gossipTrustPlan is what setup does about Git's trust of one URL.
type gossipTrustPlan struct {
	base, key string
	scope     string
	ours      map[string]bool // the files an earlier setup wrote and named in a setting
}

// otherScope is the Git scope setup does not write to.
func otherScope(scope string) string {
	if scope == "system" {
		return "global"
	}
	return "system"
}

// dropOurs takes away the setting of the URL where it names a file that setup wrote (and only there: a setting a person made is left alone, and is
// returned). It says what it did, in words, to stdout.
func (p gossipTrustPlan) dropOurs(ctx context.Context, o GossipOptions, stdout, stderr io.Writer) (foreign string, err error) {
	for _, sc := range []string{p.scope, otherScope(p.scope)} {
		v, ok := o.gitConfigGet(ctx, sc, p.key)
		if !ok {
			continue
		}
		if !p.ours[v] {
			if foreign == "" {
				foreign = fmt.Sprintf("%s = %s (scope %s)", p.key, v, sc)
			}
			continue
		}
		if err := o.runGit(ctx, "", io.Discard, io.Discard, "config", "--"+sc, "--unset-all", p.key); err != nil {
			if sc == p.scope {
				return foreign, fmt.Errorf("take away the earlier setting %s: %w", p.key, err)
			}
			fmt.Fprintf(stdout, "left the earlier setting %s = %s in the %s Git configuration: this account can't change it\n", p.key, v, sc)
			continue
		}
		fmt.Fprintf(stdout, "took away the earlier setting %s = %s (scope %s), which an earlier setup made\n", p.key, v, sc)
	}
	return foreign, nil
}
