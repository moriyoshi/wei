package guest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
)

// `wei-agent gossip`: Git in the machine, for the environment's own repository (the Gossip plugin: docs/gossip.md). The repository is at
// https://gossip.<zone>:<port>/ in the machine: the agent carries the connection to the daemon, which carries it to the plugin and says which machine it
// is; the name is a line of the machine's hosts file that the agent keeps, and the certificate is signed by the environment CA, which the machine's system trust
// store has while the environment's certs plugin is on (so Git needs no setting). Where the store lacks it, setup tells Git to trust a root file for that URL
// only (http.<url>.sslCAInfo), a file the agent keeps up to date (gossip_trust.go).
//
//	wei-agent gossip setup [-repo DIR] [-dir DIR] [-scope system|global]
//	wei-agent gossip push [-C DIR] [ARGS...]    git push gossip ARGS (the remote `gossip` that setup made), in DIR when it is given
//	wei-agent gossip fetch [-C DIR] [ARGS...]   git fetch gossip ARGS
//	wei-agent gossip gather [-C DIR]... [-notes PATH=NAME]...   snapshot the machine's trees and notes, push them, and have wei/notes composed (gossip_gather.go)
//	wei-agent gossip status             what is set up, and whether the repository answers
//
// The commands are thin: Git is the program that does the work, and when it is not installed they say so.
//
// A machine whose spec says `gossip transport: mount` reaches the repository by the shared mount instead (gossip_mount.go): the plugin keeps a copy of
// the refs in a read-only folder (/mnt/gossip/repo.git, which `fetch` reads with Git's local transport), and `push` makes a bundle, puts it in the
// machine's own inbox folder (/mnt/gossip-inbox) and asks the plugin to take it. Which of the two a repository uses is the URL of its remote `gossip`.

// GossipOptions are what the command depends on (tests change them).
type GossipOptions struct {
	// Git is the program ("" is `git` of the PATH).
	Git string
	// InfoFile is the relay's info file (the stream's name and port); PluginSocket the socket of the plugin's calls.
	InfoFile, PluginSocket string
	// Euid is the user's id (-1: os.Geteuid); Home the home folder ("" is $HOME).
	Euid int
	// AsRoot makes the command behave as root's (tests: Euid 0 means the process's own).
	AsRoot bool
	Home   string
	// Env is the environment Git runs in (nil: this process's).
	Env []string
	// ExportDir and InboxDir are where the shared mount is in the machine ("" is api.GossipExportPath and api.GossipInboxPath); tests change them.
	ExportDir, InboxDir string
	// StateDir is where the snapshots' repositories are kept ("" is /var/lib/wei-agent/gossip as root, else ~/.local/state/wei/gossip); tests change it.
	StateDir string
	// TrustRoot stands for / when the agent looks at the system's trust files, and ManagedRoot is the file the agent keeps equal to the plugin's root ("" is
	// /etc/wei/gossip/root.pem; gossip_trust.go); tests change them.
	TrustRoot, ManagedRoot string
}

const gossipRemote = "gossip"

func (o GossipOptions) git() string {
	if o.Git != "" {
		return o.Git
	}
	return "git"
}

func (o GossipOptions) info() string {
	if o.InfoFile != "" {
		return o.InfoFile
	}
	return filepath.Join(agentapi.RelayDir("gossip-git"), agentapi.RelayInfoFile)
}

func (o GossipOptions) socket() string {
	if o.PluginSocket != "" {
		return o.PluginSocket
	}
	return agentapi.RelaySocket(agentapi.RelayDir("gossip"), "gossip")
}

func (o GossipOptions) euid() int {
	if o.AsRoot {
		return 0
	}
	if o.Euid != 0 {
		return o.Euid
	}
	return os.Geteuid()
}

// GossipMain is the command. args follow `gossip`.
func GossipMain(args []string, stdout, stderr io.Writer, o GossipOptions) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: wei-agent gossip setup|push|fetch|gather|status ...")
		return 2
	}
	switch args[0] {
	case "setup":
		code := gossipSetup(args[1:], stdout, stderr, o)
		if code == 0 {
			linkSkillsAfterSetup(args[1:], stdout, stderr)
		}
		return code
	case "push", "fetch":
		return gossipGit(args[0], args[1:], stdout, stderr, o)
	case "status":
		return gossipStatus(stdout, stderr, o)
	case "gather":
		return gossipGather(args[1:], stdout, stderr, o)
	}
	fmt.Fprintf(stderr, "wei-agent gossip: %q is not a command: setup, push, fetch, gather, status\n", args[0])
	return 2
}

