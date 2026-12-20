package vagrantcli

import (
	"bufio"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// `plugin update`, `plugin rollback`, `plugin discard-update` and `plugin settings`: a third-party plugin that is on moves to another package of its
// name after a review of what changes, goes back to the one it ran, and has its settings set (docs/plugins.md). Packages and what they say are
// untrusted text: everything of theirs is printed through plainLine.

type PluginUpdateCmd struct {
	Name                 string `arg:"" optional:"" help:"The plugin that is on."`
	File                 string `arg:"" optional:"" type:"path" help:"A package file (.weiplugin) of the same plugin, a newer or another one. Without it, --package names one the daemon has, or the update that is staged already is shown again."`
	Package              string `name:"package" help:"The digest of a package the daemon has stored (see 'plugin packages')."`
	SHA256               string `name:"sha256" help:"The SHA-256 of the FILE that you expect; a file that hashes to another is refused before it is sent. Needed when FILE is an https address."`
	Follow               bool   `name:"follow" help:"For an address: follow a redirect to another host (it stays https, and the digest is still checked)."`
	Daemon               bool   `name:"daemon-fetch" help:"For an address: have the daemon download it (only an address that plugins.third_party.url_allow lists)."`
	Yes                  bool   `name:"yes" short:"y" help:"Accept without asking: you have read the diff, which is printed first. An update that gives the plugin more elevated permissions is still accepted with 'elevated: yes' printed."`
	Machines             string `name:"machines" help:"For an update that serves machines when the plugin did not: which may reach it, 'all' or machine names separated by commas."`
	AllowDowngrade       bool   `name:"allow-downgrade" help:"Go to a package whose version is lower than the one that runs."`
	AllowPublisherChange bool   `name:"allow-publisher-change" help:"Go to a package that claims another publisher than the one that runs, or is signed by another key (or by none) than the one that signed it. The claim is what the package says; the key is a proof only of who holds it."`
	pluginEnvFlag
}

type PluginRollbackCmd struct {
	Name string `arg:"" help:"The plugin."`
	pluginEnvFlag
}

type PluginDiscardUpdateCmd struct {
	Name string `arg:"" help:"The plugin."`
	pluginEnvFlag
}

type PluginSettingsCmd struct {
	Name  string   `arg:"" help:"The plugin."`
	Set   []string `name:"set" help:"A setting to set, as NAME=VALUE (repeat it). The settings that are not named here keep their value."`
	Reset []string `name:"reset" help:"A setting to put back to its default (repeat it)."`
	pluginEnvFlag
}

// diffLines is the diff of an update as text: the lines that give the plugin more first, each marked.
func diffLines(u *api.PluginUpdate) []string {
	var out []string
	for _, l := range u.Diff {
		mark := "      "
		switch {
		case l.Elevated:
			mark = "  !!  "
		case l.Widens:
			mark = "  !   "
		}
		out = append(out, mark+plainLine(l.Summary, 400)+"  ["+plainLine(l.Field, 100)+"]")
	}
	return out
}

func (s *session) printUpdate(p api.Plugin) {
	u := p.Update
	s.ui.Say(fmt.Sprintf("Update of %s: version %s (publisher %s, a claim) to %s, package %s.", plainLine(p.Name, 60), plainLine(p.Source.Version, 40),
		plainLine(p.Source.Publisher, 60), plainLine(u.Version+" by "+u.Publisher, 120), shortDigestWords(u.Digest)))
	for _, l := range signatureLines(pkgReview{Sig: u.Signature}) {
		s.ui.Say("  " + strings.TrimPrefix(l, "  "))
	}
	s.ui.Say("What changes (! gives the plugin more, !! gives it more that is elevated):")
	for _, l := range diffLines(u) {
		s.ui.Say(l)
	}
	for _, b := range u.Blocked {
		s.ui.Say(fmt.Sprintf("  REFUSED unless you mean it: %s: %s (--%s)", plainLine(b.Pointer, 60), plainLine(b.Reason, 300), strings.ReplaceAll(b.Override, "_", "-")))
	}
	if len(u.Settings) > 0 {
		s.ui.Say("  its settings:")
		for _, st := range u.Settings {
			s.ui.Say("    " + settingLine(st, ""))
		}
	}
	if len(u.DroppedSettings) > 0 {
		names := make([]string, len(u.DroppedSettings))
		for i, n := range u.DroppedSettings {
			names[i] = plainLine(n, 30)
		}
		s.ui.Say("  settings that applying drops (the new version does not take them or their value no longer fits; the default applies): " + strings.Join(names, ", "))
	}
	s.ui.Say(fmt.Sprintf("  manifest %s", plainLine(u.Hash, 80)))
}

// settingLine says a setting: its name, type and bounds, its default and (when it has one) the value that is set.
func settingLine(st api.PluginSetting, value string) string {
	b := ""
	switch st.Type {
	case api.PluginSettingInt:
		if st.Min != nil && st.Max != nil {
			b = fmt.Sprintf(", %d to %d", *st.Min, *st.Max)
		}
	case api.PluginSettingString:
		b = fmt.Sprintf(", up to %d characters", st.MaxLength)
	case api.PluginSettingEnum:
		b = ", one of " + plainLine(strings.Join(st.Values, " "), 200)
	}
	line := fmt.Sprintf("%s (%s%s), default %s", plainLine(st.Name, 30), st.Type, b, plainLine(st.Default, 80))
	if value != "" {
		line += ", set to " + plainLine(value, 80)
	}
	if st.Description != "" {
		line += ": " + plainLine(st.Description, 200)
	}
	return line
}

func vagrantPluginWhy(s *session) error {
	fmt.Fprintf(s.a.Stderr, "%s: the plugin update command isn't supported for Vagrant plugins: %s\n", s.a.Prog, unsupportedWhy["why_plugin"])
	return &exitError{Code: 1}
}

func (c *PluginUpdateCmd) Run(s *session) error {
	if c.Name == "" {
		return vagrantPluginWhy(s)
	}
	if c.File != "" && c.Package != "" {
		return failf("--package: give a FILE or a digest, not both")
	}
	if c.Machines != "" {
		if _, err := parseMachines(c.Machines); err != nil {
			return err
		}
	}
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	p, err := s.cl.Plugin(s.ctx, env, c.Name)
	var ce *client.Error
	if errors.As(err, &ce) && ce.Code == api.CodePluginUnknown {
		return vagrantPluginWhy(s)
	}
	if err != nil {
		return err
	}
	if p.Source.Kind != api.PluginSourcePackage {
		return failf("%s ships with the daemon and has no packages to update", plainLine(p.Name, 60))
	}
	if !p.Enabled {
		return failf("%s is off here: an update is for a plugin that is on (`plugin enable` turns on a package that is installed)", plainLine(p.Name, 60))
	}
	digest := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(c.Package)), "sha256:")
	switch {
	case c.File != "":
		if digest, err = s.stageFile(pkgFrom{Arg: c.File, SHA256: c.SHA256, Follow: c.Follow, Daemon: c.Daemon}); err != nil {
			return err
		}
	case digest != "":
		if !sha256Hex.MatchString(digest) {
			return failf("--package: is not a SHA-256 (64 hexadecimal digits)")
		}
	case p.Update != nil:
		digest = p.Update.Digest
	default:
		return failf("FILE: give the package file (or --package DIGEST): there is no update staged for %s", plainLine(p.Name, 60))
	}
	out, err := s.cl.UpdatePlugin(s.ctx, env, c.Name, api.PluginUpdateRequest{Package: digest})
	if err != nil {
		return s.packageError(err)
	}
	if out.Update == nil {
		s.ui.Say("That is the package " + plainLine(c.Name, 60) + " runs already; nothing changes.")
		return nil
	}
	s.printUpdate(out)
	u := out.Update
	for _, b := range u.Blocked {
		if b.Code == api.CodeVersionLower && !c.AllowDowngrade || b.Code == api.CodePublisherChanged && !c.AllowPublisherChange {
			return failf("not updated: %s: %s. Say --%s if that is meant; `%s plugin discard-update %s` drops the update.", plainLine(b.Pointer, 60), plainLine(b.Reason, 300),
				strings.ReplaceAll(b.Override, "_", "-"), s.a.Prog, plainLine(p.Name, 60))
		}
	}
	req := api.PluginUpdateRequest{Package: digest, Accept: u.Hash, AllowDowngrade: c.AllowDowngrade, AllowPublisherChange: c.AllowPublisherChange}
	in := bufio.NewReader(s.a.Stdin)
	if u.Review.ServesMachine {
		spec := c.Machines
		if p.Machines == nil && spec == "" {
			if c.Yes {
				return failf("--machines: the update serves machines, and -y does not choose them for you: say --machines all, or --machines NAME,NAME")
			}
			s.ui.Prompt("The update serves machines. Which machines of environment " + env + " may reach it? (all, or names separated by commas): ")
			line, err := in.ReadString('\n')
			if err != nil && line == "" {
				s.ui.Prompt("\n")
				return failf("not updated: no machines were chosen")
			}
			spec = line
		}
		if spec != "" {
			m, err := parseMachines(spec)
			if err != nil {
				return err
			}
			req.Machines = &m
		}
	} else if c.Machines != "" {
		return failf("--machines: the update serves no machine, so there is none to choose; leave the flag out")
	}
	switch {
	case u.Widens && u.Elevated && c.Yes:
		s.ui.Say("elevated: yes (accepted with -y; the diff is above)")
	case u.Widens && u.Elevated:
		s.ui.Prompt(fmt.Sprintf("This update gives the plugin more that is elevated. Type its name (%s) to accept it in environment %s: ", plainLine(p.Name, 60), env))
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			s.ui.Prompt("\n")
			return failf("not updated")
		}
		if strings.TrimSpace(line) != p.Name {
			return failf("not updated: that is not the plugin's name (%s)", plainLine(p.Name, 60))
		}
	case !c.Yes:
		var q string
		if u.Widens {
			q = "This update gives the plugin more (marked !). Accept it? [y/N] "
		} else {
			q = "This update gives the plugin nothing more. Apply it? [y/N] "
		}
		ok, err := s.confirm(in, q)
		if err != nil {
			return err
		}
		if !ok {
			return failf("not updated (it stays staged; the old version keeps running)")
		}
	}
	done, err := s.cl.UpdatePlugin(s.ctx, env, c.Name, req)
	if err != nil {
		return s.packageError(err)
	}
	s.ui.Say(fmt.Sprintf("Plugin %s now runs version %s, package %s: %s. Its data stayed. `%s plugin rollback %s` goes back.", plainLine(done.Name, 60), plainLine(done.Source.Version, 40),
		shortDigestWords(done.Source.Digest), plainLine(pluginStateWords(done), 300), s.a.Prog, plainLine(done.Name, 60)))
	return nil
}

