package airgap

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// The swap replaces the digest of an index with the digest of the image that a bundle has from it.
// It provides the copy of a blueprint that names the images of one architecture by their own digests.
// A registry then holds complete images only, and a pull by the digest in the blueprint finds the image.
// An image that a file outside the blueprints names by digest keeps its index and every platform.

// =============================================================================
// Constants
// =============================================================================

const (
	// platformAnnotation names the platform of the images in a blueprint whose digests the build replaced.
	platformAnnotation = "windsorcli.dev/bundle-platform"
	// originalAnnotation names the digest that a blueprint had before the build replaced its digests.
	originalAnnotation = "windsorcli.dev/bundle-original-digest"
	// maxUnpackedSize is the largest content that the build reads from one chart or blueprint archive.
	maxUnpackedSize = 1 << 30
)

// hexDigest matches the hexadecimal part of a SHA-256 digest.
var hexDigest = regexp.MustCompile(`[0-9a-f]{64}`)

// =============================================================================
// Types
// =============================================================================

// digestSwap records the digests that a build replaces, and the digests that must stay. Each key is the
// hexadecimal part of a digest, but a key of tagged is the place of an image that an entry names with no digest.
type digestSwap struct {
	mu       sync.Mutex
	replaced map[string]string
	found    map[string]bool
	project  map[string]bool
	charts   map[string]bool
	tagged   map[string]bool
}

// sourceOrder is the position of each blueprint in the order of the build, by digest.
type sourceOrder map[string]int

// =============================================================================
// Constructor
// =============================================================================

// newDigestSwap returns a swap that replaces nothing.
func newDigestSwap() *digestSwap {
	return &digestSwap{
		replaced: make(map[string]string), found: make(map[string]bool),
		project: make(map[string]bool), charts: make(map[string]bool), tagged: make(map[string]bool),
	}
}

// =============================================================================
// Private Methods
// =============================================================================

// record adds the replacement of added, when the build gave it another digest.
func (s *digestSwap) record(added Artifact) {
	if added.OriginalDigest == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replaced[hexOf(added.OriginalDigest)] = hexOf(added.Digest)
}

// keeps reports whether the image with the index digest must keep every platform. It is true when the project
// names the digest. It is also true when a chart names the digest and an entry names the image with no digest,
// because the blueprint then sets no other. Every entry of one image gets the same answer.
func (s *digestSwap) keeps(entry inventory.Entry, digest string) bool {
	return s.project[hexOf(digest)] || s.charts[hexOf(digest)] && s.tagged[imagePlace(entry)]
}

// replace returns data with each replaced digest changed, and reports whether data had one.
func (s *digestSwap) replace(data []byte) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	result := hexDigest.ReplaceAllFunc(data, func(match []byte) []byte {
		digest, ok := s.replaced[string(match)]
		if !ok {
			return match
		}
		changed = true
		s.found[string(match)] = true
		return []byte(digest)
	})
	return result, changed
}

// position returns the position of the blueprint with digest. A blueprint that no source names comes last.
func (o sourceOrder) position(digest string) int {
	if position, ok := o[digest]; ok {
		return position
	}
	return len(o)
}

// addProject records each digest that a file of the project names: the files of the context that the bundle has,
// and the files of the project root, which the tree lists.
func (b *Builder) addProject(swap *digestSwap, tree inventory.SourceTree) error {
	for _, entry := range tree.Artifacts {
		if entry.Digest != "" {
			swap.project[hexOf(entry.Digest)] = true
		}
	}
	return b.readContextFiles(func(_ string, data []byte) error {
		addDigests(swap.project, data)
		return nil
	})
}

// checkProject fails when the project names a blueprint by a digest that the build replaced. The project is not
// part of the blueprints in the bundle, so its digest cannot change with them.
func (b *Builder) checkProject(swap *digestSwap, entries []inventory.Entry) error {
	for _, entry := range entries {
		digest := hexOf(entry.Digest)
		if entry.Kind != inventory.KindBlueprint || digest == "" || swap.replaced[digest] == "" {
			continue
		}
		if swap.project[digest] || !swap.found[digest] {
			return werror.New("the project names the blueprint "+entry.Reference+
				" by digest, and a bundle for one architecture changes that digest",
				"Name the blueprint by tag, or use --arch all.", nil)
		}
	}
	return nil
}

