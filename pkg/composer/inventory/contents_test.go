package inventory_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	cdx "github.com/CycloneDX/cyclonedx-go"
	"github.com/kaptinlin/jsonschema"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// =============================================================================
// Test Setup
// =============================================================================

// assertValidBOM checks data against the CycloneDX 1.6 schema, which the encoder module has in its source.
func assertValidBOM(t *testing.T, data []byte) {
	t.Helper()
	module, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/CycloneDX/cyclonedx-go").Output()
	if err != nil {
		t.Fatalf("failed to find the CycloneDX module: %v", err)
	}
	compiler := jsonschema.NewCompiler()
	var schema *jsonschema.Schema
	for _, file := range []string{"spdx.schema.json", "jsf-0.82.schemax.json", "bom-1.6.schema.json"} {
		text, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(module)), "schema", file))
		if err != nil {
			t.Fatal(err)
		}
		if schema, err = compiler.Compile(text); err != nil {
			t.Fatalf("failed to compile %s: %v", file, err)
		}
	}
	if result := schema.ValidateJSON(data); !result.IsValid() {
		t.Errorf("expected a valid CycloneDX 1.6 BOM, got %v", result.DetailedErrors())
	}
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestContents_CycloneDX(t *testing.T) {
	// encode returns the BOM of contents, after a check that it is CycloneDX 1.6.
	encode := func(t *testing.T, contents inventory.Contents) cdx.BOM {
		t.Helper()
		data, err := contents.CycloneDX()
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		assertValidBOM(t, data)
		var bom cdx.BOM
		if err := cdx.NewBOMDecoder(bytes.NewReader(data), cdx.BOMFileFormatJSON).Decode(&bom); err != nil {
			t.Fatal(err)
		}
		return bom
	}
	image := func(digestHex string) inventory.Entry {
		return inventory.Entry{
			Kind: inventory.KindImage, Transport: inventory.TransportOCI,
			Reference: "ghcr.io/example/app", Version: "1.0", Digest: "sha256:" + digestHex,
		}
	}

	t.Run("WritesTheFactsOfTheBundle", func(t *testing.T) {
		// Given the contents of a bundle for two CPU types, from a release with no "v" in its version
		contents := inventory.Contents{
			Context: "prod", Platform: "metal", Architectures: []string{"amd64", "arm64"}, CLIVersion: "0.11.0",
			Built: time.Date(2027, 1, 10, 9, 2, 11, 0, time.FixedZone("EST", -5*3600)),
		}

		// When they are encoded
		bom := encode(t, contents)

		// Then the metadata has the build date in UTC and each property
		if bom.Metadata.Timestamp != "2027-01-10T14:02:11Z" {
			t.Errorf("expected the build date in UTC, got %s", bom.Metadata.Timestamp)
		}
		component := bom.Metadata.Component
		want := []cdx.Property{
			{Name: "windsor:formatVersion", Value: "1"},
			{Name: "windsor:context", Value: "prod"},
			{Name: "windsor:platform", Value: "metal"},
			{Name: "windsor:arch", Value: "amd64"},
			{Name: "windsor:arch", Value: "arm64"},
			{Name: "windsor:cliVersion", Value: "v0.11.0"},
		}
		if component.Type != cdx.ComponentTypeData || component.Name != "prod" || !slices.Equal(*component.Properties, want) {
			t.Errorf("expected the properties %v, got %+v", want, component)
		}
	})

	t.Run("LeavesOutAnEmptyPlatform", func(t *testing.T) {
		// Given a context with no platform, When it is encoded
		bom := encode(t, inventory.Contents{Context: "prod", CLIVersion: "dev"})

		// Then no property has an empty value
		for _, property := range *bom.Metadata.Component.Properties {
			if property.Value == "" {
				t.Errorf("expected no empty property, got %s", property.Name)
			}
		}
	})

	t.Run("WritesArtifactsAndThenFiles", func(t *testing.T) {
		// Given an image whose digest changed, a blueprint whose digest did not, and a file
		contents := inventory.Contents{
			Artifacts: []inventory.BundledArtifact{
				{Entry: image(coreDigestHex), OriginalDigest: "sha256:" + baseDigestHex},
				{Entry: inventory.Entry{
					Kind: inventory.KindBlueprint, Transport: inventory.TransportOCI,
					Reference: "ghcr.io/windsorcli/core", Version: "v0.9.0", Digest: "sha256:" + baseDigestHex,
				}},
			},
			Files: []inventory.BundledFile{{Path: "oci/index.json", SHA256: coreDigestHex}},
		}

		// When they are encoded
		components := *encode(t, contents).Components

		// Then each one has its type and its digest in the bundle
		if len(components) != 3 {
			t.Fatalf("expected 3 components, got %+v", components)
		}
		blueprint, app, file := components[0], components[1], components[2]
		if blueprint.Type != cdx.ComponentTypeData || blueprint.Properties != nil {
			t.Errorf("expected a blueprint with no original digest, got %+v", blueprint)
		}
		wantProperty := cdx.Property{Name: "windsor:originalDigest", Value: "sha256:" + baseDigestHex}
		if app.Type != cdx.ComponentTypeContainer || (*app.Hashes)[0].Value != coreDigestHex ||
			!slices.Equal(*app.Properties, []cdx.Property{wantProperty}) {
			t.Errorf("expected an image with both digests, got %+v", app)
		}
		if file.Type != cdx.ComponentTypeFile || file.Name != "oci/index.json" || (*file.Hashes)[0].Value != coreDigestHex {
			t.Errorf("expected the file with its checksum, got %+v", file)
		}
	})

	t.Run("KeepsEachOriginalDigestOfOneImage", func(t *testing.T) {
		// Given two indexes of one tag with the same image for the CPU type, one of them listed twice
		contents := inventory.Contents{Artifacts: []inventory.BundledArtifact{
			{Entry: image(coreDigestHex), OriginalDigest: "sha256:aa"},
			{Entry: image(coreDigestHex), OriginalDigest: "sha256:bb"},
			{Entry: image(coreDigestHex), OriginalDigest: "sha256:aa"},
		}}

		// When they are encoded
		components := *encode(t, contents).Components

		// Then one component has both original digests
		want := []cdx.Property{
			{Name: "windsor:originalDigest", Value: "sha256:aa"}, {Name: "windsor:originalDigest", Value: "sha256:bb"},
		}
		if len(components) != 1 || !slices.Equal(*components[0].Properties, want) {
			t.Errorf("expected one component with %v, got %+v", want, components)
		}
	})
}
