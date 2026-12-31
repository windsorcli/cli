// The registry functions of the ArtifactBuilder push artifacts to an OCI registry and read data from it.
// It provides the OCI reference parsers, the tag list, and the CLI version check of an artifact.
// Push writes the artifact layer and the image manifest. If the metadata sets a CLI version, the manifest also gets it.
// ResolveCompatibleTag selects the highest tag that the running CLI version supports.

package artifact

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
)

// =============================================================================
// Constants
// =============================================================================

// CliVersionAnnotationKey mirrors BlueprintMetadataInput.CliVersion into the OCI manifest, so
// GetCliVersionConstraint can check it without a full Pull.
const CliVersionAnnotationKey = "windsorcli.dev/cli-version"

// UpgradeFromAnnotationKey mirrors the upgrade.from range of metadata.yaml into the OCI manifest.
const UpgradeFromAnnotationKey = "windsorcli.dev/upgrade-from"

const ociRefFormatHint = "Use an OCI reference in the format oci://registry/repository:tag " +
	"or oci://registry/repository@sha256:digest."

const tagRefFormat = "invalid OCI reference format, expected registry/repository:tag"

const digestRefFormat = "invalid OCI reference format, expected registry/repository@sha256:digest"

const blueprintVersionHint = "Add a version to the blueprint reference, for example core:v1.0.0."

// =============================================================================
// Types
// =============================================================================

// OCIArtifactInfo contains information about the OCI artifact source for blueprint data
type OCIArtifactInfo struct {
	Name string
	URL  string
	Tag  string
}

// =============================================================================
// Public Methods
// =============================================================================

// ParseOCIRef parses "oci://registry/repository:tag" or "oci://registry/repository@sha256:digest".
// The registry can have a port. It rejects a repository with a colon, and a tag with a digest.
// For a digest reference, tag is the "sha256:<hex>" string, which FormatOCIRef accepts.
func (a *ArtifactBuilder) ParseOCIRef(ociRef string) (registry, repository, tag string, err error) {
	ref, ok := strings.CutPrefix(ociRef, "oci://")
	if !ok {
		return "", "", "", invalidOCIRefError("invalid OCI reference format", ociRef)
	}

	address := parseImageAddress(ref)
	invalid := address.registry == "" || address.repository == "" || strings.Contains(address.repository, ":")
	if address.digest != "" {
		if invalid || address.tag != "" {
			return "", "", "", invalidOCIRefError(digestRefFormat, ociRef)
		}
	} else if invalid || address.tag == "" {
		return "", "", "", invalidOCIRefError(tagRefFormat, ociRef)
	}

	return address.registry, address.repository, address.version(), nil
}

// ListTags returns the tags of the repository of an OCI reference. It ignores the tag in ociRef.
// When the context has a mirror for the registry, it lists the tags of the mirror.
// A mirror holds only the tags that were copied to it.
func (a *ArtifactBuilder) ListTags(ociRef string) ([]string, error) {
	registry, repository, _, err := a.ParseOCIRef(ociRef)
	if err != nil {
		return nil, err
	}
	tags, err := a.client.ListTags(registry + "/" + repository)
	if err != nil {
		return nil, werror.Wrap(err, "failed to list tags for %s/%s", registry, repository)
	}
	return tags, nil
}

// ResolveDigest returns the manifest digest that the tag of ociRef points to now, as "sha256:<hex>".
// It reads the manifest descriptor from the registry or its mirror, and does not use the cache.
// If the registry rejects the keychain credentials, it tries again without credentials.
func (a *ArtifactBuilder) ResolveDigest(ociRef string) (string, error) {
	registry, repository, tag, err := a.ParseOCIRef(ociRef)
	if err != nil {
		return "", err
	}
	parsedRef, err := a.client.ReadReference(FormatOCIRef(registry, repository, tag))
	if err != nil {
		return "", err
	}
	desc, err := a.client.Get(context.Background(), parsedRef)
	if err != nil {
		return "", werror.Wrap(err, "failed to resolve %s", FormatOCIRef(registry, repository, tag))
	}
	return desc.Digest.String(), nil
}

