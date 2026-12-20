package plugin_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/probe"
)

// pkgManifest is a third-party plugin that the probe's code serves in these tests: its endpoints are the probe's.
const pkgManifest = `schema: 1
name: pgbackup
version: 1.2.0
publisher: {name: "Acme Ltd", url: "https://acme.example"}
title: Backups
description: Takes a dump of the databases.
command: [/opt/probe/probe]
port: 9001
resources: {memory_mib: 64, cpus: 1, processes: 128}
volumes: [{name: data, path: /var/lib/wei-plugin/data, quota_bytes: 1048576}]
endpoints:
  - {name: status, kind: http, callers: [machine, person, daemon], methods: [GET], path: /v1/status, listener: {kind: socket}}
  - {name: health, kind: http, callers: [daemon, person], methods: [GET], path: /v1/health, listener: {kind: socket}, max_response: 4096}
callbacks: []
permissions: [volume:data, serves-machines:status]
health: health
`

// makePackage packs a folder with the manifest and a small root file system into a package.
func makePackage(t *testing.T, manifest string, rootfs map[string]string) (data []byte, digest string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	for n, c := range rootfs {
		p := filepath.Join(dir, "rootfs", n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(c), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	pk, err := plugin.Pack(plugin.PackOptions{Dir: dir, Arch: "amd64"}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), pk.Digest
}

func goodRootfs() map[string]string {
	return map[string]string{"etc/passwd": "root:x:0:0:root:/root:/bin/sh\n", "etc/group": "root:x:0:\n", "opt/probe/probe": "#!/bin/true\n"}
}

// hostilePackage is a package whose manifest is fine and whose image has an entry the rewrite must refuse.
func hostilePackage(t *testing.T, entry tar.Header, body string) []byte {
	t.Helper()
	var img bytes.Buffer
	zw := gzip.NewWriter(&img)
	tw := tar.NewWriter(zw)
	add := func(h tar.Header, b string) {
		h.Size = int64(len(b))
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(b))
	}
	add(tar.Header{Name: "metadata.yaml"}, "architecture: x86_64\n")
	add(tar.Header{Name: "rootfs/", Typeflag: tar.TypeDir, Mode: 0o755}, "")
	add(entry, body)
	_ = tw.Close()
	_ = zw.Close()
	sum := sha256.Sum256(img.Bytes())
	m := pkgManifest + "images: {amd64: {file: images/amd64.tar.gz, sha256: " + hex.EncodeToString(sum[:]) + "}}\n"
	var pk bytes.Buffer
	ptw := tar.NewWriter(&pk)
	for _, f := range []struct {
		n string
		b []byte
	}{{"plugin.yaml", []byte(m)}, {"images/amd64.tar.gz", img.Bytes()}} {
		_ = ptw.WriteHeader(&tar.Header{Name: f.n, Mode: 0o644, Size: int64(len(f.b)), Typeflag: tar.TypeReg})
		_, _ = ptw.Write(f.b)
	}
	_ = ptw.Close()
	return pk.Bytes()
}

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

type pkgRig struct {
	*rig
	polMu sync.Mutex // the service reads the policy from its own goroutines while a test changes it
	pol   plugin.ThirdParty
	pdir  string
	log   *changelog.Log
}

func (p *pkgRig) policy() plugin.ThirdParty {
	p.polMu.Lock()
	defer p.polMu.Unlock()
	return p.pol
}

func (p *pkgRig) setPolicy(pol plugin.ThirdParty) {
	p.polMu.Lock()
	p.pol = pol
	p.polMu.Unlock()
}

// changes are the lines the change log has about plugins, as "action subject by outcome: detail".
func (p *pkgRig) changes() []string {
	l, err := p.log.List(changelog.Query{Kinds: []string{api.ChangePlugin}, Limit: 500})
	if err != nil {
		p.t.Fatal(err)
	}
	var out []string
	for _, e := range l.Entries {
		out = append(out, e.Action+" "+e.Subject+" "+e.By+" "+e.Outcome+": "+e.Detail)
	}
	return out
}

func newPkgRig(t *testing.T, pol plugin.ThirdParty) *pkgRig {
	t.Helper()
	old := plugin.PackageServe
	plugin.PackageServe = func(plugin.Manifest) func(context.Context, net.Listener, plugin.ServeEnv) error { return probe.Serve }
	t.Cleanup(func() { plugin.PackageServe = old })
	pr := &pkgRig{pol: pol, pdir: t.TempDir()}
	var err error
	if pr.log, err = changelog.Open(changelog.Options{}); err != nil {
		t.Fatal(err)
	}
	pr.rig = newRig(t, func(o *plugin.Options) {
		o.Changes = pr.log
		o.PackageDir = pr.pdir
		o.HostArch = "amd64"
		o.ThirdParty = func() plugin.ThirdParty { return pr.policy() }
		o.Program = func() ([]byte, error) { return []byte("program"), nil }
	})
	return pr
}

func (p *pkgRig) stage(data []byte, sha, as string) (api.PluginPackage, bool, error) {
	return p.svc.StagePackage(context.Background(), bytes.NewReader(data), sha, as, "person")
}

func (p *pkgRig) mustStage(data []byte, as string) api.PluginPackage {
	p.t.Helper()
	v, _, err := p.stage(data, sum(data), as)
	if err != nil {
		p.t.Fatal(err)
	}
	return v
}

func refusal(t *testing.T, err error, status int, code, pointer string) {
	t.Helper()
	var r *plugin.Refusal
	if !errors.As(err, &r) {
		t.Fatalf("%v, want a refusal %d %s %s", err, status, code, pointer)
	}
	if r.Status != status || r.Code != code || (pointer != "" && r.Pointer != pointer) {
		t.Fatalf("refusal %+v, want %d %s %s", r, status, code, pointer)
	}
}

func storeFiles(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if len(e.Name()) == 64 {
			out = append(out, e.Name())
		}
	}
	return out
}

