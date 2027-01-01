// The chart functions save each chart of a context in the layout, and an HTTP chart becomes an OCI chart.
// They provide the digests that the values and the templates of each chart name.
// They name each chart <name>:<version> from its Chart.yaml, which is the layout of a chart registry.
// A chart that pins an image keeps every CPU type of it, because the CLI cannot change a chart.

package airgap

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Constants
// =============================================================================

const (
	// helmConfigType is the media type of the config of a Helm chart in a registry.
	helmConfigType = types.MediaType("application/vnd.cncf.helm.config.v1+json")

	// helmContentType is the media type of the layer that holds the archive of a Helm chart.
	helmContentType = types.MediaType("application/vnd.cncf.helm.chart.content.v1.tar+gzip")

	// maxChartFile is the largest size of a file in a chart archive that the writer reads.
	maxChartFile = 16 << 20
)

// =============================================================================
// Types
// =============================================================================

// chartMetadata is the part of Chart.yaml that names a chart.
type chartMetadata struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
}

// chartContent is a chart archive with the facts that the writer reads from it.
type chartContent struct {
	metadata chartMetadata
	config   []byte
	pins     *hexRuns
}

// =============================================================================
// Private Methods
// =============================================================================

// charts resolves each chart in entries, and returns them with the digests that their files name.
// It returns an error when two different charts have the same name and version.
func (s *save) charts(ctx context.Context, entries []inventory.Entry) ([]item, error) {
	var wanted []inventory.Entry
	for _, entry := range entries {
		if entry.Kind == inventory.KindChart {
			wanted = append(wanted, entry)
		}
	}
	items := make([]item, len(wanted))
	contents := make([]chartContent, len(wanted))
	err := s.parallel(ctx, len(wanted), func(i int) error {
		var err error
		items[i], contents[i], err = s.chart(ctx, wanted[i])
		return werror.Wrap(err, "failed to read the chart %s", wanted[i].Upstream())
	})
	if err != nil {
		return nil, err
	}
	named := make(map[string]item)
	for i, chart := range items {
		other, ok := named[chart.Chart]
		if ok && other.Digest != chart.Digest {
			return nil, werror.New(
				"The charts "+other.Entry.Upstream()+" and "+chart.Entry.Upstream()+" both have the name "+chart.Chart+".",
				"Use one chart repository for both charts, or give one chart a different version.",
				nil,
			)
		}
		named[chart.Chart] = chart
		for run := range contents[i].pins.found {
			s.pins[run] = append(s.pins[run], contents[i].metadata.Name)
		}
	}
	return items, nil
}

// chart returns the chart of entry. An OCI chart keeps its manifest and its digest.
// An HTTP chart gets the manifest that helm push writes. A Git chart is an error.
func (s *save) chart(ctx context.Context, entry inventory.Entry) (item, chartContent, error) {
	switch entry.Transport {
	case inventory.TransportOCI:
		return s.ociChart(ctx, entry)
	case inventory.TransportHTTP:
		return s.httpChart(ctx, entry)
	default:
		return item{}, chartContent{}, werror.Errorf("a chart from %s cannot go in the bundle", entry.Transport)
	}
}

// ociChart reads the chart of entry from its registry. A registry tag cannot hold a plus sign,
// so helm writes it as an underscore.
func (s *save) ociChart(ctx context.Context, entry inventory.Entry) (item, chartContent, error) {
	lookup := entry
	lookup.Version = chartTag(entry.Version)
	descriptor, err := s.get(ctx, lookup)
	if err != nil {
		return item{}, chartContent{}, err
	}
	if descriptor.MediaType.IsIndex() {
		return item{}, chartContent{}, werror.Errorf("a chart must be one image, and this is an index")
	}
	image, err := descriptor.Image()
	if err != nil {
		return item{}, chartContent{}, err
	}
	layers, err := image.Layers()
	if err != nil {
		return item{}, chartContent{}, err
	}
	for _, layer := range layers {
		mediaType, err := layer.MediaType()
		if err != nil {
			return item{}, chartContent{}, err
		}
		if mediaType != helmContentType {
			continue
		}
		archive, err := s.readAll(ctx, layer)
		if err != nil {
			return item{}, chartContent{}, err
		}
		content, err := readChart(archive)
		if err != nil {
			return item{}, chartContent{}, err
		}
		open := func() (any, error) { return descriptor.Image() }
		resolved := newItem(entry, descriptor.Digest, descriptor.Descriptor, open)
		resolved.Chart = content.metadata.Name + ":" + chartTag(content.metadata.Version)
		return resolved, content, nil
	}
	return item{}, chartContent{}, werror.Errorf("the artifact is not a Helm chart")
}

// httpChart downloads the archive of the chart of entry, and makes an OCI chart from it.
// The config and the layers of the same archive are the same, so the digest does not change between runs.
func (s *save) httpChart(ctx context.Context, entry inventory.Entry) (item, chartContent, error) {
	var archive []byte
	err := s.download(ctx, func() error {
		var err error
		archive, err = s.repositories.ChartArchive(entry)
		return err
	})
	if err != nil {
		return item{}, chartContent{}, err
	}
	content, err := readChart(archive)
	if err != nil {
		return item{}, chartContent{}, err
	}
	image, descriptor, err := chartImage(content, archive)
	if err != nil {
		return item{}, chartContent{}, err
	}
	resolved := newItem(entry, descriptor.Digest, descriptor, func() (any, error) { return image, nil })
	resolved.Chart = content.metadata.Name + ":" + chartTag(content.metadata.Version)
	return resolved, content, nil
}

