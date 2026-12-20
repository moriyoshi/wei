package provision_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/volumes"
)

// volHost is an environment "shop" with one container, "web", that is running, for as long as the engine has the environment.
type volHost struct{ eng engine.Engine }

func (h volHost) Machines(ctx context.Context, env string) ([]volumes.MachineInfo, error) {
	if env != "shop" {
		return nil, volumes.ErrNoEnvironment
	}
	if h.eng != nil {
		if _, err := h.eng.GetEnvironment(ctx, env); err != nil {
			return nil, volumes.ErrNoEnvironment
		}
	}
	return []volumes.MachineInfo{{Name: "web", Type: api.MachineContainer, Running: true}}, nil
}

func (h volHost) Apply(_ context.Context, env, machine string) ([]engine.VolumeAttach, error) {
	return nil, nil
}

func (h volHost) Support(context.Context, string, string) string { return "" }

func volumesEnv(t *testing.T, origin string) *env {
	t.Helper()
	e := newEnvAt(t, provision.Socket, origin, func(d *provision.Deps) {
		svc, err := volumes.New(volumes.Options{Storage: volumes.NewMemStorage(), Host: volHost{eng: d.Engine}})
		if err != nil {
			t.Fatal(err)
		}
		d.Volumes = svc
	})
	e.put("shop")
	return e
}

