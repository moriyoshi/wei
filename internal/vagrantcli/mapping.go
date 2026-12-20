package vagrantcli

import (
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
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
	mp.hostSteps()
	mp.out.Secrets = append(mp.out.Secrets, sensitiveValues(cfg)...)
	if len(mp.probs) > 0 {
		mp.out.cleanup()
		return nil, mp.probs
	}
	return mp.out, nil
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
	if m.AutoSignIn != nil {
		if !mp.windows {
			mp.problem(m.Line, "config.vm.provider incus auto_sign_in", "only a Windows machine signs a user in on its console: add config.vm.guest = :windows, or remove this setting")
		} else {
			ms.AutoSignIn = m.AutoSignIn
		}
	}
	ms.AgentAutoUpdate = m.AgentAutoUpdate
	if m.DiskGiB != nil {
		ms.DiskGiB = *m.DiskGiB
	}
	if m.BootTimeout != nil {
		ms.BootTimeoutSeconds = *m.BootTimeout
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
