package vagrantcli

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// mapped is a Vagrantfile turned into what the daemon takes, plus what the CLI
// keeps for itself.
type mapped struct {
	Spec     api.EnvironmentSpec
	Machines []*machinePlan // parallel to Spec.Machines
	Archives []*archive     // to upload before the spec is sent
	// Secrets are values that must never be printed.
	Secrets []string
	// KeepColor lists provisioners ("machine/name") whose colours are kept.
	KeepColor map[string]bool
}

func (m *mapped) plan(name string) *machinePlan {
	for _, p := range m.Machines {
		if p.Name == name {
			return p
		}
	}
	return nil
}

func (m *mapped) cleanup() {
	for _, a := range m.Archives {
		a.remove()
	}
}

// machinePlan is one machine's mapping, with where each part of its spec came
// from, so that the daemon's complaints can name Vagrantfile lines.
type machinePlan struct {
	Name     string
	Cfg      vagrantfile.Machine
	Provs    []provInfo
	Segs     []segment
	Triggers []trigger
	// spec index -> Vagrantfile index
	netSrc, folderSrc []int
	provSrc           []vagrantfile.Provisioner
}

func (m *machinePlan) hasHost() bool {
	for _, s := range m.Segs {
		if s.Host != nil {
			return true
		}
	}
	return false
}

// mapper builds a mapped. It collects every problem and goes on, so that the
// user sees all of them at once.
type mapper struct {
	s     *session
	proj  *project
	cfg   *vagrantfile.Config
	dry   bool // read and check, but fetch nothing and make no archives
	out   *mapped
	probs []string
	cur   string // current machine name, for messages
	// windows is set while a machine with config.vm.guest = :windows is mapped.
	windows bool
	remote  map[string]string
}

// problem records something the CLI can't honour.
func (mp *mapper) problem(line int, setting, format string, a ...any) {
	where := mp.s.display(mp.proj.File)
	if line > 0 {
		where += ":" + strconv.Itoa(line)
	}
	msg := fmt.Sprintf(format, a...)
	if mp.cur != "" && len(mp.cfg.Machines) > 1 {
		setting += " (machine " + mp.cur + ")"
	}
	mp.probs = append(mp.probs, fmt.Sprintf("%s: %s: %s", where, setting, msg))
}

// mapConfig maps the whole Vagrantfile. The problems it returns say why it
// can't be sent.
func (s *session) mapConfig(proj *project, cfg *vagrantfile.Config, dry bool) (*mapped, []string) {
	mp := &mapper{s: s, proj: proj, cfg: cfg, dry: dry, remote: map[string]string{},
		out: &mapped{KeepColor: map[string]bool{}}}
	mp.out.Spec.ProjectPath = api.HostPath(proj.Dir)
	mp.out.Spec.Owner = s.ownerOf(proj.Dir)
	if len(cfg.Machines) == 0 {
		mp.problem(0, "config.vm.define", "the Vagrantfile defines no machine")
	}
	seen := map[string]bool{}
	for i := range cfg.Machines {
		m := cfg.Machines[i]
		mp.cur = m.Name
		if seen[m.Name] {
			mp.problem(0, "config.vm.define", "the machine name %q is used twice", m.Name)
		}
		seen[m.Name] = true
		mp.machine(m)
	}
	mp.cur = ""
	mp.volumes(cfg.Machines, cfg.Volumes)
	for _, w := range cfg.WeiPlugins {
		mp.out.Spec.Plugins = append(mp.out.Spec.Plugins, api.PluginRef{Name: w.Name, SHA256: w.SHA256, URL: w.URL})
	}
	mp.gossipRemotes(cfg.WeiGossipRemotes)
	mp.hostSteps()
	mp.out.Secrets = append(mp.out.Secrets, sensitiveValues(cfg)...)
	if len(mp.probs) > 0 {
		mp.out.cleanup()
		return nil, mp.probs
	}
	return mp.out, nil
}

