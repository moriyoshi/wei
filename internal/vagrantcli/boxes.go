package vagrantcli

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
)

// ubuntu and debian release names, as Vagrant box names use them.
var (
	ubuntuByName = map[string]string{"xenial": "16.04", "bionic": "18.04", "focal": "20.04", "jammy": "22.04", "noble": "24.04", "oracular": "24.10", "plucky": "25.04", "questing": "25.10"}
	debianByName = map[string]string{"stretch": "9", "buster": "10", "bullseye": "11", "bookworm": "12", "trixie": "13", "forky": "14"}
)

type boxRule struct {
	re *regexp.Regexp
	to func(m []string) []string
}

func one(s string) []string { return []string{s} }

// boxRules recognise the names of common Vagrant boxes and say which Incus
// images are the same system. They only suggest: a box name is never replaced
// without the user's say.
var boxRules = []boxRule{
	{regexp.MustCompile(`^debian/(stretch|buster|bullseye|bookworm|trixie|forky)64$`), func(m []string) []string {
		return one("images:debian/" + debianByName[m[1]] + "/cloud")
	}},
	{regexp.MustCompile(`^(?:generic|bento)/debian-?(\d+)$`), func(m []string) []string { return one("images:debian/" + m[1] + "/cloud") }},
	{regexp.MustCompile(`^(?:ubuntu|hashicorp)/(xenial|bionic|focal|jammy|noble|oracular|plucky|questing)64$`), func(m []string) []string {
		return one("images:ubuntu/" + ubuntuByName[m[1]] + "/cloud")
	}},
	{regexp.MustCompile(`^generic/ubuntu(\d\d)(\d\d)$`), func(m []string) []string { return one("images:ubuntu/" + m[1] + "." + m[2] + "/cloud") }},
	{regexp.MustCompile(`^bento/ubuntu-(\d\d\.\d\d)$`), func(m []string) []string { return one("images:ubuntu/" + m[1] + "/cloud") }},
	{regexp.MustCompile(`^generic/alpine(\d)(\d\d)$`), func(m []string) []string { return one("images:alpine/" + m[1] + "." + m[2] + "/cloud") }},
	{regexp.MustCompile(`^(?:centos/|generic/centos|bento/centos-)(\d+)$`), func(m []string) []string { return one("images:centos/" + m[1] + "-Stream/cloud") }},
	{regexp.MustCompile(`^(?:generic/centos|bento/centos-stream-)(\d+)s?$`), func(m []string) []string { return one("images:centos/" + m[1] + "-Stream/cloud") }},
	{regexp.MustCompile(`^(?:rockylinux/|generic/rocky|bento/rockylinux-)(\d+)$`), func(m []string) []string { return one("images:rockylinux/" + m[1] + "/cloud") }},
	{regexp.MustCompile(`^(?:almalinux/|generic/almalinux|bento/almalinux-)(\d+)$`), func(m []string) []string { return one("images:almalinux/" + m[1] + "/cloud") }},
	{regexp.MustCompile(`^(?:fedora/|generic/fedora|bento/fedora-)(\d+)(?:-cloud-base)?$`), func(m []string) []string { return one("images:fedora/" + m[1] + "/cloud") }},
	{regexp.MustCompile(`^(?:archlinux/archlinux|generic/arch)$`), func(m []string) []string { return one("images:archlinux/cloud") }},
	{regexp.MustCompile(`^opensuse/(?:Tumbleweed\.x86_64|openSUSE-Tumbleweed)$`), func(m []string) []string { return one("images:opensuse/tumbleweed/cloud") }},
}

// suggestImages returns the Incus images that match a Vagrant box name, or
// none.
func suggestImages(name string) []string {
	for _, r := range boxRules {
		if m := r.re.FindStringSubmatch(name); m != nil {
			return r.to(m)
		}
	}
	return nil
}

// boxMissingMessage explains a box that isn't installed.
func (s *session) boxMissingMessage(machine, name, version string) string {
	var b strings.Builder
	v := ""
	if version != "" {
		v = " (version " + version + ")"
	}
	fmt.Fprintf(&b, "%sThe box %q%s hasn't been added here, and there is no Vagrant Cloud to fetch it from.", machinePrefix(machine), name, v)
	if sug := suggestImages(name); len(sug) > 0 {
		fmt.Fprintf(&b, "\nAn Incus image of the same system: config.vm.box = %q (add it with `%s box add %s`, or use the name as it is).", sug[0], s.a.Prog, sug[0])
	} else {
		fmt.Fprintf(&b, "\nUse an Incus image such as images:debian/13/cloud (`incus image list images:` shows them), or add a box with `%s box add`.", s.a.Prog)
	}
	fmt.Fprintf(&b, "\nSee what is added with `%s box list`.", s.a.Prog)
	return b.String()
}

