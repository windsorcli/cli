package airgap

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/windsorcli/cli/internal/werror"
)

// The layout writes images, charts, and blueprints to oci/ as an OCI image layout.
// It provides every manifest with its original bytes, so that a copy keeps the digest of its source.
// An image index becomes the image of one architecture, or stays complete with every platform.

// =============================================================================
// Constants
// =============================================================================

// layoutDir is the directory of the OCI image layout in a bundle.
const layoutDir = "oci"

// layoutIndex and layoutVersion are the paths in a bundle of the two files that every OCI image layout has.
const (
	layoutIndex   = layoutDir + "/index.json"
	layoutVersion = layoutDir + "/oci-layout"
)

// refNameAnnotation holds the name of an artifact in the index of the layout.
const refNameAnnotation = "org.opencontainers.image.ref.name"

// =============================================================================
// Types
// =============================================================================

// layout adds artifacts to the store and collects their descriptors for index.json. The indexes map has the content
// of each index that addImage replaced with one of its images, by digest.
type layout struct {
	store        *store
	remote       *remoteSource
	architecture string
	mu           sync.Mutex
	descriptors  map[string]v1.Descriptor
	indexes      map[string][]byte
}

// manifestContent has the fields that an index, an image, and an OCI artifact use to name other content.
type manifestContent struct {
	MediaType types.MediaType `json:"mediaType"`
	Manifests []v1.Descriptor `json:"manifests"`
	Config    *v1.Descriptor  `json:"config"`
	Layers    []v1.Descriptor `json:"layers"`
}

// =============================================================================
// Constructor
// =============================================================================

// newLayout returns a layout whose images are for Linux on architecture, or for every platform when architecture
// is AllArchitectures.
func newLayout(files *store, source *remoteSource, architecture string) *layout {
	return &layout{
		store: files, remote: source, architecture: architecture,
		descriptors: make(map[string]v1.Descriptor), indexes: make(map[string][]byte),
	}
}

// =============================================================================
// Private Methods
// =============================================================================

// addReference copies repository from its registry, by digest when digest is set and by tag otherwise.
// It copies every platform of an index.
func (l *layout) addReference(ctx context.Context, repository, tag, digest string) (Artifact, error) {
	data, err := l.readManifest(ctx, repository, tag, digest)
	if err != nil {
		return Artifact{}, err
	}
	return l.addManifest(ctx, repository, tag, data)
}

// addImage copies the image of repository for the architecture. An index gives one of its images, and the artifact
// keeps the digest of the index. It copies the complete index when keep returns true for its digest.
func (l *layout) addImage(
	ctx context.Context, repository, tag, digest string, keep func(digest string) bool,
) (Artifact, error) {
	data, err := l.readManifest(ctx, repository, tag, digest)
	if err != nil {
		return Artifact{}, err
	}
	original := digestOf(data)
	content, err := parseManifest(data)
	if err != nil {
		return Artifact{}, werror.Wrap(err, "failed to read the manifest of %s", repository)
	}
	if l.architecture == AllArchitectures || content.MediaType.IsIndex() && keep(original) {
		return l.addManifest(ctx, repository, tag, data)
	}
	index := data
	for content.MediaType.IsIndex() {
		child, err := l.selectChild(repository, content.Manifests)
		if err != nil {
			return Artifact{}, err
		}
		if data, err = l.readManifest(ctx, repository, "", child); err != nil {
			return Artifact{}, err
		}
		if content, err = parseManifest(data); err != nil {
			return Artifact{}, werror.Wrap(err, "failed to read the manifest of %s@%s", repository, child)
		}
	}
	added, err := l.addManifest(ctx, repository, tag, data)
	if err != nil {
		return Artifact{}, err
	}
	if added.Digest != original {
		added.OriginalDigest = original
		l.mu.Lock()
		l.indexes[original] = index
		l.mu.Unlock()
	}
	return added, l.checkPlatform(repository, added)
}

// addManifest writes the manifest data of repository with its content, and returns the artifact for it.
func (l *layout) addManifest(ctx context.Context, repository, tag string, data []byte) (Artifact, error) {
	content, err := parseManifest(data)
	if err != nil {
		return Artifact{}, werror.Wrap(err, "failed to read the manifest of %s", repository)
	}
	manifests, err := l.addContent(ctx, repository, data, content)
	if err != nil {
		return Artifact{}, err
	}
	return l.describe(referenceName(repository, tag), data, content.MediaType, manifests), nil
}