func TestVolumesThroughTheAPI(t *testing.T) {
	e := volumesEnv(t, "")
	base := "/environments/shop/volumes"
	r := e.do("POST", base, `{"name":"data","size_bytes":67108864,"members":[{"machine":"web","path":"/srv/data","access":"ro"}]}`)
	if r.status != 200 || r.meta()["name"] != "data" || r.meta()["source"] != "person" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("POST", base, `{"name":"data"}`); r.status != 409 {
		t.Errorf("the same name twice: %d %s", r.status, r.raw)
	}
	for _, c := range []struct{ body, field string }{
		{`{"name":"x","kind":"nonsense"}`, "/kind"},
		{`{"name":"x","kind":"config","size_bytes":2097152}`, "/size_bytes"},
		{`{"name":"x","files":[{"key":"a","content":"b"}]}`, "/files"},
		{`{"name":"x","members":[{"machine":"web","path":"/etc/x"}]}`, "/members/0/path"},
		{`{"name":"x","members":[{"machine":"web","access":"all"}]}`, "/members/0/access"},
		{`{"name":"x","size_bytes":10}`, "/size_bytes"},
		{`{"name":"x","colour":"red"}`, ""},
	} {
		r = e.do("POST", base, c.body)
		if r.status != 400 {
			t.Errorf("%s: %d %s", c.body, r.status, r.raw)
		} else if c.field != "" && !strings.Contains(string(r.raw), c.field) {
			t.Errorf("%s: the refusal does not name %s: %s", c.body, c.field, r.raw)
		}
	}
	// A machine that is not a member is refused.
	r = e.do("PUT", "/environments/shop/machines/web/volumes/other/mount", `{}`)
	if r.status != 404 {
		t.Errorf("a volume that is not there: %d %s", r.status, r.raw)
	}
	if r = e.do("POST", base, `{"name":"private"}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("PUT", "/environments/shop/machines/web/volumes/private/mount", `{}`)
	if r.status != 403 || r.meta()["code"] != api.CodeVolumeNotMember {
		t.Errorf("a machine that is not a member: %d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/shop/machines/web/volumes", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", base+"/data", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", base+"/data", nil); r.status != 404 {
		t.Errorf("after delete: %d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/nope/volumes", nil); r.status != 404 {
		t.Errorf("an environment that is not there: %d %s", r.status, r.raw)
	}
}

// A key in the path is unescaped once: a name with spaces and Japanese letters round-trips, an encoded slash is refused (not turned into a
// path), and a name that holds a percent sign is a name.
func TestVolumeFileKeysInThePath(t *testing.T) {
	e := volumesEnv(t, "")
	base := "/environments/shop/volumes"
	if r := e.do("POST", base, `{"name":"cfg","kind":"config"}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	files := base + "/cfg/files/"
	keyOf := func(r reply) []string {
		var out []string
		for _, f := range r.meta()["files"].([]any) {
			out = append(out, f.(map[string]any)["key"].(string))
		}
		return out
	}
	// "レコーディング (2).m4a" as a browser or the client escapes it.
	jp := "%E3%83%AC%E3%82%B3%E3%83%BC%E3%83%87%E3%82%A3%E3%83%B3%E3%82%B0%20%282%29.m4a"
	if r := e.do("PUT", files+jp, `{"content":"one"}`); r.status != 200 {
		t.Fatalf("PUT: %d %s", r.status, r.raw)
	}
	// The same name typed decomposed (e + combining acute) is the NFC file; a name that holds a percent sign is its own file.
	if r := e.do("PUT", files+"e%CC%81cole%20100%25", `{"content":"two"}`); r.status != 200 {
		t.Fatalf("PUT NFD: %d %s", r.status, r.raw)
	}
	if r := e.do("PUT", files+"%252F", `{"content":"three"}`); r.status != 200 {
		t.Fatalf("PUT %%252F: %d %s", r.status, r.raw)
	}
	r := e.do("GET", base+"/cfg/files", nil)
	got := strings.Join(keyOf(r), "|")
	if want := "%2F|\u00e9cole 100%|レコーディング (2).m4a"; got != want {
		t.Fatalf("the files are %q, want %q", got, want)
	}
	// A volume view and a change by PATCH carry the same names.
	if r = e.do("PATCH", base+"/cfg", `{"files":[{"key":"e\u0301cole 100%","content":"three"}]}`); r.status != 200 {
		t.Fatalf("PATCH NFD: %d %s", r.status, r.raw)
	}
	r = e.do("GET", base+"/cfg/files", nil)
	if len(keyOf(r)) != 3 {
		t.Fatalf("the NFD name made a second file: %v", keyOf(r))
	}
	for name, path := range map[string]string{
		"an encoded slash":        "a%2Fb",
		"an encoded backslash":    "a%5Cb",
		"an encoded dot dot":      "%2E%2E",
		"an encoded dot dot data": "..data",
		"an encoded NUL":          "a%00b",
		"an encoded newline":      "a%0Ab",
		"a bidi override":         "evil%E2%80%AEtxt",
		"a colon":                 "a%3Ab",
		"a device name":           "CON.txt",
		"a trailing space":        "a%20",
		"a name in another case":  "%C3%89COLE%20100%25",
	} {
		r := e.do("PUT", files+path, `{"content":"x"}`)
		if r.status != 400 || !strings.Contains(string(r.raw), "/key") {
			t.Errorf("%s: %d %s", name, r.status, r.raw)
		}
		if r := e.do("DELETE", files+path, nil); r.status != 400 && r.status != 404 {
			t.Errorf("%s: DELETE %d %s", name, r.status, r.raw)
		}
	}
	// A refusal says which part is wrong.
	r = e.do("PUT", files+"a%2Fb", `{"content":"x"}`)
	if !strings.Contains(string(r.raw), `contains \"/\"`) {
		t.Errorf("the refusal for a slash: %s", r.raw)
	}
	if got := keyOf(e.do("GET", base+"/cfg/files", nil)); len(got) != 3 {
		t.Errorf("a refused key was stored: %v", got)
	}
	if r = e.do("DELETE", files+jp, nil); r.status != 200 {
		t.Errorf("DELETE of the Japanese name: %d %s", r.status, r.raw)
	}
	if r = e.do("DELETE", files+jp, nil); r.status != 404 {
		t.Errorf("DELETE again: %d %s", r.status, r.raw)
	}
	// A name that differs from one the volume has in case only is a collision, in a body as in a path.
	if r = e.do("PATCH", base+"/cfg", `{"files":[{"key":"%2F","content":"x"},{"key":"\u00c9cole 100%","content":"x"}]}`); r.status != 400 || !strings.Contains(string(r.raw), "case") {
		t.Errorf("a collision in a PATCH: %d %s", r.status, r.raw)
	}
}

func TestVolumesAreNotChangedFromPlainHTTPAwayFromLoopback(t *testing.T) {
	e := volumesEnv(t, "http://box.example:8460")
	for _, c := range []struct{ method, path string }{
		{"POST", "/environments/shop/volumes"},
		{"DELETE", "/environments/shop/volumes/data"},
		{"POST", "/environments/shop/volumes/data/members"},
		{"PUT", "/environments/shop/machines/web/volumes/data/mount"},
		{"POST", "/environments/shop/volumes/data/snapshots"},
		{"POST", "/environments/shop/volumes/data/snapshots/s/restore"},
		{"DELETE", "/environments/shop/volumes/data/snapshots/s"},
	} {
		r := e.do(c.method, c.path, `{"name":"data","machine":"web"}`)
		if r.status != 403 || r.meta()["code"] != "insecure_origin" {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	// Reading is not refused.
	if r := e.do("GET", "/environments/shop/volumes", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

func TestVolumesOffAnswersAsOff(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	r := e.do("GET", "/environments/shop/volumes", nil)
	if r.status != 409 || r.meta()["code"] != api.CodeVolumesUnavailable {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

// A person answers a machine's request: the id is checked, the origin is checked as for every change of what machines have, and an
// answer to nothing is a 404.
func TestVolumeRequestsThroughTheAPI(t *testing.T) {
	e := volumesEnv(t, "")
	if r := e.do("GET", "/environments/shop/volume-requests", nil); r.status != 200 || string(r.raw) == "" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/nope/volume-requests", nil); r.status != 404 {
		t.Errorf("an environment that is not there: %d", r.status)
	}
	for _, c := range []struct {
		id, body string
		status   int
	}{
		{"vr_1", `{"decision":"allow"}`, 404}, // no such request
		{"vr_1", `{"decision":"maybe"}`, 400}, // not a decision
		{"vr_1", `{"decision":"allow","scope":"forever"}`, 400},
		{"vr_1", `{"decision":"allow","access":"x"}`, 400},
		{"vr_1", `{}`, 400},
		{"x1", `{"decision":"allow"}`, 404}, // not an id
	} {
		if r := e.do("POST", "/environments/shop/volume-requests/"+c.id, c.body); r.status != c.status {
			t.Errorf("%s %s: %d %s", c.id, c.body, r.status, r.raw)
		}
	}
}

// Over plain http from another computer nobody decides, and a request is no way to change a volume's members through another door.
func TestAVolumeRequestIsNotAnsweredOverPlainHTTP(t *testing.T) {
	e := volumesEnv(t, "http://192.0.2.7:8460")
	r := e.do("POST", "/environments/shop/volume-requests/vr_1", `{"decision":"allow"}`)
	if r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

// A spec whose volume would take the shared volumes over volumes.max_total_bytes is refused, naming the size.
func TestASpecOverTheCapIsRefusedNamingTheSize(t *testing.T) {
	e := newEnvAt(t, provision.Socket, "", func(d *provision.Deps) {
		svc, err := volumes.New(volumes.Options{Storage: volumes.NewMemStorage(), Host: volHost{}, MaxTotalBytes: 1 << 30})
		if err != nil {
			t.Fatal(err)
		}
		d.Volumes = svc
	})
	r := e.do("PUT", "/environments/shop", `{"machines":[{"name":"web","box":"b"}],"volumes":[{"name":"data","size_bytes":2147483648}]}`)
	if r.status != 400 || !strings.Contains(string(r.raw), "/volumes/0/size_bytes") || !strings.Contains(string(r.raw), "volumes.max_total_bytes") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r = e.do("PUT", "/environments/shop", `{"machines":[{"name":"web","box":"b"}],"volumes":[{"name":"data","size_bytes":1073741824}]}`)
	if r.status != 200 {
		t.Fatalf("a spec that fits: %d %s", r.status, r.raw)
	}
}

// DELETE of an environment that has volumes says what becomes of them, and nothing is removed until it does.
func TestRemovingAnEnvironmentAsksWhatBecomesOfItsVolumes(t *testing.T) {
	e := volumesEnv(t, "")
	if r := e.do("POST", "/environments/shop/volumes", `{"name":"data","size_bytes":67108864}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, q := range []string{"", "?volumes=", "?volumes=maybe", "?volumes=KEEP"} {
		r := e.do("DELETE", "/environments/shop"+q, nil)
		if r.status != 400 || !strings.Contains(string(r.raw), "/volumes") {
			t.Errorf("%q: %d %s", q, r.status, r.raw)
		}
		if q == "" && !strings.Contains(string(r.raw), "data") {
			t.Errorf("the refusal does not name the volumes: %s", r.raw)
		}
	}
	if r := e.do("GET", "/environments/shop", nil); r.status != 200 {
		t.Fatalf("a refused removal removed it: %d", r.status)
	}
	if r := e.do("DELETE", "/environments/shop?volumes=keep", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/shop", nil); r.status != 404 {
		t.Fatalf("still there: %d", r.status)
	}
	// Kept, they are listed and deleted while the environment is gone.
	r := e.do("GET", "/environments/shop/volumes", nil)
	if r.status != 200 || !strings.Contains(string(r.raw), `"data"`) {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/volumes", `{"name":"more"}`); r.status != 404 {
		t.Errorf("a volume made in a removed environment: %d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", "/environments/shop/volumes/data", nil); r.status != 200 {
		t.Errorf("%d %s", r.status, r.raw)
	}
}

func TestRemovingAnEnvironmentCanDeleteItsVolumesAndNeedsNoWordWithoutAny(t *testing.T) {
	e := volumesEnv(t, "")
	if r := e.do("DELETE", "/environments/shop", nil); r.status != 200 {
		t.Fatalf("an environment without volumes: %d %s", r.status, r.raw)
	}
	e = volumesEnv(t, "")
	e.do("POST", "/environments/shop/volumes", `{"name":"data","size_bytes":67108864}`)
	if r := e.do("DELETE", "/environments/shop?volumes=delete", nil); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/environments/shop/volumes", nil); r.status != 404 {
		t.Errorf("deleted volumes are still listed: %d %s", r.status, r.raw)
	}
}

// The data of a plugin is not the person's (the owner, 2026-12-27): removing the environment deletes it whatever is said, asks nothing about it,
// and refuses a request to keep it, naming /volumes. The person's own volumes are the ones the question is about.
func TestRemovingAnEnvironmentDeletesTheDataOfItsPluginsWhateverIsSaid(t *testing.T) {
	ctx := context.Background()
	with := func(t *testing.T, person bool) (*env, *volumes.Service) {
		t.Helper()
		var svc *volumes.Service
		e := newEnvAt(t, provision.Socket, "", func(d *provision.Deps) {
			var err error
			if svc, err = volumes.New(volumes.Options{Storage: volumes.NewMemStorage(), Host: volHost{eng: d.Engine}}); err != nil {
				t.Fatal(err)
			}
			d.Volumes = svc
		})
		e.put("shop")
		if _, _, err := svc.EnsurePluginVolume(ctx, "shop", "wei-plugin-certs", "certs", 8<<20); err != nil {
			t.Fatal(err)
		}
		if person {
			if r := e.do("POST", "/environments/shop/volumes", `{"name":"data","size_bytes":67108864}`); r.status != 200 {
				t.Fatalf("%d %s", r.status, r.raw)
			}
		}
		return e, svc
	}
	listed := func(e *env) map[string]bool {
		out := map[string]bool{}
		r := e.do("GET", "/environments/shop/volumes", nil)
		if r.status == 404 {
			return out
		}
		if r.status != 200 {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		var body struct {
			Metadata []struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(r.raw, &body); err != nil {
			t.Fatal(err)
		}
		for _, v := range body.Metadata {
			out[v.Name] = true
		}
		return out
	}

	t.Run("it alone is no question", func(t *testing.T) {
		e, _ := with(t, false)
		if r := e.do("DELETE", "/environments/shop", nil); r.status != 200 {
			t.Fatalf("the data of a plugin is not asked about: %d %s", r.status, r.raw)
		}
		if got := listed(e); len(got) != 0 {
			t.Errorf("the plugin's data stayed: %v", got)
		}
	})
	t.Run("it alone can not be kept", func(t *testing.T) {
		e, _ := with(t, false)
		r := e.do("DELETE", "/environments/shop?volumes=keep", nil)
		if r.status != 400 || !strings.Contains(string(r.raw), "/volumes") || !strings.Contains(string(r.raw), "certs") {
			t.Fatalf("keep names the field and the plugin: %d %s", r.status, r.raw)
		}
		if r := e.do("GET", "/environments/shop", nil); r.status != 200 || !listed(e)["wei-plugin-certs"] {
			t.Errorf("a refusal removed something: %d %v", r.status, listed(e))
		}
		if r := e.do("DELETE", "/environments/shop?volumes=delete", nil); r.status != 200 || len(listed(e)) != 0 {
			t.Errorf("delete: %d %v", r.status, listed(e))
		}
	})
	t.Run("next to the person's volume: asked about theirs, and the plugin's goes either way", func(t *testing.T) {
		e, _ := with(t, true)
		r := e.do("DELETE", "/environments/shop", nil)
		raw := string(r.raw)
		if r.status != 400 || !strings.Contains(raw, "/volumes") || !strings.Contains(raw, "data") || !strings.Contains(raw, "plugin certs") {
			t.Fatalf("the question names theirs and says what happens to the plugin's: %d %s", r.status, raw)
		}
		if strings.Contains(raw, "wei-plugin-certs") {
			t.Errorf("the plugin's volume is offered as a choice: %s", raw)
		}
		if r := e.do("DELETE", "/environments/shop?volumes=keep", nil); r.status != 200 {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		if got := listed(e); len(got) != 1 || !got["data"] {
			t.Errorf("kept: want the person's volume alone, have %v", got)
		}
	})
	t.Run("delete takes both", func(t *testing.T) {
		e, _ := with(t, true)
		if r := e.do("DELETE", "/environments/shop?volumes=delete", nil); r.status != 200 {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		if got := listed(e); len(got) != 0 {
			t.Errorf("left: %v", got)
		}
	})
}

func TestTheVolumesOverviewHasTheVolumesTheRequestsAndTheSettings(t *testing.T) {
	e := volumesEnv(t, "")
	e.do("POST", "/environments/shop/volumes", `{"name":"data","size_bytes":67108864}`)
	r := e.do("GET", "/volumes", nil)
	m := r.meta()
	if r.status != 200 || m["requests"] == nil || m["settings"] == nil || len(m["volumes"].([]any)) != 1 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	e.do("DELETE", "/environments/shop?volumes=keep", nil)
	r = e.do("GET", "/volumes", nil)
	vs := r.meta()["volumes"].([]any)
	if len(vs) != 1 || vs[0].(map[string]any)["kept"] != true {
		t.Fatalf("a kept volume is not marked: %s", r.raw)
	}
}

// Snapshots through the API: the routes, their answers and the codes (the contract in api/openapi.yaml).
func TestVolumeSnapshotsThroughTheAPI(t *testing.T) {
	e := volumesEnv(t, "")
	base := "/environments/shop/volumes"
	if r := e.do("POST", base, `{"name":"data","members":[{"machine":"web"}]}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", base, `{"name":"app","kind":"config","files":[{"key":"k","content":"v"}]}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", base, `{"name":"tok","kind":"secret","files":[{"key":"k","content":"v"}]}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("GET", base+"/data/snapshots", nil); r.status != 200 || strings.TrimSpace(string(r.raw)) == "" {
		t.Fatalf("an empty list: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", base+"/data/snapshots", `{"name":"bad name"}`); r.status != 400 || !strings.Contains(string(r.raw), "/name") {
		t.Errorf("a bad name: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", base+"/data/snapshots", `{"name":"clean","extra":1}`); r.status != 400 {
		t.Errorf("an unknown field: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", base+"/data/snapshots", `{"name":"clean"}`); r.status != 200 || !strings.Contains(string(r.raw), `"clean"`) {
		t.Fatalf("save: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", base+"/data/snapshots", `{"name":"clean"}`); r.status != 409 {
		t.Errorf("save twice: %d %s", r.status, r.raw)
	}
	// "web" runs: restoring a shared volume it has is refused, naming it.
	if r := e.do("POST", base+"/data/snapshots/clean/restore", nil); r.status != 409 || r.meta()["code"] != api.CodeVolumeRunning || !strings.Contains(string(r.raw), "web") {
		t.Errorf("restore under a running machine: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", base+"/app/snapshots", `{"name":"one"}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", base+"/app/snapshots/one/restore", nil); r.status != 200 {
		t.Errorf("restore of a config volume: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", base+"/app/snapshots/nosuch/restore", nil); r.status != 404 {
		t.Errorf("restore of nothing: %d %s", r.status, r.raw)
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", base + "/tok/snapshots", ""}, {"POST", base + "/tok/snapshots", `{"name":"x"}`},
		{"POST", base + "/tok/snapshots/x/restore", ""}, {"DELETE", base + "/tok/snapshots/x", ""},
	} {
		var body any
		if c.body != "" {
			body = c.body
		}
		if r := e.do(c.method, c.path, body); r.status != 409 || r.meta()["code"] != api.CodeVolumeNoSnapshots {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.status, r.raw)
		}
	}
	if r := e.do("DELETE", base+"/data/snapshots/clean", nil); r.status != 200 {
		t.Errorf("delete: %d %s", r.status, r.raw)
	}
	if r := e.do("DELETE", base+"/data/snapshots/clean", nil); r.status != 404 {
		t.Errorf("delete twice: %d %s", r.status, r.raw)
	}
}

// An export is the archive itself, not an envelope, with the name it is offered under; an import takes it back, streamed, under the name
// in the query; and what is refused is refused with the codes the API says.
func TestVolumeExportAndImportThroughTheAPI(t *testing.T) {
	e := volumesEnv(t, "")
	base := "/environments/shop/volumes"
	for _, body := range []string{`{"name":"data","size_bytes":16777216}`, `{"name":"app","kind":"config","files":[{"key":"k","content":"v"}]}`, `{"name":"tok","kind":"secret","files":[{"key":"k","content":"PLANTED"}]}`} {
		if r := e.do("POST", base, body); r.status != 200 {
			t.Fatalf("%d %s", r.status, r.raw)
		}
	}
	if r := e.do("POST", base+"/data/snapshots", `{"name":"one"}`); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	for _, name := range []string{"data", "app"} {
		r := e.do("GET", base+"/"+name+"/export", nil)
		if r.status != 200 || r.header.Get("Content-Type") != "application/gzip" || !strings.Contains(r.header.Get("Content-Disposition"), `wei-volume-shop-`+name+`.tar.gz`) || len(r.raw) < 20 || r.raw[0] != 0x1f {
			t.Fatalf("export %s: %d %v (%d bytes)", name, r.status, r.header, len(r.raw))
		}
		back := e.do("POST", "/environments/shop/volume-import?name="+name+"2", r.raw, "Content-Type", "application/gzip")
		if back.status != 200 || back.meta()["name"] != name+"2" || back.meta()["source"] != "person" {
			t.Fatalf("import %s: %d %s", name, back.status, back.raw)
		}
		if again := e.do("POST", "/environments/shop/volume-import?name="+name+"2", r.raw, "Content-Type", "application/gzip"); again.status != 409 {
			t.Errorf("import twice: %d %s", again.status, again.raw)
		}
	}
	if r := e.do("GET", base+"/data2/snapshots", nil); r.status != 200 || !strings.Contains(string(r.raw), `"one"`) {
		t.Errorf("the snapshot did not come with it: %d %s", r.status, r.raw)
	}
	// What can't be exported.
	if r := e.do("GET", base+"/tok/export", nil); r.status != 409 || r.meta()["code"] != api.CodeVolumeNoExport || strings.Contains(string(r.raw), "PLANTED") {
		t.Errorf("secret: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", base+"/nosuch/export", nil); r.status != 404 {
		t.Errorf("a volume that is not there: %d %s", r.status, r.raw)
	}
	// What can't be imported.
	hdr := []string{"Content-Type", "application/gzip"}
	if r := e.do("POST", "/environments/shop/volume-import", "not an archive", hdr...); r.status != 400 || !strings.Contains(string(r.raw), "/archive") {
		t.Errorf("not an archive: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/volume-import?name=bad%20name", "x", hdr...); r.status != 400 || !strings.Contains(string(r.raw), "/name") {
		t.Errorf("a bad name: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/shop/volume-import", `{"json":true}`); r.status != 415 {
		t.Errorf("JSON is not an archive: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/environments/nosuch/volume-import", "x", hdr...); r.status != 404 {
		t.Errorf("an environment that is not there: %d %s", r.status, r.raw)
	}
	// Methods.
	if r := e.do("POST", base+"/data/export", nil); r.status != 405 {
		t.Errorf("POST export: %d", r.status)
	}
}

func TestVolumeExportAndImportAreNotOfferedOverPlainHTTPAwayFromLoopback(t *testing.T) {
	e := volumesEnv(t, "http://other.example")
	if r := e.do("GET", "/environments/shop/volumes/data/export", nil); r.status == 200 {
		t.Errorf("export: %d", r.status)
	}
	if r := e.do("POST", "/environments/shop/volume-import", "x", "Content-Type", "application/gzip"); r.status == 200 {
		t.Errorf("import: %d", r.status)
	}
}

// The token that lets a browser download an export is made for the web UI listener, by a person, for a volume that can be exported:
// what could not be is refused here, in the page, and not as a download that fails.
func TestVolumeExportTokenIsAskedForOnTheWebListenerOnly(t *testing.T) {
	mk := func(kind provision.ListenerKind, origin string) *env {
		e := newEnvAt(t, kind, origin, func(d *provision.Deps) {
			svc, err := volumes.New(volumes.Options{Storage: volumes.NewMemStorage(), Host: volHost{eng: d.Engine}})
			if err != nil {
				t.Fatal(err)
			}
			d.Volumes = svc
		})
		e.put("shop")
		base := "/environments/shop/volumes"
		if strings.HasPrefix(origin, "http://") {
			return e // what is made here is refused too
		}
		for _, body := range []string{`{"name":"data","size_bytes":16777216}`, `{"name":"app","kind":"config","files":[{"key":"k","content":"v"}]}`, `{"name":"tok","kind":"secret","files":[{"key":"k","content":"v"}]}`} {
			if r := e.do("POST", base, body); r.status != 200 {
				t.Fatalf("%d %s", r.status, r.raw)
			}
		}
		return e
	}
	web := mk(provision.Web, "https://wei.example")
	base := "/environments/shop/volumes"
	for _, name := range []string{"data", "app"} {
		r := web.do("POST", base+"/"+name+"/:export-token", nil)
		if r.status != 200 || r.meta()["token"] != "export-shop-"+name+"-https://wei.example" || r.header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %v %s", name, r.status, r.header, r.raw)
		}
	}
	made := web.auth.exportTokens.Load()
	if r := web.do("POST", base+"/tok/:export-token", nil); r.status != 409 || r.meta()["code"] != api.CodeVolumeNoExport {
		t.Errorf("a secret volume has no export, so no token: %d %s", r.status, r.raw)
	}
	if r := web.do("POST", base+"/nosuch/:export-token", nil); r.status != 404 {
		t.Errorf("a volume that is not there: %d %s", r.status, r.raw)
	}
	if r := web.do("POST", "/environments/nosuch/volumes/data/:export-token", nil); r.status != 404 {
		t.Errorf("an environment that is not there: %d %s", r.status, r.raw)
	}
	if got := web.auth.exportTokens.Load(); got != made {
		t.Errorf("tokens were made for what can't be exported: %d, was %d", got, made)
	}
	if r := web.do("GET", base+"/data/:export-token", nil); r.status != 405 {
		t.Errorf("GET: %d", r.status)
	}
	// The socket has the client's own credentials and needs none.
	if r := mk(provision.Socket, "").do("POST", base+"/data/:export-token", nil); r.status != 403 || !strings.Contains(string(r.raw), "web UI listener") {
		t.Errorf("socket: %d %s", r.status, r.raw)
	}
	// What a person does at a page: not over plain http away from loopback, as export is not.
	if r := mk(provision.Web, "http://other.example").do("POST", base+"/data/:export-token", nil); r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin {
		t.Errorf("plain http: %d %s", r.status, r.raw)
	}
	// The export itself says it is not to be kept, and does not leak the page it was reached from.
	r := web.do("GET", base+"/app/export", nil)
	if r.status != 200 || r.header.Get("Cache-Control") != "no-store" || r.header.Get("Referrer-Policy") != "no-referrer" || !strings.HasPrefix(r.header.Get("Content-Disposition"), "attachment;") {
		t.Errorf("export headers: %d %v", r.status, r.header)
	}
}

// An import says its type from the list the API document names; what the bytes are is told from the bytes.
func TestVolumeImportTakesTheTypesTheDocumentNames(t *testing.T) {
	e := volumesEnv(t, "")
	for _, mt := range []string{"application/gzip", "application/x-tar", "application/x-xz", "application/zstd", "application/octet-stream"} {
		if r := e.do("POST", "/environments/shop/volume-import", "not an archive", "Content-Type", mt); r.status != 400 || !strings.Contains(string(r.raw), "/archive") {
			t.Errorf("%s: %d %s", mt, r.status, r.raw)
		}
	}
	for _, mt := range []string{"application/zip", "application/x-bzip2", "text/plain", "application/json"} {
		if r := e.do("POST", "/environments/shop/volume-import", "x", "Content-Type", mt); r.status != 415 {
			t.Errorf("%s: %d %s", mt, r.status, r.raw)
		}
	}
}