// volumes turns the `volume` lines of the machines' provider blocks and the `config.volume` lines of the whole Vagrantfile into the
// spec's volumes: a volume is the one of that name, and each machine that names it is a member (a `config.volume` names its members
// itself, by name or pattern; it has none when it says none). The lines must agree on the kind and the size, which are the
// volume's, not a member's.
func (mp *mapper) volumes(machines []vagrantfile.Machine, outer []vagrantfile.Volume) {
	byName := map[string]*api.VolumeSpec{}
	var order []string
	first := map[string]vagrantfile.Volume{}
	// declare adds one line: the volume of its name, and its members.
	declare := func(v vagrantfile.Volume, setting string, members []string, once map[string]bool) {
		if !api.ValidName(v.Name) {
			mp.problem(v.Line, setting, "the volume's name isn't valid: use letters, digits, '.', '_' and '-', starting with a letter or digit, up to 63 characters")
			return
		}
		key := strings.ToLower(v.Name)
		if once[key] {
			mp.problem(v.Line, setting, "this volume is declared already (line %d); a machine has one entry per volume, and a config.volume one line", first[key+"|"+strings.Join(members, ",")].Line)
			return
		}
		once[key] = true
		first[key+"|"+strings.Join(members, ",")] = v
		vs := byName[key]
		if vs == nil {
			vs = &api.VolumeSpec{Name: api.Name(v.Name), Kind: api.VolumeKind(v.Kind), SizeBytes: v.Size}
			byName[key] = vs
			first[key] = v
			order = append(order, key)
		} else {
			f := first[key]
			if v.Kind != "" && vs.Kind != "" && api.VolumeKind(v.Kind) != vs.Kind {
				mp.problem(v.Line, setting+" kind", "the volume is %s at line %d and %s here; every line that names a volume must say the same kind", vs.Kind, f.Line, v.Kind)
			}
			if v.Kind != "" && vs.Kind == "" {
				vs.Kind = api.VolumeKind(v.Kind)
			}
			if v.Size > 0 && vs.SizeBytes > 0 && v.Size != vs.SizeBytes {
				mp.problem(v.Line, setting+" size", "the volume's size is %d bytes at line %d and %d here; every line that names a volume must say the same size", vs.SizeBytes, f.Line, v.Size)
			}
			if v.Size > 0 && vs.SizeBytes == 0 {
				vs.SizeBytes = v.Size
			}
		}
		for _, m := range members {
			vs.Members = append(vs.Members, api.VolumeMemberSpec{Machine: m, Path: v.Path, Access: api.VolumeAccess(v.Access), Mount: api.VolumeMountMode(v.Mount), Owner: v.Owner, Mode: v.Mode})
		}
		if len(v.Files) > 0 {
			mp.volumeFiles(vs, v, setting)
		}
	}
	// The whole Vagrantfile's first, so that a machine's own line is the later one that says where it is mounted.
	onceOuter := map[string]bool{}
	for _, v := range outer {
		setting := "config.volume " + v.Name
		var members []string
		for _, m := range v.Members {
			if !validMemberPattern(m) {
				mp.problem(v.Line, setting+" members", "%q is not a machine name or a pattern: use letters, digits, '.', '_', '-' and the wildcards '*' and '?', up to 63 characters", m)
				continue
			}
			members = append(members, m)
		}
		declare(v, setting, members, onceOuter) // with no members it is a volume that a person, or a request, gives to machines
	}
	for _, m := range machines {
		seen := map[string]bool{}
		for _, v := range m.Volumes {
			mp.cur = m.Name
			declare(v, "config.vm.provider incus volume "+v.Name, []string{m.Name}, seen)
		}
	}
	mp.cur = ""
	for _, k := range order {
		mp.out.Spec.Volumes = append(mp.out.Spec.Volumes, *byName[k])
	}
}

// validMemberPattern says whether s is a machine name, or a pattern of '*' and '?' that the daemon takes as a member.
func validMemberPattern(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-', r == '*', r == '?':
		default:
			return false
		}
	}
	return true
}

