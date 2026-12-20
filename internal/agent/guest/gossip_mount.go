package guest

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
)

// The shared mount, in the machine (docs/gossip.md, "The shared mount"). The machine has two folders that the daemon attached when its spec said
// `gossip: {transport: mount}`: the export (read-only: the plugin's copy of every machine's refs, a bare repository at <export>/repo.git) and its own
// inbox (read-write: bundles for the plugin to take). `fetch` reads the first with Git's local transport, `push` writes the second.
//
// A push is a bundle: the commits the plugin does not have yet (a thin bundle: what is reachable from the refs but not from what this machine has
// fetched of the others', refs/gossip/*) and the refs, under refs/wei-push/ so that they never are a ref of the repository the bundle is made in. The
// bundle is written under a name the plugin does not look at and renamed when whole, then the agent asks the plugin to take it (POST /v1/intake) and
// says what the plugin made of it.

func (o GossipOptions) exportDir() string {
	if o.ExportDir != "" {
		return o.ExportDir
	}
	return api.GossipExportPath
}

func (o GossipOptions) inboxDir() string {
	if o.InboxDir != "" {
		return o.InboxDir
	}
	return api.GossipInboxPath
}

func exportRepoOf(o GossipOptions) string { return filepath.Join(o.exportDir(), api.GossipExportRepo) }

// gossipUsesMount says whether the repository in dir has its remote `gossip` at the export (a path), which is how setup made it for a machine in mount mode.
func gossipUsesMount(ctx context.Context, o GossipOptions, dir string) bool {
	var out bytes.Buffer
	if err := o.runGit(ctx, dir, &out, io.Discard, "config", "--get", "remote."+gossipRemote+".url"); err != nil {
		return false
	}
	url := strings.TrimSpace(out.String())
	return strings.HasPrefix(url, o.exportDir()+"/") && !strings.Contains(url, "://")
}

// gossipSetupMount is `setup` for a machine that has the mount: no root to trust (nothing here is TLS), the export repository to be trusted by Git (its
// owner is the plugin's account, which Git's ownership check is told is right, for that path alone), and the remote `gossip` of a repository.
func gossipSetupMount(setup api.GossipSetup, repo, scope string, stdout, stderr io.Writer, o GossipOptions) int {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if o.ExportDir == "" && setup.Export != "" && setup.Export != api.GossipExportPath {
		fmt.Fprintf(stderr, "wei-agent gossip: the plugin says the export is at %q: this agent knows %s\n", setup.Export, api.GossipExportPath)
		return 1
	}
	if st, err := os.Stat(exportRepoOf(o)); err != nil || !st.IsDir() {
		fmt.Fprintf(stderr, "wei-agent gossip: there is no repository at %s: the plugin makes it when it is running; try again in a moment\n", exportRepoOf(o))
		return 1
	}
	path := exportRepoOf(o)
	// safe.directory: one line for the path, not one more each time.
	if err := o.runGit(ctx, "", stdout, stderr, "config", "--"+scope, "--replace-all", "safe.directory", path, "^"+regexp.QuoteMeta(path)+"$"); err != nil {
		fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
		return 1
	}
	if repo != "" {
		for _, a := range [][]string{
			{"-C", repo, "config", "remote." + gossipRemote + ".url", path},
			{"-C", repo, "config", "--replace-all", "remote." + gossipRemote + ".fetch", api.GossipExportRefspec},
			{"-C", repo, "config", "remote." + gossipRemote + ".tagOpt", "--no-tags"},
		} {
			if err := o.runGit(ctx, "", stdout, stderr, a...); err != nil {
				fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
				return 1
			}
		}
		// A pushurl of an earlier setup (HTTPS) is not wanted: push is by bundle now.
		_ = o.runGit(ctx, "", io.Discard, io.Discard, "-C", repo, "config", "--unset-all", "remote."+gossipRemote+".pushurl")
	}
	fmt.Fprintf(stdout, "The repository is read from %s (read-only), and pushes are bundles left in %s; no certificate is needed (scope %s)\n", path, o.inboxDir(), scope)
	return 0
}

