package airgap_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	cdx "github.com/CycloneDX/cyclonedx-go"
	"github.com/windsorcli/cli/pkg/composer/airgap"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Test Setup
// =============================================================================

// bundleRequest returns the request for an amd64 bundle in a new directory with the artifacts of request.
func bundleRequest(t *testing.T, request airgap.LayoutRequest) airgap.BundleRequest {
	t.Helper()
	return airgap.BundleRequest{
		Inventory:  request.Inventory,
		Directory:  filepath.Join(t.TempDir(), "prod"),
		Choice:     airgap.Choice{Architecture: request.Architecture},
		Platform:   "metal",
		CLIVersion: "0.11.0",
		Built:      time.Date(2027, 1, 10, 14, 2, 11, 0, time.UTC),
	}
}

// writeBundle writes a bundle with the real layout writer.
func writeBundle(bundle airgap.BundleRequest, request airgap.LayoutRequest) (*airgap.Bundle, error) {
	return airgap.WriteBundle(context.Background(), bundle,
		func(_ context.Context, directory string) ([]airgap.Artifact, error) {
			request.Directory = directory
			return save(request)
		})
}

// readContents returns the BOM of the bundle in directory.
func readContents(t *testing.T, directory string) cdx.BOM {
	t.Helper()
	file, err := os.Open(filepath.Join(directory, "bundle.cdx.json"))
	must(t, err)
	defer file.Close()
	var bom cdx.BOM
	must(t, cdx.NewBOMDecoder(file, cdx.BOMFileFormatJSON).Decode(&bom))
	return bom
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestCheckBundleDirectory(t *testing.T) {
	t.Run("AcceptsAMissingOrEmptyDirectory", func(t *testing.T) {
		for _, directory := range []string{t.TempDir(), filepath.Join(t.TempDir(), "new")} {
			// Given a directory with no file, When it is checked, Then it passes
			if err := airgap.CheckBundleDirectory(directory); err != nil {
				t.Errorf("expected no error, got %v", err)
			}
		}
	})

	t.Run("RefusesALinkToAMissingDirectory", func(t *testing.T) {
		// Given a link to a directory that does not exist
		link := filepath.Join(t.TempDir(), "usb")
		if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), link); err != nil {
			t.Skipf("cannot create a symlink: %v", err)
		}

		// When it is checked
		err := airgap.CheckBundleDirectory(link)

		// Then the error names the link
		if err == nil || !strings.Contains(err.Error(), "is a link") {
			t.Errorf("expected an error about the link, got %v", err)
		}
	})

	for file, want := range map[string]string{"bundle.cdx.json": "already holds a bundle", "notes.txt": "is not empty"} {
		t.Run("RefusesADirectoryWith"+file, func(t *testing.T) {
			// Given a directory with a file
			directory := t.TempDir()
			must(t, os.WriteFile(filepath.Join(directory, file), []byte("{}"), 0o644))

			// When it is checked
			err := airgap.CheckBundleDirectory(directory)

			// Then the error tells what is there
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("expected an error with %q, got %v", want, err)
			}
		})
	}
}

