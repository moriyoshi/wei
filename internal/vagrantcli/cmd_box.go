package vagrantcli

import (
	"bufio"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
)

// BoxCmd is `box`.
type BoxCmd struct {
	Add      BoxAddCmd      `cmd:"" help:"Adds a box: an image of an image server, or a file or address."`
	Catalog  BoxCatalogCmd  `cmd:"" help:"The ready-made boxes that the daemon builds (wei/base, ...)."`
	Create   BoxCreateCmd   `cmd:"" help:"Makes a Windows box from an installation ISO."`
	List     BoxListCmd     `cmd:"" help:"Lists the boxes."`
	Remove   BoxRemoveCmd   `cmd:"" help:"Removes a box."`
	Plugins  BoxPluginsCmd  `cmd:"" help:"Shows or changes the plugins a box suggests turning on."`
	Outdated BoxOutdatedCmd `cmd:"" help:"Shows which boxes are outdated."`
	Prune    BoxPruneCmd    `cmd:"" help:"Removes old versions of boxes."`
	Update   BoxUpdateCmd   `cmd:"" help:"Fetches the images of the boxes again."`
}

// vmSwitch is --vm.
type vmSwitch struct {
	VM bool `name:"vm" help:"The box is a virtual machine (the default is a container)."`
}

// BoxAddCmd is `box add`.
type BoxAddCmd struct {
	vmSwitch
	Args                 []string `arg:"" optional:"" name:"name" help:"The box's name, then the https address or file to take it from when the name is not an image."`
	Name                 string   `placeholder:"NAME" help:"The name to give the box."`
	BoxVersion           string   `name:"box-version" placeholder:"VERSION" help:"The version to give the box."`
	Checksum             *string  `placeholder:"SHA256" help:"The SHA-256 of the file."`
	ChecksumType         string   `name:"checksum-type" placeholder:"TYPE" help:"Only sha256."`
	Force                bool     `short:"f" help:"Replace a box of the same name and version."`
	Provider             string   `placeholder:"PROVIDER" help:"Only \"incus\"."`
	SuggestPlugin        []string `name:"suggest-plugin" placeholder:"NAME" help:"A built-in plugin this box suggests turning on in a machine made from it (repeatable, at most 8). Nothing is turned on by it: the launch dialog offers it ticked."`
	Clean                bool     `help:"Accepted; no effect."`
	Insecure             bool     `short:"k" help:"Not supported: boxes are fetched over verified https only."`
	CACert               *string  `name:"cacert" hidden:"" placeholder:"FILE"`
	Cert                 *string  `hidden:"" placeholder:"FILE"`
	CAPath               *string  `name:"capath" hidden:"" placeholder:"DIR"`
	LocationTrusted      bool     `name:"location-trusted" hidden:""`
	DownloadChecksumType *string  `name:"download-checksum-type" hidden:"" placeholder:"T"`
}

func (c *BoxAddCmd) Run(s *session) error {
	// Refused by name before the daemon is asked anything.
	if err := c.refuseUnsupported(); err != nil {
		return err
	}
	if err := s.boxPrep(true, c.Provider); err != nil {
		return err
	}
	return s.boxAdd(c)
}

// BoxCreateCmd is `box create`: the product key is never an argument.
type BoxCreateCmd struct {
	Name          string `placeholder:"NAME" help:"The name to give the box (default: the edition's name)."`
	ISO           string `name:"iso" placeholder:"FILE" help:"A Windows installation ISO (which you have the right to use)."`
	Edition       string `placeholder:"EDITION" help:"The edition (its number or name); asked for when the ISO has several."`
	KeyFile       string `name:"key-file" placeholder:"FILE" help:"A file with the product key (an evaluation edition takes none; the key is never taken as an argument)."`
	Disk          string `placeholder:"GIB" help:"The size of the disk in GiB (default 64)."`
	KeepISO       bool   `name:"keep-iso" help:"Keep the uploaded ISO on the server after the box is made (by default it is deleted then)."`
	FetchDrivers  bool   `name:"fetch-drivers" help:"Agree that the server downloads the virtio-win drivers (about 790 MB) and WinFsp from their makers when it doesn't have them yet."`
	AcceptLicence bool   `name:"accept-licence" help:"Accept the licence terms without asking (the hash of the text shown is still sent)."`
	AcceptLicense bool   `name:"accept-license" hidden:""`
}