// volumeFiles reads the project files that a config volume's `files:` names. The Vagrantfile carries no contents: a path that leaves
// the project, a file that is too big, and a name that looks like a secret's are refused, each naming the key.
func (mp *mapper) volumeFiles(vs *api.VolumeSpec, v vagrantfile.Volume, setting string) {
	if vs.Kind != api.VolumeConfig {
		mp.problem(v.Line, setting+" files", "only a config volume has files from the project (kind: :config); a secret's contents are set with `%s volume file set` and never come from a Vagrantfile", mp.s.a.Prog)
		return
	}
	keys := make([]string, 0, len(v.Files))
	for k := range v.Files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	root, err := filepath.EvalSymlinks(mp.proj.Dir)
	if err != nil {
		root = mp.proj.Dir
	}
	have := map[string]bool{}
	for _, f := range vs.Files {
		have[f.Key] = true
	}
	total := 0
	for _, f := range vs.Files {
		if f.Content != nil {
			total += len(*f.Content)
		} else if f.ContentBase64 != nil {
			total += len(*f.ContentBase64) * 3 / 4
		}
	}
	folded := map[string]string{} // the folded form of a name taken so far -> the name
	for _, orig := range keys {
		k := orig // the name as the Vagrantfile spells it; from here on the stored (NFC) form
		at := setting + " files " + k
		key, why := api.CleanVolumeKey(k)
		if why != "" {
			mp.problem(v.Line, at, "the name %q %s", k, why)
			continue
		}
		if other, dup := folded[api.FoldVolumeKey(key)]; dup {
			mp.problem(v.Line, at, "the name %q is the same as %q apart from case or form: a Windows machine's folder can't hold both", k, other)
			continue
		}
		folded[api.FoldVolumeKey(key)] = k
		k = key
		if w := api.SecretLikeVolumeKey(k); w != "" {
			mp.problem(v.Line, at, "the file %q looks like a secret's (%q), and a Vagrantfile and the project files it names are kept in version control. Use a secret volume and `%s volume file set`", k, w, mp.s.a.Prog)
			continue
		}
		if have[k] {
			continue // another machine named the same volume with the same files
		}
		p := v.Files[orig]
		if filepath.IsAbs(p) || strings.HasPrefix(filepath.ToSlash(filepath.Clean(p)), "../") || filepath.Clean(p) == ".." {
			mp.problem(v.Line, at, "the path %q must be inside the project", p)
			continue
		}
		full, err := filepath.EvalSymlinks(filepath.Join(mp.proj.Dir, p))
		if err != nil {
			mp.problem(v.Line, at, "the file %q can't be read: %v", p, errors.Unwrap(err))
			continue
		}
		if rel, err := filepath.Rel(root, full); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			mp.problem(v.Line, at, "the path %q leaves the project (through a link)", p)
			continue
		}
		fi, err := os.Stat(full)
		if err != nil || !fi.Mode().IsRegular() {
			mp.problem(v.Line, at, "%q is not a file", p)
			continue
		}
		if fi.Size() > api.MaxVolumeFileBytes {
			mp.problem(v.Line, at, "the file %q is %d bytes; a file of a volume is at most %d", p, fi.Size(), api.MaxVolumeFileBytes)
			continue
		}
		total += int(fi.Size())
		if total > api.MaxVolumeBytes {
			mp.problem(v.Line, at, "the files of the volume are more than %d bytes together", api.MaxVolumeBytes)
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			mp.problem(v.Line, at, "the file %q can't be read", p)
			continue
		}
		vs.Files = append(vs.Files, fileRequestOf(k, b))
	}
}

func fileRequestOf(key string, b []byte) api.VolumeFileRequest {
	if api.IsText(b) {
		t := string(b)
		return api.VolumeFileRequest{Key: key, Content: &t}
	}
	e := base64.StdEncoding.EncodeToString(b)
	return api.VolumeFileRequest{Key: key, ContentBase64: &e}
}

// sensitiveValues returns config.vagrant.sensitive: text that is never printed.
func sensitiveValues(cfg *vagrantfile.Config) []string {
	return cfg.Sensitive
}

