package incusengine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	iapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/box"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/operation"
)

func boxID(fingerprint string) string {
	if len(fingerprint) > 12 {
		return fingerprint[:12]
	}
	return fingerprint
}

// ownedAliases returns our box aliases, with the image each points at.
func (e *Engine) ownedAliases(ctx context.Context) (map[string]iapi.ImageAliasesEntry, error) {
	entries, err := e.o.Incus.ListAliases(ctx)
	if err != nil {
		return nil, wrap(err)
	}
	out := map[string]iapi.ImageAliasesEntry{}
	for _, a := range entries {
		if box.IsAlias(a.Name) {
			out[a.Name] = a
		}
	}
	return out, nil
}

// ListBoxes implements engine.Engine. A box is one of our aliases and the image
// it points at. The image may be the user's own, which we only gave a name to;
// the user's other images and aliases are never listed, and so can never be
// removed through us.
func (e *Engine) ListBoxes(ctx context.Context) ([]api.Box, error) {
	entries, err := e.boxEntries(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]api.Box, len(entries))
	for i, en := range entries {
		out[i] = en.Box
	}
	return out, nil
}

// boxEntry is a box with the full fingerprint of its image: the id is only
// the first 12 characters, and creating a machine needs the whole image.
type boxEntry struct {
	api.Box
	Fingerprint string
	// Props are the properties of the image (what the catalog says it built it from, among them).
	Props map[string]string
}

// boxEntries lists the boxes in the order ListBoxes shows them.
func (e *Engine) boxEntries(ctx context.Context) ([]boxEntry, error) {
	if err := e.requireReady(); err != nil {
		return nil, err
	}
	aliases, err := e.ownedAliases(ctx)
	if err != nil {
		return nil, err
	}
	imgs, err := e.o.Incus.ListImages(ctx)
	if err != nil {
		return nil, wrap(err)
	}
	byFP := map[string]*iapi.Image{}
	for i := range imgs {
		byFP[imgs[i].Fingerprint] = &imgs[i]
	}
	said := e.saidSuggestions()
	out := []boxEntry{}
	for _, a := range aliases {
		img := byFP[a.Target]
		name, version, typ, ok := box.ParseAlias(a.Name)
		if img == nil || !ok {
			continue
		}
		desc := img.Properties["description"]
		if desc == "" {
			desc = a.Description
		}
		b := api.Box{ID: boxID(img.Fingerprint), Name: api.BoxName(name), Version: version, Type: typ,
			Description: desc, SizeBytes: img.Size, AddedAt: img.UploadedAt}
		if d, err := time.Parse("2006-01-02", img.Properties[box.PropEvaluationUntil]); err == nil {
			b.EvaluationUntil = &d
		}
		if n := img.Properties[box.PropCatalog]; n != "" {
			b.Catalog = &api.BoxCatalogRef{Entry: n, RecipeHash: img.Properties[box.PropCatalogRecipe]}
			// What a machine of the box is asked for is the entry's declaration as the daemon has it now (a box's own image says none).
			if en, ok := e.catalogSet().Get(n); ok && en.BoxName() == name {
				b.Parameters, b.Lifecycle = en.DescribeParameters(), en.DescribeLifecycle()
				b.SuggestedPlugins = slices.Clone(en.SuggestedPlugins)
			}
		}
		// What a person said replaces what the entry says (an empty list says "none").
		if list, ok := said[name]; ok {
			b.SuggestedPlugins = slices.Clone(list)
		}
		if len(b.SuggestedPlugins) == 0 {
			b.SuggestedPlugins = nil
		}
		out = append(out, boxEntry{Fingerprint: img.Fingerprint, Box: b, Props: img.Properties})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Version != b.Version {
			return a.Version < b.Version
		}
		return a.Type < b.Type
	})
	return out, nil
}

// saidSuggestions is what people said boxes suggest (state.Store.BoxSuggestions), by box name; empty when it can't be read: a box then
// suggests what its entry says, and nothing is refused over a damaged file.
func (e *Engine) saidSuggestions() map[string][]string {
	if e.o.Store == nil {
		return nil
	}
	m, err := e.o.Store.BoxSuggestions()
	if err != nil {
		e.log.Warn("box suggestions could not be read", "err", err)
		return nil
	}
	return m
}