func TestWriteBundle(t *testing.T) {
	t.Run("ListsEachFileAndEachArtifact", func(t *testing.T) {
		// Given an index, and a blueprint that names it by digest
		r := setupRegistry(t)
		index, images := r.pushIndex("app", "1.0", "amd64", "arm64")
		blueprint := r.pushBlueprint("core", "v1", "metadata.yaml", "image: app@"+index)
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", index)}, r.source("core", "v1", blueprint))
		request.Inventory.Inventory.Context = "prod"
		target := bundleRequest(t, request)

		// When the bundle is written
		bundle, err := writeBundle(target, request)

		// Then the list has the checksum of each file of the directory
		must(t, err)
		bom := readContents(t, target.Directory)
		listed := make(map[string]string)
		original := make(map[string]string)
		for _, component := range *bom.Components {
			hash := (*component.Hashes)[0].Value
			if component.Type == cdx.ComponentTypeFile {
				listed[component.Name] = hash
			} else {
				original["sha256:"+hash] = (*component.Properties)[0].Value
			}
		}
		var size int64
		count := 0
		must(t, filepath.WalkDir(target.Directory, func(path string, file fs.DirEntry, err error) error {
			if err != nil || file.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			must(t, err)
			size += int64(len(data))
			relative, err := filepath.Rel(target.Directory, path)
			must(t, err)
			if relative == "bundle.cdx.json" {
				return nil
			}
			count++
			sum := sha256.Sum256(data)
			if name := filepath.ToSlash(relative); listed[name] != hex.EncodeToString(sum[:]) {
				t.Errorf("expected the checksum of %s, got %q", name, listed[name])
			}
			return nil
		}))
		if count != len(listed) || count == 0 {
			t.Errorf("expected %d files in the list, got %d", count, len(listed))
		}
		if bundle.Size != size {
			t.Errorf("expected the size %d, got %d", size, bundle.Size)
		}

		// And each artifact has its digest in the bundle and its original digest
		if len(original) != 2 || original[images["amd64"]] != index || original[bundle.Artifacts[1].Digest] != blueprint {
			t.Errorf("expected the original digests of the image and the blueprint, got %v", original)
		}
		if name := bom.Metadata.Component.Name; name != "prod" {
			t.Errorf("expected the context prod, got %s", name)
		}
	})

	t.Run("KeepsEachDigestForAllCPUTypes", func(t *testing.T) {
		// Given an index, an image for one CPU type, and a blueprint that names the index by digest
		r := setupRegistry(t)
		index, images := r.pushIndex("app", "1.0", "amd64", "arm64")
		tool := r.pushImage("tool", "1.0", "amd64")
		blueprint := r.pushBlueprint("core", "v1", "metadata.yaml", "image: app@"+index)
		request := requestFor(t,
			[]inventory.Entry{r.image("app", "1.0", index), r.image("tool", "1.0", "")},
			r.source("core", "v1", blueprint))
		request.Architecture = airgap.ArchitectureAll
		target := bundleRequest(t, request)

		// When the bundle is written
		bundle, err := writeBundle(target, request)

		// Then each artifact has the digest of its registry, and the layout has the image for each CPU type
		must(t, err)
		for i, want := range []string{index, tool, blueprint} {
			if got := bundle.Artifacts[i]; got.Digest != want || got.OriginalDigest != "" {
				t.Errorf("expected the unchanged digest %s, got %+v", want, got)
			}
		}
		for _, digest := range images {
			blob := filepath.Join(target.Directory, "oci", "blobs", "sha256", strings.TrimPrefix(digest, "sha256:"))
			if _, err := os.Stat(blob); err != nil {
				t.Errorf("expected the image %s in the layout, got %v", digest, err)
			}
		}
		var architectures []string
		for _, property := range *readContents(t, target.Directory).Metadata.Component.Properties {
			if property.Name == "windsor:arch" {
				architectures = append(architectures, property.Value)
			}
		}
		if !slices.Equal(architectures, []string{"amd64", "arm64"}) {
			t.Errorf("expected amd64 and arm64, got %v", architectures)
		}
	})

	t.Run("NamesEachArtifactThatTheLayoutDoesNotHave", func(t *testing.T) {
		// Given a context with an image and a chart, and a layout with only the image
		r := setupRegistry(t)
		r.pushIndex("app", "1.0", "amd64")
		chart := inventory.Entry{
			Kind: inventory.KindChart, Transport: inventory.TransportHTTP,
			Reference: "https://charts.example.com", Name: "web", Version: "2.0",
		}
		image := r.image("app", "1.0", "")
		request := requestFor(t, []inventory.Entry{chart, image})

		// When the bundle is written
		bundle, err := airgap.WriteBundle(context.Background(), bundleRequest(t, request),
			func(_ context.Context, directory string) ([]airgap.Artifact, error) {
				return []airgap.Artifact{{Entry: image}}, os.MkdirAll(directory, 0o755)
			})

		// Then only the chart is missing
		must(t, err)
		if len(bundle.Missing) != 1 || bundle.Missing[0] != chart {
			t.Errorf("expected the chart, got %+v", bundle.Missing)
		}
	})

	t.Run("ListsAChartFromTwoPlacesOneTime", func(t *testing.T) {
		// Given one chart in a Helm repository and in a registry, with a plus sign in its version
		r := setupRegistry(t)
		archive := chartArchive(t, "web", "2.0.0+build", nil)
		oci, digest := r.pushChart("web", "2.0.0+build", archive)
		repository := chartRepository(t, map[string][]byte{"web": archive}, "2.0.0+build")
		request := requestFor(t, []inventory.Entry{httpChart(repository, "web", "2.0.0+build"), oci})
		target := bundleRequest(t, request)

		// When the bundle is written
		bundle, err := writeBundle(target, request)

		// Then no chart is missing, and the list has the chart with the digest that the layout has
		must(t, err)
		if len(bundle.Missing) != 0 || len(bundle.Artifacts) != 1 {
			t.Errorf("expected one chart and nothing missing, got %+v and %+v", bundle.Artifacts, bundle.Missing)
		}
		chart := (*readContents(t, target.Directory).Components)[0]
		if chart.Name != "web" || chart.Version != "2.0.0+build" || "sha256:"+(*chart.Hashes)[0].Value != digest {
			t.Errorf("expected the chart web with the digest %s, got %+v", digest, chart)
		}
		saved := savedIndex(t, filepath.Join(target.Directory, "oci")).Manifests
		if len(saved) != 1 || saved[0].Digest.String() != digest {
			t.Errorf("expected only the digest %s in the layout, got %+v", digest, saved)
		}
	})

	t.Run("AddsNoImageForAChartPinThatAllCPUTypesHold", func(t *testing.T) {
		// Given a chart that pins the arm64 image of an index
		r := setupRegistry(t)
		index, images := r.pushIndex("app", "1.0", "amd64", "arm64")
		app := r.image("app", "1.0", "")
		chart, _ := r.pushChart("web", "2.0.0", chartArchive(t, "web", "2.0.0",
			map[string]string{"values.yaml": "image: " + app.Reference + ":1.0@" + images["arm64"]}))
		request := requestFor(t, []inventory.Entry{app, chart})
		request.Architecture = airgap.ArchitectureAll

		// When the bundle is written for all CPU types
		bundle, err := writeBundle(bundleRequest(t, request), request)

		// Then it has the index and the chart, and no note, because each image keeps its index
		must(t, err)
		if len(bundle.Artifacts) != 2 || bundle.Artifacts[0].Digest != index || bundle.Artifacts[0].Note() != "" {
			t.Errorf("expected the index %s and the chart, got %+v", index, bundle.Artifacts)
		}
	})

	t.Run("ChangesNothingInADirectoryWithABundle", func(t *testing.T) {
		// Given a directory with a bundle
		request := requestFor(t, nil)
		target := bundleRequest(t, request)
		_, err := writeBundle(target, request)
		must(t, err)
		before, err := os.ReadFile(filepath.Join(target.Directory, "bundle.cdx.json"))
		must(t, err)

		// When another bundle is written to it
		target.Built = target.Built.Add(time.Hour)
		_, err = writeBundle(target, request)

		// Then the command stops, and the first bundle is still there
		if err == nil || !strings.Contains(err.Error(), "already holds a bundle") {
			t.Errorf("expected an error about the bundle, got %v", err)
		}
		after, err := os.ReadFile(filepath.Join(target.Directory, "bundle.cdx.json"))
		must(t, err)
		if string(before) != string(after) {
			t.Error("expected no change of the contents file")
		}
	})

	t.Run("WritesThroughALinkToAnEmptyDirectory", func(t *testing.T) {
		// Given a link to an empty directory
		r := setupRegistry(t)
		r.pushIndex("app", "1.0", "amd64")
		request := requestFor(t, []inventory.Entry{r.image("app", "1.0", "")})
		target := bundleRequest(t, request)
		directory := t.TempDir()
		if err := os.Symlink(directory, target.Directory); err != nil {
			t.Skipf("cannot create a symlink: %v", err)
		}

		// When the bundle is written to the link
		_, err := writeBundle(target, request)

		// Then the directory has the bundle
		must(t, err)
		if components := *readContents(t, directory).Components; len(components) < 2 {
			t.Errorf("expected the image and its files, got %+v", components)
		}
	})

	t.Run("RefusesAnInventoryWithNotes", func(t *testing.T) {
		// Given an inventory with two notes
		request := requestFor(t, nil)
		request.Inventory.Notes = []string{"the first gap", "the second gap"}
		target := bundleRequest(t, request)

		// When the bundle is written
		_, err := writeBundle(target, request)

		// Then the error has each note, and there is no directory
		if err == nil || !strings.Contains(err.Error(), "first gap") || !strings.Contains(err.Error(), "second gap") {
			t.Errorf("expected an error with both notes, got %v", err)
		}
		assertMissing(t, target.Directory)
	})

	t.Run("AcceptsAnInventoryWithWarnings", func(t *testing.T) {
		// Given an inventory with only a warning
		request := requestFor(t, nil)
		request.Inventory.Warnings = []string{"the trace cannot resolve a tag"}

		// When the bundle is written, Then it passes
		_, err := writeBundle(bundleRequest(t, request), request)
		must(t, err)
	})

	t.Run("RemovesOnlyWhatItWroteAfterAnError", func(t *testing.T) {
		for _, exists := range []bool{false, true} {
			// Given a directory, and a save that fails after its first file
			target := bundleRequest(t, requestFor(t, nil))
			if exists {
				must(t, os.Mkdir(target.Directory, 0o755))
			}

			// When the bundle is written
			_, err := airgap.WriteBundle(context.Background(), target,
				func(_ context.Context, directory string) ([]airgap.Artifact, error) {
					must(t, os.MkdirAll(directory, 0o755))
					must(t, os.WriteFile(filepath.Join(directory, "index.json"), []byte("{}"), 0o644))
					return nil, errors.New("the registry does not answer")
				})

			// Then the error stays, and a directory of the user stays with no file
			if err == nil || !strings.Contains(err.Error(), "does not answer") {
				t.Errorf("expected the error of the save, got %v", err)
			}
			if !exists {
				assertMissing(t, target.Directory)
				continue
			}
			files, err := os.ReadDir(target.Directory)
			must(t, err)
			if len(files) != 0 {
				t.Errorf("expected an empty directory, got %v", files)
			}
		}
	})

	t.Run("FailsForADamagedBlob", func(t *testing.T) {
		// Given a save that leaves a blob whose name is not its checksum
		target := bundleRequest(t, requestFor(t, nil))
		name := strings.Repeat("a", 64)

		// When the bundle is written
		_, err := airgap.WriteBundle(context.Background(), target,
			func(_ context.Context, directory string) ([]airgap.Artifact, error) {
				blobs := filepath.Join(directory, "blobs", "sha256")
				must(t, os.MkdirAll(blobs, 0o755))
				must(t, os.WriteFile(filepath.Join(blobs, name), []byte("damaged"), 0o644))
				return nil, nil
			})

		// Then the error names the file, and no bundle is there
		if err == nil || !strings.Contains(err.Error(), name+" is damaged") {
			t.Errorf("expected an error that names the blob, got %v", err)
		}
		assertMissing(t, target.Directory)
	})
}