func (p *pkgRig) setPkg(name string, v api.PluginPackage, m *api.PluginMachines) (api.Plugin, error) {
	return p.svc.Set(context.Background(), "shop", name, api.PluginSetRequest{Enabled: true, Accept: v.Manifest.Hash, Package: v.Digest, Machines: m}, "person")
}

func TestAPackageIsStagedByDigestAndReviewed(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	data, digest := makePackage(t, pkgManifest, goodRootfs())
	if digest != sum(data) {
		t.Fatalf("pack says %s and the bytes are %s", digest, sum(data))
	}
	v, created, err := p.stage(data, digest, "")
	if err != nil || !created {
		t.Fatalf("%v created=%v", err, created)
	}
	if v.Digest != digest || v.LocalName != "pgbackup" || v.Version != "1.2.0" || v.Publisher != "Acme Ltd" || v.Size != int64(len(data)) || v.Architecture != "amd64" {
		t.Errorf("%+v", v)
	}
	if v.Review.DiskLimit != api.PluginDiskNotEnforced || !v.Review.Elevated || v.Review.DiskNote != api.ReviewDiskSoft {
		t.Errorf("a dir pool: the review says the limit is soft and counts as elevated: %+v", v.Review)
	}
	if !v.Review.ServesMachine || v.Review.Limits.Processes != 128 {
		t.Errorf("%+v", v.Review)
	}
	if v.Manifest.Hash == "" {
		t.Errorf("no manifest hash")
	}
	// The same bytes again are the same package.
	if v2, created, err := p.stage(data, "", ""); err != nil || created || v2.Digest != digest {
		t.Errorf("again: %v %v %+v", err, created, v2)
	}
	if got := storeFiles(t, p.pdir); !slices.Equal(got, []string{digest}) {
		t.Errorf("store: %v", got)
	}
	// It is listed, and found by digest.
	if l := p.svc.ListPackages(context.Background()); len(l) != 1 || l[0].Digest != digest {
		t.Errorf("list: %+v", l)
	}
	if _, err := p.svc.GetPackage(context.Background(), strings.Repeat("0", 64)); err == nil {
		t.Error("an unknown digest was found")
	} else {
		refusal(t, err, 404, api.CodePackageUnknown, "")
	}
	// A pool that enforces: no soft-limit sentence.
	p.eng.mu.Lock()
	p.eng.pool = "btrfs"
	p.eng.mu.Unlock()
}