func (mp *mapper) machine(m vagrantfile.Machine) {
	if !api.ValidName(m.Name) {
		mp.problem(0, `config.vm.define "`+m.Name+`"`, "the name isn't valid: use letters, digits, '.', '_' and '-', starting with a letter or digit, up to 63 characters")
	}
	box := m.Box
	if box == "" {
		mp.problem(0, "config.vm.box", "no box is set; use an Incus image such as images:debian/13/cloud, or a box added with `box add`")
	}
	ms := api.NewMachineSpec(api.Name(m.Name), api.BoxName(box))
	ms.Primary, ms.Autostart = m.Primary, m.Autostart
	ms.Hostname = m.Hostname
	if v := m.BoxVersion; v != "" {
		if strings.ContainsAny(v, " ,<>=~!") {
			mp.problem(0, "config.vm.box_version", "%q is a version constraint; only an exact version can be used", v)
		} else {
			ms.BoxVersion = v
		}
	}
	mp.windows = m.Guest == "windows"
	switch {
	case m.VM != nil && *m.VM:
		ms.Type = api.MachineVM
	case mp.windows && m.VM != nil:
		mp.problem(m.Line, "config.vm.guest", "a Windows machine runs as a virtual machine only; remove type = \"container\" from the provider block")
	case mp.windows:
		ms.Type = api.MachineVM
	}
	if m.CPUs != nil {
		ms.CPUs = *m.CPUs
	}
	if m.MemoryMiB != nil {
		ms.MemoryMiB = *m.MemoryMiB
	}
	ms.Logs = m.Logs
	ms.Telemetry = m.Telemetry
	if m.TelemetryEbpf != nil {
		if *m.TelemetryEbpf && (m.Telemetry == nil || !*m.Telemetry) {
			mp.problem(m.Line, "config.vm.provider incus telemetry_ebpf", "eBPF tracing needs telemetry: add telemetry = true to the provider block, or remove telemetry_ebpf")
		} else {
			ms.TelemetryEbpf = m.TelemetryEbpf
		}
	}
	if m.AutoSignIn != nil {
		if !mp.windows {
			mp.problem(m.Line, "config.vm.provider incus auto_sign_in", "only a Windows machine signs a user in on its console: add config.vm.guest = :windows, or remove this setting")
		} else {
			ms.AutoSignIn = m.AutoSignIn
		}
	}
	ms.AgentAutoUpdate = m.AgentAutoUpdate
	if m.Isolation != "" || m.Egress != "" || m.PeerNetwork != "" || m.PeerDefault != "" || len(m.PeerRules) > 0 || m.EgressProxyPort != nil || m.EgressBytesPerSecond != nil || m.EgressAsk != nil || len(m.EgressRules) > 0 {
		iso := api.Isolation(m.Isolation)
		if iso == "" {
			iso = api.IsolationNone
		}
		switch {
		case iso != api.IsolationNone && machineHasPrivateNetwork(m):
			mp.problem(m.Line, "config.vm.provider incus isolation", "an isolated machine has no private_network: remove one of them")
		default:
			if iso != api.IsolationNone || m.Egress != "" || m.PeerNetwork != "" || m.PeerDefault != "" || len(m.PeerRules) > 0 || m.EgressProxyPort != nil || m.EgressBytesPerSecond != nil || m.EgressAsk != nil || len(m.EgressRules) > 0 {
				e := &api.EgressSpec{Isolation: iso, Via: api.EgressVia(m.Egress), PeerNetwork: api.PeerNetwork(m.PeerNetwork), PeerDefault: m.PeerDefault, Ask: m.EgressAsk}
				e.PeerRules = mp.peerRules(m)
				if m.EgressProxyPort != nil {
					e.ProxyPort = *m.EgressProxyPort
				}
				if m.EgressBytesPerSecond != nil {
					e.BytesPerSecond = *m.EgressBytesPerSecond
				}
				for _, r := range m.EgressRules {
					e.Allow = append(e.Allow, api.EgressRuleSpec{Action: r.Action, Host: r.Host, Proto: r.Proto, Ports: r.Ports, Protocol: r.Protocol, ECH: r.ECH,
						Methods: r.Methods, PathPrefixes: r.PathPrefixes, Inspect: r.Inspect, ClientCert: api.Name(r.ClientCert), During: r.During, ExpiresIn: r.ExpiresIn, UntilStop: r.UntilStop})
				}
				ms.Egress = e
			}
		}
	}
	if m.DiskGiB != nil {
		ms.DiskGiB = *m.DiskGiB
	}
	if m.BootTimeout != nil {
		ms.BootTimeoutSeconds = *m.BootTimeout
	}
	if len(m.Parameters) > 0 {
		ms.Parameters = mp.parameters(m)
		if pw := ms.Parameters[api.ParameterPassword]; pw != "" {
			// Whatever the CLI prints is cleaned of it, as of a sensitive value of the Vagrantfile.
			mp.out.Secrets = append(mp.out.Secrets, pw)
		}
	}
	if len(m.IncusConfig) > 0 {
		ms.IncusConfig = map[string]string{}
		for k, v := range m.IncusConfig {
			ms.IncusConfig[k] = v
		}
	}
	if m.SSH.Username != "" {
		ms.SSH.User = m.SSH.Username
	}
	ms.SSH.ForwardAgent = m.SSH.ForwardAgent
	if a := m.SSHAgent; a != nil {
		if !m.SSH.ForwardAgent {
			mp.problem(m.Line, "config.vm.provider incus ssh_agent", "applies to a forwarded agent only: add config.ssh.forward_agent = true, or remove this setting")
		} else {
			hosts, err := mp.s.resolveHostEntries(a.Hosts)
			if err != nil {
				mp.problem(m.Line, "config.vm.provider incus ssh_agent hosts", "%s", strings.TrimSpace(err.Error()))
			}
			ms.SSH.Agent = &api.SSHAgentSpec{Keys: a.Keys, Hosts: hosts, Confirm: a.Confirm, Source: a.Source}
		}
	}
	if m.Certificates != nil {
		ms.Certificates = &api.CertificatesSpec{Names: m.Certificates.Names}
	}
	if m.Gossip != nil {
		g := &api.GossipSpec{Transport: api.GossipTransport(m.Gossip.Transport), Gather: api.GossipGather(m.Gossip.Gather), IntervalSeconds: m.Gossip.Interval}
		for _, p := range m.Gossip.Paths {
			g.Paths = append(g.Paths, api.GossipPath{Path: api.GuestPath(p.Path), Name: p.Name, Notes: p.Notes, Private: p.Private})
		}
		for _, n := range m.Gossip.Notes {
			g.Notes = append(g.Notes, api.GossipNotes{Path: api.GuestPath(n.Path), Name: n.Name, Private: n.Private})
		}
		ms.Gossip = g
	}
	if len(m.TailnetFunnel) > 0 {
		ts := &api.TailnetSpec{}
		for _, r := range m.TailnetFunnel {
			ts.Funnel = append(ts.Funnel, api.TailnetFunnelSpec{PublicPort: r.PublicPort, MachinePort: r.MachinePort})
		}
		ms.Tailnet = ts
	}
	if m.MCP != nil || len(m.Introspection) > 0 {
		is := &api.IntrospectionSpec{Endpoint: m.MCP}
		for _, r := range m.Introspection {
			g := api.IntrospectionGrant{Tool: r.Tool, Scope: api.IntrospectionScope(r.Scope)}
			if g.Scope == "" {
				g.Scope = api.IntrospectSelf
			}
			for _, n := range r.Machines {
				g.Machines = append(g.Machines, api.Name(n))
			}
			is.Requests = append(is.Requests, g)
		}
		ms.Introspection = is
	}

	for _, u := range m.USB {
		ms.USB = append(ms.USB, api.USBSpec{VendorID: u.VendorID, ProductID: u.ProductID, Serial: u.Serial})
	}

	plan := &machinePlan{Name: m.Name, Cfg: m}
	mp.networks(&ms, plan, m)
	mp.folders(&ms, plan, m)
	mp.provisioners(&ms, plan, m)
	plan.Triggers = mp.triggers(m)
	mp.out.Spec.Machines = append(mp.out.Spec.Machines, ms)
	mp.out.Machines = append(mp.out.Machines, plan)
}

