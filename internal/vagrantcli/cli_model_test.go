package vagrantcli

import (
	"fmt"
	"os/exec"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
)

// inventory is every command of the command line and its own options, as the
// hand-written parser had them before the move to kong. An option is written
// long[/short][!][~]: ! is for a switch that has a --no- form, ~ for one that is
// left out of the help. The options of every command are listed in
// globalOptions as well.
var inventory = map[string]string{
	"up":                       "provision! provision-with destroy-on-error! parallel! provider~ install-provider!~ parameter/P ask-all restart-app! enable-plugin yes/y",
	"halt":                     "force/f",
	"reload":                   "provision! provision-with",
	"suspend":                  "all-global/a",
	"resume":                   "provision! provision-with",
	"destroy":                  "force/f graceful/g parallel!",
	"provision":                "provision-with",
	"status":                   "",
	"global-status":            "prune",
	"ssh":                      "command/c plain/p tty/t",
	"ssh-config":               "host",
	"upload":                   "temporary/t compress/c compression-type/C",
	"port":                     "guest",
	"password":                 "reset",
	"app":                      "",
	"app status":               "",
	"app restart":              "",
	"agent":                    "",
	"agent status":             "",
	"agent update":             "force",
	"snapshot":                 "",
	"box":                      "",
	"package":                  "output/o base include vagrantfile live stop suggest-plugin no-suggest-plugins",
	"init":                     "force/f minimal/m output/o box-version template",
	"validate":                 "ignore-provider/p",
	"version":                  "",
	"help":                     "",
	"ui":                       "",
	"mcp":                      "",
	"observe":                  "",
	"egress":                   "",
	"egress status":            "env",
	"egress pending":           "watch/w env",
	"egress allow":             "machine plugin once port/p protocol allow-ech method path inspect client-cert header-from-file header-stdin header during-provision for until-stop scope env",
	"egress deny":              "machine plugin once port/p protocol allow-ech method path inspect client-cert header-from-file header-stdin header during-provision for until-stop scope env",
	"egress rules":             "",
	"egress rules list":        "env",
	"egress rules rm":          "env",
	"egress rules headers":     "clear header-from-file header-stdin header env",
	"peers":                    "",
	"peers status":             "env",
	"peers allow":              "env",
	"peers deny":               "env",
	"peers rules":              "",
	"peers rules list":         "env",
	"peers rules rm":           "env",
	"peers mode":               "env",
	"peers denied":             "env",
	"certs":                    "",
	"certs status":             "env",
	"certs ca":                 "",
	"certs ca show":            "environment inspection pem env",
	"certs ca rotate":          "env",
	"certs issued":             "kind name since limit env",
	"certs trust":              "",
	"certs trust list":         "env",
	"certs trust anchor":       "host note env",
	"certs trust pin":          "spki-sha256 from-cert note env",
	"certs trust remove":       "env",
	"certs requests":           "",
	"certs requests list":      "env",
	"certs requests trust":     "host env",
	"certs requests dismiss":   "env",
	"certs client":             "",
	"certs client list":        "env",
	"certs client import":      "cert key env",
	"certs client show":        "pem env",
	"certs client rm":          "force env",
	"certs list":               "machine revoked live env",
	"certs grants":             "env",
	"certs grant":              "adopt decline revoke env",
	"certs issue":              "name csr client days out env",
	"certs revoke":             "env",
	"certs policy":             "env",
	"certs outage":             "strict serve-cached env",
	"egress ca":                "",
	"egress ca show":           "pem env",
	"egress ca rotate":         "env",
	"egress log":               "follow/f lines/n env",
	"egress unmute":            "",
	"egress adopt":             "env",
	"egress forget":            "env",
	"volume":                   "",
	"volume list":              "env",
	"volume show":              "env",
	"volume create":            "kind size member/m file secret-from-file secret-stdin env",
	"volume file":              "",
	"volume file list":         "env",
	"volume file show":         "env",
	"volume file set":          "from-file stdin text env",
	"volume file rm":           "env",
	"volume delete":            "env",
	"volume resize":            "env",
	"volume export":            "env",
	"volume import":            "name env",
	"volume snapshot":          "",
	"volume snapshot save":     "env",
	"volume snapshot list":     "env",
	"volume snapshot restore":  "env",
	"volume snapshot delete":   "env",
	"volume member":            "",
	"volume member add":        "path ro on-demand owner mode env",
	"volume member remove":     "env",
	"volume mount":             "machine path env",
	"volume unmount":           "machine env",
	"env":                      "",
	"env add-machine":          "box box-version cpus disk forward-ssh-agent memory parameter/P plugin-machines port vm",
	"env remove":               "keep-volumes delete-volumes",
	"volume request":           "",
	"volume request list":      "env",
	"volume request allow":     "member rw env",
	"volume request deny":      "env",
	"volume log":               "lines/n env",
	"ssh-agent":                "",
	"ssh-agent status":         "",
	"ssh-agent pending":        "watch/w env",
	"ssh-agent allow":          "minutes env",
	"ssh-agent deny":           "env",
	"ssh-agent set":            "key host confirm source off yes/y env",
	"ssh-agent reset":          "",
	"ssh-agent log":            "lines/n env",
	"incus-config":             "",
	"incus-config list":        "env",
	"incus-config allow":       "key/k yes/y env",
	"incus-config decline":     "key/k env",
	"incus-config revoke":      "key/k env",
	"incus-config allowlist":   "",
	"usb":                      "",
	"usb list":                 "",
	"usb status":               "",
	"usb attach":               "",
	"usb detach":               "",
	"plugin":                   "",
	"plugin list":              "env",
	"plugin status":            "env probe",
	"plugin enable":            "yes/y with-certs machines package env",
	"plugin update":            "package sha256 follow daemon-fetch yes/y machines allow-downgrade allow-publisher-change env",
	"plugin rollback":          "env",
	"plugin discard-update":    "env",
	"plugin settings":          "set reset env",
	"plugin decline":           "env",
	"plugin disable":           "delete-data yes/y env",
	"plugin call":              "header/H data env",
	"plugin egress":            "env",
	"plugin install":           "sha256 follow daemon-fetch as enable machines yes/y env",
	"plugin packages":          "json",
	"plugin inspect":           "",
	"plugin skill":             "package",
	"plugin uninstall":         "delete-data yes/y",
	"plugin pack":              "output/o arch rootfs force/f",
	"plugin payload":           "",
	"plugin sign":              "output/o force/f",
	"plugin trust":             "",
	"plugin trust list":        "json",
	"plugin trust add":         "name yes/y",
	"plugin trust remove":      "",
	"gossip":                   "",
	"gossip status":            "env",
	"gossip log":               "limit/n env",
	"gossip diff":              "against env",
	"gossip fetch":             "all env",
	"gossip push":              "force sign wait env",
	"gossip pushes":            "waiting env",
	"gossip approve":           "sign wait env",
	"gossip decline":           "env",
	"gossip remote":            "",
	"gossip remote ls":         "env",
	"gossip remote add":        "fetch-every no-fetch push-rule policy committer env",
	"gossip remote show":       "env",
	"gossip remote set":        "url fetch-every no-fetch push-rule policy clear-push-rule committer env",
	"gossip remote rm":         "env",
	"gossip remote credential": "kind user secret-file clear secret~ env",
	"gossip remote check":      "machine ref to kind label commits files bytes ff flagged recent env",
	"gossip remote proposals":  "env",
	"gossip remote confirm":    "yes/y env",
	"gossip remote decline":    "env",
	"introspect":               "",
	"introspect list":          "",
	"introspect grant":         "scope peer yes/y env",
	"introspect revoke":        "scope env",
	"introspect adopt":         "id env",
	"introspect decline":       "id env",
	"introspect endpoint":      "env",
	"introspect tools":         "",
	"introspect log":           "lines/n machine all env",
	"tailnet":                  "",
	"tailnet status":           "",
	"tailnet enable":           "incoming-only dns! ssh follow-recreate force/f wait! all env future!",
	"tailnet disable":          "force/f all env future",
	"tailnet on":               "",
	"tailnet off":              "force/f",
	"tailnet key":              "",
	"tailnet key set":          "env auth-key-file auth-key ephemeral",
	"tailnet key remove":       "env",
	"tailnet key status":       "env",
	"tailnet funnel":           "",
	"tailnet funnel status":    "",
	"tailnet funnel open":      "machine-port/p confirm-url force/f~",
	"tailnet funnel close":     "",
	"tailnet funnel decline":   "",
	"operation":                "cancel",
	"changes":                  "env machine kind by since lines/n",
	"completion":               "",
	"man":                      "",
	"box add":                  "name box-version checksum checksum-type force/f provider clean insecure/k cacert~ cert~ capath~ location-trusted~ download-checksum-type~ vm suggest-plugin",
	"box catalog":              "",
	"box catalog list":         "",
	"box catalog show":         "",
	"box catalog build":        "type force/f",
	"box create":               "name iso edition key-file disk keep-iso fetch-drivers accept-licence accept-license~",
	"box list":                 "box-info/i no-update-check/u~",
	"box plugins":              "suggest clear",
	"box outdated":             "global force~ insecure~",
	"box prune":                "dry-run/n force/f keep-active-boxes/k name provider~",
	"box remove":               "force/f all box-version provider all-providers~ vm",
	"box update":               "box provider~ force~ insecure~",
	"observe logs":             "follow/f lines/n since until grep/g severity/s unit/u boot trace source json on off forget from-start delete force",
	"observe telemetry":        "on off forget ebpf no-ebpf forget-ebpf",
	"observe traces":           "trace service/s name errors min-duration since until limit/n json",
	"observe metrics":          "name since until step label/l json",
	"observe status":           "",
	"snapshot delete":          "",
	"snapshot list":            "",
	"snapshot pop":             "provision! delete! start!",
	"snapshot push":            "",
	"snapshot restore":         "provision! start!",
	"snapshot save":            "force/f",
}

