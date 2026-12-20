package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
)

var inProcess atomic.Bool

// SetInProcess says that plugins run inside this program (the fake engine, tests): a plugin that crashes on purpose ends its Serve and not the
// process.
func SetInProcess() { inProcess.Store(true) }

// InProcess says whether SetInProcess was called.
func InProcess() bool { return inProcess.Load() }

// Plugin is a first-party plugin the daemon ships: its manifest, its image, and (for the fake engine, which has no containers) the way to
// run it inside the daemon's process.
type Plugin struct {
	Manifest Manifest
	// Image returns the plugin's image as a unified tarball and a digest of it (the same binaries make the same digest). A build that
	// does not carry the plugin's binaries returns an error, which enabling the plugin reports; the manifest is shown all the same.
	Image func() (tarball []byte, digest string, err error)
	// Program returns, for a plugin whose manifest has a box image, the program the daemon pushes into the container at every start (the one static
	// program that is the plugin) and its SHA-256 in hex. A build that does not carry the program returns an error, as Image does.
	Program func() (binary []byte, digest string, err error)
	// ProgramDigest, when set, is the digest of the program without its bytes (a program too large to read for it: the logs plugin's); Digest uses it in
	// place of Program.
	ProgramDigest func() (string, error)
	// Recipe returns, for a plugin with a box image, the recipe hash of the catalogue's entry for this computer's architecture. It is an error
	// for an entry the built-in catalogue does not have, one that is not the image of that plugin (`plugin_image`), or one it does not build for
	// this architecture.
	Recipe func(plugin, entry string) (hash string, err error)
	// Serve runs the plugin in this process, as the binary in the image does in its container: it serves its http API on ln (the daemon
	// dials it) and asks the daemon through the callback socket. It returns when ctx ends or the plugin stops by itself (a crash).
	Serve func(ctx context.Context, ln net.Listener, env ServeEnv) error
	// Package is set for a third-party plugin: where it came from. Its Manifest has the image kind "package", and it has no Image or Program of
	// its own (the image is the package's, rewritten when it is imported).
	Package *PackageSource
	// Skills is the text of the skills the manifest lists (manifest.BuildSkills made the list; the manifest's hash covers each file's SHA-256, so what is
	// here is what the person accepted). A first-party plugin has its own, embedded; a package's are read from the package when it is staged and again when
	// the daemon starts. Never written by the running plugin: the daemon gives these to the machines.
	Skills manifest.SkillTree

	once   sync.Once
	digest string

	recOnce sync.Once
	recipe  string
	recErr  error
}

// ServeEnv is what a plugin that runs in the daemon's process is told (what the binary in its container finds in the file system).
type ServeEnv struct {
	// CallbackSocket is the Unix socket the plugin asks the daemon through ("" when its manifest has no callbacks).
	CallbackSocket string
	// DataDir is where the plugin's data is (its volume's mount path in a container; a folder of the test's own in the daemon's process).
	DataDir string
	// StreamListener is where the plugin takes the connections of its stream endpoint (nil when the manifest has none).
	StreamListener net.Listener
	// Environment is the environment the plugin runs for (the container's WEI_PLUGIN_ENV): a plugin that makes a name in the environment's zone needs it.
	Environment string
	// Git is the program a plugin that runs Git uses ("" is `git` of the PATH); the fake engine does not change it, and a test may.
	Git string
	// ExportDir and InboxRoot are where a plugin with volume templates finds them (a container: the paths its manifest names; the fake engine: folders of
	// its own). NoMountCheck says that they are used as folders and need no mount at them.
	ExportDir, InboxRoot string
	NoMountCheck         bool
	// Settings are the values of the settings the plugin's manifest declares (the person's, or the default), as the container gives them in WEI_SETTING_<NAME>:
	// by the name with its hyphens as underscores (max-conns is max_conns). Nil for a plugin that ships with the daemon.
	Settings map[string]string
	// Proxy is the address of the plugin's way out (WEI_PLUGIN_PROXY: `http://127.0.0.1:<port>`, the proxy of the container's guest agent) when the plugin has
	// one; "" when it has none. A plugin that makes a connection to the network sets it for that one process only (a plugin that runs Git: for the
	// fetch), never for itself. CAFile, when set, says where the CA certificate of the environment's HTTPS inspection is (the fake engine's container has no
	// trust store of its own; a real container's system store has it, and a program there needs no pointing at it).
	Proxy  string
	CAFile func() string
	// Tick, when set, is how often a plugin that renews something looks at it (tests only; zero is its own default).
	Tick time.Duration
	// HostMiB is the memory of the computer the daemon runs on, in MiB, as the daemon states it (the container's WEI_HOST_MEMORY_MIB): 0 when it did not say.
	// It is a fact for a plugin that sizes something from it (the job queue's default memory budget), given to the plugins that ship with the daemon
	// and never to a third party's.
	HostMiB int64
}

