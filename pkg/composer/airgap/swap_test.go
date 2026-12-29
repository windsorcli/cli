package airgap_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Test Setup
// =============================================================================

// pushArchive pushes an artifact of kind with one layer that has files, and returns its entry with its digest.
func (u *upstream) pushArchive(
	t *testing.T, kind inventory.Kind, repository string, files map[string]string,
) inventory.Entry {
	t.Helper()
	return u.pushLayer(t, kind, repository, tarball(t, files))
}

// pushLayer pushes an artifact of kind with archive as its layer, and returns its entry with its digest.
func (u *upstream) pushLayer(
	t *testing.T, kind inventory.Kind, repository string, archive []byte,
) inventory.Entry {
	t.Helper()
	layer := static.NewLayer(archive, types.MediaType("application/vnd.oci.image.layer.v1.tar+gzip"))
	img, err := mutate.AppendLayers(mutate.MediaType(empty.Image, types.OCIManifestSchema1), layer)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(u.reference(t, repository, "v1.0.0"), img); err != nil {
		t.Fatal(err)
	}
	entry := ociEntry(kind, u.registry+"/"+repository, "v1.0.0")
	entry.Digest = u.digest(t, repository, "v1.0.0")
	return entry
}

// digest returns the digest of a tag of the registry.
func (u *upstream) digest(t *testing.T, repository, tag string) string {
	t.Helper()
	descriptor, err := remote.Head(u.reference(t, repository, tag))
	if err != nil {
		t.Fatal(err)
	}
	return descriptor.Digest.String()
}

// pinnedIndex pushes an image for amd64 and arm64, and returns its entry with the digest of the index.
func (u *upstream) pinnedIndex(t *testing.T, repository string) (inventory.Entry, map[string]string) {
	t.Helper()
	entry, children := u.pushIndex(t, repository, "1.0.0", "amd64", "arm64")
	entry.Digest = u.digest(t, repository, "1.0.0")
	return entry, children
}

