package incusengine

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"
	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/machine"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
)

// The instances of plugins (.agents/docs/design/plugins.md): containers with no network card and no profile, made from an image the daemon
// generates, with the volumes of the environment as their disks. They are found by machine.PluginIdentity; they are not in the engine's
// cache of machines (which holds what machine.IsManaged says, and that needs a machine key), so nothing that lists machines lists them.

var _ engine.Plugger = (*Engine)(nil)

// pluginInstance reads a plugin's instance, or nil. An instance of that name that is not a plugin's (somebody else's, or a machine's) is
// an error: it is never touched.
func (e *Engine) pluginInstance(ctx context.Context, env, name string) (*iapi.Instance, string, error) {
	inst, etag, err := e.o.Incus.GetInstanceLight(ctx, machine.PluginInstanceName(env, name))
	if err != nil {
		if incus.IsNotFound(err) {
			return nil, "", nil
		}
		return nil, "", wrap(err)
	}
	if en, pn, ok := machine.PluginIdentity(inst.Config, inst.Name); !ok || en != env || pn != name {
		return nil, "", engine.Conflict("an Incus instance named %s exists and is not the plugin %s of environment %s; it is left alone", inst.Name, name, env)
	}
	return inst, etag, nil
}

// PluginInstances implements engine.Plugger.
func (e *Engine) PluginInstances(ctx context.Context) ([]engine.PluginInstance, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	all, err := e.o.Incus.ListInstancesLight(ctx)
	if err != nil {
		return nil, wrap(err)
	}
	var out []engine.PluginInstance
	for _, in := range all {
		env, name, ok := machine.PluginIdentity(in.Config, in.Name)
		if !ok {
			continue
		}
		out = append(out, engine.PluginInstance{Env: env, Name: name, Hash: in.Config[machine.KeyPluginHash], ID: in.Config["volatile.uuid"], Running: in.StatusCode == iapi.Running})
	}
	return out, nil
}

func pluginDisks(disks []engine.PluginDisk) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, d := range disks {
		out[d.Device] = map[string]string{"type": "disk", "pool": d.Pool, "source": d.Source, "path": d.Path}
		if d.ReadOnly {
			out[d.Device]["readonly"] = "true"
		}
	}
	return out
}

// PluginEnsure implements engine.Plugger.
func (e *Engine) PluginEnsure(ctx context.Context, m engine.PluginMake) (engine.PluginInstance, error) {
	if err := e.requireReady(); err != nil {
		return engine.PluginInstance{}, err
	}
	name := machine.PluginInstanceName(m.Env, m.Name)
	inst, etag, err := e.pluginInstance(ctx, m.Env, m.Name)
	if err != nil {
		return engine.PluginInstance{}, err
	}
	if inst != nil && inst.Config[machine.KeyPluginHash] != m.Hash {
		// Another manifest or image: the container is made again; its volumes stay and are attached to the new one.
		if err := e.removePluginInstance(ctx, name); err != nil {
			return engine.PluginInstance{}, err
		}
		inst = nil
	}
	if inst == nil {
		if err := e.makePluginInstance(ctx, name, m); err != nil {
			return engine.PluginInstance{}, err
		}
		if inst, _, err = e.pluginInstance(ctx, m.Env, m.Name); err != nil || inst == nil {
			return engine.PluginInstance{}, errors.Join(err, errors.New("the plugin's instance was made and is not there"))
		}
	} else {
		// What changes without making the container again: its volumes, and its memory (a setting of the plugin, a person's: Incus applies a new
		// limit to a running container at once; the plugin's program reads it when it starts).
		put := inst.Writable()
		changed := false
		if want := pluginDisks(m.Disks); m.Disks != nil && !sameDisks(inst.Devices, want) {
			for k, d := range put.Devices {
				if d["type"] == "disk" && strings.HasPrefix(k, "data") {
					delete(put.Devices, k)
				}
			}
			for k, d := range want {
				put.Devices[k] = d
			}
			changed = true
		}
		if m.MemoryMiB > 0 {
			if want := strconv.Itoa(m.MemoryMiB) + "MiB"; put.Config["limits.memory"] != want {
				put.Config["limits.memory"] = want
				changed = true
			}
		}
		if changed {
			if err := e.o.Incus.UpdateInstance(ctx, name, put, etag); err != nil {
				return engine.PluginInstance{}, wrap(err)
			}
		}
	}
	running := inst.StatusCode == iapi.Running
	switch {
	case m.Run && !running:
		if err := e.o.Incus.SetState(ctx, name, iapi.InstanceStatePut{Action: "start", Timeout: -1}); err != nil {
			return engine.PluginInstance{}, wrap(err)
		}
		running = true
	case !m.Run && running:
		if err := e.stopPluginInstance(ctx, name); err != nil {
			return engine.PluginInstance{}, err
		}
		e.o.Agents.Forget(name)
		running = false
	}
	if m.Run {
		if err := e.waitPluginAgent(ctx, name); err != nil {
			return engine.PluginInstance{}, err
		}
	}
	return engine.PluginInstance{Env: m.Env, Name: m.Name, Hash: m.Hash, ID: inst.Config["volatile.uuid"], Running: running}, nil
}

