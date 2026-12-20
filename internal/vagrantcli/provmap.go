package vagrantcli

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// provInfo is one provisioner of a machine, in the Vagrantfile's order.
type provInfo struct {
	Name    string
	Type    string // shell, file, ansible_local, ansible
	Run     api.RunPolicy
	Line    int
	Ansible *hostAnsible // for Type "ansible": runs on the host
}

func (p provInfo) host() bool { return p.Type == "ansible" }

// segment is a run of provisioners that the daemon runs, or one the CLI runs.
// Provisioning goes through the segments in order.
type segment struct {
	Host   *provInfo
	Daemon []provInfo
}

// Names the provisioner types use; a provisioner can't be named like one,
// because --provision-with matches names and types alike.
var provTypes = map[string]bool{"shell": true, "file": true, "ansible_local": true, "ansible": true}

const maxScript = 4 << 20

func (mp *mapper) provisioners(ms *api.MachineSpec, plan *machinePlan, m vagrantfile.Machine) {
	count := map[string]int{}
	names := map[string]bool{}
	for _, p := range mp.orderProvisioners(m.Provisioners) {
		setting := `config.vm.provision "` + p.Type + `"`
		if p.Name != "" {
			setting += fmt.Sprintf(" (%s)", p.Name)
		}
		run := api.RunPolicy(strings.TrimPrefix(strings.ToLower(p.Run), ":"))
		if run == "" {
			run = api.RunOnce
		}
		if run != api.RunOnce && run != api.RunAlways && run != api.RunNever {
			mp.problem(p.Line, setting, "run: %q isn't once, always or never", p.Run)
			continue
		}
		name := p.Name
		if name == "" {
			for {
				count[p.Type]++
				name = fmt.Sprintf("%s-%d", p.Type, count[p.Type])
				if !names[name] {
					break
				}
			}
		}
		if provTypes[name] {
			mp.problem(p.Line, setting, "the name %q is also a provisioner type, and --provision-with would match both; pick another name", name)
			continue
		}
		if names[name] {
			mp.problem(p.Line, setting, "the name %q is used by another provisioner of this machine", name)
			continue
		}
		o := newOpts(setting, p.Options)
		o.ignore("name", "type", "run", "before", "after")
		info := provInfo{Name: name, Type: p.Type, Run: run, Line: p.Line}
		var spec *api.ProvisionerSpec
		switch p.Type {
		case "shell":
			sh := mp.shell(o, p.Line, setting)
			if sh != nil {
				sh.Name, sh.Run = api.ProvisionerName(name), run
				spec = &api.ProvisionerSpec{Shell: &sh.ShellProvisioner}
				mp.out.KeepColor[m.Name+"/"+name] = sh.keepColor
				mp.out.Secrets = append(mp.out.Secrets, sh.secrets...)
			}
		case "file":
			f := mp.file(o, p.Line, setting)
			if f != nil {
				f.Name, f.Run = api.ProvisionerName(name), run
				spec = &api.ProvisionerSpec{File: f}
			}
		case "ansible_local":
			a := mp.ansibleLocal(o, p.Line, setting, m)
			if a != nil {
				a.Name, a.Run = api.ProvisionerName(name), run
				spec = &api.ProvisionerSpec{Ansible: a}
			}
		case "ansible":
			h := mp.hostAnsibleOptions(o, p.Line, setting)
			if h != nil {
				info.Ansible = h
			}
		default:
			mp.problem(p.Line, setting, "this provisioner isn't supported; the supported ones are shell, file, ansible_local and ansible (on the host)")
			continue
		}
		o.leftovers()
		for _, e := range o.errs {
			mp.problem(p.Line, setting, "%s", e)
		}
		if len(o.errs) > 0 || (spec == nil && info.Ansible == nil) {
			continue
		}
		names[name] = true
		plan.Provs = append(plan.Provs, info)
		if spec != nil {
			ms.Provisioners = append(ms.Provisioners, *spec)
			plan.provSrc = append(plan.provSrc, p)
		}
		if info.host() {
			hp := info
			plan.Segs = append(plan.Segs, segment{Host: &hp})
		} else if n := len(plan.Segs); n > 0 && plan.Segs[n-1].Host == nil {
			plan.Segs[n-1].Daemon = append(plan.Segs[n-1].Daemon, info)
		} else {
			plan.Segs = append(plan.Segs, segment{Daemon: []provInfo{info}})
		}
	}
}

