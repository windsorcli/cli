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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"
	"regexp"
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
// Variables
// =============================================================================

// subchartArchive matches a subchart that Helm installs, which is a .tgz file directly in a charts directory.
var subchartArchive = regexp.MustCompile(`^[^/]+(/charts/[^/]+)*/charts/[^/._][^/]*\.tgz$`)

// inlineRef matches <repository>:<tag>@sha256:<hex>.
var inlineRef = regexp.MustCompile(`([a-z0-9][a-z0-9._/:-]*):([A-Za-z0-9_][A-Za-z0-9._-]*)@sha256:([0-9a-f]{64})`)

// bareDigest matches a digest with or without its sha256 prefix.
var bareDigest = regexp.MustCompile(`^(?:sha256:)?([0-9a-f]{64})$`)

// =============================================================================
// Types
// =============================================================================

// chartMetadata is Chart.yaml with the field types of Helm. Helm reads the config of a chart into these
// types, so a number such as appVersion must become a string.
type chartMetadata struct {
	Name         string            `yaml:"name"         json:"name,omitempty"`
	Home         string            `yaml:"home"         json:"home,omitempty"`
	Sources      []string          `yaml:"sources"      json:"sources,omitempty"`
	Version      string            `yaml:"version"      json:"version,omitempty"`
	Description  string            `yaml:"description"  json:"description,omitempty"`
	Keywords     []string          `yaml:"keywords"     json:"keywords,omitempty"`
	Maintainers  []chartMaintainer `yaml:"maintainers"  json:"maintainers,omitempty"`
	Icon         string            `yaml:"icon"         json:"icon,omitempty"`
	APIVersion   string            `yaml:"apiVersion"   json:"apiVersion,omitempty"`
	Condition    string            `yaml:"condition"    json:"condition,omitempty"`
	Tags         string            `yaml:"tags"         json:"tags,omitempty"`
	AppVersion   string            `yaml:"appVersion"   json:"appVersion,omitempty"`
	Deprecated   bool              `yaml:"deprecated"   json:"deprecated,omitempty"`
	Annotations  map[string]string `yaml:"annotations"  json:"annotations,omitempty"`
	KubeVersion  string            `yaml:"kubeVersion"  json:"kubeVersion,omitempty"`
	Dependencies []chartDependency `yaml:"dependencies" json:"dependencies,omitempty"`
	Type         string            `yaml:"type"         json:"type,omitempty"`
}

// chartMaintainer is one maintainer in Chart.yaml.
type chartMaintainer struct {
	Name  string `yaml:"name"  json:"name,omitempty"`
	Email string `yaml:"email" json:"email,omitempty"`
	URL   string `yaml:"url"   json:"url,omitempty"`
}

// chartDependency is one dependency in Chart.yaml.
type chartDependency struct {
	Name         string   `yaml:"name"          json:"name"`
	Version      string   `yaml:"version"       json:"version,omitempty"`
	Repository   string   `yaml:"repository"    json:"repository"`
	Condition    string   `yaml:"condition"     json:"condition,omitempty"`
	Tags         []string `yaml:"tags"          json:"tags,omitempty"`
	Enabled      bool     `yaml:"enabled"       json:"enabled,omitempty"`
	ImportValues []any    `yaml:"import-values" json:"import-values,omitempty"`
	Alias        string   `yaml:"alias"         json:"alias,omitempty"`
}

// chartContent is a chart archive with the facts that the writer reads from it. archive is the digest of the
// archive, which is the same for one chart from two places.
type chartContent struct {
	metadata chartMetadata
	config   []byte
	archive  string
	pins     *hexRuns
	refs     []imageRef
}

// imageRef is an image that a chart names with a tag and a digest.
type imageRef struct {
	repository string
	tag        string
	digest     string
}

// chartRef is an imageRef with the chart that names it.
type chartRef struct {
	imageRef
	chart string
}

// =============================================================================
// Private Methods
// =============================================================================