// --- Networks -------------------------------------------------------------

func (mp *mapper) networks(ms *api.MachineSpec, plan *machinePlan, m vagrantfile.Machine) {
	for i, n := range m.Networks {
		setting := `config.vm.network "` + n.Kind + `"`
		switch n.Kind {
		case "forwarded_port":
			if n.Guest < 1 || n.Guest > 65535 || n.Host < 1 || n.Host > 65535 {
				mp.problem(n.Line, setting, "guest and host must be ports from 1 to 65535 (guest %d, host %d)", n.Guest, n.Host)
				continue
			}
			fp := api.NewForwardedPort(n.Guest, n.Host)
			fp.ID, fp.HostIP, fp.AutoCorrect = n.ID, n.HostIP, n.AutoCorrect
			if n.Protocol != "" {
				fp.Protocol = api.ProtocolName(strings.ToLower(n.Protocol))
			}
			ms.Networks = append(ms.Networks, api.NetworkSpec{Forwarded: &fp})
		case "private_network":
			pn := api.NewPrivateNetwork(n.IP)
			if n.Netmask != "" {
				l, err := prefixLength(n.Netmask)
				if err != nil {
					mp.problem(n.Line, setting, "netmask %q: %v", n.Netmask, err)
					continue
				}
				pn.PrefixLength = l
			}
			if n.AutoConfig != nil {
				pn.AutoConfig = *n.AutoConfig
			}
			ms.Networks = append(ms.Networks, api.NetworkSpec{Private: &pn})
		default:
			mp.problem(n.Line, setting, "this kind of network isn't supported (forwarded_port and private_network are)")
			continue
		}
		plan.netSrc = append(plan.netSrc, i)
	}
}