// GetCliVersionConstraint returns the cliVersion constraint of ociRef from the manifest annotation.
// It reads only the manifest from the registry or its mirror, and does not pull the layer.
// An empty string means the artifact sets no constraint.
// If the registry rejects the keychain credentials, it tries again without credentials.
func (a *ArtifactBuilder) GetCliVersionConstraint(ociRef string) (string, error) {
	registry, repository, tag, err := a.ParseOCIRef(ociRef)
	if err != nil {
		return "", err
	}
	parsedRef, err := a.client.ReadReference(FormatOCIRef(registry, repository, tag))
	if err != nil {
		return "", err
	}

	img, _, err := a.client.Image(parsedRef)
	if err != nil {
		return "", werror.Wrap(err, "failed to get image manifest for %s", parsedRef)
	}

	manifest, err := img.Manifest()
	if err != nil {
		return "", werror.Wrap(err, "failed to read manifest for %s", parsedRef)
	}

	return manifest.Annotations[CliVersionAnnotationKey], nil
}

// VerifyCliVersionCompatibility pulls ociRef and checks the cliVersion constraint in its metadata.yaml.
// ResolveCompatibleTag uses it when the manifest of a tag has no constraint annotation.
// It returns nil if the running CLI satisfies the constraint or the artifact has no metadata.yaml.
// Any other error means that the tag is not safe to use.
func (a *ArtifactBuilder) VerifyCliVersionCompatibility(ociRef string) error {
	artifacts, err := a.Pull([]string{ociRef})
	if err != nil {
		return werror.Wrap(err, "failed to pull %s", ociRef)
	}
	registry, repository, tag, err := a.ParseOCIRef(ociRef)
	if err != nil {
		return err
	}
	cacheKey := FormatOCIRef(registry, repository, tag)
	cacheDir, ok := artifacts[cacheKey]
	if !ok {
		return werror.Errorf("failed to retrieve cache directory for %s", ociRef)
	}

	metadataPath := filepath.Join(cacheDir, "metadata.yaml")
	if _, err := a.shims.Stat(metadataPath); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	data, err := a.shims.ReadFile(metadataPath)
	if err != nil {
		return werror.Wrap(err, "failed to read %s", metadataPath)
	}
	var meta BlueprintMetadataInput
	if err := a.shims.YamlUnmarshal(data, &meta); err != nil {
		return werror.Wrap(err, "failed to parse %s", metadataPath)
	}
	return ValidateCliVersion(constants.Version, meta.CliVersion)
}

