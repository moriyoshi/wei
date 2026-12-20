package api

import (
	"encoding/json"
	"os"
	"slices"
	"sort"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// What the daemon sends for the volumes feature is what api/openapi.yaml says (as for egress: see egress_contract_test.go).
func TestVolumeJSONMatchesTheContract(t *testing.T) {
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
	member := VolumeMemberSpec{Machine: "m", Path: "/p", Access: VolumeRO, Mount: MountOnDemand, Owner: "app", Mode: "0440"}
	att := VolumeAttachment{Machine: "m", Path: "/p", Access: VolumeRW, State: AttachAttached, Reason: "r", Dynamic: true, Generation: 1}
	txt := "t"
	file := VolumeFile{Key: "k", SizeBytes: 1, Set: true, SHA256: "h", Content: &txt, ContentBase64: &txt}
	freq := VolumeFileRequest{Key: "k", Content: &txt, ContentBase64: &txt, Remove: true}
	vol := Volume{Name: "v", Environment: "e", Kind: VolumeShared, SizeBytes: 1, UsedBytes: 1, SizeEnforced: true, Source: "person", State: "ready", Reason: "r",
		CreatedAt: when, Members: []VolumeMember{{Machine: "m", Path: "/p", Access: VolumeRW, Mount: MountAuto, Owner: "o", Mode: "0444", Source: "person"}}, Attachments: []VolumeAttachment{att},
		Files: []VolumeFile{file}, Generation: 1, Kept: true, SnapshotCount: 1, SnapshotBytes: 1}
	ask := VolumeAsk{ID: "vr_1", Environment: "e", Machine: "m", Volume: "v", Kind: VolumeShared, Path: "/p", State: VolumeAskWaiting, Program: &VolumeAskProgram{Name: "n", PID: 1, User: "u"},
		Attempts: 1, CreatedAt: when, LastAt: when, ExpiresAt: when, DecidedBy: "socket", Scope: VolumeAskScopeOnce, Access: VolumeRO}
	mv := MachineVolume{Volume: "v", Kind: VolumeShared, Path: "/p", Access: VolumeRW, State: AttachAttached, Reason: "r", Dynamic: true, Generation: 1}
	for _, c := range []struct {
		schema string
		full   any
		zero   any
	}{
		{"VolumeMemberSpec", member, VolumeMemberSpec{}},
		{"VolumeSpec", VolumeSpec{Name: "v", Kind: VolumeShared, SizeBytes: 1, Members: []VolumeMemberSpec{member}, Files: []VolumeFileRequest{freq}}, VolumeSpec{}},
		{"VolumeRequest", VolumeRequest{Name: "v", Kind: VolumeShared, SizeBytes: 1, Members: []VolumeMemberSpec{member}, Files: []VolumeFileRequest{freq}}, VolumeRequest{}},
		{"VolumePatch", VolumePatch{SizeBytes: 1, Members: []VolumeMemberSpec{member}, Files: []VolumeFileRequest{freq}}, VolumePatch{}},
		{"VolumeFileRequest", freq, VolumeFileRequest{}},
		{"VolumeFileBody", VolumeFileBody{Content: &txt, ContentBase64: &txt}, VolumeFileBody{}},
		{"VolumeFile", file, VolumeFile{}},
		{"VolumeFiles", VolumeFiles{Volume: "v", Kind: VolumeConfig, Generation: 1, TotalBytes: 1, Files: []VolumeFile{file}}, VolumeFiles{Files: []VolumeFile{}}},
		{"VolumesOverview", VolumesOverview{Volumes: []Volume{vol}, Requests: []VolumeAsk{ask}, Settings: VolumeSettings{AskNonMembers: true, MaxTotalBytes: 1, TotalBytes: 1, SnapshotBytes: 1, SnapshotCount: 1}},
			VolumesOverview{Volumes: []Volume{}, Requests: []VolumeAsk{}}},
		{"VolumeSnapshotRequest", VolumeSnapshotRequest{Name: "s"}, VolumeSnapshotRequest{}},
		{"VolumeSnapshot", VolumeSnapshot{Name: "s", Volume: "v", Environment: "e", Kind: VolumeConfig, CreatedAt: when, Files: 1, SizeBytes: 1}, VolumeSnapshot{}},
		{"VolumeSettings", VolumeSettings{AskNonMembers: true, MaxTotalBytes: 1, TotalBytes: 1, SnapshotBytes: 1, SnapshotCount: 1}, VolumeSettings{}},
		{"VolumeAsk", ask, VolumeAsk{}},
		{"VolumeAskProgram", VolumeAskProgram{Name: "n", PID: 1, User: "u"}, VolumeAskProgram{}},
		{"VolumeAskDecision", VolumeAskDecision{Decision: VolumeAskAllow, Scope: VolumeAskScopeMember, Access: VolumeRW}, VolumeAskDecision{}},
		{"VolumeMountRequest", VolumeMountRequest{Path: "/p"}, VolumeMountRequest{}},
		{"VolumeMember", VolumeMember{Machine: "m", Path: "/p", Access: VolumeRW, Mount: MountAuto, Owner: "o", Mode: "0444", Source: "person"}, VolumeMember{}},
		{"VolumeAttachment", att, VolumeAttachment{}},
		{"Volume", vol, Volume{Members: []VolumeMember{}, Attachments: []VolumeAttachment{}}},
		{"MachineVolume", mv, MachineVolume{}},
		{"MachineVolumes", MachineVolumes{Environment: "e", Machine: "m", Volumes: []MachineVolume{mv}}, MachineVolumes{Volumes: []MachineVolume{}}},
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

func TestVolumePathChecks(t *testing.T) {
	for p, bad := range map[string]bool{
		"/mnt/volumes/data": false, "/srv/data": false, "/data": false, "/var/data": false, "/opt/x": false,
		"/": true, "/etc": true, "/etc/x": true, "/usr/local": true, "/var/lib/x": true, "/proc/1": true, "/root": true, "/run/x": true,
		"data": true, "/a/../etc": true, "/a/./b": true, "/a//b": true, "/a/": true, "": true, "/a\x00b": true, "/sys": true, "/dev/shm": true, "/boot/x": true,
		"/lib64": true, "/lib/modules": true, "/bin": true, "/sbin/x": true,
		// What a machine asks for is shown to a person: no control or invisible formatting characters (an escape sequence, a right-to-left override).
		"/srv/a\x1bb": true, "/srv/a\u202eb": true, "/srv/a\u200bb": true, "/srv/a\x7fb": true, "/srv/データ": false,
	} {
		if got := CheckVolumePath(p) != ""; got != bad {
			t.Errorf("CheckVolumePath(%q) refused = %v, want %v (%s)", p, got, bad, CheckVolumePath(p))
		}
	}
}

func TestVolumeSpecValidation(t *testing.T) {
	spec := func(body string) FieldErrors {
		_, errs := DecodeEnvironmentSpec([]byte(`{"machines":[{"name":"web","box":"b"},{"name":"db","box":"b"}],"volumes":`+body+`}`), SpecOptions{})
		return errs
	}
	if errs := spec(`[{"name":"data","size_bytes":2097152,"members":[{"machine":"web","path":"/srv/data"},{"machine":"db","access":"ro"},{"machine":"w*"}]}]`); len(errs) > 0 {
		t.Fatalf("a good spec was refused: %v", errs)
	}
	for body, ptr := range map[string]string{
		`[{"name":"d","kind":"secret","files":[{"key":"k","content":"v"}]}]`:                                              "/volumes/0/files",
		`[{"name":"d","kind":"config","files":[{"key":"db_password","content":"v"}]}]`:                                    "/volumes/0/files/0/key",
		`[{"name":"d","kind":"config","files":[{"key":"k","content":"v","remove":true}]}]`:                                "/volumes/0/files/0",
		`[{"name":"d","files":[{"key":"k","content":"v"}]}]`:                                                              "/volumes/0/files",
		`[{"name":"d","kind":"config","files":[{"key":"..data","content":"v"}]}]`:                                         "/volumes/0/files/0/key",
		`[{"name":"d","kind":"config","members":[{"machine":"web","path":"C:\\Windows\\x"}]}]`:                            "/volumes/0/members/0/path",
		`[{"name":"d","members":[{"machine":"web","owner":"app"}]}]`:                                                      "/volumes/0/members/0/owner",
		`[{"name":"d","members":[{"machine":"web","path":"/etc/x"}]}]`:                                                    "/volumes/0/members/0/path",
		`[{"name":"d","members":[{"machine":"nosuch"}]}]`:                                                                 "/volumes/0/members/0/machine",
		`[{"name":"d","members":[{"machine":"web"},{"machine":"WEB"}]}]`:                                                  "/volumes/0/members/1/machine",
		`[{"name":"d"},{"name":"d"}]`:                                                                                     "/volumes/1/name",
		`[{"name":"d","size_bytes":5}]`:                                                                                   "/volumes/0/size_bytes",
		`[{"name":"d","members":[{"machine":"web"}]},{"name":"e","members":[{"machine":"web"}]}]`:                         "",
		`[{"name":"d","members":[{"machine":"web","path":"/x"}]},{"name":"e","members":[{"machine":"web","path":"/x"}]}]`: "/volumes/1/members/0/path",
		`[{"name":"d","members":[{"machine":"web","access":"x"}]}]`:                                                       "/volumes/0/members/0/access",
	} {
		errs := spec(body)
		if ptr == "" {
			if len(errs) > 0 {
				t.Errorf("%s: refused: %v", body, errs)
			}
			continue
		}
		found := false
		for _, e := range errs {
			found = found || e.Pointer == ptr
		}
		if !found {
			t.Errorf("%s: want an error at %s, got %v", body, ptr, errs)
		}
	}
}

func TestMachinePatternMatch(t *testing.T) {
	for _, c := range []struct {
		p, n string
		want bool
	}{{"web", "web", true}, {"web", "WEB", true}, {"web-*", "web-1", true}, {"web-*", "web", false}, {"*", "x", true}, {"w?b", "web", true}, {"w?b", "wb", false}, {"*b*", "xxbyy", true}, {"a*b*c", "abxc", true}, {"a*b*c", "acb", false}} {
		if got := MachinePatternMatch(c.p, c.n); got != c.want {
			t.Errorf("match(%q, %q) = %v", c.p, c.n, got)
		}
	}
}

func TestWindowsVolumePathsAndVolumeFiles(t *testing.T) {
	for p, bad := range map[string]bool{
		`C:\ProgramData\app`: false, `D:\data\x`: false, `c:\a`: false,
		`C:\`: true, `C:\Windows`: true, `C:\windows\system32`: true, `C:\Program Files\x`: true, `C:\a\..\b`: true, `C:\a\\b`: true, `C:\a\`: true,
		`C:/a`: true, `C:\a:b`: true, `C:\ProgramData\wei-agent\x`: true,
	} {
		if got := CheckVolumePathFor(VolumeConfig, p) != ""; got != bad {
			t.Errorf("CheckVolumePathFor(config, %q) refused = %v, want %v (%s)", p, got, bad, CheckVolumePathFor(VolumeConfig, p))
		}
	}
	// A Windows machine can be a member of a shared volume (our agent mounts it at a Windows path), so every kind takes one.
	if why := CheckVolumePathFor(VolumeShared, `C:\ProgramData\app`); why != "" {
		t.Errorf("a shared volume refused a Windows path: %s", why)
	}
	if CheckVolumePathFor(VolumeShared, `C:\Windows\app`) == "" {
		t.Error("a shared volume took a system folder of Windows")
	}
	s := "x"
	b64 := "eHg="
	if _, rm, why := DecodeVolumeFile(VolumeFileRequest{Key: "k", Content: &s}); rm || why != "" {
		t.Errorf("content: %v %q", rm, why)
	}
	if d, _, why := DecodeVolumeFile(VolumeFileRequest{Key: "k", ContentBase64: &b64}); why != "" || string(d) != "xx" {
		t.Errorf("base64: %q %q", d, why)
	}
	if _, rm, why := DecodeVolumeFile(VolumeFileRequest{Key: "k", Remove: true}); !rm || why != "" {
		t.Errorf("remove: %v %q", rm, why)
	}
	for name, f := range map[string]VolumeFileRequest{
		"none": {Key: "k"}, "two": {Key: "k", Content: &s, Remove: true}, "bad base64": {Key: "k", ContentBase64: &s},
	} {
		if _, _, why := DecodeVolumeFile(f); why == "" {
			t.Errorf("%s: accepted", name)
		}
	}
	for k, secret := range map[string]bool{"app.yml": false, "nginx.conf": false, "db_password": true, "API-TOKEN": true, "tls.key": true, "ca.pem": false, "secrets.env": true} {
		if got := SecretLikeVolumeKey(k) != ""; got != secret {
			t.Errorf("SecretLikeVolumeKey(%q) = %v, want %v", k, got, secret)
		}
	}
	// A request body is checked as the API checks it: a config volume's files, with a removal refused on create.
	var req VolumeRequest
	errs := DecodeRequest([]byte(`{"name":"c","kind":"config","files":[{"key":"a.yml","content":"x: 1"},{"key":"a.yml","content":"y"},{"key":"gone","remove":true},{"key":"bad/name","content":"z"}]}`), &req)
	got := map[string]bool{}
	for _, e := range errs {
		got[e.Pointer] = true
	}
	for _, want := range []string{"/files/1/key", "/files/2/remove", "/files/3/key"} {
		if !got[want] {
			t.Errorf("no error at %s: %v", want, errs)
		}
	}
	var ok VolumeRequest
	if errs := DecodeRequest([]byte(`{"name":"c","kind":"secret","files":[{"key":"token","content":"v"},{"key":"bin","content_base64":"AAEC"}]}`), &ok); len(errs) > 0 {
		t.Errorf("a good secret request refused: %v", errs)
	}
	var shared VolumeRequest
	if errs := DecodeRequest([]byte(`{"name":"c","files":[{"key":"a","content":"x"}]}`), &shared); len(errs) == 0 || errs[0].Pointer != "/files" {
		t.Errorf("files for a shared volume: %v", errs)
	}
}
