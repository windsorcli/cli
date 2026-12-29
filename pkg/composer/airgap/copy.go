package airgap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/dustin/go-humanize"
	"github.com/dustin/go-humanize/english"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"golang.org/x/sync/errgroup"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// The Copier sends the images, charts, and blueprints of a bundle to the registry of a site.
// It provides each artifact with the digest in bundle.json, under the name that a context with that registry reads,
// and skips the content that the registry has.

// =============================================================================
// Constants
// =============================================================================

// chartsRegistryKey is the context value that names the registry of the charts.
const chartsRegistryKey = "charts.registry"

// everyPlatform describes an index, and a blueprint that names images with every platform.
const everyPlatform = "every platform"

// =============================================================================
// Types
// =============================================================================

// Copier holds the registries of one site.
type Copier struct {
	mirrors  config.Mirrors
	charts   string
	insecure map[string]bool
	single   bool
}

// CopySummary has the results of a copy. A blob is a layer or a config.
type CopySummary struct {
	Registries []string
	Artifacts  int
	Files      int
	Sent       int64
	SentBytes  int64
	Skipped    int64
}

// target is the place of one artifact in a registry. The tag is empty for an artifact with no version.
type target struct {
	artifact   Artifact
	repository name.Repository
	tag        string
}

// transfer is one run of a Copier.
type transfer struct {
	content   *layout
	pusher    *remote.Pusher
	puller    *remote.Puller
	mu        sync.Mutex
	blobs     map[string]*sentBlob
	sent      atomic.Int64
	sentBytes atomic.Int64
	skipped   atomic.Int64
}

// sentBlob is a blob that one registry has. Its lock lets one repository send it while the others wait.
type sentBlob struct {
	mu     sync.Mutex
	source *name.Digest
}

// =============================================================================
// Constructor
// =============================================================================

// NewCopier returns a Copier for the registries and the charts.registry of the context of rt.
func NewCopier(rt *runtime.Runtime) (*Copier, error) {
	mirrors, err := config.NewMirrors(rt.ConfigHandler.GetHeader().Registries)
	if err != nil {
		return nil, err
	}
	return newCopier(mirrors, rt.ConfigHandler.GetString(chartsRegistryKey)), nil
}

// NewCopierTo returns a Copier that sends every artifact to registry, a host with an optional path.
// A registry that starts with http:// gets a connection with no TLS.
func NewCopierTo(registry string) (*Copier, error) {
	location, insecure := splitScheme(registry)
	if _, err := name.NewRepository(location+"/name", name.StrictValidation); err != nil || location == "" {
		return nil, werror.New(fmt.Sprintf("%q is not a registry", registry),
			"Set --to to a host with an optional path, such as registry.example.com/windsor.", nil)
	}
	mirrors := config.Mirrors{config.AllRegistriesKey: {Location: location, Insecure: insecure}}
	copier := newCopier(mirrors, registry)
	copier.single = true
	return copier, nil
}

// newCopier returns a Copier that sends images and blueprints to mirrors, and charts to charts.
func newCopier(mirrors config.Mirrors, charts string) *Copier {
	insecure := make(map[string]bool)
	for _, mirror := range mirrors {
		if mirror.Insecure {
			insecure[registryHost(mirror.Location)] = true
		}
	}
	location, plain := splitScheme(charts)
	if plain {
		insecure[registryHost(location)] = true
	}
	return &Copier{mirrors: mirrors, charts: location, insecure: insecure}
}

// =============================================================================
// Public Methods
// =============================================================================