// stageFile sends a package file (or an address, as `plugin install` takes it) to the daemon without turning it on, and returns its digest.
func (s *session) stageFile(from pkgFrom) (string, error) {
	pb, err := s.preparePackage(from)
	if err != nil {
		return "", err
	}
	defer pb.Close()
	pkg, created, err := s.sendPackage(from, pb)
	if err != nil {
		return "", err
	}
	if s.ui.mr {
		s.ui.Record(pkg.LocalName, "plugin-package", pkg.Version, pkg.Digest, fmt.Sprint(created), pkg.Signature.State)
	}
	return pkg.Digest, nil
}

func (c *PluginRollbackCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	out, err := s.cl.RollbackPlugin(s.ctx, env, c.Name)
	if err != nil {
		return s.packageError(err)
	}
	s.ui.Say(fmt.Sprintf("Plugin %s is back at version %s, package %s: %s. What you accepted for it before applies; its data was not rolled back.", plainLine(out.Name, 60),
		plainLine(out.Source.Version, 40), shortDigestWords(out.Source.Digest), plainLine(pluginStateWords(out), 300)))
	return nil
}

func (c *PluginDiscardUpdateCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	out, err := s.cl.DiscardPluginUpdate(s.ctx, env, c.Name)
	if err != nil {
		return s.packageError(err)
	}
	s.ui.Say("The staged update of " + plainLine(out.Name, 60) + " is dropped; it keeps running version " + plainLine(out.Source.Version, 40) + ".")
	return nil
}