// Digest is the digest of the plugin's image, or "" when the build has none.
//
// For a box image it is the digest of what the daemon contributes to the container: the program it pushes and the recipe of the box it builds
// (not the box's fingerprint, which only exists once the box is built: the record pins that, trust on first build). The manifest's hash covers it,
// so a new program or a new recipe is a new manifest that a person accepts.
func (p *Plugin) Digest() string {
	if p.Package != nil {
		return p.Package.ImageSHA256
	}
	p.once.Do(func() {
		if p.Manifest.Image.IsBox() {
			if p.Program == nil {
				return
			}
			var d string
			var err error
			if p.ProgramDigest != nil {
				d, err = p.ProgramDigest()
			} else {
				_, d, err = p.Program()
			}
			if err != nil {
				return
			}
			rec, err := p.RecipeHash()
			if err != nil {
				return
			}
			sum := sha256.Sum256([]byte("box\x00" + d + "\x00" + rec))
			p.digest = hex.EncodeToString(sum[:])
			return
		}
		if p.Image == nil {
			return
		}
		if _, d, err := p.Image(); err == nil {
			p.digest = d
		}
	})
	return p.digest
}

// RecipeHash is the recipe hash of a box image's entry on this computer, or an error saying why there is none.
func (p *Plugin) RecipeHash() (string, error) {
	p.recOnce.Do(func() {
		if !p.Manifest.Image.IsBox() {
			return
		}
		if p.Recipe == nil {
			p.recErr = fmt.Errorf("this build of the daemon has no catalogue to take the recipe of %s from", p.Manifest.Image.Entry)
			return
		}
		p.recipe, p.recErr = p.Recipe(p.Manifest.Name, p.Manifest.Image.Entry)
	})
	return p.recipe, p.recErr
}

// View is the manifest as people see it.
func (p *Plugin) View() api.PluginManifest {
	rec, _ := p.RecipeHash()
	return p.Manifest.View(p.Digest(), rec)
}

// Registry is the set of plugins a daemon has: the ones it ships, fixed at start, and the third-party packages that are installed, which come and
// go while it runs (Add, RemovePackage). A third-party name may have several packages (the versions of one plugin: one that runs, one that is
// staged beside it, one it ran before): By and List say the one that was staged last, which is what an environment that has not turned the plugin
// on is offered; ByPackage finds each.
type Registry struct {
	mu   sync.RWMutex
	list []*Plugin
	by   map[string]*Plugin
	// vers are the packages by name (the first-party plugins are not in it); digs are the same by digest.
	vers map[string][]*Plugin
	digs map[string]*Plugin
}

