package api

import (
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// What the daemon sends for plugins is what api/openapi.yaml says (as for introspection: see introspection_contract_test.go).
func TestPluginJSONMatchesTheContract(t *testing.T) {
	raw, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string                  `yaml:"required"`
				Properties map[string]map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	when := time.Unix(0, 0)
	limits := PluginLimits{MemoryMiB: 1, CPUs: 1, Processes: 1, VolumeBytes: 1, RootDiskMiB: 1}
	machines := PluginMachines{All: true, Names: []string{"a"}}
	review := PluginReview{Statements: []string{"s"}, NotAllowed: "n", DiskLimit: PluginDiskEnforced, DiskNote: "d", Elevated: true, Limits: limits, ServesMachine: true, DataNote: "x"}
	sig := PluginSignature{State: PluginSignatureTrusted, Fingerprint: "SHA256:x", KeyType: "ssh-ed25519", Name: "acme", Comment: "c"}
	source := PluginSource{Kind: PluginSourcePackage, Digest: "d", Version: "1", Publisher: "p", SignedBy: "k", Signature: &sig}
	ep := PluginEndpoint{Name: "status", Kind: PluginEndpointHTTP, Callers: []string{"machine"}, Methods: []string{"GET"}, Path: "/status", Listener: "socket",
		MaxRequestBytes: 1, MaxResponseBytes: 1, RatePerMinute: 1, Concurrent: 1, ZoneName: true, PortSetting: "port"}
	perm := PluginPermission{ID: "volume:data", Kind: PermissionVolume, Summary: "s", Class: PermissionStandard}
	query := PluginOTLPQuery{Store: "store", Forget: "forget"}
	sink := PluginOTLPSink{Logs: "ingest-logs", Traces: "ingest-traces", Metrics: "ingest-metrics", Headers: map[string]string{"X-Token": "t"}}
	counters := TelemetrySinkCounters{Plugin: "imbh", Machine: "web", Signal: TelemetrySignalLogs, Sent: 1, Retries: 1, Failed: 1, Dropped: 1, Expired: 1, Bytes: 1, Queued: 1, LastError: "e", LastAt: &when}
	man := PluginManifest{Hash: "h", Image: PluginImageDecl{Kind: PluginImageBox, Entry: "gossip-image", RecipeHash: "r", NeedsPrograms: []string{"git>=2.39"}}, Volumes: []PluginVolume{{Name: "data", Volume: "wei-plugin-certs", Path: "/data", QuotaBytes: 1}},
		VolumeTemplates: []PluginVolumeTemplate{{Name: "export", Per: PluginTemplateEnvironment, Select: "mount-transport", PluginPath: "/srv/e", PluginAccess: "rw", MachinePath: "/mnt/e", MachineAccess: "ro", QuotaBytes: 1}}, Endpoints: []PluginEndpoint{ep},
		Callbacks: []string{"machines.list"}, Egress: []string{}, Permissions: []PluginPermission{perm}, HealthEndpoint: "health", Needs: []string{}, MemoryMiB: 1, CPUs: 1, Limits: &limits, OTLPSink: &sink, OTLPQuery: &query, ReadsWhileStopped: true}
	lo, hi := int64(1), int64(9)
	setting := PluginSetting{Name: "mode", Title: "t", Description: "d", Type: PluginSettingInt, Default: "3", Min: &lo, Max: &hi, MaxLength: 5, Values: []string{"a"}}
	man.Settings = []PluginSetting{setting}
	skillFile := PluginSkillFile{Path: "SKILL.md", SizeBytes: 12}
	skill := PluginSkill{Name: "hand-off", Description: "d", Files: []PluginSkillFile{skillFile}}
	man.Skills = []PluginSkill{skill}
	skillFileText := PluginSkillFileText{Path: "SKILL.md", SizeBytes: 12, Content: "c"}
	skillText := PluginSkillText{Plugin: "gossip", Name: "hand-off", Description: "d", Files: []PluginSkillFileText{skillFileText}}
	line := PluginDiffLine{Field: "/permissions/x", Change: PluginDiffAdded, Summary: "s", Old: "o", New: "n", Widens: true, Elevated: true}
	block := PluginUpdateBlock{Code: CodeVersionLower, Pointer: "/version", Reason: "r", Override: "allow_downgrade"}
	update := PluginUpdate{Digest: "d", Version: "2", Publisher: "p", StagedAt: when, Hash: "h", Widens: true, Elevated: true, Diff: []PluginDiffLine{line}, Blocked: []PluginUpdateBlock{block}, Review: review, Settings: []PluginSetting{setting}, Signature: sig}
	pkgProp := PluginProposalPackage{SHA256: "s", URL: "https://x.example/p", State: PluginPackageReady}
	val := 3.0
	hc := PluginHealthCheck{Name: "root", State: PluginHealthOK, Detail: "d", Since: &when, Value: &val, Unit: "days"}
	hch := PluginHealthChange{At: when, Check: "root", From: PluginHealthOK, To: PluginHealthDegraded, Detail: "d"}
	health := PluginHealth{State: PluginHealthOK, CheckedAt: when, DurationMS: 1, Since: when, Stale: true, Probes: 1, Checks: []PluginHealthCheck{hc}, History: []PluginHealthChange{hch}}
	disk := PluginDisk{Watch: PluginDiskWatching, Note: "n", LimitBytes: 1, UsedBytes: 1, GuessBytes: 1, CountedAt: &when, CountMS: 1, Counts: 1, Entries: 1, Dirs: 1, Full: true,
		Incomplete: true, IncompleteWhy: "w", Watches: 1, NextCountAt: &when, Folders: []PluginDiskFolder{{Name: "root", UsedBytes: 1, LimitBytes: 1, Incomplete: true}},
		Over: &PluginDiskOver{Folder: "data", UsedBytes: 2, LimitBytes: 1, OverBytes: 1}}
	pl := Plugin{Name: "certs", Environment: "e", Title: "t", Description: "d", Enabled: true, State: PluginRunning, Reason: "r", Manifest: man,
		Links: []PluginLink{{Machine: "m", State: PluginLinkConnected, Reason: "r"}}, Counters: PluginCounters{Calls: 1, Refused: 1, Errors: 1}, Restarts: 1,
		Since: &when, Config: map[string]string{"a": "b"}, DataVolume: "wei-plugin-certs",
		AcceptedHash: "h", AcceptedPermissions: []string{"volume:data"}, NeedsReview: true, UnacceptedPermissions: []string{"callback:machines.list"}, Health: &health, Image: &PluginImageState{State: PluginImageReview, Detail: "d", Fingerprint: "f", AcceptedFingerprint: "g"}, Proposal: PluginProposalPending,
		Source: source, Machines: &machines, Review: &review, DiskLimit: PluginDiskNotEnforced, Disk: &disk,
		Update: &update, Previous: &PluginPrevious{Digest: "d", Version: "1", Publisher: "p"}, ProposalPackage: &pkgProp, Sink: []TelemetrySinkCounters{counters}}
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"PluginEndpoint", ep, PluginEndpoint{}},
		{"PluginVolume", man.Volumes[0], PluginVolume{}},
		{"PluginVolumeTemplate", man.VolumeTemplates[0], PluginVolumeTemplate{}},
		{"PluginImageDecl", man.Image, PluginImageDecl{}},
		{"PluginImageState", *pl.Image, PluginImageState{}},
		{"PluginManifest", man, PluginManifest{}},
		{"PluginSkill", skill, PluginSkill{}},
		{"PluginSkillFile", skillFile, PluginSkillFile{}},
		{"PluginSkillText", skillText, PluginSkillText{}},
		{"PluginSkillFileText", skillFileText, PluginSkillFileText{}},
		{"PluginPermission", perm, PluginPermission{}},
		{"PluginOTLPSink", sink, PluginOTLPSink{}},
		{"PluginOTLPQuery", query, PluginOTLPQuery{}},
		{"TelemetrySinkCounters", counters, TelemetrySinkCounters{}},
		{"PluginHealthCheck", hc, PluginHealthCheck{}},
		{"PluginHealthChange", hch, PluginHealthChange{}},
		{"PluginHealth", health, PluginHealth{}},
		{"PluginProposal", PluginProposal{Environment: "e", Plugin: "certs", Title: "t", Package: &pkgProp}, PluginProposal{}},
		{"PluginProposalPackage", pkgProp, PluginProposalPackage{}},
		{"PluginSetting", setting, PluginSetting{}},
		{"PluginSettingsRequest", PluginSettingsRequest{Config: map[string]string{"a": "b"}}, PluginSettingsRequest{}},
		{"PluginDiffLine", line, PluginDiffLine{}},
		{"PluginUpdateBlock", block, PluginUpdateBlock{}},
		{"PluginUpdate", update, PluginUpdate{}},
		{"PluginPrevious", *pl.Previous, PluginPrevious{}},
		{"PluginUpdateRequest", PluginUpdateRequest{Package: "p", Accept: "h", AllowDowngrade: true, AllowPublisherChange: true, Machines: &machines}, PluginUpdateRequest{}},
		{"PluginLink", pl.Links[0], PluginLink{}},
		{"PluginCounters", pl.Counters, PluginCounters{}},
		{"PluginDisk", disk, PluginDisk{}},
		{"PluginDiskFolder", disk.Folders[0], PluginDiskFolder{}},
		{"PluginDiskOver", *disk.Over, PluginDiskOver{}},
		{"Plugin", pl, Plugin{}},
		{"PluginSetRequest", PluginSetRequest{Enabled: true, Accept: "h", AcceptImage: "f", Config: map[string]string{"a": "b"}, DeleteData: true, Package: "p", Machines: &machines}, PluginSetRequest{}},
		{"LaunchPlugin", LaunchPlugin{Name: "certs", Accept: "h", Package: "p", Machines: &machines}, LaunchPlugin{}},
		{"ShippedPlugin", ShippedPlugin{Name: "certs", Title: "t", Description: "d", Manifest: man, Source: source}, ShippedPlugin{}},
		{"PluginSource", source, PluginSource{}},
		{"PluginLimits", limits, PluginLimits{}},
		{"PluginMachines", machines, PluginMachines{}},
		{"PluginReview", review, PluginReview{}},
		{"PluginPackage", PluginPackage{Digest: "d", Size: 1, LocalName: "l", Name: "n", Version: "1", Publisher: "p", Title: "t", Description: "d", Readme: "r", Architecture: "amd64", StagedAt: when, Manifest: man, Review: review, EnabledIn: []string{"e"}, Signature: sig}, PluginPackage{}},
		{"PluginSignature", sig, PluginSignature{}},
		{"PluginTrustKey", PluginTrustKey{ID: "i", Name: "n", Fingerprint: "f", KeyType: "t", Comment: "c", Key: "k", AddedAt: when}, PluginTrustKey{}},
		{"PluginTrustRequest", PluginTrustRequest{Name: "n", Key: "k"}, PluginTrustRequest{}},
		{"PluginFetchRequest", PluginFetchRequest{URL: "https://x.example/p", SHA256: "s", As: "a"}, PluginFetchRequest{}},
		{"PluginPolicy", PluginPolicy{Mode: "any", Sources: []string{"file"}, MaxPerEnvironment: 1, MaxMemoryMiB: 1, MaxCPUs: 1, MaxVolumeMiB: 1, MaxPackageMiB: 1, MaxImageMiB: 1, MaxImageEntries: 1, RequireDiskQuota: true, DiskLimit: PluginDiskEnforced, Forbid: []string{"x"}, RequireSignature: true, URLAllow: []string{"https://x.example/**"}, Allow: []string{"sha256:x"}}, PluginPolicy{}},
		{"PluginCallRequest", PluginCallRequest{Method: "GET", Path: "/", Headers: map[string]string{"a": "b"}, Body: "b", BodyBase64: "Yg=="}, PluginCallRequest{}},
		{"PluginCallResult", PluginCallResult{Status: 200, Headers: map[string]string{}, Body: "b", BodyBase64: "Yg=="}, PluginCallResult{}},
		{"PluginEnvironment", PluginEnvironment{Environment: "e", Plugins: []Plugin{pl}}, PluginEnvironment{}},
		{"PluginsOverview", PluginsOverview{Environments: []PluginEnvironment{}, Proposals: []PluginProposal{}}, PluginsOverview{}},
	} {
		sch, ok := doc.Components.Schemas[c.schema]
		if !ok {
			t.Fatalf("the contract has no schema %s", c.schema)
		}
		keys := func(v any) []string {
			b, _ := json.Marshal(v)
			var m map[string]json.RawMessage
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			var ks []string
			for k := range m {
				ks = append(ks, k)
			}
			sort.Strings(ks)
			return ks
		}
		zero := keys(c.zero)
		for _, r := range sch.Required {
			if !slices.Contains(zero, r) {
				t.Errorf("%s: the contract requires %q but a zero value does not send it (omitempty?): sent %v", c.schema, r, zero)
			}
		}
		for _, k := range keys(c.full) {
			if _, ok := sch.Properties[k]; !ok {
				t.Errorf("%s: %q is sent but the contract does not describe it", c.schema, k)
			}
		}
		for p := range sch.Properties {
			if !slices.Contains(keys(c.full), p) {
				t.Errorf("%s: the contract describes %q but a full value never sends it", c.schema, p)
			}
		}
	}
}

