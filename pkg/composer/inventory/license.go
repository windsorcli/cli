// The license code finds the license that each artifact declares, and writes it to the components of a BOM.
// It provides the licenses that windsor bundle reads from the registries and from the files of an air-gapped bundle.
// An artifact declares its license in an annotation or an image label. Most artifacts declare none.
// The BOM says NOASSERTION for a component with no declared license, so the reader knows that it is unknown.

package inventory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	cdx "github.com/CycloneDX/cyclonedx-go"
	"github.com/dustin/go-humanize/english"
	"github.com/github/go-spdx/v2/spdxexp"
	"github.com/goccy/go-yaml"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/artifact"
)

// =============================================================================
// Constants
// =============================================================================

// UnknownLicense is the license name of a component whose license the BOM does not know. SPDX defines the value.
const UnknownLicense = "NOASSERTION"

// imageLicenseKey is the annotation and the image label that hold the license of an OCI artifact.
const imageLicenseKey = "org.opencontainers.image.licenses"

// chartLicenseKey is the annotation that holds the license of a Helm chart.
const chartLicenseKey = "artifacthub.io/license"

// licenseTimeout is the time limit of one license lookup in an OCI registry.
const licenseTimeout = 15 * time.Second

// =============================================================================
// Types
// =============================================================================

// licenseRead is the license of one artifact in its registry, or the error of its lookup.
type licenseRead struct {
	once  sync.Once
	value string
	err   error
}

// sourceLicenses is the licenses that one cached source gives: its own, and those of its artifacts by package URL.
type sourceLicenses struct {
	blueprint string
	artifacts map[string]string
}

// =============================================================================
// Interfaces
// =============================================================================

// LicenseLookup returns the license that an artifact declares, or an empty string when it declares none.
type LicenseLookup interface {
	License(e Entry) (string, error)
}

// =============================================================================
// Public Methods
// =============================================================================

// License returns the license that e declares in its registry, or an empty string when it declares none.
// An OCI artifact declares it in the annotations of its index or manifest, or in its config. The lookup reads
// the Linux amd64 image of an index. An HTTP chart declares it in the repository index.
// It reads each artifact once, and returns the same result for each later call.
func (d *RegistryDigests) License(e Entry) (string, error) {
	key := entryKey(e)
	d.mu.Lock()
	read, ok := d.licenses[key]
	if !ok {
		read = &licenseRead{}
		d.licenses[key] = read
	}
	d.mu.Unlock()
	read.once.Do(func() { read.value, read.err = d.readLicense(e) })
	return read.value, read.err
}

// =============================================================================
// Private Methods
// =============================================================================

// readLicense returns the license that e declares in its registry.
func (d *RegistryDigests) readLicense(e Entry) (string, error) {
	if e.Transport == TransportHTTP {
		v, err := d.chartVersion(e.Reference, e.Name, e.Version)
		if err != nil {
			return "", err
		}
		return annotatedLicense(v.Annotations), nil
	}
	ref := e.Reference + ":" + e.Version
	if e.Digest != "" {
		ref = e.Reference + "@" + e.Digest
	}
	return ociLicense(ref)
}

// apply returns a copy of entries in which each entry has the license that s gives for it.
func (s sourceLicenses) apply(entries []Entry) []Entry {
	out := slices.Clone(entries)
	for i, e := range out {
		out[i].License = s.artifacts[packageURL(e)]
	}
	return out
}

// =============================================================================
// Helpers
// =============================================================================

// ResolveLicenses returns a copy of tree in which each chart and image with no license has the license that
// lookup gives. It reads each artifact once, at most maxLookups at a time. It leaves out the components of a
// source BOM, a blueprint source, a file, a Git chart and a version range.
// It also returns one error for each artifact that lookup cannot read. That artifact stays without a license.
func ResolveLicenses(tree SourceTree, lookup LicenseLookup) (SourceTree, []error) {
	var errs []error
	found := make(map[string]string)
	for _, read := range readEntries(tree, needsLicense, lookup.License) {
		if read.err != nil {
			errs = append(errs, werror.Wrap(read.err, "failed to read the license of %s %s", read.entry.Kind, read.entry.Upstream()))
			continue
		}
		found[entryKey(read.entry)] = read.value
	}
	return withValues(tree, needsLicense, func(e *Entry) { e.License = found[entryKey(*e)] }), errs
}