// gossipInfo reads the relay's info file: the name and port Git uses.
func gossipInfo(o GossipOptions) (agentapi.RelayInfo, error) {
	var ri agentapi.RelayInfo
	b, err := os.ReadFile(o.info())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ri, errors.New("the Gossip plugin is not on for this machine's environment (a person turns it on: wei plugin enable gossip)")
		}
		return ri, err
	}
	if err := json.Unmarshal(b, &ri); err != nil || ri.Host == "" || ri.Port < agentapi.MinRelayPort || ri.Port > 65535 {
		return ri, fmt.Errorf("%s is not what the agent writes", o.info())
	}
	return ri, nil
}

func (ri gossipURL) base() string { return "https://" + ri.Host + ":" + strconv.Itoa(ri.Port) + "/" }

type gossipURL agentapi.RelayInfo

// gossipCall makes one request to the plugin through its socket (the daemon authenticates the machine: the answer is for this one) and returns the status
// and the body, at most 256 KiB.
func gossipCall(o GossipOptions, method, path string) (int, []byte, error) {
	c, err := net.DialTimeout("unix", o.socket(), 10*time.Second)
	if err != nil {
		return 0, nil, fmt.Errorf("the plugin is not reachable here (%v): is Gossip on for this environment?", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Minute))
	req, _ := http.NewRequest(method, "http://plugin"+path, nil)
	req.Header.Set("Connection", "close")
	if err := req.Write(c); err != nil {
		return 0, nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		return 0, nil, fmt.Errorf("the plugin did not answer: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode != 200 {
		var e struct{ Error string }
		_ = json.Unmarshal(b, &e)
		if e.Error == "" {
			e.Error = "HTTP " + strconv.Itoa(resp.StatusCode)
		}
		return resp.StatusCode, nil, errors.New(e.Error)
	}
	return resp.StatusCode, b, nil
}

// gossipGetSetup asks the plugin, through its socket, for the name and the root.
func gossipGetSetup(o GossipOptions) (api.GossipSetup, error) {
	var s api.GossipSetup
	_, b, err := gossipCall(o, "GET", "/v1/setup")
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("the plugin's answer can't be read: %w", err)
	}
	return s, nil
}

// checkRootPEM says that the text is certificates and nothing else (a root to trust is not a place for anything else).
func checkRootPEM(root string) error {
	rest, n := []byte(root), 0
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			return fmt.Errorf("the root has a %q block: only certificates are taken", b.Type)
		}
		if _, err := x509.ParseCertificate(b.Bytes); err != nil {
			return fmt.Errorf("the root has a certificate that can't be read: %w", err)
		}
		n++
	}
	if n == 0 || n > 4 || len(bytes.TrimSpace(rest)) != 0 {
		return errors.New("the root is not one to four certificates")
	}
	return nil
}

func (o GossipOptions) runGit(ctx context.Context, dir string, stdout, stderr io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, o.git(), args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if o.Env != nil {
		cmd.Env = o.Env
	}
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return err
		}
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return errors.New("git is not installed in this machine: install it with the system's package manager, then run this again")
		}
		return err
	}
	return nil
}