func sameDisks(have, want map[string]map[string]string) bool {
	n := 0
	for k, d := range have {
		if d["type"] == "disk" && strings.HasPrefix(k, "data") {
			n++
			w, ok := want[k]
			if !ok || w["pool"] != d["pool"] || w["source"] != d["source"] || w["path"] != d["path"] || (w["readonly"] == "true") != (d["readonly"] == "true") {
				return false
			}
		}
	}
	return n == len(want)
}

// waitPluginAgent installs the agent in the container (through Incus, which needs no network) and waits until it answers.
func (e *Engine) waitPluginAgent(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var last error
	// The agent of a plugin's container is not a machine's: the engine's upgrade bookkeeping (agentWatch) is for machines, so the plain
	// provider is used. Ensure installs or upgrades the agent as it does for a machine, so a daemon that was updated updates the plugin's.
	agents := e.o.Agents
	if w, ok := agents.(agentWatch); ok {
		agents = w.AgentProvider
	}
	for {
		if _, _, err := agents.Ensure(ctx, name); err == nil {
			return nil
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return engine.Conflict("the guest agent of the plugin's container did not start: %v", last)
		case <-time.After(max(e.o.PollInterval, 200*time.Millisecond)):
		}
	}
}

// ensureImage makes sure the plugin's image is in Incus under its alias, importing it the first time, and lets go of the aliases of the
// plugin's older images.
func (e *Engine) ensureImage(ctx context.Context, plugin string, img engine.PluginImage) error {
	if _, err := e.o.Incus.FindImage(ctx, img.Alias, "container"); err == nil {
		return nil
	} else if !incus.IsNotFound(err) {
		return wrap(err)
	}
	r, err := img.Open()
	if err != nil {
		return fmt.Errorf("the plugin's image: %w", err)
	}
	if c, ok := r.(io.Closer); ok {
		defer c.Close()
	}
	desc := "wei plugin " + plugin
	if _, err := e.o.Incus.ImportImage(ctx, incus.ImageImport{Meta: r, Alias: img.Alias, Properties: map[string]string{"description": desc}}); err != nil {
		// The image is in Incus already, under no alias of ours (an alias that was removed, an import that was cut short): it is given its alias.
		if _, gerr := e.o.Incus.GetImage(ctx, img.Digest); img.Digest == "" || gerr != nil || !incus.IsConflict(err) {
			return fmt.Errorf("import the plugin's image: %w", wrap(err))
		}
		if err := e.o.Incus.CreateAlias(ctx, img.Alias, img.Digest, "container", desc); err != nil {
			return fmt.Errorf("name the plugin's image: %w", wrap(err))
		}
	}
	// An image of the plugin that an older build left: its alias goes (the image goes with it when nothing uses it).
	if aliases, err := e.o.Incus.ListAliases(ctx); err == nil {
		prefix := "wei-plugin/" + plugin + "/"
		for _, a := range aliases {
			if strings.HasPrefix(a.Name, prefix) && a.Name != img.Alias {
				_ = e.o.Incus.DeleteAlias(ctx, a.Name)
				_ = e.o.Incus.DeleteImage(ctx, a.Target)
			}
		}
	}
	return nil
}

