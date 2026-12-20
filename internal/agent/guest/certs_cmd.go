package guest

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// `wei-agent cert get NAME [--name N]... [--dir DIR] [--owner USER] [--reload CMD] [--client]`, `cert list`, `cert rm NAME`: a program in the
// machine asks for a certificate for the machine's own name (docs/egress.md, "Certificates for the machines"). The key is made here and
// never sent; the request goes to the `certs` plugin over its relay, which decides the names from the machine's grant. The agent that runs
// in the machine renews the certificate when 2/3 of its life has gone, runs the reload command after that, and takes the files away if the
// plugin says the certificate was revoked. Run as root.

// CertOptions are what the command takes from the machine; the zero value is the machine's own layout.
type CertOptions struct {
	// StateDir is the agent's folder; RunDir the folder of the files by default; RelayRoot, when set, the folder the relays' own folders are made
	// under (tests). Now is the clock.
	StateDir, RunDir, RelayRoot string
	Now                         func() time.Time
	// NotRoot lets the command run as another user (tests).
	NotRoot bool
}

// socket is the socket of the plugin's relay.
func (o CertOptions) socket() string {
	if o.RelayRoot != "" {
		return api.RelaySocket(filepath.Join(o.RelayRoot, api.CertsPlugin), api.CertsPlugin)
	}
	return api.RelaySocket(api.RelayDir(api.CertsPlugin), api.CertsPlugin)
}

func (o CertOptions) manager() *certManager {
	if o.StateDir == "" {
		o.StateDir = defaultStateDir
	}
	m := newCertManager(o.StateDir, o.RunDir, relayAsk(o.socket()), nil)
	if o.Now != nil {
		m.now = o.Now
	}
	return m
}

// CertMain is the command. args follow `cert`.
func CertMain(args []string, stdout, stderr io.Writer, o CertOptions) int {
	usage := func() {
		fmt.Fprintln(stderr, `usage: wei-agent cert get NAME [--name N]... [--dir DIR] [--owner USER] [--reload CMD] [--client]
       wei-agent cert list [--json]
       wei-agent cert rm NAME

get makes a certificate for NAME (a label such as "api" is "api.<the environment's zone>"; a name that ends in the zone is taken as it is) and
for each --name, and keeps it renewed while the agent runs. It writes cert.pem, key.pem (mode 0600), chain.pem, fullchain.pem and root.pem in
DIR (default /run/wei-agent/certs/NAME). The machine needs a grant (wei certs grant); its own name is <machine>.<zone>. Run as root.`)
	}
	if !certsSupported {
		fmt.Fprintln(stderr, "wei-agent cert: certificates are not available in Windows machines yet (the plugin's relay is a Unix socket)")
		return 1
	}
	if len(args) == 0 {
		usage()
		return 2
	}
	if !o.NotRoot && os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "wei-agent cert: run as root: the key and the agent's records are root's")
		return 1
	}
	m := o.manager()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	switch args[0] {
	case "get":
		return certGet(ctx, m, args[1:], stdout, stderr)
	case "list":
		return certList(m, args[1:], stdout, stderr)
	case "rm":
		if len(args) != 2 {
			usage()
			return 2
		}
		if err := CheckCertName(args[1]); err != nil {
			fmt.Fprintf(stderr, "wei-agent cert: %v\n", err)
			return 2
		}
		ok, err := m.remove(args[1])
		if err != nil {
			fmt.Fprintf(stderr, "wei-agent cert: %v\n", err)
			return 1
		}
		if !ok {
			fmt.Fprintf(stderr, "wei-agent cert: this machine keeps no certificate named %s\n", args[1])
			return 1
		}
		fmt.Fprintf(stdout, "%s is removed (its files too); the plugin still lists it until it ends: a person revokes it with `wei certs revoke`\n", args[1])
		return 0
	default:
		usage()
		return 2
	}
}

type nameList []string

func (n *nameList) String() string     { return strings.Join(*n, ",") }
func (n *nameList) Set(v string) error { *n = append(*n, v); return nil }

