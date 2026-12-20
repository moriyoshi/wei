package manifest_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
)

const digestA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// goodManifest is a third-party manifest that passes every rule; tests change one line of it.
func goodManifest() string { return manifestWith(nil) }

func manifestWith(replace map[string]string) string {
	m := `schema: 1
name: pgbackup
version: 1.2.0
publisher: {name: "Acme Ltd", url: "https://acme.example"}
title: Backups
description: Takes a dump of the databases.
images: {amd64: {file: images/amd64.tar.gz, sha256: ` + digestA + `}, arm64: {file: images/arm64.tar.gz, sha256: ` + digestA + `}}
command: [/opt/pg/bin/pg, --serve]
port: 8080
resources: {memory_mib: 256, cpus: 1, processes: 128}
volumes: [{name: data, path: /var/lib/pg, quota_bytes: 536870912}]
endpoints:
  - {name: status, kind: http, callers: [machine, person], methods: [GET], path: /v1/status, listener: {kind: socket}}
  - {name: health, kind: http, callers: [daemon, person], methods: [GET], path: /v1/health, listener: {kind: socket}, max_response: 4096}
callbacks: [machines.list]
permissions: [volume:data, callback:machines.list, serves-machines:status]
health: health
`
	for k, v := range replace {
		if !strings.Contains(m, k) {
			panic("the manifest of the test has no " + k)
		}
		m = strings.Replace(m, k, v, 1)
	}
	return m
}

func parse(t *testing.T, text string) (*manifest.Parsed, error) {
	t.Helper()
	return manifest.ParseManifest([]byte(text), manifest.ParseOptions{Arch: "amd64", Reserved: manifest.Reserved([]string{"probe"})})
}

func TestAThirdPartyManifestThatIsFineParses(t *testing.T) {
	p, err := parse(t, goodManifest())
	if err != nil {
		var me *manifest.ManifestError
		errors.As(err, &me)
		t.Fatalf("%v (%+v)", err, me)
	}
	if p.Manifest.Name != "pgbackup" || p.Manifest.Image.Kind != api.PluginImagePackage || p.Doc.Version != "1.2.0" {
		t.Fatalf("%+v", p.Manifest)
	}
	if len(p.Manifest.Endpoints) != 2 || p.Images["amd64"] != digestA {
		t.Fatalf("%+v", p)
	}
}

