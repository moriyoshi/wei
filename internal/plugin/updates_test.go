package plugin_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
)

// version makes the manifest of pgbackup at another version, with the changes in rep ("old", "new" pairs).
func version(v string, rep ...string) string {
	m := strings.Replace(pkgManifest, "version: 1.2.0", "version: "+v, 1)
	return strings.NewReplacer(rep...).Replace(m)
}

// A package whose name an installed package has is another version of it, and an environment keeps running the one it accepted.
func TestAnUpdateThatWidensWaitsAndTheOldOneKeepsRunning(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	ctx := context.Background()
	p.eng.setMachines(running("web"))
	old := p.mustStage(mustPack(t, version("1.2.0")), "")
	if _, err := p.setPkg("pgbackup", old, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	p.wait("running", func() bool { v, _ := p.svc.View(ctx, "shop", "pgbackup"); return v.State == api.PluginRunning })
	hashBefore := p.eng.made("shop", "pgbackup").Hash

	// 1.3.0 asks for a callback and a bigger disk: it widens.
	wide := version("1.3.0", "callbacks: []\npermissions: [volume:data, serves-machines:status]", "callbacks: [machines.list]\npermissions: [volume:data, callback:machines.list, serves-machines:status]",
		"quota_bytes: 1048576", "quota_bytes: 4194304")
	next := p.mustStage(mustPack(t, wide), "")
	if next.LocalName != "pgbackup" || next.Digest == old.Digest {
		t.Fatalf("another version of the plugin is its own package: %+v", next)
	}
	if got := len(p.svc.ListPackages(ctx)); got != 2 {
		t.Errorf("both packages are listed: %d", got)
	}
	v, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: next.Digest}, "person")
	if err != nil {
		t.Fatal(err)
	}
	if v.Source.Version != "1.2.0" || v.Update == nil || v.Update.Version != "1.3.0" || !v.Update.Widens || !v.NeedsReview || v.Enabled != true {
		t.Fatalf("staging shows the diff and runs nothing new: %+v", v)
	}
	if !slices.Contains(v.UnacceptedPermissions, "callback:machines.list") {
		t.Errorf("the permission it would get: %v", v.UnacceptedPermissions)
	}
	var cb, quota *api.PluginDiffLine
	for i, l := range v.Update.Diff {
		switch l.Field {
		case "/permissions/callback:machines.list":
			cb = &v.Update.Diff[i]
		case "/volumes/data/quota_bytes":
			quota = &v.Update.Diff[i]
		}
	}
	if cb == nil || !cb.Widens || cb.Change != api.PluginDiffAdded || quota == nil || !quota.Widens {
		t.Errorf("the diff says what widens: %+v", v.Update.Diff)
	}
	if v.Update.Diff[0].Widens != true {
		t.Errorf("what widens comes first: %+v", v.Update.Diff[0])
	}
	if h := p.eng.made("shop", "pgbackup").Hash; h != hashBefore {
		t.Errorf("the container was made again before anyone accepted: %s %s", hashBefore, h)
	}
	// The package list still says one plugin, from the old package, in the environment.
	if got, _ := p.svc.View(ctx, "shop", "pgbackup"); got.Source.Digest != old.Digest || got.State != api.PluginRunning {
		t.Errorf("%+v", got)
	}
	// A wrong acceptance is refused, naming the field.
	_, err = p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: next.Digest, Accept: strings.Repeat("a", 64)}, "person")
	var fe *plugin.FieldError
	if !errors.As(err, &fe) || fe.Pointer != "/accept" {
		t.Errorf("%v", err)
	}
	// Accepting the hash that was shown switches, and the data stays.
	got, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: next.Digest, Accept: v.Update.Hash}, "person")
	if err != nil {
		t.Fatal(err)
	}
	if got.Source.Version != "1.3.0" || got.Source.Digest != next.Digest || got.Update != nil || got.NeedsReview || got.Previous == nil || got.Previous.Version != "1.2.0" {
		t.Fatalf("%+v", got)
	}
	if len(p.vol.removed) != 0 {
		t.Errorf("an update removed a volume: %v", p.vol.removed)
	}
	p.wait("running again", func() bool {
		v, _ := p.svc.View(ctx, "shop", "pgbackup")
		return v.State == api.PluginRunning && p.eng.made("shop", "pgbackup").Package == next.Digest
	})
	logged := strings.Join(p.changes(), "\n")
	for _, want := range []string{"update-stage pgbackup person ok:", "update pgbackup person ok: from package " + old.Digest[:12] + " version 1.2.0 to " + next.Digest[:12] + " version 1.3.0", "widening:"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the change log has no %q:\n%s", want, logged)
		}
	}
	// The same package again is nothing.
	if _, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: next.Digest}, "person"); err != nil {
		t.Errorf("the same package: %v", err)
	}

	// Rollback: the first package, as it was accepted (no new acceptance), the data not touched; and nothing is left to roll back to.
	back, err := p.svc.Rollback(ctx, "shop", "pgbackup", "person")
	if err != nil {
		t.Fatal(err)
	}
	if back.Source.Version != "1.2.0" || back.Previous != nil || back.NeedsReview || len(p.vol.removed) != 0 {
		t.Errorf("%+v", back)
	}
	_, err = p.svc.Rollback(ctx, "shop", "pgbackup", "person")
	refusal(t, err, 409, api.CodeNoPrevious, "")
	p.wait("the old package's container", func() bool { return p.eng.made("shop", "pgbackup").Package == old.Digest })
}

