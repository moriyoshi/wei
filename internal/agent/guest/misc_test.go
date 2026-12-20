//go:build !windows

package guest

import (
	"os"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func TestUpdateHosts(t *testing.T) {
	in := "127.0.0.1 localhost\n::1 localhost\n127.0.1.1 old # wei\n10.0.0.1 db\n"
	out := UpdateHosts(in, "web.example.test")
	want := "127.0.0.1 localhost\n::1 localhost\n10.0.0.1 db\n127.0.1.1 web.example.test web # wei\n"
	if out != want {
		t.Fatalf("got %q", out)
	}
	if UpdateHosts(out, "web.example.test") != out {
		t.Fatal("not idempotent")
	}
	if got := UpdateHosts("", "box"); got != "127.0.1.1 box # wei\n" {
		t.Fatalf("empty: %q", got)
	}
}

func TestMergeKeys(t *testing.T) {
	user := "ssh-ed25519 AAAAuser me@laptop\n"
	k1, k2 := "ssh-ed25519 AAAA1 a", "ssh-ed25519 AAAA2 b"
	out := MergeKeys(user, []string{k1})
	if !strings.HasPrefix(out, user) || !strings.Contains(out, k1) {
		t.Fatalf("append: %q", out)
	}
	out2 := MergeKeys(out, []string{k2})
	if strings.Contains(out2, k1) || !strings.Contains(out2, k2) || !strings.HasPrefix(out2, user) {
		t.Fatalf("replace: %q", out2)
	}
	if MergeKeys(out2, []string{k2}) != out2 {
		t.Fatal("not idempotent")
	}
	if got := MergeKeys(out2, nil); got != user {
		t.Fatalf("remove: %q", got)
	}
	// An unterminated block must not eat the user's keys below it.
	bad := keysBegin + "\n" + user
	if got := MergeKeys(bad, []string{k1}); !strings.Contains(got, "AAAAuser") {
		t.Fatalf("unterminated block lost a key: %q", got)
	}
}

func TestValidateUserRequest(t *testing.T) {
	ok := api.UserRequest{Name: "vagrant", AuthorizedKeys: []string{"ssh-ed25519 AAAAC3Nza comment", "ssh-ed25519 AAAAC3Nza comment"}}
	if err := ValidateUserRequest(&ok); err != nil || len(ok.AuthorizedKeys) != 1 {
		t.Fatalf("%v %v", err, ok.AuthorizedKeys)
	}
	for _, r := range []api.UserRequest{
		{Name: "Bad Name"},
		{Name: "a", Home: "relative"},
		{Name: "a", Home: "/"},
		{Name: "a", Home: "/h/../x"},
		{Name: "a", AuthorizedKeys: []string{`command="rm -rf /" ssh-ed25519 AAAA x`}},
		{Name: "a", AuthorizedKeys: []string{"ssh-ed25519 AAAA x\nssh-ed25519 BBBB y"}},
		{Name: "a", Shell: "bash"},
	} {
		if err := ValidateUserRequest(&r); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
}

func TestValidateNetwork(t *testing.T) {
	cfg := api.NetworkConfig{Hostname: "web", Interfaces: []api.InterfaceConfig{{MAC: "AA:BB:CC:00:11:22", AutoConfig: true, Addresses: []string{"192.168.56.10/24", "192.168.56.10/24"}}}}
	if err := ValidateNetworkConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Interfaces[0].MAC != "aa:bb:cc:00:11:22" || len(cfg.Interfaces[0].Addresses) != 1 {
		t.Fatalf("not normalised: %+v", cfg)
	}
	for _, bad := range []api.NetworkConfig{
		{Hostname: "-bad"},
		{Hostname: strings.Repeat("a", 70)},
		{Interfaces: []api.InterfaceConfig{{MAC: "nope"}}},
		{Interfaces: []api.InterfaceConfig{{MAC: "aa:bb:cc:00:11:22", Addresses: []string{"10.0.0.1"}}}},
		{Interfaces: []api.InterfaceConfig{{MAC: "aa:bb:cc:00:11:22", Addresses: []string{"127.0.0.1/8"}}}},
		{Interfaces: []api.InterfaceConfig{{MAC: "aa:bb:cc:00:11:22"}, {MAC: "AA:BB:CC:00:11:22"}}},
	} {
		if err := ValidateNetworkConfig(&bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestParseShebang(t *testing.T) {
	for in, want := range map[string][2]string{
		"echo hi":                      {"/bin/sh", ""},
		"#!/bin/bash\necho":            {"/bin/bash", ""},
		"#!/usr/bin/env python3 -u\nx": {"/usr/bin/env", "python3 -u"},
		"#! /bin/dash \r\nx":           {"/bin/dash", ""},
		"#!\nx":                        {"/bin/sh", ""},
	} {
		i, a := parseShebang(in)
		if i != want[0] || a != want[1] {
			t.Errorf("%q: got %q %q", in, i, a)
		}
	}
}

func TestUnescapeMount(t *testing.T) {
	if got := unescapeMount(`/mnt/my\040dir`); got != "/mnt/my dir" {
		t.Fatal(got)
	}
}

func TestUnlockShadow(t *testing.T) {
	const shadow = "root:*:1::::::\nvagrant:!:2:0:99999:7:::\nother:!:2::::::\n"
	write := func() string {
		p := t.TempDir() + "/shadow"
		if err := os.WriteFile(p, []byte(shadow), 0o640); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Run("uses usermod and leaves the file alone", func(t *testing.T) {
		p := write()
		var got []string
		err := unlockShadowWith("vagrant", p, "/usr/sbin/usermod", func(a ...string) error { got = a; return nil })
		if err != nil || strings.Join(got, " ") != "-p * vagrant" {
			t.Fatalf("%v %v", err, got)
		}
		if b, _ := os.ReadFile(p); string(b) != shadow {
			t.Fatal("shadow was rewritten directly although usermod exists")
		}
	})
	t.Run("usermod failure is reported, not worked around", func(t *testing.T) {
		p := write()
		err := unlockShadowWith("vagrant", p, "/usr/sbin/usermod", func(...string) error { return os.ErrPermission })
		if err == nil {
			t.Fatal("error swallowed")
		}
		if b, _ := os.ReadFile(p); string(b) != shadow {
			t.Fatal("fell back to a direct rewrite")
		}
	})
	t.Run("edits directly without usermod, only the named entry", func(t *testing.T) {
		p := write()
		if err := unlockShadowWith("vagrant", p, "", nil); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(p)
		if string(b) != "root:*:1::::::\nvagrant:*:2:0:99999:7:::\nother:!:2::::::\n" {
			t.Fatalf("%q", b)
		}
		if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
			t.Fatalf("mode %v", st.Mode())
		}
	})
	t.Run("nothing to do when not locked", func(t *testing.T) {
		p := write()
		called := false
		if err := unlockShadowWith("root", p, "/x", func(...string) error { called = true; return nil }); err != nil || called {
			t.Fatalf("%v %v", err, called)
		}
	})
}

func TestReportedMTUHasNoMeaninglessValues(t *testing.T) {
	for in, want := range map[int]int{1500: 1500, 65536: 65536, 0: 0, -1: 0, 4294967295: 0, 1 << 21: 0} {
		if got := reportedMTU(in); got != want {
			t.Errorf("reportedMTU(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestInfoAndVersionReportTheSameCapabilities(t *testing.T) {
	s, err := NewServer(Options{StateDir: t.TempDir() + "/s", SocketPath: t.TempDir() + "/sock"})
	if err != nil {
		t.Fatal(err)
	}
	got := s.info().Capabilities
	want := Capabilities()
	if len(got) != len(want) {
		t.Fatalf("Info says %v, the program %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("Info says %v, the program %v", got, want)
		}
	}
	if startPlatformTerminal != nil && !api.HasCapability(got, api.CapShell) {
		t.Fatalf("this system has a terminal but Info doesn't say so: %v", got)
	}
}
