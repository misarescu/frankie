package registry

import (
	"context"
	"encoding/json"
	"fmt"
)

// descriptor is the part of a manifest's reference to a blob or another
// manifest the copy needs.
type descriptor struct {
	Digest string `json:"digest"`
}

// manifestBody is what a manifest, or an index, references.
type manifestBody struct {
	MediaType string       `json:"mediaType"`
	Config    *descriptor  `json:"config"`
	Layers    []descriptor `json:"layers"`
	Manifests []descriptor `json:"manifests"`
}

// copyImage copies the manifest m (and everything it references) of src into
// dst under its own digest, so the target's digest is the source's. Blobs and
// manifests dst has already are skipped.
func (c *client) copyImage(ctx context.Context, src, dst repoRef, m manifest) error {
	have, err := c.headManifest(ctx, dst, m.Digest, dst.push())
	if err != nil {
		return err
	}
	if have == m.Digest {
		return nil
	}
	var body manifestBody
	if err := json.Unmarshal(m.Bytes, &body); err != nil {
		return fmt.Errorf("manifest %s of %s: %w", m.Digest, src, err)
	}
	for _, child := range body.Manifests {
		cm, err := c.getManifest(ctx, src, child.Digest)
		if err != nil {
			return err
		}
		if err := c.copyImage(ctx, src, dst, cm); err != nil {
			return err
		}
	}
	blobs := body.Layers
	if body.Config != nil {
		blobs = append([]descriptor{*body.Config}, blobs...)
	}
	for _, b := range blobs {
		if err := c.copyOneBlob(ctx, src, dst, b.Digest); err != nil {
			return err
		}
	}
	return c.putManifest(ctx, dst, m.Digest, m)
}

func (c *client) copyOneBlob(ctx context.Context, src, dst repoRef, digest string) error {
	ok, err := c.hasBlob(ctx, dst, digest)
	if err != nil || ok {
		return err
	}
	return c.copyBlob(ctx, src, dst, digest)
}