func mustPack(t *testing.T, m string) []byte {
	t.Helper()
	b, _ := makePackage(t, m, goodRootfs())
	return b
}

// An update that asks for nothing more is applied by a person with no review of what it gives; a downgrade and another publisher are refused naming the field, and each has its override.
func TestANarrowingUpdateAndTheRefusalsOfDowngradeAndAnotherPublisher(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	ctx := context.Background()
	p.eng.setMachines(running("web"))
	old := p.mustStage(mustPack(t, version("1.2.0")), "")
	if _, err := p.setPkg("pgbackup", old, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	update := func(m string, req api.PluginUpdateRequest) (api.Plugin, error) {
		pk := p.mustStage(mustPack(t, m), "")
		req.Package = pk.Digest
		st, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: pk.Digest}, "person")
		if err != nil {
			t.Fatal(err)
		}
		req.Accept = st.Update.Hash
		return p.svc.Update(ctx, "shop", "pgbackup", req, "person")
	}
	// A lower version.
	_, err := update(version("1.1.0"), api.PluginUpdateRequest{})
	refusal(t, err, 409, api.CodeVersionLower, "/version")
	if v, _ := p.svc.View(ctx, "shop", "pgbackup"); v.Source.Version != "1.2.0" || v.Update == nil || len(v.Update.Blocked) != 1 || v.Update.Blocked[0].Override != "allow_downgrade" {
		t.Errorf("the staged update says what is refused: %+v", v.Update)
	}
	// Another publisher (its claim): the same, with its own override; a downgrade override does not do for it.
	other := strings.Replace(version("1.4.0"), "Acme Ltd", "Someone Else", 1)
	_, err = update(other, api.PluginUpdateRequest{AllowDowngrade: true})
	refusal(t, err, 409, api.CodePublisherChanged, "/publisher/name")
	got, err := update(other, api.PluginUpdateRequest{AllowPublisherChange: true})
	if err != nil || got.Source.Version != "1.4.0" || got.Source.Publisher != "Someone Else" {
		t.Fatalf("%+v %v", got, err)
	}
	// The downgrade, meant: back to Acme at 1.1.0 needs both words.
	_, err = update(version("1.1.0"), api.PluginUpdateRequest{AllowDowngrade: true})
	refusal(t, err, 409, api.CodePublisherChanged, "/publisher/name")
	got, err = update(version("1.1.0"), api.PluginUpdateRequest{AllowDowngrade: true, AllowPublisherChange: true})
	if err != nil || got.Source.Version != "1.1.0" {
		t.Fatalf("%+v %v", got, err)
	}
	// A narrowing update (it gives up the serving of machines' health and some memory) widens nothing, and says so.
	small := version("1.5.0", "memory_mib: 64", "memory_mib: 32")
	pk := p.mustStage(mustPack(t, small), "")
	st, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: pk.Digest}, "person")
	if err != nil || st.Update.Widens || st.NeedsReview || st.Update.Elevated || len(st.Update.Blocked) != 0 {
		t.Fatalf("%+v %v", st.Update, err)
	}
	if got, err = p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: pk.Digest, Accept: st.Update.Hash}, "person"); err != nil || got.Source.Version != "1.5.0" {
		t.Fatalf("%+v %v", got, err)
	}
	// Refusals are in the log, with their reason.
	if logged := strings.Join(p.changes(), "\n"); !strings.Contains(logged, "refuse pgbackup person failed:") {
		t.Errorf("no refusal in the log:\n%s", logged)
	}
	// Another plugin's package, and a package that is not stored, are refused naming the field.
	_, err = p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: strings.Repeat("c", 64)}, "person")
	refusal(t, err, 404, api.CodePackageUnknown, "/package")
}