// shellResult is a shell provisioner and what the CLI keeps about it.
type shellResult struct {
	api.ShellProvisioner
	keepColor bool
	secrets   []string
}

// shell maps the options of a shell provisioner (and of a trigger's
// run_remote). Every option is honoured, warned about or refused.
func (mp *mapper) shell(o *opts, line int, setting string) *shellResult {
	r := &shellResult{ShellProvisioner: api.NewShellProvisioner("", "")}
	inline, hasInline := o.str("inline")
	p, hasPath := o.str("path")
	switch {
	case hasInline && hasPath:
		o.errf("give inline or path, not both")
	case !hasInline && !hasPath:
		o.errf("give inline (the script) or path (a script file or an https address)")
	}
	binary := o.boolean("binary", false)
	script := inline
	if hasPath {
		var err error
		script, err = mp.scriptFile(o, p)
		if err != nil {
			o.errf("%v", err)
		}
	} else {
		// A checksum only makes sense for a script that was fetched.
		o.ignore("md5", "sha1", "sha256", "sha384", "sha512")
		for _, k := range []string{"md5", "sha1", "sha256", "sha384", "sha512"} {
			if o.has(k) {
				o.errf("%s applies to a script given as path", k)
			}
		}
	}
	if !binary {
		script = strings.ReplaceAll(script, "\r\n", "\n")
	}
	if len(script) > maxScript {
		o.errf("the script is larger than %d MiB", maxScript>>20)
	}
	r.Script = script
	if mp.windows && hasPath {
		// A batch file runs under cmd.exe; anything else under PowerShell.
		switch strings.ToLower(path.Ext(p)) {
		case ".bat", ".cmd":
			r.Interpreter = api.InterpreterCmd
		}
	}
	if v, ok := o.take("args"); ok {
		switch t := v.(type) {
		case string:
			words, special, err := splitWords(t)
			if err != nil {
				o.errf("args: %v", err)
			}
			if special {
				mp.s.ui.WarnOnce("args-special:"+setting, mp.cur, fmt.Sprintf("%s: args as one string is split at spaces and quotes only; $, `, ;, |, &, <, >, *, ~ and the like are passed on as they are, not expanded. Give args as a list to say so.", setting))
			}
			r.Args = words
		case []any:
			for _, e := range t {
				if _, isMap := e.(map[string]any); isMap {
					o.errf("args must be a string or a list of strings")
					break
				}
				r.Args = append(r.Args, scalar(e))
			}
		default:
			o.errf("args must be a string or a list of strings")
		}
	}
	if env, ok := o.strMap("env"); ok {
		r.Env = env
	}
	r.Privileged = o.boolean("privileged", true)
	r.Reboot = o.boolean("reboot", false)
	r.keepColor = o.boolean("keep_color", false)
	if o.boolean("sensitive", false) {
		for k, v := range r.Env {
			r.SensitiveEnv = append(r.SensitiveEnv, k)
			r.secrets = append(r.secrets, v)
		}
		sortStrings(r.SensitiveEnv)
		r.secrets = append(r.secrets, r.Args...)
	}
	if o.has("upload_path") {
		o.ignore("upload_path")
		mp.s.ui.WarnOnce("upload_path:"+setting, mp.cur, fmt.Sprintf("%s: upload_path has no effect; the daemon decides where a script is put in the machine.", setting))
	}
	if o.has("powershell_args") || o.has("powershell_elevated_interactive") {
		o.ignore("powershell_args", "powershell_elevated_interactive")
		o.errf("the PowerShell options (powershell_args, powershell_elevated_interactive) aren't supported: scripts run under PowerShell with its profile off and execution policy bypassed, or under cmd.exe for .bat and .cmd files")
	}
	return r
}

var checksumKinds = []struct {
	key string
	new func() hash.Hash
}{
	{"md5", md5.New}, {"sha1", sha1.New}, {"sha256", sha256.New}, {"sha384", sha512.New384}, {"sha512", sha512.New},
}

