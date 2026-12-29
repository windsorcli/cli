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
// It provides every manifest with its original bytes, so that each artifact keeps its upstream digest.
// An index keeps the entries of all platforms, and the layout has the content of one platform only.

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

// layout adds artifacts to the store and collects their descriptors for index.json.
type layout struct {
	store        *store
	remote       *remoteSource
	architecture string
	mu           sync.Mutex
	descriptors  map[string]v1.Descriptor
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

// newLayout returns a layout that holds the content for Linux on architecture.
func newLayout(files *store, source *remoteSource, architecture string) *layout {
	return &layout{
		store: files, remote: source, architecture: architecture, descriptors: make(map[string]v1.Descriptor),
	}
}

// =============================================================================
// Private Methods
// =============================================================================

// addReference copies repository from its registry, by digest when digest is set and by tag otherwise.
// The returned Artifact has the digest, the media type, and the manifests that the layout holds.
func (l *layout) addReference(ctx context.Context, repository, tag, digest string) (Artifact, error) {
	data, err := l.readManifest(ctx, repository, tag, digest)
	if err != nil {
		return Artifact{}, err
	}
	content, err := parseManifest(data)
	if err != nil {
		return Artifact{}, werror.Wrap(err, "failed to read the manifest of %s", repository)
	}
	manifests, err := l.addContent(ctx, repository, data, content)
	if err != nil {
		return Artifact{}, err
	}
	name := repository
	if tag != "" {
		name += ":" + tag
	}
	return l.describe(name, data, content.MediaType, manifests), nil
}

// checkPlatform fails when added is one image that is not for Linux on the architecture. It accepts an index,
// because addReference selects its images, and an image whose config names no platform.
func (l *layout) checkPlatform(repository string, added Artifact) error {
	if types.MediaType(added.MediaType).IsIndex() {
		return nil
	}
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
		return werror.Errorf("%s has no image for linux/%s", repository, l.architecture)
	}
	return nil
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
// It writes the manifest last, so that a manifest in the layout always has its content.
func (l *layout) addContent(
	ctx context.Context, repository string, data []byte, content manifestContent,
) ([]string, error) {
	var manifests []string
	if content.MediaType.IsIndex() {
		children, err := l.selectChildren(repository, content.Manifests)
		if err != nil {
			return nil, err
		}
		for _, child := range children {
			nested, err := l.addChild(ctx, repository, child.Digest.String())
			if err != nil {
				return nil, err
			}
			manifests = append(manifests, nested...)
		}
	} else {
		for _, blob := range append([]v1.Descriptor{*content.Config}, content.Layers...) {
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

// selectChildren returns the entries of an index for Linux on the architecture, and the entries with no platform.
func (l *layout) selectChildren(repository string, children []v1.Descriptor) ([]v1.Descriptor, error) {
	var selected []v1.Descriptor
	for _, child := range children {
		platform := child.Platform
		if platform == nil || platform.OS == "linux" && platform.Architecture == l.architecture {
			selected = append(selected, child)
		}
	}
	if len(selected) == 0 {
		return nil, werror.Errorf("%s has no image for linux/%s", repository, l.architecture)
	}
	return selected, nil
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

// blobPath returns the path in the bundle of the blob with digest.
func blobPath(digest string) string {
	return layoutDir + "/blobs/" + strings.Replace(digest, ":", "/", 1)
}