// readContextFiles calls visit with the name and the content of each file that a bundle copies from the context.
func (b *Builder) readContextFiles(visit func(name string, data []byte) error) error {
	root, err := b.runtime.ConfigHandler.GetConfigRoot()
	if err != nil {
		return werror.Wrap(err, "failed to find the context")
	}
	names, err := b.contextFiles()
	if err != nil {
		return err
	}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(root, name)) // #nosec G304 -- a fixed name in the context directory
		if err != nil {
			return werror.Wrap(err, "failed to read %s", name)
		}
		if err := visit(name, data); err != nil {
			return err
		}
	}
	return nil
}

// addChartDigests records each digest that a file in chart names. It skips a layer that is not a gzip archive.
func (r *build) addChartDigests(chart Artifact) error {
	data, err := r.layout.readBlob(chart.Digest)
	if err != nil {
		return err
	}
	content, err := parseManifest(data)
	if err != nil {
		return err
	}
	for _, layer := range content.Layers {
		archive, err := r.layout.readBlob(layer.Digest.String())
		if err != nil {
			return err
		}
		if !isGzip(archive) {
			continue
		}
		text, err := unpack(archive)
		if err != nil {
			return werror.Wrap(err, "failed to read the chart %s", chart.Reference)
		}
		addDigests(r.swap.charts, text)
	}
	return nil
}

// addBlueprint copies the blueprint of entry. When the blueprint names a digest that the build replaced, it writes
// a copy with the new digests, and the artifact keeps the digest of the original.
func (r *build) addBlueprint(ctx context.Context, entry inventory.Entry) (Artifact, error) {
	data, err := r.layout.readManifest(ctx, entry.Reference, entry.Version, entry.Digest)
	if err != nil {
		return Artifact{}, err
	}
	original := digestOf(data)
	var manifest v1.Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return Artifact{}, werror.Wrap(err, "failed to read the manifest of %s", entry.Reference)
	}
	contents := make([][]byte, len(manifest.Layers))
	changed := false
	for i, layer := range manifest.Layers {
		if contents[i], err = r.layout.fetch(ctx, entry.Reference, layer.Digest.String()); err != nil {
			return Artifact{}, err
		}
		replaced, found, err := r.swap.repack(contents[i])
		if err != nil {
			return Artifact{}, werror.Wrap(err, "failed to read the content of %s", entry.Reference)
		}
		if found {
			contents[i], changed = replaced, true
		}
	}
	if !changed {
		return r.layout.addReference(ctx, entry.Reference, entry.Version, original)
	}
	return r.layout.addRewritten(ctx, entry, original, manifest, contents)
}

// repack returns a gzip archive with each replaced digest changed, and reports whether it had one. It keeps the
// order and the headers of the files, and writes no time, so the same input always gives the same digest. It fails
// when the files are larger than the archive, as sparse files can be.
func (s *digestSwap) repack(archive []byte) ([]byte, bool, error) {
	if !isGzip(archive) {
		return archive, false, nil
	}
	text, err := unpack(archive)
	if err != nil {
		return nil, false, err
	}
	reader := tar.NewReader(bytes.NewReader(text))
	var output bytes.Buffer
	compressor := gzip.NewWriter(&output)
	writer := tar.NewWriter(compressor)
	changed, left := false, int64(len(text))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, werror.Wrap(err, "the archive is not valid")
		}
		content, err := io.ReadAll(io.LimitReader(reader, left+1))
		if err != nil {
			return nil, false, werror.Wrap(err, "the archive is not valid")
		}
		if left -= int64(len(content)); left < 0 {
			return nil, false, werror.Errorf("the archive has a sparse file, %s", header.Name)
		}
		content, found := s.replace(content)
		changed = changed || found
		header.Size = int64(len(content))
		if err := writer.WriteHeader(header); err != nil {
			return nil, false, werror.Wrap(err, "failed to write %s", header.Name)
		}
		if _, err := writer.Write(content); err != nil {
			return nil, false, werror.Wrap(err, "failed to write %s", header.Name)
		}
	}
	if err := errors.Join(writer.Close(), compressor.Close()); err != nil {
		return nil, false, werror.Wrap(err, "failed to write the archive")
	}
	return output.Bytes(), changed, nil
}

