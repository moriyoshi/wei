package vagrantfile

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func loadWei(t *testing.T, interp, body string) *Config {
	t.Helper()
	dir := t.TempDir()
	vf := filepath.Join(dir, "Vagrantfile")
	if err := os.WriteFile(vf, []byte("Vagrant.configure(\"2\") do |config|\n  config.vm.box = \"ubuntu\"\n"+body+"end\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cfg, err := Load(ctx, Options{Path: vf, Out: &out, Interpreter: interp})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func problems(cfg *Config) string {
	var got []string
	for _, p := range cfg.Problems {
		got = append(got, p.Setting+": "+p.Message)
	}
	return strings.Join(got, "\n")
}

func names(refs []WeiPlugin) []string {
	var out []string
	for _, r := range refs {
		out = append(out, r.Name)
	}
	return out
}

const digestA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// `config.wei.plugins` lists the plugins the project depends on, as names or as {name:, sha256:, url:}; nothing else of a plugin is in a Vagrantfile.
func TestConfigWeiPluginsListsNamesOnly(t *testing.T) {
	for _, interp := range interpreters {
		t.Run(interp, func(t *testing.T) {
			needInterp(t, interp)
			cfg := loadWei(t, interp, "  config.wei.plugins = [\"certs\", \"gossip\", \"certs\"]\n")
			if !slices.Equal(names(cfg.WeiPlugins), []string{"certs", "gossip"}) || len(cfg.Problems) != 0 || len(cfg.Warnings) != 0 {
				t.Errorf("%v\n%s\n%v", cfg.WeiPlugins, problems(cfg), cfg.Warnings)
			}
			if cfg := loadWei(t, interp, "  config.wei.plugins = \"certs\"\n"); !slices.Equal(names(cfg.WeiPlugins), []string{"certs"}) {
				t.Errorf("one name: %v", cfg.WeiPlugins)
			}
			if cfg := loadWei(t, interp, "  config.wei.plugins << \"certs\"\n"); !slices.Equal(names(cfg.WeiPlugins), []string{"certs"}) {
				t.Errorf("appended: %v", cfg.WeiPlugins)
			}
			if cfg := loadWei(t, interp, ""); len(cfg.WeiPlugins) != 0 {
				t.Errorf("nothing said: %v", cfg.WeiPlugins)
			}
			for what, c := range map[string]struct{ body, want string }{
				"plugin data":             {"  config.wei.plugins = [{ \"certs\" => { \"ca\" => \"x\" } }]\n", "config.wei.plugins[0].certs: is not a field of a plugin"},
				"a setting":               {"  config.wei.plugins = [{ name: \"pg\", sha256: \"" + digestA + "\", settings: { workers: 4 } }]\n", "config.wei.plugins[0].settings: is not a field of a plugin"},
				"a field that is no text": {"  config.wei.plugins = [{ name: \"pg\", sha256: 3 }]\n", "config.wei.plugins[0].sha256: is text"},
				"no name":                 {"  config.wei.plugins = [{ sha256: \"" + digestA + "\" }]\n", "config.wei.plugins[0]: has no name"},
				"a number":                {"  config.wei.plugins = [3]\n", "config.wei.plugins: lists the names of the daemon's plugins"},
				"a setting of its own":    {"  config.wei.certs = true\n", "config.wei.certs: unknown setting"},
				"a typo":                  {"  config.wei.plugin = [\"certs\"]\n", "did you mean config.wei.plugins"},
				"inside a machine":        {"  config.vm.define \"a\" do |a|\n    a.wei.plugins = [\"certs\"]\n  end\n", "config.wei: is for the whole Vagrantfile"},
			} {
				cfg := loadWei(t, interp, c.body)
				if got := problems(cfg); !strings.Contains(got, c.want) {
					t.Errorf("%s: want a problem with %q, got:\n%s", what, c.want, got)
				}
				if what == "inside a machine" && len(cfg.WeiPlugins) != 0 {
					t.Errorf("a machine's block turned a plugin on: %v", cfg.WeiPlugins)
				}
			}
		})
	}
}

// A package is proposed by the digest of its file; the Vagrantfile says nothing else of it, and the same name twice is one entry (or a problem when the two differ).
func TestConfigWeiPluginsProposesAPackageByDigest(t *testing.T) {
	for _, interp := range interpreters {
		t.Run(interp, func(t *testing.T) {
			needInterp(t, interp)
			cfg := loadWei(t, interp, "  config.wei.plugins = [\"certs\", { name: \"pg-backup\", \"sha256\" => \""+digestA+"\", url: \"https://example.com/pg.weiplugin\" }]\n")
			want := []WeiPlugin{{Name: "certs"}, {Name: "pg-backup", SHA256: digestA, URL: "https://example.com/pg.weiplugin"}}
			if !slices.Equal(cfg.WeiPlugins, want) || len(cfg.Problems) != 0 {
				t.Errorf("%+v\n%s", cfg.WeiPlugins, problems(cfg))
			}
			cfg = loadWei(t, interp, "  config.wei.plugins = [{ name: \"pg\", sha256: \""+digestA+"\" }, { name: \"pg\", sha256: \"bb\" }]\n")
			if got := problems(cfg); !strings.Contains(got, "config.wei.plugins[1]: lists pg twice") {
				t.Errorf("%s", got)
			}
		})
	}
}