func (c *BoxCreateCmd) Run(s *session) error {
	if err := s.boxPrep(true, ""); err != nil {
		return err
	}
	return s.boxCreate(c)
}

// BoxListCmd is `box list`.
type BoxListCmd struct {
	BoxInfo       bool `name:"box-info" short:"i" help:"Show more about each box."`
	NoUpdateCheck bool `name:"no-update-check" short:"u" hidden:""`
}

func (c *BoxListCmd) Run(s *session) error {
	if err := s.boxPrep(false, ""); err != nil {
		return err
	}
	return s.boxList(c)
}

// BoxRemoveCmd is `box remove`.
type BoxRemoveCmd struct {
	vmSwitch
	Args         []string `arg:"" optional:"" name:"name" help:"The box's name."`
	Force        bool     `short:"f" help:"Accepted; there is no confirmation."`
	All          bool     `help:"Remove every version."`
	BoxVersion   string   `name:"box-version" placeholder:"VERSION" help:"Remove this version."`
	Provider     string   `placeholder:"PROVIDER" help:"Only \"incus\"."`
	AllProviders bool     `name:"all-providers" hidden:""`
}

func (c *BoxRemoveCmd) Run(s *session) error {
	if err := s.boxPrep(true, c.Provider); err != nil {
		return err
	}
	return s.boxRemove(c)
}

// BoxPluginsCmd is `box plugins`: what a box suggests turning on (.agents/docs/design/box-plugin-suggestions.md). A suggestion turns nothing on.
type BoxPluginsCmd struct {
	Args    []string `arg:"" optional:"" name:"name" help:"The box's name."`
	Suggest []string `name:"suggest" placeholder:"NAME" help:"Suggest this built-in plugin (repeatable, at most 8). The list replaces the one the box had."`
	Clear   bool     `help:"Suggest nothing (a catalog box's own suggestions included)."`
}

func (c *BoxPluginsCmd) Run(s *session) error {
	if err := s.boxPrep(false, ""); err != nil {
		return err
	}
	return s.boxPlugins(c)
}

// BoxOutdatedCmd is `box outdated`.
type BoxOutdatedCmd struct {
	Global   bool `help:"Check every box, not those of this project."`
	Force    bool `hidden:""`
	Insecure bool `hidden:""`
}

func (c *BoxOutdatedCmd) Run(s *session) error {
	if err := s.boxPrep(false, ""); err != nil {
		return err
	}
	return s.boxOutdated(c)
}

// BoxPruneCmd is `box prune`.
type BoxPruneCmd struct {
	DryRun          bool   `name:"dry-run" short:"n" help:"Show what would be removed."`
	Force           bool   `short:"f" help:"Remove without asking."`
	KeepActiveBoxes bool   `name:"keep-active-boxes" short:"k" help:"Keep every version of a box that a machine uses."`
	Name            string `placeholder:"NAME" help:"Only boxes of this name."`
	Provider        string `hidden:"" placeholder:"PROVIDER"`
}

func (c *BoxPruneCmd) Run(s *session) error {
	if err := s.boxPrep(true, c.Provider); err != nil {
		return err
	}
	return s.boxPrune(c)
}

// BoxUpdateCmd is `box update`.
type BoxUpdateCmd struct {
	Box      string `placeholder:"NAME" help:"Update this box."`
	Provider string `hidden:"" placeholder:"PROVIDER"`
	Force    bool   `hidden:""`
	Insecure bool   `hidden:""`
}

