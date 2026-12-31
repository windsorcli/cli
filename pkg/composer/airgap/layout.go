// The LayoutWriter saves the images of a context in an OCI image layout.
// It provides one image for one CPU type from each multi-platform image, so the digest of that image changes.
// It returns the original digest and the new digest of each image.
// It resolves every image before it writes a file, so most errors come before the long download.

package airgap

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"golang.org/x/sync/errgroup"
)

// =============================================================================
// Constants
// =============================================================================

// refNameAnnotation holds the name of an artifact in the index.json of the layout.
const refNameAnnotation = "org.opencontainers.image.ref.name"

// maxParallel is the largest number of artifacts that the writer reads at the same time.
const maxParallel = 8

// maxAttempts is large because a public registry can stop a large download several times.
const maxAttempts = 10

// defaultRetryDelay is the wait after the first failed download. Each later wait is longer by this time.
const defaultRetryDelay = 200 * time.Millisecond

// =============================================================================
// Types
// =============================================================================

// LayoutWriter saves images that it reads with its registry client.
type LayoutWriter struct {
	// RetryDelay is the wait after the first failed download.
	RetryDelay time.Duration

	registry Registry
}

// LayoutRequest names the artifacts to save, the directory of the layout, and the CPU type, such as amd64.
type LayoutRequest struct {
	Inventory    *inventory.Result
	Directory    string
	Architecture string
}

// Artifact is one saved artifact. Entry names it as the context does, and Digest is its digest in the layout.
// OriginalDigest is its digest in the original registry. It is empty when the two digests are the same.
type Artifact struct {
	Entry          inventory.Entry
	Digest         string
	OriginalDigest string
}

// item is an artifact with the descriptor of its saved manifest. open returns its image.
// Each download needs a new image, because an image keeps a config that is not complete.
type item struct {
	Artifact
	descriptor v1.Descriptor
	open       func() (v1.Image, error)
}

// save holds the state of one Save call. cancel stops the downloads of the call.
type save struct {
	cancel       context.CancelCauseFunc
	retryDelay   time.Duration
	registry     Registry
	architecture string
}

// =============================================================================
// Interfaces
// =============================================================================