// checkPlatform fails when the image added is not for Linux on the architecture. It accepts an image whose config
// names no platform.
func (l *layout) checkPlatform(repository string, added Artifact) error {
	data, err := l.readBlob(added.Digest)
	if err != nil {
		return err
	}
	content, err := parseManifest(data)
	if err != nil {
		return err
	}
	if kind := content.Config.MediaType; kind != types.OCIConfigJSON && kind != types.DockerConfigJSON {
		return nil
	}
	if data, err = l.readBlob(content.Config.Digest.String()); err != nil {
		return err
	}
	var platform v1.Platform
	if err := json.Unmarshal(data, &platform); err != nil {
		return werror.Wrap(err, "failed to read the config of %s", repository)
	}
	if platform.OS != "" && platform.OS != "linux" ||
		platform.Architecture != "" && platform.Architecture != l.architecture {
		return l.platformError(repository)
	}
	return nil
}

// platformError returns the error for an image that does not have the architecture.
func (l *layout) platformError(repository string) error {
	return werror.New(repository+" has no image for linux/"+l.architecture,
		"Use --arch to choose an architecture that the image has.", nil)
}

// readBlob returns the content of a blob that the layout holds.
func (l *layout) readBlob(digest string) ([]byte, error) {
	name := filepath.Join(l.store.root, filepath.FromSlash(blobPath(digest)))
	data, err := os.ReadFile(name) // #nosec G304 -- a blob whose digest the store checked
	if err != nil {
		return nil, werror.Wrap(err, "failed to read %s", name)
	}
	return data, nil
}

// describe adds a descriptor for the manifest data under name and returns the artifact for it.
func (l *layout) describe(name string, data []byte, mediaType types.MediaType, manifests []string) Artifact {
	digest := digestOf(data)
	hash, _ := v1.NewHash(digest)
	l.mu.Lock()
	l.descriptors[name+"@"+digest] = v1.Descriptor{
		MediaType: mediaType, Size: int64(len(data)), Digest: hash,
		Annotations: map[string]string{refNameAnnotation: name},
	}
	l.mu.Unlock()
	return Artifact{Digest: digest, MediaType: string(mediaType), Manifests: manifests}
}

// addContent writes a manifest and the content that it names, and returns the digests of the image manifests.
// It writes the manifest last, so that a manifest in the layout always has its content. It skips a layer that its
// license does not let a registry distribute, which some Windows images have.
func (l *layout) addContent(
	ctx context.Context, repository string, data []byte, content manifestContent,
) ([]string, error) {
	var manifests []string
	if content.MediaType.IsIndex() {
		for _, child := range content.Manifests {
			nested, err := l.addChild(ctx, repository, child.Digest.String())
			if err != nil {
				return nil, err
			}
			manifests = append(manifests, nested...)
		}
	} else {
		for _, blob := range content.blobs() {
			if err := l.addBlob(ctx, repository, blob.Digest.String()); err != nil {
				return nil, err
			}
		}
		manifests = []string{digestOf(data)}
	}
	_, err := l.store.addBytes(ctx, blobPath(digestOf(data)), data, 0o644)
	return manifests, err
}

// addChild copies the manifest that an index names by digest.
func (l *layout) addChild(ctx context.Context, repository, digest string) ([]string, error) {
	data, err := l.readManifest(ctx, repository, "", digest)
	if err != nil {
		return nil, err
	}
	content, err := parseManifest(data)
	if err != nil {
		return nil, werror.Wrap(err, "failed to read the manifest of %s@%s", repository, digest)
	}
	return l.addContent(ctx, repository, data, content)
}

// addBlob copies one blob of repository.
func (l *layout) addBlob(ctx context.Context, repository, digest string) error {
	_, err := l.store.add(ctx, source{path: blobPath(digest), digest: digest, mode: 0o644,
		open: func(ctx context.Context) (io.ReadCloser, error) { return l.remote.blob(ctx, repository, digest) }})
	return err
}