// Every refusal names the field and carries a code; none is silent.
func TestAThirdPartyManifestIsRefusedNamingTheField(t *testing.T) {
	cases := []struct {
		name    string
		replace map[string]string
		pointer string
		code    string
	}{
		{"unknown field", map[string]string{"health: health": "health: health\nroot: true"}, "/root", api.CodeBundleInvalid},
		{"image kind", map[string]string{"health: health": "health: health\nimage: {kind: box, entry: x}"}, "/image", api.CodePermissionRefused},
		{"needs", map[string]string{"health: health": "health: health\nneeds: [feature:x]"}, "/needs", api.CodePermissionRefused},
		{"egress", map[string]string{"health: health": "health: health\negress: [example.org]"}, "/egress", api.CodePermissionRefused},
		{"schema", map[string]string{"schema: 1": "schema: 2"}, "/schema", api.CodeBundleInvalid},
		{"version", map[string]string{"version: 1.2.0": "version: latest"}, "/version", api.CodeBundleInvalid},
		{"name shape", map[string]string{"name: pgbackup": "name: PG_Backup"}, "/name", api.CodeBundleInvalid},
		{"no host image", map[string]string{"images: {amd64: {file: images/amd64.tar.gz, sha256: " + digestA + "}, ": "images: {x: {file: images/amd64.tar.gz, sha256: " + digestA + "}, "}, "/images", ""},
		{"image digest", map[string]string{"images: {amd64: {file: images/amd64.tar.gz, sha256: " + digestA: "images: {amd64: {file: images/amd64.tar.gz, sha256: XYZ"}, "/images/amd64/sha256", api.CodeBundleInvalid},
		{"image file", map[string]string{"file: images/amd64.tar.gz": "file: ../../etc/passwd"}, "/images/amd64/file", api.CodeBundleInvalid},
		{"relative command", map[string]string{"command: [/opt/pg/bin/pg, --serve]": "command: [pg]"}, "/command", ""},
		{"serves-agents", map[string]string{"callers: [machine, person]": "callers: [serves-agents]"}, "/endpoints/0/callers", ""},
		{"mcp tool", map[string]string{"listener: {kind: socket}}": "listener: {kind: socket}, mcp: {name: pg_status, description: x, input: '{\"type\":\"object\",\"additionalProperties\":false,\"properties\":{}}'}}"}, "/endpoints/0/mcp", api.CodePermissionRefused},
		{"loopback listener", map[string]string{"listener: {kind: socket}}": "listener: {kind: loopback, port: 5000}}"}, "/endpoints/0/listener", api.CodePermissionRefused},
		{"zone name", map[string]string{"listener: {kind: socket}}": "listener: {kind: socket}, zone_name: true}"}, "/endpoints/0/zone_name", api.CodePermissionRefused},
		{"callback", map[string]string{"callbacks: [machines.list]": "callbacks: [machines.list, plugins.list]"}, "/callbacks", ""},
		{"volume under agent state", map[string]string{"path: /var/lib/pg": "path: /var/lib/wei-agent/x"}, "/volumes/0/path", ""},
		{"volume under usr/local", map[string]string{"path: /var/lib/pg": "path: /usr/local/lib/wei"}, "/volumes/0/path", ""},
		{"volume too big", map[string]string{"quota_bytes: 536870912": "quota_bytes: 99999999999999"}, "/volumes/0/quota_bytes", ""},
		{"memory", map[string]string{"memory_mib: 256": "memory_mib: 99999"}, "/resources/memory_mib", ""},
		{"cpus", map[string]string{"cpus: 1": "cpus: 64"}, "/resources/cpus", ""},
		{"permissions differ", map[string]string{"permissions: [volume:data, callback:machines.list, serves-machines:status]": "permissions: [volume:data]"}, "/permissions", ""},
		{"control character", map[string]string{"title: Backups": "title: \"Back\\u202eups\""}, "/title", api.CodeBundleInvalid},
		{"publisher claim", map[string]string{"name: \"Acme Ltd\"": "name: \"Acme\\u0007\""}, "/publisher/name", api.CodeBundleInvalid},
	}
	for _, c := range cases {
		_, err := parse(t, manifestWith(c.replace))
		var me *manifest.ManifestError
		if !errors.As(err, &me) {
			t.Errorf("%s: %v, want a refusal naming %s", c.name, err, c.pointer)
			continue
		}
		if !strings.HasPrefix(me.Pointer, c.pointer) {
			t.Errorf("%s: names %q (%s), want %q", c.name, me.Pointer, me.Reason, c.pointer)
		}
		if c.code != "" && me.Code != c.code {
			t.Errorf("%s: code %q, want %q", c.name, me.Code, c.code)
		}
		if me.Reason == "" {
			t.Errorf("%s: no reason", c.name)
		}
	}
}

func TestTheNamesAThirdPartyMayNotTake(t *testing.T) {
	reserved := manifest.Reserved([]string{"probe", "pgsql"})
	for _, n := range api.FirstPartyPluginNames {
		if !slices.Contains(reserved, n) {
			t.Errorf("%s (first-party) is not in the reserved names", n)
		}
	}
	refused := []string{
		"certs", "gossip", "probe", "pgsql", // exact
		"gossip-git", "certs-x", "probe-2", // prefix and a hyphen
		"cer-ts", "goss1p", "g0ssip", "gossi-p", // look-alikes: hyphens, 1 for i, 0 for o
		"mcp", "callback", "agent", // the daemon's own relays and words
	}
	for _, n := range refused {
		err := manifest.CheckThirdPartyName(n, reserved)
		if err == nil {
			t.Errorf("%q was allowed", n)
			continue
		}
		if err.Pointer != "/name" {
			t.Errorf("%q: names %q", n, err.Pointer)
		}
	}
	for _, n := range []string{"pgbackup", "acme-backup", "mirror", "x1", "notes"} {
		if err := manifest.CheckThirdPartyName(n, reserved); err != nil {
			t.Errorf("%q was refused: %v", n, err)
		}
	}
	// An exact or prefix match is the reserved-name code; the others are about the shape.
	if err := manifest.CheckThirdPartyName("gossip-git", reserved); err == nil || err.Code != api.CodeNameReserved {
		t.Errorf("gossip-git: %+v", err)
	}
	if err := manifest.CheckThirdPartyName("Bad_Name", reserved); err == nil || err.Code == api.CodeNameReserved {
		t.Errorf("Bad_Name: %+v", err)
	}
}