// Push bundles the project files and pushes the artifact to registryBase/repoName:tag.
// It uploads each layer and the config blob that the registry does not have, then writes the manifest.
// This order prevents MANIFEST_BLOB_UNKNOWN errors from the registry.
// It pushes to registryBase, also when the context has a mirror for it.
func (a *ArtifactBuilder) Push(registryBase string, repoName string, tag string) error {
	if err := a.Bundle(); err != nil {
		return werror.Wrap(err, "failed to bundle files")
	}

	finalName, tagName, input, metadata, err := a.parseTagAndResolveMetadata(repoName, tag)
	if err != nil {
		return err
	}

	a.metadata.Name = finalName
	a.metadata.Version = tagName
	a.metadata.CliVersion = input.CliVersion
	if err := a.refreshArtifactManifest(); err != nil {
		return err
	}

	tarballContent, err := a.createTarballInMemory(metadata)
	if err != nil {
		return werror.Wrap(err, "failed to create tarball in memory")
	}

	layer := static.NewLayer(tarballContent, types.DockerLayer)

	img, err := a.createOCIArtifactImage(layer, finalName, tagName, input)
	if err != nil {
		return werror.Wrap(err, "failed to create OCI image")
	}

	repoURL := fmt.Sprintf("%s/%s", registryBase, repoName)
	if tagName != "" {
		repoURL = fmt.Sprintf("%s:%s", repoURL, tagName)
	}

	ref, err := name.ParseReference(repoURL)
	if err != nil {
		return werror.Wrap(err, "failed to parse repository reference")
	}

	if err := a.uploadLayers(ref, img); err != nil {
		return err
	}
	if err := a.uploadConfig(ref, img); err != nil {
		return err
	}

	if err := a.client.Write(ref, img); err != nil {
		return werror.Wrap(err, "failed to push artifact to registry")
	}

	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// uploadLayers uploads each layer of img that the repository of ref does not have.
func (a *ArtifactBuilder) uploadLayers(ref name.Reference, img v1.Image) error {
	manifest, err := img.Manifest()
	if err != nil {
		return werror.Wrap(err, "failed to get image manifest")
	}

	for _, layerDesc := range manifest.Layers {
		layer, err := img.LayerByDigest(layerDesc.Digest)
		if err != nil {
			return werror.Wrap(err, "failed to get layer %s", layerDesc.Digest)
		}
		if a.hasBlob(ref, layerDesc.Digest) {
			continue
		}
		if err := a.client.WriteLayer(ref.Context(), layer); err != nil {
			return werror.Wrap(err, "failed to upload layer %s", layerDesc.Digest)
		}
	}
	return nil
}

// uploadConfig uploads the config blob of img if the repository of ref does not have it.
func (a *ArtifactBuilder) uploadConfig(ref name.Reference, img v1.Image) error {
	digest, err := img.ConfigName()
	if err != nil {
		return werror.Wrap(err, "failed to get config digest")
	}
	if a.hasBlob(ref, digest) {
		return nil
	}

	blob, err := img.RawConfigFile()
	if err != nil {
		return werror.Wrap(err, "failed to get config file")
	}
	layer := static.NewLayer(blob, types.DockerConfigJSON)
	if err := a.client.WriteLayer(ref.Context(), layer); err != nil {
		return werror.Wrap(err, "failed to upload config")
	}
	return nil
}

// hasBlob reports whether the repository of ref returns the blob with digest.
func (a *ArtifactBuilder) hasBlob(ref name.Reference, digest v1.Hash) bool {
	_, err := a.client.Get(context.Background(), ref.Context().Digest(digest.String()))
	return err == nil
}

// createOCIArtifactImage makes an OCI image with a Windsor blueprint config from the layer.
// The manifest annotations set the time, source, revision, title, and version.
// The source and revision come from git, and are "unknown" if git cannot supply them.
// The cliVersion and upgrade.from values of input add one annotation each.
func (a *ArtifactBuilder) createOCIArtifactImage(
	layer v1.Layer,
	repoName, tagName string,
	input BlueprintMetadataInput,
) (v1.Image, error) {
	gitProvenance, err := a.getGitProvenance()
	if err != nil {
		gitProvenance = GitProvenance{}
	}

	revision := gitProvenance.CommitSHA
	if revision == "" {
		revision = "unknown"
	}

	source := gitProvenance.RemoteURL
	if source == "" {
		source = "unknown"
	}

	configFile := &v1.ConfigFile{
		Architecture: "amd64",
		OS:           "linux",
		Config: v1.Config{
			Labels: map[string]string{
				"org.opencontainers.image.title":       repoName,
				"org.opencontainers.image.description": fmt.Sprintf("Windsor blueprint artifact for %s", repoName),
			},
		},
		RootFS: v1.RootFS{
			Type: "layers",
		},
		History: []v1.History{
			{
				Created: v1.Time{Time: time.Now()},
				Comment: "Windsor blueprint artifact layer",
			},
		},
	}

	img, err := a.shims.AppendLayers(a.shims.EmptyImage(), layer)
	if err != nil {
		return nil, werror.Wrap(err, "failed to append layer to image")
	}

	img, err = a.shims.ConfigFile(img, configFile)
	if err != nil {
		return nil, werror.Wrap(err, "failed to set config file")
	}

	img = a.shims.MediaType(img, "application/vnd.oci.image.manifest.v1+json")
	img = a.shims.ConfigMediaType(img, "application/vnd.windsorcli.blueprint.v1+json")

	annotations := map[string]string{
		"org.opencontainers.image.created":  time.Now().UTC().Format(time.RFC3339),
		"org.opencontainers.image.source":   source,
		"org.opencontainers.image.revision": revision,
		"org.opencontainers.image.title":    repoName,
		"org.opencontainers.image.version":  tagName,
	}
	if input.CliVersion != "" {
		annotations[CliVersionAnnotationKey] = input.CliVersion
	}
	if input.Upgrade != nil {
		annotations[UpgradeFromAnnotationKey] = input.Upgrade.From
	}

	img = a.shims.Annotations(img, annotations)

	return img, nil
}

// downloadOCIArtifact returns the data of the first layer and the digest of registry/repository:tag.
// It downloads from the mirror of registry if the context has one, and uses the Docker keychain.
// A retry without credentials lets a public artifact pull when the keychain has old tokens.
// In verbose mode, it reports a successful retry with the name of the registry.
func (a *ArtifactBuilder) downloadOCIArtifact(registry, repository, tag string) ([]byte, string, error) {
	parsedRef, err := a.client.ReadReference(FormatOCIRef(registry, repository, tag))
	if err != nil {
		return nil, "", err
	}

	img, anonymous, err := a.client.Image(parsedRef)
	if err != nil {
		return nil, "", werror.Wrap(err, "failed to get image")
	}
	if anonymous && a.shell.IsVerbose() {
		presenter.Message(presenter.Background(), fmt.Sprintf(
			"The registry %s rejected the keychain credentials. Windsor pulled the artifact without credentials.",
			parsedRef.Context().RegistryStr()))
	}

	digest, err := a.shims.ImageDigest(img)
	if err != nil {
		return nil, "", werror.Wrap(err, "failed to get image digest")
	}

	layers, err := a.shims.ImageLayers(img)
	if err != nil {
		return nil, "", werror.Wrap(err, "failed to get image layers")
	}

	if len(layers) == 0 {
		return nil, "", werror.Errorf("no layers found in image")
	}

	layer := layers[0]
	reader, err := a.shims.LayerUncompressed(layer)
	if err != nil {
		return nil, "", werror.Wrap(err, "failed to get layer reader")
	}
	defer reader.Close()

	data, err := a.shims.ReadAll(reader)
	if err != nil {
		return nil, "", werror.Wrap(err, "failed to read layer data")
	}

	return data, digest.String(), nil
}

// =============================================================================
// Helpers
// =============================================================================

// invalidOCIRefError returns the error for a reference that ParseOCIRef does not accept.
func invalidOCIRefError(problem, ociRef string) error {
	return werror.New(fmt.Sprintf("%s: %s", problem, ociRef), ociRefFormatHint, nil)
}

// missingVersionError returns the error for a blueprint reference that has no tag and no digest.
func missingVersionError(ociRef string) error {
	return werror.New(fmt.Sprintf("blueprint reference '%s' is missing a version", ociRef), blueprintVersionHint, nil)
}

// FormatOCIRef builds "registry/repository:tag", or "registry/repository@tag" when tag is a
// digest ("sha256:<hex>"). Every ParseOCIRef caller uses this to rebuild a reference or cache
// key, so a digest round-trips correctly.
func FormatOCIRef(registry, repository, tag string) string {
	if strings.HasPrefix(tag, "sha256:") {
		return fmt.Sprintf("%s/%s@%s", registry, repository, tag)
	}
	return fmt.Sprintf("%s/%s:%s", registry, repository, tag)
}

// ResolveCompatibleTag returns the highest stable semver tag that the running CLI is compatible with.
// It reads the constraint annotation of each tag, and pulls a tag that has no annotation to check it.
// A manifest read error skips that tag. It returns the last error only if no tag is compatible.
func ResolveCompatibleTag(
	registry Registry, urlPrefix string, tags []string,
) (tag string, version *semver.Version, ok bool, err error) {
	type candidate struct {
		tag string
		ver *semver.Version
	}
	var candidates []candidate
	for _, t := range tags {
		v, err := semver.NewVersion(t)
		if err != nil || v.Prerelease() != "" {
			continue
		}
		candidates = append(candidates, candidate{tag: t, ver: v})
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].ver.GreaterThan(candidates[j].ver)
	})

	var constraintCheckErr error
	for _, c := range candidates {
		candidateRef := urlPrefix + ":" + c.tag
		constraint, err := registry.GetCliVersionConstraint(candidateRef)
		if err != nil {
			constraintCheckErr = werror.Wrap(err, "failed to check compatibility for %s", candidateRef)
			continue
		}
		if constraint != "" {
			if ValidateCliVersion(constants.Version, constraint) == nil {
				return c.tag, c.ver, true, nil
			}
			continue
		}
		if registry.VerifyCliVersionCompatibility(candidateRef) == nil {
			return c.tag, c.ver, true, nil
		}
	}
	return "", nil, false, constraintCheckErr
}

