// Package imagecheck is what the daemon requires of a box that serves as a plugin's image (.agents/docs/design/gossip.md, "The image";
// gossip.md "As built: G0"). A box is the host's, built from a recipe of the built-in catalogue; a plugin's container made from it has no network
// card and no profile, and the program of the plugin is pushed into it at every start. So the requirements are about what the daemon can see of the
// image and of the container made from it (Check, CheckInstance), and about what the program says of the inside at its first start (the self-test,
// Verify). Each refusal names the requirement.
package imagecheck

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The requirements, as a refusal names them.
const (
	// ReqMarked: the image says it is the image of the plugin (the property the build of a `plugin_image` entry sets), and was built from the
	// recipe the manifest pins.
	ReqMarked = "marked"
	// ReqContainer: a container, for this computer's architecture.
	ReqContainer = "container"
	ReqArch      = "architecture"
	// ReqNoProfile: the container has no profile (what the image names does not count: Incus ignores it).
	ReqNoProfile = "no-profile"
	// ReqNoNetwork: the container made from it has no network card (a `nic` device), no device the image brought, and no `raw.lxc` line.
	ReqNoNetwork = "no-network"
	ReqNoRawLXC  = "no-raw-lxc"
	// ReqAccount: the `wei-plugin` account (uid 10001) and its home /var/lib/wei-plugin.
	ReqAccount = "account"
	// ReqInit: an init that reaches "running" with no network.
	ReqInit = "init"
	// ReqLoopback: the loopback is up, which the daemon dials through the agent.
	ReqLoopback = "loopback"
	// ReqPrograms: the programs the manifest needs (`needs_programs`) are in the image, at the version it asks.
	ReqPrograms = "programs"
	// ReqSelftest: the self-test answered and was understood.
	ReqSelftest = "selftest"
)

// The account every plugin image has: the program drops to it before it reads anything a guest sent.
const (
	Account     = "wei-plugin"
	AccountUID  = 10001
	AccountGID  = 10001
	AccountHome = "/var/lib/wei-plugin"
)

// ProgramDir is where the daemon pushes a plugin's program in a box image: ProgramPath(name).
const ProgramDir = "/usr/local/libexec/wei-plugin"

// ProgramPath is where a box image has the program of the plugin of that name.
func ProgramPath(plugin string) string { return ProgramDir + "/" + plugin }

// Problem is one requirement that is not met.
type Problem struct {
	Requirement string
	Detail      string
}

func (p Problem) Error() string { return p.Requirement + ": " + p.Detail }

// Problems is what is wrong, in order.
type Problems []Problem

func (ps Problems) Error() string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Error())
	}
	return strings.Join(out, "; ")
}

// Image is what the daemon sees of a box and of a container made from it. A field the caller does not have is left empty and its requirement
// is not checked (the image is checked before the container exists; the container's own fields after).
type Image struct {
	Fingerprint string
	// Type is "container" or "virtual-machine"; Architecture is Incus's word for it ("x86_64", "aarch64").
	Type         string
	Architecture string
	// Properties are the image's: the catalogue marks.
	Properties map[string]string
	// Profiles are the profiles the image names. Informational: see Check.
	Profiles []string

	// Of the instance made from the image.
	Instance *Instance
}

// Instance is the container as Incus made it.
type Instance struct {
	Profiles []string
	Config   map[string]string
	// Devices are the expanded devices: what the container really has.
	Devices map[string]map[string]string
}

// Want is what the manifest and the host say the image must be.
type Want struct {
	Plugin string
	// RecipeHash is the recipe hash of the catalogue's entry for this computer; empty is not checked.
	RecipeHash string
	// Arch is the architecture of this computer as Go says it ("amd64", "arm64").
	Arch string
}

// The names of the properties, as the catalogue's build sets them (internal/box).
const (
	PropPluginImage = "provision.plugin_image"
	PropRecipe      = "provision.catalog_recipe"
)

// incusArch maps Go's word for the architecture to Incus's.
func incusArch(goarch string) string {
	switch goarch {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	}
	return goarch
}