// The review is the daemon's words; the disk sentence depends on the pool, and a soft limit makes the review elevated.
func TestTheReviewSaysWhatTheDaemonKnows(t *testing.T) {
	plain := map[string]string{"callbacks: [machines.list]": "callbacks: []", "permissions: [volume:data, callback:machines.list, serves-machines:status]": "permissions: [volume:data, serves-machines:status]"}
	p, err := parse(t, manifestWith(plain))
	if err != nil {
		t.Fatal(err)
	}
	soft, hard := p.Manifest.Review(false, ""), p.Manifest.Review(true, "")
	if soft.DiskLimit != api.PluginDiskNotEnforced || soft.DiskNote != api.ReviewDiskSoft || hard.DiskLimit != api.PluginDiskEnforced || hard.DiskNote != "" {
		t.Errorf("the disk: soft=%+v hard=%+v", soft, hard)
	}
	if !soft.Elevated || hard.Elevated {
		t.Errorf("elevated: soft=%v hard=%v (a soft limit is elevated, and nothing else is in this manifest)", soft.Elevated, hard.Elevated)
	}
	for _, rv := range []api.PluginReview{soft, hard} {
		if !slices.Contains(rv.Statements, api.ReviewNoNetwork) || !slices.Contains(rv.Statements, api.ReviewKernel) || rv.NotAllowed != api.ReviewNotAllowed {
			t.Errorf("fixed sentences missing: %+v", rv)
		}
		if !rv.ServesMachine || rv.Limits.MemoryMiB != 256 || rv.Limits.Processes != 128 || rv.Limits.VolumeBytes != 536870912 {
			t.Errorf("limits: %+v", rv)
		}
	}
	if n := p.Manifest.Review(true, "x data"); n.DataNote != "x data" {
		t.Errorf("the data note is lost: %+v", n)
	}
	// A callback of machines.list is elevated whatever the pool does.
	q, err := parse(t, goodManifest())
	if err != nil {
		t.Fatal(err)
	}
	if !q.Manifest.Review(true, "").Elevated {
		t.Error("machines.list is elevated for a third party")
	}
}

func FuzzParseManifestData(f *testing.F) {
	f.Add([]byte(goodManifest()))
	f.Add([]byte(`{"schema":1,"name":"x"}`))
	f.Add([]byte("a: &a [*a]\n"))
	f.Add([]byte(strings.Repeat("- ", 5000)))
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := manifest.ParseManifest(b, manifest.ParseOptions{Arch: "amd64", Reserved: manifest.Reserved(nil)})
		if err != nil {
			var me *manifest.ManifestError
			if !errors.As(err, &me) {
				t.Fatalf("an error that is not a *ManifestError: %T %v", err, err)
			}
			if me.Pointer == "" || me.Reason == "" {
				t.Fatalf("a refusal that does not name the field or the reason: %+v", me)
			}
			return
		}
		// What passes is what the table says.
		if len(p.Manifest.Volumes) > manifest.MaxThirdPartyVolumes {
			t.Fatalf("%d volumes", len(p.Manifest.Volumes))
		}
		for _, e := range p.Manifest.Endpoints {
			if e.Listener.Kind == manifest.ListenLoopback {
				t.Fatalf("a loopback listener passed: %+v", e)
			}
		}
	})
}
