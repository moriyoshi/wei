package vagrantcli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/moriyoshi/wei/api"
)

// PluginCmd is `plugin`: the services of an environment that ship with the daemon (docs/plugins.md). A bare `plugin` is `plugin list`. Only a
// person turns one on or off: the commands refuse to run through a plain-http address of another computer.
type PluginCmd struct {
	List    PluginListCmd    `cmd:"" default:"withargs" help:"Lists the plugins and how each stands in the environment."`
	Status  PluginStatusCmd  `cmd:"" help:"Shows one plugin: its manifest (what it may do), its state, its machines and its counters."`
	Enable  PluginEnableCmd  `cmd:"" help:"Turns a plugin on, after showing the permissions it requires and asking you to accept them."`
	Decline PluginDeclineCmd `cmd:"" help:"Declines a plugin that the Vagrantfile lists (config.wei.plugins): it stays off and is not offered again."`
	Disable PluginDisableCmd `cmd:"" help:"Turns a plugin off. Its data stays, unless you say --delete-data."`
	Call    PluginCallCmd    `cmd:"" help:"Calls an endpoint of a running plugin as you (for a look at it; the answer is the plugin's)."`
	Skill   PluginSkillCmd   `cmd:"" help:"Prints a skill of a plugin in full: the instructions it gives your machines' coding agents."`
	Egress  PluginEgressCmd  `cmd:"" help:"Shows a plugin's way out: what its manifest lets it ask for, its rules and questions, and the state of its proxy."`

	// Third-party plugins: packages that a person gives the daemon, reads the review of, and turns on (docs/plugins.md).
	Install   PluginInstallCmd   `cmd:"" help:"Stages a third-party plugin package (a .weiplugin file) with the daemon and shows its review; with --enable, also turns it on."`
	Packages  PluginPackagesCmd  `cmd:"" help:"Lists the third-party packages the daemon has stored, and where each is turned on."`
	Inspect   PluginInspectCmd   `cmd:"" help:"Reads a package file and prints its review, without a daemon and without uploading it."`
	Uninstall PluginUninstallCmd `cmd:"" help:"Removes a stored third-party package (refused while a plugin made from it is on)."`
	Pack      PluginPackCmd      `cmd:"" help:"For publishers: makes a package file from a folder, checking it as the daemon will."`
	Payload   PluginPayloadCmd   `cmd:"" help:"For publishers: writes what a signature of a package covers, for 'ssh-keygen -Y sign -n wei-plugin' to sign."`
	Sign      PluginSignCmd      `cmd:"" help:"For publishers: puts a signature that ssh-keygen made into a package (after checking it against the package)."`
	Trust     PluginTrustCmd     `cmd:"" help:"The publishers' keys you trust: list, add, remove. A package signed by one is shown under the name you gave it."`

	// A third-party plugin that is on moves to another package of its name after a review of what changes; goes back; has settings.
	Update        PluginUpdateCmd        `cmd:"" help:"Moves a third-party plugin that is on to another package of its name: shows what changes (what gives it more is marked), and asks. The data stays. With no name it is Vagrant's own command, which has no meaning here."`
	Rollback      PluginRollbackCmd      `cmd:"" help:"Goes back to the package a third-party plugin ran before its last update, as you accepted it then. The data is not rolled back."`
	DiscardUpdate PluginDiscardUpdateCmd `cmd:"" name:"discard-update" help:"Drops the update that is staged beside a third-party plugin."`
	Settings      PluginSettingsCmd      `cmd:"" help:"Shows a third-party plugin's settings, or sets them (--set NAME=VALUE): each is checked against the type and bounds its package declares."`

	// Vagrant's own plugin commands, which have no meaning here: they answer with one sentence.
	Expunge unsupportedCmd `cmd:"" passthrough:"" hidden:"" why:"why_plugin"`
	Repair  unsupportedCmd `cmd:"" passthrough:"" hidden:"" why:"why_plugin"`
	License unsupportedCmd `cmd:"" passthrough:"" hidden:"" why:"why_plugin"`
}

type pluginEnvFlag struct {
	Env string `name:"env" help:"The environment (default: the project's)."`
}

type PluginListCmd struct{ pluginEnvFlag }

type PluginStatusCmd struct {
	Name  string `arg:"" help:"The plugin."`
	Probe bool   `name:"probe" help:"Ask a running plugin for its health now, instead of showing the last answer."`
	pluginEnvFlag
}