func (c *BoxUpdateCmd) Run(s *session) error {
	if err := s.boxPrep(true, c.Provider); err != nil {
		return err
	}
	return s.boxUpdate(c)
}

// boxPrep checks the provider and connects to the daemon for a box command.
func (s *session) boxPrep(needIncus bool, provider string) error {
	if provider != "" && provider != "incus" {
		return failf("The provider %q isn't available: boxes are for the provider \"incus\".", provider)
	}
	return s.daemon(needIncus)
}

func machineType(vm bool) api.MachineType {
	if vm {
		return api.MachineVM
	}
	return api.MachineContainer
}

func (sp *BoxAddCmd) refuseUnsupported() error {
	for _, k := range []struct {
		name string
		set  bool
	}{{"insecure", sp.Insecure}, {"cacert", sp.CACert != nil}, {"cert", sp.Cert != nil}, {"capath", sp.CAPath != nil},
		{"location-trusted", sp.LocationTrusted}, {"download-checksum-type", sp.DownloadChecksumType != nil}} {
		if k.set {
			return failf("box add --%s isn't supported: boxes are fetched over https with the system's certificates, and a checksum is the check of the content.", k.name)
		}
	}
	return nil
}

func (s *session) boxAdd(sp *BoxAddCmd) error {
	if err := sp.refuseUnsupported(); err != nil {
		return err
	}
	if len(sp.Args) == 0 || len(sp.Args) > 2 {
		return usagef("box add takes a name, and an https address or file to take the box from when the name is not an image")
	}
	name, from := sp.Args[0], ""
	if len(sp.Args) == 2 {
		from = sp.Args[1]
	}
	// `box add URL --name NAME` is allowed, as in Vagrant.
	if len(sp.Args) == 1 && (strings.Contains(name, "://") || fileExists(name)) && sp.Name != "" {
		name, from = sp.Name, name
	} else if v := sp.Name; v != "" {
		name = v
	}
	if err := box.CheckName(name); err != nil {
		return failf("%v", err)
	}
	if err := box.CheckReserved(name); err != nil {
		return failf("%v", err)
	}
	typ := machineType(sp.VM)
	_, _, _, remote := box.SplitRemote(name)
	if from == "" && !remote {
		return failf("%s", s.boxMissingMessage("", name, sp.BoxVersion))
	}
	if from != "" && remote {
		return failf("%q names an image on an image server; it can't also be taken from %s.", name, from)
	}
	suggested, err := suggestedFlag("--suggest-plugin", sp.SuggestPlugin)
	if err != nil {
		return err
	}
	req := api.BoxAdd{Name: api.BoxName(name), Type: typ, Version: sp.BoxVersion, Force: sp.Force}
	if from != "" {
		var err error
		var cleanup func()
		req, cleanup, err = s.boxRequest(s.ctx, name, sp.BoxVersion, from, deref(sp.Checksum), sp.ChecksumType, typ, sp.Force)
		defer cleanup()
		if err != nil {
			return failf("%v", err)
		}
	} else if sp.Checksum != nil {
		return failf("--checksum applies to a box taken from a file or address.")
	}
	req.SuggestedPlugins = suggested
	s.ui.Info("", fmt.Sprintf("Adding box '%s'...", name))
	_, err = s.runOp(func() (*clientOp, error) { return s.cl.AddBox(s.ctx, req) }, nil)
	if err == nil {
		s.ui.Info("", fmt.Sprintf("Successfully added box '%s'", name))
	}
	return err
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func boxVersion(b api.Box) string {
	if b.Version == "" {
		return "0"
	}
	return b.Version
}

func (s *session) boxList(sp *BoxListCmd) error {
	boxes, err := s.cl.ListBoxes(s.ctx)
	if err != nil {
		return err
	}
	if len(boxes) == 0 {
		s.ui.Say("There are no installed boxes! Use `" + s.a.Prog + " box add` to add some.")
		return nil
	}
	sort.SliceStable(boxes, func(i, j int) bool {
		if boxes[i].Name != boxes[j].Name {
			return boxes[i].Name < boxes[j].Name
		}
		return boxes[i].Version < boxes[j].Version
	})
	for _, b := range boxes {
		if s.ui.mr {
			s.ui.Record("", "box-name", string(b.Name))
			s.ui.Record("", "box-provider", "incus")
			s.ui.Record("", "box-version", boxVersion(b))
			s.ui.Record("", "box-type", string(b.Type))
			if b.EvaluationUntil != nil {
				s.ui.Record("", "box-evaluation-until", b.EvaluationUntil.Format("2006-01-02"))
			}
			if b.Catalog != nil {
				s.ui.Record("", "box-catalog", b.Catalog.Entry)
			}
			if len(b.SuggestedPlugins) > 0 {
				s.ui.Record("", "box-suggested-plugins", strings.Join(b.SuggestedPlugins, ","))
			}
			continue
		}
		kind := "incus"
		if b.Type == api.MachineVM {
			kind += ", virtual machine"
		}
		if b.EvaluationUntil != nil {
			kind += ", evaluation, until " + b.EvaluationUntil.Local().Format("2006-01-02")
		}
		if b.Catalog != nil {
			kind += ", catalog"
		}
		line := fmt.Sprintf("%s (%s, %s)", b.Name, kind, boxVersion(b))
		if sp.BoxInfo {
			line += fmt.Sprintf("  %d MiB, added %s", b.SizeBytes>>20, b.AddedAt.Local().Format("2006-01-02"))
			if b.Description != "" {
				line += "  " + b.Description
			}
			if len(b.SuggestedPlugins) > 0 {
				line += "  suggests plugins: " + strings.Join(b.SuggestedPlugins, ", ")
			}
		}
		s.ui.Say(line)
	}
	return nil
}

func (s *session) boxRemove(sp *BoxRemoveCmd) error {
	if len(sp.Args) != 1 {
		return usagef("box remove takes the name of a box")
	}
	name := sp.Args[0]
	boxes, err := s.cl.ListBoxes(s.ctx)
	if err != nil {
		return err
	}
	var match []api.Box
	for _, b := range boxes {
		if string(b.Name) == name && (sp.BoxVersion == "" || b.Version == sp.BoxVersion) {
			match = append(match, b)
		}
	}
	if len(match) == 0 {
		return failf("No box named %q%s has been added. `%s box list` shows them.", name, versionNote(sp.BoxVersion), s.a.Prog)
	}
	if !sp.All {
		var typed []api.Box
		for _, b := range match {
			if b.Type == machineType(sp.VM) {
				typed = append(typed, b)
			}
		}
		if len(typed) == 0 && !sp.VM {
			return failf("%q is only added as a virtual machine box; add --vm to remove it.", name)
		}
		match = typed
		if len(match) > 1 {
			var vs []string
			for _, b := range match {
				vs = append(vs, boxVersion(b))
			}
			return failf("The box %q has several versions (%s). Name one with --box-version, or remove all with --all.", name, strings.Join(vs, ", "))
		}
	}
	for _, b := range match {
		if _, err := s.runOp(func() (*clientOp, error) { return s.cl.RemoveBox(s.ctx, b.ID) }, nil); err != nil {
			return err
		}
		s.ui.Info("", fmt.Sprintf("Removing box '%s' (v%s) with provider 'incus'...", b.Name, boxVersion(b)))
	}
	return nil
}

func versionNote(v string) string {
	if v == "" {
		return ""
	}
	return " of version " + v
}

func (s *session) boxOutdated(sp *BoxOutdatedCmd) error {
	boxes, err := s.cl.ListBoxes(s.ctx)
	if err != nil {
		return err
	}
	if len(boxes) == 0 {
		s.ui.Say("There are no installed boxes.")
		return nil
	}
	// Boxes of the catalog are checked against their recipe, and against the base image on its image server.
	var entries []api.CatalogEntry
	for _, b := range boxes {
		if b.Catalog != nil {
			if entries, err = s.cl.ListBoxCatalog(s.ctx, true); err != nil {
				return err
			}
			break
		}
	}
	others := false
	for _, b := range boxes {
		known, outdated, reason := catalogOutdated(entries, b)
		switch {
		case b.Catalog == nil:
			others = true
			s.ui.Say(fmt.Sprintf("* '%s' for 'incus' wasn't checked: there is no catalogue of versions to ask.", b.Name))
		case !known:
			s.ui.Say(fmt.Sprintf("* '%s' for 'incus' (%s) was built from the catalog, which has no such entry any more.", b.Name, boxVersion(b)))
		case outdated:
			s.ui.Say(fmt.Sprintf("* '%s' for 'incus' (%s, %s) is outdated: %s. `%s box update --box %s` builds it again.", b.Name, boxVersion(b), b.Type, reason, s.a.Prog, b.Name))
		default:
			s.ui.Say(fmt.Sprintf("* '%s' for 'incus' (%s, %s) is up to date.", b.Name, boxVersion(b), b.Type))
		}
	}
	if others {
		s.ui.Say("")
		s.ui.Say("Other boxes here come from an image server or from a file, and neither says whether a newer one exists. `" + s.a.Prog + " box update` fetches images from an image server again.")
	}
	return nil
}

func (s *session) boxUpdate(sp *BoxUpdateCmd) error {
	boxes, err := s.cl.ListBoxes(s.ctx)
	if err != nil {
		return err
	}
	only := sp.Box
	var done, skipped int
	for _, b := range boxes {
		if only != "" && string(b.Name) != only {
			continue
		}
		if b.Catalog != nil {
			s.ui.Info("", fmt.Sprintf("Updating '%s' from the catalog...", b.Name))
			req := api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: b.Catalog.Entry, Version: b.Version, Type: b.Type}}
			if _, err := s.runOp(func() (*clientOp, error) { return s.cl.CreateCatalogBox(s.ctx, req) }, nil); err != nil {
				return catalogFailure(err)
			}
			done++
			continue
		}
		_, _, _, remote := box.SplitRemote(string(b.Name))
		if !remote {
			skipped++
			s.ui.Info("", fmt.Sprintf("The box '%s' comes from a file or an address, which has no newer version to look for. Add it again with `box add --force` to replace it.", b.Name))
			continue
		}
		s.ui.Info("", fmt.Sprintf("Updating '%s' from its image server...", b.Name))
		req := api.BoxAdd{Name: b.Name, Type: b.Type, Version: b.Version, Force: true}
		if _, err := s.runOp(func() (*clientOp, error) { return s.cl.AddBox(s.ctx, req) }, nil); err != nil {
			return err
		}
		done++
	}
	if only != "" && done+skipped == 0 {
		return failf("No box named %q has been added.", only)
	}
	if done+skipped == 0 {
		s.ui.Say("There are no installed boxes.")
	}
	return nil
}