// scriptFile reads a script given as path: a file relative to the Vagrantfile,
// or an https address. A remote script is checked against the checksum
// options that were given. Plain http is refused: the script runs as root.
func (mp *mapper) scriptFile(o *opts, p string) (string, error) {
	var body []byte
	switch {
	case strings.HasPrefix(p, "https://"):
		if mp.dry {
			o.ignore("md5", "sha1", "sha256", "sha384", "sha512")
			return "", nil
		}
		b, err := mp.fetch(p)
		if err != nil {
			return "", err
		}
		body = b
	case strings.HasPrefix(p, "http://"):
		return "", fmt.Errorf("the script %s is fetched over plain http; use https, because the script runs as root", p)
	case strings.Contains(p, "://"):
		return "", fmt.Errorf("the script address %q isn't an https address or a file", p)
	default:
		host, err := mp.hostPath(p)
		if err != nil {
			return "", err
		}
		b, err := os.ReadFile(host)
		if err != nil {
			return "", fmt.Errorf("can't read the script: %v", err)
		}
		body = b
	}
	for _, k := range checksumKinds {
		want, ok := o.str(k.key)
		if !ok {
			continue
		}
		h := k.new()
		h.Write(body)
		if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, strings.TrimSpace(want)) {
			return "", fmt.Errorf("the script %s doesn't match its %s checksum (got %s)", p, k.key, got)
		}
	}
	return string(body), nil
}

