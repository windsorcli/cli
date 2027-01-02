// The LayoutWriter saves the images, the blueprints, and the charts of a context in an OCI image layout.
// It provides one image for one CPU type from each multi-platform image, so the digest of that image changes.
// It writes the new digests into the saved blueprints, because a blueprint can name an image by digest.
// It resolves every artifact before it writes a file, so most errors come before the long download.

package airgap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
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

// digestLength is the number of characters of a SHA-256 digest in hexadecimal.
const digestLength = 64

// windowsCannotResolve is the Windows error ERROR_CANT_RESOLVE_FILENAME, which a loop of symlinks gives.
const windowsCannotResolve syscall.Errno = 1921

// defaultRetryDelay is the wait after the first failed download. Each later wait is longer by this time.
const defaultRetryDelay = 200 * time.Millisecond

// =============================================================================
// Types
// =============================================================================

// LayoutWriter saves artifacts that it reads with its registry client.
type LayoutWriter struct {
	// RetryDelay is the wait after the first failed download.
	RetryDelay time.Duration

	registry Registry
}

// LayoutRequest names the artifacts to save, the directory of the layout, and the CPU type.
// The CPU type is a name such as amd64, or ArchitectureAll to keep each image as its registry has it.
// ProjectPaths are the files and the directories of the project that can name an artifact by digest.
// The writer cannot change a digest in those files.
type LayoutRequest struct {
	Inventory    *inventory.Result
	Directory    string
	Architecture string
	ProjectPaths []string
}

// Artifact is one saved artifact. Entry names it as the context does, and Digest is its digest in the layout.
// OriginalDigest is its digest in the original registry. It is empty when the two digests are the same.
// Chart is <name>:<version> of a chart. PinnedBy names the charts that pin an image whose index the layout
// keeps, and ExtraSize is the number of bytes that the other CPU types of that image add.
type Artifact struct {
	Entry          inventory.Entry
	Digest         string
	OriginalDigest string
	Chart          string
	PinnedBy       []string
	ExtraSize      int64
}

// Note returns the line for the user about an image whose index the layout keeps because charts pin it.
// It returns an empty string for each other artifact.
func (a Artifact) Note() string {
	if len(a.PinnedBy) == 0 {
		return ""
	}
	return fmt.Sprintf("The image %s keeps each CPU type, because a chart pins its digest: %s. "+
		"The other CPU types add %.1f MB.", a.Entry.Upstream(), strings.Join(a.PinnedBy, ", "), float64(a.ExtraSize)/1e6)
}

// item is an artifact with the descriptor of its saved manifest. open returns its content, which is a v1.Image
// or a v1.ImageIndex. Each download needs a new content, because an image keeps a config that is not complete.
// listed has each manifest that the index of an image lists.
type item struct {
	Artifact
	listed     []string
	descriptor v1.Descriptor
	open       func() (any, error)
}

// save holds the state of one Save call. replaced maps each digest that changed to its new one, as hex text.
// project has the digests of the project files, pins the charts that name each digest, refs the images that
// charts name with a tag and a digest, and overridden the images that a blueprint names by digest.
type save struct {
	cancel       context.CancelCauseFunc
	retryDelay   time.Duration
	registry     Registry
	repositories *inventory.RegistryDigests
	architecture string
	project      *hexRuns
	pins         map[string][]string
	refs         []chartRef
	overridden   map[string]bool
	replaced     map[string]string
}

// hexRuns collects each run of lowercase hexadecimal characters that can hold a SHA-256 digest.
// It is an io.Writer, so a file goes in as a stream, and a run can cross the edge of two writes.
// run is the run that the last write did not end.
type hexRuns struct {
	found map[string]bool
	run   []byte
}

// =============================================================================
// Interfaces
// =============================================================================