type PluginEnableCmd struct {
	Name string `arg:"" help:"The plugin."`
	Yes  bool   `name:"yes" short:"y" help:"Accept the permissions without asking: you have read what this command prints. It never turns on a plugin this one needs (see --with-certs)."`
	// WithCerts turns on the plugins this one needs (gossip needs certs), after showing their manifests; each is accepted as its own, with -y too.
	WithCerts bool `name:"with-certs" help:"Also turn on the plugin this one needs (gossip needs certs, for its HTTPS certificate). Its manifest and permissions are printed first, and asked for apart unless -y is given."`
	// Machines is for a third-party plugin that serves machines (api.PluginMachines).
	Machines string `name:"machines" help:"For a third-party plugin that serves machines: which may reach it, 'all' or machine names separated by commas. With -y it is required for such a plugin; a plugin that serves none takes none."`
	// Package is the digest of the package to turn on, when the daemon has more than one of the plugin's name.
	Package string `name:"package" help:"For a third-party plugin the daemon has several packages of: the digest of the one to turn on (see 'plugin packages'). Without it, the one installed last."`
	pluginEnvFlag
}

type PluginDeclineCmd struct {
	Name string `arg:"" help:"The plugin."`
	pluginEnvFlag
}

type PluginDisableCmd struct {
	Name       string `arg:"" help:"The plugin."`
	DeleteData bool   `name:"delete-data" help:"Also delete the volume that holds the plugin's data. Without it the data stays, and enabling the plugin again finds it."`
	Yes        bool   `name:"yes" short:"y" help:"Don't ask before --delete-data."`
	pluginEnvFlag
}

type PluginCallCmd struct {
	Name   string   `arg:"" help:"The plugin."`
	Method string   `arg:"" help:"GET, POST, PUT, DELETE or PATCH."`
	Path   string   `arg:"" help:"The path of an endpoint, such as /v1/status."`
	Header []string `short:"H" name:"header" help:"A header to send, as NAME:VALUE. A name that begins with Wei- is refused: only the daemon says who calls."`
	Data   string   `name:"data" help:"The request's body: text, or - to read standard input."`
	pluginEnvFlag
}

// PluginSkillCmd is `plugin skill NAME SKILL`: what a plugin would tell the coding agents of the machines, in full, to read before turning it on.
type PluginSkillCmd struct {
	Name    string `arg:"" help:"The plugin."`
	Skill   string `arg:"" help:"The skill (the review lists them)."`
	Package string `name:"package" help:"For a third-party plugin: the digest of the stored package to read it from (an update staged beside the one that runs)."`
}

func (c *PluginSkillCmd) Run(s *session) error {
	if err := s.daemon(false); err != nil {
		return err
	}
	sk, err := s.cl.PluginSkill(s.ctx, c.Name, c.Skill, c.Package)
	if err != nil {
		return err
	}
	for _, l := range skillTextLines(sk) {
		s.ui.Say(l)
	}
	return nil
}

// skillTextLines is a skill in full, as text: each file under a line that names it. What it says is the plugin's (a third party's: its publisher's), and is
// shown cleaned of control and direction characters, never run.
func skillTextLines(sk api.PluginSkillText) []string {
	lines := []string{"Skill " + plainLine(sk.Plugin, 60) + "/" + plainLine(sk.Name, 60) + ": " + plainLine(sk.Description, 1100)}
	for _, f := range sk.Files {
		lines = append(lines, "", "--- "+plainLine(f.Path, 80)+" ("+humanBytes(f.SizeBytes)+") ---")
		lines = append(lines, strings.Split(strings.TrimRight(plainText(f.Content), "\n"), "\n")...)
	}
	return lines
}

// skillLines are the review's words for a plugin's skills: that they are instructions for the machines' coding agents, each with its name and what it
// says it is for, and how to read one in full. A third party's descriptions are its publisher's claims, shown as text.
func skillLines(plugin string, skills []api.PluginSkill, pkgDigest string) []string {
	if len(skills) == 0 {
		return nil
	}
	read := "plugin skill " + plainLine(plugin, 60) + " SKILL"
	if pkgDigest != "" {
		read += " --package " + plainLine(pkgDigest, 64)
	}
	lines := []string{"Gives your machines' coding agents these instructions (text of the plugin's package, put read-only in each machine; read one in full with `" + read + "`):"}
	for _, k := range skills {
		var size int64
		for _, f := range k.Files {
			size += f.SizeBytes
		}
		lines = append(lines, fmt.Sprintf("  - %s: %s (%d file(s), %s)", plainLine(k.Name, 60), plainLine(k.Description, 200), len(k.Files), humanBytes(size)))
	}
	return lines
}