func machinePrefix(machine string) string {
	if machine == "" {
		return ""
	}
	return machine + ": "
}

// checkBoxes makes sure the boxes of the machines that must be created exist:
// an image on an image server goes through as it is, an added box is looked
// up, and a box_url (or a file) is added first.
func (s *session) checkBoxes(ctx context.Context, ts *targetSet, m *mapped, names []string) error {
	var have []api.Box
	loaded := false
	for _, n := range names {
		mi := ts.find(n)
		plan := m.plan(n)
		if mi == nil || plan == nil || mi.created() {
			continue
		}
		name, version := plan.Cfg.Box, plan.Cfg.BoxVersion
		if err := box.CheckName(name); err != nil {
			return failf("%s: %v", n, err)
		}
		if _, _, _, ok := box.SplitRemote(name); ok {
			continue
		}
		if strings.HasPrefix(name, api.CatalogPrefix) || strings.HasPrefix(name, api.CatalogTeamPrefix) {
			continue // the daemon knows the catalog: it builds the box as a stage of `up`, or refuses the name and lists the ones there are
		}
		if !loaded {
			var err error
			if have, err = s.cl.ListBoxes(ctx); err != nil {
				return err
			}
			loaded = true
		}
		typ := api.MachineContainer
		if plan.Cfg.VM != nil && *plan.Cfg.VM {
			typ = api.MachineVM
		}
		if boxListed(have, name, version, typ) {
			continue
		}
		if len(plan.Cfg.BoxURL) == 0 {
			return failf("%s", s.boxMissingMessage(n, name, version))
		}
		s.ui.Info(n, fmt.Sprintf("Box %q could not be found. Adding it from %s...", name, plan.Cfg.BoxURL[0]))
		req, cleanup, err := s.boxRequest(ctx, name, version, plan.Cfg.BoxURL[0], plan.Cfg.BoxChecksum, plan.Cfg.BoxChecksumType, typ, false)
		if err != nil {
			return failf("%s: %v", n, err)
		}
		_, err = s.runOp(func() (*clientOp, error) { return s.cl.AddBox(ctx, req) }, newRenderer(s.ui, nil))
		cleanup()
		if err != nil {
			return err
		}
		have = append(have, api.Box{Name: api.BoxName(name), Version: version, Type: typ})
	}
	return nil
}

func boxListed(have []api.Box, name, version string, typ api.MachineType) bool {
	for _, b := range have {
		if string(b.Name) == name && (version == "" || b.Version == version) && b.Type == typ {
			return true
		}
	}
	return false
}

// boxRequest makes the API request that adds a box from an address: an https
// URL goes to the daemon, a file on this computer is uploaded first.
func (s *session) boxRequest(ctx context.Context, name, version, address, checksum, sumType string, typ api.MachineType, force bool) (api.BoxAdd, func(), error) {
	req := api.BoxAdd{Name: api.BoxName(name), Type: typ, Version: version, Force: force}
	cleanup := func() {}
	if checksum != "" {
		if sumType != "" && !strings.EqualFold(sumType, "sha256") {
			return req, cleanup, fmt.Errorf("the checksum type %q isn't supported; only sha256 is", sumType)
		}
		req.ChecksumSHA256 = strings.ToLower(checksum)
	} else if sumType != "" {
		return req, cleanup, fmt.Errorf("a checksum type is given without a checksum")
	}
	switch {
	case strings.HasPrefix(address, "https://"):
		req.URL = address
	case strings.HasPrefix(address, "http://"):
		return req, cleanup, fmt.Errorf("%s: only https addresses are used, because the box becomes a machine's disk", address)
	default:
		p := strings.TrimPrefix(address, "file://")
		f, err := os.Open(p)
		if err != nil {
			return req, cleanup, fmt.Errorf("can't read the box file: %v", err)
		}
		defer f.Close()
		res, err := s.cl.Upload(ctx, f, "application/octet-stream")
		if err != nil {
			return req, cleanup, err
		}
		req.Upload = res.ID
	}
	return req, cleanup, nil
}
