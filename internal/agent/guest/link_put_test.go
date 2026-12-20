package guest

import (
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLinkPutRefusesAnUnknownField(t *testing.T) {
	s := &Server{link: newLinkManager(t.TempDir(), log.New(&strings.Builder{}, "", 0))}
	for _, body := range []string{`{"extra": 1}`, `{"mtu": 1280, "dns": {"serverr": "100.100.100.100"}}`} {
		rec := httptest.NewRecorder()
		s.hLinkPut(rec, httptest.NewRequest("PUT", "/v1/link", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400: %s", body, rec.Code, rec.Body)
		}
		if !strings.Contains(rec.Body.String(), "unknown field") && !strings.Contains(rec.Body.String(), "no field") {
			t.Fatalf("%s: the answer does not name the field: %s", body, rec.Body)
		}
	}
}