// readManifest returns the manifest with digest from the layout when it is there. Otherwise it asks the registry.
func (l *layout) readManifest(ctx context.Context, repository, tag, digest string) ([]byte, error) {
	if digest == "" {
		return l.remote.manifest(ctx, repository+":"+tag)
	}
	if _, err := v1.NewHash(digest); err != nil {
		return nil, werror.Wrap(err, "%s has an invalid digest", repository)
	}
	local := filepath.Join(l.store.root, filepath.FromSlash(blobPath(digest)))
	data, err := os.ReadFile(local) // #nosec G304 -- NewHash permits only hexadecimal digits in the name
	if err == nil && digestOf(data) == digest {
		return data, nil
	}
	return l.remote.manifest(ctx, repository+"@"+digest)
}

// selectChild returns the digest of the entry of an index for Linux on the architecture. It prefers the entry whose
// CPU variant every machine of the architecture has, and uses an entry with no platform when no other matches.
func (l *layout) selectChild(repository string, children []v1.Descriptor) (string, error) {
	var matching, unnamed []string
	for _, child := range children {
		platform := child.Platform
		switch {
		case platform == nil:
			unnamed = append(unnamed, child.Digest.String())
		case platform.OS != "linux" || platform.Architecture != l.architecture:
		case platform.Variant == "" || platform.Variant == "v8":
			return child.Digest.String(), nil
		default:
			matching = append(matching, child.Digest.String())
		}
	}
	if candidates := append(matching, unnamed...); len(candidates) > 0 {
		return candidates[0], nil
	}
	return "", l.platformError(repository)
}

// blobs returns the config and the layers of an image that a registry can hold.
func (c manifestContent) blobs() []v1.Descriptor {
	blobs := []v1.Descriptor{*c.Config}
	for _, layer := range c.Layers {
		if layer.MediaType.IsDistributable() {
			blobs = append(blobs, layer)
		}
	}
	return blobs
}

// platforms returns the platforms of the images for bundle.json, such as linux/amd64, or AllArchitectures.
func (l *layout) platforms() []string {
	if l.architecture == AllArchitectures {
		return []string{AllArchitectures}
	}
	return []string{"linux/" + l.architecture}
}

// writeIndex writes index.json and oci-layout.
func (l *layout) writeIndex(ctx context.Context) error {
	keys := make([]string, 0, len(l.descriptors))
	for key := range l.descriptors {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	index := v1.IndexManifest{SchemaVersion: 2, MediaType: types.OCIImageIndex, Manifests: []v1.Descriptor{}}
	for _, key := range keys {
		index.Manifests = append(index.Manifests, l.descriptors[key])
	}
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return werror.Wrap(err, "failed to encode index.json")
	}
	if _, err := l.store.addBytes(ctx, layoutIndex, append(data, '\n'), 0o644); err != nil {
		return err
	}
	_, err = l.store.addBytes(ctx, layoutVersion, []byte(`{"imageLayoutVersion":"1.0.0"}`+"\n"), 0o644)
	return err
}

// =============================================================================
// Helpers
// =============================================================================

// parseManifest reads the fields of a manifest and sets the media type of a manifest that does not name it.
func parseManifest(data []byte) (manifestContent, error) {
	var content manifestContent
	if err := json.Unmarshal(data, &content); err != nil {
		return content, werror.Wrap(safeCause(err), "the manifest is not valid JSON")
	}
	if content.MediaType == "" {
		content.MediaType = types.OCIManifestSchema1
		if content.Config == nil {
			content.MediaType = types.OCIImageIndex
		}
	}
	switch {
	case content.MediaType.IsIndex() && content.Manifests != nil:
		return content, nil
	case content.MediaType.IsImage() && content.Config != nil:
		return content, nil
	}
	return content, werror.Errorf("the manifest type %s is not supported", printable(string(content.MediaType)))
}

// referenceName returns repository with tag, or repository alone when tag is empty.
func referenceName(repository, tag string) string {
	if tag == "" {
		return repository
	}
	return repository + ":" + tag
}

// blobPath returns the path in the bundle of the blob with digest.
func blobPath(digest string) string {
	return layoutDir + "/blobs/" + strings.Replace(digest, ":", "/", 1)
}