// charts resolves each chart in entries, and keeps the digests that their files name. One chart from two places
// is saved one time. Two different charts with the same name and version are an error.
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
	named := make(map[string]int)
	var unique []item
	for i, chart := range items {
		for run := range contents[i].pins.found {
			s.pins[run] = append(s.pins[run], chart.Chart)
		}
		for _, ref := range contents[i].refs {
			s.refs = append(s.refs, chartRef{imageRef: ref, chart: chart.Chart})
		}
		j, ok := named[chart.Chart]
		if !ok {
			named[chart.Chart] = i
			continue
		}
		other := items[j]
		both := chart.Entry.Digest != "" && other.Entry.Digest != "" && chart.Digest != other.Digest
		if contents[i].archive != contents[j].archive || both {
			return nil, werror.New(
				"The charts "+other.Entry.Upstream()+" and "+chart.Entry.Upstream()+" both have the name "+chart.Chart+".",
				"Use one chart repository for both charts, or give one chart a different version.",
				nil,
			)
		}
		if rank(chart.Entry) > rank(other.Entry) {
			named[chart.Chart] = i
		}
	}
	for i, chart := range items {
		if named[chart.Chart] == i {
			unique = append(unique, chart)
		}
	}
	return unique, nil
}

// otherPins returns an image for each digest that a chart names for the tag of an image in items, when that
// digest is not in the image of the tag now. A blueprint that names the image by digest overrides the chart.
func (s *save) otherPins(items []item) []item {
	var pinned []item
	seen := make(map[string]bool)
	for _, image := range items {
		entry := image.Entry
		if entry.Digest != "" || s.overridden[entry.Reference+":"+entry.Version] {
			continue
		}
		for _, ref := range s.refs {
			if ref.repository != entry.Reference || ref.tag != entry.Version ||
				ref.digest == image.Digest || ref.digest == image.OriginalDigest || slices.Contains(image.listed, ref.digest) {
				continue
			}
			entry.Digest = ref.digest
			if !seen[entry.Upstream()] {
				seen[entry.Upstream()] = true
				pinned = append(pinned, item{Artifact: Artifact{Entry: entry}})
			}
		}
	}
	return pinned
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
		resolved.Chart, err = chartName(entry, content.metadata)
		return resolved, content, err
	}
	return item{}, chartContent{}, werror.Errorf("the artifact is not a Helm chart")
}