// SetBoxSuggestedPlugins implements engine.Engine: the suggestions are kept for the name of every box that has this image (a box is named by its
// aliases, and removing by id takes them all), not on the image, which may be the person's own.
func (e *Engine) SetBoxSuggestedPlugins(ctx context.Context, id string, plugins []string) (api.Box, error) {
	entries, err := e.boxEntries(ctx)
	if err != nil {
		return api.Box{}, err
	}
	var names []string
	for _, en := range entries {
		if strings.HasPrefix(en.Fingerprint, id) && !slices.Contains(names, string(en.Name)) {
			names = append(names, string(en.Name))
		}
	}
	if len(names) == 0 {
		return api.Box{}, engine.NotFound("no box with id %q", id)
	}
	if e.o.Store == nil {
		return api.Box{}, engine.Unsupported("this daemon keeps no state, so a box cannot say which plugins it suggests")
	}
	for _, n := range names {
		if err := e.o.Store.SetBoxSuggestions(n, plugins); err != nil {
			return api.Box{}, err
		}
	}
	e.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
	entries, err = e.boxEntries(ctx)
	if err != nil {
		return api.Box{}, err
	}
	for _, en := range entries {
		if strings.HasPrefix(en.Fingerprint, id) {
			return en.Box, nil
		}
	}
	return api.Box{}, engine.NotFound("no box with id %q", id)
}

// forgetSuggestions drops what was said of a box name that has no alias left.
func (e *Engine) forgetSuggestions(ctx context.Context, aliases []string) {
	if e.o.Store == nil {
		return
	}
	left, err := e.ownedAliases(ctx)
	if err != nil {
		return
	}
	for _, a := range aliases {
		name, _, _, ok := box.ParseAlias(a)
		if !ok {
			continue
		}
		gone := true
		for l := range left {
			if n, _, _, ok := box.ParseAlias(l); ok && n == name {
				gone = false
			}
		}
		if gone {
			if err := e.o.Store.ForgetBoxSuggestions(name); err != nil {
				e.log.Warn("box suggestions could not be forgotten", "box", name, "err", err)
			}
		}
	}
}

func (e *Engine) boxExists(ctx context.Context, alias string, t api.MachineType) (*iapi.Image, error) {
	img, err := e.o.Incus.FindImage(ctx, alias, box.ImageType(t))
	if err != nil {
		if incus.IsNotFound(err) {
			return nil, nil
		}
		return nil, wrap(err)
	}
	return img, nil
}

// foreignAliasNote is the description of a box alias on an image that was
// there before the box and isn't ours.
const foreignAliasNote = "wei box; the image was already in Incus and is not owned by wei"

// releaseBox removes a box's alias, and the image behind it only when we made
// it and nothing else names it. The ownership check is made against Incus right
// before the delete: an image the user already had, or one they gave their own
// alias, is never removed.
func (e *Engine) releaseBox(ctx context.Context, alias string) error {
	entries, err := e.o.Incus.ListAliases(ctx)
	if err != nil {
		return wrap(err)
	}
	fp := ""
	for _, a := range entries {
		if a.Name == alias {
			fp = a.Target
		}
	}
	if fp == "" {
		return nil
	}
	if err := e.o.Incus.DeleteAlias(ctx, alias); err != nil && !incus.IsNotFound(err) {
		return wrap(err)
	}
	return e.deleteImageIfOurs(ctx, fp)
}

// deleteImageIfOurs deletes an image only if it carries our marker and has no
// alias left.
func (e *Engine) deleteImageIfOurs(ctx context.Context, fp string) error {
	img, err := e.o.Incus.GetImage(ctx, fp)
	if err != nil {
		if incus.IsNotFound(err) {
			return nil
		}
		return wrap(err)
	}
	if img.Properties[box.PropManaged] != "true" || len(img.Aliases) > 0 {
		return nil
	}
	if err := e.o.Incus.DeleteImage(ctx, fp); err != nil && !incus.IsNotFound(err) {
		return wrap(err)
	}
	return nil
}

