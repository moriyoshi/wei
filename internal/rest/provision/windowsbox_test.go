package provision_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/isoinspect"
	"github.com/moriyoshi/wei/internal/isoinspect/isoinspecttest"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/uploadsession"
	"github.com/moriyoshi/wei/internal/winbox"
)

func winEnv(t *testing.T, kind provision.ListenerKind, mut ...func(*provision.Deps)) *env {
	return newEnv(t, kind, append([]func(*provision.Deps){func(d *provision.Deps) {
		d.Inspector = &isoinspect.Inspector{Run: isoinspecttest.Run}
	}}, mut...)...)
}

// patch sends a piece.
func (e *env) patch(id string, offset int, data []byte) reply {
	e.t.Helper()
	req, _ := http.NewRequest("PATCH", fmt.Sprintf("%s/wei/1.0/uploads/sessions/%s?offset=%d", e.srv.URL, id, offset), bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	r := reply{status: resp.StatusCode, header: resp.Header, raw: raw}
	r.body = map[string]any{}
	_ = json.Unmarshal(raw, &r.body)
	return r
}

// uploadPieces stores data through an upload session, in pieces of the given size.
func (e *env) uploadPieces(data []byte, piece int) string {
	e.t.Helper()
	r := e.do("POST", "/uploads/sessions", map[string]any{"size": len(data), "name": "x.iso"})
	if r.status != 200 {
		e.t.Fatalf("create session: %d %s", r.status, r.raw)
	}
	id := r.meta()["id"].(string)
	for off := 0; off < len(data); off += piece {
		end := min(off+piece, len(data))
		if r := e.patch(id, off, data[off:end]); r.status != 200 {
			e.t.Fatalf("piece at %d: %d %s", off, r.status, r.raw)
		}
	}
	r = e.do("POST", "/uploads/sessions/"+id+"/:finish", nil)
	if r.status != 200 {
		e.t.Fatalf("finish: %d %s", r.status, r.raw)
	}
	return r.meta()["id"].(string)
}

func fakeISO() []byte { return append([]byte(isoinspecttest.Magic), bytes.Repeat([]byte{0}, 5000)...) }

func TestUploadSessionAPI(t *testing.T) {
	e := winEnv(t, provision.Socket)
	data := bytes.Repeat([]byte("0123456789"), 1000)
	id := e.uploadPieces(data, 3000)
	if r := e.do("GET", "/uploads/"+id+"/windows", nil); r.status != 422 {
		t.Fatalf("not an ISO: %d %s", r.status, r.raw)
	}

	r := e.do("POST", "/uploads/sessions", map[string]any{"size": 100})
	sid := r.meta()["id"].(string)
	if r.meta()["piece_max"].(float64) != api.UploadPieceMax || r.meta()["received"].(float64) != 0 {
		t.Fatalf("%v", r.meta())
	}
	if r := e.patch(sid, 0, []byte("abcd")); r.status != 200 || r.meta()["received"].(float64) != 4 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	// Sent again; a gap; other bytes; past the end.
	if r := e.patch(sid, 0, []byte("abcd")); r.status != 200 || r.meta()["received"].(float64) != 4 {
		t.Fatalf("resend: %d %s", r.status, r.raw)
	}
	r = e.patch(sid, 10, []byte("zz"))
	if r.status != 409 || r.meta()["code"] != api.CodeUploadOffset || r.meta()["received"].(float64) != 4 {
		t.Fatalf("gap: %d %s", r.status, r.raw)
	}
	if r := e.patch(sid, 0, []byte("abXd")); r.status != 409 {
		t.Fatalf("differing: %d %s", r.status, r.raw)
	}
	if r := e.patch(sid, 4, bytes.Repeat([]byte("x"), 200)); r.status != 400 {
		t.Fatalf("past the end: %d %s", r.status, r.raw)
	}
	if r := e.do("GET", "/uploads/sessions/"+sid, nil); r.status != 200 || r.meta()["received"].(float64) != 4 {
		t.Fatalf("get: %d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/uploads/sessions/"+sid+"/:finish", nil); r.status != 409 {
		t.Fatalf("finish early: %d %s", r.status, r.raw)
	}
	if r := e.patch(sid, 4, nil); r.status != 400 {
		t.Fatalf("empty piece: %d", r.status)
	}
	if r := e.do("DELETE", "/uploads/sessions/"+sid, nil); r.status != 200 {
		t.Fatalf("delete: %d", r.status)
	}
	if r := e.do("GET", "/uploads/sessions/"+sid, nil); r.status != 404 {
		t.Fatalf("gone: %d", r.status)
	}
	for _, bad := range []string{"/uploads/sessions/xyz", "/uploads/sessions/XYZ/:finish"} {
		if r := e.do("GET", bad, nil); r.status != 400 && r.status != 405 {
			t.Errorf("%s: %d", bad, r.status)
		}
	}
	// Unknown fields and a wrong body are refused by name.
	if r := e.do("POST", "/uploads/sessions", map[string]any{"size": 5, "bogus": 1}); r.status != 400 || r.fields()[0]["pointer"] != "/bogus" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r := e.do("POST", "/uploads/sessions", map[string]any{"size": 0}); r.status != 400 {
		t.Fatalf("size 0: %d", r.status)
	}
	// A piece needs the right type, and a size and offset.
	req, _ := http.NewRequest("PATCH", e.srv.URL+"/wei/1.0/uploads/sessions/"+sid+"?offset=0", strings.NewReader("x"))
	req.Header.Set("Content-Type", "application/json")
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 415 {
		t.Fatalf("type: %d", resp.StatusCode)
	}
}

func TestUploadSessionBounds(t *testing.T) {
	var free uint64 = 10 << 20
	e := winEnv(t, provision.Socket, func(d *provision.Deps) {
		d.UploadSessions = uploadsession.New(uploadsession.Options{Store: d.Store, Margin: 1 << 20, MaxSessions: 2,
			FreeSpace: func(string) (uint64, error) { return free, nil }})
	})
	if r := e.do("POST", "/uploads/sessions", map[string]any{"size": 20 << 20}); r.status != 507 || r.meta()["code"] != api.CodeNoSpace {
		t.Fatalf("no space: %d %s", r.status, r.raw)
	}
	for range 2 {
		if r := e.do("POST", "/uploads/sessions", map[string]any{"size": 1 << 20}); r.status != 200 {
			t.Fatalf("%d %s", r.status, r.raw)
		}
	}
	if r := e.do("POST", "/uploads/sessions", map[string]any{"size": 1 << 20}); r.status != 429 || r.meta()["code"] != api.CodeUploadLimit {
		t.Fatalf("limit: %d %s", r.status, r.raw)
	}
}

func TestUploadSessionsBelongToTheirCaller(t *testing.T) {
	web := winEnv(t, provision.Web)
	r := web.do("POST", "/uploads/sessions", map[string]any{"size": 10})
	if r.status != 200 {
		t.Fatalf("%d", r.status)
	}
	// A handler of another kind with the same manager doesn't see it.
	other := winEnv(t, provision.Socket, func(d *provision.Deps) { d.UploadSessions = nil })
	if r := other.do("GET", "/uploads/sessions/"+r.meta()["id"].(string), nil); r.status != 404 {
		t.Fatalf("%d", r.status)
	}
}

func TestInspectWindowsUpload(t *testing.T) {
	e := winEnv(t, provision.Socket)
	id := e.uploadPieces(fakeISO(), 4096)
	r := e.do("GET", "/uploads/"+id+"/windows", nil)
	if r.status != 200 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	m := r.meta()
	if m["terms_url"] != api.WindowsTermsURL || len(m["editions"].([]any)) != 2 || len(m["licences"].([]any)) != 1 {
		t.Fatalf("%v", m)
	}
	r = e.do("GET", "/uploads/"+strings.Repeat("0", 64)+"/windows", nil)
	if r.status != 404 {
		t.Fatalf("unknown: %d", r.status)
	}
	other := e.uploadPieces([]byte("plain text, not a disc"), 100)
	r = e.do("GET", "/uploads/"+other+"/windows", nil)
	if r.status != 422 || r.meta()["code"] != api.CodeISORefused || !strings.Contains(r.body["error"].(string), "not a Windows installation disc") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func createBody(upload, edition, key string, accept bool, sha string) map[string]any {
	m := map[string]any{"upload": upload, "edition": edition, "name": "win-" + edition, "accept_licence": accept}
	if key != "" {
		m["product_key"] = key
	}
	if sha != "" {
		m["licence_sha256"] = sha
	}
	return m
}

func TestCreateWindowsBoxRefusals(t *testing.T) {
	e := winEnv(t, provision.Socket)
	id := e.uploadPieces(fakeISO(), 4096)
	good := isoinspect.TextSHA256(isoinspecttest.LicenceText)
	const key = "ABCDE-FGHIJ-KLMNO-PQRST-UVWXY"
	cases := []struct {
		name   string
		body   map[string]any
		status int
		code   string
		ptr    string
	}{
		{"not accepted", createBody(id, "1", "", false, good), 400, "", "/accept_licence"},
		{"no hash", createBody(id, "1", "", true, ""), 400, "", "/licence_sha256"},
		{"another hash", createBody(id, "1", "", true, strings.Repeat("a", 64)), 400, api.CodeLicenceNotAccepted, "/licence_sha256"},
		{"no edition", createBody(id, "9", "", true, good), 400, "", "/edition"},
		{"key for an evaluation", createBody(id, "1", key, true, good), 400, "", "/product_key"},
		{"no key for a licensed one", createBody(id, "2", "", true, good), 400, "", "/product_key"},
		{"unknown upload", createBody(strings.Repeat("0", 64), "1", "", true, good), 400, "", "/upload"},
		{"unknown field", func() map[string]any { m := createBody(id, "1", "", true, good); m["bogus"] = 1; return m }(), 400, "", "/bogus"},
		{"disk too small", func() map[string]any { m := createBody(id, "1", "", true, good); m["disk_gib"] = 4; return m }(), 400, "", "/disk_gib"},
	}
	for _, c := range cases {
		r := e.do("POST", "/boxes/:create", c.body)
		if r.status != c.status {
			t.Errorf("%s: %d %s", c.name, r.status, r.raw)
			continue
		}
		if r.meta()["code"] != nil && r.meta()["code"] != c.code || c.code != "" && r.meta()["code"] != c.code {
			t.Errorf("%s: code %v", c.name, r.meta()["code"])
		}
		found := false
		for _, f := range r.fields() {
			found = found || f["pointer"] == c.ptr
		}
		if !found {
			t.Errorf("%s: no field %s in %s", c.name, c.ptr, r.raw)
		}
		if bytes.Contains(r.raw, []byte(key)) {
			t.Errorf("%s: the key is in the answer", c.name)
		}
	}
	// A refused ISO.
	plain := e.uploadPieces([]byte("not windows"), 100)
	if r := e.do("POST", "/boxes/:create", createBody(plain, "1", "", true, good)); r.status != 422 {
		t.Fatalf("not an ISO: %d %s", r.status, r.raw)
	}
}

// treeContains looks for needle in every file under dir.
func treeContains(t *testing.T, dir, needle string) []string {
	t.Helper()
	var hits []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if b, err := os.ReadFile(p); err == nil && bytes.Contains(b, []byte(needle)) {
			hits = append(hits, p)
		}
		return nil
	})
	return hits
}

func TestCreateWindowsBoxEndToEnd(t *testing.T) {
	e := winEnv(t, provision.Socket)
	id := e.uploadPieces(fakeISO(), 4096)
	good := isoinspect.TextSHA256(isoinspecttest.LicenceText)
	const key = "ABCDE-FGHIJ-KLMNO-PQRST-UVWXY"

	// An evaluation box.
	op := e.waitOp(e.do("POST", "/boxes/:create", createBody(id, "1", "", true, good)))
	if op["status"] != "succeeded" || op["action"] != "box_create" {
		t.Fatalf("%v", op)
	}
	r := e.do("GET", "/boxes", nil)
	var boxes []any
	boxes, _ = r.body["metadata"].([]any)
	if len(boxes) != 1 {
		t.Fatalf("%s", r.raw)
	}
	b := boxes[0].(map[string]any)
	if b["type"] != "vm" || b["name"] != "win-1" || b["evaluation_until"] == nil {
		t.Fatalf("%v", b)
	}
	until, _ := time.Parse(time.RFC3339, b["evaluation_until"].(string))
	if d := time.Until(until); d < 179*24*time.Hour || d > 181*24*time.Hour {
		t.Fatalf("until %v", until)
	}
	// The same name again.
	if r := e.do("POST", "/boxes/:create", createBody(id, "1", "", true, good)); r.status != 409 {
		t.Fatalf("name taken: %d %s", r.status, r.raw)
	}

	// A licensed one whose build fails with the key in the error text: it is
	// found nowhere, neither in the answers nor on disk.
	e.fake.WindowsBuilder().FailAt = winbox.StageInstall
	e.fake.WindowsBuilder().FailWith = errors.New("setup rejected the key " + key)
	body := createBody(id, "2", key, true, good)
	r = e.do("POST", "/boxes/:create", body)
	if bytes.Contains(r.raw, []byte(key)) {
		t.Fatal("the key is in the answer to the request")
	}
	op = e.waitOp(r)
	if op["status"] != "failed" || !strings.Contains(op["error"].(string), "install") || strings.Contains(fmt.Sprint(op), key) {
		t.Fatalf("%v", op)
	}
	opID := op["id"].(string)
	events := e.do("GET", "/operations/"+opID+"/events", nil, "Accept", "text/event-stream")
	if !bytes.Contains(events.raw, []byte("Stage: install")) || bytes.Contains(events.raw, []byte(key)) {
		t.Fatalf("events: %s", events.raw)
	}
	if hits := treeContains(t, e.store.Root(), key); len(hits) > 0 {
		t.Fatalf("the key is in %v", hits)
	}
	if c := e.fake.WindowsBuilder().Cleanups(); len(c) != 2 || c[1].KeepFor != time.Hour {
		t.Fatalf("cleanups %+v", c)
	}
	// The builder did get it.
	saw := false
	for _, run := range e.fake.WindowsBuilder().Runs() {
		saw = saw || run.HadKey
	}
	if !saw {
		t.Fatal("the builder never had the key")
	}
	// A box that failed isn't in the list.
	if r := e.do("GET", "/boxes", nil); len(r.body["metadata"].([]any)) != 1 {
		t.Fatalf("%s", r.raw)
	}
}

func TestOneWindowsBuildAtATimeAndCancel(t *testing.T) {
	e := winEnv(t, provision.Socket)
	id := e.uploadPieces(fakeISO(), 4096)
	good := isoinspect.TextSHA256(isoinspecttest.LicenceText)
	e.fake.SetStepDelay(400 * time.Millisecond)
	r := e.do("POST", "/boxes/:create", createBody(id, "1", "", true, good))
	if r.status != 202 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	body := createBody(id, "1", "", true, good)
	body["name"] = "second"
	if r2 := e.do("POST", "/boxes/:create", body); r2.status != 409 {
		t.Fatalf("second: %d %s", r2.status, r2.raw)
	}
	opID := r.meta()["id"].(string)
	if c := e.do("DELETE", "/operations/"+opID, nil); c.status != 200 && c.status != 202 {
		t.Fatalf("cancel: %d %s", c.status, c.raw)
	}
	for range 3000 {
		if got, _ := e.mgr.Get(opID); got.Status != api.OpRunning {
			if got.Status != api.OpCancelled {
				t.Fatalf("%v", got)
			}
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if c := e.fake.WindowsBuilder().Cleanups(); len(c) != 1 || !c[0].Cancelled || c[0].KeepFor != 0 {
		t.Fatalf("%+v", c)
	}
	// The gate is free again, and nothing was published.
	e.fake.SetStepDelay(0)
	if op := e.waitOp(e.do("POST", "/boxes/:create", body)); op["status"] != "succeeded" {
		t.Fatalf("%v", op)
	}
}