func (s *session) pluginEnv(flag string) (string, error) {
	if err := s.daemon(false); err != nil {
		return "", err
	}
	return s.tailnetEnvOf(flag)
}

func pluginStateWords(p api.Plugin) string {
	if !p.Enabled {
		return "off"
	}
	w := p.State
	if p.Reason != "" {
		w += " (" + p.Reason + ")"
	}
	return w
}

func (c *PluginListCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	ps, err := s.cl.Plugins(s.ctx, env)
	if err != nil {
		return err
	}
	if s.ui.mr {
		for _, p := range ps {
			s.ui.Record(p.Name, "plugin", p.State, fmt.Sprint(p.Enabled), p.Manifest.Hash)
			if p.Source.Kind == api.PluginSourcePackage {
				s.ui.Record(p.Name, "plugin-source", p.Source.Kind, p.Source.Digest, p.Source.Version, p.Source.Publisher)
			}
		}
		return nil
	}
	if len(ps) == 0 {
		s.ui.Say("This daemon ships no plugins.")
		return nil
	}
	width := 0
	for _, p := range ps {
		width = max(width, utf8.RuneCountInString(sourceWords(p)))
	}
	for _, p := range ps {
		line := fmt.Sprintf("%-12s %-30s %-*s  %s", plainLine(p.Name, 12), plainLine(p.Title, 30), width, sourceWords(p), plainLine(pluginStateWords(p), 300))
		switch {
		case p.Proposal == api.PluginProposalPending:
			line += " (the Vagrantfile lists it: `plugin enable " + p.Name + "` to read what it requires and turn it on, or `plugin decline " + p.Name + "`)"
		case p.Proposal == api.PluginProposalDeclined:
			line += " (the Vagrantfile lists it; you declined)"
		case p.Image != nil && p.Image.State == api.PluginImageReview:
			line += " (its box was built again: `plugin enable " + p.Name + "` to look at it and accept it)"
		case p.Update != nil:
			line += " (an update is staged: version " + plainLine(p.Update.Version, 40) + "; `plugin update " + p.Name + "` shows what changes)"
		case p.NeedsReview:
			line += " (its manifest changed: `plugin enable " + p.Name + "` to read and accept it again)"
		}
		s.ui.Say(line)
	}
	return nil
}

// sayProposedPlugins tells, after the daemon took a Vagrantfile, which plugins it lists that are off and wait for the person: it says so and
// turns nothing on.
func (s *session) sayProposedPlugins(ctx context.Context, env string, listed []api.PluginRef) {
	if len(listed) == 0 || s.ui.mr {
		return
	}
	ps, err := s.cl.Plugins(ctx, env)
	if err != nil {
		return
	}
	for _, p := range ps {
		if pp := p.ProposalPackage; pp != nil {
			switch pp.State {
			case api.PluginPackageMissing:
				s.ui.Say(fmt.Sprintf("The Vagrantfile proposes the plugin %s as the package %s, which this daemon does not have. Nothing is fetched: get the file, check that it is the one you mean, "+
					"and `%s plugin install FILE --sha256 %s`.", p.Name, pp.SHA256, s.a.Prog, pp.SHA256))
			case api.PluginPackageReady:
				s.ui.Say(fmt.Sprintf("The Vagrantfile proposes the plugin %s as the package %s, which is installed. `%s plugin enable %s --package %s` shows what it requires and turns it on; `%s plugin decline %s` says no.",
					p.Name, pp.SHA256, s.a.Prog, p.Name, pp.SHA256, s.a.Prog, p.Name))
			case api.PluginPackageOtherBuild:
				s.ui.Say(fmt.Sprintf("The Vagrantfile proposes the plugin %s as the package %s, and it is on from another one. Nothing changes until you say: `%s plugin update %s` after installing that package, or `%s plugin decline %s`.",
					p.Name, pp.SHA256, s.a.Prog, p.Name, s.a.Prog, p.Name))
			}
			continue
		}
		if p.Proposal == api.PluginProposalPending {
			s.ui.Say(fmt.Sprintf("The Vagrantfile lists the plugin %s, which is off. `%s plugin enable %s` shows what it requires and turns it on; `%s plugin decline %s` says no.",
				p.Name, s.a.Prog, p.Name, s.a.Prog, p.Name))
		}
	}
}