// ParseOCIReference parses "oci://registry/org/repo:v1.0.0" or "org/repo:v1.0.0", or the same with "@sha256:<hex>".
// It adds ghcr.io to a short reference, unless the first part has a port or is localhost.
// Tag is the digest without "@" when the reference has one. It returns nil and no error for an empty reference.
// It returns an error if the reference has no version or no repository path.
func ParseOCIReference(ociRef string) (*OCIArtifactInfo, error) {
	if ociRef == "" {
		return nil, nil
	}

	ref, hasScheme := strings.CutPrefix(ociRef, "oci://")
	address := parseImageAddress(ref)
	name := address.repository[strings.LastIndex(address.repository, "/")+1:]
	if !address.hasRegistry || address.version() == "" || name == "" {
		return nil, missingVersionError(ociRef)
	}

	fullURL := ociRef
	if !hasScheme {
		if address.namesRegistry() {
			fullURL = "oci://" + ociRef
		} else {
			fullURL = "oci://ghcr.io/" + ociRef
		}
	}

	return &OCIArtifactInfo{
		Name: name,
		URL:  fullURL,
		Tag:  address.version(),
	}, nil
}

// ParseRegistryURL parses "registry/repo[:tag]", with or without oci://, into the registry, repository, and tag.
// The registry can have a port. It returns an error if the URL has no repository path.
// A digest stays in the result as "repo@sha256" and the hex as the tag, so base/repo:tag rebuilds the URL.
func ParseRegistryURL(registryURL string) (registryBase, repoName, tag string, err error) {
	address := parseImageAddress(strings.TrimPrefix(registryURL, "oci://"))
	emptyAfterPort := address.repository == "" && address.digest == "" && strings.Contains(address.registry, ":")
	if !address.hasRegistry || emptyAfterPort {
		return "", "", "", werror.New(
			"invalid registry format: must include repository path",
			"Use a registry URL with a repository path, for example ghcr.io/namespace/repo.",
			nil,
		)
	}

	if address.digest != "" {
		algorithm, hex, _ := strings.Cut(address.digest, ":")
		repoName = address.repository
		if address.tag != "" {
			repoName += ":" + address.tag
		}
		return address.registry, repoName + "@" + algorithm, hex, nil
	}

	return address.registry, address.repository, address.tag, nil
}