func gossipStatusMount(setup api.GossipSetup, stdout, stderr io.Writer, o GossipOptions) int {
	path := exportRepoOf(o)
	fmt.Fprintf(stdout, "transport: mount\nrepository: %s (read-only); inbox: %s\n", path, o.inboxDir())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := o.runGit(ctx, "", &out, &out, "-c", "safe.directory="+path, "ls-remote", path); err != nil {
		fmt.Fprintf(stdout, "reachable: no (%s)\n", firstLineOf(out.String(), err))
		return 1
	}
	n := len(strings.Split(strings.TrimSpace(out.String()), "\n")) - btoi(strings.TrimSpace(out.String()) == "")
	fmt.Fprintf(stdout, "reachable: yes (%d refs)\n", n)
	if st, err := os.Stat(o.inboxDir()); err != nil || !st.IsDir() {
		fmt.Fprintf(stdout, "inbox: not there (%s)\n", o.inboxDir())
		return 1
	}
	return 0
}

// pushSpec is one ref to push: the object it is now, and the ref of the machine's namespace it becomes.
type pushSpec struct {
	src, dst, oid string
}

// parsePushArgs reads what `push` is given in mount mode: refspecs (`SRC`, `SRC:DST`, with a leading `+` taken as the force it always is, since the machine's
// namespace is its own) and the options this mode has. Everything else is refused by name, so that an option that Git's push has and a bundle can't
// honour is not silently dropped.
func parsePushArgs(args []string) (specs []string, full bool, err error) {
	for _, a := range args {
		switch {
		case a == "-full" || a == "--full":
			full = true
		case a == "-f" || a == "--force" || a == "-q" || a == "--quiet":
		case a == "--":
		case strings.HasPrefix(a, "-"):
			return nil, false, fmt.Errorf("the option %s is not supported when the repository is read from the shared mount (a push is a bundle of refs): only -full, -f and -q, and refspecs", a)
		default:
			specs = append(specs, a)
		}
	}
	return specs, full, nil
}

var pushDstRe = regexp.MustCompile(`^refs/(heads|tags|wip)/[A-Za-z0-9._/@+=,-]+$`)

func (o GossipOptions) revParse(ctx context.Context, dir string, args ...string) (string, error) {
	var out, errb bytes.Buffer
	if err := o.runGit(ctx, dir, &out, &errb, append([]string{"rev-parse"}, args...)...); err != nil {
		return "", errors.New(firstLineOf(errb.String(), err))
	}
	return strings.TrimSpace(out.String()), nil
}

