package vagrantcli

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// BoxCatalogCmd is `box catalog`: the ready-made boxes that the daemon builds on this computer (docs/catalog.md).
type BoxCatalogCmd struct {
	List  BoxCatalogListCmd  `cmd:"" help:"Lists the boxes of the catalog and which of them are built here."`
	Show  BoxCatalogShowCmd  `cmd:"" help:"Shows an entry of the catalog: what it is, what its build reaches, and what is built."`
	Build BoxCatalogBuildCmd `cmd:"" help:"Builds a box of the catalog now (it is built when a machine needs it, too)."`
}

// BoxCatalogListCmd is `box catalog list`.
type BoxCatalogListCmd struct{}

func (c *BoxCatalogListCmd) Run(s *session) error {
	if err := s.boxPrep(false, ""); err != nil {
		return err
	}
	return s.catalogList()
}

// BoxCatalogShowCmd is `box catalog show`.
type BoxCatalogShowCmd struct {
	Name string `arg:"" name:"NAME" help:"The entry: base, or wei/base."`
}

func (c *BoxCatalogShowCmd) Run(s *session) error {
	if err := s.boxPrep(false, ""); err != nil {
		return err
	}
	return s.catalogShow(c)
}

// BoxCatalogBuildCmd is `box catalog build`.
type BoxCatalogBuildCmd struct {
	Name  string `arg:"" name:"NAME[@VERSION]" help:"The entry and, when it has several, the version: base, wei/base@13."`
	Type  string `placeholder:"TYPE" help:"container or vm (default: the entry's first type)."`
	Force bool   `short:"f" help:"Build it again even when the box here was built from the same recipe and base image."`
}

func (c *BoxCatalogBuildCmd) Run(s *session) error {
	if err := s.boxPrep(true, ""); err != nil {
		return err
	}
	return s.catalogBuild(c)
}

// catalogBoxName is the box name of an entry, however it was typed.
func catalogBoxName(entry string) string {
	if strings.HasPrefix(entry, api.CatalogTeamPrefix) {
		return entry
	}
	return api.CatalogPrefix + strings.TrimPrefix(entry, api.CatalogPrefix)
}

// catalogState is the word for an entry in `box catalog list`.
func catalogState(e api.CatalogEntry) string {
	if !e.Supported {
		return "not for this computer"
	}
	built, outdated := 0, 0
	for _, b := range e.Boxes {
		if b.Built {
			built++
			if b.Outdated {
				outdated++
			}
		}
	}
	switch {
	case outdated > 0:
		return fmt.Sprintf("%d built, %d outdated", built, outdated)
	case built == 0:
		return "not built"
	case built == len(e.Boxes):
		return "built"
	}
	return fmt.Sprintf("%d of %d built", built, len(e.Boxes))
}

func typeNames(ts []api.MachineType) string {
	var out []string
	for _, t := range ts {
		out = append(out, string(t))
	}
	return strings.Join(out, ", ")
}

func versionNames(vs []api.CatalogVersion) string {
	var out []string
	for _, v := range vs {
		n := v.Version
		if v.Default {
			n += "*"
		}
		out = append(out, n)
	}
	return strings.Join(out, ", ")
}