// unsupportedInventory are the Vagrant commands that answer with a sentence.
var unsupportedInventory = []string{"cloud", "login", "share", "rdp", "winrm", "winrm-config", "powershell", "serve", "push"}

// globalOptions are accepted by every command (-v only before the command's
// arguments make sense, but kong takes it anywhere).
const globalOptions = "color! machine-readable no-tty timestamp debug~ socket~ help/h version/v"

// flagLine writes the options of a node in the notation of inventory,
// sorted.
func flagLine(flags []*kong.Flag) string {
	var out []string
	for _, f := range flags {
		s := f.Name
		if f.Short != 0 {
			s += "/" + string(f.Short)
		}
		if f.Tag != nil && f.Tag.Negatable != "" {
			s += "!"
		}
		if f.Hidden {
			s += "~"
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func sortedWords(s string) string {
	w := strings.Fields(s)
	sort.Strings(w)
	return strings.Join(w, " ")
}

// walk calls f for every command node below n, with its path.
func walk(n *kong.Node, path string, f func(path string, n *kong.Node)) {
	for _, c := range n.Children {
		if c.Type != kong.CommandNode {
			continue
		}
		p := strings.TrimSpace(path + " " + c.Name)
		f(p, c)
		walk(c, p, f)
	}
}

func modelOf(t *testing.T) (*kong.Kong, *session) {
	t.Helper()
	s := &session{a: New("vagrant")}
	k, err := s.newParser(&CLI{})
	if err != nil {
		t.Fatal(err)
	}
	return k, s
}

// The model has every command and option of the old parser, and nothing
// else, and every command and option says what it does.
func TestModelHasEveryCommandAndOption(t *testing.T) {
	t.Parallel()
	k, _ := modelOf(t)
	if got := flagLine(k.Model.Flags); got != sortedWords(globalOptions) {
		t.Errorf("global options:\n got %s\nwant %s", got, sortedWords(globalOptions))
	}
	seen := map[string]bool{}
	walk(k.Model.Node, "", func(path string, n *kong.Node) {
		seen[path] = true
		if n.Hidden {
			return
		}
		want, ok := inventory[path]
		if !ok {
			t.Errorf("command %q isn't in the inventory", path)
			return
		}
		if got := flagLine(n.Flags); got != sortedWords(want) {
			t.Errorf("%s options:\n got %s\nwant %s", path, got, sortedWords(want))
		}
		if strings.TrimSpace(n.Help) == "" {
			t.Errorf("%s has no help", path)
		}
		for _, f := range n.Flags {
			if !f.Hidden && strings.TrimSpace(f.Help) == "" {
				t.Errorf("%s --%s has no help", path, f.Name)
			}
		}
		for _, a := range n.Positional {
			if !a.Tag.Hidden && strings.TrimSpace(a.Help) == "" {
				t.Errorf("%s argument %s has no help", path, a.Name)
			}
		}
	})
	for p := range inventory {
		if !seen[p] {
			t.Errorf("command %q of the inventory is missing from the model", p)
		}
	}
	for _, name := range unsupportedInventory {
		var found *kong.Node
		for _, c := range k.Model.Children {
			if c.Name == name {
				found = c
			}
		}
		switch {
		case found == nil:
			t.Errorf("unsupported command %q is missing", name)
		case !found.Hidden || !found.Passthrough:
			t.Errorf("unsupported command %q must be hidden and take any arguments", name)
		case !strings.Contains(found.Help, "."):
			t.Errorf("unsupported command %q has no reason: %q", name, found.Help)
		}
	}
	for _, name := range []string{"ui", "mcp"} {
		for _, c := range k.Model.Children {
			if c.Name == name && !c.Passthrough {
				t.Errorf("%s must take its arguments unparsed", name)
			}
		}
	}
}

// parseArgs runs the parser on a command line, as the program does.
func parseLine(t *testing.T, args ...string) (cli *CLI, rest []string, out, errOut string, code int) {
	t.Helper()
	var o, e syncBuffer
	a := New("vagrant")
	a.Version = "test"
	a.Stdout, a.Stderr = &o, &e
	s := &session{a: a}
	cli = &CLI{}
	k, err := s.newParser(cli)
	if err != nil {
		t.Fatal(err)
	}
	kargs, rest := splitArgs(k, args)
	_, code, done := s.parse(k, kargs)
	_ = done
	return cli, rest, o.String(), e.String(), code
}

func TestParsing(t *testing.T) {
	t.Parallel()
	t.Run("bundled short options and names after options", func(t *testing.T) {
		c, _, _, e, code := parseLine(t, "destroy", "-fg", "web")
		if code != 0 || !c.Destroy.Force || !c.Destroy.Graceful || !reflect.DeepEqual(c.Destroy.Machines, []string{"web"}) {
			t.Errorf("%d %s %+v", code, e, c.Destroy)
		}
	})
	t.Run("options after names", func(t *testing.T) {
		c, _, _, e, code := parseLine(t, "destroy", "web", "-f", "db")
		if code != 0 || !c.Destroy.Force || !reflect.DeepEqual(c.Destroy.Machines, []string{"web", "db"}) {
			t.Errorf("%d %s %+v", code, e, c.Destroy)
		}
	})
	t.Run("values after a space, after = and attached", func(t *testing.T) {
		c, _, _, e, code := parseLine(t, "ssh", "-c", "ls -l", "web")
		if code != 0 || c.SSH.Command == nil || *c.SSH.Command != "ls -l" {
			t.Errorf("-c: %d %s", code, e)
		}
		c, _, _, e, code = parseLine(t, "ssh", "-cls")
		if code != 0 || c.SSH.Command == nil || *c.SSH.Command != "ls" {
			t.Errorf("-cls: %d %s", code, e)
		}
		c, _, _, e, code = parseLine(t, "ssh", "--command=-x")
		if code != 0 || c.SSH.Command == nil || *c.SSH.Command != "-x" {
			t.Errorf("a value that starts with a dash: %d %s", code, e)
		}
		c, _, _, e, code = parseLine(t, "init", "-o", "-")
		if code != 0 || c.Init.Output != "-" {
			t.Errorf("-o -: %d %s %q", code, e, c.Init.Output)
		}
		c, _, _, e, code = parseLine(t, "up", "--provision-with=a,b", "--provision-with", "c")
		if code != 0 || !reflect.DeepEqual(cleanList(c.Up.ProvisionWith), []string{"a", "b", "c"}) {
			t.Errorf("--provision-with: %d %s %v", code, e, c.Up.ProvisionWith)
		}
	})
	t.Run("--[no-] switches say whether they were given", func(t *testing.T) {
		c, _, _, _, code := parseLine(t, "up", "--no-provision")
		if code != 0 || c.Up.Provision == nil || *c.Up.Provision {
			t.Errorf("--no-provision: %v", c.Up.Provision)
		}
		c, _, _, _, _ = parseLine(t, "up", "--provision")
		if c.Up.Provision == nil || !*c.Up.Provision {
			t.Errorf("--provision: %v", c.Up.Provision)
		}
		c, _, _, _, _ = parseLine(t, "up")
		if c.Up.Provision != nil || c.Up.Parallel != nil || c.Up.DestroyOnError != nil {
			t.Errorf("not given: %v", c.Up.Provision)
		}
	})
	t.Run("what follows -- is left alone", func(t *testing.T) {
		c, rest, _, e, code := parseLine(t, "ssh", "web", "--", "-v", "-o", "x")
		if code != 0 || !reflect.DeepEqual(c.SSH.Machines, []string{"web"}) || !reflect.DeepEqual(rest, []string{"-v", "-o", "x"}) {
			t.Errorf("%d %s %v %v", code, e, c.SSH.Machines, rest)
		}
	})
	t.Run("a lone dash is a name", func(t *testing.T) {
		c, _, _, _, code := parseLine(t, "status", "-")
		if code != 0 || !reflect.DeepEqual(c.Status.Machines, []string{"-"}) {
			t.Errorf("%d %v", code, c.Status.Machines)
		}
	})
	t.Run("global options before and after the command, and its subcommand", func(t *testing.T) {
		for _, args := range [][]string{
			{"--machine-readable", "box", "list"}, {"box", "--machine-readable", "list"}, {"box", "list", "--machine-readable"},
		} {
			c, _, _, e, code := parseLine(t, args...)
			if code != 0 || !c.MachineReadable {
				t.Errorf("%v: %d %s", args, code, e)
			}
		}
		c, _, _, _, _ := parseLine(t, "--no-color", "up")
		if c.Color == nil || *c.Color {
			t.Errorf("--no-color: %v", c.Color)
		}
	})
	t.Run("--socket before and after a command that takes its arguments unparsed", func(t *testing.T) {
		c, rest, _, e, code := parseLine(t, "--socket", "/x", "mcp", "--socket", "/y", "token", "list")
		if code != 0 || c.Socket != "/x" || !reflect.DeepEqual(c.MCP.Args, []string{"--socket", "/y", "token", "list"}) || rest != nil {
			t.Errorf("%d %s %q %v %v", code, e, c.Socket, c.MCP.Args, rest)
		}
		c, _, _, _, code = parseLine(t, "ui", "--", "-h", "--bogus")
		if code != 0 || !reflect.DeepEqual(c.UI.Args, []string{"--", "-h", "--bogus"}) {
			t.Errorf("ui: %d %v", code, c.UI.Args)
		}
	})
	t.Run("mistakes name the option and show the usage of the command", func(t *testing.T) {
		for _, c := range []struct {
			args []string
			want string
		}{
			{[]string{"up", "--frob"}, "unknown flag --frob"},
			{[]string{"destroy", "-z"}, "unknown flag -z"},
			{[]string{"ssh", "--command"}, "--command"},
			{[]string{"box", "list", "--force"}, "unknown flag --force"},
			{[]string{"box", "frob"}, "frob"},
			{[]string{"frob"}, "frob"},
			{[]string{"completion", "fish"}, "fish"},
		} {
			_, _, out, e, code := parseLine(t, c.args...)
			if code != 1 || !strings.Contains(e, c.want) || !strings.Contains(e, "vagrant: error: ") || out != "" {
				t.Errorf("%v: exit %d, stdout %q, stderr %q, want %q", c.args, code, out, e, c.want)
			}
		}
	})
}

// Help is on standard output and ends with exit 0, for every command.
func TestEveryCommandHasHelp(t *testing.T) {
	t.Parallel()
	k, _ := modelOf(t)
	// Each command's help is a parser made and run, which is the slow part (under the race detector most of all): they go side by side.
	t.Run("commands", func(t *testing.T) {
		walk(k.Model.Node, "", func(path string, n *kong.Node) {
			if n.Hidden || n.Passthrough { // these pass -h on to the daemon's own command
				return
			}
			t.Run(path, func(t *testing.T) {
				t.Parallel()
				_, _, out, e, code := parseLine(t, append(strings.Fields(path), "--help")...)
				if code != 0 || !strings.Contains(out, "Usage: vagrant "+path) || e != "" {
					t.Errorf("%s --help: exit %d\n%s%s", path, code, out, e)
				}
				// A command with subcommands lists them.
				for _, c := range n.Children {
					if c.Type == kong.CommandNode && !c.Hidden && !strings.Contains(out, c.Name) {
						t.Errorf("%s --help doesn't list %s", path, c.Name)
					}
				}
			})
		})
	})
	_, _, out, _, code := parseLine(t, "--help")
	if code != 0 {
		t.Fatal(code)
	}
	for _, c := range k.Model.Children {
		if c.Hidden {
			if !strings.Contains(out, c.Name) { // named on the line of commands that are not available
				t.Errorf("--help doesn't name %s", c.Name)
			}
			continue
		}
		if !strings.Contains(out, c.Name) {
			t.Errorf("--help doesn't list %s", c.Name)
		}
	}
	contains(t, "--help", out, "Common commands", "Not available here")
}

// The completion scripts name every command, subcommand and option that the
// help shows, and none that it hides; bash can read them.
func TestCompletionScriptsListEverything(t *testing.T) {
	t.Parallel()
	k, _ := modelOf(t)
	for _, shell := range []string{"bash", "zsh"} {
		script := completionScript(k, "vagrant", shell)
		contains(t, shell+" completion", script, "complete -F _vagrant vagrant")
		if shell == "zsh" {
			contains(t, "zsh completion", script, "bashcompinit")
		}
		walk(k.Model.Node, "", func(path string, n *kong.Node) {
			if n.Hidden {
				if len(strings.Fields(path)) == 1 {
					lacks(t, shell+" completion", lineWith(script, "\"\") names="), " "+n.Name+" ")
				}
				return
			}
			parts := strings.Fields(path)
			switch len(parts) {
			case 1:
				contains(t, shell+" command", script, n.Name)
			case 2:
				contains(t, shell+" subcommand "+path, script, parts[0]+"/"+parts[1]+"/*)")
			default:
				contains(t, shell+" subcommand "+path, script, strings.Join(parts, "/")+")")
			}
			for _, group := range n.AllFlags(true) {
				for _, f := range group {
					want := "--" + f.Name
					var key string
					switch len(parts) {
					case 1:
						key = parts[0] + "/*/*"
					case 2:
						key = parts[0] + "/" + parts[1] + "/*"
					default:
						key = strings.Join(parts, "/")
					}
					line := lineWith(script, key+")")
					if !strings.Contains(line, want+" ") && !strings.Contains(line, want+"\"") {
						t.Errorf("%s completion of %q lacks %s: %s", shell, path, want, line)
					}
					if f.Tag != nil && f.Tag.Negatable != "" && !strings.Contains(line, "--no-"+f.Name) {
						t.Errorf("%s completion of %q lacks --no-%s", shell, path, f.Name)
					}
				}
			}
		})
		lacks(t, shell+" completion", script, "--install-provider", "--debug", "--socket", "--accept-license ", "--cacert")
	}
	if _, err := exec.LookPath("bash"); err == nil {
		cmd := exec.Command("bash", "-n")
		cmd.Stdin = strings.NewReader(completionScript(k, "vagrant", "bash"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("bash -n: %v\n%s", err, out)
		}
	}
}

func lineWith(text, sub string) string {
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, sub) {
			return l
		}
	}
	return ""
}

// What a completion function answers, run by bash.
func TestBashCompletionAnswers(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	k, _ := modelOf(t)
	script := completionScript(k, "vagrant", "bash")
	ask := func(words ...string) []string {
		cur := words[len(words)-1]
		prog := script + fmt.Sprintf("\nCOMP_WORDS=(%s); COMP_CWORD=%d; _vagrant; printf '%%s\\n' \"${COMPREPLY[@]}\"\n", shellWords(words), len(words)-1)
		_ = cur
		out, err := exec.Command(bash, "-c", prog).Output()
		if err != nil {
			t.Fatalf("%v: %v", words, err)
		}
		return strings.Fields(string(out))
	}
	has := func(got []string, want ...string) {
		t.Helper()
		for _, w := range want {
			found := false
			for _, g := range got {
				found = found || g == w
			}
			if !found {
				t.Errorf("%v lacks %q", got, w)
			}
		}
	}
	has(ask("vagrant", "sn"), "snapshot")
	has(ask("vagrant", "box", ""), "add", "create", "prune")
	has(ask("vagrant", "box", "create", "--"), "--iso", "--keep-iso", "--fetch-drivers", "--accept-licence", "--machine-readable")
	has(ask("vagrant", "up", "--no"), "--no-provision", "--no-color", "--no-tty")
	has(ask("vagrant", "snapshot", "pop", "--"), "--delete", "--no-delete")
}

func shellWords(w []string) string {
	var q []string
	for _, s := range w {
		q = append(q, "'"+s+"'")
	}
	return strings.Join(q, " ")
}

// The shape of a command with subcommands that take an optional machine, paired
// switches and -f, as the merge of a new command will declare it.
type exampleTailnet struct {
	Status struct{ machineArgs } `cmd:"" default:"withargs" help:"Shows the tailnet state."`
	Enable struct {
		machineArgs
		IncomingOnly   bool  `name:"incoming-only" help:"Only accept connections."`
		DNS            *bool `name:"dns" negatable:"" help:"Use the tailnet DNS."`
		SSH            bool  `name:"ssh" help:"Tailscale SSH."`
		FollowRecreate bool  `name:"follow-recreate" help:"Follow a recreated machine."`
		Force          bool  `short:"f" help:"Without asking."`
		Wait           *bool `name:"wait" negatable:"" help:"Wait until it is up."`
	} `cmd:"" help:"Enables it."`
	Disable struct {
		machineArgs
		Force bool `short:"f" help:"Without asking."`
	} `cmd:"" help:"Disables it."`
}

func TestExampleTailnetShape(t *testing.T) {
	t.Parallel()
	var cli struct {
		Globals
		Tailnet exampleTailnet `cmd:"" help:"Tailnet."`
	}
	k, err := kong.New(&cli, kong.Exit(func(int) {}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.Parse(hoistArguments(k, []string{"tailnet", "enable", "web", "-f", "--no-dns", "--no-wait", "--ssh"})); err != nil {
		t.Fatal(err)
	}
	e := cli.Tailnet.Enable
	if !e.Force || !e.SSH || e.DNS == nil || *e.DNS || e.Wait == nil || *e.Wait || !reflect.DeepEqual(e.Machines, []string{"web"}) {
		t.Errorf("%+v", e)
	}
	cli.Tailnet = exampleTailnet{}
	if _, err := k.Parse([]string{"tailnet", "disable", "-f"}); err != nil || !cli.Tailnet.Disable.Force {
		t.Errorf("disable: %v %+v", err, cli.Tailnet.Disable)
	}
	cli.Tailnet = exampleTailnet{}
	if _, err := k.Parse([]string{"tailnet", "web"}); err != nil || !reflect.DeepEqual(cli.Tailnet.Status.Machines, []string{"web"}) {
		t.Errorf("default status: %v %+v", err, cli.Tailnet.Status)
	}
}