func TestAPackageThatDoesNotHashToTheDigestIsNotKept(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	data, _ := makePackage(t, pkgManifest, goodRootfs())
	_, _, err := p.stage(data, strings.Repeat("0", 64), "")
	refusal(t, err, 400, api.CodeDigestMismatch, "/sha256")
	if got := storeFiles(t, p.pdir); len(got) != 0 {
		t.Errorf("a mismatched package was kept: %v", got)
	}
	if len(p.svc.ListPackages(context.Background())) != 0 {
		t.Error("listed")
	}
}

func TestAHostileImageIsRefusedAtStagingNotAtStart(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	n := 0
	for name, c := range map[string]struct {
		h    tar.Header
		body string
		want string
	}{
		"escape":      {tar.Header{Name: "rootfs/../../etc/x"}, "x", api.CodeImageInvalid},
		"owner":       {tar.Header{Name: "rootfs/etc/passwd", Uid: 70000}, "x", api.CodeImageInvalid},
		"agent path":  {tar.Header{Name: "rootfs/usr/local/lib/wei/wei-agent"}, "x", ""},
		"link escape": {tar.Header{Name: "rootfs/a", Typeflag: tar.TypeSymlink, Linkname: "../../../x"}, "", api.CodeImageInvalid},
	} {
		data := hostilePackage(t, c.h, c.body)
		n++
		_, _, err := p.stage(data, sum(data), "h"+string(rune('a'+n)))
		if name == "agent path" {
			// Not an error: the rewrite replaces what is root's with its own, and the package is the plugin's stage.
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		var r *plugin.Refusal
		if !errors.As(err, &r) || r.Code != c.want || r.Pointer == "" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := storeFiles(t, p.pdir); len(got) != 1 {
		t.Errorf("only the package whose image the rewrite accepted is kept: %v", got)
	}
}

func TestThirdPartyPluginsOffRefuseEverything(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{Mode: plugin.ThirdPartyOff})
	data, _ := makePackage(t, pkgManifest, goodRootfs())
	_, _, err := p.stage(data, sum(data), "")
	refusal(t, err, 403, api.CodeThirdPartyDisabled, "")
}

func TestTheLocalNameFollowsTheRules(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	data, _ := makePackage(t, pkgManifest, goodRootfs())
	for _, n := range []string{"certs", "gossip-git", "goss1p", "probe", "mcp", "Bad Name"} {
		_, _, err := p.stage(data, sum(data), n)
		var r *plugin.Refusal
		if !errors.As(err, &r) || r.Pointer != "/as" || r.Status != 400 {
			t.Errorf("%q: %v", n, err)
		}
	}
	v, _, err := p.stage(data, sum(data), "backups")
	if err != nil || v.LocalName != "backups" {
		t.Fatalf("%v %+v", err, v)
	}
	// Another package under the same name is another version of it (T2), and its bytes under another name are refused.
	other, _ := makePackage(t, strings.Replace(pkgManifest, "version: 1.2.0", "version: 1.3.0", 1), goodRootfs())
	v2, _, err := p.stage(other, sum(other), "backups")
	if err != nil || v2.LocalName != "backups" {
		t.Fatalf("%v %+v", err, v2)
	}
	if got := storeFiles(t, p.pdir); len(got) != 2 {
		t.Errorf("store: %v", got)
	}
	_, _, err = p.stage(other, sum(other), "elsewhere")
	refusal(t, err, 409, api.CodeNameConflict, "/as")
	// A name a built-in plugin has stays refused, as a version of nothing.
	probeNamed, _ := makePackage(t, strings.Replace(pkgManifest, "name: pgbackup", "name: probe", 1), goodRootfs())
	_, _, err = p.stage(probeNamed, sum(probeNamed), "")
	refusal(t, err, 400, api.CodeNameReserved, "/name")
}

func TestEnablingAThirdPartyPluginNeedsThePackageTheMachinesAndTheReview(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	data, digest := makePackage(t, pkgManifest, goodRootfs())
	v := p.mustStage(data, "")
	ctx := context.Background()
	p.eng.setMachines(running("web"), running("db"))
	set := func(req api.PluginSetRequest) error {
		_, err := p.svc.Set(ctx, "shop", "pgbackup", req, "person")
		return err
	}
	all := &api.PluginMachines{All: true}
	for name, c := range map[string]struct {
		req     api.PluginSetRequest
		pointer string
		code    string
	}{
		"no package":       {api.PluginSetRequest{Enabled: true, Accept: v.Manifest.Hash, Machines: all}, "/package", ""},
		"other package":    {api.PluginSetRequest{Enabled: true, Accept: v.Manifest.Hash, Package: strings.Repeat("1", 64), Machines: all}, "/package", api.CodeDigestMismatch},
		"no machines":      {api.PluginSetRequest{Enabled: true, Accept: v.Manifest.Hash, Package: digest}, "/machines", ""},
		"wrong acceptance": {api.PluginSetRequest{Enabled: true, Accept: strings.Repeat("2", 64), Package: digest, Machines: all}, "/accept", ""},
	} {
		err := set(c.req)
		var fe *plugin.FieldError
		var r *plugin.Refusal
		switch {
		case errors.As(err, &fe):
			if fe.Pointer != c.pointer {
				t.Errorf("%s: names %s", name, fe.Pointer)
			}
		case errors.As(err, &r):
			if r.Pointer != c.pointer || r.Code != c.code {
				t.Errorf("%s: %+v", name, r)
			}
		default:
			t.Errorf("%s: %v", name, err)
		}
	}
	// A first-party plugin takes neither.
	if _, err := p.svc.Set(ctx, "shop", "probe", api.PluginSetRequest{Enabled: true, Accept: p.hash(), Package: digest}, "person"); err == nil {
		t.Error("a package for a first-party plugin")
	}
	if _, err := p.svc.Set(ctx, "shop", "probe", api.PluginSetRequest{Enabled: true, Accept: p.hash(), Machines: all}, "person"); err == nil {
		t.Error("machines for a first-party plugin")
	}
	// The right request turns it on, and the container is the sandbox.
	got, err := p.setPkg("pgbackup", v, &api.PluginMachines{Names: []string{"web"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Source.Kind != api.PluginSourcePackage || got.Source.Digest != digest || got.Source.Publisher != "Acme Ltd" || got.DiskLimit != api.PluginDiskNotEnforced {
		t.Errorf("%+v", got)
	}
	if got.Machines == nil || !slices.Equal(got.Machines.Names, []string{"web"}) {
		t.Errorf("machines: %+v", got.Machines)
	}
	p.wait("running", func() bool { v, _ := p.svc.View(ctx, "shop", "pgbackup"); return v.State == api.PluginRunning })
	mk := p.eng.made("shop", "pgbackup")
	if mk.Sandbox == nil || mk.Sandbox.IDMapSize != 8192 || mk.Sandbox.Processes != 128+64 || mk.Sandbox.RootDiskMiB != 512 {
		t.Errorf("the sandbox: %+v", mk.Sandbox)
	}
	argv := p.eng.argvOf("shop", "pgbackup")
	if len(argv) < 8 || argv[0] != "/usr/lib/wei-plugin/shim" || argv[1] != "run" || !slices.Contains(argv, "--nproc") || argv[len(argv)-1] != "/opt/probe/probe" {
		t.Errorf("the job is the shim: %v", argv)
	}
	if i := slices.Index(argv, "--uid"); i < 0 || argv[i+1] != "1000" {
		t.Errorf("uid: %v", argv)
	}
	// The scope: a machine in it is served, a machine outside it is refused, a person is served.
	call := func(c plugin.Caller) error {
		_, err := p.svc.Call(ctx, "shop", "pgbackup", c, api.PluginCallRequest{Method: "GET", Path: "/v1/status"})
		return err
	}
	if err := call(plugin.Caller{Kind: api.PluginCallerMachine, Machine: "web"}); err != nil {
		t.Errorf("a machine in the scope: %v", err)
	}
	refusalCode := func(err error) string {
		var r *plugin.Refusal
		if errors.As(err, &r) {
			return r.Code
		}
		return ""
	}
	if err := call(plugin.Caller{Kind: api.PluginCallerMachine, Machine: "db"}); refusalCode(err) != api.CodeEndpointRefused || !strings.Contains(err.Error(), "scope") {
		t.Errorf("a machine outside the scope: %v", err)
	}
	if err := call(person); err != nil {
		t.Errorf("a person: %v", err)
	}
	// The audit lines: the package that was staged and the one turned on, with its digest, scope and disk limit.
	logged := strings.Join(p.changes(), "\n")
	for _, want := range []string{"stage pgbackup person ok: package " + digest[:12] + ", version 1.2.0, publisher Acme Ltd (claimed)",
		"enable pgbackup person ok: manifest ", "machines web; disk limit not_enforced"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the change log has no %q:\n%s", want, logged)
		}
	}
}

func TestAPoolThatCannotEnforceDiskLimits(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{RequireDiskQuota: true})
	data, _ := makePackage(t, pkgManifest, goodRootfs())
	v := p.mustStage(data, "")
	_, err := p.setPkg("pgbackup", v, &api.PluginMachines{All: true})
	refusal(t, err, 409, api.CodePoolWithoutQuotas, "/volumes")
	// A pool that does enforce them runs it, and the record says so.
	p.eng.mu.Lock()
	p.eng.pool = "btrfs"
	p.eng.mu.Unlock()
	p.svc.ForgetDiskProbe()
	v, err = p.svc.GetPackage(context.Background(), v.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if v.Review.DiskLimit != api.PluginDiskEnforced || v.Review.DiskNote != "" {
		t.Errorf("a btrfs pool: %+v", v.Review)
	}
	got, err := p.setPkg("pgbackup", v, &api.PluginMachines{All: true})
	if err != nil || got.DiskLimit != api.PluginDiskEnforced {
		t.Errorf("%v %+v", err, got)
	}
}

func TestACorruptStoreFileIsNotRun(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	data, digest := makePackage(t, pkgManifest, goodRootfs())
	v := p.mustStage(data, "")
	f := filepath.Join(p.pdir, digest)
	bad := slices.Clone(data)
	bad[0] ^= 0xff // not the tar's padding, which is zeros already
	if err := os.WriteFile(f, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := p.setPkg("pgbackup", v, &api.PluginMachines{All: true})
	refusal(t, err, 409, api.CodePackageCorrupt, "")
}

func TestUninstallingNeedsThePluginOffEverywhere(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	data, digest := makePackage(t, pkgManifest, goodRootfs())
	v := p.mustStage(data, "")
	ctx := context.Background()
	if _, err := p.setPkg("pgbackup", v, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	err := p.svc.Uninstall(ctx, digest, false, "person")
	refusal(t, err, 409, api.CodePluginInUse, "")
	if !strings.Contains(err.Error(), "shop") {
		t.Errorf("it names the environment: %v", err)
	}
	if _, err := p.svc.Set(ctx, "shop", "pgbackup", api.PluginSetRequest{Enabled: false}, "person"); err != nil {
		t.Fatal(err)
	}
	if err := p.svc.Uninstall(ctx, digest, false, "person"); err != nil {
		t.Fatal(err)
	}
	if got := storeFiles(t, p.pdir); len(got) != 0 {
		t.Errorf("store: %v", got)
	}
	if len(p.svc.ListPackages(ctx)) != 0 || p.reg.Get("pgbackup") != nil {
		t.Error("still offered")
	}
	// The same file again is staged again.
	if _, created, err := p.stage(data, digest, ""); err != nil || !created {
		t.Errorf("%v %v", err, created)
	}
	if err := p.svc.Uninstall(ctx, strings.Repeat("0", 64), false, "person"); err == nil {
		t.Error("an unknown digest")
	} else {
		refusal(t, err, 404, api.CodePackageUnknown, "")
	}
}

func TestAnInstalledPackageSurvivesARestartAndAModeOffParksIt(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	data, digest := makePackage(t, pkgManifest, goodRootfs())
	v := p.mustStage(data, "")
	ctx := context.Background()
	p.eng.setMachines(running("web"))
	if _, err := p.setPkg("pgbackup", v, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	p.wait("running", func() bool { v, _ := p.svc.View(ctx, "shop", "pgbackup"); return v.State == api.PluginRunning })
	// A daemon that starts again reads its index (no package is read) and adopts the running plugin.
	p.svc.Close()
	p.reg.Remove("pgbackup")
	p.open(func(o *plugin.Options) {
		o.Changes = p.log
		o.PackageDir = p.pdir
		o.HostArch = "amd64"
		o.ThirdParty = func() plugin.ThirdParty { return p.policy() }
		o.Program = func() ([]byte, error) { return []byte("program"), nil }
	})
	if g, err := p.svc.GetPackage(ctx, digest); err != nil || g.LocalName != "pgbackup" {
		t.Fatalf("%v %+v", err, g)
	}
	p.wait("running again", func() bool { v, _ := p.svc.View(ctx, "shop", "pgbackup"); return v.State == api.PluginRunning })
	// The mode turned off: the plugin is stopped and says why; turned on again, it runs again.
	p.setPolicy(plugin.ThirdParty{Mode: plugin.ThirdPartyOff})
	p.wait("parked", func() bool { v, _ := p.svc.View(ctx, "shop", "pgbackup"); return v.State == api.PluginError })
	if v, _ := p.svc.View(ctx, "shop", "pgbackup"); !strings.Contains(v.Reason, "plugins.third_party.mode") {
		t.Errorf("the reason: %q", v.Reason)
	}
	if _, err := p.svc.Set(ctx, "shop", "pgbackup", api.PluginSetRequest{Enabled: true, Accept: v.Manifest.Hash, Package: digest, Machines: &api.PluginMachines{All: true}}, "person"); err == nil {
		t.Error("turned on while the mode is off")
	} else {
		refusal(t, err, 403, api.CodeThirdPartyDisabled, "")
	}
	p.setPolicy(plugin.ThirdParty{})
	p.wait("running after on", func() bool { v, _ := p.svc.View(ctx, "shop", "pgbackup"); return v.State == api.PluginRunning })
}

// A name that a plugin of the daemon takes later does not give the person's record to it: the record is for the package, and the plugin of the
// daemon is off until a person turns it on under its own review.
func TestARecordIsNotAppliedToAPluginOfAnotherSource(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	data, _ := makePackage(t, pkgManifest, goodRootfs())
	v := p.mustStage(data, "")
	ctx := context.Background()
	if _, err := p.setPkg("pgbackup", v, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	p.svc.Close()
	p.reg.Remove("pgbackup")
	m := probe.Manifest()
	m.Name = "pgbackup"
	m.Endpoints = slices.DeleteFunc(m.Endpoints, func(e plugin.Endpoint) bool { return e.Name == "lines" })
	m.Permissions = slices.DeleteFunc(m.Permissions, func(s string) bool { return s == "serves-machines:lines" })
	if err := p.reg.Add(&plugin.Plugin{Manifest: m, Serve: probe.Serve, Program: func() ([]byte, string, error) { return []byte("img"), "abcdef0123456789", nil }}); err != nil {
		t.Fatal(err)
	}
	p.open(func(o *plugin.Options) {
		o.Changes = p.log
		o.PackageDir = p.pdir
		o.HostArch = "amd64"
		o.ThirdParty = func() plugin.ThirdParty { return p.policy() }
	})
	time.Sleep(300 * time.Millisecond)
	got, err := p.svc.View(ctx, "shop", "pgbackup")
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || got.State == api.PluginRunning || got.Source.Kind != api.PluginSourceBuiltin {
		t.Errorf("the record of a package was applied to a plugin of the daemon: %+v", got)
	}
}

func TestThePolicyAndTheLimitsOfTheTable(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{MaxPerEnvironment: 1, MaxVolumeMiB: 2})
	a, _ := makePackage(t, pkgManifest, goodRootfs())
	va := p.mustStage(a, "one")
	b, _ := makePackage(t, strings.Replace(pkgManifest, "version: 1.2.0", "version: 1.2.1", 1), goodRootfs())
	vb := p.mustStage(b, "two")
	if _, err := p.setPkg("one", va, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	_, err := p.setPkg("two", vb, &api.PluginMachines{All: true})
	var fe *plugin.FieldError
	if !errors.As(err, &fe) || !strings.Contains(fe.Reason, "max_per_environment") {
		t.Errorf("the second plugin of an environment: %v", err)
	}
	big, _ := makePackage(t, strings.Replace(pkgManifest, "quota_bytes: 1048576", "quota_bytes: 3145728", 1), goodRootfs())
	_, _, err = p.stage(big, sum(big), "three")
	var r *plugin.Refusal
	if !errors.As(err, &r) || !strings.HasPrefix(r.Pointer, "/volumes/0/quota_bytes") {
		t.Errorf("a volume over the policy: %v", err)
	}
}