// Uninstalling a package an environment keeps beside the one it runs (a staged update, the one to roll back to) lets go of it; the package it runs is in use.
func TestUninstallingAVersionTheEnvironmentOnlyKeepsBesideTheRunningOne(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	ctx := context.Background()
	p.eng.setMachines(running("web"))
	a := p.mustStage(mustPack(t, version("1.2.0")), "")
	if _, err := p.setPkg("pgbackup", a, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	b := p.mustStage(mustPack(t, version("1.3.0")), "")
	if _, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: b.Digest}, "person"); err != nil {
		t.Fatal(err)
	}
	refusal(t, p.svc.Uninstall(ctx, a.Digest, false, "person"), 409, api.CodePluginInUse, "")
	if err := p.svc.Uninstall(ctx, b.Digest, false, "person"); err != nil {
		t.Fatal(err)
	}
	if v, _ := p.svc.View(ctx, "shop", "pgbackup"); v.Update != nil || v.Source.Digest != a.Digest {
		t.Errorf("%+v", v)
	}
	if got := len(p.svc.ListPackages(ctx)); got != 1 {
		t.Errorf("%d packages", got)
	}
	if err := p.svc.Uninstall(ctx, b.Digest, false, "person"); err == nil {
		t.Error("twice")
	}
	// Discarding.
	c := p.mustStage(mustPack(t, version("1.4.0")), "")
	if _, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: c.Digest}, "person"); err != nil {
		t.Fatal(err)
	}
	if v, err := p.svc.DiscardUpdate(ctx, "shop", "pgbackup", "person"); err != nil || v.Update != nil {
		t.Fatalf("%+v %v", v, err)
	}
	_, err := p.svc.DiscardUpdate(ctx, "shop", "pgbackup", "person")
	refusal(t, err, 409, api.CodeNoUpdate, "")
}

const settingsDecl = `settings:
  - {name: workers, title: Workers, type: int, default: 4, min: 1, max: 16}
  - {name: banner, type: string, default: hello, max_length: 8}
  - {name: mode, type: enum, default: fast, values: [fast, safe]}
`

