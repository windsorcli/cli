// The Contents are the artifacts and the files of an air gap bundle.
// It provides the CycloneDX BOM that lists them, with the facts of the bundle as windsor: properties.
// A CycloneDX validator does not check these properties, so their names are a contract with each reader.
// The BOM lists only what the bundle holds, and it has no dependencies graph.

package inventory

import (
	"slices"
	"strings"
	"time"

	cdx "github.com/CycloneDX/cyclonedx-go"
)

// =============================================================================
// Constants
// =============================================================================

// ContentsVersion is the version of the bundle format. A reader must stop when it does not know the version.
const ContentsVersion = "1"

// The names of the properties in the BOM of a bundle.
const (
	propertyFormatVersion  = "windsor:formatVersion"
	propertyContext        = "windsor:context"
	propertyPlatform       = "windsor:platform"
	propertyArchitecture   = "windsor:arch"
	propertyCLIVersion     = "windsor:cliVersion"
	propertyOriginalDigest = "windsor:originalDigest"
)

// =============================================================================
// Types
// =============================================================================

// Contents describes one bundle. Architectures has each CPU type of the cluster.
type Contents struct {
	Context       string
	Platform      string
	Architectures []string
	CLIVersion    string
	Built         time.Time
	Artifacts     []BundledArtifact
	Files         []BundledFile
}

// BundledArtifact is an artifact in a bundle. The digest of Entry is the digest in the bundle.
// OriginalDigest is the digest in the original registry, and it is empty when the build did not change it.
type BundledArtifact struct {
	Entry          Entry
	OriginalDigest string
}

// BundledFile is a file in a bundle. Path is relative to the bundle and has forward slashes.
// SHA256 is the checksum as hexadecimal text, with no prefix.
type BundledFile struct {
	Path   string
	SHA256 string
}

// =============================================================================
// Public Methods
// =============================================================================

// CycloneDX returns the contents as a CycloneDX 1.6 BOM in JSON. Each file is a file component, and each
// artifact has the component type and the package URL that it has in the BOM of a blueprint.
// Two tags can lead to one package URL. They share a component, which keeps each original digest.
func (c Contents) CycloneDX() ([]byte, error) {
	b := &bomBuilder{index: make(map[string]int), owned: make(map[string]bool)}
	originals := make(map[string][]string)
	for _, artifact := range c.Artifacts {
		ref := b.add(bomComponent(artifact.Entry), true)
		if original := artifact.OriginalDigest; original != "" && !slices.Contains(originals[ref], original) {
			originals[ref] = append(originals[ref], original)
		}
	}
	components := b.sortedComponents()
	for i := range components {
		if digests := originals[components[i].BOMRef]; len(digests) > 0 {
			components[i].Properties = repeated(propertyOriginalDigest, digests)
		}
	}
	for _, file := range c.Files {
		components = append(components, cdx.Component{
			Type:   cdx.ComponentTypeFile,
			Name:   file.Path,
			Hashes: &[]cdx.Hash{{Algorithm: cdx.HashAlgoSHA256, Value: file.SHA256}},
		})
	}
	bom := cdx.NewBOM()
	bom.Metadata = &cdx.Metadata{
		Timestamp: c.Built.UTC().Format(time.RFC3339),
		Component: &cdx.Component{Type: cdx.ComponentTypeData, Name: c.Context, Properties: c.properties()},
	}
	bom.Components = &components
	return encodeBOM(bom)
}

// =============================================================================
// Private Methods
// =============================================================================

// properties returns the facts of the whole bundle. A release build has no "v" in its version, so it adds one.
func (c Contents) properties() *[]cdx.Property {
	version := c.CLIVersion
	if version != "" && strings.ContainsRune("0123456789", rune(version[0])) {
		version = "v" + version
	}
	properties := []cdx.Property{
		{Name: propertyFormatVersion, Value: ContentsVersion},
		{Name: propertyContext, Value: c.Context},
	}
	if c.Platform != "" {
		properties = append(properties, cdx.Property{Name: propertyPlatform, Value: c.Platform})
	}
	properties = append(properties, *repeated(propertyArchitecture, c.Architectures)...)
	properties = append(properties, cdx.Property{Name: propertyCLIVersion, Value: version})
	return &properties
}

// =============================================================================
// Helpers
// =============================================================================

// repeated returns one property with name for each value, which is how CycloneDX holds a list.
func repeated(name string, values []string) *[]cdx.Property {
	properties := make([]cdx.Property, 0, len(values))
	for _, value := range values {
		properties = append(properties, cdx.Property{Name: name, Value: value})
	}
	return &properties
}