// DeclaredLicense returns the first license that documents declare, or an empty string when they declare none.
// Each document is the JSON of an OCI index, a manifest, an image config or a chart config. A document in
// another format declares none.
func DeclaredLicense(documents ...[]byte) string {
	for _, document := range documents {
		var content struct {
			Annotations map[string]string `json:"annotations"`
			Config      struct {
				Labels map[string]string `json:"Labels"`
			} `json:"config"`
		}
		_ = json.Unmarshal(document, &content)
		license := cmp.Or(annotatedLicense(content.Annotations), annotatedLicense(content.Config.Labels))
		if license != "" {
			return license
		}
	}
	return ""
}

// ociLicense returns the license that the OCI artifact ref declares. It uses the Docker keychain, and tries
// again without credentials when the registry rejects them. The lookup stops after licenseTimeout.
func ociLicense(ref string) (string, error) {
	parsed, err := name.ParseReference(ref)
	if err != nil {
		return "", werror.Wrap(err, "invalid reference %s", ref)
	}
	ctx, cancel := context.WithTimeout(context.Background(), licenseTimeout)
	defer cancel()
	documents, err := ociDocuments(parsed, remote.WithContext(ctx), remote.WithAuthFromKeychain(authn.DefaultKeychain))
	if err != nil && artifact.IsAuthenticationError(err) {
		if anon, anonErr := ociDocuments(parsed, remote.WithContext(ctx), remote.WithAuth(authn.Anonymous)); anonErr == nil {
			documents, err = anon, nil
		}
	}
	if err != nil {
		return "", werror.Wrap(err, "failed to read %s", parsed.String())
	}
	return DeclaredLicense(documents...), nil
}

// ociDocuments returns the index or manifest that ref names, then the manifest and the config of its image.
// It returns only the first document when that one declares a license.
func ociDocuments(ref name.Reference, options ...remote.Option) ([][]byte, error) {
	desc, err := remote.Get(ref, options...)
	if err != nil {
		return nil, err
	}
	if DeclaredLicense(desc.Manifest) != "" {
		return [][]byte{desc.Manifest}, nil
	}
	image, err := licensedImage(desc)
	if err != nil {
		return nil, err
	}
	manifest, err := image.RawManifest()
	if err != nil {
		return nil, err
	}
	config, err := image.RawConfigFile()
	if err != nil {
		return nil, err
	}
	return [][]byte{desc.Manifest, manifest, config}, nil
}

// licensedImage returns the image that desc names. For an index, it returns the linux/amd64 image, or the first
// image with a known platform when the index has no linux/amd64. An attestation has the platform unknown.
func licensedImage(desc *remote.Descriptor) (v1.Image, error) {
	if !desc.MediaType.IsIndex() {
		return desc.Image()
	}
	index, err := desc.ImageIndex()
	if err != nil {
		return nil, err
	}
	manifest, err := index.IndexManifest()
	if err != nil {
		return nil, err
	}
	images := slices.DeleteFunc(slices.Clone(manifest.Manifests), func(d v1.Descriptor) bool {
		return !d.MediaType.IsImage() || (d.Platform != nil && d.Platform.OS == "unknown")
	})
	if len(images) == 0 {
		return nil, errors.New("the index has no image")
	}
	preferred := slices.IndexFunc(images, func(d v1.Descriptor) bool {
		return d.Platform != nil && d.Platform.OS == "linux" && d.Platform.Architecture == "amd64"
	})
	return index.Image(images[max(preferred, 0)].Digest)
}

// annotatedLicense returns the license in values, which are annotations or labels.
func annotatedLicense(values map[string]string) string {
	for _, key := range []string{imageLicenseKey, chartLicenseKey} {
		if license := knownLicense(values[key]); license != "" {
			return license
		}
	}
	return ""
}

// knownLicense returns text with no space around it, or an empty string when text tells that the license is unknown.
func knownLicense(text string) string {
	text = strings.TrimSpace(text)
	if text == UnknownLicense {
		return ""
	}
	return text
}