func TestPluginRequestsAreCheckedAndNameTheField(t *testing.T) {
	for _, c := range []struct {
		what    string
		errs    FieldErrors
		pointer string
	}{
		{"delete_data while enabling", PluginSetRequest{Enabled: true, DeleteData: true}.Validate(), "/delete_data"},
		{"accept while disabling", PluginSetRequest{Accept: "x"}.Validate(), "/accept"},
		{"an empty setting name", PluginSetRequest{Enabled: true, Config: map[string]string{"": "v"}}.Validate(), "/config/"},
		{"a method that does not exist", PluginCallRequest{Method: "TRACE", Path: "/"}.Validate(), "/method"},
		{"a path without a slash", PluginCallRequest{Method: "GET", Path: "status"}.Validate(), "/path"},
		{"a Wei- header", PluginCallRequest{Method: "GET", Path: "/", Headers: map[string]string{"wei-Caller": "machine"}}.Validate(), "/headers/wei-Caller"},
		{"a header with a newline", PluginCallRequest{Method: "GET", Path: "/", Headers: map[string]string{"X-A": "a\nb"}}.Validate(), "/headers/X-A"},
		{"two bodies", PluginCallRequest{Method: "POST", Path: "/", Body: "a", BodyBase64: "YQ=="}.Validate(), "/body_base64"},
		{"a plugin named with a capital", func() FieldErrors {
			var c collector
			(&EnvironmentSpec{Plugins: PluginRefs("Certs")}).validatePlugins(&c)
			return c.errs
		}(), "/plugins/0"},
		{"a plugin listed twice", func() FieldErrors {
			var c collector
			(&EnvironmentSpec{Plugins: PluginRefs("certs", "certs")}).validatePlugins(&c)
			return c.errs
		}(), "/plugins/1"},
		{"machines with all and names", PluginSetRequest{Enabled: true, Machines: &PluginMachines{All: true, Names: []string{"a"}}}.Validate(), "/machines/names"},
		{"machines that say nothing", PluginSetRequest{Enabled: true, Machines: &PluginMachines{}}.Validate(), "/machines"},
		{"a machine that is not a name", PluginSetRequest{Enabled: true, Machines: &PluginMachines{Names: []string{"a b"}}}.Validate(), "/machines/names/0"},
		{"machines while disabling", PluginSetRequest{Machines: &PluginMachines{All: true}}.Validate(), "/machines"},
		{"a package that is not a digest", PluginSetRequest{Enabled: true, Package: "abc"}.Validate(), "/package"},
		{"a body too large", PluginCallRequest{Method: "POST", Path: "/", Body: strings.Repeat("a", MaxPluginCallBody+1)}.Validate(), "/body"},
	} {
		if len(c.errs) == 0 || c.errs[0].Pointer != c.pointer {
			t.Errorf("%s: want the field %s, got %v", c.what, c.pointer, c.errs)
		}
	}
	if errs := (PluginSetRequest{Enabled: true, Accept: "h"}).Validate(); len(errs) != 0 {
		t.Errorf("a plain enable is refused: %v", errs)
	}
	if errs := (PluginCallRequest{Method: "GET", Path: "/status"}).Validate(); len(errs) != 0 {
		t.Errorf("a plain call is refused: %v", errs)
	}
}