func (s *session) catalogList() error {
	entries, err := s.cl.ListBoxCatalog(s.ctx, false)
	if err != nil {
		return err
	}
	problems, perr := s.cl.ListBoxCatalogProblems(s.ctx)
	if perr != nil {
		problems = nil // an older daemon has no such route: the list is still right
	}
	if len(entries) == 0 && len(problems) == 0 {
		s.ui.Say("The catalog is empty.")
		return nil
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Box < entries[j].Box })
	if s.ui.mr {
		for _, e := range entries {
			s.ui.Record("", "catalog-box", string(e.Box))
			s.ui.Record("", "catalog-title", e.Title)
			s.ui.Record("", "catalog-state", catalogState(e))
			s.ui.Record("", "catalog-source", e.Origin)
		}
		for _, p := range problems {
			s.ui.Record("", "catalog-refused", problemText(p))
		}
		return nil
	}
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "BOX\tVERSIONS\tTYPES\tSTATE\tSOURCE\tTITLE")
	for _, e := range entries {
		title := e.Title
		if e.Preview {
			title += " (preview)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", e.Box, versionNames(e.Versions), typeNames(e.Types), catalogState(e), e.Origin, title)
	}
	_ = tw.Flush()
	for _, l := range strings.Split(strings.TrimRight(b.String(), "\n"), "\n") {
		s.ui.Say(l)
	}
	if len(problems) > 0 {
		s.ui.Say("")
		s.ui.Say("Entries of the administrator's catalog directory that were left out (fix them and restart the daemon):")
		for _, p := range problems {
			s.ui.Say("  " + problemText(p))
		}
	}
	s.ui.Say("")
	s.ui.Say("* marks the version a machine gets when its box names no version. `" + s.a.Prog + " box catalog show NAME` says more; a box is built when a machine needs it.")
	return nil
}

// problemText is a refused entry as one line: where it is, which field and why.
func problemText(p api.CatalogProblem) string {
	where := p.Origin
	if p.Path != "" {
		where = strings.TrimRight(p.Origin, "/") + "/" + p.Path
	}
	if p.Pointer != "" {
		where += " " + p.Pointer
	}
	return where + ": " + p.Reason
}

func (s *session) catalogShow(sp *BoxCatalogShowCmd) error {
	entries, err := s.cl.ListBoxCatalog(s.ctx, false)
	if err != nil {
		return err
	}
	want := catalogBoxName(sp.Name)
	var names []string
	for _, e := range entries {
		names = append(names, string(e.Box))
		if string(e.Box) != want {
			continue
		}
		s.ui.Say(fmt.Sprintf("%s: %s", e.Box, e.Title))
		s.ui.Say("")
		s.ui.Say(strings.TrimRight(e.Description, "\n"))
		s.ui.Say("")
		s.ui.Say("Licence:  " + e.Licence)
		s.ui.Say("Upstream: " + e.Upstream)
		s.ui.Say("Origin:   " + e.Origin)
		if e.Preview {
			s.ui.Say("Status:   preview (a young project)")
		}
		if len(e.Grants) > 0 {
			s.ui.Say("Asks for: " + strings.Join(e.Grants, ", ") + " (settings the daemon gives its machines; nesting is security.nesting on an unprivileged container)")
		}
		s.ui.Say(fmt.Sprintf("Built as: %s, for %s", typeNames(e.Types), strings.Join(e.Arch, ", ")))
		if !e.Supported {
			s.ui.Say("This computer's architecture isn't one of them, so the entry can't be built here.")
		}
		if len(e.Egress) == 0 {
			s.ui.Say("The build reaches nothing outside the machine.")
		} else {
			s.ui.Say("The build reaches only: " + strings.Join(e.Egress, ", "))
		}
		if sv := e.Service; sv != nil {
			s.ui.Say("")
			s.ui.Say("A service: " + servicePorts(sv))
			s.ui.Say("Its credentials are in the secret volume " + strings.ReplaceAll(sv.CredentialsVolume, "{{machine}}", "MACHINE") + " (files: " + strings.Join(sv.CredentialsKeys, ", ") + "); a machine joins it with `i.volume \"NAME\", kind: :secret` in the Vagrantfile.")
			s.ui.Say("Its connection string is " + sv.Connection + " (it never has the password).")
		}
		if len(e.Parameters) > 0 {
			s.ui.Say("")
			s.ui.Say("Parameters, set with `i.parameter \"NAME\", \"VALUE\"` in the provider block (or `" + s.a.Prog + " up -P MACHINE.NAME=VALUE`):")
			for _, o := range e.Parameters {
				var how string
				switch {
				case o.Secret:
					how = "made by the daemon when not set; never shown"
				case o.Required:
					how = "required: no default"
				default:
					how = "default " + quoteDefault(o.Default)
				}
				if o.Multiline {
					how += ", several lines allowed"
				}
				s.ui.Say(fmt.Sprintf("  %-18s %s (%s)", o.Name, strings.TrimSpace(o.Description), how))
			}
		}
		s.ui.Say("")
		for _, v := range e.Versions {
			def := ""
			if v.Default {
				def = " (default)"
			}
			s.ui.Say("Version " + v.Version + def)
			for _, b := range e.Boxes {
				if b.Version != v.Version {
					continue
				}
				state := "not built"
				switch {
				case b.Built && b.Outdated:
					state = "built, outdated (" + b.Reason + ")"
				case b.Built:
					state = "built"
				case b.Reason != "":
					state = "can't be built here: " + b.Reason
				}
				extra := ""
				if b.Built && b.BuiltAt != nil {
					extra = ", " + b.BuiltAt.Local().Format("2006-01-02")
				}
				s.ui.Say(fmt.Sprintf("  %-10s %s%s", b.Type, state, extra))
			}
		}
		return nil
	}
	return failf("%q is not in the catalog. The catalog has: %s.", want, strings.Join(names, ", "))
}

