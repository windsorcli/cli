package airgap

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dustin/go-humanize/english"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/inventory"
)

// The Manifest is the content of bundle.json, which lists every artifact and every other file of a bundle.
// It provides the one document whose digest identifies the bundle, so that a person can approve
// that digest on the connected side and compare it at the site.

// =============================================================================
// Constants
// =============================================================================

// ManifestName is the path of the manifest in a bundle.
const ManifestName = "bundle.json"

// ManifestVersion is the schema version of a Manifest.
const ManifestVersion = "v1alpha1"

// maxManifestSize and maxManifestTokens are the size and the number of JSON tokens of the largest manifest that windsor
// reads. The manifest of a site with 80 artifacts has 150 kB and 6,000 tokens. The tokens limit the memory, because
// an entry of two bytes takes more than 200 bytes in memory.
const (
	maxManifestSize   = 8 << 20
	maxManifestTokens = 400_000
)

// =============================================================================
// Types
// =============================================================================

// Manifest lists the content of a bundle.
type Manifest struct {
	Version     string            `json:"version"`
	Context     string            `json:"context"`
	Created     string            `json:"created"`
	Development bool              `json:"development"`
	Versions    map[string]string `json:"versions"`
	Platforms   []string          `json:"platforms"`
	Artifacts   []Artifact        `json:"artifacts"`
	Files       []File            `json:"files"`
}

// Artifact is one entry of the inventory of the context and its place in the bundle.
// Digest names an OCI manifest in oci/, or the content of the file at Path. OriginalDigest is the digest in the
// source registry, when the artifact in the bundle has another one because it is for one architecture. Only an
// image has a Signature, which is for OriginalDigest when that is set, and for Digest when it is not.
type Artifact struct {
	Kind           inventory.Kind `json:"kind"`
	Reference      string         `json:"reference"`
	Name           string         `json:"name,omitempty"`
	Version        string         `json:"version,omitempty"`
	Digest         string         `json:"digest"`
	OriginalDigest string         `json:"originalDigest,omitempty"`
	MediaType      string         `json:"mediaType,omitempty"`
	Manifests      []string       `json:"manifests,omitempty"`
	ArchiveDigest  string         `json:"archiveDigest,omitempty"`
	Destination    string         `json:"destination,omitempty"`
	Path           string         `json:"path,omitempty"`
	Signature      *Signature     `json:"signature,omitempty"`
}

// File is one file of a bundle, by slash-separated path.
type File struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
}

// =============================================================================
// Private Methods
// =============================================================================

// matches reports whether entry names a. A digest in entry must be the digest of a, of its source or of its chart
// archive.
func (a Artifact) matches(entry inventory.Entry) bool {
	return a.Kind == entry.Kind && a.Reference == entry.Reference && a.Name == entry.Name && a.Version == entry.Version &&
		slices.Contains([]string{"", a.Digest, a.OriginalDigest, a.ArchiveDigest}, entry.Digest)
}

// contents returns the version of each blueprint and the number of images, charts and files.
func (m Manifest) contents() []string {
	return append(m.sources(), m.counts()...)
}

// sources returns the name and the version of each blueprint.
func (m Manifest) sources() []string {
	sources := []string{}
	for _, name := range slices.Sorted(maps.Keys(m.Versions)) {
		if name != "windsor" {
			sources = append(sources, name+" "+m.Versions[name])
		}
	}
	return sources
}

// counts returns the number of images, charts and files.
func (m Manifest) counts() []string {
	counts := []string{}
	for _, kind := range []inventory.Kind{inventory.KindImage, inventory.KindChart, inventory.KindFile} {
		count := 0
		for _, artifact := range m.Artifacts {
			if artifact.Kind == kind {
				count++
			}
		}
		if count > 0 {
			counts = append(counts, english.Plural(count, string(kind), ""))
		}
	}
	return counts
}

// =============================================================================
// Helpers
// =============================================================================

// marshalManifest returns m as indented JSON with a sorted artifact list.
func marshalManifest(m Manifest) ([]byte, error) {
	sort.Slice(m.Artifacts, func(i, j int) bool {
		return artifactKey(m.Artifacts[i]) < artifactKey(m.Artifacts[j])
	})
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, werror.Wrap(err, "failed to encode %s", ManifestName)
	}
	return append(data, '\n'), nil
}

// decodeManifest returns the manifest in data. It counts the JSON tokens before it makes an entry.
func decodeManifest(data []byte) (*Manifest, error) {
	if len(data) > maxManifestSize {
		return nil, signatureError(ManifestName+" is too large", nil)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	for count := 0; ; count++ {
		_, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, werror.Wrap(safeCause(err), "failed to read %s", ManifestName)
		}
		if count == maxManifestTokens {
			return nil, signatureError(ManifestName+" has too many entries", nil)
		}
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, werror.Wrap(safeCause(err), "failed to read %s", ManifestName)
	}
	return &manifest, nil
}

// checkEntries fails when an entry of m lacks a value that a build always writes.
func checkEntries(m *Manifest) error {
	for _, a := range m.Artifacts {
		if a.Kind == "" || a.Reference == "" || a.Digest == "" {
			return signatureError(ManifestName+" lists an artifact with no kind, no reference or no digest", nil)
		}
		if a.Signature != nil && a.Signature.Status == "" {
			return signatureError(ManifestName+" lists an image signature with no status", nil)
		}
	}
	for _, file := range m.Files {
		if file.Path == "" || file.Digest == "" {
			return signatureError(ManifestName+" lists a file with no path or no digest", nil)
		}
	}
	return nil
}

// artifactKey returns the sort key of a.
func artifactKey(a Artifact) string {
	return strings.Join([]string{string(a.Kind), a.Reference, a.Name, a.Version, a.Digest}, "\x00")
}

// componentVersions returns the version of windsor and of each blueprint source, by name.
// The name of a blueprint is the last segment of its repository, or the full repository when two blueprints
// have the same last segment. A blueprint with no tag has its digest.
func componentVersions(windsor string, artifacts []Artifact) map[string]string {
	versions, owners := map[string]string{"windsor": windsor}, map[string]string{"windsor": ""}
	for _, a := range artifacts {
		if a.Kind != inventory.KindBlueprint {
			continue
		}
		name := path.Base(a.Reference)
		if owner, ok := owners[name]; ok && owner != a.Reference {
			owners[name] = ""
		} else {
			owners[name] = a.Reference
		}
	}
	for _, a := range artifacts {
		if a.Kind != inventory.KindBlueprint {
			continue
		}
		version := a.Version
		if version == "" {
			version = a.Digest
		}
		name := path.Base(a.Reference)
		if owners[name] == "" {
			name = a.Reference
		}
		versions[name] = version
	}
	return versions
}

// timestamp returns now as the build date of a bundle.
func timestamp(now time.Time) string {
	return now.UTC().Format(time.RFC3339)
}