// needsLicense reports whether e is a chart or image with no license that a registry can give.
func needsLicense(e Entry) bool {
	if e.License != "" || e.Transport == TransportGit || (e.Kind != KindChart && e.Kind != KindImage) {
		return false
	}
	return e.Digest != "" || IsExactVersion(e.Version)
}

// blueprintLicense returns the license in metadata.yaml in dir, the cache directory of a source.
// It returns an empty string when the source has no metadata.yaml.
func blueprintLicense(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "metadata.yaml")) // #nosec G304 -- metadata in the OCI cache directory of a source
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var metadata struct {
		License string `yaml:"license"`
	}
	if err := yaml.Unmarshal(data, &metadata); err != nil {
		return "", err
	}
	return knownLicense(metadata.License), nil
}

// cachedLicenses returns the licenses that the cache directory of each root gives, by source name.
// It returns a note for each source whose licenses it cannot read.
func cachedLicenses(roots []sourceRoot) (map[string]sourceLicenses, []string) {
	licenses := make(map[string]sourceLicenses)
	var notes []string
	for _, root := range roots {
		blueprint, err := blueprintLicense(root.dir)
		artifacts, bomErr := bomLicenses(root.dir)
		if err = errors.Join(err, bomErr); err != nil {
			notes = append(notes, fmt.Sprintf("Source %q: the BOM does not give each license, because %v.", root.name, err))
		}
		licenses[root.name] = sourceLicenses{blueprint: blueprint, artifacts: artifacts}
	}
	return licenses, notes
}

// bomLicenses returns the license of each component in the cached BOM of the source in dir, by package URL.
// An OCI component also has its package URL with no digest as a key, because a tag in the source can have none.
// It leaves out a component with no known license, and returns no license when the cache has no BOM or no archive.
func bomLicenses(dir string) (map[string]string, error) {
	data, err := artifact.ReadCachedBOM(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || data == nil {
		return nil, err
	}
	bom, err := decodeBOM(data)
	if err != nil || bom.Components == nil {
		return nil, err
	}
	licenses := make(map[string]string)
	for _, c := range flatComponents(*bom.Components) {
		if !hasLicense(c) || len(*c.Licenses) != 1 {
			continue
		}
		choice := (*c.Licenses)[0]
		license := choice.Expression
		if choice.License != nil {
			license = cmp.Or(choice.License.ID, choice.License.Name)
		}
		licenses[c.PackageURL] = license
		if strings.HasPrefix(c.PackageURL, "pkg:oci/") {
			licenses[withoutVersion(c.PackageURL)] = license
		}
	}
	return licenses, nil
}

// licenseWarning returns the warning for the license lookups that failed.
func licenseWarning(failed []error) string {
	return fmt.Sprintf("The BOM gives no license for %s, because windsor cannot read %s. The first error: %v",
		english.Plural(len(failed), "artifact", ""), english.PluralWord(len(failed), "it", "them"), failed[0])
}

// componentLicenses returns the licenses field of a component that declares text. A known SPDX license is an id,
// another valid SPDX expression is an expression, and other text is a name. Empty text gives nil.
func componentLicenses(text string) *cdx.Licenses {
	if text == "" {
		return nil
	}
	if active, id := spdxexp.ActiveLicense(text); active {
		return &cdx.Licenses{{License: &cdx.License{ID: id}}}
	}
	if valid, _ := spdxexp.ValidateAndNormalizeLicensesWithOptions([]string{text}, spdxexp.ValidateLicensesOptions{}); len(valid) == 1 {
		return &cdx.Licenses{{Expression: valid[0]}}
	}
	return &cdx.Licenses{{License: &cdx.License{Name: text}}}
}

// hasLicense reports whether c has a license other than UnknownLicense.
func hasLicense(c cdx.Component) bool {
	if c.Licenses == nil {
		return false
	}
	for _, choice := range *c.Licenses {
		if choice.Expression != "" || (choice.License != nil && choice.License.Name != UnknownLicense) {
			return true
		}
	}
	return false
}

// withLicense returns c, with the UnknownLicense name when c has no license.
func withLicense(c cdx.Component) cdx.Component {
	if !hasLicense(c) {
		c.Licenses = &cdx.Licenses{{License: &cdx.License{Name: UnknownLicense}}}
	}
	return c
}