// printManifest says what a plugin's manifest lets it do, in the words a person confirms.
func (s *session) printManifest(p api.Plugin) {
	m := p.Manifest
	s.ui.Say(fmt.Sprintf("%s: %s", p.Name, p.Title))
	s.ui.Say("  " + p.Description)
	s.ui.Say(fmt.Sprintf("  runs in a container of its own with %d MiB of memory and %d CPU(s), and no network card", m.MemoryMiB, m.CPUs))
	for _, v := range m.Volumes {
		s.ui.Say(fmt.Sprintf("  keeps its data in the volume %s of the environment (%s, at %s in the container); machines never have it", v.Volume, humanBytes(v.QuotaBytes), v.Path))
	}
	for _, e := range m.Endpoints {
		what := e.Kind
		if e.Kind == api.PluginEndpointHTTP {
			what = strings.Join(e.Methods, "/") + " " + e.Path
		}
		s.ui.Say(fmt.Sprintf("  endpoint %-10s %s, for %s, in machines at %s (at most %s a request, %s an answer, %d a minute, %d at once)", e.Name, what,
			strings.Join(e.Callers, " and "), e.Listener, humanBytes(e.MaxRequestBytes), humanBytes(e.MaxResponseBytes), e.RatePerMinute, e.Concurrent))
	}
	if len(m.Callbacks) > 0 {
		s.ui.Say("  may ask the daemon for: " + strings.Join(m.Callbacks, ", "))
	} else {
		s.ui.Say("  asks the daemon for nothing")
	}
	if len(m.Egress) == 0 {
		s.ui.Say("  reaches nothing on the network")
	}
	for _, l := range skillLines(p.Name, m.Skills, "") {
		s.ui.Say("  " + l)
	}
	if m.Image.Kind == api.PluginImageBox {
		needs := ""
		if len(m.Image.NeedsPrograms) > 0 {
			needs = " (it needs " + strings.Join(m.Image.NeedsPrograms, ", ") + " in it)"
		}
		s.ui.Say("  its container is made from the box wei/" + m.Image.Entry + " of the catalog, built on this computer from a recipe the daemon carries (recipe " + shortHash(m.Image.RecipeHash) + ")" + needs +
			"; the daemon puts the plugin's program in it each time it starts, and the first box it builds is the one it trusts")
	}
	s.ui.Say("  manifest " + m.Hash)
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// imageWords says where a box image stands, for the person who reads a plugin's status.
func imageWords(p api.Plugin) []string {
	im := p.Image
	if im == nil {
		return nil
	}
	out := []string{"  image: " + im.State}
	if im.Detail != "" {
		out[0] += " (" + im.Detail + ")"
	}
	if im.Fingerprint != "" {
		line := "  box " + shortHash(im.Fingerprint)
		if im.AcceptedFingerprint != "" && im.AcceptedFingerprint != im.Fingerprint {
			line += ", the one accepted is " + shortHash(im.AcceptedFingerprint)
		}
		out = append(out, line)
	}
	return out
}

// printPermissions says what the plugin requires, in the words the person accepts.
func (s *session) printPermissions(p api.Plugin) {
	s.ui.Say("Permissions " + p.Name + " requires:")
	for _, perm := range p.Manifest.Permissions {
		s.ui.Say("  - " + perm.Summary + "  [" + perm.ID + "]")
	}
	if len(p.Manifest.Permissions) == 0 {
		s.ui.Say("  (none)")
	}
}

// printHealth says what the daemon knows of a plugin's health: the last answer, each check, and the recent changes.
func (s *session) printHealth(p api.Plugin) {
	h := p.Health
	if h == nil {
		if p.Enabled {
			s.ui.Say("  health: not asked yet (the daemon asks while the plugin runs)")
		}
		return
	}
	line := fmt.Sprintf("  health: %s (checked %s, %d ms; since %s; %d probes)", h.State, h.CheckedAt.Local().Format("15:04:05"), h.DurationMS, h.Since.Local().Format("15:04:05"), h.Probes)
	if h.Stale {
		line += "; the plugin is not running, this is its last answer"
	}
	s.ui.Say(line)
	for _, c := range h.Checks {
		l := fmt.Sprintf("    %-10s %-9s %s", plainLine(c.Name, 40), plainLine(c.State, 20), plainLine(c.Detail, api.MaxHealthDetail))
		if c.Value != nil {
			l += fmt.Sprintf(" [%g %s]", *c.Value, plainLine(c.Unit, 16))
		}
		s.ui.Say(strings.TrimRight(l, " "))
	}
	if n := len(h.History); n > 0 {
		s.ui.Say(fmt.Sprintf("    changes seen since the daemon started (%d):", n))
		for _, c := range h.History {
			what := "plugin"
			if c.Check != "" {
				what = plainLine(c.Check, 40)
			}
			from := plainLine(c.From, 20)
			if from == "" {
				from = "-"
			}
			s.ui.Say(fmt.Sprintf("      %s  %-10s %s -> %s %s", c.At.Local().Format("15:04:05"), what, from, plainLine(c.To, 20), plainLine(c.Detail, api.MaxHealthDetail)))
		}
	}
}

func (c *PluginStatusCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	var p api.Plugin
	if c.Probe {
		p, err = s.cl.ProbePlugin(s.ctx, env, c.Name)
	} else {
		p, err = s.cl.Plugin(s.ctx, env, c.Name)
	}
	if err != nil {
		return err
	}
	if s.ui.mr {
		s.ui.Record(p.Name, "plugin", p.State, fmt.Sprint(p.Enabled), p.Manifest.Hash)
		if im := p.Image; im != nil {
			s.ui.Record(p.Name, "plugin-image", im.State, im.Fingerprint, im.AcceptedFingerprint)
		}
		for _, l := range p.Links {
			s.ui.Record(p.Name, "plugin-link", l.Machine, l.State)
		}
		if d := p.Disk; d != nil {
			s.ui.Record(p.Name, "plugin-disk", d.Watch, fmt.Sprint(d.UsedBytes), fmt.Sprint(d.LimitBytes), fmt.Sprint(d.Over != nil))
			for _, f := range d.Folders {
				s.ui.Record(p.Name, "plugin-disk-folder", f.Name, fmt.Sprint(f.UsedBytes), fmt.Sprint(f.LimitBytes))
			}
		}
		if h := p.Health; h != nil {
			s.ui.Record(p.Name, "plugin-health", h.State, fmt.Sprint(h.Stale))
			for _, ck := range h.Checks {
				s.ui.Record(p.Name, "plugin-health-check", ck.Name, ck.State, ck.Detail)
			}
		}
		return nil
	}
	if p.Source.Kind == api.PluginSourcePackage {
		rv, _ := reviewOfPlugin(p)
		s.printReview(rv)
		s.printPackageStanding(p)
	} else {
		s.printManifest(p)
		s.printPermissions(p)
	}
	s.ui.Say("  state: " + plainLine(pluginStateWords(p), 300))
	for _, l := range imageWords(p) {
		s.ui.Say(l)
	}
	switch {
	case p.NeedsReview:
		s.ui.Say("  its manifest changed since you accepted it: it runs with what you accepted, and `plugin enable " + p.Name + "` reads and accepts the new list" +
			unacceptedWords(p.UnacceptedPermissions))
	case p.Proposal == api.PluginProposalPending:
		s.ui.Say("  the Vagrantfile lists it: `plugin enable " + p.Name + "` turns it on, `plugin decline " + p.Name + "` says no")
	case p.Proposal == api.PluginProposalDeclined:
		s.ui.Say("  the Vagrantfile lists it, and you declined")
	}
	s.printDisk(p)
	s.printHealth(p)
	if p.Enabled {
		for _, l := range p.Links {
			line := fmt.Sprintf("  machine %-16s %s", l.Machine, l.State)
			if l.Reason != "" {
				line += " (" + l.Reason + ")"
			}
			s.ui.Say(line)
		}
		s.ui.Say(fmt.Sprintf("  %d call(s), %d refused, %d failed; started again %d time(s)", p.Counters.Calls, p.Counters.Refused, p.Counters.Errors, p.Restarts))
	}
	if p.DataVolume != "" {
		s.ui.Say("  data: the volume " + p.DataVolume)
	}
	return nil
}

// printDisk says how the daemon keeps the soft disk limit of a third-party plugin on a pool that can't enforce one: what the last exact count found
// (and when, and what it cost), the guess, each folder against its limit, and how the daemon watches for changes.
func (s *session) printDisk(p api.Plugin) {
	for _, l := range diskLines(p) {
		s.ui.Say(l)
	}
}

// diskLines are the lines printDisk says. Every word that did not come from this program is cleaned.
func diskLines(p api.Plugin) []string {
	d := p.Disk
	if d == nil {
		return nil
	}
	if d.Watch == api.PluginDiskUnavailable {
		return []string{"  disk: the limit is not kept: " + plainLine(d.Note, 300)}
	}
	var out []string
	if d.CountedAt == nil {
		out = append(out, "  disk: the limit is soft here ("+humanBytes(d.LimitBytes)+" in all); the first count has not finished")
	} else {
		dirs := "directories"
		if d.Dirs == 1 {
			dirs = "directory"
		}
		out = append(out, fmt.Sprintf("  disk: %s of %s counted at %s (it took %d ms, %d %s read); best guess now %s; the limit is soft: the daemon counts, the pool does not enforce it",
			humanBytes(d.UsedBytes), humanBytes(d.LimitBytes), d.CountedAt.Local().Format("15:04:05"), d.CountMS, d.Dirs, dirs, humanBytes(d.GuessBytes)))
		if d.Incomplete {
			out = append(out, "    the last count did not reach everything ("+plainLine(d.IncompleteWhy, 200)+"): the use is at least what it says")
		}
	}
	for _, f := range d.Folders {
		out = append(out, fmt.Sprintf("    %-8s %s of %s", plainLine(f.Name, 40), humanBytes(f.UsedBytes), humanBytes(f.LimitBytes)))
	}
	switch d.Watch {
	case api.PluginDiskWatching:
		out = append(out, fmt.Sprintf("    watching changes (%d directories); a count reads only what changed", d.Watches))
	case api.PluginDiskUnwatched:
		out = append(out, "    not watching changes: "+plainLine(d.Note, 200)+"; every count reads everything")
	}
	if o := d.Over; o != nil {
		out = append(out, fmt.Sprintf("    over its limit: %s holds %s, %s more than its limit of %s; the plugin was stopped and its data kept", plainLine(o.Folder, 40), humanBytes(o.UsedBytes), humanBytes(o.OverBytes), humanBytes(o.LimitBytes)))
	}
	return out
}

func unacceptedWords(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	return " (not accepted yet: " + strings.Join(ids, ", ") + ")"
}

func (c *PluginDeclineCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	if _, err := s.cl.DeclinePlugin(s.ctx, env, c.Name); err != nil {
		return err
	}
	s.ui.Say("Declined " + c.Name + ": it stays off, and is not offered again while the Vagrantfile lists it. `" + s.a.Prog + " plugin enable " + c.Name + "` still turns it on.")
	return nil
}

// pluginNeed is something a plugin needs another plugin for.
type pluginNeed struct {
	Plugin  string // the plugin that is needed
	Gives   string // what it gives, after "gets"
	Without string // what the plugin does without it
}

// pluginRequires says which plugins a plugin needs. The manifest has no field for it yet (api/openapi.yaml is unchanged for this), so the table is
// here, and the web UI keeps the same one (PLUGIN_REQUIRES in web/src/lib/plugins.ts). Gossip gets its HTTPS certificate from certs; it works without
// it only in the shared-mount transport.
func pluginRequires(name string) []pluginNeed {
	switch name {
	case "gossip":
		return []pluginNeed{{Plugin: "certs", Gives: "its HTTPS certificate", Without: "Gossip serves no HTTPS and shows `certificate pending`"}}
	}
	return nil
}

// enableWords prints what a person reads before turning a plugin on (its manifest and permissions) and returns the request that accepts what was
// shown and the question to ask.
func (s *session) enableWords(env string, p api.Plugin, yes bool) (api.PluginSetRequest, string) {
	if !s.ui.mr || !yes {
		s.printManifest(p)
		s.printPermissions(p)
	}
	req := api.PluginSetRequest{Enabled: true, Accept: p.Manifest.Hash}
	question := "Turn " + p.Name + " on in environment " + env + " and accept the permissions above? [y/N] "
	if p.Image != nil && p.Image.State == api.PluginImageReview {
		// The box was built again since the one that was accepted: the person sees both fingerprints, and accepts this one by name.
		if !s.ui.mr {
			for _, l := range imageWords(p) {
				s.ui.Say(l)
			}
		}
		req.AcceptImage = p.Image.Fingerprint
		question = "Accept the box " + shortHash(p.Image.Fingerprint) + " that was built again, and turn " + p.Name + " on in environment " + env + "? [y/N] "
	}
	return req, question
}

// enableAsk asks the question (unless -y) and turns the plugin on.
func (s *session) enableAsk(env string, p api.Plugin, req api.PluginSetRequest, question string, yes bool, in *bufio.Reader) (api.Plugin, error) {
	if !yes {
		ok, err := s.confirm(in, question)
		if err != nil {
			return api.Plugin{}, err
		}
		if !ok {
			return api.Plugin{}, failf("not turned on")
		}
	}
	return s.cl.SetPlugin(s.ctx, env, p.Name, req)
}

// offerNeeds is the offer at the turning on of a plugin that needs another one, which is off: the notice, and on a terminal (or with --with-certs)
// the other plugin's own flow, before this one is turned on. The person still accepts the other's manifest, apart from this one's; -y alone never
// turns it on. A refusal of the other one leaves it off and the command goes on.
func (c *PluginEnableCmd) offerNeeds(s *session, env string, p api.Plugin, in *bufio.Reader) error {
	if p.Enabled {
		return nil
	}
	for _, need := range pluginRequires(p.Name) {
		other, err := s.cl.Plugin(s.ctx, env, need.Plugin)
		if err != nil || other.Enabled {
			continue // not shipped here, or already on: nothing to offer
		}
		cmd := s.a.Prog + " plugin enable " + need.Plugin
		if c.Env != "" {
			cmd += " --env " + c.Env
		}
		if s.ui.mr {
			s.ui.Record(p.Name, "plugin-offer", need.Plugin, "off", cmd)
		} else {
			s.ui.Say(fmt.Sprintf("%s gets %s from %s (%s), which is off in environment %s.", p.Name, need.Gives, other.Title, need.Plugin, env))
			s.ui.Say("  Without it " + need.Without + ". `" + cmd + "` turns it on" + map[bool]string{true: ".", false: ", or pass --with-certs here."}[c.WithCerts])
		}
		turnOn := c.WithCerts
		if !turnOn && !c.Yes && !s.ui.mr && s.interactive() {
			ok, err := s.confirm(in, "Turn "+need.Plugin+" on too? [y/N] ")
			if err != nil {
				return err
			}
			turnOn = ok
		}
		if !turnOn {
			continue
		}
		req, question := s.enableWords(env, other, c.Yes)
		out, err := s.enableAsk(env, other, req, question, c.Yes, in)
		if err != nil {
			var declined *failure
			if errors.As(err, &declined) {
				s.ui.Say(need.Plugin + " stays off: " + declined.msg + ".")
				continue
			}
			return err
		}
		s.ui.Say(fmt.Sprintf("Plugin %s is on: %s.", out.Name, pluginStateWords(out)))
	}
	return nil
}

func (c *PluginEnableCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	p, err := s.cl.Plugin(s.ctx, env, c.Name)
	if err != nil {
		return err
	}
	in := bufio.NewReader(s.a.Stdin) // one reader for every question: a second one would find what the first had read ahead gone
	if p.Source.Kind == api.PluginSourcePackage {
		return c.enablePackage(s, env, p, in)
	}
	if c.Machines != "" {
		return failf("--machines: %s is built in, and a built-in plugin has no machines to choose; the flag is for a third-party plugin", p.Name)
	}
	req, question := s.enableWords(env, p, c.Yes)
	if err := c.offerNeeds(s, env, p, in); err != nil {
		return err
	}
	out, err := s.enableAsk(env, p, req, question, c.Yes, in)
	if err != nil {
		return err
	}
	s.ui.Say(fmt.Sprintf("Plugin %s is on: %s.", out.Name, pluginStateWords(out)))
	return nil
}

func (c *PluginDisableCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	if c.DeleteData && !c.Yes {
		ok, err := s.confirm(bufio.NewReader(s.a.Stdin), "Turn "+c.Name+" off and DELETE its data (the volume "+api.PluginVolumeName(c.Name)+")? [y/N] ")
		if err != nil {
			return err
		}
		if !ok {
			return failf("not turned off")
		}
	}
	out, err := s.cl.SetPlugin(s.ctx, env, c.Name, api.PluginSetRequest{Enabled: false, DeleteData: c.DeleteData})
	if err != nil {
		return err
	}
	msg := "Plugin " + out.Name + " is off."
	switch {
	case c.DeleteData:
		msg += " Its data was deleted."
	case out.DataVolume != "":
		msg += " Its data stays in the volume " + out.DataVolume + "."
	}
	s.ui.Say(msg)
	return nil
}

func (c *PluginCallCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	req := api.PluginCallRequest{Method: strings.ToUpper(c.Method), Path: c.Path}
	for _, h := range c.Header {
		k, v, ok := strings.Cut(h, ":")
		if !ok {
			return failf("--header %q: want NAME:VALUE", h)
		}
		if req.Headers == nil {
			req.Headers = map[string]string{}
		}
		req.Headers[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	switch c.Data {
	case "":
	case "-":
		b, err := io.ReadAll(io.LimitReader(s.a.Stdin, api.MaxPluginCallBody+1))
		if err != nil {
			return err
		}
		req.Body = string(b)
	default:
		req.Body = c.Data
	}
	out, err := s.cl.CallPlugin(s.ctx, env, c.Name, req)
	if err != nil {
		return err
	}
	body := out.Body
	if out.BodyBase64 != "" {
		body = "(binary: " + fmt.Sprint(len(out.BodyBase64)) + " base64 characters)"
	}
	if s.ui.mr {
		s.ui.Record(c.Name, "plugin-answer", fmt.Sprint(out.Status), body)
		return nil
	}
	keys := make([]string, 0, len(out.Headers))
	for k := range out.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	s.ui.Say(fmt.Sprintf("HTTP %d", out.Status))
	for _, k := range keys {
		s.ui.Say(k + ": " + out.Headers[k])
	}
	s.ui.Say("")
	s.ui.Say(strings.TrimRight(body, "\n"))
	if out.Status >= 400 {
		return failf("the plugin answered %d", out.Status)
	}
	return nil
}

// enablePackage turns on a third-party plugin that is staged: the same review as when it was installed, the same acceptance (the plugin's name,
// typed, when it is elevated), the machines it may serve, and the package it was made from.
func (c *PluginEnableCmd) enablePackage(s *session, env string, p api.Plugin, in *bufio.Reader) error {
	if c.WithCerts {
		return failf("--with-certs: a third-party plugin needs no other plugin turned on for it")
	}
	if p.Enabled && c.Package != "" {
		return failf("--package: %s is on already; `plugin update %s --package %s` moves it to another package", plainLine(p.Name, 60), plainLine(p.Name, 60), plainLine(c.Package, 70))
	}
	rv, ok := reviewOfPlugin(p)
	if c.Package != "" {
		d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(c.Package)), "sha256:")
		if !sha256Hex.MatchString(d) {
			return failf("--package: is not a SHA-256 (64 hexadecimal digits)")
		}
		pkg, err := s.cl.PluginPackage(s.ctx, d)
		if err != nil {
			return s.packageError(err)
		}
		if pkg.LocalName != p.Name {
			return failf("--package: that package is %s, and this is %s", plainLine(pkg.LocalName, 60), plainLine(p.Name, 60))
		}
		rv, ok = reviewOfPackage(pkg), true
	}
	if !ok {
		return failf("the daemon sent no review of %s: it is older than this program; update it", plainLine(p.Name, 60))
	}
	s.printReview(rv)
	s.printPackageStanding(p)
	return s.turnOnPackage(env, rv, c.Machines, c.Yes, in)
}

// printPackageStanding says what the daemon has accepted for a third-party plugin: the machines, and how the pool stood with the disk limit.
func (s *session) printPackageStanding(p api.Plugin) {
	if m := p.Machines; m != nil && p.Enabled {
		if m.All {
			s.ui.Say("  machines it was accepted for: all")
		} else {
			s.ui.Say("  machines it was accepted for: " + plainLine(strings.Join(m.Names, ", "), 300))
		}
	}
	if p.Enabled && p.DiskLimit == api.PluginDiskNotEnforced {
		s.ui.Say("  the storage pool did not enforce its disk limits when it was turned on")
	}
	if u := p.Update; u != nil {
		more := "gives it nothing more"
		if u.Widens {
			more = "gives it MORE, and waits for you; the old version keeps running"
		}
		s.ui.Say(fmt.Sprintf("  an update is staged: version %s, package %s, which %s. `%s plugin update %s` shows what changes.", plainLine(u.Version, 40), shortDigestWords(u.Digest), more, s.a.Prog, plainLine(p.Name, 60)))
	}
	if pv := p.Previous; pv != nil {
		s.ui.Say(fmt.Sprintf("  it ran version %s before (package %s): `%s plugin rollback %s` goes back.", plainLine(pv.Version, 40), shortDigestWords(pv.Digest), s.a.Prog, plainLine(p.Name, 60)))
	}
}