// Registry reads the manifest of an artifact from its registry.
type Registry interface {
	ReadReference(ref string) (name.Reference, error)
	Get(ctx context.Context, ref name.Reference) (*remote.Descriptor, error)
	Transport() (http.RoundTripper, error)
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

// Save writes the images, blueprints, and charts of the request, and returns them in that order.
// The directory must be missing or empty, and Save removes it after an error. It keeps the complete index of an
// image that a project file names by digest, or that a chart pins and no blueprint names by digest.
// It fails when a project file names a blueprint by a digest that changes.
func (w *LayoutWriter) Save(ctx context.Context, request LayoutRequest) ([]Artifact, error) {
	if request.Architecture == "" {
		return nil, werror.Errorf("the CPU type is not set")
	}
	if err := checkEmpty(request.Directory); err != nil {
		return nil, err
	}
	directory, err := filepath.Abs(request.Directory)
	if err != nil {
		return nil, werror.Wrap(err, "failed to find the directory %s", request.Directory)
	}
	project, err := readProject(request)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	transport, err := w.registry.Transport()
	if err != nil {
		return nil, err
	}
	repositories := inventory.NewRegistryDigests(nil)
	repositories.UseTransport(transport)
	run := &save{
		repositories: repositories,
		pins:         make(map[string][]string),
		cancel:       cancel,
		retryDelay:   w.RetryDelay,
		registry:     w.registry,
		architecture: request.Architecture,
		project:      project,
		replaced:     make(map[string]string),
	}
	charts, err := run.charts(ctx, request.Inventory.Inventory.Artifacts)
	if err != nil {
		return nil, err
	}
	items, err := run.images(ctx, request.Inventory.Inventory.Artifacts)
	if err != nil {
		return nil, err
	}
	blueprints, err := run.blueprints(ctx, request.Inventory.Tree.Sources)
	if err != nil {
		return nil, err
	}
	items = append(items, blueprints...)
	items = append(items, charts...)
	if err := run.write(ctx, directory, items); err != nil {
		return nil, errors.Join(err, os.RemoveAll(directory))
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

// images resolves each image in entries, in the order of entries, and records each digest that changes.
func (s *save) images(ctx context.Context, entries []inventory.Entry) ([]item, error) {
	var items []item
	s.overridden = make(map[string]bool)
	for _, entry := range entries {
		if entry.Kind == inventory.KindImage && entry.Digest != "" {
			s.overridden[entry.Reference+":"+entry.Version] = true
		}
	}
	for _, entry := range entries {
		if entry.Kind == inventory.KindImage {
			items = append(items, item{Artifact: Artifact{Entry: entry}})
		}
	}
	if err := s.resolveImages(ctx, items); err != nil {
		return nil, err
	}
	pinned := s.otherPins(items)
	if err := s.resolveImages(ctx, pinned); err != nil {
		return nil, err
	}
	items = append(items, pinned...)
	for _, item := range items {
		s.record(item.Artifact)
	}
	return items, nil
}

// resolveImages replaces each item with the image that its registry has for the entry of the item.
func (s *save) resolveImages(ctx context.Context, items []item) error {
	return s.parallel(ctx, len(items), func(i int) error {
		resolved, err := s.image(ctx, items[i].Entry)
		if err != nil {
			return werror.Wrap(err, "failed to read the image %s", items[i].Entry.Upstream())
		}
		items[i] = resolved
		return nil
	})
}

// image returns the image of entry for the CPU type of s. For an index, that is one image of the index.
// It keeps the index when a project file names its digest, when a chart pins it, and for ArchitectureAll. A blueprint
// that names the image by digest overrides one chart, so with two charts the index stays. ArchitectureAll accepts an
// image for only some CPU types, because its publisher can have no other.
func (s *save) image(ctx context.Context, entry inventory.Entry) (item, error) {
	descriptor, err := s.get(ctx, entry)
	if err != nil {
		return item{}, err
	}
	all := s.architecture == ArchitectureAll
	if !descriptor.MediaType.IsIndex() {
		if !all {
			if err := s.checkArchitecture(ctx, descriptor); err != nil {
				return item{}, err
			}
		}
		return newItem(
			entry,
			descriptor.Digest,
			descriptor.Descriptor,
			func() (any, error) { return descriptor.Image() },
		), nil
	}
	index, err := descriptor.ImageIndex()
	if err != nil {
		return item{}, err
	}
	manifest, err := index.IndexManifest()
	if err != nil {
		return item{}, err
	}
	var listed []string
	for _, child := range manifest.Manifests {
		listed = append(listed, child.Digest.String())
	}
	whole := newItem(entry, descriptor.Digest, descriptor.Descriptor, func() (any, error) { return index, nil })
	whole.listed = listed
	if all {
		return whole, nil
	}
	child, err := s.selectImage(index)
	if err != nil {
		return item{}, err
	}
	if s.inProject(descriptor.Digest.Hex) {
		return whole, nil
	}
	charts := s.pinned(descriptor.Digest.Hex)
	if len(charts) > 1 || len(charts) == 1 && !s.overridden[entry.Reference+":"+entry.Version] {
		whole.PinnedBy = charts
		if whole.ExtraSize, err = extraSize(index, child.Digest); err != nil {
			return item{}, err
		}
		return whole, nil
	}
	one := newItem(entry, descriptor.Digest, child, func() (any, error) { return index.Image(child.Digest) })
	one.listed = listed
	return one, nil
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
	data, err := s.readConfig(ctx, descriptor)
	if err != nil {
		return err
	}
	config, err := v1.ParseConfigFile(bytes.NewReader(data))
	if err != nil {
		return werror.Wrap(err, "the config of the image is not valid")
	}
	if config.Architecture != "" && config.Architecture != s.architecture || config.OS != "" && config.OS != "linux" {
		return s.noImageError()
	}
	return nil
}

// readConfig returns the config of the image at descriptor.
func (s *save) readConfig(ctx context.Context, descriptor *remote.Descriptor) ([]byte, error) {
	var config []byte
	err := s.download(ctx, func() error {
		image, err := descriptor.Image()
		if err != nil {
			return err
		}
		config, err = image.RawConfigFile()
		return err
	})
	return config, err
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
		err := s.download(ctx, func() error { return writeContent(path, contents[i]) })
		return werror.Wrap(err, "failed to save the %s %s", contents[i].Entry.Kind, contents[i].Entry.Upstream())
	})
	if err != nil {
		return err
	}
	if err := writeNames(path, items); err != nil {
		return err
	}
	return setBlobModes(directory, os.Chmod)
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
		var permanentErr *inventory.PermanentError
		if err == nil || attempt == maxAttempts || errors.As(err, &fileErr) || errors.As(err, &permanentErr) ||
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

// record keeps the new digest of an artifact whose digest changed.
func (s *save) record(artifact Artifact) {
	if artifact.OriginalDigest != "" {
		s.replaced[hexOf(artifact.OriginalDigest)] = hexOf(artifact.Digest)
	}
}

// inProject reports whether a project file has the hexadecimal digest hex.
func (s *save) inProject(hex string) bool {
	for run := range s.project.found {
		if strings.Contains(run, hex) {
			return true
		}
	}
	return false
}

// Write reads the characters of data. It returns no error.
func (h *hexRuns) Write(data []byte) (int, error) {
	for _, char := range data {
		if char >= '0' && char <= '9' || char >= 'a' && char <= 'f' {
			h.run = append(h.run, char)
		} else {
			h.end()
		}
	}
	return len(data), nil
}

// readFile reads the file at path as a stream and ends its last run.
func (h *hexRuns) readFile(path string) error {
	file, err := os.Open(path) // #nosec G304 G122 -- a file of the project of the user
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.Copy(h, file)
	h.end()
	return err
}

// end closes the current run, and keeps it when it is long enough for a digest.
// Call it after the last write of a text, so that two texts do not make one run.
func (h *hexRuns) end() {
	if len(h.run) >= digestLength {
		h.found[string(h.run)] = true
	}
	h.run = h.run[:0]
}

// =============================================================================
// Helpers
// =============================================================================

// checkEmpty returns an error when directory exists and is not an empty directory.
// It also refuses a symlink to a missing directory, because nothing can create a directory through it.
func checkEmpty(directory string) error {
	files, err := os.ReadDir(directory)
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Lstat(directory); err == nil {
			return werror.New(
				directory+" is a link to a directory that does not exist.", "Create that directory, or remove the link.", nil)
		}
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

// readProject returns the digests in each project file and each digest that an artifact tag of the project has.
// It skips a path that does not exist, and each directory whose name starts with a dot, which holds state.
// It follows each symlink and reads each directory one time, so a loop of directories stops.
// It skips a symlink that resolves to nothing, and an earlier bundle, which lists digests that are not pins.
func readProject(request LayoutRequest) (*hexRuns, error) {
	digests := &hexRuns{found: make(map[string]bool)}
	for _, entry := range request.Inventory.Tree.Artifacts {
		_, _ = digests.Write([]byte(entry.Digest))
		digests.end()
	}
	paths := slices.Clone(request.ProjectPaths)
	seen := make(map[string]bool)
	for i := 0; i < len(paths); i++ {
		if _, err := os.Stat(paths[i]); resolvesToNothing(err) {
			continue
		}
		root, err := filepath.EvalSymlinks(paths[i])
		if seen[root] {
			continue
		}
		if err != nil {
			return nil, werror.Wrap(err, "failed to find the project files in %s", paths[i])
		}
		seen[root] = true
		err = filepath.WalkDir(root, func(path string, file fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if file.IsDir() && skipsDirectory(path, root, i < len(request.ProjectPaths)) {
				return fs.SkipDir
			}
			info, err := os.Stat(path)
			if resolvesToNothing(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if info.IsDir() && !file.IsDir() && !strings.HasPrefix(file.Name(), ".") {
				paths = append(paths, path)
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			return digests.readFile(path)
		})
		if err != nil {
			return nil, werror.Wrap(err, "failed to read the project files in %s", root)
		}
	}
	return digests, nil
}

// skipsDirectory reports whether readProject leaves out the directory at path, in a walk that starts at root.
// It always reads a root that the request names, even one that holds a copy of a contents file.
func skipsDirectory(path, root string, named bool) bool {
	if path == root {
		return !named && isBundle(path)
	}
	return strings.HasPrefix(filepath.Base(path), ".") || isBundle(path)
}

// isBundle reports whether directory holds a bundle, or an OCI layout that a stopped build left.
func isBundle(directory string) bool {
	for _, name := range []string{contentsFile, "oci-layout"} {
		if _, err := os.Stat(filepath.Join(directory, name)); err == nil {
			return true
		}
	}
	return false
}

// resolvesToNothing reports whether err says that a path leads to no file. The path does not exist, its
// symlinks form a loop, or it goes through a file. A missing permission and other errors are real failures.
func resolvesToNothing(err error) bool {
	var errno syscall.Errno
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) ||
		runtime.GOOS == "windows" && errors.As(err, &errno) && errno == windowsCannotResolve
}

// extraSize returns the bytes that index holds beyond the image with the digest selected. A blob that the
// selected image also has counts one time, so it is not extra.
func extraSize(index v1.ImageIndex, selected v1.Hash) (int64, error) {
	manifest, err := index.IndexManifest()
	if err != nil {
		return 0, err
	}
	kept, err := index.Image(selected)
	if err != nil {
		return 0, err
	}
	base, err := kept.Manifest()
	if err != nil {
		return 0, err
	}
	seen := map[v1.Hash]bool{selected: true, base.Config.Digest: true}
	for _, layer := range base.Layers {
		seen[layer.Digest] = true
	}
	var total int64
	add := func(descriptor v1.Descriptor) {
		if !seen[descriptor.Digest] {
			seen[descriptor.Digest] = true
			total += descriptor.Size
		}
	}
	for _, child := range manifest.Manifests {
		add(child)
		if child.Digest == selected || !child.MediaType.IsImage() {
			continue
		}
		image, err := index.Image(child.Digest)
		if err != nil {
			return 0, err
		}
		other, err := image.Manifest()
		if err != nil {
			return 0, err
		}
		add(other.Config)
		for _, layer := range other.Layers {
			add(layer)
		}
	}
	return total, nil
}

// newItem returns the item of entry. original is its digest in the registry, and saved describes its manifest
// in the layout.
func newItem(entry inventory.Entry, original v1.Hash, saved v1.Descriptor, open func() (any, error)) item {
	artifact := Artifact{Entry: entry, Digest: saved.Digest.String()}
	if saved.Digest != original {
		artifact.OriginalDigest = original.String()
	}
	return item{Artifact: artifact, descriptor: saved, open: open}
}

// writeContent writes the image or the index of item to path. It does not download a layer that path has.
func writeContent(path layout.Path, item item) error {
	content, err := item.open()
	if err != nil {
		return err
	}
	switch content := content.(type) {
	case v1.ImageIndex:
		if err := writePlainBlobs(path, content); err != nil {
			return err
		}
		return path.WriteIndex(content)
	case v1.Image:
		return path.WriteImage(content)
	default:
		return werror.Errorf("the content type %T is not supported", content)
	}
}

// writePlainBlobs writes each child of index that is not an image or an index, and of each child index.
// WriteIndex of the layout package writes such a child in place with no size. A broken download thus leaves
// a file that the next attempt accepts. A child that is here already is complete, and WriteIndex keeps it.
func writePlainBlobs(path layout.Path, index v1.ImageIndex) error {
	manifest, err := index.IndexManifest()
	if err != nil {
		return err
	}
	for _, child := range manifest.Manifests {
		switch {
		case child.MediaType.IsImage():
		case child.MediaType.IsIndex():
			nested, err := index.ImageIndex(child.Digest)
			if err != nil {
				return err
			}
			if err := writePlainBlobs(path, nested); err != nil {
				return err
			}
		default:
			if err := writePlainBlob(path, index, child.Digest); err != nil {
				return err
			}
		}
	}
	return nil
}

// writePlainBlob downloads the blob with digest to a temporary file, and renames it after the download
// passes the digest check. Other downloads write to the same directory, so the file appears complete or not at all.
// A failed rename is not an error when the file is there, because Windows refuses to replace a file in use.
func writePlainBlob(path layout.Path, index v1.ImageIndex, digest v1.Hash) error {
	directory := filepath.Join(string(path), "blobs", digest.Algorithm)
	target := filepath.Join(directory, digest.Hex)
	if _, err := os.Stat(target); err == nil {
		return nil
	}
	source, ok := index.(interface {
		Layer(v1.Hash) (v1.Layer, error)
	})
	if !ok {
		return werror.Errorf("the index cannot read the blob %s", digest)
	}
	layer, err := source.Layer(digest)
	if err != nil {
		return err
	}
	content, err := layer.Compressed()
	if err != nil {
		return err
	}
	defer content.Close()
	if err := os.MkdirAll(directory, os.ModePerm); err != nil { // #nosec G301 -- the mode of the layout package
		return err
	}
	temporary, err := os.CreateTemp(directory, digest.Hex)
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	_, err = io.Copy(temporary, content)
	if err := errors.Join(err, temporary.Close()); err != nil {
		return err
	}
	if err := os.Rename(temporary.Name(), target); err != nil {
		if _, statErr := os.Stat(target); statErr != nil {
			return err
		}
	}
	return nil
}

// setBlobModes gives each blob the mode of index.json without the execute bits, which keeps the umask of the user.
// A blob that goes through a temporary file has mode 0600. Some file systems refuse chmod, such as a FAT drive
// of another user. The layout is complete there, so that refusal is not an error.
func setBlobModes(directory string, chmod func(string, fs.FileMode) error) error {
	index, err := os.Stat(filepath.Join(directory, "index.json"))
	if err != nil {
		return werror.Wrap(err, "failed to read the mode of index.json")
	}
	mode := index.Mode().Perm() &^ 0o111
	blobs := filepath.Join(directory, "blobs")
	err = filepath.WalkDir(blobs, func(path string, file fs.DirEntry, err error) error {
		if path == blobs && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || file.IsDir() {
			return err
		}
		err = chmod(path, mode) // #nosec G122 -- a file that this save wrote in a directory that was empty
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, errors.ErrUnsupported) {
			return nil
		}
		return err
	})
	return werror.Wrap(err, "failed to set the mode of the blobs")
}

// writeNames adds the descriptor of each item to index.json, with the pull reference of the artifact as its name,
// or <name>:<version> for a chart.
// The name of an entry with a digest has the digest in the layout, because its tag can now name another image.
func writeNames(path layout.Path, items []item) error {
	added := make(map[string]bool)
	for _, item := range items {
		entry := item.Entry
		if entry.Digest != "" {
			entry.Digest = item.Digest
		}
		refName := entry.Upstream()
		if item.Chart != "" {
			refName = item.Chart
		}
		if added[refName] {
			continue
		}
		added[refName] = true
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

// hexOf returns the hexadecimal part of digest.
func hexOf(digest string) string {
	return strings.TrimPrefix(digest, "sha256:")
}