func (e *Engine) makePluginInstance(ctx context.Context, name string, m engine.PluginMake) error {
	ref := incus.ImageRef{Alias: m.Image.Alias, Type: "container"}
	if m.Box != nil {
		// A box: the image the daemon checked and pinned, by its fingerprint.
		ref = incus.ImageRef{Fingerprint: m.Box.Fingerprint, Type: "container"}
	} else if err := e.ensureImage(ctx, m.Name, m.Image); err != nil {
		return err
	}
	pool, err := e.o.Incus.DefaultPool(ctx)
	if err != nil {
		return fmt.Errorf("find the storage pool: %w", wrap(err))
	}
	req := iapi.InstancesPost{Name: name, Type: iapi.InstanceTypeContainer}
	// No profile and no network card: the plugin has no way out and nobody has a way in but the daemon's, through its agent.
	req.Profiles = []string{}
	req.Description = "wei: the plugin " + m.Name + " of environment " + m.Env
	req.Config = map[string]string{
		"boot.autostart":      "false",
		machine.KeyManaged:    "true",
		machine.KeyEnv:        m.Env,
		machine.KeyPlugin:     m.Name,
		machine.KeyPluginHash: m.Hash,
	}
	if m.MemoryMiB > 0 {
		req.Config["limits.memory"] = strconv.Itoa(m.MemoryMiB) + "MiB"
	}
	if m.CPUs > 0 && m.Sandbox == nil {
		req.Config["limits.cpu"] = strconv.Itoa(m.CPUs)
	}
	req.Devices = pluginDisks(m.Disks)
	req.Devices["root"] = map[string]string{"type": "disk", "path": "/", "pool": pool}
	if sb := m.Sandbox; sb != nil {
		// A third party's container (measured on a real Incus, "Measured in T0"): its own small range of ids, so that 24 such plugins fit on a host
		// where the default size lets 3; a CPU quota (limits.cpu does nothing where the cgroup has no cpuset, the allowance does everywhere);
		// the processes of the container, with room for the daemon's own; and a size on the root disk, which only some pools enforce.
		req.Config["security.idmap.isolated"] = "true"
		req.Config["security.idmap.size"] = strconv.Itoa(sb.IDMapSize)
		req.Config["limits.cpu.allowance"] = fmt.Sprintf("%dms/100ms", max(m.CPUs, 1)*100)
		req.Config["limits.processes"] = strconv.Itoa(sb.Processes)
		if sb.RootDiskMiB > 0 {
			req.Devices["root"]["size"] = strconv.Itoa(sb.RootDiskMiB) + "MiB"
		}
	}
	if err := e.o.Incus.CreateInstance(ctx, req, ref, nil); err != nil {
		return fmt.Errorf("make the plugin's container: %w", wrap(err))
	}
	made, _, err := e.o.Incus.GetInstance(ctx, name)
	if err != nil {
		return fmt.Errorf("read the plugin's container: %w", wrap(err))
	}
	for dn, d := range made.ExpandedDevices {
		if d["type"] == "nic" {
			_ = e.removePluginInstance(ctx, name)
			return fmt.Errorf("the plugin's container has a network card (%q) that it must not have; it was removed", dn)
		}
	}
	if m.Sandbox != nil {
		if ps := imagecheck.CheckInstance(&imagecheck.Instance{Profiles: made.Profiles, Config: made.Config, Devices: made.ExpandedDevices}); len(ps) > 0 {
			_ = e.removePluginInstance(ctx, name)
			return ps
		}
		if made.Config["security.privileged"] == "true" || made.Config["security.idmap.isolated"] != "true" {
			_ = e.removePluginInstance(ctx, name)
			return fmt.Errorf("the plugin's container is not unprivileged with an id map of its own, as a third party's must be; it was removed")
		}
	}
	if m.Box != nil {
		// A box is the one thing a plugin's container gets that the daemon did not generate: what Incus made of it is checked, and a container
		// that is not what a plugin's is, is removed.
		if ps := imagecheck.CheckInstance(&imagecheck.Instance{Profiles: made.Profiles, Config: made.Config, Devices: made.ExpandedDevices}); len(ps) > 0 {
			_ = e.removePluginInstance(ctx, name)
			return ps
		}
	}
	return nil
}

// PluginPoolDriver implements engine.Plugger.
func (e *Engine) PluginPoolDriver(ctx context.Context) (string, error) {
	if err := e.requireReady(); err != nil {
		return "", err
	}
	name, err := e.o.Incus.DefaultPool(ctx)
	if err != nil {
		return "", wrap(err)
	}
	info, err := e.o.Incus.Pool(ctx, name)
	if err != nil {
		return "", wrap(err)
	}
	return info.Driver, nil
}

