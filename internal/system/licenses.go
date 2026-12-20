package system

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/lxc/incus-os/incus-osd/api"
)

var packageName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]{0,99}$`)

// maxLicenseBytes bounds one license text; real copyright files are well under it.
const maxLicenseBytes = 1 << 20

// Licenses serves license texts. Entries are named "<type>:<name>" like
// upstream's: "debian:incus" is /usr/share/doc/incus/copyright, and static
// entries (for this daemon itself, say) are supplied by the caller.
type Licenses struct {
	root     string
	packages []string
	static   []api.License
}

// NewLicenses returns a set serving the copyright files of the given Debian
// packages (those that are installed) plus the static entries.
func NewLicenses(root string, packages []string, static ...api.License) *Licenses {
	if root == "" {
		root = "/"
	}
	ps := make([]string, 0, len(packages))
	for _, p := range packages {
		if packageName.MatchString(p) {
			ps = append(ps, p)
		}
	}
	return &Licenses{root: root, packages: ps, static: static}
}

func (l *Licenses) packageText(name string) (string, bool) {
	if !slices.Contains(l.packages, name) {
		return "", false
	}
	f, err := os.Open(filepath.Join(l.root, "usr/share/doc", name, "copyright"))
	if err != nil {
		return "", false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxLicenseBytes))
	if err != nil {
		return "", false
	}
	return strings.ToValidUTF8(string(b), "�"), true
}

// Names lists the available entries, sorted.
func (l *Licenses) Names() []string {
	names := []string{}
	for _, p := range l.packages {
		if _, ok := l.packageText(p); ok {
			names = append(names, string(api.LicenseTypePackage)+":"+p)
		}
	}
	for _, s := range l.static {
		names = append(names, string(s.Type)+":"+s.Name)
	}
	slices.Sort(names)
	return names
}

// Get returns one entry by its "<type>:<name>" name.
func (l *Licenses) Get(full string) (api.License, bool) {
	typ, name, _ := strings.Cut(full, ":")
	if api.LicenseType(typ) == api.LicenseTypePackage {
		if text, ok := l.packageText(name); ok {
			return api.License{Name: name, Type: api.LicenseTypePackage, Content: text}, true
		}
		return api.License{}, false
	}
	for _, s := range l.static {
		if string(s.Type) == typ && s.Name == name {
			return s, true
		}
	}
	return api.License{}, false
}
