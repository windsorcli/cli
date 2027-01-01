// The blueprint functions save each blueprint source with the digests that the layout has.
// They provide a copy of a blueprint image in which the digests of the saved artifacts replace the original ones.
// They resolve a source after the sources that it names by digest, because those digests can also change.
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
	"slices"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Constants
// =============================================================================

// gzipMagic is the first bytes of each gzip archive.
var gzipMagic = []byte{0x1f, 0x8b}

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

// blueprintSource is a blueprint as its registry has it.
type blueprintSource struct {
	entry      inventory.Entry
	descriptor *remote.Descriptor
	layers     []blueprintLayer
}

// blueprintLayer is one layer. archive is the layer as its registry has it, and content is the tar archive
// in it. They are the same bytes for a plain tar layer, which is not compressed.
type blueprintLayer struct {
	archive    []byte
	content    []byte
	compressed bool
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

// blueprints returns each blueprint in trees one time, with the new digests. It resolves a blueprint after each
// blueprint that it names by digest. That order comes from the content and not from trees, so the sources can
// form a loop of tags. A loop of digests is not possible.
func (s *save) blueprints(ctx context.Context, trees []inventory.SourceTree) ([]item, error) {
	sources, err := s.readBlueprints(ctx, trees, make(map[string]bool))
	if err != nil {
		return nil, err
	}
	var items []item
	started := make(map[*blueprintSource]bool)
	var resolve func(source *blueprintSource) error
	resolve = func(source *blueprintSource) error {
		if started[source] {
			return nil
		}
		started[source] = true
		for _, other := range sources {
			if source.names(other.descriptor.Digest) {
				if err := resolve(other); err != nil {
					return err
				}
			}
		}
		resolved, err := s.blueprint(ctx, source)
		if err != nil {
			return werror.Wrap(err, "failed to read the blueprint %s", source.entry.Upstream())
		}
		s.record(resolved.Artifact)
		items = append(items, resolved)
		return nil
	}
	for _, source := range sources {
		if err := resolve(source); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// readBlueprints downloads each blueprint in trees one time. seen has the blueprints that it started.
// The digest of a tree entry is the digest that the inventory comes from.
func (s *save) readBlueprints(
	ctx context.Context, trees []inventory.SourceTree, seen map[string]bool,
) ([]*blueprintSource, error) {
	var sources []*blueprintSource
	for _, tree := range trees {
		key := tree.Entry.Upstream() + " " + tree.Entry.Digest
		if seen[key] {
			continue
		}
		seen[key] = true
		nested, err := s.readBlueprints(ctx, tree.Sources, seen)
		if err != nil {
			return nil, err
		}
		source, err := s.readBlueprint(ctx, tree.Entry)
		if err != nil {
			return nil, werror.Wrap(err, "failed to read the blueprint %s", tree.Entry.Upstream())
		}
		sources = append(append(sources, nested...), source)
	}
	return sources, nil
}

// readBlueprint downloads the manifest and the layers of the blueprint of entry.
func (s *save) readBlueprint(ctx context.Context, entry inventory.Entry) (*blueprintSource, error) {
	descriptor, err := s.get(ctx, entry)
	if err != nil {
		return nil, err
	}
	if descriptor.MediaType.IsIndex() {
		return nil, werror.Errorf("a blueprint must be one image, and this is an index")
	}
	image, err := descriptor.Image()
	if err != nil {
		return nil, err
	}
	layers, err := image.Layers()
	if err != nil {
		return nil, err
	}
	source := &blueprintSource{entry: entry, descriptor: descriptor}
	for _, layer := range layers {
		read, err := s.readLayer(ctx, layer)
		if err != nil {
			return nil, err
		}
		source.layers = append(source.layers, read)
	}
	return source, nil
}

// readLayer downloads layer, which must be a gzip archive or a plain tar archive. The normal pull accepts both.
func (s *save) readLayer(ctx context.Context, layer v1.Layer) (blueprintLayer, error) {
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
		return blueprintLayer{}, err
	}
	if !bytes.HasPrefix(archive, gzipMagic) && checkTar(archive) == nil {
		return blueprintLayer{archive: archive, content: archive}, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return blueprintLayer{}, werror.Wrap(err, "a layer is not a gzip archive")
	}
	content, err := io.ReadAll(reader)
	if err != nil {
		return blueprintLayer{}, werror.Wrap(err, "a layer is not a complete gzip archive")
	}
	return blueprintLayer{archive: archive, content: content, compressed: true}, nil
}

// blueprint returns the blueprint at source with the new digests.
// It returns an error when the digest of the blueprint changes and a project file names that digest.
func (s *save) blueprint(ctx context.Context, source *blueprintSource) (item, error) {
	saved, open, err := s.rewrite(ctx, source)
	if err != nil {
		return item{}, err
	}
	resolved := newItem(source.entry, source.descriptor.Digest, saved, open)
	if resolved.OriginalDigest != "" && s.inProject(source.descriptor.Digest.Hex) {
		return item{}, werror.New(
			"The project names the blueprint "+source.entry.Reference+" by digest, and that digest changes in the bundle.",
			"Remove that source from the project files if another blueprint names it, or name it by its tag.",
			nil,
		)
	}
	return resolved, nil
}

// rewrite returns the descriptor and the content of the image at source with the new digests in its layers.
// It returns the image itself when the layers name no digest that changed.
func (s *save) rewrite(
	ctx context.Context, source *blueprintSource,
) (v1.Descriptor, func() (any, error), error) {
	image, err := source.descriptor.Image()
	if err != nil {
		return v1.Descriptor{}, nil, err
	}
	original, err := image.Manifest()
	if err != nil {
		return v1.Descriptor{}, nil, err
	}
	manifest := original.DeepCopy()
	rewritten := &blueprintImage{layers: make(map[v1.Hash]v1.Layer)}
	changed := false
	for i, layer := range source.layers {
		archive, found, err := s.rewriteLayer(layer)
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
		return source.descriptor.Descriptor, func() (any, error) { return source.descriptor.Image() }, nil
	}
	rewritten.mediaType = source.descriptor.MediaType
	if rewritten.config, err = s.readConfig(ctx, source.descriptor); err != nil {
		return v1.Descriptor{}, nil, err
	}
	if rewritten.manifest, err = json.Marshal(manifest); err != nil {
		return v1.Descriptor{}, nil, werror.Wrap(err, "failed to write the manifest")
	}
	digest, size, err := v1.SHA256(bytes.NewReader(rewritten.manifest))
	if err != nil {
		return v1.Descriptor{}, nil, err
	}
	saved := v1.Descriptor{MediaType: source.descriptor.MediaType, Size: size, Digest: digest}
	return saved, func() (any, error) { return partial.CompressedToImage(rewritten) }, nil
}

// rewriteLayer returns layer with the new digests, and reports whether it changed one. It keeps the
// compression of the layer, so the media type stays correct. The new text has the length of the old text, so
// the archive needs no new headers. A gzip archive holds no time of its own, so the same input gives the same
// digest.
func (s *save) rewriteLayer(layer blueprintLayer) ([]byte, bool, error) {
	content := layer.content
	found := false
	for old, digest := range s.replaced {
		if bytes.Contains(content, []byte(old)) {
			content = bytes.ReplaceAll(content, []byte(old), []byte(digest))
			found = true
		}
	}
	if !found {
		return layer.archive, false, nil
	}
	if err := checkTar(content); err != nil {
		return nil, false, err
	}
	if !layer.compressed {
		return content, true, nil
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

// names reports whether a layer of the blueprint has digest.
func (b *blueprintSource) names(digest v1.Hash) bool {
	return slices.ContainsFunc(b.layers, func(layer blueprintLayer) bool {
		return bytes.Contains(layer.content, []byte(digest.Hex))
	})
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