func (s *session) boxPrune(sp *BoxPruneCmd) error {
	boxes, err := s.cl.ListBoxes(s.ctx)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	if sp.KeepActiveBoxes {
		idx, err := s.globalIndex(s.ctx)
		if err != nil {
			return err
		}
		for _, g := range idx {
			if g.Machine.State != api.StateNotCreated {
				used[string(g.Machine.Box)] = true
			}
		}
	}
	type key struct {
		name string
		typ  api.MachineType
	}
	groups := map[key][]api.Box{}
	for _, b := range boxes {
		if n := sp.Name; n != "" && string(b.Name) != n {
			continue
		}
		if b.Catalog != nil {
			continue // the versions of the catalog are chosen ones, not old builds; `box remove` takes one away, and it is built again when needed
		}
		groups[key{string(b.Name), b.Type}] = append(groups[key{string(b.Name), b.Type}], b)
	}
	var doomed []api.Box
	for _, g := range groups {
		sort.SliceStable(g, func(i, j int) bool { return g[i].AddedAt.After(g[j].AddedAt) })
		for _, b := range g[1:] {
			if !used[string(b.Name)] {
				doomed = append(doomed, b)
			}
		}
	}
	sort.Slice(doomed, func(i, j int) bool {
		if doomed[i].Name != doomed[j].Name {
			return doomed[i].Name < doomed[j].Name
		}
		return doomed[i].Version < doomed[j].Version
	})
	if len(doomed) == 0 {
		s.ui.Say("No old versions of boxes were found.")
		return nil
	}
	for _, b := range doomed {
		s.ui.Say(fmt.Sprintf("Old version: %s (v%s)", b.Name, boxVersion(b)))
	}
	if sp.DryRun {
		return nil
	}
	if !sp.Force {
		if !s.interactive() {
			return failf("Pruning needs a confirmation, and there is no terminal to ask on. Use -f (--force) to remove without asking.")
		}
		ok, err := s.confirm(bufio.NewReader(s.a.Stdin), fmt.Sprintf("Remove %s? [y/N] ", plural(len(doomed), "box version", "box versions")))
		if err != nil || !ok {
			return &exitError{Code: 1}
		}
	}
	for _, b := range doomed {
		if _, err := s.runOp(func() (*clientOp, error) { return s.cl.RemoveBox(s.ctx, b.ID) }, nil); err != nil {
			return err
		}
		s.ui.Info("", fmt.Sprintf("Removed '%s' (v%s).", b.Name, boxVersion(b)))
	}
	return nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// suggestedFlag checks what --suggest-plugin or --suggest says before the daemon is asked: a name's shape and a name given twice, each
// naming the flag. Whether the daemon ships the plugin is the daemon's to say.
func suggestedFlag(flag string, names []string) ([]string, error) {
	var out []string
	for _, n := range names {
		n = strings.TrimSpace(n)
		if err := api.CheckPluginName(n); err != nil {
			return nil, usagef("%s %q %v", flag, n, err)
		}
		if slices.Contains(out, n) {
			return nil, usagef("%s %s: listed twice", flag, n)
		}
		out = append(out, n)
	}
	if len(out) > api.MaxSuggestedPlugins {
		return nil, usagef("%s: at most %d plugins", flag, api.MaxSuggestedPlugins)
	}
	return out, nil
}

// boxPlugins shows what a box suggests, or replaces it (--suggest, --clear).
func (s *session) boxPlugins(sp *BoxPluginsCmd) error {
	if len(sp.Args) != 1 {
		return usagef("box plugins takes the name of a box")
	}
	if sp.Clear && len(sp.Suggest) > 0 {
		return usagef("--clear and --suggest say opposite things: give one")
	}
	suggested, err := suggestedFlag("--suggest", sp.Suggest)
	if err != nil {
		return err
	}
	name := sp.Args[0]
	boxes, err := s.cl.ListBoxes(s.ctx)
	if err != nil {
		return err
	}
	var found *api.Box
	for i := range boxes {
		if string(boxes[i].Name) == name {
			found = &boxes[i]
			break
		}
	}
	if found == nil {
		return failf("No box named %q has been added. `%s box list` shows them.", name, s.a.Prog)
	}
	if sp.Clear || len(suggested) > 0 {
		b, err := s.cl.SetBoxSuggestedPlugins(s.ctx, found.ID, suggested)
		if err != nil {
			return failf("%s", s.explain(err))
		}
		found = &b
	}
	if s.ui.mr {
		s.ui.Record("", "box-suggested-plugins", strings.Join(found.SuggestedPlugins, ","))
		return nil
	}
	if len(found.SuggestedPlugins) == 0 {
		s.ui.Say(fmt.Sprintf("The box '%s' suggests no plugins.", name))
		return nil
	}
	s.ui.Say(fmt.Sprintf("The box '%s' suggests: %s. A suggestion turns nothing on: the launch dialog offers these ticked, and you accept each plugin's permissions as you launch.", name, strings.Join(found.SuggestedPlugins, ", ")))
	return nil
}
