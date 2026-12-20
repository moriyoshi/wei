package config

import (
	"strings"
	"testing"
)

func TestIncusConfigAllowSetting(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil || len(c.IncusConfig.Allow) != 0 {
		t.Fatalf("the default is the built-in list only: %+v %v", c.IncusConfig, err)
	}
	c, err = Parse([]byte("incus_config:\n  allow: [\"limits.hugepages.2MB\", \"linux.sysctl.*\"]\n"))
	if err != nil || len(c.IncusConfig.Allow) != 2 {
		t.Fatalf("%+v %v", c.IncusConfig, err)
	}
	for _, bad := range []string{`["user.wei.*"]`, `["volatile.eth0.hwaddr"]`, `["raw.idmap"]`, `["limits.cpu"]`, `["not a key"]`, `[""]`, `["a*b"]`} {
		_, err := Parse([]byte("incus_config:\n  allow: " + bad + "\n"))
		if err == nil || !strings.Contains(err.Error(), "incus_config.allow") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