// sparseArchive returns a gzip archive with one sparse file, sparse.bin, that has 1 MiB of zeros and no data.
func sparseArchive(t *testing.T) []byte {
	t.Helper()
	block := make([]byte, 512)
	fields := map[int]string{
		0: "sparse.bin", 100: "0000644\x00", 108: "0000000\x00", 116: "0000000\x00", 124: "00000000000\x00",
		136: "00000000000\x00", 148: "        ", 156: "S", 257: "ustar  \x00",
		386: "00004000000\x00", 398: "00000000000\x00", 483: "00004000000\x00",
	}
	for offset, value := range fields {
		copy(block[offset:], value)
	}
	sum := 0
	for _, value := range block {
		sum += int(value)
	}
	copy(block[148:], fmt.Sprintf("%06o\x00 ", sum))
	var output bytes.Buffer
	compressor := gzip.NewWriter(&output)
	if _, err := compressor.Write(append(block, make([]byte, 1024)...)); err != nil {
		t.Fatal(err)
	}
	if err := compressor.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

// artifact returns the artifact of summary for the reference of entry.
func artifact(t *testing.T, summary *airgap.Summary, entry inventory.Entry) airgap.Artifact {
	t.Helper()
	for _, a := range summary.Manifest.Artifacts {
		if a.Reference == entry.Reference {
			return a
		}
	}
	t.Fatalf("Expected %s in the bundle, got %+v", entry.Reference, summary.Manifest.Artifacts)
	return airgap.Artifact{}
}

// tagged returns entry without its digest, as a project that names a blueprint by tag has it.
func tagged(entry inventory.Entry) inventory.Entry {
	entry.Digest = ""
	return entry
}

// buildSource writes the bundle for a project whose only source is blueprint, which names entries.
func (s *site) buildSource(blueprint inventory.Entry, entries ...inventory.Entry) (*airgap.Summary, error) {
	return s.buildTree(inventory.SourceTree{Name: "core", Entry: blueprint, Artifacts: entries},
		append([]inventory.Entry{tagged(blueprint)}, entries...)...)
}

// mustBuildSource writes the bundle for a source and stops the test on an error.
func (s *site) mustBuildSource(
	t *testing.T, blueprint inventory.Entry, entries ...inventory.Entry,
) *airgap.Summary {
	t.Helper()
	summary, err := s.buildSource(blueprint, entries...)
	if err != nil {
		t.Fatalf("Expected no error, got %v", err)
	}
	return summary
}

// buildTree writes the bundle for entries that come from source.
func (s *site) buildTree(source inventory.SourceTree, entries ...inventory.Entry) (*airgap.Summary, error) {
	return s.builder.Build(context.Background(), &inventory.Result{
		Inventory: inventory.Inventory{Context: "site", Artifacts: entries},
		Tree:      inventory.SourceTree{Name: "site", Sources: []inventory.SourceTree{source}},
	}, s.options)
}

// blob returns the content with digest in oci/.
func (s *site) blob(t *testing.T, digest string) []byte {
	t.Helper()
	return s.read(t, "oci/blobs/sha256/"+strings.TrimPrefix(digest, "sha256:"))
}

// unpacked returns the files of the first layer of the artifact with digest.
func (s *site) unpacked(t *testing.T, digest string) map[string]string {
	t.Helper()
	var manifest v1.Manifest
	if err := json.Unmarshal(s.blob(t, digest), &manifest); err != nil {
		t.Fatal(err)
	}
	zipped, err := gzip.NewReader(bytes.NewReader(s.blob(t, manifest.Layers[0].Digest.String())))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	reader := tar.NewReader(zipped)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		files[header.Name] = string(data)
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestBuilder_Build_Swap(t *testing.T) {
	unknown := "sha256:" + strings.Repeat("ab", 32)

	t.Run("WritesTheImageDigestToTheBlueprint", func(t *testing.T) {
		// Given a blueprint that pins an index, and a digest that is not in the bundle
		up, s := startUpstream(t), newSite(t)
		image, children := up.pinnedIndex(t, "example/app")
		core := up.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{
			"values.yaml": "image: app:1.0.0@" + image.Digest + "\nother: " + unknown + "\n",
		})

		// When building the bundle
		summary := s.mustBuildSource(t, core, image)

		// Then the blueprint names the amd64 image, and bundle.json has the digests of the originals
		added := artifact(t, summary, core)
		want := "image: app:1.0.0@" + children["amd64"] + "\nother: " + unknown + "\n"
		if got := s.unpacked(t, added.Digest)["values.yaml"]; got != want {
			t.Errorf("Expected %q, got %q", want, got)
		}
		if added.OriginalDigest != core.Digest || added.Digest == core.Digest || s.hasBlob(core.Digest) {
			t.Errorf("Expected a new digest and the original %s, got %+v", core.Digest, added)
		}
		if got := artifact(t, summary, image); got.Digest != children["amd64"] || got.OriginalDigest != image.Digest {
			t.Errorf("Expected %s from %s, got %+v", children["amd64"], image.Digest, got)
		}
		if s.hasBlob(image.Digest) {
			t.Error("Expected no index in the bundle")
		}
	})

	t.Run("KeepsTheBlueprintThatPinsNoIndex", func(t *testing.T) {
		// Given a blueprint with a digest that is not in the bundle
		up, s := startUpstream(t), newSite(t)
		image, _ := up.pinnedIndex(t, "example/app")
		core := up.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": unknown})

		// When building the bundle
		added := artifact(t, s.mustBuildSource(t, core, image), core)

		// Then the blueprint has its own digest
		if added.Digest != core.Digest || added.OriginalDigest != "" {
			t.Errorf("Expected %s, got %+v", core.Digest, added)
		}
	})

	t.Run("RewritesABlueprintAfterItsSources", func(t *testing.T) {
		// Given a blueprint that pins another blueprint, which pins an index
		up, s := startUpstream(t), newSite(t)
		image, _ := up.pinnedIndex(t, "example/app")
		inner := up.pushArchive(t, inventory.KindBlueprint, "example/core",
			map[string]string{"values.yaml": image.Digest})
		outer := up.pushArchive(t, inventory.KindBlueprint, "example/manager",
			map[string]string{"blueprint.yaml": inner.Digest})

		// When building the bundle with the outer blueprint first
		summary, err := s.buildTree(inventory.SourceTree{Name: "manager", Entry: outer, Sources: []inventory.SourceTree{
			{Name: "core", Entry: inner, Artifacts: []inventory.Entry{image}},
		}}, tagged(outer), inner, image)

		// Then the outer blueprint names the new digest of the inner one
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		got := s.unpacked(t, artifact(t, summary, outer).Digest)["blueprint.yaml"]
		if want := artifact(t, summary, inner).Digest; got != want || got == inner.Digest {
			t.Errorf("Expected %s, got %s", want, got)
		}
	})

	t.Run("KeepsEveryPlatformWithArchAll", func(t *testing.T) {
		// Given a blueprint that pins an index, and a build for all architectures
		up, s := startUpstream(t), newSite(t)
		s.options.Arch = airgap.AllArchitectures
		image, children := up.pinnedIndex(t, "example/app")
		core := up.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": image.Digest})

		// When building the bundle
		summary := s.mustBuildSource(t, core, image)

		// Then every digest is the original
		for _, digest := range []string{image.Digest, children["amd64"], children["arm64"], core.Digest} {
			if !s.hasBlob(digest) {
				t.Errorf("Expected oci/ to have %s", digest)
			}
		}
		if artifact(t, summary, image).OriginalDigest != "" || artifact(t, summary, core).OriginalDigest != "" {
			t.Errorf("Expected no changed digest, got %+v", summary.Manifest.Artifacts)
		}
	})

	t.Run("KeepsEveryPlatformOfAnImageThatTheContextPins", func(t *testing.T) {
		// Given a blueprint and values that name the digest of an index
		up, s := startUpstream(t), newSite(t)
		image, children := up.pinnedIndex(t, "example/app")
		core := up.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": image.Digest})
		writeFile(t, filepath.Join(s.context, "values.yaml"), "image: app@"+image.Digest+"\n")

		// When building the bundle
		summary := s.mustBuildSource(t, core, image)

		// Then the bundle has the index, each image of it, and the original blueprint
		added := artifact(t, summary, image)
		if added.Digest != image.Digest || !s.hasBlob(children["arm64"]) || !s.hasBlob(children["amd64"]) {
			t.Errorf("Expected the whole index %s, got %+v", image.Digest, added)
		}
		if got := artifact(t, summary, core); got.Digest != core.Digest {
			t.Errorf("Expected %s, got %+v", core.Digest, got)
		}
	})

	t.Run("KeepsEveryPlatformOfAnImageThatOnlyAChartPins", func(t *testing.T) {
		// Given an image with a tag and no digest, and a chart that names the digest of its index
		up, s := startUpstream(t), newSite(t)
		image, children := up.pinnedIndex(t, "example/app")
		index := image.Digest
		image.Digest = ""
		chart := up.pushArchive(t, inventory.KindChart, "charts/app", map[string]string{"app/values.yaml": index})

		// When building the bundle
		added := artifact(t, s.mustBuild(t, image, chart), image)

		// Then the bundle has the index and each image of it
		if added.Digest != index || !s.hasBlob(children["arm64"]) {
			t.Errorf("Expected the whole index %s, got %+v", index, added)
		}
	})

	t.Run("GivesOneDigestToEachEntryOfAnImage", func(t *testing.T) {
		// Given a chart that pins an index, and two entries for the image, one with the digest and one without
		up, s := startUpstream(t), newSite(t)
		image, _ := up.pinnedIndex(t, "example/app")
		chart := up.pushArchive(t, inventory.KindChart, "example/chart", map[string]string{"values.yaml": image.Digest})
		core := up.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": image.Digest})
		tagOnly := image
		tagOnly.Digest = ""

		// When building the bundle
		summary := s.mustBuildSource(t, core, chart, image, tagOnly)

		// Then both entries keep the digest of the index
		for _, entry := range summary.Manifest.Artifacts {
			if entry.Kind == inventory.KindImage && entry.Digest != image.Digest {
				t.Errorf("Expected %s, got %+v", image.Digest, entry)
			}
		}
	})

	t.Run("StopsWhenTheContextPinsAChangedBlueprint", func(t *testing.T) {
		// Given a context that names a blueprint by digest, and the blueprint pins an index
		up, s := startUpstream(t), newSite(t)
		image, _ := up.pinnedIndex(t, "example/app")
		core := up.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": image.Digest})
		writeFile(t, filepath.Join(s.context, "blueprint.yaml"), "url: oci://example/core@"+core.Digest+"\n")

		// When building the bundle
		_, err := s.buildTree(
			inventory.SourceTree{Name: "core", Entry: core, Artifacts: []inventory.Entry{image}}, core, image)

		// Then the error names the blueprint, and the remedy keeps the digest
		expectError(t, err, "example/core", "by digest")
		expectRemedy(t, err, "--arch all")
	})

	t.Run("RefusesABlueprintWithASparseFile", func(t *testing.T) {
		// Given a blueprint with a file that is larger than its archive
		up, s := startUpstream(t), newSite(t)
		image, _ := up.pinnedIndex(t, "example/app")
		core := up.pushLayer(t, inventory.KindBlueprint, "example/core", sparseArchive(t))

		// When building the bundle
		_, err := s.buildSource(core, image)

		// Then the error names the blueprint and the file
		expectError(t, err, "example/core", "sparse.bin")
	})

	t.Run("GivesTheSameBundleTwice", func(t *testing.T) {
		// Given a finished bundle with a changed blueprint
		up, s := startUpstream(t), newSite(t)
		image, _ := up.pinnedIndex(t, "example/app")
		core := up.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": image.Digest})
		first := s.mustBuildSource(t, core, image)

		// When building again in the same directory
		second := s.mustBuildSource(t, core, image)

		// Then the digest of the bundle is the same
		if first.Digest != second.Digest {
			t.Errorf("Expected %s, got %s", first.Digest, second.Digest)
		}
	})

	t.Run("WritesTheImageDigestToTheBOM", func(t *testing.T) {
		// Given a blueprint that pins an index
		up, s := startUpstream(t), newSite(t)
		image, children := up.pinnedIndex(t, "example/app")
		core := up.pushArchive(t, inventory.KindBlueprint, "example/core", map[string]string{"values.yaml": image.Digest})

		// When building the bundle
		s.mustBuildSource(t, core, image)

		// Then the BOM has the digest of the image, and not the digest of the index
		bom := string(s.read(t, "bom.cdx.json"))
		if !strings.Contains(bom, strings.TrimPrefix(children["amd64"], "sha256:")) ||
			strings.Contains(bom, strings.TrimPrefix(image.Digest, "sha256:")) {
			t.Errorf("Expected %s in the BOM, got %s", children["amd64"], bom)
		}
	})
}