// Settings are checked against what the manifest declares, naming /config/<name>; the plugin is started again with the values, and an update drops what it no longer declares.
func TestSettingsAreCheckedAndGivenToThePlugin(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	ctx := context.Background()
	p.eng.setMachines(running("web"))
	a := p.mustStage(mustPack(t, version("1.2.0")+settingsDecl), "")
	if _, err := p.setPkg("pgbackup", a, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	p.wait("running", func() bool { v, _ := p.svc.View(ctx, "shop", "pgbackup"); return v.State == api.PluginRunning })
	if v, _ := p.svc.View(ctx, "shop", "pgbackup"); len(v.Manifest.Settings) != 3 || v.Manifest.Settings[0].Name != "workers" {
		t.Errorf("the settings are in the review: %+v", v.Manifest.Settings)
	}
	argv := strings.Join(p.eng.argvOf("shop", "pgbackup"), " ")
	if !strings.Contains(argv, "--setting workers=4") || !strings.Contains(argv, "--setting mode=fast") {
		t.Errorf("the defaults: %s", argv)
	}
	for what, c := range map[string]struct {
		cfg     map[string]string
		pointer string
	}{
		"over":      {map[string]string{"workers": "17"}, "/config/workers"},
		"under":     {map[string]string{"workers": "0"}, "/config/workers"},
		"text":      {map[string]string{"workers": "many"}, "/config/workers"},
		"long":      {map[string]string{"banner": "123456789"}, "/config/banner"},
		"choice":    {map[string]string{"mode": "slow"}, "/config/mode"},
		"undeclare": {map[string]string{"nope": "1"}, "/config/nope"},
	} {
		_, err := p.svc.SetSettings(ctx, "shop", "pgbackup", api.PluginSettingsRequest{Config: c.cfg}, "person")
		var fe *plugin.FieldError
		if !errors.As(err, &fe) || fe.Pointer != c.pointer {
			t.Errorf("%s: %v", what, err)
		}
	}
	v, err := p.svc.SetSettings(ctx, "shop", "pgbackup", api.PluginSettingsRequest{Config: map[string]string{"workers": "8", "mode": "safe"}}, "person")
	if err != nil || v.Config["workers"] != "8" {
		t.Fatalf("%+v %v", v, err)
	}
	p.wait("started again with the values", func() bool {
		v, _ := p.svc.View(ctx, "shop", "pgbackup")
		a := strings.Join(p.eng.argvOf("shop", "pgbackup"), " ")
		return v.State == api.PluginRunning && strings.Contains(a, "--setting workers=8") && strings.Contains(a, "--setting mode=safe") && strings.Contains(a, "--setting banner=hello")
	})
	// A built-in plugin has none to set; the daemon says so naming /config.
	_, err = p.svc.SetSettings(ctx, "shop", "probe", api.PluginSettingsRequest{Config: map[string]string{"x": "1"}}, "person")
	if err == nil {
		t.Error("a plugin that is off, or built in, took settings")
	}
	// An update that declares workers differently (1 to 4): the value 8 no longer fits, and is dropped (the default applies); mode is kept.
	b := p.mustStage(mustPack(t, version("1.3.0")+strings.Replace(settingsDecl, "min: 1, max: 16", "min: 1, max: 4", 1)), "")
	st, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: b.Digest}, "person")
	if err != nil {
		t.Fatal(err)
	}
	// The staged update says before it is accepted which settings it would drop: their names, never the values.
	if !slices.Equal(st.Update.DroppedSettings, []string{"workers"}) {
		t.Errorf("dropped_settings: %v", st.Update.DroppedSettings)
	}
	if raw, _ := json.Marshal(st.Update); strings.Contains(string(raw), `"dropped_settings":["workers"]`) == false {
		t.Errorf("the wire shape: %s", raw)
	}
	got, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: b.Digest, Accept: st.Update.Hash}, "person")
	if err != nil || got.Config["mode"] != "safe" || got.Config["workers"] != "" {
		t.Fatalf("%+v %v", got, err)
	}
	if logged := strings.Join(p.changes(), "\n"); !strings.Contains(logged, "settings the new package does not take were dropped: workers") {
		t.Errorf("the drop is not in the log:\n%s", logged)
	}
}

