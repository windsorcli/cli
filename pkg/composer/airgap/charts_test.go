package airgap_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/artifact"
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
		if pinned.Digest != digest || !slices.Equal(pinned.PinnedBy, []string{"parent:1.0.0"}) || pinned.ExtraSize <= 0 {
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

	for label, files := range map[string]map[string]string{
		"IgnoresADigestThatOnlyChartYAMLNames": {"README.md": "no pin"},
		"IgnoresADigestThatOnlyADocumentNames": {"README.md": "DIGEST"},
	} {
		t.Run(label, func(t *testing.T) {
			// Given a chart that names a digest only where Helm renders nothing
			r := setupRegistry(t)
			digest, children := r.pushIndex("app", "1.0", "amd64", "arm64")
			if label == "IgnoresADigestThatOnlyChartYAMLNames" {
				files["Chart.yaml"] = "name: parent\nversion: 1.0.0\nannotations:\n  images: app@" + digest + "\n"
			} else {
				files["README.md"] = digest
			}
			chart, _ := r.pushChart("parent", "1.0.0", chartArchive(t, "parent", "1.0.0", files))
			request := requestFor(t, []inventory.Entry{chart, r.image("app", "1.0", "")})

			// When the layout is saved
			artifacts, err := save(request)

			// Then the image has one CPU type
			must(t, err)
			if artifacts[0].Digest != children["amd64"] {
				t.Errorf("expected the amd64 image, got %+v", artifacts[0])
			}
		})
	}

	t.Run("FindsAPinInAFileThatATemplateReads", func(t *testing.T) {
		// Given a chart that keeps its image digest in files/ and in crds/
		for _, file := range []string{"files/daemonset.yaml", "crds/a.yaml"} {
			r := setupRegistry(t)
			digest, _ := r.pushIndex("app", "1.0", "amd64", "arm64")
			chart, _ := r.pushChart("parent", "1.0.0",
				chartArchive(t, "parent", "1.0.0", map[string]string{file: "image: app@" + digest}))
			request := requestFor(t, []inventory.Entry{chart, r.image("app", "1.0", "")})

			// When the layout is saved
			artifacts, err := save(request)

			// Then the image keeps its index
			must(t, err)
			if artifacts[0].Digest != digest {
				t.Errorf("expected the index for %s, got %+v", file, artifacts[0])
			}
		}
	})

	t.Run("IgnoresAFileInChartsThatHelmDoesNotInstall", func(t *testing.T) {
		// Given metadata of macOS next to a subchart, and a data file in a charts directory of a subchart
		r := setupRegistry(t)
		chart, _ := r.pushChart("parent", "1.0.0", chartArchive(t, "parent", "1.0.0", map[string]string{
			"charts/._sub-1.0.0.tgz": "not gzip", "charts/sub/files/charts/data.tgz": "not gzip",
		}))

		// When the layout is saved
		_, err := save(requestFor(t, []inventory.Entry{chart}))

		// Then the save passes
		must(t, err)
	})

	t.Run("KeepsTheIndexWhenTwoChartsPinTheImageAndABlueprintNamesItByDigest", func(t *testing.T) {
		// Given two charts that pin one image, and one blueprint override
		r := setupRegistry(t)
		digest, _ := r.pushIndex("app", "1.0", "amd64", "arm64")
		files := map[string]string{"values.yaml": "digest: " + digest}
		first, _ := r.pushChart("first", "1.0.0", chartArchive(t, "first", "1.0.0", files))
		second, _ := r.pushChart("second", "1.0.0", chartArchive(t, "second", "1.0.0", files))
		request := requestFor(t, []inventory.Entry{first, second, r.image("app", "1.0", digest)})

		// When the layout is saved
		artifacts, err := save(request)

		// Then the index stays, because the override can belong to only one chart
		must(t, err)
		if artifacts[0].Digest != digest || len(artifacts[0].PinnedBy) != 2 {
			t.Errorf("expected the index that two charts pin, got %+v", artifacts[0])
		}
	})

	t.Run("SavesTheDigestThatAChartPinsWhenTheTagHasMoved", func(t *testing.T) {
		// Given a chart that pins an old digest of app:1.0, and a tag that now names another index
		r := setupRegistry(t)
		old, _ := r.pushIndex("app", "1.0", "amd64", "arm64")
		current, children := r.pushIndex("app", "1.0", "amd64", "s390x")
		values := "image:\n  registry: " + r.host + "\n  repository: app\n  tag: \"1.0\"\n  digest: " + old + "\n"
		chart, _ := r.pushChart("parent", "1.0.0",
			chartArchive(t, "parent", "1.0.0", map[string]string{"values.yaml": values}))
		request := requestFor(t, []inventory.Entry{chart, r.image("app", "1.0", "")})

		// When the layout is saved
		artifacts, err := save(request)

		// Then the layout has the image of the tag and the index that the chart pins
		must(t, err)
		if current == old || artifacts[0].Digest != children["amd64"] || artifacts[1].Digest != old ||
			artifacts[1].Note() == "" {
			t.Errorf("expected the current image and the pinned index, got %+v", artifacts)
		}
	})

	t.Run("SkipsAnOldDigestThatABlueprintOverrides", func(t *testing.T) {
		// Given a chart that pins a digest for another tag than the blueprint uses
		r := setupRegistry(t)
		old, _ := r.pushIndex("app", "0.9", "amd64")
		_, _ = r.pushIndex("app", "1.0", "arm64", "amd64")
		chart, _ := r.pushChart("parent", "1.0.0", chartArchive(t, "parent", "1.0.0",
			map[string]string{"templates/a.yaml": "image: " + r.host + "/app:0.9@" + old}))

		// When the layout is saved
		artifacts, err := save(requestFor(t, []inventory.Entry{chart, r.image("app", "1.0", "")}))

		// Then the bundle holds only the image of the blueprint
		must(t, err)
		if len(artifacts) != 2 {
			t.Errorf("expected the image and the chart, got %+v", artifacts)
		}
	})

	t.Run("SkipsTheManifestOfAnotherCPUTypeOfTheSameTag", func(t *testing.T) {
		// Given a chart that pins the arm64 manifest of app:1.0
		r := setupRegistry(t)
		_, children := r.pushIndex("app", "1.0", "arm64", "amd64")
		chart, _ := r.pushChart("parent", "1.0.0", chartArchive(t, "parent", "1.0.0",
			map[string]string{"templates/a.yaml": "image: " + r.host + "/app:1.0@" + children["arm64"]}))

		// When the layout is saved for amd64
		artifacts, err := save(requestFor(t, []inventory.Entry{chart, r.image("app", "1.0", "")}))

		// Then the save passes with the amd64 image
		must(t, err)
		if len(artifacts) != 2 || artifacts[0].Digest != children["amd64"] {
			t.Errorf("expected the amd64 image and the chart, got %+v", artifacts)
		}
	})

	t.Run("FailsWhenTheRegistryDoesNotHaveAPinnedDigest", func(t *testing.T) {
		// Given a chart that pins a digest that the registry does not have
		r := setupRegistry(t)
		_, _ = r.pushIndex("app", "1.0", "amd64")
		missing := "sha256:" + strings.Repeat("a", 64)
		chart, _ := r.pushChart("parent", "1.0.0", chartArchive(t, "parent", "1.0.0",
			map[string]string{"templates/a.yaml": "image: " + r.host + "/app:1.0@" + missing}))

		// When the layout is saved
		_, err := save(requestFor(t, []inventory.Entry{chart, r.image("app", "1.0", "")}))

		// Then the error names the image and the digest
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("expected an error with the digest, got %v", err)
		}
	})

	t.Run("ReadsAPinnedChartByItsDigest", func(t *testing.T) {
		// Given a chart tag that moved after the blueprint pinned it
		r := setupRegistry(t)
		_, digest := r.pushChart("app", "1.0.0", chartArchive(t, "app", "1.0.0", nil))
		entry, moved := r.pushChart("app", "1.0.0", chartArchive(t, "app", "1.0.0", map[string]string{"a": "b"}))
		entry.Digest = digest

		// When the layout is saved
		artifacts, err := save(requestFor(t, []inventory.Entry{entry}))

		// Then the layout has the pinned chart
		must(t, err)
		if moved == digest || artifacts[0].Digest != digest {
			t.Errorf("expected the digest %s, got %+v", digest, artifacts)
		}
	})

	t.Run("RejectsAnHTTPChartWithAnotherDigestThanTheBlueprintPins", func(t *testing.T) {
		// Given a pin that the archive does not have
		repository := chartRepository(t, map[string][]byte{"app": chartArchive(t, "app", "1.0.0", nil)}, "1.0.0")
		entry := httpChart(repository, "app", "1.0.0")
		entry.Digest = "sha256:" + strings.Repeat("a", 64)

		// When the layout is saved
		_, err := save(requestFor(t, []inventory.Entry{entry}))

		// Then the error names the pin
		if err == nil || !strings.Contains(err.Error(), entry.Digest) {
			t.Errorf("expected an error with the pin, got %v", err)
		}
	})

	t.Run("RejectsAChartWhoseChartYAMLDiffersFromTheTag", func(t *testing.T) {
		// Given a tag v1.0.0 for a chart whose version is 1.0.0
		r := setupRegistry(t)
		entry, _ := r.pushChart("app", "v1.0.0", chartArchive(t, "app", "1.0.0", nil))

		// When the layout is saved
		_, err := save(requestFor(t, []inventory.Entry{entry}))

		// Then the error names both versions
		if err == nil || !strings.Contains(err.Error(), "app:1.0.0") || !strings.Contains(err.Error(), "v1.0.0") {
			t.Errorf("expected an error with both versions, got %v", err)
		}
	})

	t.Run("SavesOneArchiveFromTwoPlacesOneTime", func(t *testing.T) {
		// Given the same archive in an OCI registry and in an HTTP repository
		r := setupRegistry(t)
		archive := chartArchive(t, "app", "1.0.0", nil)
		oci, digest := r.pushChart("app", "1.0.0", archive)
		repository := chartRepository(t, map[string][]byte{"app": archive}, "1.0.0")

		// When the layout is saved
		artifacts, err := save(requestFor(t, []inventory.Entry{httpChart(repository, "app", "1.0.0"), oci}))

		// Then the layout has the OCI chart only
		must(t, err)
		if len(artifacts) != 1 || artifacts[0].Digest != digest {
			t.Errorf("expected the OCI chart, got %+v", artifacts)
		}
	})

	t.Run("WritesTheConfigWithTheFieldTypesOfHelm", func(t *testing.T) {
		// Given an HTTP chart whose appVersion and annotation are numbers
		chart := chartArchive(t, "app", "1.0.0", map[string]string{
			"Chart.yaml": "name: app\nversion: 1.0.0\nappVersion: 1.10\nannotations:\n  a: true\n",
		})
		repository := chartRepository(t, map[string][]byte{"app": chart}, "1.0.0")
		request := requestFor(t, []inventory.Entry{httpChart(repository, "app", "1.0.0")})

		// When the layout is saved
		_, err := save(request)

		// Then the config has strings
		must(t, err)
		path, err := layout.FromPath(request.Directory)
		must(t, err)
		image, err := path.Image(savedIndex(t, request.Directory).Manifests[0].Digest)
		must(t, err)
		config, err := image.RawConfigFile()
		must(t, err)
		var metadata struct {
			AppVersion  string
			Annotations map[string]string
		}
		must(t, json.Unmarshal(config, &metadata))
		if metadata.AppVersion == "" || metadata.Annotations["a"] != "true" {
			t.Errorf("expected strings, got %s", config)
		}
	})

	t.Run("ReportsAPermanentDownloadErrorAtOnce", func(t *testing.T) {
		// Given a repository that does not have its index
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(server.Close)

		// When the layout is saved
		_, err := save(requestFor(t, []inventory.Entry{httpChart(server.URL, "app", "1.0.0")}))

		// Then one request was made
		if err == nil || requests.Load() != 1 {
			t.Errorf("expected one request and an error, got %d and %v", requests.Load(), err)
		}
	})

	t.Run("StopsAnHTTPDownloadWhenTheCallIsCancelled", func(t *testing.T) {
		// Given a repository that sends nothing
		release := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			cancel()
			<-release
		}))
		t.Cleanup(server.Close)
		t.Cleanup(func() { close(release) })
		writer := airgap.NewLayoutWriter(artifact.NewRegistryClient(nil))

		// When the layout is saved
		_, err := writer.Save(ctx, requestFor(t, []inventory.Entry{httpChart(server.URL, "app", "1.0.0")}))

		// Then the call stops with the cancellation
		if !errors.Is(err, context.Canceled) {
			t.Errorf("expected a cancelled error, got %v", err)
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