// httpChart downloads the archive of the chart of entry, and makes an OCI chart from it.
// The config and the layers of the same archive are the same, so the digest does not change between runs.
func (s *save) httpChart(ctx context.Context, entry inventory.Entry) (item, chartContent, error) {
	var archive []byte
	err := s.download(ctx, func() error {
		var err error
		archive, err = s.repositories.ChartArchive(ctx, entry)
		return err
	})
	if err != nil {
		return item{}, chartContent{}, err
	}
	content, err := readChart(archive)
	if err != nil {
		return item{}, chartContent{}, err
	}
	if entry.Digest != "" && entry.Digest != content.archive {
		return item{}, chartContent{}, werror.Errorf("the chart has the digest %s, and the blueprint pins %s",
			content.archive, entry.Digest)
	}
	image, descriptor, err := chartImage(content, archive)
	if err != nil {
		return item{}, chartContent{}, err
	}
	resolved := newItem(entry, descriptor.Digest, descriptor, func() (any, error) { return image, nil })
	resolved.Chart, err = chartName(entry, content.metadata)
	return resolved, content, err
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

// rank orders two copies of one chart. A copy that the blueprint pins comes first, then an OCI copy,
// because it keeps the digest of its registry.
func rank(entry inventory.Entry) int {
	switch {
	case entry.Digest != "":
		return 2
	case entry.Transport == inventory.TransportOCI:
		return 1
	}
	return 0
}

// chartName returns <name>:<version> of the chart. The cluster asks for the name and the version in the
// blueprint, so a Chart.yaml that differs from them is an error.
func chartName(entry inventory.Entry, metadata chartMetadata) (string, error) {
	if metadata.Name != entry.Name || chartTag(metadata.Version) != chartTag(entry.Version) {
		return "", werror.New(
			"The chart "+entry.Upstream()+" is "+metadata.Name+":"+metadata.Version+" in its Chart.yaml.",
			"Set the name and the version of the chart tag to those in Chart.yaml.",
			nil,
		)
	}
	return metadata.Name + ":" + chartTag(metadata.Version), nil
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

// readChart reads the metadata, the config, and the digests of the chart in archive. It skips Chart.yaml and
// the documents, because an annotation or a README can name a digest that no pod uses.
func readChart(archive []byte) (chartContent, error) {
	sum := sha256.Sum256(archive)
	content := chartContent{archive: "sha256:" + hex.EncodeToString(sum[:]), pins: &hexRuns{found: make(map[string]bool)}}
	var root string
	err := walkArchive(archive, func(name string, data []byte) error {
		directory, file := path.Split(name)
		if file == "Chart.yaml" && strings.Count(directory, "/") == 1 {
			root = directory
			if err := yaml.Unmarshal(data, &content.metadata); err != nil {
				return werror.Wrap(err, "Chart.yaml is not valid")
			}
		}
		return readPins(&content, name, data)
	})
	if err != nil {
		return chartContent{}, err
	}
	if root == "" || content.metadata.Name == "" || content.metadata.Version == "" {
		return chartContent{}, werror.Errorf("the chart has no Chart.yaml with a name and a version")
	}
	if content.config, err = json.Marshal(content.metadata); err != nil {
		return chartContent{}, werror.Wrap(err, "failed to write the config of the chart")
	}
	for i := range content.refs {
		if content.refs[i].tag == "" {
			content.refs[i].tag = content.metadata.AppVersion
		}
	}
	return content, nil
}

// readPins adds the digests and the image references of one file to content. It opens the subcharts that Helm
// installs, and Helm skips a subchart file whose name starts with a dot or an underscore.
func readPins(content *chartContent, name string, data []byte) error {
	if subchartArchive.MatchString(name) {
		return walkArchive(data, func(name string, data []byte) error {
			return readPins(content, name, data)
		})
	}
	file := path.Base(name)
	if file == "Chart.yaml" || file == "Chart.lock" || strings.HasSuffix(file, ".md") || file == "LICENSE" {
		return nil
	}
	_, _ = content.pins.Write(data)
	content.pins.end()
	for _, match := range inlineRef.FindAllStringSubmatch(string(data), -1) {
		content.refs = append(content.refs, newImageRef(match[1], match[2], match[3]))
	}
	if file == "values.yaml" {
		var values any
		if yaml.Unmarshal(data, &values) == nil {
			content.refs = append(content.refs, valuesRefs(values)...)
		}
	}
	return nil
}

// valuesRefs returns each image that a map in values names with repository, and a digest in digest, sha, or tag.
func valuesRefs(values any) []imageRef {
	var refs []imageRef
	switch value := values.(type) {
	case []any:
		for _, child := range value {
			refs = append(refs, valuesRefs(child)...)
		}
	case map[string]any:
		for _, child := range value {
			refs = append(refs, valuesRefs(child)...)
		}
		field := func(name string) string {
			text, _ := value[name].(string)
			return text
		}
		repository, tag := field("repository"), field("tag")
		digest := field("digest") + field("sha")
		if at := strings.Index(tag, "@"); at >= 0 {
			tag, digest = tag[:at], tag[at+1:]
		}
		if registry := field("registry"); registry != "" {
			repository = registry + "/" + repository
		}
		if hexDigest := bareDigest.FindStringSubmatch(digest); repository != "" && hexDigest != nil {
			refs = append(refs, newImageRef(repository, tag, hexDigest[1]))
		}
	}
	return refs
}

// newImageRef returns the reference with the registry that the inventory writes, so docker.io is explicit.
func newImageRef(repository, tag, hexDigest string) imageRef {
	first, _, found := strings.Cut(repository, "/")
	switch {
	case !found:
		repository = "docker.io/library/" + repository
	case !strings.ContainsAny(first, ".:") && first != "localhost":
		repository = "docker.io/" + repository
	}
	return imageRef{repository: repository, tag: tag, digest: "sha256:" + hexDigest}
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