// resolvePush turns the arguments into the refs to push. With none, the current branch goes to the same branch.
func resolvePush(ctx context.Context, o GossipOptions, dir string, specs []string) ([]pushSpec, error) {
	if len(specs) == 0 {
		b, err := o.revParse(ctx, dir, "--symbolic-full-name", "HEAD")
		if err != nil || !strings.HasPrefix(b, "refs/heads/") {
			return nil, errors.New("nothing to push: name a ref (a branch, or SRC:DST), or switch to a branch")
		}
		specs = []string{b}
	}
	var out []pushSpec
	seen := map[string]bool{}
	for _, sp := range specs {
		sp = strings.TrimPrefix(sp, "+")
		src, dst, hasDst := strings.Cut(sp, ":")
		switch {
		case src == "":
			return nil, fmt.Errorf("%q deletes a ref: deleting a ref is not possible by bundle (use the https transport)", sp)
		case hasDst && dst == "":
			return nil, fmt.Errorf("%q has no destination", sp)
		}
		if strings.HasPrefix(src, "-") {
			return nil, fmt.Errorf("%s is not a ref", src)
		}
		oid, err := o.revParse(ctx, dir, "--verify", "--end-of-options", src)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", src, err)
		}
		if !hasDst {
			full, err := o.revParse(ctx, dir, "--symbolic-full-name", src)
			if err != nil || full == "" {
				if src == "HEAD" {
					if b, e := o.revParse(ctx, dir, "--symbolic-full-name", "HEAD"); e == nil && b != "" && b != "HEAD" {
						full = b
					}
				}
				if full == "" {
					return nil, fmt.Errorf("%s is not a branch or a tag: say where it goes (%s:refs/heads/NAME)", src, src)
				}
			}
			dst = full
		} else if !strings.HasPrefix(dst, "refs/") {
			dst = "refs/heads/" + dst
		}
		if !pushDstRe.MatchString(dst) || strings.Contains(dst, "..") || strings.Contains(dst, "//") || strings.Contains(dst, "namespaces") {
			return nil, fmt.Errorf("%s is not a place that a machine writes: refs/heads/, refs/tags/ or refs/wip/", dst)
		}
		if seen[dst] {
			return nil, fmt.Errorf("%s is pushed twice", dst)
		}
		seen[dst] = true
		out = append(out, pushSpec{src: src, dst: dst, oid: oid})
	}
	if len(out) > api.MaxGossipBundleRefs {
		return nil, fmt.Errorf("more than %d refs in one push", api.MaxGossipBundleRefs)
	}
	return out, nil
}

// emptyBundle is a bundle of refs whose objects the plugin has (or this machine just fetched from it): the header and a pack of no objects.
func emptyBundle(specs []pushSpec) []byte {
	var b bytes.Buffer
	b.WriteString("# v2 git bundle\n")
	for _, s := range specs {
		fmt.Fprintf(&b, "%s %s%s\n", s.oid, api.GossipPushRefPrefix, s.dst)
	}
	b.WriteString("\n")
	var pk bytes.Buffer
	pk.WriteString("PACK")
	_ = binary.Write(&pk, binary.BigEndian, uint32(2))
	_ = binary.Write(&pk, binary.BigEndian, uint32(0))
	sum := sha1.Sum(pk.Bytes())
	b.Write(pk.Bytes())
	b.Write(sum[:])
	return b.Bytes()
}