func gossipSetup(args []string, stdout, stderr io.Writer, o GossipOptions) int {
	fs := flag.NewFlagSet("gossip setup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", "", "also add the remote `gossip` to the Git repository in `DIR`")
	dir := fs.String("dir", "", "keep a copy of the root certificate in `DIR` for Git to trust, when the system's trust store lacks the environment CA (default: the file the agent keeps up to date, /etc/wei/gossip/root.pem)")
	scope := fs.String("scope", "", "Git's `scope` for the trust setting: system or global (default system as root, else global)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: wei-agent gossip setup [-repo DIR] [-dir DIR] [-scope system|global]")
		return 2
	}
	root := o.euid() == 0
	if *scope == "" {
		*scope = map[bool]string{true: "system", false: "global"}[root]
	}
	if *scope != "system" && *scope != "global" {
		fmt.Fprintf(stderr, "wei-agent gossip: -scope %q: system or global\n", *scope)
		return 2
	}
	ri, infoErr := gossipInfo(o)
	setup, err := gossipGetSetup(o)
	if err != nil {
		if infoErr != nil {
			err = infoErr
		}
		fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
		return 1
	}
	if setup.Transport == api.GossipMount {
		return gossipSetupMount(setup, *repo, *scope, stdout, stderr, o)
	}
	if infoErr != nil {
		fmt.Fprintf(stderr, "wei-agent gossip: %v\n", infoErr)
		return 1
	}
	if setup.Name != ri.Host {
		fmt.Fprintf(stderr, "wei-agent gossip: the plugin's name is %q and this machine's hosts file has %q\n", setup.Name, ri.Host)
		return 1
	}
	if err := checkRootPEM(setup.Root); err != nil {
		fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
		return 1
	}
	base := gossipURL(ri).base()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// Trust is for this URL alone (http.<url>.sslCAInfo), and only when the system's store does not already have the CA that signs Gossip's certificate.
	home := o.Home
	if home == "" {
		home = os.Getenv("HOME")
	}
	plan := gossipTrustPlan{base: base, key: "http." + base + ".sslCAInfo", scope: *scope, ours: map[string]bool{o.gossipRootFile(): true, defaultGossipRootFile: true}}
	if *dir != "" {
		plan.ours[filepath.Join(*dir, "root.pem")] = true
	}
	if home != "" {
		plan.ours[filepath.Join(home, ".config", "wei", "gossip", "root.pem")] = true
	}
	var trustLines []string
	if envCAInSystemTrust(o.TrustRoot, setup.Root) {
		foreign, err := plan.dropOurs(ctx, o, stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
			return 1
		}
		trustLines = append(trustLines, fmt.Sprintf("Git needs no setting for %s: this machine's system trust store has the environment CA, which signs Gossip's certificate, and the agent replaces it when it is rotated", base))
		if foreign != "" {
			trustLines = append(trustLines, fmt.Sprintf("left %s as it is: it is not one that setup made; Git fails against Gossip if that file lacks the environment CA", foreign))
		}
	} else {
		var foreign string
		for _, sc := range []string{*scope, otherScope(*scope)} {
			if v, ok := o.gitConfigGet(ctx, sc, plan.key); ok && !plan.ours[v] {
				foreign = fmt.Sprintf("%s = %s (scope %s)", plan.key, v, sc)
				break
			}
		}
		if foreign != "" {
			trustLines = append(trustLines, fmt.Sprintf("left %s as it is: it is not one that setup made; Git trusts Gossip's certificate only if that file has the environment CA", foreign))
		} else {
			file, kept, err := o.chooseRootFile(*dir, home, root, setup.Root)
			if err != nil {
				fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
				return 1
			}
			if err := o.runGit(ctx, "", stdout, stderr, "config", "--"+*scope, plan.key, file); err != nil {
				fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
				return 1
			}
			trustLines = append(trustLines, fmt.Sprintf("this machine's system trust store does not have the environment CA, so Git trusts %s for %s only (scope %s)", file, base, *scope))
			if kept {
				trustLines = append(trustLines, "the agent keeps that file equal to the environment's root, so a rotation of the CA does not break Git")
			} else {
				trustLines = append(trustLines, "that copy is not kept up to date: after the environment CA is rotated, run this setup again")
			}
		}
	}
	if *repo != "" {
		for _, a := range [][]string{
			{"-C", *repo, "config", "remote." + gossipRemote + ".url", base + strings.TrimPrefix(api.GossipAllRepo, "/")},
			{"-C", *repo, "config", "remote." + gossipRemote + ".pushurl", base + strings.TrimPrefix(api.GossipMeRepo, "/")},
			{"-C", *repo, "config", "--replace-all", "remote." + gossipRemote + ".fetch", "+refs/namespaces/*:refs/gossip/*"},
		} {
			if err := o.runGit(ctx, "", stdout, stderr, a...); err != nil {
				fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
				return 1
			}
		}
	}
	for _, l := range trustLines {
		fmt.Fprintln(stdout, l)
	}
	fmt.Fprintf(stdout, "fetch from %s\n", base+strings.TrimPrefix(api.GossipAllRepo, "/"))
	fmt.Fprintf(stdout, "push to    %s\n", base+strings.TrimPrefix(api.GossipMeRepo, "/"))
	if *repo != "" {
		fmt.Fprintf(stdout, "the remote %s of %s has them (git remote -v)\n", gossipRemote, *repo)
	}
	return 0
}

