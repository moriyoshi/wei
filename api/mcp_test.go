package api

import (
	"strings"
	"testing"
)

func TestMCPTokenRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		ptr  string
	}{
		"one environment":     {`{"environments":["shop"],"allow":["terminal"]}`, ""},
		"every environment":   {`{"environments":["*"],"allow":["terminal"],"name":"claude code","expires_in":3600}`, ""},
		"no environment":      {`{"environments":[],"allow":["terminal"]}`, "/environments"},
		"missing allow":       {`{"environments":["shop"]}`, "/allow"},
		"empty allow":         {`{"environments":["shop"],"allow":[]}`, "/allow"},
		"unknown allow":       {`{"environments":["shop"],"allow":["root"]}`, "/allow/0"},
		"terminal and screen": {`{"environments":["shop"],"allow":["terminal","screen"]}`, ""},
		"observe":             {`{"environments":["shop"],"allow":["observe"]}`, ""},
		"bad name":            {`{"environments":["../x"],"allow":["terminal"]}`, "/environments/0"},
		"star with another":   {`{"environments":["*","shop"],"allow":["terminal"]}`, "/environments"},
		"too short":           {`{"environments":["shop"],"allow":["terminal"],"expires_in":5}`, "/expires_in"},
		"too far":             {`{"environments":["shop"],"allow":["terminal"],"expires_in":99999999}`, "/expires_in"},
		"control character":   {`{"environments":["shop"],"allow":["terminal"],"name":"a\nb"}`, "/name"},
		"long name":           {`{"environments":["shop"],"allow":["terminal"],"name":"` + strings.Repeat("x", 65) + `"}`, "/name"},
		"unknown field":       {`{"environments":["shop"],"allow":["terminal"],"secret":"x"}`, "/secret"},
	} {
		t.Run(name, func(t *testing.T) {
			var r MCPTokenRequest
			errs := DecodeRequest([]byte(tc.body), &r)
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