// gossipPushBundle is `push` in mount mode.
func gossipPushBundle(ctx context.Context, dir string, args []string, stdout, stderr io.Writer, o GossipOptions) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "wei-agent gossip: "+format+"\n", a...)
		return 1
	}
	specArgs, full, err := parsePushArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "wei-agent gossip: %v\n", err)
		return 2
	}
	inbox := o.inboxDir()
	if st, err := os.Stat(inbox); err != nil || !st.IsDir() {
		return fail("this machine has no inbox at %s: its spec says `gossip: {transport: mount}` and the plugin is on, or the inbox is not attached yet", inbox)
	}
	specs, err := resolvePush(ctx, o, dir, specArgs)
	if err != nil {
		return fail("%v", err)
	}
	// The refs the bundle names: temporary refs of the machine's own repository, removed when this is done (a bundle can only be made of refs).
	var made []string
	defer func() {
		for _, r := range made {
			_ = o.runGit(context.Background(), dir, io.Discard, io.Discard, "update-ref", "-d", r)
		}
	}()
	tmpRefs := []string{}
	for _, s := range specs {
		ref := api.GossipPushRefPrefix + s.dst
		var errb bytes.Buffer
		if err := o.runGit(ctx, dir, io.Discard, &errb, "update-ref", ref, s.oid); err != nil {
			return fail("%s", firstLineOf(errb.String(), err))
		}
		made = append(made, ref)
		tmpRefs = append(tmpRefs, ref)
	}
	var rb [6]byte
	_, _ = rand.Read(rb[:])
	name := fmt.Sprintf("wei-%d-%s%s", time.Now().Unix(), hex.EncodeToString(rb[:]), api.GossipBundleSuffix)
	tmp := filepath.Join(inbox, "."+name+".tmp")
	defer os.Remove(tmp)
	makeBundle := func(thin bool) error {
		_ = os.Remove(tmp)
		bargs := append([]string{"bundle", "create", "-q", tmp}, tmpRefs...)
		if thin {
			bargs = append(bargs, "--not", "--glob=refs/gossip/*")
		}
		var errb bytes.Buffer
		if err := o.runGit(ctx, dir, io.Discard, &errb, bargs...); err != nil {
			return errors.New(firstLineOf(errb.String(), err))
		}
		return nil
	}
	if err := makeBundle(!full); err != nil {
		if !strings.Contains(err.Error(), "empty bundle") {
			return fail("%v", err)
		}
		// Everything is in what this machine has fetched from the plugin already: the bundle is the refs alone.
		if err := os.WriteFile(tmp, emptyBundle(specs), 0o644); err != nil {
			return fail("%v", err)
		}
	}
	st, err := os.Stat(tmp)
	if err != nil {
		return fail("%v", err)
	}
	if st.Size() > api.MaxGossipBundleBytes {
		return fail("the bundle is %d MiB, more than the %d MiB the plugin takes: push fewer commits at a time", st.Size()>>20, api.MaxGossipBundleBytes>>20)
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return fail("%v", err)
	}
	final := filepath.Join(inbox, name)
	if err := os.Rename(tmp, final); err != nil {
		return fail("%v", err)
	}
	// Ask the plugin to take it; the answer lists what it looked at (sixteen files at most in a call, so a crowded inbox takes a few calls).
	var mine api.GossipBundleResult
	var res api.GossipIntake
	busy := 0
	for i := 0; i < 4 && mine.Name == ""; i++ {
		code, b, err := gossipCall(o, "POST", "/v1/intake")
		if code == http.StatusTooManyRequests && busy < 12 {
			// The daemon lets a machine's calls through at a rate (a burst of ten, then one every two seconds): a script that pushes in a loop waits, it does not fail.
			busy++
			i--
			time.Sleep(intakeRetryWait)
			continue
		}
		if err != nil {
			_ = os.Remove(final)
			return fail("the plugin did not take the bundle: %v", err)
		}
		res = api.GossipIntake{}
		if err := json.Unmarshal(b, &res); err != nil {
			return fail("the plugin's answer can't be read: %v", err)
		}
		for _, r := range res.Bundles {
			if r.Name == name {
				mine = r
			}
			// What an earlier push of this machine left (the plugin can't remove it: the inbox is read-only for it) is cleaned up once the plugin has said what it
			// is; files that are not this agent's are left alone.
			if r.Name != name && strings.HasPrefix(r.Name, "wei-") && (r.State == api.GossipBundleSeen || r.State == api.GossipBundleRejected || r.State == api.GossipBundleAccepted) {
				_ = os.Remove(filepath.Join(inbox, r.Name))
			}
		}
	}
	if mine.Name == "" {
		return fail("the plugin did not look at the bundle %s: the inbox has too many files; remove the ones you don't need from %s", name, inbox)
	}
	_ = os.Remove(final)
	switch mine.State {
	case api.GossipBundleAccepted, api.GossipBundleSeen:
		for _, s := range specs {
			fmt.Fprintf(stdout, "pushed %s -> %s (%s)\n", s.src, s.dst, shortOID(s.oid))
		}
		if !res.UpdatedExport {
			fmt.Fprintln(stdout, "(the plugin has not updated the repository the others read yet: it does within a few seconds)")
		}
		return 0
	}
	return fail("the plugin did not take the push: %s", mine.Reason)
}

// intakeRetryWait is how long a push waits when the daemon says the machine calls the plugin too often.
var intakeRetryWait = 2 * time.Second

func shortOID(s string) string {
	if len(s) > 10 {
		return s[:10]
	}
	return s
}
