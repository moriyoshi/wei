package response

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q", cc)
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	return m
}

func TestEnvelopes(t *testing.T) {
	t.Run("sync", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Sync(rec, []string{"a"})
		m := decode(t, rec)
		if rec.Code != 200 || m["type"] != "sync" || m["status"] != "Success" || m["status_code"] != 200.0 {
			t.Fatalf("%d %v", rec.Code, m)
		}
		if md := m["metadata"].([]any); len(md) != 1 {
			t.Fatal(m)
		}
	})
	t.Run("empty slice is [] not null", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Sync(rec, []api.Box{})
		if m := decode(t, rec); len(m["metadata"].([]any)) != 0 {
			t.Fatal(m)
		}
	})
	t.Run("empty", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Empty(rec)
		m := decode(t, rec)
		if rec.Code != 200 || m["type"] != "sync" || len(m["metadata"].(map[string]any)) != 0 {
			t.Fatalf("%d %v", rec.Code, m)
		}
	})
	t.Run("accepted", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Accepted(rec, api.Operation{ID: "x", Action: api.ActionUp, Status: api.OpRunning, CreatedAt: time.Unix(0, 0)})
		m := decode(t, rec)
		if rec.Code != 202 || m["type"] != "sync" || m["status_code"] != 100.0 || m["metadata"].(map[string]any)["id"] != "x" {
			t.Fatalf("%d %v", rec.Code, m)
		}
	})
	t.Run("error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		NotFound(rec, "nope")
		m := decode(t, rec)
		if rec.Code != 404 || m["type"] != "error" || m["error"] != "nope" || m["error_code"] != 404.0 {
			t.Fatalf("%d %v", rec.Code, m)
		}
		if _, has := m["metadata"]; has {
			t.Error("metadata should be omitted")
		}
	})
	t.Run("invalid", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Invalid(rec, api.FieldErrors{{Pointer: "/a", Reason: "bad"}, {Pointer: "/b", Reason: "worse"}})
		m := decode(t, rec)
		fields := m["metadata"].(map[string]any)["fields"].([]any)
		if rec.Code != 400 || len(fields) != 2 || fields[0].(map[string]any)["pointer"] != "/a" || m["error"] != "invalid request: 2 problems" {
			t.Fatalf("%d %v", rec.Code, m)
		}
		rec = httptest.NewRecorder()
		InvalidField(rec, "/x", "why")
		if m := decode(t, rec); m["error"] != "invalid request: /x: why" {
			t.Fatal(m)
		}
	})
	t.Run("conflict names the holder", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Conflict(rec, "busy", "op-1")
		m := decode(t, rec)
		if rec.Code != 409 || m["metadata"].(map[string]any)["operation"] != "op-1" {
			t.Fatalf("%d %v", rec.Code, m)
		}
		rec = httptest.NewRecorder()
		Conflict(rec, "exists", "")
		if _, has := decode(t, rec)["metadata"]; has {
			t.Error("no holder, no metadata")
		}
	})
	t.Run("unencodable metadata", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Sync(rec, make(chan int))
		if rec.Code != http.StatusInternalServerError {
			t.Fatal(rec.Code)
		}
	})
	t.Run("forbidden and internal", func(t *testing.T) {
		rec := httptest.NewRecorder()
		Forbidden(rec, "no")
		if rec.Code != 403 {
			t.Fatal(rec.Code)
		}
		rec = httptest.NewRecorder()
		Internal(rec)
		if m := decode(t, rec); rec.Code != 500 || m["error"] != "internal error" {
			t.Fatal(m)
		}
	})
}