// Registry reads the manifest of an artifact from its registry.
type Registry interface {
	ReadReference(ref string) (name.Reference, error)
	Get(ctx context.Context, ref name.Reference) (*remote.Descriptor, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewLayoutWriter returns a LayoutWriter that reads with registry. It panics if registry is nil.
// Give it a client with no mirrors, because a mirror can hold other content under the same tag.
func NewLayoutWriter(registry Registry) *LayoutWriter {
	if registry == nil {
		panic("registry is required")
	}
	return &LayoutWriter{RetryDelay: defaultRetryDelay, registry: registry}
}

// =============================================================================
// Public Methods
// =============================================================================

// Save writes the images of the request, and returns them in the order of the inventory.
// It does not save the blueprints and the charts. A blueprint can name the original digest of an image.
// The directory must be missing or empty, and Save removes it after an error.
func (w *LayoutWriter) Save(ctx context.Context, request LayoutRequest) ([]Artifact, error) {
	if request.Architecture == "" {
		return nil, werror.Errorf("the CPU type is not set")
	}
	if err := checkEmpty(request.Directory); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	run := &save{
		cancel:       cancel,
		retryDelay:   w.RetryDelay,
		registry:     w.registry,
		architecture: request.Architecture,
	}
	items, err := run.images(ctx, request.Inventory.Inventory.Artifacts)
	if err != nil {
		return nil, err
	}
	if err := run.write(ctx, request.Directory, items); err != nil {
		return nil, errors.Join(err, os.RemoveAll(request.Directory))
	}
	artifacts := make([]Artifact, 0, len(items))
	for _, item := range items {
		artifacts = append(artifacts, item.Artifact)
	}
	return artifacts, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// images resolves each image in entries, in the order of entries.
func (s *save) images(ctx context.Context, entries []inventory.Entry) ([]item, error) {
	var items []item
	for _, entry := range entries {
		if entry.Kind == inventory.KindImage {
			items = append(items, item{Artifact: Artifact{Entry: entry}})
		}
	}
	err := s.parallel(ctx, len(items), func(i int) error {
		resolved, err := s.image(ctx, items[i].Entry)
		if err != nil {
			return werror.Wrap(err, "failed to read the image %s", items[i].Entry.Upstream())
		}
		items[i] = resolved
		return nil
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

// image returns the image of entry for the CPU type of s. For an index, that is one image of the index.
func (s *save) image(ctx context.Context, entry inventory.Entry) (item, error) {
	descriptor, err := s.get(ctx, entry)
	if err != nil {
		return item{}, err
	}
	if !descriptor.MediaType.IsIndex() {
		if err := s.checkArchitecture(ctx, descriptor); err != nil {
			return item{}, err
		}
		return newItem(entry, descriptor.Digest, descriptor.Descriptor, descriptor.Image), nil
	}
	index, err := descriptor.ImageIndex()
	if err != nil {
		return item{}, err
	}
	child, err := s.selectImage(index)
	if err != nil {
		return item{}, err
	}
	return newItem(entry, descriptor.Digest, child, func() (v1.Image, error) { return index.Image(child.Digest) }), nil
}

// get reads the manifest of entry, by digest when the entry has one and by tag when it does not.
func (s *save) get(ctx context.Context, entry inventory.Entry) (*remote.Descriptor, error) {
	location := entry.Reference + ":" + entry.Version
	if entry.Digest != "" {
		location = entry.Reference + "@" + entry.Digest
	}
	ref, err := s.registry.ReadReference(location)
	if err != nil {
		return nil, err
	}
	return s.registry.Get(ctx, ref)
}

// selectImage returns the descriptor of the first image of index for Linux on the CPU type of s.
func (s *save) selectImage(index v1.ImageIndex) (v1.Descriptor, error) {
	manifest, err := index.IndexManifest()
	if err != nil {
		return v1.Descriptor{}, err
	}
	want := v1.Platform{OS: "linux", Architecture: s.architecture}
	for _, child := range manifest.Manifests {
		if child.MediaType.IsImage() && child.Platform != nil && child.Platform.Satisfies(want) {
			return child, nil
		}
	}
	return v1.Descriptor{}, s.noImageError()
}

// checkArchitecture returns an error when the config of the image at descriptor names another platform.
// It accepts an artifact whose config is not an image config.
func (s *save) checkArchitecture(ctx context.Context, descriptor *remote.Descriptor) error {
	image, err := descriptor.Image()
	if err != nil {
		return err
	}
	manifest, err := image.Manifest()
	if err != nil {
		return err
	}
	if !manifest.Config.MediaType.IsConfig() {
		return nil
	}
	var config *v1.ConfigFile
	err = s.download(ctx, func() error {
		image, err := descriptor.Image()
		if err != nil {
			return err
		}
		config, err = image.ConfigFile()
		return err
	})
	if err != nil {
		return err
	}
	if config.Architecture != "" && config.Architecture != s.architecture || config.OS != "" && config.OS != "linux" {
		return s.noImageError()
	}
	return nil
}

// noImageError returns the error for an artifact with no image for the CPU type of s.
func (s *save) noImageError() error {
	return werror.Errorf("the registry has no image for linux/%s", s.architecture)
}

// write writes the content of items to a layout in directory, and then their names to index.json.
// It writes the content of each digest once.
func (s *save) write(ctx context.Context, directory string, items []item) error {
	path, err := layout.Write(directory, empty.Index)
	if err != nil {
		return werror.Wrap(err, "failed to create the OCI layout %s", directory)
	}
	unique := make(map[string]bool)
	var contents []item
	for _, item := range items {
		if !unique[item.Digest] {
			unique[item.Digest] = true
			contents = append(contents, item)
		}
	}
	err = s.parallel(ctx, len(contents), func(i int) error {
		err := s.download(ctx, func() error {
			image, err := contents[i].open()
			if err != nil {
				return err
			}
			return path.WriteImage(image)
		})
		return werror.Wrap(err, "failed to save the image %s", contents[i].Entry.Upstream())
	})
	if err != nil {
		return err
	}
	return writeNames(path, items)
}

// parallel calls work with each number below count, with at most maxParallel calls at the same time.
// The first error stops the other calls, and parallel returns that error.
// ctx must be the context of the Save call, because the downloads of a resolved artifact use it later.
func (s *save) parallel(ctx context.Context, count int, work func(i int) error) error {
	var group errgroup.Group
	group.SetLimit(maxParallel)
	for i := range count {
		group.Go(func() error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			err := work(i)
			if err != nil {
				s.cancel(err)
			}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return context.Cause(ctx)
	}
	return nil
}

// download calls read until it passes, at most maxAttempts times, and waits longer after each error.
// It does not try again after a file error, because the layout package then accepts an incomplete manifest.
// It also does not try again after an answer of the registry that is not temporary, such as 404.
func (s *save) download(ctx context.Context, read func() error) error {
	for attempt := 1; ; attempt++ {
		err := read()
		var fileErr *fs.PathError
		var registryErr *transport.Error
		if err == nil || attempt == maxAttempts || errors.As(err, &fileErr) ||
			errors.As(err, &registryErr) && !registryErr.Temporary() {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * s.retryDelay):
		}
	}
}

// =============================================================================
// Helpers
// =============================================================================

// checkEmpty returns an error when directory exists and is not an empty directory.
func checkEmpty(directory string) error {
	files, err := os.ReadDir(directory)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return werror.Wrap(err, "failed to read the directory %s", directory)
	}
	if len(files) > 0 {
		return werror.New("The directory "+directory+" is not empty.", "Use a new directory, or remove this one.", nil)
	}
	return nil
}

// newItem returns the item of entry. original is its digest in the registry, and saved describes its manifest
// in the layout.
func newItem(entry inventory.Entry, original v1.Hash, saved v1.Descriptor, open func() (v1.Image, error)) item {
	artifact := Artifact{Entry: entry, Digest: saved.Digest.String()}
	if saved.Digest != original {
		artifact.OriginalDigest = original.String()
	}
	return item{Artifact: artifact, descriptor: saved, open: open}
}

// writeNames adds the descriptor of each item to index.json, with the name of the artifact.
// The name is reference:tag, or reference@digest for an artifact with no tag.
func writeNames(path layout.Path, items []item) error {
	added := make(map[string]bool)
	for _, item := range items {
		refName := item.Entry.Reference + ":" + item.Entry.Version
		if item.Entry.Version == "" {
			refName = item.Entry.Reference + "@" + item.Digest
		}
		key := refName + " " + item.Digest
		if added[key] {
			continue
		}
		added[key] = true
		descriptor := v1.Descriptor{
			MediaType:   item.descriptor.MediaType,
			Size:        item.descriptor.Size,
			Digest:      item.descriptor.Digest,
			Platform:    item.descriptor.Platform,
			Annotations: map[string]string{refNameAnnotation: refName},
		}
		if err := path.AppendDescriptor(descriptor); err != nil {
			return werror.Wrap(err, "failed to write index.json")
		}
	}
	return nil
}