// validateUpgradeInfo returns an error if the upgrade block has no from value that is a version range.
// A nil block is valid.
func validateUpgradeInfo(upgrade *UpgradeInfo) error {
	if upgrade == nil {
		return nil
	}
	if _, err := semver.NewConstraint(upgrade.From); err != nil {
		return werror.New(fmt.Sprintf("upgrade.from %q in metadata.yaml is not a version range", upgrade.From),
			`Set upgrade.from to a range such as ">=0.10.4", or remove the upgrade block.`, err)
	}
	return nil
}

// ValidateCliVersion checks that cliVersion satisfies the cliVersion constraint of the blueprint metadata.
// It skips an empty value, and the "dev", "main", "latest", and "nightly" builds, which have no semver version.
// It checks a pre-release such as "0.9.0-rc.1" as its release version,
// because semver excludes a pre-release from a range that does not include one.
func ValidateCliVersion(cliVersion, constraint string) error {
	if constraint == "" {
		return nil
	}

	if cliVersion == "" {
		return nil
	}

	if cliVersion == "dev" || cliVersion == "main" || cliVersion == "latest" {
		return nil
	}

	if strings.HasPrefix(cliVersion, "nightly") {
		return nil
	}

	versionStr := strings.TrimPrefix(cliVersion, "v")
	version, err := semver.NewVersion(versionStr)
	if err != nil {
		return werror.Wrap(err, "invalid CLI version format '%s'", cliVersion)
	}

	c, err := semver.NewConstraint(constraint)
	if err != nil {
		return werror.Wrap(err, "invalid cliVersion constraint '%s'", constraint)
	}

	releaseVersion, err := version.SetPrerelease("")
	if err != nil {
		return werror.Wrap(err, "invalid CLI version format '%s'", cliVersion)
	}

	if !c.Check(&releaseVersion) {
		return werror.New(
			fmt.Sprintf("CLI version %s does not satisfy required constraint '%s'", cliVersion, constraint),
			"Install a Windsor CLI version that satisfies the constraint, "+
				"or use a blueprint version that supports this CLI version.",
			nil,
		)
	}

	return nil
}