// parseInterspersed parses flags that may come before or after the positional arguments.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func certGet(ctx context.Context, m *certManager, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cert get", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var extra nameList
	fs.Var(&extra, "name", "another `name` for the certificate (repeatable): a label under the zone, a name that ends in it, or an address of the peers range")
	dir := fs.String("dir", "", "where the files are written (default "+api.CertsRunDir+"/NAME)")
	owner := fs.String("owner", "", "the `user` that owns key.pem (default root)")
	reload := fs.String("reload", "", "a `command` that the agent runs (by sh -c, as root) after it renews the certificate")
	client := fs.Bool("client", false, "the certificate is for client authentication as well")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "usage: wei-agent cert get NAME [--name N]... [--dir DIR] [--owner USER] [--reload CMD] [--client]")
		return 2
	}
	name := pos[0]
	if err := CheckCertName(name); err != nil {
		fmt.Fprintf(stderr, "wei-agent cert: %v\n", err)
		return 2
	}
	d := *dir
	if d == "" {
		d = filepath.Join(m.runDir, name)
	}
	if !filepath.IsAbs(d) || strings.ContainsAny(d, "\x00\n") || filepath.Clean(d) == "/" {
		fmt.Fprintf(stderr, "wei-agent cert: --dir %q is not an absolute path of a folder of its own\n", d)
		return 2
	}
	mine, err := m.mine(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent cert: %s\n", cleanReply(err.Error()))
		return 1
	}
	if !mine.Granted {
		fmt.Fprintf(stderr, "wei-agent cert: this machine has no grant of certificates yet; a person grants it (wei certs grant %s), or adopts what the Vagrantfile asks for with `certificates`\n", cleanReply(string(mine.Machine)))
		return 1
	}
	rec := &certRecord{Name: name, Dir: filepath.Clean(d), Owner: *owner, Reload: *reload, Client: *client}
	for _, n := range append([]string{name}, extra...) {
		full, err := expandCertName(n, mine.Zone)
		if err != nil {
			fmt.Fprintf(stderr, "wei-agent cert: %v\n", err)
			return 2
		}
		dup := false
		for _, o := range rec.Names {
			dup = dup || o == full
		}
		if !dup {
			rec.Names = append(rec.Names, full)
		}
	}
	if err := m.get(ctx, rec); err != nil {
		fmt.Fprintf(stderr, "wei-agent cert: %s\n", cleanReply(err.Error()))
		return 1
	}
	fmt.Fprintf(stdout, "%s: a certificate for %s in %s (serial %s, until %s)\n", name, strings.Join(rec.Names, ", "), rec.Dir, rec.Serial, rec.NotAfter.Format(time.RFC3339))
	fmt.Fprintf(stdout, "the agent renews it after %s and runs the reload command then\n", rec.renewAt().Format(time.RFC3339))
	return 0
}

// expandCertName turns what a person typed into a name for the request: an address stays; a label is under the zone; a name has its case folded.
func expandCertName(n, zone string) (string, error) {
	n = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(n), "."))
	if n == "" || len(n) > 253 || strings.ContainsAny(n, "*/@ \t\x00") {
		return "", fmt.Errorf("%q is not a name", n)
	}
	if _, err := netip.ParseAddr(n); err == nil {
		return n, nil
	}
	if !strings.Contains(n, ".") {
		if zone == "" {
			return "", fmt.Errorf("%q is a label and the plugin did not say the environment's zone", n)
		}
		return n + "." + zone, nil
	}
	return n, nil
}

func certList(m *certManager, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cert list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the records as JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return 2
	}
	recs, err := m.load()
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent cert: %v\n", err)
		return 1
	}
	if *asJSON {
		if recs == nil {
			recs = []*certRecord{}
		}
		b, _ := json.Marshal(recs)
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tNAMES\tSERIAL\tUNTIL\tFILES\tSTATE")
	for _, r := range recs {
		st := "ok"
		switch {
		case r.Error != "":
			st = "failing: " + r.Error
		case !r.filesThere():
			st = "files missing (the agent makes them again)"
		case !m.now().Before(r.NotAfter):
			st = "expired"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Name, strings.Join(r.Names, ","), r.Serial, r.NotAfter.Format(time.RFC3339), r.Dir, st)
	}
	_ = tw.Flush()
	return 0
}