// addRewritten writes the manifest of a blueprint with new layer contents. Its annotations name the platform of the
// images and the digest of the original.
func (l *layout) addRewritten(
	ctx context.Context, entry inventory.Entry, original string, manifest v1.Manifest, contents [][]byte,
) (Artifact, error) {
	if manifest.Config.Digest.Hex == "" {
		return Artifact{}, werror.Errorf("the manifest of %s has no config", entry.Reference)
	}
	if err := l.addBlob(ctx, entry.Reference, manifest.Config.Digest.String()); err != nil {
		return Artifact{}, err
	}
	for i, content := range contents {
		digest := digestOf(content)
		if _, err := l.store.addBytes(ctx, blobPath(digest), content, 0o644); err != nil {
			return Artifact{}, err
		}
		hash, err := v1.NewHash(digest)
		if err != nil {
			return Artifact{}, werror.Wrap(err, "failed to write %s", entry.Reference)
		}
		manifest.Layers[i].Digest, manifest.Layers[i].Size = hash, int64(len(content))
	}
	if manifest.Annotations == nil {
		manifest.Annotations = make(map[string]string)
	}
	manifest.Annotations[platformAnnotation] = "linux/" + l.architecture
	manifest.Annotations[originalAnnotation] = original
	if manifest.MediaType == "" {
		manifest.MediaType = types.OCIManifestSchema1
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return Artifact{}, werror.Wrap(err, "failed to write the manifest of %s", entry.Reference)
	}
	if _, err := l.store.addBytes(ctx, blobPath(digestOf(data)), data, 0o644); err != nil {
		return Artifact{}, err
	}
	added := l.describe(referenceName(entry.Reference, entry.Version), data, manifest.MediaType,
		[]string{digestOf(data)})
	added.OriginalDigest = original
	return added, nil
}

// fetch returns the content of one blob of repository, and does not write it to the layout.
func (l *layout) fetch(ctx context.Context, repository, digest string) ([]byte, error) {
	reader, err := l.remote.blob(ctx, repository, digest)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxUnpackedSize))
	if err != nil {
		return nil, werror.Wrap(err, "failed to read %s@%s", repository, digest)
	}
	if digestOf(data) != digest {
		return nil, werror.Errorf("the content of %s@%s does not match its digest", repository, digest)
	}
	return data, nil
}

// =============================================================================
// Helpers
// =============================================================================

// blueprintOrder returns the position of each source digest in tree, with the sources of a source before it.
func blueprintOrder(tree inventory.SourceTree) sourceOrder {
	order := make(sourceOrder)
	var visit func(sources []inventory.SourceTree)
	visit = func(sources []inventory.SourceTree) {
		for _, source := range sources {
			visit(source.Sources)
			if _, ok := order[source.Entry.Digest]; !ok {
				order[source.Entry.Digest] = len(order)
			}
		}
	}
	visit(tree.Sources)
	return order
}

// imagePlace returns the reference and the version of entry, which entries of one image share.
func imagePlace(entry inventory.Entry) string {
	return entry.Reference + ":" + entry.Version
}

// addDigests records the hexadecimal part of each digest in data.
func addDigests(digests map[string]bool, data []byte) {
	for _, match := range hexDigest.FindAll(data, -1) {
		digests[string(match)] = true
	}
}

// hexOf returns the hexadecimal part of a SHA-256 digest, or an empty string for another value.
func hexOf(digest string) string {
	hash, err := v1.NewHash(digest)
	if err != nil {
		return ""
	}
	return hash.Hex
}

// isGzip reports whether data starts with the two bytes that every gzip file has.
func isGzip(data []byte) bool {
	return bytes.HasPrefix(data, []byte{0x1f, 0x8b})
}

// unpack returns the content of a gzip file, and fails when it is larger than maxUnpackedSize.
func unpack(data []byte) ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, werror.Wrap(err, "the archive is not valid")
	}
	content, err := io.ReadAll(io.LimitReader(reader, maxUnpackedSize+1))
	if err != nil {
		return nil, werror.Wrap(err, "the archive is not valid")
	}
	if len(content) > maxUnpackedSize {
		return nil, werror.Errorf("the archive has more than %d bytes", maxUnpackedSize)
	}
	return content, nil
}
