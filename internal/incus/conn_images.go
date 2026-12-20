package incus

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	client "github.com/lxc/incus/v7/client"
	"github.com/lxc/incus/v7/shared/api"
)

// ListImages implements API.
func (c *Conn) ListImages(ctx context.Context) (out []api.Image, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		out, err = s.GetImages()
		return err
	})
	return out, err
}

// FindImage implements API.
func (c *Conn) FindImage(ctx context.Context, alias, imageType string) (img *api.Image, err error) {
	err = c.call(func(s client.InstanceServer) error {
		a, _, err := s.GetImageAliasType(imageType, alias)
		if err != nil {
			return err
		}
		img, _, err = s.GetImage(a.Target)
		return err
	})
	return img, err
}

// GetImage implements API.
func (c *Conn) GetImage(ctx context.Context, fingerprint string) (img *api.Image, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		img, _, err = s.GetImage(fingerprint)
		return err
	})
	return img, err
}

// RemoteFingerprint implements API.
func (c *Conn) RemoteFingerprint(ctx context.Context, ref ImageRef) (fp string, err error) {
	err = c.call(func(client.InstanceServer) error {
		src, err := client.ConnectSimpleStreams(ref.Server, nil)
		if err != nil {
			return fmt.Errorf("connect to %s: %w", ref.Server, err)
		}
		defer src.Disconnect()
		a, _, err := src.GetImageAliasType(ref.Type, ref.Alias)
		if err != nil {
			return fmt.Errorf("find image %q on %s: %w", ref.Alias, ref.Server, err)
		}
		fp = a.Target
		return nil
	})
	return fp, err
}

// ListAliases implements API.
func (c *Conn) ListAliases(ctx context.Context) (out []api.ImageAliasesEntry, err error) {
	err = c.call(func(s client.InstanceServer) (err error) {
		out, err = s.GetImageAliases()
		return err
	})
	return out, err
}

// CreateAlias implements API.
func (c *Conn) CreateAlias(ctx context.Context, alias, fingerprint, imageType, description string) error {
	return c.call(func(s client.InstanceServer) error {
		return s.CreateImageAlias(api.ImageAliasesPost{ImageAliasesEntry: api.ImageAliasesEntry{
			Name: alias, Target: fingerprint, Type: imageType, Description: description}})
	})
}

// DeleteAlias implements API.
func (c *Conn) DeleteAlias(ctx context.Context, alias string) error {
	return c.call(func(s client.InstanceServer) error { return s.DeleteImageAlias(alias) })
}

// CopyImage implements API.
func (c *Conn) CopyImage(ctx context.Context, ref ImageRef, alias string, props map[string]string, progress func(string, int)) (fp string, err error) {
	err = c.call(func(s client.InstanceServer) error {
		src, err := client.ConnectSimpleStreams(ref.Server, nil)
		if err != nil {
			return fmt.Errorf("connect to %s: %w", ref.Server, err)
		}
		defer src.Disconnect()
		a, _, err := src.GetImageAliasType(ref.Type, ref.Alias)
		if err != nil {
			return fmt.Errorf("find image %q on %s: %w", ref.Alias, ref.Server, err)
		}
		img, _, err := src.GetImage(a.Target)
		if err != nil {
			return err
		}
		if have, _, err := s.GetImage(img.Fingerprint); err == nil && have != nil {
			// The user's own image, or an earlier box's: never rewrite its
			// properties, only give it our alias.
			fp = img.Fingerprint
			return s.CreateImageAlias(api.ImageAliasesPost{ImageAliasesEntry: api.ImageAliasesEntry{Name: alias, Target: fp, Type: ref.Type}})
		}
		op, err := s.CopyImage(src, *img, &client.ImageCopyArgs{Aliases: []api.ImageAlias{{Name: alias}}, Type: ref.Type})
		if err != nil {
			return err
		}
		stop := remoteProgress(s, op, progress)
		err = waitRemote(ctx, op)
		stop()
		if err != nil {
			if ctx.Err() != nil || !incusLacksImage(err) {
				return err
			}
			return c.copyImageByAlias(ctx, s, ref, alias, props, progress, &fp, img.Fingerprint, err)
		}
		fp = img.Fingerprint
		return mergeProps(s, fp, props)
	})
	return fp, err
}