// readAll returns the content of layer as the registry has it.
func (s *save) readAll(ctx context.Context, layer v1.Layer) ([]byte, error) {
	var data []byte
	err := s.download(ctx, func() error {
		reader, err := layer.Compressed()
		if err != nil {
			return err
		}
		defer reader.Close()
		data, err = io.ReadAll(reader)
		return err
	})
	return data, err
}

// pinned returns the names of the charts that name the digest hex, sorted and unique.
func (s *save) pinned(hex string) []string {
	var names []string
	for run, charts := range s.pins {
		if strings.Contains(run, hex) {
			names = append(names, charts...)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// =============================================================================
// Helpers
// =============================================================================

// chartTag returns the registry tag of a chart version.
func chartTag(version string) string {
	return strings.ReplaceAll(version, "+", "_")
}

// chartImage returns the OCI chart that holds archive, and the descriptor of its manifest.
func chartImage(content chartContent, archive []byte) (v1.Image, v1.Descriptor, error) {
	layer := static.NewLayer(archive, helmContentType)
	layerDigest, err := layer.Digest()
	if err != nil {
		return nil, v1.Descriptor{}, err
	}
	configDigest, configSize, err := v1.SHA256(bytes.NewReader(content.config))
	if err != nil {
		return nil, v1.Descriptor{}, err
	}
	manifest, err := json.Marshal(v1.Manifest{
		SchemaVersion: 2,
		MediaType:     types.OCIManifestSchema1,
		Config:        v1.Descriptor{MediaType: helmConfigType, Size: configSize, Digest: configDigest},
		Layers:        []v1.Descriptor{{MediaType: helmContentType, Size: int64(len(archive)), Digest: layerDigest}},
		Annotations: map[string]string{
			"org.opencontainers.image.title":   content.metadata.Name,
			"org.opencontainers.image.version": content.metadata.Version,
		},
	})
	if err != nil {
		return nil, v1.Descriptor{}, werror.Wrap(err, "failed to write the manifest")
	}
	digest, size, err := v1.SHA256(bytes.NewReader(manifest))
	if err != nil {
		return nil, v1.Descriptor{}, err
	}
	image, err := partial.CompressedToImage(&rawImage{
		mediaType: types.OCIManifestSchema1,
		manifest:  manifest,
		config:    content.config,
		layers:    map[v1.Hash]v1.Layer{layerDigest: layer},
	})
	if err != nil {
		return nil, v1.Descriptor{}, err
	}
	return image, v1.Descriptor{MediaType: types.OCIManifestSchema1, Size: size, Digest: digest}, nil
}

// readChart reads the name, the version, and the config of the chart in archive, and the digests in the files
// that Helm renders. A Chart.yaml annotation can name a digest that no pod uses, so it is not one of them.
func readChart(archive []byte) (chartContent, error) {
	content := chartContent{pins: &hexRuns{found: make(map[string]bool)}}
	var root string
	err := walkArchive(archive, func(name string, data []byte) error {
		directory, file := path.Split(name)
		if file == "Chart.yaml" && strings.Count(directory, "/") == 1 {
			root = directory
			if err := yaml.Unmarshal(data, &content.metadata); err != nil {
				return werror.Wrap(err, "Chart.yaml is not valid")
			}
			config, err := yaml.YAMLToJSON(data)
			if err != nil {
				return werror.Wrap(err, "Chart.yaml is not valid")
			}
			content.config = bytes.TrimSpace(config)
			return nil
		}
		return readPins(content.pins, name, data)
	})
	if err != nil {
		return chartContent{}, err
	}
	if root == "" || content.metadata.Name == "" || content.metadata.Version == "" {
		return chartContent{}, werror.Errorf("the chart has no Chart.yaml with a name and a version")
	}
	return content, nil
}

// readPins adds the digests of a file that Helm renders to pins. It also reads the archive of a subchart.
func readPins(pins *hexRuns, name string, data []byte) error {
	if strings.HasSuffix(name, ".tgz") && strings.Contains(name, "/charts/") {
		return walkArchive(data, func(name string, data []byte) error {
			return readPins(pins, name, data)
		})
	}
	if path.Base(name) != "values.yaml" && !strings.Contains(name, "/templates/") {
		return nil
	}
	_, _ = pins.Write(data)
	pins.end()
	return nil
}

// walkArchive calls work with the name and the content of each file in the gzip tar archive.
func walkArchive(archive []byte, work func(name string, data []byte) error) error {
	compressed, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return werror.Wrap(err, "the chart is not a gzip archive")
	}
	reader := tar.NewReader(compressed)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return werror.Wrap(err, "the chart is not a complete archive")
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		if header.Size > maxChartFile {
			return werror.Errorf("the chart file %s is larger than %d bytes", header.Name, maxChartFile)
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			return werror.Wrap(err, "the chart is not a complete archive")
		}
		if err := work(path.Clean(header.Name), data); err != nil {
			return err
		}
	}
}
