package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"go.starlark.net/starlark"
	"golang.org/x/crypto/ssh"

	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/manifest"
	"github.com/moriyoshi/wei/internal/plugin/pkgfile"
	"github.com/moriyoshi/wei/internal/plugin/sshsig"
)

// The scenarios of third-party plugins (docs/plugins.md, docs/plugin-authors.md; .agents/docs/design/third-party-plugins.md): packages are made here,
// with the tool a publisher uses (plugin.Pack) or, to make a package that tool would refuse, by hand; the daemon is given them through its API.

// pluginProgramPath is the static program of the test build (the probe among the plugins), which a package for a real Incus carries as its program.
// The Makefile builds it for the daemon of the end-to-end tests (make plugins-test).
const pluginProgramPath = "internal/plugin/builtin/bin-test/wei-plugin"

func pluginProgram() ([]byte, error) {
	for _, p := range []string{os.Getenv("WEI_E2E_PLUGIN_PROGRAM"), pluginProgramPath, podmanGuestDir + "/wei-plugin-test"} {
		if p == "" {
			continue
		}
		if b, err := os.ReadFile(p); err == nil {
			return b, nil
		}
	}
	return nil, fmt.Errorf("plugin_pack: no program for the package: build it with `make plugins-test` (%s), or say where it is in WEI_E2E_PLUGIN_PROGRAM", pluginProgramPath)
}

// packageResult is what the package builtins return.
func packageResult(body []byte, digest string) starlark.Value {
	return dictOf("body", string(body), "digest", digest, "size", len(body))
}

func stringMap(v starlark.Value, what string) (map[string]string, error) {
	out := map[string]string{}
	if v == nil || v == starlark.None {
		return out, nil
	}
	d, ok := v.(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf("%s is a dict of strings", what)
	}
	for _, it := range d.Items() {
		k, ok1 := starlark.AsString(it[0])
		x, ok2 := starlark.AsString(it[1])
		if !ok1 || !ok2 {
			return nil, fmt.Errorf("%s is a dict of strings", what)
		}
		out[k] = x
	}
	return out, nil
}

// entryList reads a list of dicts {name, type (file|dir|symlink|hardlink|fifo), linkname, mode, uid, gid, content, program} into tar headers and bodies.
// A file with program=True has the end-to-end build's static program for its content (a setuid copy of it, say).
func entryList(v starlark.Value, what string) ([]tar.Header, [][]byte, error) {
	var hs []tar.Header
	var bs [][]byte
	if v == nil || v == starlark.None {
		return nil, nil, nil
	}
	l, ok := v.(*starlark.List)
	if !ok {
		return nil, nil, fmt.Errorf("%s is a list of dicts", what)
	}
	for i := 0; i < l.Len(); i++ {
		d, ok := l.Index(i).(*starlark.Dict)
		if !ok {
			return nil, nil, fmt.Errorf("%s[%d] is a dict", what, i)
		}
		h := tar.Header{Name: dictString(d, "name"), Linkname: dictString(d, "linkname"), Mode: 0o644}
		switch t := dictString(d, "type"); t {
		case "", "file":
			h.Typeflag = tar.TypeReg
		case "dir":
			h.Typeflag, h.Mode = tar.TypeDir, 0o755
		case "symlink":
			h.Typeflag, h.Mode = tar.TypeSymlink, 0o777
		case "hardlink":
			h.Typeflag = tar.TypeLink
		case "fifo":
			h.Typeflag = tar.TypeFifo
		default:
			return nil, nil, fmt.Errorf("%s[%d]: type %q is not file, dir, symlink, hardlink or fifo", what, i, t)
		}
		if v, ok, _ := d.Get(starlark.String("mode")); ok {
			if n, ok := v.(starlark.Int); ok {
				m, _ := n.Int64()
				h.Mode = m
			}
		}
		for _, k := range []string{"uid", "gid"} {
			if v, ok, _ := d.Get(starlark.String(k)); ok {
				if n, ok := v.(starlark.Int); ok {
					x, _ := n.Int64()
					if k == "uid" {
						h.Uid = int(x)
					} else {
						h.Gid = int(x)
					}
				}
			}
		}
		body := []byte(dictString(d, "content"))
		if pv, ok, _ := d.Get(starlark.String("program")); ok && pv == starlark.True && h.Typeflag == tar.TypeReg {
			b, err := pluginProgram()
			if err != nil {
				return nil, nil, err
			}
			body = b
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		} else {
			body = nil
		}
		hs, bs = append(hs, h), append(bs, body)
	}
	return hs, bs, nil
}

