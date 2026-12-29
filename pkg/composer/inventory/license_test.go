// The license tests check which license each component of a BOM gets, and where windsor reads it.
// They use a local registry and a local Helm repository, so that no test needs a network.
// The tests of the BOM writer use a fake lookup that records each call.
// Each fixture uses invented artifact names.

package inventory_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Test Setup
// =============================================================================

// Annotation and label keys that declare a license.
const (
	imageLicenseKey = "org.opencontainers.image.licenses"
	chartLicenseKey = "artifacthub.io/license"
)

// fakeLicenses returns the license of an entry by its reference, and records each reference that it reads.
type fakeLicenses struct {
	fakeDigests
}

// License returns the license of the reference and version of e, or an empty string when it has none.
func (f *fakeLicenses) License(e inventory.Entry) (string, error) {
	license, _ := f.Digest(e)
	return license, f.err
}

// labeledImage returns an image whose config has the license label. An empty license gives no label.
func labeledImage(t *testing.T, license string) v1.Image {
	t.Helper()
	labels := map[string]string{}
	if license != "" {
		labels[imageLicenseKey] = license
	}
	img, err := mutate.Config(empty.Image, v1.Config{Labels: labels})
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// licensesOf returns the license text of each component in data, by package URL, and that of the metadata
// component by its name. The text starts with the CycloneDX field that holds the license.
func licensesOf(t *testing.T, data []byte) map[string]string {
	t.Helper()
	type component struct {
		Name     string `json:"name"`
		Purl     string `json:"purl"`
		Licenses []struct {
			Expression string `json:"expression"`
			License    struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"license"`
		} `json:"licenses"`
	}
	var bom struct {
		Metadata struct {
			Component component `json:"component"`
		} `json:"metadata"`
		Components []component `json:"components"`
	}
	if err := json.Unmarshal(data, &bom); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string)
	for _, c := range append(bom.Components, bom.Metadata.Component) {
		key := c.Purl
		if key == "" {
			key = c.Name
		}
		var texts []string
		for _, l := range c.Licenses {
			switch {
			case l.Expression != "":
				texts = append(texts, "expression "+l.Expression)
			case l.License.ID != "":
				texts = append(texts, "id "+l.License.ID)
			default:
				texts = append(texts, "name "+l.License.Name)
			}
		}
		out[key] = strings.Join(texts, ", ")
	}
	return out
}

// expectLicenses fails the test when a license in want is not the license in got.
func expectLicenses(t *testing.T, got, want map[string]string) {
	t.Helper()
	for key, license := range want {
		if got[key] != license {
			t.Errorf("expected %q for %s, got %q", license, key, got[key])
		}
	}
}

// busyboxTag is the tag of the image that busyboxPurl names.
var busyboxTag = artifact.ArtifactTag{Type: artifact.ArtifactTagImage, Name: "busybox", Version: "1.37", File: "a.yaml", Line: 1}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestRegistryDigests_License(t *testing.T) {
	t.Run("ReadsTheConfigLabelOfAnImage", func(t *testing.T) {
		// Given an image with a license label
		ref := startRegistry(t) + "/example/app"
		pushImage(t, ref+":1.0.0", labeledImage(t, " MIT "))

		// When its license is read
		got, err := inventory.NewRegistryDigests().License(inventory.Entry{Kind: inventory.KindImage,
			Transport: inventory.TransportOCI, Reference: ref, Version: "1.0.0"})

		// Then it is the label with no space around it
		if err != nil || got != "MIT" {
			t.Errorf("expected MIT, got %q, %v", got, err)
		}
	})

	t.Run("PrefersTheIndexThenTheManifestThenTheConfig", func(t *testing.T) {
		// Given two indexes of an image that declares a license in its manifest and in its config
		ref := startRegistry(t) + "/example/app"
		img := mutate.Annotations(labeledImage(t, "MIT"), map[string]string{imageLicenseKey: "Apache-2.0"}).(v1.Image)
		index := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: img,
			Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}})
		pushIndex(t, ref+":plain", index)
		annotated := mutate.Annotations(index, map[string]string{imageLicenseKey: "BSD-3-Clause"}).(v1.ImageIndex)
		pushIndex(t, ref+":annotated", annotated)

		for version, want := range map[string]string{"plain": "Apache-2.0", "annotated": "BSD-3-Clause"} {
			// When the license of each index is read
			got, err := inventory.NewRegistryDigests().License(inventory.Entry{Kind: inventory.KindImage,
				Transport: inventory.TransportOCI, Reference: ref, Version: version})

			// Then the outermost document gives it
			if err != nil || got != want {
				t.Errorf("%s: expected %s, got %q, %v", version, want, got, err)
			}
		}
	})

	t.Run("ReadsAnIndexWithNoAmd64Image", func(t *testing.T) {
		// Given an index with an attestation and an arm64 image that has a license label
		ref := startRegistry(t) + "/example/app"
		pushIndex(t, ref+":1.0.0", mutate.AppendManifests(empty.Index,
			mutate.IndexAddendum{Add: labeledImage(t, "GPL-3.0-only"),
				Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "unknown", Architecture: "unknown"}}},
			mutate.IndexAddendum{Add: labeledImage(t, "MIT"),
				Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}}}))

		// When its license is read
		got, err := inventory.NewRegistryDigests().License(inventory.Entry{Kind: inventory.KindImage,
			Transport: inventory.TransportOCI, Reference: ref, Version: "1.0.0"})

		// Then it is the label of the arm64 image
		if err != nil || got != "MIT" {
			t.Errorf("expected MIT, got %q, %v", got, err)
		}
	})

	t.Run("PrefersTheAmd64ImageOfAnIndex", func(t *testing.T) {
		// Given an index whose arm64 image comes before its amd64 image
		ref := startRegistry(t) + "/example/app"
		pushIndex(t, ref+":1.0.0", mutate.AppendManifests(empty.Index,
			mutate.IndexAddendum{Add: labeledImage(t, "MIT"),
				Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}}},
			mutate.IndexAddendum{Add: labeledImage(t, "Apache-2.0"),
				Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}}))

		// When its license is read
		got, err := inventory.NewRegistryDigests().License(inventory.Entry{Kind: inventory.KindImage,
			Transport: inventory.TransportOCI, Reference: ref, Version: "1.0.0"})

		// Then it is the label of the amd64 image
		if err != nil || got != "Apache-2.0" {
			t.Errorf("expected Apache-2.0, got %q, %v", got, err)
		}
	})

	t.Run("ReportsAnIndexWithNoImage", func(t *testing.T) {
		// Given an index with no image
		ref := startRegistry(t) + "/example/app"
		pushIndex(t, ref+":1.0.0", empty.Index)

		// When its license is read
		_, err := inventory.NewRegistryDigests().License(inventory.Entry{Kind: inventory.KindImage,
			Transport: inventory.TransportOCI, Reference: ref, Version: "1.0.0"})

		// Then the error says that the index has no image
		if err == nil || !strings.Contains(err.Error(), "the index has no image") {
			t.Errorf("expected an error for an index with no image, got %v", err)
		}
	})

	t.Run("ReadsThePinnedDigestAndNotTheTag", func(t *testing.T) {
		// Given a tag that moved to an image with another license
		ref := startRegistry(t) + "/example/app"
		digest := pushImage(t, ref+":1.0.0", labeledImage(t, "MIT"))
		pushImage(t, ref+":1.0.0", labeledImage(t, "GPL-3.0-only"))

		// When the license of the first digest is read
		got, err := inventory.NewRegistryDigests().License(inventory.Entry{Kind: inventory.KindImage,
			Transport: inventory.TransportOCI, Reference: ref, Version: "1.0.0", Digest: digest})

		// Then it is the license of the first image
		if err != nil || got != "MIT" {
			t.Errorf("expected MIT, got %q, %v", got, err)
		}
	})

	t.Run("ReadsTheAnnotationOfAnHTTPChart", func(t *testing.T) {
		// Given a Helm repository whose index declares a license for one of two versions
		url, _ := startChartRepo(t, map[string]string{"/index.yaml": "apiVersion: v1\nentries:\n  app:\n" +
			"    - {version: 1.0.0, urls: [app-1.0.0.tgz], annotations: {" + chartLicenseKey + ": Apache-2.0}}\n" +
			"    - {version: 2.0.0, urls: [app-2.0.0.tgz]}\n"})
		lookup := inventory.NewRegistryDigests()

		for version, want := range map[string]string{"1.0.0": "Apache-2.0", "2.0.0": ""} {
			// When the license of each version is read
			got, err := lookup.License(inventory.Entry{Kind: inventory.KindChart,
				Transport: inventory.TransportHTTP, Reference: url, Name: "app", Version: version})

			// Then only the first version has one
			if err != nil || got != want {
				t.Errorf("%s: expected %q, got %q, %v", version, want, got, err)
			}
		}
	})

	t.Run("ReadsEachArtifactOnce", func(t *testing.T) {
		// Given a lookup that has read an image, and a registry that no longer has the image
		ref := startRegistry(t) + "/example/app"
		digest := pushImage(t, ref+":1.0.0", labeledImage(t, "MIT"))
		entry := inventory.Entry{Kind: inventory.KindImage, Transport: inventory.TransportOCI, Reference: ref, Version: "1.0.0"}
		lookup := inventory.NewRegistryDigests()
		if _, err := lookup.License(entry); err != nil {
			t.Fatal(err)
		}
		for _, target := range []string{ref + ":1.0.0", ref + "@" + digest} {
			parsed, err := name.ParseReference(target)
			if err != nil {
				t.Fatal(err)
			}
			if err := remote.Delete(parsed); err != nil {
				t.Fatal(err)
			}
		}

		// When the license is read again
		got, err := lookup.License(entry)

		// Then the lookup gives the first result
		if err != nil || got != "MIT" {
			t.Errorf("expected MIT, got %q, %v", got, err)
		}
	})

	t.Run("ReturnsErrorForAMissingImage", func(t *testing.T) {
		// Given a registry with no images
		ref := startRegistry(t) + "/example/app"

		// When the license of an image is read
		_, err := inventory.NewRegistryDigests().License(inventory.Entry{Kind: inventory.KindImage,
			Transport: inventory.TransportOCI, Reference: ref, Version: "1.0.0"})

		// Then the error names the image
		if err == nil || !strings.Contains(err.Error(), "/example/app:1.0.0") {
			t.Errorf("expected an error that names the image, got %v", err)
		}
	})
}

func TestDeclaredLicense(t *testing.T) {
	documents := map[string]struct {
		document string
		want     string
	}{
		"ImageAnnotation": {`{"annotations":{"org.opencontainers.image.licenses":"MIT"}}`, "MIT"},
		"ChartAnnotation": {`{"annotations":{"artifacthub.io/license":"MIT"}}`, "MIT"},
		"ConfigLabel":     {`{"config":{"Labels":{"org.opencontainers.image.licenses":"MIT"}}}`, "MIT"},
		"Descriptor":      {`{"config":{"mediaType":"application/json","size":2}}`, ""},
		"NoAssertion":     {`{"annotations":{"org.opencontainers.image.licenses":"NOASSERTION"}}`, ""},
		"OtherFormat":     {`apiVersion: v2`, ""},
	}
	for title, tc := range documents {
		t.Run(title, func(t *testing.T) {
			// Given a document
			// When its license is read
			got := inventory.DeclaredLicense([]byte(tc.document))

			// Then it is the license that the document declares
			if got != tc.want {
				t.Errorf("expected %q, got %q", tc.want, got)
			}
		})
	}
}

func TestCycloneDX_Licenses(t *testing.T) {
	t.Run("WritesAnIdAnExpressionANameOrNoAssertion", func(t *testing.T) {
		texts := map[string]string{
			"MIT":               "id MIT",
			"apache-2.0":        "id Apache-2.0",
			"MIT OR Apache-2.0": "expression MIT OR Apache-2.0",
			"GPL-2.0-only WITH Classpath-exception-2.0": "expression GPL-2.0-only WITH Classpath-exception-2.0",
			"Apache License 2.0":                        "name Apache License 2.0",
			"":                                          "name NOASSERTION",
		}
		for text, want := range texts {
			// Given an image that declares the text
			tree := inventory.SourceTree{Artifacts: []inventory.Entry{{Kind: inventory.KindImage,
				Transport: inventory.TransportOCI, Reference: "docker.io/library/busybox", Version: "1.37", License: text}}}

			// When the BOM is written
			data, err := inventory.CycloneDX(tree, "", "")
			if err != nil {
				t.Fatal(err)
			}

			// Then the component has the matching CycloneDX field
			expectLicenses(t, licensesOf(t, data), map[string]string{busyboxPurl: want})
		}
	})

	t.Run("KeepsTheKnownLicenseOfADuplicate", func(t *testing.T) {
		// Given one image with no license in the blueprint, and with a license in a source
		image := inventory.Entry{Kind: inventory.KindImage, Transport: inventory.TransportOCI,
			Reference: "docker.io/library/busybox", Version: "1.37"}
		licensed := image
		licensed.License = "MIT"
		tree := inventory.SourceTree{Artifacts: []inventory.Entry{image},
			Sources: []inventory.SourceTree{{Name: "core", Artifacts: []inventory.Entry{licensed}}}}

		// When the BOM is written
		data, err := inventory.CycloneDX(tree, "", "")
		if err != nil {
			t.Fatal(err)
		}

		// Then its one component has the license
		expectLicenses(t, licensesOf(t, data), map[string]string{busyboxPurl: "id MIT"})
	})
}

func TestBundleBOMWriter_Licenses(t *testing.T) {
	t.Run("WritesTheLicenseOfTheBlueprintAndOfEachImage", func(t *testing.T) {
		// Given two uses of an image that declares a license
		var pulled []string
		lookup := &fakeLicenses{fakeDigests{digests: map[string]string{"docker.io/library/busybox:1.37": "MIT"}}}
		writer := inventory.BundleBOMWriter(bundleBuilder(nil, &pulled), nil, lookup)
		again := busyboxTag
		again.File = "b.yaml"

		// When the BOM of a blueprint with a license is written
		data, err := writer(artifact.BlueprintMetadataInput{Name: "app", Version: "v1.0.0", License: "Apache-2.0"},
			[]artifact.ArtifactTag{busyboxTag, again}, nil)
		if err != nil {
			t.Fatal(err)
		}

		// Then the BOM has both licenses, and the lookup reads the image once
		expectLicenses(t, licensesOf(t, data), map[string]string{"app": "id Apache-2.0", busyboxPurl: "id MIT"})
		if calls := lookup.sortedCalls(); len(calls) != 1 {
			t.Errorf("expected one read, got %v", calls)
		}
	})

	t.Run("UsesTheLicensesOfASourceBOM", func(t *testing.T) {
		// Given a cached source with a license in metadata.yaml, and a BOM that has a license for its image
		sourceBOM, err := inventory.CycloneDX(inventory.SourceTree{Artifacts: []inventory.Entry{{
			Kind: inventory.KindImage, Transport: inventory.TransportOCI, Reference: "docker.io/library/busybox",
			Version: "1.37", License: "MIT"}}}, "core", "v0.9.0")
		if err != nil {
			t.Fatal(err)
		}
		core := t.TempDir()
		writeArtifactTar(t, core, map[string]string{artifact.BOMFileName: string(sourceBOM)})
		if err := os.WriteFile(filepath.Join(core, "metadata.yaml"), []byte("license: MPL-2.0\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var pulled []string
		lookup := &fakeLicenses{}
		writer := inventory.BundleBOMWriter(bundleBuilder(map[string]string{"core": core}, &pulled), nil, lookup)

		// When the BOM of a blueprint with that source is written
		data, err := writer(artifact.BlueprintMetadataInput{Name: "app", Version: "v1.0.0"}, nil,
			[]byte("sources:\n  - name: core\n    url: oci://ghcr.io/windsorcli/core:v0.9.0\n"))
		if err != nil {
			t.Fatal(err)
		}

		// Then the source and its image have a license, and the lookup reads nothing
		expectLicenses(t, licensesOf(t, data), map[string]string{
			"app": "name NOASSERTION", corePurl: "id MPL-2.0", busyboxPurl: "id MIT"})
		if calls := lookup.sortedCalls(); len(calls) != 0 {
			t.Errorf("expected no read, got %v", calls)
		}
	})

	t.Run("WritesTheBOMWhenALicenseReadFails", func(t *testing.T) {
		// Given a lookup that fails
		var pulled []string
		lookup := &fakeLicenses{fakeDigests{err: errors.New("offline")}}
		writer := inventory.BundleBOMWriter(bundleBuilder(nil, &pulled), nil, lookup)

		// When the BOM is written
		data, err := writer(artifact.BlueprintMetadataInput{Name: "app"}, []artifact.ArtifactTag{busyboxTag}, nil)

		// Then the component has an unknown license
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		expectLicenses(t, licensesOf(t, data), map[string]string{busyboxPurl: "name NOASSERTION"})
	})
}

func TestResolveLicenses(t *testing.T) {
	t.Run("ReadsOnlyExactChartsAndImages", func(t *testing.T) {
		// Given an image, a version range, a file and an image with a license
		image := inventory.Entry{Kind: inventory.KindImage, Transport: inventory.TransportOCI,
			Reference: "registry.example.com/app", Version: "1.0.0"}
		licensed := image
		licensed.Reference, licensed.License = "registry.example.com/licensed", "MIT"
		tree := inventory.SourceTree{Artifacts: []inventory.Entry{image, licensed,
			{Kind: inventory.KindChart, Transport: inventory.TransportHTTP, Reference: "https://example.com", Name: "app", Version: "1.x"},
			{Kind: inventory.KindFile, Transport: inventory.TransportHTTP, Reference: "https://example.com/a.iso", Version: "v1"}}}
		lookup := &fakeLicenses{fakeDigests{digests: map[string]string{"registry.example.com/app:1.0.0": "Apache-2.0"}}}

		// When the licenses are resolved
		got, errs := inventory.ResolveLicenses(tree, lookup)

		// Then the lookup reads one image, and the input keeps its value
		if len(errs) != 0 || len(lookup.calls) != 1 {
			t.Errorf("expected one read and no error, got %v, %v", lookup.calls, errs)
		}
		if got.Artifacts[0].License != "Apache-2.0" || got.Artifacts[1].License != "MIT" || tree.Artifacts[0].License != "" {
			t.Errorf("unexpected licenses: %+v", got.Artifacts)
		}
	})

	t.Run("NamesEachArtifactThatFails", func(t *testing.T) {
		// Given two images and a lookup that fails
		tree := inventory.SourceTree{Artifacts: []inventory.Entry{
			{Kind: inventory.KindImage, Transport: inventory.TransportOCI, Reference: "registry.example.com/a", Version: "1.0.0"},
			{Kind: inventory.KindImage, Transport: inventory.TransportOCI, Reference: "registry.example.com/b", Version: "1.0.0"}}}

		// When the licenses are resolved
		_, errs := inventory.ResolveLicenses(tree, &fakeLicenses{fakeDigests{err: errors.New("offline")}})

		// Then there is one error for each image
		if text := errors.Join(errs...); len(errs) != 2 || !strings.Contains(text.Error(), "registry.example.com/a") ||
			!strings.Contains(text.Error(), "registry.example.com/b") {
			t.Errorf("expected an error for each image, got %v", errs)
		}
	})
}

func TestBaseLister_List_Licenses(t *testing.T) {
	t.Run("GivesTheLicensesOfACachedSource", func(t *testing.T) {
		// Given a cached source that tags one image, with a BOM that has the license and the digest of the image
		m := setupMocks(t)
		core := t.TempDir()
		m.runtime.ProjectRoot = t.TempDir()
		m.artifactBuilder.GetCacheDirFunc = func(registry, repository, tag string) (string, error) { return core, nil }
		sourceBOM, err := inventory.CycloneDX(inventory.SourceTree{Artifacts: []inventory.Entry{{
			Kind: inventory.KindImage, Transport: inventory.TransportOCI, Reference: "docker.io/library/busybox",
			Version: "1.37", Digest: "sha256:" + baseDigestHex, License: "MIT"}}}, "core", "v0.9.0")
		if err != nil {
			t.Fatal(err)
		}
		writeArtifactTar(t, core, map[string]string{artifact.BOMFileName: string(sourceBOM)})
		writeFile(t, core, "metadata.yaml", "license: MPL-2.0\n")
		writeFile(t, core, "kustomize/app/values.yaml", "image: docker.io/library/busybox:1.37 # artifact: type=image\n")
		blueprint := &blueprintv1alpha1.Blueprint{
			Sources:        []blueprintv1alpha1.Source{{Name: "core", Url: "oci://ghcr.io/windsorcli/core:v0.9.0"}},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "app", Source: "core"}},
		}

		// When the artifacts are listed and written as a BOM
		result, err := inventory.NewLister(m.runtime, m.artifactBuilder).List(blueprint, inventory.Options{})
		if err != nil {
			t.Fatal(err)
		}
		data, err := inventory.CycloneDX(result.Tree, "", "")
		if err != nil {
			t.Fatal(err)
		}

		// Then the source and its image have a license, with no note
		expectLicenses(t, licensesOf(t, data), map[string]string{corePurl: "id MPL-2.0", busyboxPurl: "id MIT"})
		if len(result.Notes) != 0 {
			t.Errorf("expected no notes, got %v", result.Notes)
		}
	})
}
