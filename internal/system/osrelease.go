package system

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// OSRelease is the subset of os-release(5) the API reports. The values are
// whatever the host says; nothing here pretends to be IncusOS.
type OSRelease struct {
	ID         string
	Name       string
	PrettyName string
	Version    string // VERSION_ID, else VERSION, else BUILD_ID
	VariantID  string
	ImageID    string
	Raw        map[string]string
}

// ParseOSRelease reads os-release syntax: KEY=value lines where the value may be
// quoted. Unparsable lines are skipped, as the specification says to.
func ParseOSRelease(data string) OSRelease {
	raw := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || k == "" {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
			if line[len(k)+1] == '"' {
				v = strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\$`, `$`, "\\`", "`").Replace(v)
			}
		}
		raw[k] = v
	}
	r := OSRelease{Raw: raw, ID: raw["ID"], Name: raw["NAME"], PrettyName: raw["PRETTY_NAME"],
		VariantID: raw["VARIANT_ID"], ImageID: raw["IMAGE_ID"]}
	for _, k := range []string{"VERSION_ID", "VERSION", "BUILD_ID"} {
		if raw[k] != "" {
			r.Version = raw[k]
			break
		}
	}
	if r.Name == "" {
		r.Name = r.ID
	}
	return r
}

// readOSRelease prefers /etc/os-release and falls back to /usr/lib/os-release,
// the order the specification gives.
func readOSRelease(root string) (OSRelease, error) {
	var firstErr error
	for _, p := range []string{"etc/os-release", "usr/lib/os-release"} {
		data, err := os.ReadFile(filepath.Join(root, p))
		if err == nil {
			return ParseOSRelease(string(data)), nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return OSRelease{}, firstErr
}