// adoptImage gives a box name to an image that is already in Incus, without
// touching the image. When the image isn't ours the alias says so.
func (e *Engine) adoptImage(ctx context.Context, op *operation.Op, img *iapi.Image, alias string, typ api.MachineType) error {
	desc := ""
	if img.Properties[box.PropManaged] != "true" {
		op.Step("", "The image is already in Incus and isn't managed by wei; adding the box name without changing it")
		desc = foreignAliasNote
	} else {
		op.Step("", "The image is already in Incus as another box; adding the name")
	}
	if err := e.o.Incus.CreateAlias(ctx, alias, img.Fingerprint, box.ImageType(typ), desc); err != nil {
		return wrap(err)
	}
	return nil
}

// AddBox implements engine.Engine.
func (e *Engine) AddBox(ctx context.Context, req api.BoxAdd) (api.Operation, error) {
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	name := string(req.Name)
	if err := box.CheckName(name); err != nil {
		return api.Operation{}, engine.Invalid(api.FieldErrors{{Pointer: "/name", Reason: err.Error()}}, "%s", err.Error())
	}
	if err := box.CheckReserved(name); err != nil {
		return api.Operation{}, engine.Invalid(api.FieldErrors{{Pointer: "/name", Reason: err.Error()}}, "%s", err.Error())
	}
	typ := req.Type
	if typ == "" {
		typ = api.MachineContainer
	}
	remote, _, rAlias, isRemote := box.SplitRemote(name)
	switch {
	case isRemote && (req.URL != "" || req.Upload != ""):
		return api.Operation{}, engine.Invalid(nil, "%q names an image on an image server; url and upload can't be combined with it", name)
	case !isRemote && req.URL == "" && req.Upload == "":
		return api.Operation{}, engine.Invalid(nil, "give the box a url or upload, or use an image server name such as images:debian/13")
	case req.URL != "" && req.Upload != "":
		return api.Operation{}, engine.Invalid(nil, "give either url or upload, not both")
	case !isRemote && typ == api.MachineVM:
		return api.Operation{}, engine.Unsupported("virtual machine boxes can only come from an image server or from `package`; Vagrant lxc boxes are containers")
	}
	alias := box.LocalAlias(name, req.Version, typ)
	old, err := e.boxExists(ctx, alias, typ)
	if err != nil {
		return api.Operation{}, err
	}
	if old != nil && !req.Force {
		return api.Operation{}, engine.Conflict("box %q is already added; use force to replace it", name)
	}
	props := box.Props(name, req.Version)
	// The URL may carry credentials or a signed query string. They are used
	// for the download and never written down, so the stored parameters keep
	// only the redacted URL and a box add can't be resumed after a restart.
	stored := req
	if stored.URL != "" {
		stored.URL = box.RedactURL(stored.URL)
	}
	return e.o.Ops.Start(operation.Spec{Action: api.ActionBoxAdd, Params: stored, Run: func(ctx context.Context, op *operation.Op) error {
		progress := func(msg string, pct int) {
			if pct >= 0 {
				op.Progress("", msg, pct)
			}
		}
		if old != nil {
			op.Step("", "Replacing the existing box")
			if err := e.releaseBox(ctx, alias); err != nil {
				return err
			}
		}
		var err error
		if isRemote {
			ref := incus.ImageRef{Server: remote.URL, Protocol: remote.Protocol, Alias: rAlias, Type: box.ImageType(typ)}
			fp, ferr := e.o.Incus.RemoteFingerprint(ctx, ref)
			if ferr != nil {
				return wrap(ferr)
			}
			if have, gerr := e.o.Incus.GetImage(ctx, fp); gerr == nil {
				err = e.adoptImage(ctx, op, have, alias, typ)
			} else if !incus.IsNotFound(gerr) {
				return wrap(gerr)
			} else {
				op.Step("", "Downloading "+name)
				_, err = e.o.Incus.CopyImage(ctx, ref, alias, props, progress)
			}
		} else {
			err = e.addFromFile(ctx, op, req, alias, typ, props, progress)
		}
		if err != nil {
			return wrap(err)
		}
		// Said at the add, kept for the box's name; a box added again (force) with no list keeps the one it had.
		if len(req.SuggestedPlugins) > 0 && e.o.Store != nil {
			if err := e.o.Store.SetBoxSuggestions(name, req.SuggestedPlugins); err != nil {
				return fmt.Errorf("the box is added, but its suggested plugins could not be kept: %w", err)
			}
		}
		e.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
		return nil
	}})
}

