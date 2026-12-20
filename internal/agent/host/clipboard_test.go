package host

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func TestClipboardSendsTheRequestAndChecksWhatTheGuestAnswers(t *testing.T) {
	ctx := context.Background()
	var gotBody, gotPath string
	reply := func(body string) *Client {
		return deskClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			gotBody, gotPath = string(b), r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, body)
		}))
	}
	text := "set"
	got, err := reply(`{"outcome":"done"}`).Clipboard(ctx, api.ClipboardRequest{Action: api.ClipSet, Selection: api.SelPrimary, Text: &text})
	if err != nil || got.Outcome != api.ClipDone || gotPath != api.PathDesktopClipboard {
		t.Fatalf("%v %+v %s", err, got, gotPath)
	}
	var sent api.ClipboardRequest
	if err := json.Unmarshal([]byte(gotBody), &sent); err != nil || sent.Action != api.ClipSet || sent.Text == nil || *sent.Text != "set" || sent.Selection != api.SelPrimary {
		t.Fatalf("sent %s", gotBody)
	}
	got, err = reply(`{"outcome":"text","text":"héllo","size":6}`).Clipboard(ctx, api.ClipboardRequest{Action: api.ClipRead, Max: 100})
	if err != nil || got.Text != "héllo" {
		t.Fatalf("%v %+v", err, got)
	}

	// a request that cannot be right is refused before anything is sent
	big := strings.Repeat("a", api.MaxClipboardText+1)
	bad := []api.ClipboardRequest{
		{Action: "paste"}, {Action: api.ClipRead, Selection: "secondary"}, {Action: api.ClipRead, Max: api.MaxClipboardText + 1},
		{Action: api.ClipSet}, {Action: api.ClipSet, Text: &big}, {Action: api.ClipSet, Text: ptr("a\xffb")},
		{Action: api.ClipRead, Text: &text}, {Action: api.ClipGuard, Bar: true}, {Action: api.ClipGuard, Bar: true, LeaseS: 601},
	}
	for i, req := range bad {
		called := false
		c := deskClient(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
		if _, err := c.Clipboard(ctx, req); err == nil || called {
			t.Errorf("request %d (%+v): %v (called %v)", i, req.Action, err, called)
		}
	}

	// what a guest may not say
	read := api.ClipboardRequest{Action: api.ClipRead, Max: 8}
	for name, tc := range map[string]struct {
		req  api.ClipboardRequest
		body string
	}{
		"unknown outcome":       {read, `{"outcome":"secret"}`},
		"text over the limit":   {read, `{"outcome":"text","text":"123456789","size":9}`},
		"a size that is wrong":  {read, `{"outcome":"text","text":"abc","size":9}`},
		"cut without a size":    {read, `{"outcome":"text","text":"abc","cut":true}`},
		"negative size":         {read, `{"outcome":"text","text":"abc","size":-3}`},
		"unbounded with a size": {read, `{"outcome":"text","text":"abc","unbounded":true,"cut":true,"size":3000}`},
		"text with a picture":   {read, `{"outcome":"picture","text":"abc"}`},
		"text with private":     {read, `{"outcome":"private","text":"hunter2"}`},
		"text with empty":       {read, `{"outcome":"empty","size":4}`},
		"text for a set":        {api.ClipboardRequest{Action: api.ClipSet, Text: ptr("x")}, `{"outcome":"done","text":"x"}`},
		"a set not done":        {api.ClipboardRequest{Action: api.ClipSet, Text: ptr("x")}, `{"outcome":"empty"}`},
		"cleared by a clear":    {api.ClipboardRequest{Action: api.ClipClear}, `{"outcome":"done","cleared":true}`},
		"not json":              {read, `{"outcome":`},
	} {
		if _, err := reply(tc.body).Clipboard(ctx, tc.req); err == nil {
			t.Errorf("%s was believed: %s", name, tc.body)
		}
	}
	// and what it may
	for name, tc := range map[string]struct {
		req  api.ClipboardRequest
		body string
	}{
		"a cut text":            {read, `{"outcome":"text","text":"12345678","size":300,"cut":true}`},
		"an endless owner":      {read, `{"outcome":"text","text":"12345678","cut":true,"unbounded":true}`},
		"empty":                 {read, `{"outcome":"empty"}`},
		"the guard that did":    {api.ClipboardRequest{Action: api.ClipGuard, Bar: true, LeaseS: 60}, `{"outcome":"done","cleared":true}`},
		"the guard that didn't": {api.ClipboardRequest{Action: api.ClipGuard}, `{"outcome":"done"}`},
	} {
		if _, err := reply(tc.body).Clipboard(ctx, tc.req); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

func ptr(s string) *string { return &s }