// Copy sends the artifacts of the bundle in directory. It checks the destination of every artifact first.
// A copy that stopped continues with the next call, because Copy asks the registry for each blob before it sends it.
func (c *Copier) Copy(ctx context.Context, directory string) (*CopySummary, error) {
	manifest, err := readManifestFile(directory)
	if err != nil {
		return nil, err
	}
	targets, err := c.targets(manifest.Artifacts)
	if err != nil {
		return nil, err
	}
	pusher, err := remote.NewPusher(remote.WithAuthFromKeychain(authn.DefaultKeychain))
	if err != nil {
		return nil, werror.Wrap(err, "failed to start the copy")
	}
	puller, err := remote.NewPuller(remote.WithAuthFromKeychain(authn.DefaultKeychain))
	if err != nil {
		return nil, werror.Wrap(err, "failed to start the copy")
	}
	run := &transfer{content: &layout{store: &store{root: directory}}, pusher: pusher, puller: puller,
		blobs: map[string]*sentBlob{}}
	if err := run.checkTags(ctx, targets); err != nil {
		return nil, err
	}
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(maxArtifacts)
	var done atomic.Int64
	for _, t := range targets {
		group.Go(func() error {
			if err := run.copyTarget(groupCtx, t); err != nil {
				return copyError(err, t)
			}
			presenter.Progress(ctx, fmt.Sprintf("%d/%d", done.Add(1), len(targets)))
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	registries := make(map[string]bool)
	for _, t := range targets {
		registries[t.repository.RegistryStr()] = true
	}
	return &CopySummary{
		Registries: slices.Sorted(maps.Keys(registries)),
		Artifacts:  len(targets), Files: len(manifest.Artifacts) - len(targets),
		Sent: run.sent.Load(), SentBytes: run.sentBytes.Load(), Skipped: run.skipped.Load(),
	}, nil
}

// String returns the summary for the terminal.
func (s *CopySummary) String() string {
	var text strings.Builder
	fmt.Fprintf(&text, "Registry    %s\n", strings.Join(s.Registries, ", "))
	fmt.Fprintf(&text, "Artifacts   %d\n", s.Artifacts)
	fmt.Fprintf(&text, "Sent        %s, %s\n",
		english.Plural(int(s.Sent), "blob", ""), humanize.Bytes(uint64(max(s.SentBytes, 0))))
	fmt.Fprintf(&text, "Skipped     %s that the registry has\n", english.Plural(int(s.Skipped), "blob", ""))
	if s.Files > 0 {
		fmt.Fprintf(&text, "Not copied  %s, which a registry cannot hold\n", english.Plural(s.Files, "file", ""))
	}
	return text.String()
}

// =============================================================================
// Private Methods
// =============================================================================

// targets returns the place of each artifact that a registry can hold. It fails when an artifact has no registry,
// or when two artifacts with different digests have the same name and tag.
func (c *Copier) targets(artifacts []Artifact) ([]target, error) {
	var targets []target
	var missing []Artifact
	tags := make(map[string]Artifact)
	for _, a := range artifacts {
		if a.Kind == inventory.KindFile {
			continue
		}
		t, err := c.targetOf(a)
		if err != nil {
			return nil, err
		}
		if t == nil {
			missing = append(missing, a)
			continue
		}
		place := t.repository.Name() + ":" + t.tag
		if other, ok := tags[place]; ok && t.tag != "" && other.Digest != a.Digest {
			return nil, werror.New(fmt.Sprintf("%s and %s have the same destination %s",
				printable(other.Reference), printable(a.Reference), printable(place)), c.conflictRemedy(other, a), nil)
		}
		tags[place] = a
		targets = append(targets, *t)
	}
	if len(missing) > 0 {
		return nil, missingRegistryError(missing)
	}
	return targets, nil
}

// conflictRemedy returns the action that separates the destinations of two artifacts.
func (c *Copier) conflictRemedy(first, second Artifact) string {
	if first.Kind == inventory.KindChart || second.Kind == inventory.KindChart {
		return "Remove one of the two charts from the blueprint, then build the bundle again."
	}
	if c.single {
		return "Remove --to. In the context, give each upstream registry a registries entry with its own path."
	}
	return "In the context, give one upstream registry a registries entry with another path."
}

// targetOf returns the place of a, or nil when the site has no registry for it.
// An artifact whose own registry is the mirror keeps its name. The destination must name its host,
// because a client reads a name with no domain or port as a path on Docker Hub.
func (c *Copier) targetOf(a Artifact) (*target, error) {
	entry := inventory.Entry{Kind: a.Kind, Reference: a.Reference, Name: a.Name, Version: a.Version}
	destination := inventory.DestinationFor(entry, c.charts, c.mirrors)
	if destination == "" && a.Kind != inventory.KindChart && c.isMirror(registryHost(a.Reference)) {
		destination = a.Reference
		if a.Version != "" {
			destination += ":" + a.Version
		}
	}
	if destination == "" {
		return nil, nil
	}
	path, tag := destination, ""
	if colon := strings.LastIndex(destination, ":"); colon > strings.LastIndex(destination, "/") {
		path, tag = destination[:colon], chartTag(destination[colon+1:])
	}
	options := []name.Option{name.StrictValidation}
	if c.insecure[registryHost(path)] {
		options = append(options, name.Insecure)
	}
	repository, err := name.NewRepository(path, options...)
	parts := strings.Split(path, "/")
	if err != nil || slices.Contains(parts, ".") || slices.Contains(parts, "..") {
		return nil, werror.New(fmt.Sprintf("%s has an invalid destination %s", printable(a.Reference), printable(path)),
			"Use a registry host with a domain or a port, such as registry.example.com.", safeCause(err))
	}
	return &target{artifact: a, repository: repository, tag: tag}, nil
}

// isMirror reports whether a mirror is on host.
func (c *Copier) isMirror(host string) bool {
	for _, mirror := range c.mirrors {
		if mirror.Location != "" && registryHost(mirror.Location) == host {
			return true
		}
	}
	return false
}

// checkTags checks the tag of each target before the copy changes the registry.
func (r *transfer) checkTags(ctx context.Context, targets []target) error {
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(maxArtifacts)
	for i := range targets {
		group.Go(func() error { return r.checkTag(groupCtx, &targets[i]) })
	}
	return group.Wait()
}

// checkTag fails when t is for one architecture and its tag in the registry is for another one, because clusters
// can use that tag. When the tag has every platform and already includes the image, it removes the tag from t, so
// that the copy does not write it. It accepts a tag that the user cannot read, because the copy reports that.
func (r *transfer) checkTag(ctx context.Context, t *target) error {
	if t.artifact.OriginalDigest == "" || t.tag == "" {
		return nil
	}
	tag := t.repository.Tag(t.tag)
	current, err := r.puller.Get(ctx, tag)
	var refused *transport.Error
	if errors.As(err, &refused) && slices.Contains(
		[]int{http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden}, refused.StatusCode) {
		return nil
	}
	if err != nil {
		return copyError(err, *t)
	}
	if includes(current, t.artifact.Digest) {
		t.tag = ""
		return nil
	}
	platform, err := r.platform(t.artifact)
	if err != nil {
		return err
	}
	existing, err := currentPlatform(current, t.artifact.Kind)
	if err != nil {
		return copyError(err, *t)
	}
	if existing == platform {
		return nil
	}
	return werror.New(
		fmt.Sprintf("%s has the %s for %s, and the bundle has it for %s", tag.Name(),
			printable(string(t.artifact.Kind)), printable(existing), printable(platform)),
		"Copy the bundle to another registry path, or build it again with --arch "+AllArchitectures+".", nil)
}

// platform returns the platform of a, a blueprint or an image for one architecture in the bundle.
func (r *transfer) platform(a Artifact) (string, error) {
	data, err := r.readManifest(a.Digest)
	if err != nil {
		return "", err
	}
	if a.Kind == inventory.KindBlueprint {
		return bundlePlatform(data), nil
	}
	manifest, err := parseManifest(data)
	if err != nil {
		return "", err
	}
	if manifest.Config == nil {
		return "", damagedError(blobPath(a.Digest), nil)
	}
	config, err := r.readManifest(manifest.Config.Digest.String())
	if err != nil {
		return "", err
	}
	return configPlatform(config)
}

// copyTarget sends one artifact and then gives it its tag. It does not write a tag that already names the
// artifact, because a registry with immutable tags refuses each write of a tag.
func (r *transfer) copyTarget(ctx context.Context, t target) error {
	data, err := r.copyManifest(ctx, t, t.artifact.Digest)
	if err != nil || t.tag == "" {
		return err
	}
	tag := t.repository.Tag(t.tag)
	if current, err := r.puller.Head(ctx, tag); err == nil && current.Digest.String() == t.artifact.Digest {
		return nil
	}
	return r.pusher.Put(ctx, tag, data)
}

// copyManifest sends the manifest with digest after the content that it names, so that a manifest in the registry
// always has its content.
func (r *transfer) copyManifest(ctx context.Context, t target, digest string) (*rawManifest, error) {
	data, err := r.readManifest(digest)
	if err != nil {
		return nil, err
	}
	content, err := parseManifest(data)
	if err != nil {
		return nil, err
	}
	if content.MediaType.IsIndex() {
		for _, child := range content.Manifests {
			if _, err := r.copyManifest(ctx, t, child.Digest.String()); err != nil {
				return nil, err
			}
		}
	} else {
		for _, blob := range content.blobs() {
			if err := r.copyBlob(ctx, t.repository, blob); err != nil {
				return nil, err
			}
		}
	}
	manifest := &rawManifest{data: data, mediaType: content.MediaType}
	return manifest, r.pusher.Put(ctx, t.repository.Digest(digest), manifest)
}

// copyBlob sends one blob to repository when the registry does not have it. When another repository of the registry
// has it, the registry can take it from there.
func (r *transfer) copyBlob(ctx context.Context, repository name.Repository, blob v1.Descriptor) error {
	if _, err := v1.NewHash(blob.Digest.String()); err != nil {
		return werror.Wrap(safeCause(err), "the manifest has an invalid digest")
	}
	key := repository.RegistryStr() + "/" + blob.Digest.String()
	r.mu.Lock()
	shared, ok := r.blobs[key]
	if !ok {
		shared = &sentBlob{}
		r.blobs[key] = shared
	}
	r.mu.Unlock()
	shared.mu.Lock()
	defer shared.mu.Unlock()

	file := &blobFile{path: r.path(blob.Digest.String()), descriptor: blob}
	var layer v1.Layer = file
	if shared.source != nil {
		layer = &remote.MountableLayer{Layer: file, Reference: *shared.source}
	}
	if err := r.pusher.Upload(ctx, repository, layer); err != nil {
		return err
	}
	if shared.source == nil {
		source := repository.Digest(blob.Digest.String())
		shared.source = &source
	}
	if file.opened.Load() {
		r.sent.Add(1)
		r.sentBytes.Add(blob.Size)
	} else {
		r.skipped.Add(1)
	}
	return nil
}

// readManifest returns the manifest or the config with digest. It fails when the bundle has other content under
// that digest.
func (r *transfer) readManifest(digest string) ([]byte, error) {
	if _, err := v1.NewHash(digest); err != nil {
		return nil, werror.Wrap(safeCause(err), "%s has an invalid digest", ManifestName)
	}
	data, err := r.content.readBlob(digest)
	if err != nil {
		return nil, damagedError(blobPath(digest), err)
	}
	if digestOf(data) != digest {
		return nil, damagedError(blobPath(digest), nil)
	}
	return data, nil
}

// path returns the file of the blob with digest.
func (r *transfer) path(digest string) string {
	return filepath.Join(r.content.store.root, filepath.FromSlash(blobPath(digest)))
}

// =============================================================================
// Helpers
// =============================================================================

// readManifestFile returns the contents of bundle.json in directory.
func readManifestFile(directory string) (*Manifest, error) {
	data, err := readStart(filepath.Join(directory, ManifestName), maxManifestSize+1)
	if err != nil {
		if info, statErr := os.Stat(directory); statErr == nil && !info.IsDir() {
			return nil, werror.New(directory+" is a file", "Unpack the archive, and give the directory.", nil)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil, werror.New(directory+" is not an air-gapped bundle, because it has no "+ManifestName,
				"Give the directory that windsor bundle --air-gap wrote.", nil)
		}
		return nil, werror.Wrap(err, "failed to read %s", ManifestName)
	}
	return parseBundleManifest(data)
}

// parseBundleManifest returns the manifest in data. It refuses a schema version that this windsor cannot read.
func parseBundleManifest(data []byte) (*Manifest, error) {
	manifest, err := decodeManifest(data)
	if err != nil {
		return nil, err
	}
	if manifest.Version != ManifestVersion {
		return nil, werror.New(
			fmt.Sprintf(
				"%s has the version %q, which this windsor cannot read",
				ManifestName,
				shortened(manifest.Version, maxPrintedLength),
			),
			"Use windsor from the bin directory of the bundle.",
			nil,
		)
	}
	return manifest, checkEntries(manifest)
}

// missingRegistryError returns the error for artifacts that have no registry.
func missingRegistryError(missing []Artifact) error {
	first := missing[0]
	name := printable(string(first.Kind)) + " " + printable(first.Reference)
	message := "the context has no registry for the " + name
	if len(missing) > 1 {
		message = fmt.Sprintf("the context has no registry for %d artifacts, such as the %s", len(missing), name)
	}
	remedy := fmt.Sprintf("Set registries.%q.endpoint in values.yaml, or set --to.",
		shortened(registryHost(first.Reference), maxPrintedLength))
	if first.Kind == inventory.KindChart {
		remedy = "Set " + chartsRegistryKey + " in values.yaml, or set --to."
	}
	return werror.New(message, remedy, nil)
}

// damagedError returns the error for a file of the bundle that is missing or has other content.
func damagedError(path string, cause error) error {
	return werror.New(path+" is missing or damaged in the bundle",
		"Copy the bundle again from its source, or build it again.", cause)
}

// copyError returns err with the artifact and the registry of t, and with a remedy for an error that the user can fix.
func copyError(err error, t target) error {
	message := fmt.Sprintf("failed to copy the %s %s to %s",
		printable(string(t.artifact.Kind)), printable(t.artifact.Reference), t.repository.Name())
	if artifact.IsAuthenticationError(err) {
		return werror.New(message, "Run docker login "+t.repository.RegistryStr()+".", err)
	}
	return werror.Wrap(err, "%s", message)
}

// includes reports whether current is the manifest with digest, or an index that names it.
func includes(current *remote.Descriptor, digest string) bool {
	if current.Digest.String() == digest {
		return true
	}
	content, err := parseManifest(current.Manifest)
	return err == nil && content.MediaType.IsIndex() && slices.ContainsFunc(content.Manifests,
		func(child v1.Descriptor) bool { return child.Digest.String() == digest })
}

// currentPlatform returns the platform of the artifact of kind that a registry has.
func currentPlatform(current *remote.Descriptor, kind inventory.Kind) (string, error) {
	if kind == inventory.KindBlueprint {
		return bundlePlatform(current.Manifest), nil
	}
	if current.MediaType.IsIndex() {
		return everyPlatform, nil
	}
	image, err := current.Image()
	if err != nil {
		return "", err
	}
	config, err := image.RawConfigFile()
	if err != nil {
		return "", err
	}
	return configPlatform(config)
}

// bundlePlatform returns the platform that a build wrote to the manifest data of a blueprint. A blueprint with
// none names images with every platform.
func bundlePlatform(data []byte) string {
	var manifest v1.Manifest
	if json.Unmarshal(data, &manifest) != nil || manifest.Annotations[platformAnnotation] == "" {
		return everyPlatform
	}
	return manifest.Annotations[platformAnnotation]
}

// configPlatform returns the platform that the config data of an image gives. The config can name none.
func configPlatform(data []byte) (string, error) {
	var platform v1.Platform
	if err := json.Unmarshal(data, &platform); err != nil {
		return "", werror.Wrap(safeCause(err), "the config of the image is not valid")
	}
	if platform.Architecture == "" {
		return "an unknown platform", nil
	}
	return platform.OS + "/" + platform.Architecture, nil
}

// splitScheme returns registry with no URL scheme and no trailing slash, and true when the scheme is http.
func splitScheme(registry string) (string, bool) {
	scheme, location, found := strings.Cut(strings.TrimSpace(registry), "://")
	if !found {
		scheme, location = "", scheme
	}
	return strings.TrimSuffix(location, "/"), strings.EqualFold(scheme, "http")
}

// registryHost returns the host of a reference or of a registry with no scheme.
func registryHost(reference string) string {
	host, _, _ := strings.Cut(reference, "/")
	return host
}