// A Vagrantfile proposes a package by its digest and nothing else: it installs nothing, and a person who turns the plugin on with another file is refused.
func TestAVagrantfilePinsAPackageAndNeverInstallsOne(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	ctx := context.Background()
	p.eng.setMachines(running("web"))
	want := sum(mustPack(t, version("1.2.0")))
	p.svc.SyncSpec(ctx, "shop", &api.EnvironmentSpec{Plugins: []api.PluginRef{{Name: "pgbackup", SHA256: want, URL: "https://acme.example/pg.weiplugin"}}})
	// Nothing was installed or fetched; the proposal says the package is missing, and the plugin is listed so that a person can decline it.
	if len(p.svc.ListPackages(ctx)) != 0 {
		t.Fatal("a Vagrantfile installed a package")
	}
	ov := p.svc.Overview()
	if len(ov.Proposals) != 1 || ov.Proposals[0].Package == nil || ov.Proposals[0].Package.State != api.PluginPackageMissing || ov.Proposals[0].Package.SHA256 != want {
		t.Fatalf("%+v", ov.Proposals)
	}
	if v, err := p.svc.View(ctx, "shop", "pgbackup"); err != nil || v.Enabled || v.ProposalPackage == nil || v.ProposalPackage.State != api.PluginPackageMissing {
		t.Errorf("%+v %v", v, err)
	}
	// A package of that name that is not the pinned one is staged (a person gave it a file), and turning it on is refused naming /package, with both digests.
	other := p.mustStage(mustPack(t, version("1.9.0")), "")
	_, err := p.setPkg("pgbackup", other, &api.PluginMachines{All: true})
	refusal(t, err, 400, api.CodeDigestMismatch, "/package")
	if !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), other.Digest) {
		t.Errorf("the refusal names both digests: %v", err)
	}
	if v, _ := p.svc.View(ctx, "shop", "pgbackup"); v.Enabled {
		t.Error("it was turned on")
	}
	// The pinned file arrives (a person installs it): the proposal is ready, and turning it on works.
	ok := p.mustStage(mustPack(t, version("1.2.0")), "")
	if ok.Digest != want {
		t.Fatalf("%s %s", ok.Digest, want)
	}
	if ov := p.svc.Overview(); len(ov.Proposals) != 1 || ov.Proposals[0].Package.State != api.PluginPackageReady {
		t.Errorf("%+v", ov.Proposals)
	}
	if _, err := p.setPkg("pgbackup", ok, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	if ov := p.svc.Overview(); len(ov.Proposals) != 0 {
		t.Errorf("a proposal that is satisfied stays: %+v", ov.Proposals)
	}
	// The Vagrantfile now pins another digest: the plugin is on from the other build, and nothing changes until a person says so.
	newer := sum(mustPack(t, version("1.3.0")))
	p.svc.SyncSpec(ctx, "shop", &api.EnvironmentSpec{Plugins: []api.PluginRef{{Name: "pgbackup", SHA256: newer}}})
	v, _ := p.svc.View(ctx, "shop", "pgbackup")
	if v.ProposalPackage == nil || v.ProposalPackage.State != api.PluginPackageOtherBuild || v.Source.Digest != ok.Digest || !v.Enabled {
		t.Fatalf("%+v", v)
	}
	if _, err := p.svc.Decline(ctx, "shop", "pgbackup", "person"); err != nil {
		t.Errorf("declining a build the Vagrantfile pins: %v", err)
	}
	if v, _ := p.svc.View(ctx, "shop", "pgbackup"); v.ProposalPackage != nil || !v.Enabled || v.Source.Digest != ok.Digest {
		t.Errorf("%+v", v)
	}
	// Written again with another digest, it is a new proposal.
	p.svc.SyncSpec(ctx, "shop", &api.EnvironmentSpec{Plugins: []api.PluginRef{{Name: "pgbackup", SHA256: strings.Repeat("e", 64)}}})
	if v, _ := p.svc.View(ctx, "shop", "pgbackup"); v.ProposalPackage == nil {
		t.Error("a declined pin comes back with another digest")
	}
}

