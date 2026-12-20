package vagrantcli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
	"github.com/moriyoshi/wei/internal/logtext"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
	"github.com/moriyoshi/wei/internal/plugin/pkgfile"
)

// Third-party plugins on the command line (.agents/docs/design/third-party-plugins.md, "Reviewing and accepting"). Everything a publisher wrote
// (the title, the description, the publisher's name, what a refusal quotes) is printed as inert text by the functions below: no escape sequence,
// control, direction or zero-width character reaches the terminal, and a long text is cut.

const (
	// The widths and bounds of the review.
	reviewWidth        = 78
	reviewTitleMax     = 100
	reviewPublisherMax = 80
	reviewSummaryMax   = 300
	reviewDescMax      = 1500
	reviewDescLines    = 16
	reviewSentenceMax  = 400

	// offlineDiskNote is what `plugin inspect` says of the disk limit instead of the daemon's sentence: with no daemon it can't see the pool.
	offlineDiskNote = "The disk limit depends on this computer's storage pool, which this command can't see: on a pool that does not enforce it, the limit is soft: the daemon counts now and then, and until a count stops it the plugin can use all the free space."
)

// plainText makes text that a stranger wrote safe to print: control characters (the escape sequences among them), direction overrides, format and
// private-use characters, and invalid bytes are removed. Lines stay.
func plainText(s string) string {
	s = cleanText(s, false)
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if logtext.Hidden(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Co, r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
}

// plainLine is plainText on one line (runs of white space become one space), cut to max characters.
func plainLine(s string, max int) string {
	s = strings.Join(strings.Fields(plainText(s)), " ")
	if utf8.RuneCountInString(s) > max {
		r := []rune(s)
		s = strings.TrimRight(string(r[:max]), " ") + "..."
	}
	return s
}

// wrapWords breaks text into lines of at most width characters. A word longer than a line is cut. Line breaks of the text stay.
func wrapWords(text string, width int) []string {
	var out []string
	for _, para := range strings.Split(text, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			out = append(out, "")
			continue
		}
		line := ""
		flush := func() {
			if line != "" {
				out = append(out, line)
				line = ""
			}
		}
		for _, w := range words {
			for utf8.RuneCountInString(w) > width {
				flush()
				r := []rune(w)
				out = append(out, string(r[:width]))
				w = string(r[width:])
			}
			switch {
			case line == "":
				line = w
			case utf8.RuneCountInString(line)+1+utf8.RuneCountInString(w) <= width:
				line += " " + w
			default:
				flush()
				line = w
			}
		}
		flush()
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// pkgReview is what the review shows, whichever way it was learned: from the daemon's stored package, from a plugin as an environment has it, or
// from a file that was read without a daemon.
type pkgReview struct {
	Local, Version, Publisher, SignedBy string
	// Sig is who signed the package, as the daemon says (or, for a file read without a daemon, the key alone: Offline).
	Sig                  api.PluginSignature
	Offline              bool
	Digest, ManifestHash string
	Size                 int64
	Title, Description   string
	Perms                []api.PluginPermission
	Skills               []api.PluginSkill
	Review               api.PluginReview
}

func reviewOfPackage(p api.PluginPackage) pkgReview {
	return pkgReview{Local: p.LocalName, Version: p.Version, Publisher: p.Publisher, Digest: p.Digest, ManifestHash: p.Manifest.Hash, Size: p.Size,
		Title: p.Title, Description: p.Description, Perms: p.Manifest.Permissions, Skills: p.Manifest.Skills, Review: p.Review, Sig: p.Signature}
}

// reviewOfPlugin is the review of a third-party plugin as an environment has it. The daemon always sends the review of one; ok is false when it
// did not (the text then has the plugin's own fields and none of the daemon's sentences).
func reviewOfPlugin(p api.Plugin) (rv pkgReview, ok bool) {
	rv = pkgReview{Local: p.Name, Version: p.Source.Version, Publisher: p.Source.Publisher, SignedBy: p.Source.SignedBy, Digest: p.Source.Digest,
		ManifestHash: p.Manifest.Hash, Title: p.Title, Description: p.Description, Perms: p.Manifest.Permissions, Skills: p.Manifest.Skills}
	if p.Source.Signature != nil {
		rv.Sig = *p.Source.Signature
	}
	if p.Review == nil {
		return rv, false
	}
	rv.Review = *p.Review
	return rv, true
}

// reviewOfFile is the review of a file read without a daemon. It can't know the pool, so the disk sentence is the offline one, and "elevated" is
// what the permissions say.
func reviewOfFile(in *manifest.Inspected, size int64) pkgReview {
	m := in.Parsed.Manifest.Normalize()
	rv := in.ReviewOf(false)
	rv.DiskLimit, rv.DiskNote = "", offlineDiskNote
	perms := in.Parsed.Manifest.PermissionViews()
	rv.Elevated = false
	for _, p := range perms {
		if p.Class == api.PermissionElevated {
			rv.Elevated = true
		}
	}
	out := pkgReview{Local: m.Name, Digest: in.Digest, Size: size, Title: m.Title, Description: m.Description, Perms: perms, Skills: in.Parsed.Manifest.SkillViews(), Review: rv, Offline: true}
	if in.Signer != nil {
		out.Sig = api.PluginSignature{State: api.PluginSignatureUnknown, Fingerprint: in.Signer.Fingerprint, KeyType: in.Signer.KeyType}
	}
	if d := in.Parsed.Doc; d != nil {
		out.Version, out.Publisher = d.Version, d.Publisher.Name
	}
	return out
}

func shortDigestWords(d string) string { return "sha256:" + shortHash(d) }

// reviewHeader is the first line of the review, and the one line that stands for a package elsewhere.
func reviewHeader(rv pkgReview) string {
	pub := plainLine(rv.Publisher, reviewPublisherMax)
	if pub == "" {
		pub = "(not named)"
	}
	line := fmt.Sprintf("%s %s   third-party   publisher: %s (claimed)", plainLine(rv.Local, 60), plainLine(rv.Version, 40), pub)
	switch {
	case rv.Sig.State == api.PluginSignatureTrusted:
		line += "   signed by: " + plainLine(rv.Sig.Name, api.MaxTrustName) + " " + plainLine(rv.Sig.Fingerprint, 60)
	case rv.Sig.State == api.PluginSignatureUnknown:
		line += "   signed by a key you have not listed: " + plainLine(rv.Sig.Fingerprint, 60)
	case rv.SignedBy != "":
		line += "   signed by: " + plainLine(rv.SignedBy, 80)
	}
	return line + "   " + shortDigestWords(rv.Digest)
}

// signatureLines say who signed a package, in the daemon's words: a name is the person's own (from the trust list), and the key's comment is the
// key's own text, shown as text. A publisher's name in the manifest is a claim; a signature is the one thing about a package that is not.
func signatureLines(rv pkgReview) []string {
	sig := rv.Sig
	switch sig.State {
	case api.PluginSignatureTrusted:
		l := "Signed by: " + plainLine(sig.Name, api.MaxTrustName) + "   " + plainLine(sig.KeyType, 40) + " " + plainLine(sig.Fingerprint, 60)
		if sig.Comment != "" {
			l += "   key comment: " + plainLine(sig.Comment, 120)
		}
		return []string{l, "  The key is on your trust list, so this package was made by whoever holds it. The publisher named above is still a claim."}
	case api.PluginSignatureUnknown:
		l := "Signed by a key that is not on your trust list: " + plainLine(sig.KeyType, 40) + " " + plainLine(sig.Fingerprint, 60)
		if rv.Offline {
			return []string{l, "  The signature checks out; whether you trust the key is for the daemon's trust list to say (`plugin trust list`)."}
		}
		return []string{l, "  The signature checks out, but that does not say who holds the key: it counts for no more than an unsigned package until you list the key (`plugin trust add`)."}
	}
	return []string{"Signed: no. The publisher named above is only a claim."}
}

// reviewLines is the review: the screen a person reads before a third-party plugin is turned on, in the daemon's words where the daemon has
// words, and the publisher's words only as text, framed as the publisher's.
func reviewLines(rv pkgReview) []string {
	lines := []string{reviewHeader(rv)}
	digest := "Digest: sha256:" + plainLine(rv.Digest, 64)
	if rv.Size > 0 {
		digest += "   (" + humanBytes(rv.Size) + ")"
	}
	lines = append(lines, digest)
	lines = append(lines, signatureLines(rv)...)
	lines = append(lines, "Title: "+plainLine(rv.Title, reviewTitleMax))

	desc := plainText(rv.Description)
	cut := false
	if r := []rune(desc); len(r) > reviewDescMax {
		desc, cut = string(r[:reviewDescMax]), true
	}
	body := wrapWords(desc, reviewWidth-2)
	if len(body) > reviewDescLines {
		body, cut = body[:reviewDescLines], true
	}
	lines = append(lines, "Description, written by the publisher (shown as text, not checked by wei):")
	for _, l := range body {
		lines = append(lines, strings.TrimRight("  "+l, " "))
	}
	if cut {
		lines = append(lines, "  ... (the rest of the description is not shown)")
	}

	lines = append(lines, "It may:")
	if len(rv.Perms) == 0 {
		lines = append(lines, "  - (nothing: it asks for no permission)")
	}
	for _, p := range rv.Perms {
		l := "  - " + plainLine(p.Summary, reviewSummaryMax)
		if p.Class == api.PermissionElevated {
			l += " (elevated)"
		}
		lines = append(lines, l)
	}
	lines = append(lines, skillLines(rv.Local, rv.Skills, rv.Digest)...)
	if len(rv.Skills) > 0 {
		lines = append(lines, "  The names and descriptions above are the publisher's claims, shown as text; the instructions themselves are in the package.")
	}
	for _, st := range rv.Review.Statements {
		lines = append(lines, plainLine(st, reviewSentenceMax))
	}
	lim := rv.Review.Limits
	lines = append(lines, fmt.Sprintf("Limits: memory %d MiB, %d CPU(s), %d processes, volume %s, root disk %d MiB",
		lim.MemoryMiB, lim.CPUs, lim.Processes, humanBytes(lim.VolumeBytes), lim.RootDiskMiB))
	if rv.Review.DiskNote != "" {
		lines = append(lines, plainLine(rv.Review.DiskNote, reviewSentenceMax))
	}
	if rv.Review.DataNote != "" {
		lines = append(lines, plainLine(rv.Review.DataNote, reviewSentenceMax))
	}
	if rv.Review.NotAllowed != "" {
		lines = append(lines, "Not allowed: "+plainLine(rv.Review.NotAllowed, reviewSentenceMax))
	}
	if rv.Review.ServesMachine {
		lines = append(lines, "It serves machines: you say which ones may reach it (--machines all, or machine names).")
	}
	if rv.Review.Elevated {
		lines = append(lines, "elevated: yes")
	}
	return lines
}

func (s *session) printReview(rv pkgReview) {
	for _, l := range reviewLines(rv) {
		s.ui.Say(l)
	}
}

// packageError makes what the daemon said about a package into text that is safe to print and names the field: the daemon's field errors come
// as "POINTER: REASON", not as complaints about a Vagrantfile.
func (s *session) packageError(err error) error {
	var ce *client.Error
	if !errors.As(err, &ce) {
		return err
	}
	if len(ce.Fields) == 0 && ce.Code == "" {
		return err
	}
	if len(ce.Fields) > 0 {
		var lines []string
		for _, f := range ce.Fields {
			lines = append(lines, plainLine(f.Pointer, 200)+": "+plainLine(f.Reason, 400))
		}
		return failf("%s", strings.Join(lines, "\n"))
	}
	return failf("%s", plainLine(ce.Message, 600))
}

// refusalText turns the errors of reading a package (a manifest refused, a file the reader refused) into "POINTER: REASON".
func refusalText(err error) (string, bool) {
	var me *manifest.ManifestError
	if errors.As(err, &me) {
		return plainLine(me.Pointer, 200) + ": " + plainLine(me.Reason, 400), true
	}
	var pe *pkgfile.Error
	if errors.As(err, &pe) {
		return plainLine(pe.Pointer, 200) + ": " + plainLine(pe.Reason, 400), true
	}
	return "", false
}

// hostPath makes a path of the command line absolute against the working folder the session was given.
func (s *session) hostPath(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	if wd, err := s.a.Getwd(); err == nil {
		return filepath.Join(wd, p)
	}
	return p
}

// parseMachines reads --machines: "all", or machine names separated by commas.
func parseMachines(spec string) (api.PluginMachines, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return api.PluginMachines{}, failf("--machines: says no machine: use all, or machine names separated by commas")
	}
	var m api.PluginMachines
	if spec == "all" {
		// The names are an empty list and not null: the daemon refuses null, naming /machines/names.
		m.All, m.Names = true, []string{}
		return m, nil
	}
	for _, n := range strings.Split(spec, ",") {
		n = strings.TrimSpace(n)
		if n == "all" {
			return m, failf("--machines: all says every machine: give it alone, not in a list of names")
		}
		m.Names = append(m.Names, n)
	}
	if errs := m.Validate("--machines"); len(errs) > 0 {
		var lines []string
		for _, e := range errs {
			lines = append(lines, plainLine(e.Pointer, 100)+": "+plainLine(e.Reason, 200))
		}
		return m, failf("%s", strings.Join(lines, "\n"))
	}
	return m, nil
}

// packageRequest asks what is left to ask about turning a third-party plugin on, after its review was printed, and returns the request that
// accepts what was shown: the manifest's hash, the package, the machines. -y skips the question of accepting, never the choice of machines.
func (s *session) packageRequest(env string, rv pkgReview, machines string, yes bool, in *bufio.Reader) (api.PluginSetRequest, error) {
	req := api.PluginSetRequest{Enabled: true, Accept: rv.ManifestHash, Package: rv.Digest}
	switch {
	case !rv.Review.ServesMachine && machines != "":
		return req, failf("--machines: %s serves no machine, so there is none to choose; leave the flag out", plainLine(rv.Local, 60))
	case rv.Review.ServesMachine:
		spec := machines
		if spec == "" {
			if yes {
				return req, failf("--machines: %s serves machines, and -y does not choose them for you: say --machines all, or --machines NAME,NAME", plainLine(rv.Local, 60))
			}
			s.ui.Prompt("Which machines of environment " + env + " may reach it? (all, or names separated by commas): ")
			line, err := in.ReadString('\n')
			if err != nil && line == "" {
				s.ui.Prompt("\n")
				return req, failf("not turned on: no machines were chosen")
			}
			spec = line
		}
		m, err := parseMachines(spec)
		if err != nil {
			return req, err
		}
		req.Machines = &m
	}
	if rv.Review.Elevated {
		if yes {
			s.ui.Say("elevated: yes (accepted with -y; the review is above)")
		} else {
			s.ui.Prompt(fmt.Sprintf("This plugin is elevated. Type its name (%s) to accept and turn it on in environment %s: ", plainLine(rv.Local, 60), env))
			line, err := in.ReadString('\n')
			if err != nil && line == "" {
				s.ui.Prompt("\n")
				return req, failf("not turned on")
			}
			if strings.TrimSpace(line) != rv.Local {
				return req, failf("not turned on: that is not the plugin's name (%s)", plainLine(rv.Local, 60))
			}
		}
		return req, nil
	}
	if !yes {
		ok, err := s.confirm(in, "Accept and turn on? [y/N] ")
		if err != nil {
			return req, err
		}
		if !ok {
			return req, failf("not turned on")
		}
	}
	return req, nil
}

// turnOnPackage is the end of install --enable and of enable for a third-party plugin: ask, then turn it on.
func (s *session) turnOnPackage(env string, rv pkgReview, machines string, yes bool, in *bufio.Reader) error {
	req, err := s.packageRequest(env, rv, machines, yes, in)
	if err != nil {
		return err
	}
	out, err := s.cl.SetPlugin(s.ctx, env, rv.Local, req)
	if err != nil {
		return s.packageError(err)
	}
	s.ui.Say(fmt.Sprintf("Plugin %s is on: %s.", plainLine(out.Name, 60), plainLine(pluginStateWords(out), 300)))
	return nil
}

// sourceWords is the source column of `plugin`.
func sourceWords(p api.Plugin) string {
	if p.Source.Kind != api.PluginSourcePackage {
		return "built in"
	}
	pub := plainLine(p.Source.Publisher, reviewPublisherMax)
	if pub == "" {
		pub = "(not named)"
	}
	line := "third-party: " + pub + " (claimed)  " + shortDigestWords(p.Source.Digest)
	switch {
	case p.Source.Signature != nil && p.Source.Signature.State == api.PluginSignatureTrusted:
		line += "  signed by " + plainLine(p.Source.Signature.Name, api.MaxTrustName)
	case p.Source.Signature != nil && p.Source.Signature.State == api.PluginSignatureUnknown:
		line += "  signed by an unlisted key"
	}
	return line
}

// ---- install ----

type PluginInstallCmd struct {
	File     string `arg:"" help:"A package file (.weiplugin), as 'plugin pack' makes, or an https address of one (then --sha256 is needed). Not the name of a Vagrant plugin."`
	SHA256   string `name:"sha256" help:"The SHA-256 of the file that you expect (64 hexadecimal digits). A file that hashes to another is refused before it is sent, and the daemon checks the bytes it stored. For a file, without it the command hashes the file itself and the daemon checks that; for an address it is required, and the download is dropped if it hashes to another."`
	Follow   bool   `name:"follow" help:"For an address: follow a redirect to another host (it stays https, and the digest is still checked). Without it, a redirect to another host is refused."`
	Daemon   bool   `name:"daemon-fetch" help:"For an address: have the daemon download it, instead of this command. It does so only for an address that plugins.third_party.url_allow lists, and never from a private address."`
	As       string `name:"as" help:"The plugin's local name here (default: the name in the package)."`
	Enable   bool   `name:"enable" help:"Also turn it on in the environment (--env, or the project's), after the review and your acceptance. Without it the package is only staged, and nothing runs."`
	Machines string `name:"machines" help:"With --enable, for a plugin that serves machines: which may reach it, 'all' or machine names separated by commas. A plugin that serves none takes no --machines."`
	Yes      bool   `name:"yes" short:"y" help:"With --enable, accept without asking: you have read the review, which is printed first. It does not choose machines for you (--machines is needed for a plugin that serves them), and a plugin that is elevated is still accepted, with 'elevated: yes' printed."`
	pluginEnvFlag
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)
var hexWord = regexp.MustCompile(`^[0-9a-f]+$`)

func (c *PluginInstallCmd) Run(s *session) error {
	if c.Daemon && !isURL(c.File) {
		return failf("--daemon-fetch: is for an address")
	}
	if !c.Enable {
		if c.Machines != "" {
			return failf("--machines: only with --enable (install alone only stages the package)")
		}
		if c.Yes {
			return failf("--yes: only with --enable (install alone asks nothing)")
		}
	}
	if c.Machines != "" {
		if _, err := parseMachines(c.Machines); err != nil {
			return err
		}
	}
	from := pkgFrom{Arg: c.File, SHA256: c.SHA256, Follow: c.Follow, Daemon: c.Daemon, As: c.As}
	pb, err := s.preparePackage(from)
	if err != nil {
		return err
	}
	defer pb.Close()
	var env string
	if c.Enable {
		if env, err = s.pluginEnv(c.Env); err != nil {
			return err
		}
	} else if err := s.daemon(false); err != nil {
		return err
	}
	pkg, created, err := s.sendPackage(from, pb)
	if err != nil {
		return err
	}
	rv := reviewOfPackage(pkg)
	if s.ui.mr {
		s.ui.Record(rv.Local, "plugin-package", rv.Version, pkg.Digest, fmt.Sprint(created), pkg.Signature.State)
	}
	s.printReview(rv)
	if !created {
		s.ui.Say("The daemon had this package already.")
	}
	if !c.Enable {
		hint := fmt.Sprintf("%s plugin enable %s --env %s", s.a.Prog, plainLine(rv.Local, 60), orWord(c.Env, "ENV"))
		if rv.Review.ServesMachine {
			hint += " --machines all"
		}
		s.ui.Say("Staged. Turn it on with: " + hint)
		if rv.Review.ServesMachine {
			s.ui.Say("(--machines takes all, or the names of the machines that may reach it, separated by commas.)")
		}
		return nil
	}
	in := bufio.NewReader(s.a.Stdin)
	return s.turnOnPackage(env, rv, c.Machines, c.Yes, in)
}

func orWord(s, def string) string {
	if s == "" {
		return def
	}
	return plainLine(s, 80)
}

// ---- packages ----

type PluginPackagesCmd struct {
	JSON bool `name:"json" help:"JSON, with control characters escaped."`
}

func (c *PluginPackagesCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	pk, err := s.cl.PluginPackages(s.ctx)
	if err != nil {
		return s.packageError(err)
	}
	sort.Slice(pk, func(i, j int) bool { return pk[i].LocalName < pk[j].LocalName })
	if c.JSON {
		b, err := json.Marshal(pk)
		if err != nil {
			return err
		}
		s.ui.Raw(escapeJSON(string(b)) + "\n")
		return nil
	}
	if s.ui.mr {
		for _, p := range pk {
			s.ui.Record(p.LocalName, "plugin-package", p.Version, p.Digest, p.Publisher, fmt.Sprint(p.Size), strings.Join(p.EnabledIn, " "), p.Signature.State)
		}
		return nil
	}
	if len(pk) == 0 {
		s.ui.Say("No third-party package is installed. `" + s.a.Prog + " plugin install FILE` stages one.")
		return nil
	}
	for _, p := range pk {
		pub := plainLine(p.Publisher, reviewPublisherMax)
		if pub == "" {
			pub = "(not named)"
		}
		on := "not enabled"
		if len(p.EnabledIn) > 0 {
			on = "enabled in: " + plainLine(strings.Join(p.EnabledIn, ", "), 200)
		}
		sig := "unsigned"
		switch p.Signature.State {
		case api.PluginSignatureTrusted:
			sig = "signed by " + plainLine(p.Signature.Name, api.MaxTrustName)
		case api.PluginSignatureUnknown:
			sig = "signed by an unlisted key"
		}
		s.ui.Say(fmt.Sprintf("%-16s %-10s %s (claimed)  %s  %9s  %s  %s", plainLine(p.LocalName, 16), plainLine(p.Version, 10), pub, shortDigestWords(p.Digest), humanBytes(p.Size), sig, on))
	}
	return nil
}

// ---- inspect ----

type PluginInspectCmd struct {
	File string `arg:"" help:"A package file (.weiplugin)."`
}

func (c *PluginInspectCmd) Run(s *session) error {
	f, err := os.Open(s.hostPath(c.File))
	if err != nil {
		return failf("FILE: %s", plainLine(err.Error(), 300))
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return failf("FILE: %s is not a file", plainLine(c.File, 100))
	}
	in, err := manifest.Inspect(f, manifest.ThirdParty{})
	if err != nil {
		if text, ok := refusalText(err); ok {
			return failf("%s", text)
		}
		return failf("FILE: %s", plainLine(err.Error(), 300))
	}
	s.printReview(reviewOfFile(in, st.Size()))
	return nil
}

// ---- uninstall ----

type PluginUninstallCmd struct {
	Package    string `arg:"" name:"name" help:"The package: the plugin's local name, or the start of its SHA-256 (at least 8 hexadecimal digits)."`
	DeleteData bool   `name:"delete-data" help:"Also delete the plugin's data volume in every environment. Without it the data stays."`
	Yes        bool   `name:"yes" short:"y" help:"Don't ask before --delete-data."`
}

// resolvePackage finds the stored package that a name or the start of a digest means. A name wins over a digest; a digest start that fits more
// than one package is refused.
func resolvePackage(pk []api.PluginPackage, want string) (api.PluginPackage, error) {
	var named []api.PluginPackage
	for _, p := range pk {
		if p.LocalName == want {
			named = append(named, p)
		}
	}
	switch len(named) {
	case 1:
		return named[0], nil
	case 0:
	default:
		var vs []string
		for _, p := range named {
			vs = append(vs, plainLine(p.Version, 20)+" "+shortDigestWords(p.Digest))
		}
		return api.PluginPackage{}, failf("%s is the name of %d packages (%s): give the start of the digest of the one you mean", plainLine(want, 80), len(named), strings.Join(vs, ", "))
	}
	d := strings.TrimPrefix(strings.ToLower(want), "sha256:")
	if len(d) >= 8 && len(d) <= 64 && hexWord.MatchString(d) {
		var hit []api.PluginPackage
		for _, p := range pk {
			if strings.HasPrefix(p.Digest, d) {
				hit = append(hit, p)
			}
		}
		switch len(hit) {
		case 1:
			return hit[0], nil
		case 0:
		default:
			var names []string
			for _, p := range hit {
				names = append(names, plainLine(p.LocalName, 24)+" "+shortDigestWords(p.Digest))
			}
			return api.PluginPackage{}, failf("%s begins the digests of %d packages (%s): give more digits, or the name", plainLine(want, 80), len(hit), strings.Join(names, ", "))
		}
	}
	return api.PluginPackage{}, failf("no stored package is called %s or has a digest that begins with it (a digest needs at least 8 hexadecimal digits); `plugin packages` lists them", plainLine(want, 80))
}

func (c *PluginUninstallCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	pk, err := s.cl.PluginPackages(s.ctx)
	if err != nil {
		return s.packageError(err)
	}
	p, err := resolvePackage(pk, c.Package)
	if err != nil {
		return err
	}
	if c.DeleteData && !c.Yes {
		ok, err := s.confirm(bufio.NewReader(s.a.Stdin), "Uninstall "+plainLine(p.LocalName, 60)+" and DELETE its data (the volume "+api.PluginVolumeName(p.LocalName)+" of every environment)? [y/N] ")
		if err != nil {
			return err
		}
		if !ok {
			return failf("not uninstalled")
		}
	}
	if err := s.cl.UninstallPluginPackage(s.ctx, p.Digest, c.DeleteData); err != nil {
		return s.packageError(err)
	}
	msg := "Uninstalled " + plainLine(p.LocalName, 60) + " (" + shortDigestWords(p.Digest) + ")."
	if c.DeleteData {
		msg += " Its data was deleted."
	}
	s.ui.Say(msg)
	return nil
}

// ---- pack ----

type PluginPackCmd struct {
	Dir    string `arg:"" help:"The folder of the plugin: plugin.yaml, an optional README, and the root file system (rootfs/ unless --rootfs says another)."`
	Output string `name:"output" short:"o" help:"The file to write (default: NAME-VERSION.weiplugin in the working folder)."`
	Arch   string `name:"arch" enum:"amd64,arm64," default:"" help:"The architecture of the image: amd64 or arm64 (default: this computer's)."`
	Rootfs string `name:"rootfs" help:"The folder that becomes the image's root file system (default: DIR/rootfs)."`
	Force  bool   `name:"force" short:"f" help:"Overwrite the output file if it exists."`
}

var fileNameWord = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

func (c *PluginPackCmd) Run(s *session) error {
	dir := s.hostPath(c.Dir)
	out := c.Output
	if out == "" {
		raw, err := os.ReadFile(filepath.Join(dir, pkgfile.ManifestFile))
		if err != nil {
			return failf("DIR: %s", plainLine(err.Error(), 300))
		}
		doc, merr := manifest.DecodeDoc(raw)
		if merr != nil {
			return failf("%s", mustRefusal(merr))
		}
		if !fileNameWord.MatchString(doc.Name) || !fileNameWord.MatchString(doc.Version) {
			return failf("-o: %s says a name or version that can't be a file name: say where to write with -o", pkgfile.ManifestFile)
		}
		out = doc.Name + "-" + doc.Version + ".weiplugin"
	}
	out = s.hostPath(out)
	if _, err := os.Lstat(out); err == nil && !c.Force {
		return failf("-o: %s exists: say --force to overwrite it", plainLine(out, 200))
	}
	opt := manifest.PackOptions{Dir: dir, Arch: c.Arch}
	if c.Rootfs != "" {
		opt.Rootfs = s.hostPath(c.Rootfs)
	}
	tmp, err := os.CreateTemp(filepath.Dir(out), ".weiplugin-*.tmp")
	if err != nil {
		return failf("-o: %s", plainLine(err.Error(), 300))
	}
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	packed, err := manifest.Pack(opt, tmp)
	if err != nil {
		if text, ok := refusalText(err); ok {
			return failf("%s", text)
		}
		return failf("%s", plainLine(err.Error(), 400))
	}
	if err := tmp.Chmod(0o644); err != nil {
		return failf("-o: %s", plainLine(err.Error(), 300))
	}
	if err := tmp.Close(); err != nil {
		return failf("-o: %s", plainLine(err.Error(), 300))
	}
	if c.Force {
		err = os.Rename(tmp.Name(), out)
	} else if err = os.Link(tmp.Name(), out); err == nil {
		_ = os.Remove(tmp.Name())
	} else if errors.Is(err, os.ErrExist) {
		err = failf("-o: %s exists: say --force to overwrite it", plainLine(out, 200))
	} else {
		err = os.Rename(tmp.Name(), out) // a file system without hard links
	}
	if err != nil {
		var f *failure
		if errors.As(err, &f) {
			return err
		}
		return failf("-o: %s", plainLine(err.Error(), 300))
	}
	done = true
	rv := reviewOfPacked(packed)
	s.ui.Say("Packed " + plainLine(out, 300))
	s.ui.Say("sha256:" + packed.Digest + "   " + humanBytes(packed.Size))
	s.ui.Say(packSummary(rv))
	return nil
}

func mustRefusal(err error) string {
	if text, ok := refusalText(err); ok {
		return text
	}
	return plainLine(err.Error(), 400)
}

func reviewOfPacked(p *manifest.Packed) pkgReview {
	m := p.Parsed.Manifest.Normalize()
	perms := p.Parsed.Manifest.PermissionViews()
	rv := pkgReview{Local: m.Name, Digest: p.Digest, Size: p.Size, Title: m.Title, Description: m.Description, Perms: perms,
		Review: p.Parsed.Manifest.Review(true, "")}
	if d := p.Parsed.Doc; d != nil {
		rv.Version, rv.Publisher = d.Version, d.Publisher.Name
	}
	return rv
}

// packSummary is the review in one line: who and what, how many permissions and how many of them are elevated.
func packSummary(rv pkgReview) string {
	el := 0
	for _, p := range rv.Perms {
		if p.Class == api.PermissionElevated {
			el++
		}
	}
	l := rv.Review.Limits
	return fmt.Sprintf("%s: %d permission(s), %d elevated; memory %d MiB, %d CPU(s), volume %s. 'plugin inspect' shows the whole review.",
		reviewHeader(rv), len(rv.Perms), el, l.MemoryMiB, l.CPUs, humanBytes(l.VolumeBytes))
}