// PluginFolders implements engine.Plugger: on a `dir` pool the files of a container are in the folder `containers/<instance>/rootfs` of the pool's
// source, and those of a custom volume in `custom/default_<volume>` (Incus prefixes a volume with its project's name, the default project's too).
// The pool is asked for its source: the daemon builds the paths from that and from names it gave, never from anything a guest said. It is looked
// at, not trusted: a folder that is not there (Incus is on another computer, or runs in a snap's own file system) is Unavailable, and says so.
func (e *Engine) PluginFolders(ctx context.Context, env, name string, disks []engine.PluginDisk) (engine.PluginFolders, error) {
	if err := e.requireReady(); err != nil {
		return engine.PluginFolders{}, err
	}
	rootPool, err := e.o.Incus.DefaultPool(ctx)
	if err != nil {
		return engine.PluginFolders{}, wrap(err)
	}
	out := engine.PluginFolders{Volumes: map[string]string{}}
	if out.Root, err = e.poolFolder(ctx, rootPool, "containers", machine.PluginInstanceName(env, name), "rootfs"); err != nil {
		return engine.PluginFolders{}, err
	}
	for _, d := range disks {
		if d.Source == "" {
			continue
		}
		if out.Volumes[d.Source], err = e.poolFolder(ctx, d.Pool, "custom", "default_"+d.Source); err != nil {
			return engine.PluginFolders{}, err
		}
	}
	return out, nil
}

func (e *Engine) poolFolder(ctx context.Context, pool, kind, name string, tail ...string) (string, error) {
	info, err := e.o.Incus.Pool(ctx, pool)
	if err != nil {
		return "", wrap(err)
	}
	if info.Driver != "dir" {
		return "", engine.Unsupported("the storage pool %s is a %s pool: the daemon looks into the folders of a dir pool only", pool, info.Driver)
	}
	if !filepath.IsAbs(info.Source) {
		return "", engine.Unavailable("the storage pool %s says no folder on this computer (its source is %q)", pool, info.Source)
	}
	if strings.Contains(name, "/") || strings.Contains(name, "..") {
		return "", engine.Unsupported("%q is not a name the daemon looks for in a pool", name)
	}
	p := filepath.Join(append([]string{info.Source, kind, name}, tail...)...)
	if fi, err := os.Lstat(p); err != nil || !fi.IsDir() {
		return "", engine.Unavailable("%s is not a folder the daemon can see (Incus may be on another computer)", p)
	}
	return p, nil
}

// PluginImageForget removes the image the daemon imported for a package that is uninstalled: its alias and the image behind it. Only an alias
// under wei-plugin/ is touched.
func (e *Engine) PluginImageForget(ctx context.Context, alias string) error {
	if !strings.HasPrefix(alias, "wei-plugin/") {
		return nil
	}
	aliases, err := e.o.Incus.ListAliases(ctx)
	if err != nil {
		return wrap(err)
	}
	for _, a := range aliases {
		if a.Name == alias {
			_ = e.o.Incus.DeleteAlias(ctx, a.Name)
			_ = e.o.Incus.DeleteImage(ctx, a.Target)
		}
	}
	return nil
}

// PluginBoxFind implements engine.Plugger.
func (e *Engine) PluginBoxFind(ctx context.Context, entry string) (engine.PluginBox, error) {
	if err := e.requireReady(); err != nil {
		return engine.PluginBox{}, err
	}
	en, ok := e.catalogSet().Get(entry)
	if !ok || en.PluginImage == "" {
		return engine.PluginBox{}, engine.NotFound("%q is not the image of a plugin in the built-in catalogue", entry)
	}
	img, err := e.boxExists(ctx, box.LocalAlias(en.BoxName(), en.Default().Version, api.MachineContainer), api.MachineContainer)
	if err != nil {
		return engine.PluginBox{}, err
	}
	if img == nil {
		return engine.PluginBox{}, nil
	}
	return engine.PluginBox{Built: true, Image: imagecheck.Image{Fingerprint: img.Fingerprint, Type: img.Type, Architecture: img.Architecture,
		Properties: img.Properties, Profiles: img.Profiles}}, nil
}

