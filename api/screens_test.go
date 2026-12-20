package api

import (
	"strings"
	"testing"
)

func decodeScreen(t *testing.T, body string) (ScreenRequest, FieldErrors) {
	t.Helper()
	var r ScreenRequest
	errs := DecodeRequest([]byte(body), &r)
	return r, errs
}

func TestScreenRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		ptr  string // pointer of the one expected error, "" for valid
	}{
		"console":               {`{"kind":"console"}`, ""},
		"console take over":     {`{"kind":"console","take_over":true}`, ""},
		"desktop with size":     {`{"kind":"desktop","width":1280,"height":720,"keymap":"jp"}`, ""},
		"desktop with xkb name": {`{"kind":"desktop","keymap":"de(nodeadkeys)"}`, ""},
		"no kind":               {`{}`, "/kind"},
		"unknown kind":          {`{"kind":"vnc"}`, "/kind"},
		"desktop locale":        {`{"kind":"desktop","locale":"ja_JP.UTF-8"}`, ""},
		"bad locale":            {`{"kind":"desktop","locale":"ja JP"}`, "/locale"},
		"console locale":        {`{"kind":"console","locale":"ja_JP.UTF-8"}`, "/locale"},
		"console keymap":        {`{"kind":"console","keymap":"us"}`, "/keymap"},
		"desktop take over":     {`{"kind":"desktop","take_over":true}`, ""},
		"unknown keymap":        {`{"kind":"desktop","keymap":"de(nodeadkey)"}`, "/keymap"},
		"width alone":           {`{"kind":"desktop","width":800}`, "/height"},
		"too small":             {`{"kind":"desktop","width":10,"height":10}`, "/width"},
		"too large":             {`{"kind":"desktop","width":9000,"height":600}`, "/width"},
		"unknown field refused": {`{"kind":"console","password":"x"}`, "/password"},
	} {
		t.Run(name, func(t *testing.T) {
			_, errs := decodeScreen(t, tc.body)
			if tc.ptr == "" {
				if len(errs) != 0 {
					t.Fatal(errs)
				}
				return
			}
			if len(errs) == 0 || errs[0].Pointer != tc.ptr {
				t.Fatalf("want a problem at %s: %v", tc.ptr, errs)
			}
		})
	}
}

func TestDesktopLaunch(t *testing.T) {
	long := `["` + strings.Repeat(`a","`, 64) + `a"]`
	for name, tc := range map[string]struct {
		body string
		ptr  string
	}{
		"app":            {`{"app":"org.mozilla.firefox"}`, ""},
		"command":        {`{"command":["foot","-e","top"]}`, ""},
		"neither":        {`{}`, "/app"},
		"both":           {`{"app":"a","command":["b"]}`, "/command"},
		"empty argument": {`{"command":["foot",""]}`, "/command/1"},
		"too many":       {`{"command":` + long + `}`, "/command"},
		"unknown field":  {`{"app":"a","shell":true}`, "/shell"},
	} {
		t.Run(name, func(t *testing.T) {
			var l DesktopLaunch
			errs := DecodeRequest([]byte(tc.body), &l)
			if tc.ptr == "" {
				if len(errs) != 0 {
					t.Fatal(errs)
				}
				return
			}
			if len(errs) == 0 || errs[0].Pointer != tc.ptr {
				t.Fatalf("want a problem at %s: %v", tc.ptr, errs)
			}
		})
	}
}

func TestDesktopSwitchAndCloseBodies(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		into any
		ptr  string
	}{
		"switch":                  {`{"window":3}`, &DesktopSwitch{}, ""},
		"switch without a window": {`{}`, &DesktopSwitch{}, "/window"},
		"switch window 0":         {`{"window":0}`, &DesktopSwitch{}, "/window"},
		"switch unknown field":    {`{"window":1,"kill":true}`, &DesktopSwitch{}, "/kill"},
		"close":                   {`{"window":3,"wait_ms":500}`, &DesktopClose{}, ""},
		"close without a window":  {`{"wait_ms":5}`, &DesktopClose{}, "/window"},
		"close waits too long":    {`{"window":3,"wait_ms":15001}`, &DesktopClose{}, "/wait_ms"},
		"close waits negative":    {`{"window":3,"wait_ms":-1}`, &DesktopClose{}, "/wait_ms"},
		"launch waits too long":   {`{"app":"a","wait_ms":30001}`, &DesktopLaunch{}, "/wait_ms"},
		"launch with a wait":      {`{"app":"a","wait_ms":2000}`, &DesktopLaunch{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			errs := DecodeRequest([]byte(tc.body), tc.into)
			if tc.ptr == "" {
				if len(errs) != 0 {
					t.Fatal(errs)
				}
				return
			}
			if len(errs) == 0 || errs[0].Pointer != tc.ptr {
				t.Fatalf("want a problem at %s: %v", tc.ptr, errs)
			}
		})
	}
}