func writeTar(w *tar.Writer, hs []tar.Header, bs [][]byte) error {
	for i := range hs {
		if err := w.WriteHeader(&hs[i]); err != nil {
			return err
		}
		if _, err := w.Write(bs[i]); err != nil {
			return err
		}
	}
	return nil
}

func plugin3pBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "plugin_pack", Usage: `plugin_pack(manifest, files=None, readme="", arch="", program=False, check=True)`, CanFail: true,
			Doc: "Makes a third-party plugin package the way a publisher does: with `wei plugin pack`'s own library (plugin.Pack), from a folder with `plugin.yaml` (the `manifest` text; its images entry is filled in by the pack), an optional README and a root file system (`files`: a dict of path to text, made executable; with program=True the static program of the end-to-end build is put at /opt/probe/probe, which a real Incus needs and the fake target does not). The pack runs the checks the daemon runs at staging, so a manifest or an image it refuses is an error: with check=False the error comes back as {error} instead of failing the scenario. Returns {body, digest, size}: `body` is the package's bytes, to be given to api_request as raw_body with Content-Type application/octet-stream (POST /plugin-packages), and `digest` is its SHA-256.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var manifest, readme, arch string
				var files starlark.Value = starlark.None
				var prog, check bool = false, true
				if err := starlark.UnpackArgs("plugin_pack", args, kwargs, "manifest", &manifest, "files?", &files, "readme?", &readme, "arch?", &arch, "program?", &prog, "check?", &check); err != nil {
					return nil, err
				}
				fm, err := stringMap(files, "files")
				if err != nil {
					return nil, err
				}
				dir, err := s.tmp.mkdir(tempBase(), "plugin-pack")
				if err != nil {
					return nil, err
				}
				write := func(rel string, b []byte, mode os.FileMode) error {
					p := filepath.Join(dir, rel)
					if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
						return err
					}
					return os.WriteFile(p, b, mode)
				}
				if err := write("plugin.yaml", []byte(manifest), 0o644); err != nil {
					return nil, err
				}
				if readme != "" {
					if err := write("README", []byte(readme), 0o644); err != nil {
						return nil, err
					}
				}
				if err := os.MkdirAll(filepath.Join(dir, "rootfs"), 0o755); err != nil {
					return nil, err
				}
				if len(fm) == 0 && !prog {
					// The fake target runs the plugin's code inside the daemon: the package only needs something to be a root file system.
					fm["opt/probe/probe"] = "stand-in for the probe's program\n"
				}
				for p, c := range fm {
					if err := write(filepath.Join("rootfs", p), []byte(c), 0o755); err != nil {
						return nil, err
					}
				}
				if prog {
					b, err := pluginProgram()
					if err != nil {
						return nil, err
					}
					if err := write("rootfs/opt/probe/probe", b, 0o755); err != nil {
						return nil, err
					}
				}
				if arch == "" {
					arch = runtime.GOARCH
				}
				var out bytes.Buffer
				pk, err := plugin.Pack(plugin.PackOptions{Dir: dir, Arch: arch}, &out)
				if err != nil {
					if check {
						return nil, fmt.Errorf("plugin_pack: %w", err)
					}
					return dictOf("error", err.Error()), nil
				}
				return packageResult(out.Bytes(), pk.Digest), nil
			}},
		{Name: "plugin_key", Usage: `plugin_key(comment="")`, CanFail: true,
			Doc: "Makes an Ed25519 key for a publisher, as `ssh-keygen -t ed25519` would. Returns {seed, public, fingerprint, comment}: `seed` (hex) is what plugin_sign signs with, `public` is the line of the .pub file (what POST /plugin-trust takes as `key`) and `fingerprint` is the SHA256:... the daemon and the review show.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var comment string
				if err := starlark.UnpackArgs("plugin_key", args, kwargs, "comment?", &comment); err != nil {
					return nil, err
				}
				pub, priv, err := ed25519.GenerateKey(rand.Reader)
				if err != nil {
					return nil, err
				}
				signer, err := ssh.NewSignerFromKey(priv)
				if err != nil {
					return nil, err
				}
				_ = pub
				line := sshsig.AuthorizedKey(signer.PublicKey())
				if comment != "" {
					line += " " + comment
				}
				return dictOf("seed", hex.EncodeToString(priv.Seed()), "public", line, "fingerprint", sshsig.Fingerprint(signer.PublicKey()), "comment", comment), nil
			}},
		{Name: "plugin_sign", Usage: `plugin_sign(package, seed, namespace="wei-plugin", hash="sha512", of=None)`, CanFail: true,
			Doc: "Signs a package made by plugin_pack the way a publisher does with `wei plugin payload | ssh-keygen -Y sign -n wei-plugin` and `wei plugin sign`: the signature covers the package's payload (the digests of its files, the signature file left out) and is put in the package as plugin.sig. Returns {body, digest, size, fingerprint}: another package (its digest is not the unsigned one's). seed is plugin_key's. namespace and hash (sha256 or sha512) can be changed to make a signature that the daemon must refuse (a namespace other than wei-plugin). With of (another package made by plugin_pack) the signature is the one of that package's payload, put in this package: a signature that is not of the package it is in. Unlike `wei plugin sign` it does not check the signature against the package, so that the daemon is the one that refuses a wrong one.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pk, of *starlark.Dict
				var seed, ns, hash string
				ns, hash = pkgfile.SignatureNamespace, sshsig.HashSHA512
				if err := starlark.UnpackArgs("plugin_sign", args, kwargs, "package", &pk, "seed", &seed, "namespace?", &ns, "hash?", &hash, "of?", &of); err != nil {
					return nil, err
				}
				bodyOf := func(d *starlark.Dict) (string, error) {
					bv, ok, _ := d.Get(starlark.String("body"))
					b, _ := starlark.AsString(bv)
					if !ok || b == "" {
						return "", errors.New("plugin_sign: package has no body (plugin_pack makes one)")
					}
					return b, nil
				}
				body, err := bodyOf(pk)
				if err != nil {
					return nil, err
				}
				signed := body
				if of != nil {
					if signed, err = bodyOf(of); err != nil {
						return nil, err
					}
				}
				raw, err := hex.DecodeString(seed)
				if err != nil || len(raw) != ed25519.SeedSize {
					return nil, errors.New("plugin_sign: seed is plugin_key's")
				}
				signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(raw))
				if err != nil {
					return nil, err
				}
				payload, err := manifest.Payload(strings.NewReader(signed))
				if err != nil {
					return nil, fmt.Errorf("plugin_sign: %w", err)
				}
				sig, err := sshsig.Sign(signer, ns, hash, payload)
				if err != nil {
					return nil, fmt.Errorf("plugin_sign: %w", err)
				}
				var out bytes.Buffer
				if err := pkgfile.WithSignature(strings.NewReader(body), sig, &out, pkgfile.Limits{}); err != nil {
					return nil, fmt.Errorf("plugin_sign: %w", err)
				}
				sum := sha256.Sum256(out.Bytes())
				r := packageResult(out.Bytes(), hex.EncodeToString(sum[:]))
				d := r.(*starlark.Dict)
				_ = d.SetKey(starlark.String("fingerprint"), starlark.String(sshsig.Fingerprint(signer.PublicKey())))
				return d, nil
			}},
		{Name: "plugin_package_raw", Usage: `plugin_package_raw(manifest, image=None, package=None, arch="", compress=True, patch_digest=True, program=False)`, CanFail: true,
			Doc: "Makes a package by hand, to give the daemon what `plugin_pack` would refuse to make. `image` is a list of the entries of the image's tar (dicts of name, type file|dir|symlink|hardlink|fifo, linkname, mode, uid, gid, content, and program=True for a file whose content is the static program of the end-to-end build, to have a copy of it with a mode or an owner of its own; the names are the tar's own, such as rootfs/etc/passwd or ../x), after a metadata.yaml; `package` is a list of more entries of the package's own tar (a folder, a link, a second plugin.yaml, plugin.sig: what the reader must refuse). The manifest's images entry for `arch` is set to the image's digest, unless patch_digest=False (a manifest that lies about its image). program=True adds the static program of the end-to-end build as rootfs/opt/probe/probe (which a real Incus needs). Returns {body, digest, size}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var manifest, arch string
				var image, pkg starlark.Value = starlark.None, starlark.None
				compress, patch, prog := true, true, false
				if err := starlark.UnpackArgs("plugin_package_raw", args, kwargs, "manifest", &manifest, "image?", &image, "package?", &pkg, "arch?", &arch, "compress?", &compress, "patch_digest?", &patch, "program?", &prog); err != nil {
					return nil, err
				}
				if arch == "" {
					arch = runtime.GOARCH
				}
				ih, ib, err := entryList(image, "image")
				if err != nil {
					return nil, err
				}
				if prog {
					b, err := pluginProgram()
					if err != nil {
						return nil, err
					}
					ih = append(ih, tar.Header{Name: "rootfs/opt/probe/probe", Mode: 0o755, Size: int64(len(b)), Typeflag: tar.TypeReg})
					ib = append(ib, b)
				}
				ph, pb, err := entryList(pkg, "package")
				if err != nil {
					return nil, err
				}
				var img bytes.Buffer
				var iw io.Writer = &img
				var zw *gzip.Writer
				if compress {
					zw = gzip.NewWriter(&img)
					iw = zw
				}
				tw := tar.NewWriter(iw)
				meta := []byte("architecture: " + map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[arch] + "\ncreation_date: 1767225600\n")
				all := append([]tar.Header{{Name: "metadata.yaml", Mode: 0o644, Size: int64(len(meta)), Typeflag: tar.TypeReg}}, ih...)
				allb := append([][]byte{meta}, ib...)
				if err := writeTar(tw, all, allb); err != nil {
					return nil, err
				}
				if err := tw.Close(); err != nil {
					return nil, err
				}
				if zw != nil {
					if err := zw.Close(); err != nil {
						return nil, err
					}
				}
				sum := sha256.Sum256(img.Bytes())
				digest := hex.EncodeToString(sum[:])
				if !patch {
					digest = strings.Repeat("0", 64)
				}
				m, err := plugin.SetImage([]byte(manifest), arch, "images/"+arch+".tar.gz", digest)
				if err != nil {
					return nil, err
				}
				var pk bytes.Buffer
				ptw := tar.NewWriter(&pk)
				head := []tar.Header{{Name: "plugin.yaml", Mode: 0o644, Size: int64(len(m)), Typeflag: tar.TypeReg}, {Name: "images/" + arch + ".tar.gz", Mode: 0o644, Size: int64(img.Len()), Typeflag: tar.TypeReg}}
				if err := writeTar(ptw, append(head, ph...), append([][]byte{m, img.Bytes()}, pb...)); err != nil {
					return nil, err
				}
				if err := ptw.Close(); err != nil {
					return nil, err
				}
				psum := sha256.Sum256(pk.Bytes())
				return packageResult(pk.Bytes(), hex.EncodeToString(psum[:])), nil
			}},
		{Name: "fake_plugin_folders", Usage: "fake_plugin_folders(env, plugin)", Needs: CapEgress, CanFail: true,
			Doc: "Where, on the computer, the fake target keeps what a third-party plugin's container and volumes hold: {root: path, volumes: {volume: path}}. The daemon writes it when it looks at the plugin's folders (to keep the soft disk limit), a moment after the plugin runs. A scenario writes files there as the plugin would (a real Incus has its own folders, and the plugin writes them from inside). The fake target only.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var env, name string
				if err := starlark.UnpackArgs("fake_plugin_folders", args, kwargs, "env", &env, "plugin", &name); err != nil {
					return nil, err
				}
				pp, ok := s.target.(pluginPaths)
				if !ok {
					return nil, errors.New("only the fake target keeps a plugin's folders where a scenario can write them")
				}
				b, err := os.ReadFile(filepath.Join(pp.PluginDir(), env+"."+name+".folders"))
				if err != nil {
					return nil, fmt.Errorf("the daemon has not said where the folders of %s/%s are: %w", env, name, err)
				}
				vols := map[string]any{}
				root := ""
				for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
					f := strings.SplitN(l, " ", 3)
					switch {
					case len(f) == 2 && f[0] == "root":
						root = f[1]
					case len(f) == 3 && f[0] == "volume":
						vols[f[1]] = f[2]
					}
				}
				return dictOf("root", root, "volumes", vols), nil
			}},
		{Name: "fake_plugin_pool", Usage: `fake_plugin_pool(driver="")`, Needs: CapEgress, CanFail: true,
			Doc: "Says which storage driver the fake target's pool has for the plugins' containers: \"dir\" (the default; it accepts a disk size and enforces none, so a third-party plugin's review says the limit is soft) or \"btrfs\" (it enforces them). The marker is removed when the scenario ends; driver=\"\" takes it away. The fake target only: a real Incus has the pool it has.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var driver string
				if err := starlark.UnpackArgs("fake_plugin_pool", args, kwargs, "driver?", &driver); err != nil {
					return nil, err
				}
				_, proxies := s.egressPlaces()
				if proxies == "" {
					return nil, errors.New("only the fake target has a pool whose driver can be chosen")
				}
				file := proxies + "/plugin-pool"
				if driver == "" {
					_, err := s.target.RunHost(s.ctx, "rm -f "+shQuote(file))
					return starlark.None, err
				}
				if driver != "dir" && driver != "btrfs" && driver != "zfs" {
					return nil, errors.New("the driver is dir, btrfs or zfs")
				}
				s.mu.Lock()
				s.cleanups = append(s.cleanups, cleanup{what: "the marker plugin-pool", do: func(ctx context.Context) error {
					_, err := s.target.RunHost(ctx, "rm -f "+shQuote(file))
					return err
				}})
				s.mu.Unlock()
				return starlark.None, s.writeHostFile(file, driver, "644")
			}},
	}
}