// prefixLength reads a netmask as 255.255.255.0 or as a length.
func prefixLength(s string) (int, error) {
	if n, err := strconv.Atoi(s); err == nil {
		return n, nil
	}
	ip := net.ParseIP(s)
	if ip == nil || ip.To4() == nil {
		return 0, fmt.Errorf("not a netmask like 255.255.255.0, nor a length")
	}
	ones, bits := net.IPMask(ip.To4()).Size()
	if bits == 0 {
		return 0, fmt.Errorf("not a valid netmask")
	}
	return ones, nil
}

// --- Synced folders -------------------------------------------------------

func (mp *mapper) folders(ms *api.MachineSpec, plan *machinePlan, m vagrantfile.Machine) {
	for i, f := range m.Folders {
		if f.Disabled {
			continue
		}
		setting := fmt.Sprintf("config.vm.synced_folder %q", f.Host)
		host, err := mp.hostPath(f.Host)
		if err != nil {
			mp.problem(f.Line, setting, "%v", err)
			continue
		}
		var guest api.GuestPath
		if mp.windows {
			g, err := windowsGuestPath(f.Guest)
			if err != nil {
				mp.problem(f.Line, setting, "%v", err)
				continue
			}
			guest = api.GuestPath(g)
		} else {
			if looksWindowsPath(f.Guest) {
				mp.problem(f.Line, setting, "the guest path %q is a Windows path: if the box is Windows, add config.vm.guest = :windows to the Vagrantfile", f.Guest)
				continue
			}
			if !strings.HasPrefix(f.Guest, "/") {
				mp.problem(f.Line, setting, "the guest path %q must be absolute", f.Guest)
				continue
			}
			guest = api.GuestPath(path.Clean(f.Guest))
		}
		sf := api.SyncedFolder{Host: api.HostPath(host), Guest: guest, Create: f.Create,
			Owner: f.Owner, Group: f.Group}
		// The folder every machine gets without the Vagrantfile asking for it:
		// a Windows image without the folder driver must still be usable, so
		// the machine goes on without it and says so in its notes. A folder
		// the Vagrantfile names makes `up` fail instead.
		sf.Optional = mp.windows && f.Line == 0 && f.Guest == "/vagrant"
		for _, o := range f.MountOptions {
			if o == "ro" {
				sf.ReadOnly = true
			} else {
				mp.s.ui.WarnOnce("mountopt:"+o, mp.cur, fmt.Sprintf("%s: the mount option %q has no effect.", setting, o))
			}
		}
		if t := f.Type; t != "" && t != "virtualbox" && t != "incus" {
			mp.s.syncedFolderNote(t)
		}
		ms.SyncedFolders = append(ms.SyncedFolders, sf)
		plan.folderSrc = append(plan.folderSrc, i)
	}
}