// chooseRootFile picks the file Git is told to trust when the system's store does not have the CA, and says whether the agent keeps it up to date. -dir asks
// for a copy of the person's own (not kept). Otherwise it is the agent's file (gossip_trust.go), which root writes at once and which another account finds
// there (or, when the agent has not made it yet, takes a copy of its own under ~/.config/wei/gossip, not kept).
func (o GossipOptions) chooseRootFile(dir, home string, isRoot bool, rootPEM string) (file string, kept bool, err error) {
	write := func(f string) error {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			return err
		}
		return writeFileAtomic(f, []byte(rootPEM), 0o644)
	}
	if dir != "" {
		file = filepath.Join(dir, "root.pem")
		return file, false, write(file)
	}
	file = o.gossipRootFile()
	if b, rerr := os.ReadFile(file); rerr == nil && (string(b) == rootPEM || !isRoot) {
		return file, true, nil
	}
	if isRoot {
		return file, true, write(file)
	}
	if home == "" {
		return "", false, errors.New("no home folder: pass -dir")
	}
	file = filepath.Join(home, ".config", "wei", "gossip", "root.pem")
	return file, false, write(file)
}

func gossipGit(verb string, args []string, stdout, stderr io.Writer, o GossipOptions) int {
	dir := ""
	if len(args) >= 2 && args[0] == "-C" {
		dir, args = args[1], args[2:]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	if gossipUsesMount(ctx, o, dir) {
		if verb == "push" {
			return gossipPushBundle(ctx, dir, args, stdout, stderr, o)
		}
		// Git trusts the repository that the plugin owns for this one command (its owner is another account: Git's check of ownership says so otherwise).
		return gossipRun(ctx, o, dir, stdout, stderr, append([]string{"-c", "safe.directory=" + exportRepoOf(o), "fetch", gossipRemote}, args...)...)
	}
	return gossipRun(ctx, o, dir, stdout, stderr, append([]string{verb, gossipRemote}, args...)...)
}

// gossipRun runs Git and returns the exit code the way the commands do.
func gossipRun(ctx context.Context, o GossipOptions, dir string, stdout, stderr io.Writer, args ...string) int {
	if err := o.runGit(ctx, dir, stdout, stderr, args...); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
		return 1
	}
	return 0
}

func gossipStatus(stdout, stderr io.Writer, o GossipOptions) int {
	if setup, err := gossipGetSetup(o); err == nil && setup.Transport == api.GossipMount {
		return gossipStatusMount(setup, stdout, stderr, o)
	}
	ri, err := gossipInfo(o)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
		return 1
	}
	base := gossipURL(ri).base()
	fmt.Fprintf(stdout, "repository: %sall.git (push to %sme.git)\n", base, base)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := o.runGit(ctx, "", &out, &out, "ls-remote", "--heads", base+"all.git"); err != nil {
		fmt.Fprintf(stdout, "reachable: no (%s)\n", firstLineOf(out.String(), err))
		return 1
	}
	fmt.Fprintf(stdout, "reachable: yes (%d branches)\n", len(strings.Split(strings.TrimSpace(out.String()), "\n"))-btoi(strings.TrimSpace(out.String()) == ""))
	return 0
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func firstLineOf(s string, err error) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return err.Error()
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// linkSkillsAfterSetup links the skills that the machine has into the repository that `setup -repo DIR` set up (skills_cmd.go); without -repo it does nothing.
func linkSkillsAfterSetup(args []string, stdout, stderr io.Writer) {
	fs := flag.NewFlagSet("gossip setup", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repo := fs.String("repo", "", "")
	fs.String("dir", "", "")
	fs.String("scope", "", "")
	if fs.Parse(args) != nil || *repo == "" {
		return
	}
	LinkSkillsInRepo(*repo, stdout, stderr)
}