// addFromFile fetches or opens the box file and imports it.
func (e *Engine) addFromFile(ctx context.Context, op *operation.Op, req api.BoxAdd, alias string, typ api.MachineType, props map[string]string, progress func(string, int)) error {
	scratch := filepath.Join(e.o.Store.Root(), "tmp")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		return err
	}
	var path string
	switch {
	case req.URL != "":
		op.Step("", "Downloading "+box.RedactURL(req.URL))
		p, _, _, err := box.Fetch(ctx, req.URL, req.ChecksumSHA256, scratch, box.FetchOptions{
			Progress: func(pct int) { progress("Downloading", pct) }, FreeSpace: e.o.FreeSpace})
		if err != nil {
			return err
		}
		path = p
		defer os.Remove(p)
	default:
		f, _, err := e.o.Store.OpenUpload(string(req.Upload))
		if err != nil {
			return fmt.Errorf("upload %s: %w", req.Upload, err)
		}
		path = f.Name()
		f.Close()
		if req.ChecksumSHA256 != "" {
			sum, err := fileSHA256(path)
			if err != nil {
				return err
			}
			if !strings.EqualFold(sum, req.ChecksumSHA256) {
				return fmt.Errorf("checksum mismatch: the upload has SHA-256 %s but %s was expected", sum, req.ChecksumSHA256)
			}
		}
	}

	op.Step("", "Converting the box")
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	if st, err := src.Stat(); err == nil {
		if err := box.CheckSpace(e.o.FreeSpace, scratch, box.SpaceFor(st.Size()), "unpacking the box"); err != nil {
			return err
		}
	}
	out, err := os.CreateTemp(scratch, "box-image-*")
	if err != nil {
		return err
	}
	defer func() { out.Close(); os.Remove(out.Name()) }()
	_, err = box.ConvertLXC(src, out, scratch, box.DefaultLimits)
	var imp *os.File
	switch {
	case err == nil:
		imp = out
	case box.IsUnified(err):
		// Already an Incus image, but still untrusted: it gets the checks a
		// converted box gets, and what is imported is the checked copy.
		if _, err := src.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if _, err := out.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := out.Truncate(0); err != nil {
			return err
		}
		if err := box.SanitizeImage(src, out, box.DefaultLimits); err != nil {
			return err
		}
		imp = out
	default:
		return err
	}
	if _, err := imp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	// An image with the same content may already be there; Incus names images
	// by the hash of the tarball.
	fp, err := fileSHA256(imp.Name())
	if err != nil {
		return err
	}
	if have, gerr := e.o.Incus.GetImage(ctx, fp); gerr == nil {
		return e.adoptImage(ctx, op, have, alias, typ)
	} else if !incus.IsNotFound(gerr) {
		return wrap(gerr)
	}
	op.Step("", "Importing into Incus")
	_, err = e.o.Incus.ImportImage(ctx, incus.ImageImport{Meta: imp, Alias: alias, Properties: props})
	return err
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// RemoveBox implements engine.Engine.
func (e *Engine) RemoveBox(ctx context.Context, id string) (api.Operation, error) {
	if err := e.requireReady(); err != nil {
		return api.Operation{}, err
	}
	aliases, err := e.ownedAliases(ctx)
	if err != nil {
		return api.Operation{}, err
	}
	var names []string
	for name, a := range aliases {
		if boxID(a.Target) == id {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return api.Operation{}, engine.NotFound("no box with id %q", id)
	}
	sort.Strings(names)
	return e.o.Ops.Start(operation.Spec{Action: api.ActionBoxRemove, Params: map[string]string{"id": id}, Run: func(ctx context.Context, op *operation.Op) error {
		op.Step("", "Removing box "+id)
		for _, name := range names {
			if err := e.releaseBox(ctx, name); err != nil {
				return err
			}
		}
		e.forgetSuggestions(ctx, names)
		e.bus.Publish(api.StateEvent{Kind: api.StateKindBoxes})
		return nil
	}})
}
