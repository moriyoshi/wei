package obi

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestPinnedVersion fails when the version in this package and the release that the package wei is built with disagree: scripts/obi.versions
// (what `make obi` fetches), scripts/obi.sha256 (what it is checked against) and packaging/notices/bundled.txt (the licence notices) all name the
// same one. To bump OBI, change them together (.agents/docs/packaging.md, "OBI").
func TestPinnedVersion(t *testing.T) {
	root := filepath.Join("..", "..")
	read := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	m := regexp.MustCompile(`(?m)^OBI_VERSION=(\S+)\s*$`).FindStringSubmatch(read("scripts/obi.versions"))
	if m == nil {
		t.Fatal("scripts/obi.versions has no OBI_VERSION=")
	}
	if m[1] != Version {
		t.Errorf("scripts/obi.versions pins OBI %s, but internal/obi.Version is %s: change both (and scripts/obi.sha256)", m[1], Version)
	}

	sums := read("scripts/obi.sha256")
	// The source of the release, which the package wei-obi publishes beside the package (scripts/obi.sh --source).
	if !regexp.MustCompile(`(?m)^[0-9a-f]{64}  obi-v` + regexp.QuoteMeta(Version) + `-source-generated\.tar\.gz$`).MatchString(sums) {
		t.Errorf("scripts/obi.sha256 has no checksum for the source tarball of OBI %s", Version)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		for _, name := range []string{"obi-v" + Version + "-linux-" + arch + ".tar.gz", "obi-v" + Version + "-linux-" + arch + "/obi"} {
			re := regexp.MustCompile(`(?m)^[0-9a-f]{64}  ` + regexp.QuoteMeta(name) + `$`)
			if !re.MatchString(sums) {
				t.Errorf("scripts/obi.sha256 has no checksum for %s (OBI %s)", name, Version)
			}
		}
	}

	// The notices name the version too (packaging/notices/notices.py checks that as well, with the texts).
	bundled := read("packaging/notices/bundled.txt")
	if !regexp.MustCompile(`(?m)^name: OBI \(OpenTelemetry eBPF Instrumentation\)\nversion: ` + regexp.QuoteMeta(Version) + `$`).MatchString(bundled) {
		t.Errorf("packaging/notices/bundled.txt does not list OBI %s (name and version)", Version)
	}

	// The release is fetched from a tag of the version that is pinned, and never from a branch or a moving name.
	if !strings.Contains(read("scripts/obi.versions"), "releases/download") {
		t.Error("scripts/obi.versions: OBI_URL_BASE is not a release download address")
	}
}
