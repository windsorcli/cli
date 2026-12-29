package airgap

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"sigs.k8s.io/yaml"

	"github.com/windsorcli/cli/internal/werror"
)

// The chart code converts a chart archive from an HTTP repository to an OCI chart.
// It provides the same manifest for the same archive, so that the digest of a chart does not change
// from one build to the next.

// =============================================================================
// Constants
// =============================================================================

// The media types of an OCI chart, as Helm defines them.
const (
	chartConfigType types.MediaType = "application/vnd.cncf.helm.config.v1+json"
	chartLayerType  types.MediaType = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"
)

// maxChartSize is the largest chart archive that the build reads when the index has no digest for it.
const maxChartSize = 64 << 20

// maxChartFileSize is the largest Chart.yaml that the build reads.
const maxChartFileSize = 1 << 20

// =============================================================================
// Types
// =============================================================================

// chartMetadata has the fields of Chart.yaml that Helm writes to the config of an OCI chart.
type chartMetadata struct {
	Name         string            `json:"name,omitempty"`
	Home         string            `json:"home,omitempty"`
	Sources      []string          `json:"sources,omitempty"`
	Version      string            `json:"version,omitempty"`
	Description  string            `json:"description,omitempty"`
	Keywords     []string          `json:"keywords,omitempty"`
	Maintainers  []chartMaintainer `json:"maintainers,omitempty"`
	Icon         string            `json:"icon,omitempty"`
	APIVersion   string            `json:"apiVersion,omitempty"`
	Condition    string            `json:"condition,omitempty"`
	Tags         string            `json:"tags,omitempty"`
	AppVersion   string            `json:"appVersion,omitempty"`
	Deprecated   bool              `json:"deprecated,omitempty"`
	Annotations  map[string]string `json:"annotations,omitempty"`
	KubeVersion  string            `json:"kubeVersion,omitempty"`
	Dependencies []chartDependency `json:"dependencies,omitempty"`
	Type         string            `json:"type,omitempty"`
}

// chartMaintainer is one maintainer in Chart.yaml.
type chartMaintainer struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email,omitempty"`
	URL   string `json:"url,omitempty"`
}

// chartDependency is one dependency in Chart.yaml.
type chartDependency struct {
	Name         string   `json:"name"`
	Version      string   `json:"version,omitempty"`
	Repository   string   `json:"repository"`
	Condition    string   `json:"condition,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	Enabled      bool     `json:"enabled,omitempty"`
	ImportValues []any    `json:"import-values,omitempty"`
	Alias        string   `json:"alias,omitempty"`
}

// =============================================================================
// Private Methods
// =============================================================================

// addChart downloads the chart archive at url and adds it as an OCI chart named <chart name>:<chart version>.
// An empty digest means that the repository does not publish one.
func (l *layout) addChart(ctx context.Context, url, digest string) (Artifact, error) {
	archive := source{path: blobPath(digest), digest: digest, mode: 0o644,
		open: func(ctx context.Context) (io.ReadCloser, error) { return l.remote.file(ctx, url) }}
	if digest == "" {
		data, err := l.remote.fileBytes(ctx, url, maxChartSize)
		if err != nil {
			return Artifact{}, err
		}
		digest = digestOf(data)
		archive = source{path: blobPath(digest), digest: digest, mode: 0o644, open: openBytes(data)}
	}
	if _, err := v1.NewHash(digest); err != nil {
		return Artifact{}, werror.Wrap(err, "the index has an invalid digest for %s", url)
	}
	file, err := l.store.add(ctx, archive)
	if err != nil {
		return Artifact{}, err
	}
	metadata, err := readChartMetadata(filepath.Join(l.store.root, filepath.FromSlash(file.Path)))
	if err != nil {
		return Artifact{}, werror.Wrap(err, "failed to read the chart %s", url)
	}
	artifact, err := l.addChartManifest(ctx, metadata, file)
	artifact.ArchiveDigest = digest
	return artifact, err
}

// addChartManifest writes the config and the manifest of an OCI chart whose archive is already in the layout.
func (l *layout) addChartManifest(ctx context.Context, metadata chartMetadata, archive File) (Artifact, error) {
	config, err := json.Marshal(metadata)
	if err != nil {
		return Artifact{}, werror.Wrap(err, "failed to encode the config of the chart %s", metadata.Name)
	}
	if _, err := l.store.addBytes(ctx, blobPath(digestOf(config)), config, 0o644); err != nil {
		return Artifact{}, err
	}
	configHash, _ := v1.NewHash(digestOf(config))
	layerHash, err := v1.NewHash(archive.Digest)
	if err != nil {
		return Artifact{}, werror.Wrap(err, "the chart %s has an invalid digest", metadata.Name)
	}
	manifest, err := json.Marshal(v1.Manifest{
		SchemaVersion: 2,
		MediaType:     types.OCIManifestSchema1,
		Config:        v1.Descriptor{MediaType: chartConfigType, Size: int64(len(config)), Digest: configHash},
		Layers:        []v1.Descriptor{{MediaType: chartLayerType, Size: archive.Size, Digest: layerHash}},
		Annotations: map[string]string{
			"org.opencontainers.image.title":   metadata.Name,
			"org.opencontainers.image.version": metadata.Version,
		},
	})
	if err != nil {
		return Artifact{}, werror.Wrap(err, "failed to encode the manifest of the chart %s", metadata.Name)
	}
	if _, err := l.store.addBytes(ctx, blobPath(digestOf(manifest)), manifest, 0o644); err != nil {
		return Artifact{}, err
	}
	name := metadata.Name + ":" + chartTag(metadata.Version)
	return l.describe(name, manifest, types.OCIManifestSchema1, []string{digestOf(manifest)}), nil
}

// =============================================================================
// Helpers
// =============================================================================

// chartTag returns the tag for a chart version. Helm writes the plus sign, which a tag cannot have, as an underscore.
func chartTag(version string) string {
	return strings.ReplaceAll(version, "+", "_")
}

// readChartMetadata reads Chart.yaml from the top directory of the chart archive at name.
func readChartMetadata(name string) (chartMetadata, error) {
	var metadata chartMetadata
	in, err := os.Open(name) // #nosec G304 -- a blob of the bundle
	if err != nil {
		return metadata, werror.Wrap(err, "failed to open the archive")
	}
	defer in.Close()
	unzipped, err := gzip.NewReader(in)
	if err != nil {
		return metadata, werror.Wrap(err, "the archive is not a gzip file")
	}
	reader := tar.NewReader(unzipped)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return metadata, werror.Errorf("the archive has no Chart.yaml")
		}
		if err != nil {
			return metadata, werror.Wrap(err, "failed to read the archive")
		}
		if dir, file := path.Split(path.Clean(header.Name)); file != "Chart.yaml" || strings.Count(dir, "/") != 1 {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(reader, maxChartFileSize))
		if err != nil {
			return metadata, werror.Wrap(err, "failed to read Chart.yaml")
		}
		if err := yaml.Unmarshal(data, &metadata); err != nil {
			return metadata, werror.Wrap(err, "failed to parse Chart.yaml")
		}
		if metadata.Name == "" || metadata.Version == "" {
			return metadata, werror.Errorf("Chart.yaml has no name or no version")
		}
		return metadata, nil
	}
}
