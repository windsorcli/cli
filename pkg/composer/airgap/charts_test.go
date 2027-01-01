package airgap_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Test Setup
// =============================================================================

// chartArchive returns a chart archive with Chart.yaml and the files, which have paths below the chart.
func chartArchive(t *testing.T, chart, version string, files map[string]string) []byte {
	t.Helper()
	all := map[string]string{"Chart.yaml": "apiVersion: v2\nname: " + chart + "\nversion: " + version + "\n"}
	for file, content := range files {
		all[file] = content
	}
	var output bytes.Buffer
	compressed := gzip.NewWriter(&output)
	writer := tar.NewWriter(compressed)
	names := make([]string, 0, len(all))
	for file := range all {
		names = append(names, file)
	}
	slices.Sort(names)
	for _, file := range names {
		must(t, writer.WriteHeader(&tar.Header{
			Name: chart + "/" + file, Mode: 0o644, Size: int64(len(all[file])), Typeflag: tar.TypeReg,
		}))
		_, err := writer.Write([]byte(all[file]))
		must(t, err)
	}
	must(t, writer.Close())
	must(t, compressed.Close())
	return output.Bytes()
}

// chartRepository serves a Helm repository with one version of each chart, and returns its URL.
func chartRepository(t *testing.T, charts map[string][]byte, version string) string {
	t.Helper()
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/index.yaml" {
			index := "apiVersion: v1\nentries:\n"
			for chart, archive := range charts {
				sum := sha256.Sum256(archive)
				index += "  " + chart + ":\n    - version: " + version + "\n      digest: " + hex.EncodeToString(sum[:]) +
					"\n      urls: [" + chart + ".tgz]\n"
			}
			_, _ = w.Write([]byte(index))
			return
		}
		_, _ = w.Write(charts[strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/"), ".tgz")])
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func httpChart(repository, chart, version string) inventory.Entry {
	return inventory.Entry{
		Kind: inventory.KindChart, Transport: inventory.TransportHTTP,
		Reference: repository, Name: chart, Version: version,
	}
}

// pushChart pushes an OCI chart as helm push does, and returns its entry and its digest.
func (r *testRegistry) pushChart(chart, version string, archive []byte) (inventory.Entry, string) {
	r.t.Helper()
	image, err := mutate.AppendLayers(empty.Image,
		static.NewLayer(archive, types.MediaType("application/vnd.cncf.helm.chart.content.v1.tar+gzip")))
	must(r.t, err)
	image = mutate.ConfigMediaType(mutate.MediaType(image, types.OCIManifestSchema1),
		types.MediaType("application/vnd.cncf.helm.config.v1+json"))
	must(r.t, remote.Write(r.tag("charts/"+chart, strings.ReplaceAll(version, "+", "_")), image))
	entry := r.entry(inventory.KindChart, "charts/"+chart, version, "")
	entry.Name = chart
	return entry, digestOf(r.t, image)
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestLayoutWriter_Save_Charts(t *testing.T) {
	t.Run("SavesAnOCIChartWithItsDigestAndAnHTTPChartAsAnOCIChart", func(t *testing.T) {
		// Given an OCI chart whose version has a plus sign, and an HTTP chart
		r := setupRegistry(t)
		oci, digest := r.pushChart("podinfo", "1.0.0+build", chartArchive(t, "podinfo", "1.0.0+build", nil))
		manager := chartArchive(t, "cert-manager", "v1.2.0", nil)
		repository := chartRepository(t, map[string][]byte{"cert-manager": manager}, "v1.2.0")
		request := requestFor(t, []inventory.Entry{oci, httpChart(repository, "cert-manager", "v1.2.0")})

		// When the layout is saved
		artifacts, err := save(request)

		// Then each chart has its name and version in index.json, and a registry can serve it under that name
		must(t, err)
		if len(artifacts) != 2 || artifacts[0].Digest != digest || artifacts[0].OriginalDigest != "" {
			t.Fatalf("expected the two charts with the digest of the OCI chart, got %+v", artifacts)
		}
		names := []string{"podinfo:1.0.0_build", "cert-manager:v1.2.0"}
		index := savedIndex(t, request.Directory)
		for i, manifest := range index.Manifests {
			if got := manifest.Annotations["org.opencontainers.image.ref.name"]; got != names[i] {
				t.Errorf("expected the name %s, got %s", names[i], got)
			}
		}
		target := setupRegistry(t)
		path, err := layout.FromPath(request.Directory)
		must(t, err)
		for i, manifest := range index.Manifests {
			image, err := path.Image(manifest.Digest)
			must(t, err)
			ref, err := name.NewTag(target.host + "/" + names[i])
			must(t, err)
			must(t, remote.Write(ref, image))
			pulled, err := remote.Image(ref)
			must(t, err)
			layers, err := pulled.Layers()
			must(t, err)
			config, err := pulled.Manifest()
			must(t, err)
			mediaType, err := layers[0].MediaType()
			must(t, err)
			if mediaType != "application/vnd.cncf.helm.chart.content.v1.tar+gzip" ||
				config.Config.MediaType != "application/vnd.cncf.helm.config.v1+json" {
				t.Errorf("expected a Helm chart, got %s and %s", mediaType, config.Config.MediaType)
			}
		}
	})

	t.Run("KeepsTheWholeIndexOfAnImageThatAChartPinsWithNoOverride", func(t *testing.T) {
		// Given a subchart that pins an image by the digest of its index, and a blueprint that names only the tag
		r := setupRegistry(t)
		digest, _ := r.pushIndex("app", "1.0", "amd64", "arm64")
		_, _ = r.pushIndex("other", "1.0", "amd64", "arm64")
		subchart := chartArchive(t, "sub", "1.0.0", map[string]string{"values.yaml": "digest: " + digest})
		chart, _ := r.pushChart("parent", "1.0.0",
			chartArchive(t, "parent", "1.0.0", map[string]string{"charts/sub-1.0.0.tgz": string(subchart)}))
		request := requestFor(t, []inventory.Entry{chart, r.image("app", "1.0", ""), r.image("other", "1.0", "")})

		// When the layout is saved for amd64
		artifacts, err := save(request)

		// Then the pinned image keeps its index, and the other image has one CPU type
		must(t, err)
		pinned, other := artifacts[0], artifacts[1]
		if pinned.Digest != digest || !slices.Equal(pinned.PinnedBy, []string{"parent"}) || pinned.ExtraSize <= 0 {
			t.Errorf("expected the whole index that parent pins, got %+v", pinned)
		}
		if note := pinned.Note(); !strings.Contains(note, "/app:1.0") || !strings.Contains(note, "parent") ||
			other.Note() != "" {
			t.Errorf("expected a note for the pinned image only, got %q and %q", note, other.Note())
		}
		if other.OriginalDigest == "" || other.PinnedBy != nil || other.ExtraSize != 0 {
			t.Errorf("expected one image for the other, got %+v", other)
		}
	})

	t.Run("KeepsOneImageWhenABlueprintNamesTheImageByDigest", func(t *testing.T) {
		// Given a chart that pins an image, and a blueprint that names that image by digest
		r := setupRegistry(t)
		digest, children := r.pushIndex("app", "1.0", "amd64", "arm64")
		chart, _ := r.pushChart("parent", "1.0.0",
			chartArchive(t, "parent", "1.0.0", map[string]string{"values.yaml": "digest: " + digest}))
		request := requestFor(t, []inventory.Entry{chart, r.image("app", "1.0", digest)})

		// When the layout is saved
		artifacts, err := save(request)

		// Then the image has one CPU type
		must(t, err)
		if artifacts[0].Digest != children["amd64"] || artifacts[0].PinnedBy != nil {
			t.Errorf("expected the amd64 image, got %+v", artifacts[0])
		}
	})

	t.Run("IgnoresADigestThatOnlyChartYAMLNames", func(t *testing.T) {
		// Given a chart whose annotations name a digest that no template uses
		r := setupRegistry(t)
		digest, children := r.pushIndex("app", "1.0", "amd64", "arm64")
		chart, _ := r.pushChart("parent", "1.0.0",
			chartArchive(t, "parent", "1.0.0", map[string]string{"README.md": digest}))
		request := requestFor(t, []inventory.Entry{chart, r.image("app", "1.0", "")})

		// When the layout is saved
		artifacts, err := save(request)

		// Then the image has one CPU type
		must(t, err)
		if artifacts[0].Digest != children["amd64"] {
			t.Errorf("expected the amd64 image, got %+v", artifacts[0])
		}
	})

	t.Run("RejectsTwoChartsWithTheSameNameAndVersion", func(t *testing.T) {
		// Given two repositories that have different charts of one name and version
		first := chartRepository(t, map[string][]byte{"app": chartArchive(t, "app", "1.0.0", nil)}, "1.0.0")
		second := chartRepository(t,
			map[string][]byte{"app": chartArchive(t, "app", "1.0.0", map[string]string{"values.yaml": "a: 1"})}, "1.0.0")
		request := requestFor(t, []inventory.Entry{httpChart(first, "app", "1.0.0"), httpChart(second, "app", "1.0.0")})

		// When the layout is saved
		_, err := save(request)

		// Then the error names both sources and the directory is not created
		if err == nil || !strings.Contains(err.Error(), first) || !strings.Contains(err.Error(), second) {
			t.Errorf("expected an error that names both repositories, got %v", err)
		}
		assertMissing(t, request.Directory)
	})

	t.Run("RejectsAChartThatIsNotInItsRepository", func(t *testing.T) {
		// Given a version that the repository does not have
		repository := chartRepository(t, map[string][]byte{"app": chartArchive(t, "app", "1.0.0", nil)}, "1.0.0")
		request := requestFor(t, []inventory.Entry{httpChart(repository, "app", "2.0.0")})

		// When the layout is saved
		_, err := save(request)

		// Then the error names the chart
		if err == nil || !strings.Contains(err.Error(), "app:2.0.0") {
			t.Errorf("expected an error that names the chart, got %v", err)
		}
	})

	t.Run("RejectsAChartWithAFileThatIsTooLarge", func(t *testing.T) {
		// Given a chart with a template over the size limit
		r := setupRegistry(t)
		chart, _ := r.pushChart("big", "1.0.0",
			chartArchive(t, "big", "1.0.0", map[string]string{"templates/a.yaml": strings.Repeat("a", 16<<20+1)}))
		request := requestFor(t, []inventory.Entry{chart})

		// When the layout is saved
		_, err := save(request)

		// Then the error names the file
		if err == nil || !strings.Contains(err.Error(), "templates/a.yaml") {
			t.Errorf("expected an error that names the file, got %v", err)
		}
	})

	t.Run("RejectsAGitChart", func(t *testing.T) {
		// Given a chart from a Git repository
		entry := httpChart("https://example.com/repo.git", "app", "1.0.0")
		entry.Transport = inventory.TransportGit
		request := requestFor(t, []inventory.Entry{entry})

		// When the layout is saved
		_, err := save(request)

		// Then the layout refuses it
		if err == nil || !strings.Contains(err.Error(), "cannot go in the bundle") {
			t.Errorf("expected an error, got %v", err)
		}
	})
}
