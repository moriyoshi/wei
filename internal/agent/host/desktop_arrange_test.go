package host

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func ip(v int) *int { return &v }

func TestArrangeWindow(t *testing.T) {
	ctx := context.Background()
	var gotBody, gotPath, gotMethod string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody, gotPath, gotMethod = string(b), r.URL.Path, r.Method
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":7,"title":"T\u001b[0m","x":10,"y":20,"width":506,"height":394,"pending":true}`)
	})
	got, err := deskClient(h).ArrangeWindow(ctx, api.WindowArrange{ID: 7, Width: ip(507), Y: ip(0)})
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" || gotPath != api.PathDesktopArrange {
		t.Fatalf("%s %s", gotMethod, gotPath)
	}
	var sent api.WindowArrange
	if err := json.Unmarshal([]byte(gotBody), &sent); err != nil || sent.ID != 7 || sent.Width == nil || *sent.Width != 507 || sent.Height != nil || sent.Y == nil || *sent.Y != 0 || sent.X != nil {
		t.Fatalf("sent %s: %+v", gotBody, sent)
	}
	if got.ID != 7 || got.Width != 506 || got.Height != 394 || !got.Pending || strings.ContainsRune(got.Title, 0x1b) {
		t.Fatalf("%+v", got)
	}

	// refused before anything is sent
	for name, req := range map[string]api.WindowArrange{
		"no id":                {Width: ip(5)},
		"nothing":              {ID: 1},
		"resize and maximize":  {ID: 1, Width: ip(5), Maximize: true},
		"move and maximize":    {ID: 1, X: ip(5), Maximize: true},
		"maximize and restore": {ID: 1, Maximize: true, Restore: true},
		"width 0":              {ID: 1, Width: ip(0)},
		"huge width":           {ID: 1, Width: ip(api.DesktopMaxSize + 1)},
		"huge x":               {ID: 1, X: ip(api.MaxDesktopCoord + 1)},
	} {
		called := false
		c := deskClient(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
		if _, err := c.ArrangeWindow(ctx, req); err == nil || called {
			t.Errorf("%s: %v (called %v)", name, err, called)
		}
	}
	if _, err := deskClient(nil).ArrangeWindow(ctx, api.WindowArrange{ID: 1, Maximize: true, Width: ip(3)}); err == nil || !strings.Contains(err.Error(), "maximize") {
		t.Errorf("the error does not name what is wrong: %v", err)
	}

	// what the guest may say
	for name, body := range map[string]string{
		"another window": `{"id":8,"width":10,"height":10}`,
		"no size":        `{"id":7}`,
		"negative":       `{"id":7,"width":-4,"height":10}`,
		"huge":           `{"id":7,"width":99999999999,"height":10}`,
		"far away":       `{"id":7,"x":99999999999,"width":10,"height":10}`,
		"own parent":     `{"id":7,"parent_id":7,"width":10,"height":10}`,
		"not json":       `{"id":`,
	} {
		if _, err := deskClient(jsonHandler(200, body)).ArrangeWindow(ctx, api.WindowArrange{ID: 7, Restore: true}); !errors.Is(err, ErrInvalidReply) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// the codes
	req := api.WindowArrange{ID: 7, Width: ip(400)}
	for _, c := range []struct {
		status int
		body   string
		want   error
	}{
		{409, `{"error":"no window","code":"no_window"}`, ErrNoWindow},
		{409, `{"error":"x","code":"no_desktop"}`, ErrNoDesktop},
		{409, `{"error":"x","code":"fixed_size"}`, ErrWindowFixed},
		{409, `{"error":"x","code":"elevated_window"}`, ErrWindowElevated},
		{409, `{"error":"x","code":"user_busy"}`, ErrWindowBusy},
		{404, `{"error":"no such endpoint","code":"not_found"}`, ErrAgentTooOld},
	} {
		if _, err := deskClient(jsonHandler(c.status, c.body)).ArrangeWindow(ctx, req); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.body, err)
		}
	}
	// a plain 409 is not one of those
	_, err = deskClient(jsonHandler(409, `{"error":"x","code":"conflict"}`)).ArrangeWindow(ctx, req)
	if err == nil || errors.Is(err, ErrWindowFixed) || errors.Is(err, ErrWindowBusy) || errors.Is(err, ErrNoWindow) {
		t.Errorf("%v", err)
	}
}

func FuzzArrangeReply(f *testing.F) {
	f.Add(`{"id":7,"x":1,"y":2,"width":3,"height":4,"pending":true}`)
	f.Fuzz(func(t *testing.T, body string) {
		got, err := deskClient(jsonHandler(200, body)).ArrangeWindow(context.Background(), api.WindowArrange{ID: 7, Restore: true})
		if err != nil {
			return
		}
		if got.ID != 7 || got.Width < 1 || got.Height < 1 || got.ParentID == got.ID ||
			len(got.Title) > api.MaxDesktopTextLen || strings.ContainsAny(got.Title+got.AppID, "\x00\x1b\n") {
			t.Fatalf("accepted %+v", got)
		}
	})
}