// fetch downloads a remote script once per run.
func (mp *mapper) fetch(u string) ([]byte, error) {
	if s, ok := mp.remote[u]; ok {
		return []byte(s), nil
	}
	if _, err := url.Parse(u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(mp.s.ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := mp.s.a.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("can't fetch %s: %v", u, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("can't fetch %s: %s", u, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxScript+1))
	if err != nil {
		return nil, fmt.Errorf("can't fetch %s: %v", u, err)
	}
	mp.remote[u] = string(b)
	return b, nil
}

// --- file -----------------------------------------------------------------

// file maps the file provisioner. The source is packed into an archive that is
// uploaded before the spec is sent. A folder is uploaded as the folder, so the
// destination holds it by its name, or, if the source ends in a slash, as its
// contents.
func (mp *mapper) file(o *opts, line int, setting string) *api.FileProvisioner {
	src, ok1 := o.str("source")
	dst, ok2 := o.str("destination")
	if !ok1 || src == "" {
		o.errf("source is needed")
	}
	if !ok2 || dst == "" {
		o.errf("destination is needed")
	}
	if len(o.errs) > 0 {
		return nil
	}
	dest, err := mp.guestPath(dst)
	if err != nil {
		o.errf("destination: %v", err)
		return nil
	}
	host, err := mp.hostPath(src)
	if err != nil {
		o.errf("source: %v", err)
		return nil
	}
	contents := strings.HasSuffix(host, "/")
	if mp.dry {
		if _, err := os.Stat(host); err != nil {
			o.errf("source: %v", err)
			return nil
		}
		return &api.FileProvisioner{Type: api.ProvFile, Upload: api.UploadID(strings.Repeat("0", 64)), Destination: api.GuestPath(dest)}
	}
	a, err := buildArchive(host, contents)
	if err != nil {
		o.errf("source: %v", err)
		return nil
	}
	if a.Entries == 0 {
		a.remove()
		o.errf("source: %s holds nothing to upload", src)
		return nil
	}
	if contents && a.Entries == 1 {
		mp.s.ui.WarnOnce("one-entry:"+setting+src, mp.cur, fmt.Sprintf("%s: %s holds a single entry, which is uploaded as an entry named after itself, as a folder is; with more entries, its contents go straight into the destination.", setting, src))
	}
	mp.out.Archives = append(mp.out.Archives, a)
	return &api.FileProvisioner{Type: api.ProvFile, Upload: api.UploadID(a.ID), Destination: api.GuestPath(dest)}
}

// guestPath makes a destination in the machine absolute: a relative one, or
// one starting with ~ or $HOME, is under the SSH user's home folder.
func (mp *mapper) guestPath(p string) (string, error) {
	home := "/home/" + mp.sshUser()
	if mp.sshUser() == "root" {
		home = "/root"
	}
	trail := strings.HasSuffix(p, "/")
	switch {
	case p == "~" || strings.HasPrefix(p, "~/"):
		p = home + strings.TrimPrefix(p, "~")
	case p == "$HOME" || strings.HasPrefix(p, "$HOME/") || strings.HasPrefix(p, "${HOME}/"):
		p = home + strings.TrimPrefix(strings.TrimPrefix(p, "$HOME"), "${HOME}")
	case strings.Contains(p, "$"):
		return "", fmt.Errorf("%q: variables other than $HOME aren't expanded", p)
	case !strings.HasPrefix(p, "/"):
		p = home + "/" + p
	}
	c := path.Clean(p)
	if trail && c != "/" {
		c += "/"
	}
	return c, nil
}

func (mp *mapper) sshUser() string {
	for _, m := range mp.cfg.Machines {
		if m.Name == mp.cur && m.SSH.Username != "" {
			return m.SSH.Username
		}
	}
	return api.DefaultSSHUser
}

// --- ansible_local --------------------------------------------------------

func (mp *mapper) ansibleLocal(o *opts, line int, setting string, m vagrantfile.Machine) *api.AnsibleLocalProvisioner {
	a := api.NewAnsibleLocal("", "")
	if v, ok := o.str("playbook"); ok {
		a.Playbook = v
	} else {
		o.errf("playbook is needed")
	}
	if v, ok := o.str("provisioning_path"); ok {
		if !strings.HasPrefix(v, "/") {
			o.errf("provisioning_path must be an absolute path in the machine")
		}
		a.ProvisioningPath = api.GuestPath(v)
	}
	a.InventoryPath, _ = o.str("inventory_path")
	if l, ok := o.strs("limit"); ok {
		a.Limit = strings.Join(l, ",")
	}
	a.Tags, _ = o.strs("tags")
	a.SkipTags, _ = o.strs("skip_tags")
	a.GalaxyRoleFile, _ = o.str("galaxy_role_file")
	a.Become = o.boolean("become", false)
	a.Install = o.boolean("install", true)
	if v, ok := o.take("extra_vars"); ok {
		switch t := v.(type) {
		case map[string]any:
			a.ExtraVars = t
		default:
			o.errf("extra_vars must be a hash (a file reference like \"@vars.yml\" isn't supported)")
		}
	}
	if v, ok := o.strs("raw_arguments"); ok {
		a.RawArguments = v
	}
	// Options that become Ansible arguments.
	if v, ok := o.take("verbose"); ok {
		switch t := v.(type) {
		case bool:
			if t {
				a.RawArguments = append(a.RawArguments, "-v")
			}
		case string:
			t = strings.TrimPrefix(t, "-")
			if t == "" || strings.Trim(t, "v") != "" {
				o.errf("verbose must be true or a string of v's such as \"vvv\"")
			} else {
				a.RawArguments = append(a.RawArguments, "-"+t)
			}
		default:
			o.errf("verbose must be true or a string of v's such as \"vvv\"")
		}
	}
	if v, ok := o.str("vault_password_file"); ok {
		a.RawArguments = append(a.RawArguments, "--vault-password-file="+v)
	}
	if v, ok := o.str("start_at_task"); ok {
		a.RawArguments = append(a.RawArguments, "--start-at-task="+v)
	}
	if v, ok := o.str("install_mode"); ok && v != "default" {
		o.errf("install_mode %q isn't supported; Ansible is installed from the distribution's packages (or install: false)", v)
	}
	if o.has("compatibility_mode") {
		o.ignore("compatibility_mode")
		mp.s.ui.WarnOnce("compat:"+setting, mp.cur, fmt.Sprintf("%s: compatibility_mode has no effect.", setting))
	}
	for _, k := range []string{"become_user", "config_file", "groups", "host_vars", "playbook_command", "galaxy_command", "pip_install_cmd", "pip_args", "version", "ask_vault_pass", "host_key_checking", "galaxy_roles_path"} {
		if o.has(k) {
			o.ignore(k)
			o.errf("%s isn't supported by ansible_local here (the API has no field for it); use raw_arguments, or the ansible provisioner, which runs on the host", k)
		}
	}
	// The playbook comes from a synced folder unless the machine has none that
	// holds provisioning_path; then the file would not be found.
	dir := string(a.ProvisioningPath)
	if dir == "" {
		dir = "/vagrant"
	}
	covered := false
	for _, f := range m.Folders {
		if !f.Disabled && (dir == f.Guest || strings.HasPrefix(dir, strings.TrimSuffix(f.Guest, "/")+"/")) {
			covered = true
		}
	}
	if !covered {
		o.errf("provisioning_path %s isn't inside a synced folder of this machine, so the playbook would not be found in it", dir)
	}
	return &a
}

// --- ansible (on the host) -----------------------------------------------

// hostAnsible is an ansible provisioner: ansible-playbook runs on the host,
// against the machine's SSH.
type hostAnsible struct {
	Playbook      string
	InventoryPath string
	Limit         []string
	Tags          []string
	SkipTags      []string
	ExtraVars     map[string]any
	Become        bool
	BecomeUser    string
	Args          []string // raw_arguments and what verbose and the like become
	Command       string
	GalaxyFile    string
	GalaxyPath    string
	ConfigFile    string
	HostKeyCheck  *bool
	Groups        map[string][]string
	HostVars      map[string]map[string]string
	ForceUser     string
}

func (mp *mapper) hostAnsibleOptions(o *opts, line int, setting string) *hostAnsible {
	h := &hostAnsible{}
	if v, ok := o.str("playbook"); ok {
		if p, err := mp.hostPath(v); err != nil {
			o.errf("playbook: %v", err)
		} else if !mp.dry {
			if _, err := os.Stat(p); err != nil {
				o.errf("playbook: %v", err)
			}
			h.Playbook = p
		}
	} else {
		o.errf("playbook is needed")
	}
	if v, ok := o.str("inventory_path"); ok {
		p, err := mp.hostPath(v)
		if err != nil {
			o.errf("inventory_path: %v", err)
		}
		h.InventoryPath = p
	}
	h.Limit, _ = o.strs("limit")
	h.Tags, _ = o.strs("tags")
	h.SkipTags, _ = o.strs("skip_tags")
	h.Become = o.boolean("become", false)
	h.BecomeUser, _ = o.str("become_user")
	h.Command, _ = o.str("playbook_command")
	h.ConfigFile, _ = o.str("config_file")
	h.ForceUser, _ = o.str("force_remote_user")
	if v, ok := o.take("host_key_checking"); ok {
		if b, isBool := v.(bool); isBool {
			h.HostKeyCheck = &b
		} else {
			o.errf("host_key_checking must be true or false")
		}
	}
	if v, ok := o.take("extra_vars"); ok {
		if mv, isMap := v.(map[string]any); isMap {
			h.ExtraVars = mv
		} else {
			o.errf("extra_vars must be a hash")
		}
	}
	if v, ok := o.strs("raw_arguments"); ok {
		h.Args = append(h.Args, v...)
	}
	if v, ok := o.take("verbose"); ok {
		switch t := v.(type) {
		case bool:
			if t {
				h.Args = append(h.Args, "-v")
			}
		case string:
			if t = strings.TrimPrefix(t, "-"); t != "" && strings.Trim(t, "v") == "" {
				h.Args = append(h.Args, "-"+t)
			} else {
				o.errf("verbose must be true or a string of v's such as \"vvv\"")
			}
		}
	}
	if v, ok := o.str("vault_password_file"); ok {
		p, err := mp.hostPath(v)
		if err != nil {
			o.errf("vault_password_file: %v", err)
		}
		h.Args = append(h.Args, "--vault-password-file="+p)
	}
	if v, ok := o.str("start_at_task"); ok {
		h.Args = append(h.Args, "--start-at-task="+v)
	}
	h.GalaxyFile, _ = o.str("galaxy_role_file")
	h.GalaxyPath, _ = o.str("galaxy_roles_path")
	if v, ok := o.take("groups"); ok {
		g, err := groupsOf(v)
		if err != nil {
			o.errf("groups: %v", err)
		}
		h.Groups = g
	}
	if v, ok := o.take("host_vars"); ok {
		hv, err := hostVarsOf(v)
		if err != nil {
			o.errf("host_vars: %v", err)
		}
		h.HostVars = hv
	}
	if o.has("compatibility_mode") {
		o.ignore("compatibility_mode")
		mp.s.ui.WarnOnce("compat:"+setting, mp.cur, fmt.Sprintf("%s: compatibility_mode has no effect.", setting))
	}
	for _, k := range []string{"ask_become_pass", "ask_vault_pass", "raw_ssh_args", "inventory_path_extra"} {
		if o.has(k) {
			o.ignore(k)
			o.errf("%s isn't supported (it needs input or changes how the SSH connection is made)", k)
		}
	}
	return h
}

func groupsOf(v any) (map[string][]string, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("must be a hash of group names to lists of machines")
	}
	out := map[string][]string{}
	for k, e := range m {
		switch t := e.(type) {
		case string:
			out[k] = []string{t}
		case []any:
			for _, x := range t {
				s, isStr := x.(string)
				if !isStr {
					return nil, fmt.Errorf("group %q must list names", k)
				}
				out[k] = append(out[k], s)
			}
		default:
			return nil, fmt.Errorf("group %q must list names", k)
		}
	}
	return out, nil
}

func hostVarsOf(v any) (map[string]map[string]string, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("must be a hash of machine names to hashes of variables")
	}
	out := map[string]map[string]string{}
	for host, e := range m {
		vars, ok := e.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("the variables of %q must be a hash", host)
		}
		out[host] = map[string]string{}
		for k, x := range vars {
			switch t := x.(type) {
			case string, float64, bool:
				out[host][k] = scalar(t)
			default:
				return nil, fmt.Errorf("the variable %s of %q must be a string, a number or true/false", k, host)
			}
		}
	}
	return out, nil
}