func (c *PluginSettingsCmd) Run(s *session) error {
	env, err := s.pluginEnv(c.Env)
	if err != nil {
		return err
	}
	p, err := s.cl.Plugin(s.ctx, env, c.Name)
	if err != nil {
		return err
	}
	if len(c.Set) == 0 && len(c.Reset) == 0 {
		if s.ui.mr {
			for _, st := range p.Manifest.Settings {
				s.ui.Record(p.Name, "plugin-setting", st.Name, st.Type, st.Default, p.Config[st.Name])
			}
			return nil
		}
		if len(p.Manifest.Settings) == 0 {
			s.ui.Say(plainLine(p.Name, 60) + " has no settings.")
			return nil
		}
		for _, st := range p.Manifest.Settings {
			s.ui.Say(settingLine(st, p.Config[st.Name]))
		}
		return nil
	}
	if p.Source.Kind != api.PluginSourcePackage {
		return failf("--set: %s ships with the daemon: its settings are chosen when it is turned on", plainLine(p.Name, 60))
	}
	cfg := map[string]string{}
	for k, v := range p.Config {
		cfg[k] = v
	}
	for _, kv := range c.Set {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return failf("--set %s: want NAME=VALUE", plainLine(kv, 100))
		}
		cfg[k] = v
	}
	for _, k := range c.Reset {
		delete(cfg, k)
	}
	out, err := s.cl.SetPluginSettings(s.ctx, env, c.Name, cfg)
	if err != nil {
		return s.packageError(err)
	}
	var names []string
	for k := range out.Config {
		names = append(names, k)
	}
	sort.Strings(names)
	s.ui.Say(fmt.Sprintf("Settings of %s: %s.", plainLine(out.Name, 60), orWord(plainLine(strings.Join(names, ", "), 300), "all at their defaults")))
	return nil
}
