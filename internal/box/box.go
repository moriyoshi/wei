// Package box maps Vagrant boxes onto Incus images: which image a box name
// means, how a Vagrant lxc-format box becomes an Incus image, and how a box is
// fetched. Nothing here talks to Incus.
package box

import (
	"fmt"
	"sort"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// Properties we put on every image we create, so we can list our own boxes and
// never touch an image that lacks them.
const (
	PropManaged = "provision.managed"
	PropName    = "provision.box"
	PropVersion = "provision.box_version"
	// PropEvaluationUntil is the day (YYYY-MM-DD) an evaluation Windows box stops being licensed.
	PropEvaluationUntil = "provision.evaluation_until"
)

// aliasPrefix keeps our aliases apart from the user's own.
const aliasPrefix = "provision-box/"

// Remote is an image server.
type Remote struct {
	URL      string
	Protocol string
}

// Remotes are the image servers a box name may point at (images:debian/13).
// They are fixed: arbitrary servers would let a spec make the daemon fetch
// from anywhere.
var Remotes = map[string]Remote{
	"images":         {URL: "https://images.linuxcontainers.org", Protocol: "simplestreams"},
	"ubuntu":         {URL: "https://cloud-images.ubuntu.com/releases", Protocol: "simplestreams"},
	"ubuntu-daily":   {URL: "https://cloud-images.ubuntu.com/daily", Protocol: "simplestreams"},
	"ubuntu-minimal": {URL: "https://cloud-images.ubuntu.com/minimal/releases", Protocol: "simplestreams"},
}

// ImageType is Incus's name for a machine type.
func ImageType(t api.MachineType) string {
	if t == api.MachineVM {
		return "virtual-machine"
	}
	return "container"
}

// LocalAlias is the alias of an added box in the local image store:
// "provision-box/<c|v>/<name>[@<version>]". The type comes first, in a field of
// fixed form, because `images:debian/13/cloud` exists as both a container and
// a VM image and an alias can only point at one image. Box names can't contain
// '@', so the first '@' after the type always starts the version, whatever the
// version holds, and ParseAlias recovers all three.
func LocalAlias(name, version string, t api.MachineType) string {
	typ := "c"
	if t == api.MachineVM {
		typ = "v"
	}
	a := aliasPrefix + typ + "/" + name
	if version != "" {
		a += "@" + version
	}
	return a
}

// ParseAlias is the inverse of LocalAlias. ok is false for an alias that isn't
// one of ours.
func ParseAlias(alias string) (name, version string, t api.MachineType, ok bool) {
	rest, found := strings.CutPrefix(alias, aliasPrefix)
	if !found {
		return "", "", "", false
	}
	typ, rest, found := strings.Cut(rest, "/")
	if !found || rest == "" {
		return "", "", "", false
	}
	switch typ {
	case "c":
		t = api.MachineContainer
	case "v":
		t = api.MachineVM
	default:
		return "", "", "", false
	}
	name, version, _ = strings.Cut(rest, "@")
	if name == "" {
		return "", "", "", false
	}
	return name, version, t, true
}

// IsAlias reports whether an image alias belongs to a box.
func IsAlias(alias string) bool { return strings.HasPrefix(alias, aliasPrefix) }

// SplitRemote splits "images:debian/13" into the remote and the image alias.
// A name without a known remote is a local box and returns ok == false.
func SplitRemote(name string) (remote Remote, remoteName, alias string, ok bool) {
	prefix, rest, found := strings.Cut(name, ":")
	if !found || rest == "" {
		return Remote{}, "", "", false
	}
	r, known := Remotes[prefix]
	if !known {
		return Remote{}, "", "", false
	}
	return r, prefix, rest, true
}

// CheckName explains a box name that can't work: one with a colon whose
// prefix isn't a known remote is most likely a typo.
func CheckName(name string) error {
	if strings.ContainsAny(name, "#@") {
		return fmt.Errorf("box %q: names can't contain '#' or '@'", name)
	}
	if prefix, rest, found := strings.Cut(name, ":"); found && rest != "" {
		if _, known := Remotes[prefix]; !known {
			names := make([]string, 0, len(Remotes))
			for n := range Remotes {
				names = append(names, n)
			}
			sort.Strings(names)
			return fmt.Errorf("box %q: %q is not a known image server (known: %s)", name, prefix, strings.Join(names, ", "))
		}
	}
	return nil
}

// CheckReserved refuses a name in the space of the catalog (wei/... and catalog/...) where a person names a box they make: `box add`, `package`,
// `box create`. Only the catalog's own builds make boxes with such names.
func CheckReserved(name string) error {
	for _, p := range []string{api.CatalogPrefix, api.CatalogTeamPrefix} {
		if strings.HasPrefix(name, p) {
			return fmt.Errorf("box %q: names that begin with %s are the catalog's (`wei box catalog list` shows them); choose another name", name, p)
		}
	}
	return nil
}

// PropCatalog and the properties after it mark an image that the catalog built.
const (
	// PropCatalog is the entry's name.
	PropCatalog = "provision.catalog"
	// PropCatalogRecipe is the recipe hash the box was built from.
	PropCatalogRecipe = "provision.catalog_recipe"
	// PropCatalogBase is the fingerprint of the base image it was built on.
	PropCatalogBase = "provision.catalog_base"
	// PropCatalogBuild is the build hash: the recipe hash and the base fingerprint together.
	PropCatalogBuild = "provision.catalog_build"
	// PropPluginImage is the name of the plugin a box is the image of (an entry with `plugin_image`). The plugin service reads it
	// (internal/plugin/imagecheck has the same word).
	PropPluginImage = "provision.plugin_image"
)

// Props returns the properties a box image carries.
func Props(name, version string) map[string]string {
	p := map[string]string{PropManaged: "true", PropName: name}
	if version != "" {
		p[PropVersion] = version
	}
	return p
}