// orderProvisioners puts provisioners with before: or after: where they ask
// to be. The loader reports them as written (a name, "all" or "each") and in
// their final order otherwise. A provisioner that is placed before or after a
// name goes next to it (several for one name keep their own order); "all"
// goes first or last; "each" is repeated before or after every provisioner that
// isn't placed relative to another, under the name "<name>@<that one>".
func (mp *mapper) orderProvisioners(in []vagrantfile.Provisioner) []vagrantfile.Provisioner {
	var plain, rel []vagrantfile.Provisioner
	for _, p := range in {
		if p.Before != "" || p.After != "" {
			rel = append(rel, p)
		} else {
			plain = append(plain, p)
		}
	}
	if len(rel) == 0 {
		return in
	}
	known := map[string]bool{}
	for _, p := range plain {
		if p.Name != "" {
			known[p.Name] = true
		}
	}
	relNames := map[string]bool{}
	for _, p := range rel {
		relNames[p.Name] = true
	}
	var list []string
	for n := range known {
		list = append(list, n)
	}
	sortStrings(list)
	type slot struct{ before, after []vagrantfile.Provisioner }
	at := map[string]*slot{}
	var first, last []vagrantfile.Provisioner
	var eachBefore, eachAfter []vagrantfile.Provisioner
	for _, p := range rel {
		setting := `config.vm.provision "` + p.Type + `"`
		if p.Before != "" && p.After != "" {
			mp.problem(p.Line, setting, "give before: or after:, not both")
			continue
		}
		which, target := "before", p.Before
		if p.After != "" {
			which, target = "after", p.After
		}
		q := p
		q.Before, q.After = "", ""
		switch target {
		case "all":
			if which == "before" {
				first = append(first, q)
			} else {
				last = append(last, q)
			}
			continue
		case "each":
			if which == "before" {
				eachBefore = append(eachBefore, q)
			} else {
				eachAfter = append(eachAfter, q)
			}
			continue
		}
		if relNames[target] && !known[target] {
			mp.problem(p.Line, setting, "%s: %q is itself placed with before: or after:, which isn't supported; name a provisioner without one", which, target)
			continue
		}
		if !known[target] {
			have := "none of the provisioners has a name"
			if len(list) > 0 {
				have = "the names are " + strings.Join(list, ", ")
			}
			mp.problem(p.Line, setting, "%s: %q is not the name of a provisioner (%s)", which, target, have)
			continue
		}
		if at[target] == nil {
			at[target] = &slot{}
		}
		if which == "before" {
			at[target].before = append(at[target].before, q)
		} else {
			at[target].after = append(at[target].after, q)
		}
	}
	dup := func(p vagrantfile.Provisioner, on vagrantfile.Provisioner) vagrantfile.Provisioner {
		if p.Name != "" {
			t := on.Name
			if t == "" {
				t = on.Type
			}
			p.Name += "@" + t
		}
		return p
	}
	out := append([]vagrantfile.Provisioner{}, first...)
	for _, p := range plain {
		for _, e := range eachBefore {
			out = append(out, dup(e, p))
		}
		if sl := at[p.Name]; sl != nil && p.Name != "" {
			out = append(out, sl.before...)
		}
		out = append(out, p)
		if sl := at[p.Name]; sl != nil && p.Name != "" {
			out = append(out, sl.after...)
		}
		for _, e := range eachAfter {
			out = append(out, dup(e, p))
		}
	}
	return append(out, last...)
}