// PluginBoxBuild implements engine.Plugger: the build is an operation like any other box_create (it shows in the operations, and a person can
// cancel it), and this waits for it.
func (e *Engine) PluginBoxBuild(ctx context.Context, entry string, progress func(string)) error {
	en, ok := e.catalogSet().Get(entry)
	if !ok || en.PluginImage == "" {
		return engine.NotFound("%q is not the image of a plugin in the built-in catalogue", entry)
	}
	op, err := e.CreateCatalogBox(ctx, api.CatalogBoxCreate{Catalog: api.CatalogSource{Name: entry}})
	if err != nil {
		return err
	}
	if progress != nil {
		progress("building the box " + en.BoxName() + " (operation " + op.ID + ")")
	}
	for {
		got, gerr := e.o.Ops.Get(op.ID)
		if gerr == nil && got.Status != api.OpRunning {
			if got.Status != api.OpSucceeded {
				why := got.Error
				if why == "" {
					why = string(got.Status)
				}
				return fmt.Errorf("the build of %s did not succeed: %s", en.BoxName(), why)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			_, _ = e.o.Ops.Cancel(op.ID)
			return context.Cause(ctx)
		case <-time.After(max(e.o.PollInterval, 250*time.Millisecond)):
		}
	}
}

// PluginPush implements engine.Plugger: the file goes in through the agent as a tar of one regular file, which the agent writes next to its
// destination and renames over it (so a file that is being run is replaced, not written into).
func (e *Engine) PluginPush(ctx context.Context, env, name, file string, program []byte) error {
	a, _, err := e.pluginAgent(ctx, env, name)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: "./", Mode: 0o755, Uname: "root", Gname: "root"}); err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: path.Base(file), Mode: 0o755, Size: int64(len(program)), Uname: "root", Gname: "root"}); err != nil {
		return err
	}
	if _, err := tw.Write(program); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if _, err := a.PutFiles(ctx, agentapi.FilesQuery{Dest: path.Dir(file), Kind: agentapi.KindDir, Contents: true}, &buf); err != nil {
		return fmt.Errorf("put the program into the plugin's container: %w", wrap(err))
	}
	return nil
}

// PluginSelftest implements engine.Plugger.
func (e *Engine) PluginSelftest(ctx context.Context, env, name string, argv []string) ([]byte, error) {
	a, _, err := e.pluginAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	id := fmt.Sprintf("plugin-%s-selftest-%x", name, time.Now().UnixNano()/1e6)
	if _, err := a.StartJob(ctx, id, agentapi.JobSpec{Argv: argv, User: "root", MaxOutputBytes: imagecheck.MaxSelftestBytes * 2}); err != nil {
		return nil, wrap(err)
	}
	var out, errOut bytes.Buffer
	job, err := a.FollowJob(ctx, id, host.FollowOptions{}, func(ev agentapi.JobEvent) error {
		switch ev.Stream {
		case agentapi.StreamStdout:
			if out.Len() <= imagecheck.MaxSelftestBytes {
				out.Write(ev.Data)
			}
		case agentapi.StreamStderr:
			if errOut.Len() <= 512 {
				errOut.Write(ev.Data)
			}
		}
		return nil
	})
	_ = a.RemoveJob(context.WithoutCancel(ctx), id)
	if err != nil {
		return nil, wrap(err)
	}
	if job.State != agentapi.JobSucceeded {
		msg := strings.TrimSpace(errOut.String())
		if msg == "" {
			msg = string(job.State)
		}
		return nil, fmt.Errorf("the program's self-test failed: %s", msg)
	}
	return out.Bytes(), nil
}

// stopPluginInstance stops a plugin's container. One that is not there, or is stopped already (the plugin stops it a little after the last
// machine halts, and Incus answers a stop of a stopped instance with "The instance is already stopped"), is what was wanted.
func (e *Engine) stopPluginInstance(ctx context.Context, name string) error {
	ok := func(err error) bool {
		return err == nil || incus.IsNotFound(err) || strings.Contains(err.Error(), "already stopped")
	}
	err := e.o.Incus.SetState(ctx, name, iapi.InstanceStatePut{Action: "stop", Timeout: 10})
	if !ok(err) {
		err = e.o.Incus.SetState(ctx, name, iapi.InstanceStatePut{Action: "stop", Force: true})
	}
	if !ok(err) {
		return wrap(err)
	}
	return nil
}

func (e *Engine) removePluginInstance(ctx context.Context, name string) error {
	if err := e.stopPluginInstance(ctx, name); err != nil {
		return err
	}
	e.o.Agents.Forget(name)
	if err := e.o.Incus.DeleteInstance(ctx, name); err != nil && !incus.IsNotFound(err) {
		return wrap(err)
	}
	return nil
}

// PluginRemove implements engine.Plugger. An instance that is not the plugin's is not removed.
func (e *Engine) PluginRemove(ctx context.Context, env, name string) error {
	if err := e.requireReady(); err != nil {
		return err
	}
	inst, _, err := e.pluginInstance(ctx, env, name)
	if err != nil || inst == nil {
		return err
	}
	return e.removePluginInstance(ctx, inst.Name)
}