// copyImageByAlias is CopyImage's second try, for an image that Incus's own
// copy of the image server's list doesn't have yet: the fingerprint we read
// from a fresh list is unknown to it, so it is asked by name, and takes what its
// list has under that name. The fingerprint it really downloaded is the one
// reported, and the one the alias points to.
func (c *Conn) copyImageByAlias(ctx context.Context, s client.InstanceServer, ref ImageRef, alias string, props map[string]string, progress func(string, int), fp *string, wanted string, first error) error {
	slog.Warn("Incus does not know the newest image yet, asking for it by name", "server", ref.Server, "alias", ref.Alias, "fingerprint", wanted)
	if progress != nil {
		progress("download (Incus's image list is older, asking by name)", 0)
	}
	// Images that are already there keep their properties.
	before, _ := s.GetImageFingerprints()
	post := api.ImagesPost{Source: &api.ImagesPostSource{
		ImageSource: api.ImageSource{Server: ref.Server, Protocol: "simplestreams", Alias: ref.Alias, ImageType: ref.Type},
		Mode:        "pull", Type: "image",
	}}
	post.Aliases = []api.ImageAlias{{Name: alias}}
	op, err := s.CreateImage(post, nil)
	if err != nil {
		return err
	}
	stop := remoteProgress(s, ownTarget{op}, progress)
	err = wait(ctx, op)
	stop()
	if err != nil {
		if incusLacksImage(err) {
			return StaleImageList(ref, first)
		}
		return err
	}
	got, _ := op.Get().Metadata["fingerprint"].(string)
	if got == "" {
		return fmt.Errorf("the Incus server didn't report the fingerprint of the image it downloaded")
	}
	*fp = got
	if slices.Contains(before, got) {
		return nil
	}
	return mergeProps(s, got, props)
}

// mergeProps adds properties to an image, keeping the ones it has.
func mergeProps(s client.InstanceServer, fp string, props map[string]string) error {
	img, etag, err := s.GetImage(fp)
	if err != nil {
		return err
	}
	put := img.Writable()
	merged := map[string]string{}
	for k, v := range put.Properties {
		merged[k] = v
	}
	for k, v := range props {
		merged[k] = v
	}
	put.Properties = merged
	return s.UpdateImage(fp, put, etag)
}

// ImportImage implements API.
func (c *Conn) ImportImage(ctx context.Context, imp ImageImport) (fp string, err error) {
	err = c.call(func(s client.InstanceServer) error {
		post := api.ImagesPost{ImagePut: api.ImagePut{Properties: imp.Properties}}
		op, err := s.CreateImage(post, &client.ImageCreateArgs{MetaFile: imp.Meta, MetaName: "box.tar.gz", Type: "container"})
		if err != nil {
			return err
		}
		if err := wait(ctx, op); err != nil {
			return err
		}
		fp, _ = op.Get().Metadata["fingerprint"].(string)
		if fp == "" {
			return fmt.Errorf("the Incus server didn't report the new image's fingerprint")
		}
		return s.CreateImageAlias(api.ImageAliasesPost{ImageAliasesEntry: api.ImageAliasesEntry{Name: imp.Alias, Target: fp}})
	})
	return fp, err
}

// PublishInstance implements API.
func (c *Conn) PublishInstance(ctx context.Context, name, alias string, props map[string]string, opts ...PublishOption) (fp string, err error) {
	o := ResolvePublishOptions(opts)
	fp, err = c.publish(ctx, name, alias, props, o.Compression)
	if err != nil && o.IfUnsupported != "" && o.IfUnsupported != o.Compression && compressionUnsupported(err) {
		// Nothing was made (the server refuses before it starts, and a failed publish leaves no image behind).
		slog.Info("the Incus server can't make the image compression asked for (no program for it?); using another", "asked", o.Compression, "using", o.IfUnsupported, "error", err.Error())
		return c.publish(ctx, name, alias, props, o.IfUnsupported)
	}
	return fp, err
}

// compressionUnsupported is the server saying that it can't make the compression it was asked for: Incus 7.7 without the zstd
// program answers `Compression algorithm "zstd" isn't supported on this system` (and `isn't currently supported` for a name it does
// not know). There is no API extension to ask first: the extension `image_compression_algorithm` only says the field is accepted.
func compressionUnsupported(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "Compression algorithm") && strings.Contains(msg, "supported")
}

func (c *Conn) publish(ctx context.Context, name, alias string, props map[string]string, compression string) (fp string, err error) {
	err = c.call(func(s client.InstanceServer) error {
		post := api.ImagesPost{
			ImagePut:             api.ImagePut{Properties: props},
			Source:               &api.ImagesPostSource{Type: "instance", Name: name},
			CompressionAlgorithm: compression,
		}
		op, err := s.CreateImage(post, nil)
		if err != nil {
			return err
		}
		if err := wait(ctx, op); err != nil {
			return err
		}
		fp, _ = op.Get().Metadata["fingerprint"].(string)
		if fp == "" {
			return fmt.Errorf("the Incus server didn't report the new image's fingerprint")
		}
		return s.CreateImageAlias(api.ImageAliasesPost{ImageAliasesEntry: api.ImageAliasesEntry{Name: alias, Target: fp}})
	})
	return fp, err
}

// DeleteImage implements API.
func (c *Conn) DeleteImage(ctx context.Context, fingerprint string) error {
	return c.call(func(s client.InstanceServer) error {
		op, err := s.DeleteImage(fingerprint)
		if err != nil {
			return err
		}
		return wait(ctx, op)
	})
}