// A setting's value is held to its type and bounds, naming the reason; a plugin reference reads as a name or an object and nothing else.
func TestPluginSettingsAndReferences(t *testing.T) {
	lo, hi := int64(1), int64(10)
	for _, c := range []struct {
		s    PluginSetting
		v    string
		fail bool
	}{
		{PluginSetting{Type: PluginSettingInt, Min: &lo, Max: &hi}, "5", false},
		{PluginSetting{Type: PluginSettingInt, Min: &lo, Max: &hi}, "0", true},
		{PluginSetting{Type: PluginSettingInt, Min: &lo, Max: &hi}, "11", true},
		{PluginSetting{Type: PluginSettingInt, Min: &lo, Max: &hi}, "5.0", true},
		{PluginSetting{Type: PluginSettingInt, Min: &lo, Max: &hi}, "05", true},
		{PluginSetting{Type: PluginSettingInt, Min: &lo, Max: &hi}, "", true},
		{PluginSetting{Type: PluginSettingBool}, "true", false},
		{PluginSetting{Type: PluginSettingBool}, "yes", true},
		{PluginSetting{Type: PluginSettingEnum, Values: []string{"a", "b"}}, "b", false},
		{PluginSetting{Type: PluginSettingEnum, Values: []string{"a", "b"}}, "c", true},
		{PluginSetting{Type: PluginSettingString, MaxLength: 3}, "abc", false},
		{PluginSetting{Type: PluginSettingString, MaxLength: 3}, "abcd", true},
		{PluginSetting{Type: PluginSettingString, MaxLength: 30}, "a\x1bb", true},
		{PluginSetting{Type: "float"}, "1", true},
	} {
		if why := c.s.CheckValue(c.v); (why != "") != c.fail {
			t.Errorf("%+v %q: %q", c.s, c.v, why)
		}
	}
	var refs []PluginRef
	if err := json.Unmarshal([]byte(`["certs", {"name":"pgbackup","sha256":"`+strings.Repeat("a", 64)+`","url":"https://x.example/p"}, {"name":"x","sha256":"`+strings.Repeat("a", 64)+`","path":"/etc"}]`), &refs); err != nil {
		t.Fatal(err)
	}
	if refs[0].Name != "certs" || refs[1].URL != "https://x.example/p" || len(refs[0].Validate("/plugins/0")) != 0 || len(refs[1].Validate("/plugins/1")) != 0 {
		t.Errorf("%+v", refs)
	}
	if errs := refs[2].Validate("/plugins/2"); len(errs) != 1 || errs[0].Pointer != "/plugins/2/path" {
		t.Errorf("an unknown field is not named: %v", errs)
	}
	b, _ := json.Marshal(refs[:2])
	if string(b) != `["certs",{"name":"pgbackup","sha256":"`+strings.Repeat("a", 64)+`","url":"https://x.example/p"}]` {
		t.Errorf("%s", b)
	}
	for what, ref := range map[string]PluginRef{
		"a short digest":     {Name: "x", SHA256: "abc"},
		"a capital digest":   {Name: "x", SHA256: strings.Repeat("A", 64)},
		"a url without one":  {Name: "x", URL: "https://x.example/p"},
		"an http url":        {Name: "x", SHA256: strings.Repeat("a", 64), URL: "http://x.example/p"},
		"a url with a login": {Name: "x", SHA256: strings.Repeat("a", 64), URL: "https://u:p@x.example/p"},
		"a bad name":         {Name: "X", SHA256: strings.Repeat("a", 64)},
	} {
		if errs := ref.Validate("/plugins/0"); len(errs) == 0 {
			t.Errorf("%s: not refused", what)
		}
	}
	if err := json.Unmarshal([]byte(`[3]`), &refs); err == nil {
		t.Errorf("a number is a plugin")
	}
	for what, c := range map[string]PluginUpdateRequest{"package": {Package: "x"}, "allow without accept": {Package: strings.Repeat("a", 64), AllowDowngrade: true}} {
		if len(c.Validate()) == 0 {
			t.Errorf("%s: not refused", what)
		}
	}
}