// NewRegistry validates every manifest and makes the registry. A manifest that is refused, a name that is used twice, or two plugins whose
// relays would have the same name in a machine are errors: the daemon does not start with them.
func NewRegistry(ps ...*Plugin) (*Registry, error) {
	r := &Registry{by: map[string]*Plugin{}, vers: map[string][]*Plugin{}, digs: map[string]*Plugin{}}
	for _, p := range ps {
		if err := r.Add(p); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Add validates a plugin and adds it. The same checks as NewRegistry's, so that a third-party plugin is held to the rules of the others and can't
// take a relay name that another plugin has in a machine. A package whose name another package has is a version of it.
func (r *Registry) Add(p *Plugin) error {
	if err := p.Manifest.Validate(); err != nil {
		return fmt.Errorf("plugin %q: manifest: %w", p.Manifest.Name, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	name := p.Manifest.Name
	if o := r.by[name]; o != nil && (p.Package == nil || o.Package == nil) {
		return fmt.Errorf("plugin %q is registered twice", name)
	}
	if p.Package != nil && r.digs[p.Package.Digest] != nil {
		return fmt.Errorf("the package %s is registered twice", shortDigest(p.Package.Digest))
	}
	relays := map[string]string{}
	for _, o := range r.list {
		if o.Manifest.Name == name {
			continue // another version of the same plugin: its relays are this one's own
		}
		for _, rl := range RelaysOf(o.Manifest) {
			relays[rl.Name] = o.Manifest.Name
		}
	}
	for _, rl := range RelaysOf(p.Manifest) {
		if o, dup := relays[rl.Name]; dup {
			return fmt.Errorf("plugin %q: the relay %q is also the relay of %q", name, rl.Name, o)
		}
	}
	if p.Package == nil {
		r.by[name] = p
		r.list = append(r.list, p)
	} else {
		r.vers[name] = append(r.vers[name], p)
		r.digs[p.Package.Digest] = p
		r.headLocked(name)
	}
	sort.Slice(r.list, func(i, j int) bool { return r.list[i].Manifest.Name < r.list[j].Manifest.Name })
	return nil
}

// headLocked makes the plugin of a name the package that was staged last (the digest decides a tie), and fixes the list.
func (r *Registry) headLocked(name string) {
	vs := r.vers[name]
	old := r.by[name]
	if old != nil {
		r.list = slices.DeleteFunc(r.list, func(o *Plugin) bool { return o == old })
	}
	if len(vs) == 0 {
		delete(r.by, name)
		delete(r.vers, name)
		return
	}
	head := vs[0]
	for _, v := range vs[1:] {
		if v.Package.StagedAt.After(head.Package.StagedAt) || v.Package.StagedAt.Equal(head.Package.StagedAt) && v.Package.Digest > head.Package.Digest {
			head = v
		}
	}
	r.by[name] = head
	r.list = append(r.list, head)
}

// Remove takes a third party's plugin out with every version it has. A built-in plugin is never removed.
func (r *Registry) Remove(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range r.vers[name] {
		delete(r.digs, v.Package.Digest)
	}
	delete(r.vers, name)
	r.headLocked(name)
}

// RemovePackage takes one package out (a third party's, when it is uninstalled): the plugin stays while it has another.
func (r *Registry) RemovePackage(digest string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.digs[digest]
	if p == nil {
		return
	}
	name := p.Manifest.Name
	delete(r.digs, digest)
	r.vers[name] = slices.DeleteFunc(r.vers[name], func(o *Plugin) bool { return o == p })
	r.headLocked(name)
	sort.Slice(r.list, func(i, j int) bool { return r.list[i].Manifest.Name < r.list[j].Manifest.Name })
}

// Get returns the plugin of a name (for a third party's, the package staged last), or nil.
func (r *Registry) Get(name string) *Plugin {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.by[name]
}

// List returns the plugins by name, one for each.
func (r *Registry) List() []*Plugin {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]*Plugin(nil), r.list...)
}

// Packages returns every third-party package, by name and then by when it was staged.
func (r *Registry) Packages() []*Plugin {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []*Plugin
	for _, vs := range r.vers {
		out = append(out, vs...)
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := out[i].Manifest.Name, out[j].Manifest.Name; a != b {
			return a < b
		}
		if !out[i].Package.StagedAt.Equal(out[j].Package.StagedAt) {
			return out[i].Package.StagedAt.Before(out[j].Package.StagedAt)
		}
		return out[i].Package.Digest < out[j].Package.Digest
	})
	return out
}

// ByPackage returns the plugin made from the package with that digest, or nil.
func (r *Registry) ByPackage(digest string) *Plugin {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.digs[digest]
}

// BuiltinNames are the names of the plugins the daemon ships: the ones a third party may not take.
func (r *Registry) BuiltinNames() []string {
	var out []string
	for _, p := range r.List() {
		if p.Package == nil {
			out = append(out, p.Manifest.Name)
		}
	}
	return out
}