// Check says what is wrong with the image itself, before a container is made from it.
func Check(img Image, w Want) Problems {
	var ps Problems
	add := func(req, format string, args ...any) { ps = append(ps, Problem{req, fmt.Sprintf(format, args...)}) }
	if got := img.Properties[PropPluginImage]; got != w.Plugin {
		if got == "" {
			add(ReqMarked, "the box is not marked as the image of the plugin %s (a box of the catalogue's `plugin_image` entry is; this one was built another way)", w.Plugin)
		} else {
			add(ReqMarked, "the box is the image of the plugin %q, not of %s", got, w.Plugin)
		}
	}
	if w.RecipeHash != "" && img.Properties[PropRecipe] != w.RecipeHash {
		add(ReqMarked, "the box was built from the recipe %s, and the manifest pins %s", short(img.Properties[PropRecipe]), short(w.RecipeHash))
	}
	if img.Type != "" && img.Type != "container" {
		add(ReqContainer, "the box is a %s; a plugin runs in a container", img.Type)
	}
	if img.Architecture != "" && w.Arch != "" && img.Architecture != incusArch(w.Arch) {
		add(ReqArch, "the box is for %s, and this computer is %s", img.Architecture, incusArch(w.Arch))
	}
	// The profiles the image names are not looked at: a box is published from a machine that had the default profile, so a real box always says
	// `[default]`, and Incus ignores them when the daemon asks for none (the G0 spike, and plugin_box_container). What counts is the container.
	return append(ps, CheckInstance(img.Instance)...)
}

// CheckInstance says what is wrong with the container made from the image: a card, a profile, a device that is not the daemon's, a raw.lxc line.
func CheckInstance(in *Instance) Problems {
	if in == nil {
		return nil
	}
	var ps Problems
	add := func(req, format string, args ...any) { ps = append(ps, Problem{req, fmt.Sprintf(format, args...)}) }
	if len(in.Profiles) > 0 {
		add(ReqNoProfile, "the container has the profile(s) %s; a plugin's container has none", strings.Join(in.Profiles, ", "))
	}
	names := make([]string, 0, len(in.Devices))
	for n := range in.Devices {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		d := in.Devices[n]
		switch d["type"] {
		case "nic":
			add(ReqNoNetwork, "the container has a network card (%q)", n)
		case "disk":
			// root and the volumes of the daemon (data0...) are the daemon's.
			if n != "root" && !strings.HasPrefix(n, "data") {
				add(ReqNoNetwork, "the container has a disk device %q that the daemon did not make", n)
			}
		default:
			add(ReqNoNetwork, "the container has a device %q of type %q that the daemon did not make", n, d["type"])
		}
	}
	for k := range in.Config {
		if k == "raw.lxc" || strings.HasPrefix(k, "raw.") || strings.HasPrefix(k, "linux.kernel_modules") || k == "security.privileged" && in.Config[k] == "true" {
			add(ReqNoRawLXC, "the container has the setting %s, which a plugin's container does not", k)
		}
	}
	return ps
}

func short(h string) string {
	if h == "" {
		return "none"
	}
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// ---- needs_programs ----

// Need is one program the manifest needs: its name, and the least version ("" for any).
type Need struct {
	Name string
	Min  string
}

var (
	needNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9+._-]{0,39}$`)
	versionRe  = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,3}$`)
)

// ParseNeed reads `git` or `git>=2.39`.
func ParseNeed(s string) (Need, error) {
	name, min, has := strings.Cut(s, ">=")
	if !needNameRe.MatchString(name) {
		return Need{}, fmt.Errorf("%q is not a program's name (lower-case letters, digits and + . _ -, at most 40)", name)
	}
	if has && !versionRe.MatchString(min) {
		return Need{}, fmt.Errorf("%q is not a version (numbers and dots, as 2.39)", min)
	}
	return Need{Name: name, Min: min}, nil
}

// String is how the manifest writes it.
func (n Need) String() string {
	if n.Min == "" {
		return n.Name
	}
	return n.Name + ">=" + n.Min
}

// Compare compares two versions of numbers and dots: -1, 0 or 1. A missing part is 0 (2.39 is 2.39.0).
func Compare(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(as), len(bs)); i++ {
		var x, y int
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			y, _ = strconv.Atoi(bs[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
