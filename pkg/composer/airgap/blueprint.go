// The blueprint functions save each blueprint source with the digests that the layout has.
// They provide a copy of a blueprint image in which the digests of the saved artifacts replace the original ones.
// They start with the sources that no other source needs, because a source can name another source by digest.
// They keep the config, the annotations, and the media types of the original image.

package airgap

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Types
// =============================================================================

// blueprintImage is a blueprint image with new layers and the original config.
type blueprintImage struct {
	mediaType types.MediaType
	manifest  []byte
	config    []byte
	layers    map[v1.Hash]v1.Layer
}

// =============================================================================
// Public Methods
// =============================================================================

// MediaType returns the media type of the manifest.
func (b *blueprintImage) MediaType() (types.MediaType, error) {
	return b.mediaType, nil
}

// RawManifest returns the manifest, which names the new layers.
func (b *blueprintImage) RawManifest() ([]byte, error) {
	return b.manifest, nil
}

// RawConfigFile returns the config of the original image.
func (b *blueprintImage) RawConfigFile() ([]byte, error) {
	return b.config, nil
}

// LayerByDigest returns the layer with digest.
func (b *blueprintImage) LayerByDigest(digest v1.Hash) (partial.CompressedLayer, error) {
	layer, ok := b.layers[digest]
	if !ok {
		return nil, werror.Errorf("the blueprint has no layer %s", digest)
	}
	return layer, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// blueprints resolves each blueprint in trees one time, the sources of a source before that source.
// The digest of a tree entry is the digest that the inventory comes from. seen has the blueprints that it
// started, so it skips a source that names a parent.
func (s *save) blueprints(
	ctx context.Context, trees []inventory.SourceTree, seen map[string]bool,
) ([]item, error) {
	var items []item
	for _, tree := range trees {
		key := tree.Entry.Upstream() + " " + tree.Entry.Digest
		if seen[key] {
			continue
		}
		seen[key] = true
		descriptor, err := s.get(ctx, tree.Entry)
		if err != nil {
			return nil, werror.Wrap(err, "failed to read the blueprint %s", tree.Entry.Upstream())
		}
		s.parents[descriptor.Digest.Hex] = tree.Entry.Upstream()
		nested, err := s.blueprints(ctx, tree.Sources, seen)
		if err != nil {
			return nil, err
		}
		items = append(items, nested...)
		delete(s.parents, descriptor.Digest.Hex)
		resolved, err := s.blueprint(ctx, tree.Entry, descriptor)
		if err != nil {
			return nil, werror.Wrap(err, "failed to read the blueprint %s", tree.Entry.Upstream())
		}
		s.record(resolved.Artifact)
		items = append(items, resolved)
	}
	return items, nil
}

// blueprint returns the blueprint of entry, which is at descriptor, with the new digests.
// It returns an error when the digest of the blueprint changes and a project file names that digest.
func (s *save) blueprint(ctx context.Context, entry inventory.Entry, descriptor *remote.Descriptor) (item, error) {
	if descriptor.MediaType.IsIndex() {
		return item{}, werror.Errorf("a blueprint must be one image, and this is an index")
	}
	saved, open, err := s.rewrite(ctx, descriptor)
	if err != nil {
		return item{}, err
	}
	resolved := newItem(entry, descriptor.Digest, saved, open)
	if resolved.OriginalDigest != "" && s.inProject(descriptor.Digest.Hex) {
		return item{}, werror.New(
			"The project names the blueprint "+entry.Reference+" by digest, and that digest changes in the bundle.",
			"Remove that source from the project files if another blueprint names it, or name it by its tag.",
			nil,
		)
	}
	return resolved, nil
}

// rewrite returns the descriptor and the content of the image at source with the new digests in its layers.
// It returns the image itself when the layers name no digest that changed.
func (s *save) rewrite(
	ctx context.Context, source *remote.Descriptor,
) (v1.Descriptor, func() (any, error), error) {
	image, err := source.Image()
	if err != nil {
		return v1.Descriptor{}, nil, err
	}
	original, err := image.Manifest()
	if err != nil {
		return v1.Descriptor{}, nil, err
	}
	layers, err := image.Layers()
	if err != nil {
		return v1.Descriptor{}, nil, err
	}
	manifest := original.DeepCopy()
	rewritten := &blueprintImage{layers: make(map[v1.Hash]v1.Layer)}
	changed := false
	for i, layer := range layers {
		archive, found, err := s.rewriteLayer(ctx, layer)
		if err != nil {
			return v1.Descriptor{}, nil, err
		}
		changed = changed || found
		descriptor := &manifest.Layers[i]
		copied := static.NewLayer(archive, descriptor.MediaType)
		if descriptor.Digest, err = copied.Digest(); err != nil {
			return v1.Descriptor{}, nil, err
		}
		descriptor.Size = int64(len(archive))
		rewritten.layers[descriptor.Digest] = copied
	}
	if !changed {
		return source.Descriptor, func() (any, error) { return source.Image() }, nil
	}
	rewritten.mediaType = source.MediaType
	if rewritten.config, err = s.readConfig(ctx, source); err != nil {
		return v1.Descriptor{}, nil, err
	}
	if rewritten.manifest, err = json.Marshal(manifest); err != nil {
		return v1.Descriptor{}, nil, werror.Wrap(err, "failed to write the manifest")
	}
	digest, size, err := v1.SHA256(bytes.NewReader(rewritten.manifest))
	if err != nil {
		return v1.Descriptor{}, nil, err
	}
	saved := v1.Descriptor{MediaType: source.MediaType, Size: size, Digest: digest}
	return saved, func() (any, error) { return partial.CompressedToImage(rewritten) }, nil
}

// rewriteLayer returns the gzip archive of layer with the new digests, and reports whether it changed one.
// The new text has the length of the old text, so the archive needs no new headers. The archive holds no time
// of its own, so the same input gives the same digest. It returns an error when layer names a parent by digest,
// because the new digest of the parent is not known yet.
func (s *save) rewriteLayer(ctx context.Context, layer v1.Layer) ([]byte, bool, error) {
	var archive []byte
	err := s.download(ctx, func() error {
		compressed, err := layer.Compressed()
		if err != nil {
			return err
		}
		defer compressed.Close()
		archive, err = io.ReadAll(compressed)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	reader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, false, werror.Wrap(err, "a layer is not a gzip archive")
	}
	content, err := io.ReadAll(reader)
	if err != nil {
		return nil, false, werror.Wrap(err, "a layer is not a complete gzip archive")
	}
	for digest, parent := range s.parents {
		if bytes.Contains(content, []byte(digest)) {
			return nil, false, werror.Errorf("the sources form a loop, and this blueprint names %s by digest", parent)
		}
	}
	found := false
	for old, digest := range s.replaced {
		if bytes.Contains(content, []byte(old)) {
			content = bytes.ReplaceAll(content, []byte(old), []byte(digest))
			found = true
		}
	}
	if !found {
		return archive, false, nil
	}
	if err := checkTar(content); err != nil {
		return nil, false, err
	}
	var output bytes.Buffer
	writer := gzip.NewWriter(&output)
	if _, err := writer.Write(content); err != nil {
		return nil, false, werror.Wrap(err, "failed to compress a layer")
	}
	if err := writer.Close(); err != nil {
		return nil, false, werror.Wrap(err, "failed to compress a layer")
	}
	return output.Bytes(), true, nil
}

// =============================================================================
// Helpers
// =============================================================================

// checkTar returns an error when a header of the tar archive is not valid.
// A file name with a replaced digest has this result, because the header has a checksum.
func checkTar(content []byte) error {
	reader := tar.NewReader(bytes.NewReader(content))
	for {
		if _, err := reader.Next(); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return werror.Wrap(err, "a layer is not a valid tar archive with the new digests")
		}
	}
}