func quoteDefault(v string) string {
	if v == "" {
		return `""`
	}
	return v
}

func servicePorts(sv *api.CatalogService) string {
	var ps []string
	for _, p := range sv.Ports {
		ps = append(ps, fmt.Sprintf("%s on port %d", p.Name, p.Port))
	}
	return strings.Join(ps, ", ")
}

// splitCatalogName reads NAME[@VERSION] with or without the prefix.
func splitCatalogName(arg string) (name, version string) {
	if !strings.HasPrefix(arg, api.CatalogTeamPrefix) {
		arg = strings.TrimPrefix(arg, api.CatalogPrefix)
	}
	name, version, _ = strings.Cut(arg, "@")
	return name, version
}

func (s *session) catalogBuild(sp *BoxCatalogBuildCmd) error {
	name, version := splitCatalogName(sp.Name)
	typ := api.MachineType("")
	switch sp.Type {
	case "":
	case "container":
		typ = api.MachineContainer
	case "vm":
		typ = api.MachineVM
	default:
		return failf("--type takes container or vm, not %q.", sp.Type)
	}
	req := api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: name, Version: version, Type: typ}, Force: sp.Force}
	s.ui.Info("", fmt.Sprintf("Building the box '%s' from the catalog...", catalogBoxName(name)))
	if _, err := s.runOp(func() (*clientOp, error) { return s.cl.CreateCatalogBox(s.ctx, req) }, nil); err != nil {
		return catalogFailure(err)
	}
	s.ui.Info("", fmt.Sprintf("The box '%s' is ready.", catalogBoxName(name)))
	return nil
}

// catalogFailure makes the refusals of the daemon read as a command's: a name or version the catalog doesn't have lists what it does.
func catalogFailure(err error) error {
	if err == nil {
		return nil
	}
	var ce *client.Error
	if errors.As(err, &ce) && len(ce.Fields) > 0 {
		return failf("%s", ce.Fields[0].Reason)
	}
	return err
}

// catalogOutdated says whether the catalog knows the box and whether it is outdated.
func catalogOutdated(entries []api.CatalogEntry, b api.Box) (known bool, outdated bool, reason string) {
	if b.Catalog == nil {
		return false, false, ""
	}
	for _, e := range entries {
		if e.Name != b.Catalog.Entry {
			continue
		}
		for _, cb := range e.Boxes {
			if cb.Version == b.Version && cb.Type == b.Type {
				return true, cb.Outdated, cb.Reason
			}
		}
	}
	return false, false, ""
}
