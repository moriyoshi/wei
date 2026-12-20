package incustest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/incus"
)

// Info implements incus.API.
func (f *Fake) Info(ctx context.Context) (incus.ServerInfo, error) {
	if err := f.begin("Info", ""); err != nil {
		return incus.ServerInfo{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	exts := []string{"instances", "instance_get_full", "events", "network", "storage", "projects", incus.ExtPortIsolation}
	exts = slices.DeleteFunc(exts, func(e string) bool { return f.noExts[e] })
	return incus.ServerInfo{Version: "7.7.0-fake", Addresses: append([]string(nil), f.addrs...), Driver: "lxc | qemu", VMCapable: true,
		OSName: "Fake OS", CPUs: 8, MemTotal: 16 << 30, MemUsed: 4 << 30, Extensions: exts}, nil
}

// LackExtension makes the fake an Incus server without an API extension (an older one): Info does not list it, and a device that uses what it adds is
// refused as the real server refuses an option it does not know. Only instance_nic_bridged_port_isolation (security.port_isolation on a card) is modelled.
func (f *Fake) LackExtension(name string, lacks bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noExts == nil {
		f.noExts = map[string]bool{}
	}
	if lacks {
		f.noExts[name] = true
	} else {
		delete(f.noExts, name)
	}
}

// SetListenAddresses sets Incus's network listeners.
func (f *Fake) SetListenAddresses(a ...string) { f.mu.Lock(); f.addrs = a; f.mu.Unlock() }

// DefaultPool implements incus.API.
func (f *Fake) DefaultPool(ctx context.Context) (string, error) {
	if err := f.begin("DefaultPool", ""); err != nil {
		return "", err
	}
	return f.pool, nil
}

// DefaultProfileCards implements incus.API: the default profile has one card, eth0, on the default bridge.
func (f *Fake) DefaultProfileCards(ctx context.Context) ([]string, error) {
	if err := f.begin("DefaultProfileCards", ""); err != nil {
		return nil, err
	}
	return []string{"eth0"}, nil
}

// Pool implements incus.API.
func (f *Fake) Pool(ctx context.Context, name string) (incus.PoolInfo, error) {
	if err := f.begin("Pool", name); err != nil {
		return incus.PoolInfo{}, err
	}
	if name != f.pool && name != "local" {
		return incus.PoolInfo{}, notFound("Storage pool", name)
	}
	f.mu.Lock()
	src, driver := f.poolSource, f.poolDriver
	f.mu.Unlock()
	if driver == "" {
		driver = "dir"
	}
	return incus.PoolInfo{Name: name, Driver: driver, Source: src, Total: 100 << 30, Used: 10 << 30}, nil
}

// VMDiskUsage implements incus.API; the fake has no pool figures.
func (f *Fake) VMDiskUsage(ctx context.Context, pool, name string) (int64, error) {
	if err := f.begin("VMDiskUsage", name); err != nil {
		return 0, err
	}
	return 0, nil
}

// --- Networks -----------------------------------------------------------------------------------

func (f *Fake) networkLocked(n *api.Network) api.Network {
	out := *n
	out.UsedBy = nil
	for _, fi := range f.insts {
		for _, d := range fi.inst.Devices {
			if d["type"] == "nic" && d["network"] == n.Name {
				out.UsedBy = append(out.UsedBy, "/1.0/instances/"+fi.inst.Name)
				break
			}
		}
	}
	sort.Strings(out.UsedBy)
	return out
}

// ListNetworks implements incus.API.
func (f *Fake) ListNetworks(ctx context.Context) ([]api.Network, error) {
	if err := f.begin("ListNetworks", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []api.Network
	for _, n := range f.nets {
		out = append(out, f.networkLocked(n))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetNetwork implements incus.API.
func (f *Fake) GetNetwork(ctx context.Context, name string) (*api.Network, error) {
	if err := f.begin("GetNetwork", name); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.nets[name]
	if n == nil && name == DefaultBridge {
		addr := f.bridgeAddr
		if addr == "" {
			addr = "10.20.0.1/16"
		}
		return &api.Network{Name: name, Type: "bridge", Managed: true, NetworkPut: api.NetworkPut{Config: map[string]string{"ipv4.address": addr}}}, nil
	}
	if n == nil {
		return nil, notFound("Network", name)
	}
	out := f.networkLocked(n)
	return &out, nil
}

// UpdateNetworkConfig implements incus.API.
func (f *Fake) UpdateNetworkConfig(ctx context.Context, name string, edit func(cfg map[string]string) map[string]string) error {
	if err := f.begin("UpdateNetworkConfig", name); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.nets[name]
	if n == nil {
		return notFound("Network", name)
	}
	n.Config = cloneMap(edit(cloneMap(n.Config)))
	return nil
}

// GetNetworkLeases implements incus.API.
func (f *Fake) GetNetworkLeases(ctx context.Context, name string) ([]api.NetworkLease, error) {
	if err := f.begin("GetNetworkLeases", name); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nets[name] == nil && name != DefaultBridge {
		return nil, notFound("Network", name)
	}
	return append([]api.NetworkLease(nil), f.leases[name]...), nil
}

// SeedLease adds a DHCP lease to a network, as Incus's dnsmasq would hold it.
func (f *Fake) SeedLease(network string, l api.NetworkLease) {
	f.mu.Lock()
	if f.leases == nil {
		f.leases = map[string][]api.NetworkLease{}
	}
	f.leases[network] = append(f.leases[network], l)
	f.mu.Unlock()
}

// SetAgentUnreachable makes a running instance's state carry no network, as
// Incus reports it when the incus-agent in the guest doesn't answer.
func (f *Fake) SetAgentUnreachable(instance string, v bool) {
	f.mu.Lock()
	if f.noAgent == nil {
		f.noAgent = map[string]bool{}
	}
	f.noAgent[instance] = v
	f.mu.Unlock()
}

// SeedNetwork adds a network as somebody else would have made it.
func (f *Fake) SeedNetwork(name string, cfg map[string]string, managed bool) {
	f.mu.Lock()
	f.nets[name] = &api.Network{Name: name, Type: "bridge", Managed: managed, NetworkPut: api.NetworkPut{Config: cfg}}
	f.mu.Unlock()
}

// CreateNetwork implements incus.API.
func (f *Fake) CreateNetwork(ctx context.Context, post api.NetworksPost) error {
	if err := f.begin("CreateNetwork", post.Name); err != nil {
		return err
	}
	if err := f.wait(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(post.Name) == 0 || len(post.Name) > 15 {
		return incus.Errorf(http.StatusBadRequest, "Network name %q isn't a valid interface name (1-15 characters)", post.Name)
	}
	if f.nets[post.Name] != nil {
		return incus.Errorf(http.StatusConflict, "The network already exists")
	}
	f.nets[post.Name] = &api.Network{Name: post.Name, Type: "bridge", Managed: true, NetworkPut: api.NetworkPut{Config: cloneMap(post.Config)}}
	return nil
}

// DeleteNetwork implements incus.API.
func (f *Fake) DeleteNetwork(ctx context.Context, name string) error {
	if err := f.begin("DeleteNetwork", name); err != nil {
		return err
	}
	if err := f.wait(ctx); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.nets[name]
	if n == nil {
		return notFound("Network", name)
	}
	if u := f.networkLocked(n).UsedBy; len(u) > 0 {
		return incus.Errorf(http.StatusBadRequest, "The network is currently in use")
	}
	delete(f.nets, name)
	return nil
}

// NetworkNames lists networks.
func (f *Fake) NetworkNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for n := range f.nets {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// --- Images -------------------------------------------------------------------------------------------

// AddRemoteImage makes server's alias downloadable for the given type
// ("container" or "virtual-machine").
func (f *Fake) AddRemoteImage(server, alias, typ string) {
	f.mu.Lock()
	sum := sha256.Sum256([]byte(server + "|" + alias + "|" + typ))
	fp := hex.EncodeToString(sum[:])
	f.remotes[server+"|"+alias+"|"+typ] = fp
	f.mu.Unlock()
}

// SetRemoteImage makes the server's alias point at fp from now on: the image
// server published a newer image under the same name.
func (f *Fake) SetRemoteImage(server, alias, typ, fp string) {
	f.mu.Lock()
	f.remotes[server+"|"+alias+"|"+typ] = fp
	f.mu.Unlock()
}

// SetIncusImageList makes Incus's own copy of the image server's list older
// than the server's answer to us: it has fp under the name, not the newest
// image (SetRemoteImage), as for an hour after a release is published. An empty
// fp means that it has no such name at all. Creating from the image, or
// copying it, then takes fp, as the real connection does by asking again by
// name, or fails with its error for a name that is missing.
func (f *Fake) SetIncusImageList(server, alias, typ, fp string) {
	f.mu.Lock()
	if f.incusList == nil {
		f.incusList = map[string]string{}
	}
	f.incusList[server+"|"+alias+"|"+typ] = fp
	f.mu.Unlock()
}

// usedImageLocked is the image Incus downloads for ref: the one that
// resolveImageLocked names, or what its older list has under the name.
func (f *Fake) usedImageLocked(ref incus.ImageRef) (*api.Image, error) {
	if ref.Empty {
		return &api.Image{}, nil
	}
	img, err := f.resolveImageLocked(ref)
	if err != nil || ref.Server == "" {
		return img, err
	}
	typ := ref.Type
	if typ == "" {
		typ = "container"
	}
	known, ok := f.incusList[ref.Server+"|"+ref.Alias+"|"+typ]
	if !ok || known == img.Fingerprint {
		return img, nil
	}
	if known == "" {
		return nil, incus.StaleImageList(ref, nil)
	}
	return &api.Image{Fingerprint: known, Type: typ}, nil
}

// SetRemoteDown makes every image server unreachable (or reachable again):
// what a machine without a network sees. Local images are not affected.
func (f *Fake) SetRemoteDown(down bool) {
	f.mu.Lock()
	f.remoteDown = down
	f.mu.Unlock()
}

func (f *Fake) resolveImageLocked(ref incus.ImageRef) (*api.Image, error) {
	typ := ref.Type
	if typ == "" {
		typ = "container"
	}
	if ref.Server != "" {
		if f.remoteDown {
			return nil, fmt.Errorf("connect to %s: dial tcp: lookup failed: network is unreachable", ref.Server)
		}
		fp, ok := f.remotes[ref.Server+"|"+ref.Alias+"|"+typ]
		if !ok {
			return nil, incus.Errorf(http.StatusNotFound, "Image %q not found on %s", ref.Alias, ref.Server)
		}
		return &api.Image{Fingerprint: fp, Type: typ}, nil
	}
	fp := ref.Fingerprint
	if fp == "" {
		fp = f.aliases[ref.Alias]
	}
	img := f.images[fp]
	if img == nil {
		return nil, incus.Errorf(http.StatusNotFound, "Image %q not found", ref.Alias+ref.Fingerprint)
	}
	return img, nil
}

// ListImages implements incus.API.
func (f *Fake) ListImages(ctx context.Context) ([]api.Image, error) {
	if err := f.begin("ListImages", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []api.Image
	for fp, img := range f.images {
		c := *img
		c.Aliases = nil
		for a, t := range f.aliases {
			if t == fp {
				c.Aliases = append(c.Aliases, api.ImageAlias{Name: a})
			}
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Fingerprint < out[j].Fingerprint })
	return out, nil
}

// SeedImage adds a local image with the given alias and properties.
func (f *Fake) SeedImage(fp, alias, typ string, props map[string]string) {
	f.mu.Lock()
	f.images[fp] = &api.Image{Fingerprint: fp, Type: typ, Size: 1 << 20, UploadedAt: time.Now(), ImagePut: api.ImagePut{Properties: cloneMap(props)}}
	if alias != "" {
		f.aliases[alias] = fp
	}
	f.mu.Unlock()
}

// Image returns a copy of a local image.
func (f *Fake) Image(fp string) (api.Image, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	img := f.images[fp]
	if img == nil {
		return api.Image{}, false
	}
	return *img, true
}

// FindImage implements incus.API.
func (f *Fake) FindImage(ctx context.Context, alias, typ string) (*api.Image, error) {
	if err := f.begin("FindImage", alias); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fp, ok := f.aliases[alias]
	if !ok || (typ != "" && f.images[fp].Type != typ) {
		return nil, notFound("Image alias", alias)
	}
	c := *f.images[fp]
	return &c, nil
}

// CopyImage implements incus.API.
func (f *Fake) CopyImage(ctx context.Context, ref incus.ImageRef, alias string, props map[string]string, progress func(string, int)) (string, error) {
	if err := f.begin("CopyImage", alias); err != nil {
		return "", err
	}
	f.mu.Lock()
	src, err := f.usedImageLocked(ref)
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	for _, p := range []int{0, 50, 100} {
		if progress != nil {
			progress("Downloading image", p)
		}
		if err := f.wait(ctx); err != nil {
			return "", err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.aliases[alias]; ok && a != src.Fingerprint {
		return "", incus.Errorf(http.StatusConflict, "Alias %q already exists", alias)
	}
	if f.images[src.Fingerprint] == nil {
		f.images[src.Fingerprint] = &api.Image{Fingerprint: src.Fingerprint, Type: src.Type, Size: 120 << 20, UploadedAt: time.Now(), ImagePut: api.ImagePut{Properties: map[string]string{"os": "Debian"}}}
		for k, v := range props {
			f.images[src.Fingerprint].Properties[k] = v
		}
	}
	// Like Incus: an image that is already local keeps its properties.
	f.aliases[alias] = src.Fingerprint
	return src.Fingerprint, nil
}

// GetImage implements incus.API.
func (f *Fake) GetImage(ctx context.Context, fp string) (*api.Image, error) {
	if err := f.begin("GetImage", fp); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	img := f.images[fp]
	if img == nil {
		return nil, notFound("Image", fp)
	}
	c := *img
	c.Properties = cloneMap(img.Properties)
	for a, t := range f.aliases {
		if t == fp {
			c.Aliases = append(c.Aliases, api.ImageAlias{Name: a, Description: f.aliasDesc[a]})
		}
	}
	return &c, nil
}

// RemoteFingerprint implements incus.API.
func (f *Fake) RemoteFingerprint(ctx context.Context, ref incus.ImageRef) (string, error) {
	if err := f.begin("RemoteFingerprint", ref.Alias); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	img, err := f.resolveImageLocked(ref)
	if err != nil {
		return "", err
	}
	return img.Fingerprint, nil
}

// ListAliases implements incus.API.
func (f *Fake) ListAliases(ctx context.Context) ([]api.ImageAliasesEntry, error) {
	if err := f.begin("ListAliases", ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []api.ImageAliasesEntry
	for a, fp := range f.aliases {
		e := api.ImageAliasesEntry{Name: a, Target: fp, Description: f.aliasDesc[a]}
		if img := f.images[fp]; img != nil {
			e.Type = img.Type
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// CreateAlias implements incus.API.
func (f *Fake) CreateAlias(ctx context.Context, alias, fp, typ, desc string) error {
	if err := f.begin("CreateAlias", alias); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.images[fp] == nil {
		return notFound("Image", fp)
	}
	if _, dup := f.aliases[alias]; dup {
		return incus.Errorf(http.StatusConflict, "Alias %q already exists", alias)
	}
	f.aliases[alias], f.aliasDesc[alias] = fp, desc
	return nil
}

// DeleteAlias implements incus.API.
func (f *Fake) DeleteAlias(ctx context.Context, alias string) error {
	if err := f.begin("DeleteAlias", alias); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.aliases[alias]; !ok {
		return notFound("Image alias", alias)
	}
	delete(f.aliases, alias)
	delete(f.aliasDesc, alias)
	return nil
}

// ImportImage implements incus.API.
func (f *Fake) ImportImage(ctx context.Context, imp incus.ImageImport) (string, error) {
	if err := f.begin("ImportImage", imp.Alias); err != nil {
		return "", err
	}
	data, err := io.ReadAll(imp.Meta)
	if err != nil {
		return "", err
	}
	if err := f.wait(ctx); err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	fp := hex.EncodeToString(sum[:])
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, dup := f.aliases[imp.Alias]; dup {
		return "", incus.Errorf(http.StatusConflict, "Alias %q already exists", imp.Alias)
	}
	if f.images[fp] != nil {
		return "", incus.Errorf(http.StatusConflict, "Image with same fingerprint already exists")
	}
	f.images[fp] = &api.Image{Fingerprint: fp, Type: "container", Size: int64(len(data)), UploadedAt: time.Now(), ImagePut: api.ImagePut{Properties: cloneMap(imp.Properties)}}
	f.aliases[imp.Alias] = fp
	f.files["__image__"+fp] = map[string][]byte{"data": data}
	return fp, nil
}

// ImageData returns the bytes of an imported image.
func (f *Fake) ImageData(fp string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files["__image__"+fp]["data"]
}

// PublishInstance implements incus.API.
func (f *Fake) PublishInstance(ctx context.Context, name, alias string, props map[string]string, opts ...incus.PublishOption) (string, error) {
	if err := f.begin("PublishInstance", name); err != nil {
		return "", err
	}
	if err := f.wait(ctx); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fi := f.insts[name]
	if fi == nil {
		return "", notFound("Instance", name)
	}
	if err := fi.busyErr(); err != nil {
		return "", err
	}
	if fi.inst.StatusCode != api.Stopped {
		return "", incus.Errorf(http.StatusBadRequest, "The instance is running; stop it before publishing")
	}
	if _, dup := f.aliases[alias]; dup {
		return "", incus.Errorf(http.StatusConflict, "Alias %q already exists", alias)
	}
	// As Conn does with the server's own words (measured on 7.7 without the zstd program): the compression it can't make is refused
	// unless the caller said what to use instead.
	po := incus.ResolvePublishOptions(opts)
	if f.noCompressor[po.Compression] {
		if po.IfUnsupported == "" {
			return "", incus.Errorf(http.StatusBadRequest, "Compression algorithm %q isn't supported on this system", po.Compression)
		}
		po.Compression = po.IfUnsupported
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%s", name, f.etag, alias)))
	fp := hex.EncodeToString(sum[:])
	f.images[fp] = &api.Image{Fingerprint: fp, Type: fi.inst.Type, Size: 300 << 20, UploadedAt: time.Now(), ImagePut: api.ImagePut{Properties: cloneMap(props)}}
	f.aliases[alias] = fp
	f.published[fp] = po.Compression
	if fl := f.files[name]; fl != nil {
		f.files[imageFilesKey(fp)] = cloneFiles(fl)
	}
	return fp, nil
}

// SetNoCompressor makes the server one that has no program for the compression algorithm (a host without zstd installed).
func (f *Fake) SetNoCompressor(algorithm string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noCompressor == nil {
		f.noCompressor = map[string]bool{}
	}
	f.noCompressor[algorithm] = true
}

// PublishedCompression is the compression that PublishInstance was asked for when it made the image fp ("" is the server's own, which on
// Incus is gzip); ok is false for an image that was not made from an instance.
func (f *Fake) PublishedCompression(fp string) (compression string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	compression, ok = f.published[fp]
	return compression, ok
}

// DeleteImage implements incus.API.
func (f *Fake) DeleteImage(ctx context.Context, fp string) error {
	if err := f.begin("DeleteImage", fp); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.images[fp] == nil {
		return notFound("Image", fp)
	}
	delete(f.images, fp)
	for a, t := range f.aliases {
		if t == fp {
			delete(f.aliases, a)
			delete(f.aliasDesc, a)
		}
	}
	return nil
}

// --- Exec and files -------------------------------------------------------------------------------------

// ExecHandler implements a command run in an instance.
type ExecHandler func(ctx context.Context, instance string, spec incus.ExecSpec, io incus.ExecIO) (int, error)

// SetExecHandler installs the handler Exec calls once it has checked that the
// instance can run commands.
func (f *Fake) SetExecHandler(h ExecHandler) { f.mu.Lock(); f.execH = h; f.mu.Unlock() }

// Exec implements incus.API.
func (f *Fake) Exec(ctx context.Context, name string, spec incus.ExecSpec, io incus.ExecIO) (int, error) {
	if err := f.begin("Exec", name); err != nil {
		return -1, err
	}
	f.mu.Lock()
	fi := f.insts[name]
	h := f.execH
	var err error
	switch {
	case fi == nil:
		err = notFound("Instance", name)
	case fi.inst.StatusCode != api.Running:
		err = incus.Errorf(http.StatusBadRequest, "Instance is not running")
	case fi.inst.Type == string(api.InstanceTypeVM) && (fi.firstBoot || time.Since(fi.started) < f.vmBoot):
		err = incus.Errorf(http.StatusInternalServerError, "VM agent isn't currently running")
	}
	f.mu.Unlock()
	if err != nil {
		return -1, err
	}
	if code, ran := f.runSeal(name, spec, io); ran {
		return code, nil
	}
	if h == nil {
		return 127, nil
	}
	return h(ctx, name, spec, io)
}

// WriteFile implements incus.API.
func (f *Fake) WriteFile(ctx context.Context, name, path string, r io.Reader, meta incus.FileMeta) error {
	if err := f.begin("WriteFile", name); err != nil {
		return err
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.insts[name] == nil {
		return notFound("Instance", name)
	}
	if f.files[name] == nil {
		f.files[name] = map[string][]byte{}
	}
	f.files[name][path] = data
	return nil
}

// ReadFile implements incus.API.
func (f *Fake) ReadFile(ctx context.Context, name, path string, max int64) ([]byte, error) {
	if err := f.begin("ReadFile", name); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.files[name][path]
	if !ok {
		return nil, notFound("File", path)
	}
	if int64(len(b)) > max {
		b = b[:max]
	}
	return bytes.Clone(b), nil
}

var _ = strings.TrimSpace