// Which entries of the Vagrantfile may be proposed: a built-in by its name, a third party by name and digest; a third party's name alone, or a built-in with a digest, is refused naming the field.
func TestCheckProposalNamesTheField(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	d := strings.Repeat("a", 64)
	for what, c := range map[string]struct {
		ref     api.PluginRef
		pointer string
		bad     bool
	}{
		"a built-in":         {api.PluginRef{Name: "probe"}, "", false},
		"a package":          {api.PluginRef{Name: "pgbackup", SHA256: d}, "", false},
		"a built-in pinned":  {api.PluginRef{Name: "probe", SHA256: d}, "/sha256", true},
		"a reserved name":    {api.PluginRef{Name: "certs-cache", SHA256: d}, "/name", true},
		"unknown, no digest": {api.PluginRef{Name: "nothing"}, "", true},
	} {
		fe := p.svc.CheckProposal(c.ref)
		switch {
		case !c.bad && fe != nil:
			t.Errorf("%s: %+v", what, fe)
		case c.bad && (fe == nil || fe.Pointer != c.pointer):
			t.Errorf("%s: %+v", what, fe)
		}
	}
	off := newPkgRig(t, plugin.ThirdParty{Mode: plugin.ThirdPartyOff})
	if fe := off.svc.CheckProposal(api.PluginRef{Name: "pgbackup", SHA256: d}); fe == nil || fe.Code != api.CodeThirdPartyDisabled {
		t.Errorf("%+v", fe)
	}
}

// A staged update, the package an environment runs and the one it can go back to are kept in the record: a daemon that starts again has them all, and runs the package that was
// accepted, not the newest one it reads from the store.
func TestVersionsAndAStagedUpdateSurviveARestart(t *testing.T) {
	p := newPkgRig(t, plugin.ThirdParty{})
	ctx := context.Background()
	p.eng.setMachines(running("web"))
	a := p.mustStage(mustPack(t, version("1.2.0")), "")
	if _, err := p.setPkg("pgbackup", a, &api.PluginMachines{All: true}); err != nil {
		t.Fatal(err)
	}
	b := p.mustStage(mustPack(t, version("1.3.0")), "")
	st, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: b.Digest}, "person")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: b.Digest, Accept: st.Update.Hash}, "person"); err != nil {
		t.Fatal(err)
	}
	c := p.mustStage(mustPack(t, version("1.4.0")), "")
	if _, err := p.svc.Update(ctx, "shop", "pgbackup", api.PluginUpdateRequest{Package: c.Digest}, "person"); err != nil {
		t.Fatal(err)
	}
	p.svc.Close()
	for _, d := range []string{a.Digest, b.Digest, c.Digest} {
		p.reg.RemovePackage(d)
	}
	p.open(func(o *plugin.Options) {
		o.Changes = p.log
		o.PackageDir = p.pdir
		o.HostArch = "amd64"
		o.ThirdParty = func() plugin.ThirdParty { return p.policy() }
		o.Program = func() ([]byte, error) { return []byte("program"), nil }
	})
	if got := len(p.svc.ListPackages(ctx)); got != 3 {
		t.Fatalf("%d packages after a restart", got)
	}
	v, err := p.svc.View(ctx, "shop", "pgbackup")
	if err != nil || v.Source.Digest != b.Digest || v.Update == nil || v.Update.Digest != c.Digest || v.Previous == nil || v.Previous.Digest != a.Digest {
		t.Fatalf("%+v %v", v, err)
	}
	p.wait("running the accepted package", func() bool {
		v, _ := p.svc.View(ctx, "shop", "pgbackup")
		return v.State == api.PluginRunning && p.eng.made("shop", "pgbackup").Package == b.Digest
	})
}