// looksWindowsPath says whether a guest path starts with a drive ("C:/data",
// `D:\data`), which only a Windows machine has.
func looksWindowsPath(p string) bool {
	return len(p) >= 2 && p[1] == ':' && (p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z')
}

// windowsGuestPath is where a synced folder of a Windows machine appears. The
// default "/vagrant" is C:\vagrant, as in Vagrant itself; a path with a drive
// ("C:/data", `D:\data`) is kept; any other path is a Linux path with no place
// on Windows, and is refused rather than guessed at.
func windowsGuestPath(guest string) (string, error) {
	if guest == "/vagrant" || guest == "/vagrant/" {
		return `C:\vagrant`, nil
	}
	if strings.HasPrefix(guest, "/") || strings.HasPrefix(guest, `\`) {
		return "", fmt.Errorf("the guest path %q is a Linux path; on a Windows machine give a path with a drive, such as C:/data (only /vagrant is taken to be C:\\vagrant)", guest)
	}
	g, err := agentapi.NormalizeWindowsMountPoint(guest)
	if err != nil {
		return "", err
	}
	if len(g) == 2 {
		g += `\` // a drive letter on its own is not a GuestPath
	}
	return g, nil
}

// syncedFolderNote says once that rsync, NFS and the other synced folder
// types are an ordinary shared folder here.
func (s *session) syncedFolderNote(typ string) {
	s.ui.WarnOnce("folder-type", "", fmt.Sprintf("Synced folders of type %q (and rsync, nfs and the other types) are ordinary shared folders here: changes show up on both sides at once, and the type's own options have no effect.", typ))
}

// hostPath makes a host path of a synced folder or provisioner absolute: a
// leading ~ is the home folder, anything else relative is relative to the
// project.
func (mp *mapper) hostPath(p string) (string, error) {
	return mp.s.resolveHostPath(mp.proj, p)
}

func (s *session) resolveHostPath(proj *project, p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("the path is empty")
	}
	switch {
	case p == "~" || strings.HasPrefix(p, "~/"):
		home, err := s.a.Home()
		if err != nil {
			return "", fmt.Errorf("can't find the home folder for %q: %v", p, err)
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	case strings.HasPrefix(p, "~"):
		return "", fmt.Errorf("%q: only ~ and ~/... are understood, not another user's home", p)
	case !filepath.IsAbs(p):
		p = filepath.Join(proj.Dir, p)
	}
	trail := strings.HasSuffix(p, "/")
	p = filepath.Clean(p)
	if trail && p != "/" {
		p += "/"
	}
	return p, nil
}

// --- Owner ----------------------------------------------------------------

// ownerOf says whose ids synced files get: the owner of the project folder.
//
// A folder that root owns is a special case, because there the owner says
// nothing about who works on it (a project on /mnt/c in WSL is reported as
// root's whatever the user's name is). If sudo started the program, the user
// who typed sudo is meant. If we don't run as root ourselves, we are. Only a
// root that nobody else stands behind keeps the folder's owner, which is root:
// the daemon says so when it makes the folders available.
func (s *session) ownerOf(dir string) api.Owner {
	uid, gid := statOwner(dir)
	if uid != 0 {
		return api.Owner{UID: uid, GID: gid}
	}
	if su, sg := atoiOr(s.a.Getenv("SUDO_UID"), -1), atoiOr(s.a.Getenv("SUDO_GID"), -1); su > 0 && sg >= 0 {
		return api.Owner{UID: su, GID: sg}
	}
	if eu := s.a.Geteuid(); eu != 0 {
		return api.Owner{UID: eu, GID: s.a.Getegid()}
	}
	return api.Owner{UID: 0, GID: gid}
}

func atoiOr(s string, def int) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return def
}

// statOwner reads a folder's owner; tests replace it.
var statOwner = fileOwner

func fileOwner(path string) (uid, gid int) {
	st, err := os.Stat(path)
	if err != nil {
		return os.Geteuid(), os.Getegid()
	}
	return ownerIDs(st)
}

func machineHasPrivateNetwork(m vagrantfile.Machine) bool {
	for _, n := range m.Networks {
		if n.Kind == "private_network" {
			return true
		}
	}
	return false
}

// gossipRemotes maps `config.wei.gossip.remotes` to the environment's Gossip proposals. The loader has judged the shape; the API judges what an address,
// a name and a rule may say (api.EnvironmentGossipErrors, which `wei validate` and the daemon use too), and each refusal is named in the Vagrantfile's
// words (`config.wei.gossip.remotes[0].url`). No value is repeated in a refusal, and no credential is part of the spec: a remote's credential is the
// daemon's, given by a person.
func (mp *mapper) gossipRemotes(remotes []vagrantfile.WeiGossipRemote) {
	if len(remotes) == 0 {
		return
	}
	g := &api.EnvironmentGossipSpec{}
	for _, r := range remotes {
		spec := api.GossipRemoteSpec{Name: api.Name(r.Name), URL: r.URL}
		if r.Fetch != nil {
			spec.Fetch = &api.GossipFetchSettings{Enabled: r.Fetch.Enabled, EverySeconds: r.Fetch.EverySeconds}
		}
		for _, p := range r.Push {
			rule := api.GossipPushRule{
				From: p.From, Machine: p.Machine, Label: p.Label, Kind: p.Kind, To: p.To, Action: p.Action,
				Protected: p.Protected, Sign: p.Sign, Key: p.Key, Override: p.Override, Rate: p.Rate,
			}
			if p.Where != nil {
				rule.Where = api.GossipPushWhere{Commits: p.Where.Commits, Files: p.Where.Files, Bytes: p.Where.Bytes, FF: p.Where.FF}
			}
			spec.Push = append(spec.Push, rule)
		}
		g.Remotes = append(g.Remotes, spec)
	}
	// The shape (the enums, the lengths, the ranges) is what the API's decoder says of the same JSON; the rest is what the cross-field checks say.
	var errs api.FieldErrors
	if data, err := json.Marshal(g); err == nil {
		for _, e := range api.DecodeRequest(data, &api.EnvironmentGossipSpec{}) {
			errs = append(errs, api.FieldError{Pointer: "/gossip" + e.Pointer, Reason: e.Reason})
		}
	}
	errs = append(errs, api.EnvironmentGossipErrors(g)...)
	said := map[string]bool{}
	for _, e := range errs {
		if said[e.Pointer+"\x00"+e.Reason] {
			continue
		}
		said[e.Pointer+"\x00"+e.Reason] = true
		mp.problem(0, vagrantGossipSetting(e.Pointer), "%s", e.Reason)
	}
	mp.out.Spec.Gossip = g
}

// vagrantGossipSetting turns a pointer of the API (/gossip/remotes/0/push/1/to) into the setting of the Vagrantfile
// (config.wei.gossip.remotes[0].push[1].to).
func vagrantGossipSetting(pointer string) string {
	out := "config.wei"
	for _, seg := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		if _, err := strconv.Atoi(seg); err == nil {
			out += "[" + seg + "]"
		} else {
			out += "." + seg
		}
	}
	return out
}

// peerRules reads the `peer_rules` of a machine's provider block: a string has the grammar of `wei peers allow` (ParsePeerRule), a hash its parts. A rule that
// can't be read is a problem naming the setting and the line, and is left out; what the daemon checks of the names comes back when the spec is sent.
func (mp *mapper) peerRules(m vagrantfile.Machine) []api.PeerRuleRequest {
	var out []api.PeerRuleRequest
	for _, r := range m.PeerRules {
		line := r.Line
		if line == 0 {
			line = m.Line
		}
		if r.Rule != "" {
			reqs, err := ParsePeerRule([]string{r.Rule}, r.Action)
			if err != nil {
				mp.problem(line, "config.vm.provider incus peer_rules", "%q: %v", r.Rule, err)
				continue
			}
			out = append(out, reqs...)
			continue
		}
		req := api.PeerRuleRequest{Action: r.Action, From: r.From, To: r.To, Proto: r.Proto}
		if len(r.Ports) > 0 {
			ps, err := api.ParsePeerPorts(strings.Join(r.Ports, ","))
			if err != nil {
				mp.problem(line, "config.vm.provider incus peer_rules ports", "%v", err)
				continue
			}
			req.Ports = ps
		}
		out = append(out, req)
	}
	return out
}
