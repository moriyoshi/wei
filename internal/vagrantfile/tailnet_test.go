package vagrantfile

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A Vagrantfile can't hold an auth key and can't put a machine on a tailnet: both are refused by name, with what to do
// instead, and the key that was written is not repeated.
func TestTheVagrantfileRefusesATailnetAuthKeyByName(t *testing.T) {
	const secret = "tskey-auth-kSENTINELx-abcdefghijklmnop"
	for _, interp := range interpreters {
		t.Run(interp, func(t *testing.T) {
			needInterp(t, interp)
			dir := t.TempDir()
			vf := filepath.Join(dir, "Vagrantfile")
			if err := os.WriteFile(vf, []byte(`Vagrant.configure("2") do |config|
  config.tailnet.auth_key = "`+secret+`"
  config.tailscale.authkey_file = "/etc/x"
  config.tailnet.enabled = true
  config.vm.box = "ubuntu"
end
`), 0o644); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cfg, err := Load(ctx, Options{Path: vf, Out: &out, Interpreter: interp})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range cfg.Problems {
				got = append(got, p.Setting+": "+p.Message)
			}
			all := strings.Join(got, "\n")
			for _, want := range []string{"config.tailnet.auth_key: an auth key does not belong in a Vagrantfile", "config.tailscale.authkey_file", "config.tailnet.enabled: a Vagrantfile can't put a machine on a tailnet"} {
				if !strings.Contains(all, want) {
					t.Errorf("problems lack %q:\n%s", want, all)
				}
			}
			if strings.Contains(all, secret) || strings.Contains(out.String(), secret) {
				t.Errorf("the key was repeated:\n%s\n%s", all, out.String())
			}
		})
	}
}
