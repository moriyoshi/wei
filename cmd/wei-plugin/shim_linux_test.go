//go:build linux

package main

import (
	"strings"
	"testing"
)

func TestParseShim(t *testing.T) {
	ok := []string{"run", "--uid", "1000", "--gid", "1000", "--nproc", "128", "--fsize", "1048576", "--chown", "/var/lib/wei-plugin/data", "--", "/opt/p/run", "--flag"}
	a, err := parseShim(ok)
	if err != nil {
		t.Fatal(err)
	}
	if a.uid != 1000 || a.gid != 1000 || a.nproc != 128 || a.fsize != 1048576 || len(a.chown) != 1 || len(a.command) != 2 || a.command[1] != "--flag" {
		t.Fatalf("parsed %+v", a)
	}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"mode":      {[]string{"serve"}, "one mode"},
		"root":      {[]string{"run", "--uid", "0", "--gid", "1000", "--nproc", "1", "--", "/x"}, "not root"},
		"no gid":    {[]string{"run", "--uid", "1000", "--nproc", "1", "--", "/x"}, "--gid"},
		"no nproc":  {[]string{"run", "--uid", "1000", "--gid", "1000", "--", "/x"}, "--nproc"},
		"relative":  {[]string{"run", "--uid", "1000", "--gid", "1000", "--nproc", "1", "--", "x"}, "absolute"},
		"no cmd":    {[]string{"run", "--uid", "1000", "--gid", "1000", "--nproc", "1", "--"}, "command"},
		"unknown":   {[]string{"run", "--cap", "all", "--", "/x"}, "not a flag"},
		"chown rel": {[]string{"run", "--uid", "1000", "--gid", "1000", "--nproc", "1", "--chown", "data", "--", "/x"}, "absolute"},
		"fsize":     {[]string{"run", "--uid", "1000", "--gid", "1000", "--nproc", "1", "--fsize", "-1", "--", "/x"}, "bytes"},
		"missing":   {[]string{"run", "--uid"}, "takes a value"},
		"setting":   {[]string{"run", "--uid", "1000", "--gid", "1000", "--nproc", "1", "--setting", "Mode=1", "--", "/x"}, "NAME=VALUE"},
		"no value":  {[]string{"run", "--uid", "1000", "--gid", "1000", "--nproc", "1", "--setting", "mode", "--", "/x"}, "NAME=VALUE"},
	} {
		if _, err := parseShim(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// Not root: the shim refuses to run, and says so, instead of running the command as whoever started it.
func TestShimNeedsRoot(t *testing.T) {
	if code := runShim([]string{"run", "--uid", "1000", "--gid", "1000", "--nproc", "1", "--", "/bin/true"}); code == 0 {
		t.Fatal("the shim ran a command without being root")
	}
}

// A setting is passed as NAME=VALUE: the value may hold anything but the name's own rules, and is kept whole.
func TestShimTakesSettings(t *testing.T) {
	a, err := parseShim([]string{"run", "--uid", "1000", "--gid", "1000", "--nproc", "1", "--setting", "max-conns=12", "--setting", "banner=a=b c", "--", "/x"})
	if err != nil || len(a.settings) != 2 || a.settings[1] != "banner=a=b c" {
		t.Fatalf("%+v %v", a, err)
	}
}