// pluginAgent is the agent of a plugin's running container, which PluginEnsure installed. The client is the one the manager keeps for
// the instance, so its session is reused.
func (e *Engine) pluginAgent(ctx context.Context, env, name string) (incus.Agent, string, error) {
	inst, _, err := e.pluginInstance(ctx, env, name)
	if err != nil {
		return nil, "", err
	}
	if inst == nil {
		return nil, "", engine.NotFound("the plugin %s of environment %s has no container", name, env)
	}
	if inst.StatusCode != iapi.Running {
		return nil, "", engine.Conflict("the plugin's container is not running")
	}
	return e.o.Agents.Client(inst.Name), inst.Name, nil
}

// PluginRun implements engine.Plugger.
func (e *Engine) PluginRun(ctx context.Context, env, name, id string, argv []string, extra map[string]string) error {
	a, _, err := e.pluginAgent(ctx, env, name)
	if err != nil {
		return err
	}
	if j, err := a.Job(ctx, id); err == nil && j != nil {
		return nil // started already
	}
	jobEnv := map[string]string{
		"WEI_PLUGIN_ENV":      env,
		"WEI_PLUGIN_CALLBACK": agentapi.RelaySocket(agentapi.RelayDir("callback"), "callback"),
	}
	for k, v := range extra {
		if _, taken := jobEnv[k]; !taken {
			jobEnv[k] = v
		}
	}
	_, err = a.StartJob(ctx, id, agentapi.JobSpec{Argv: argv, User: "root", Env: jobEnv})
	if err != nil {
		return wrap(err)
	}
	return nil
}

// PluginJobState implements engine.Plugger.
func (e *Engine) PluginJobState(ctx context.Context, env, name, id string) (engine.PluginJob, error) {
	a, _, err := e.pluginAgent(ctx, env, name)
	if err != nil {
		return engine.PluginJob{}, err
	}
	j, err := a.Job(ctx, id)
	if err != nil {
		var re *host.RemoteError
		if errors.As(err, &re) && re.Status == 404 {
			return engine.PluginJob{State: "none"}, nil
		}
		return engine.PluginJob{}, wrap(err)
	}
	if j.State == agentapi.JobRunning {
		return engine.PluginJob{State: "running"}, nil
	}
	code := -1
	if j.ExitCode != nil {
		code = *j.ExitCode
	}
	return engine.PluginJob{State: "exited", ExitCode: code}, nil
}

// PluginDial implements engine.Plugger.
func (e *Engine) PluginDial(ctx context.Context, env, name string, port int) (net.Conn, error) {
	a, _, err := e.pluginAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	la, ok := a.(incus.LoopbackAgent)
	if !ok {
		return nil, engine.Conflict("the guest agent of the plugin's container has no loopback connections")
	}
	c, err := la.DialLoopback(ctx, port)
	if err != nil {
		if errors.Is(err, host.ErrConnectionRefused) {
			return nil, engine.ErrPortRefused
		}
		return nil, wrap(err)
	}
	return c, nil
}

// PluginRelayAttach implements engine.Plugger.
func (e *Engine) PluginRelayAttach(ctx context.Context, env, name, relay string, cfg agentapi.RelayConfig) (*mux.Session, error) {
	a, _, err := e.pluginAgent(ctx, env, name)
	if err != nil {
		return nil, err
	}
	ra, ok := a.(incus.RelayAgent)
	if !ok {
		return nil, host.ErrRelayUnsupported
	}
	sess, err := ra.DialRelayControl(ctx, relay, mux.Config{})
	if err != nil {
		return nil, err
	}
	if _, err := ra.PutRelay(ctx, relay, cfg); err != nil {
		_ = sess.Close()
		return nil, err
	}
	return sess, nil
}

// PluginRelayDetach implements engine.Plugger.
func (e *Engine) PluginRelayDetach(ctx context.Context, env, name, relay string) error {
	a, _, err := e.pluginAgent(ctx, env, name)
	if err != nil {
		var ee *engine.Error
		if errors.As(err, &ee) {
			return nil
		}
		return err
	}
	if ra, ok := a.(incus.RelayAgent); ok {
		if err := ra.DeleteRelay(ctx, relay); err != nil && !errors.Is(err, host.ErrAgentTooOld) && !errors.Is(err, host.ErrRelayUnsupported) {
			return err
		}
	}
	return nil
}
