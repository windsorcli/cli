// The artifact tag scanner reads the `artifact` comment tags of a blueprint source tree.
// It provides one ArtifactTag for each chart, image or file that a tag names, with its version or digest.
// A tag binds to one line: the next code line below a tag-only comment, or the line that ends with the tag.
// It reads kustomize, terraform, facet and values files. It needs no rendering and no network.

package artifact

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// ArtifactTagType is the type of artifact that a tag names.
type ArtifactTagType string

const (
	// ArtifactTagImage is a container image. Its name is the image repository.
	ArtifactTagImage ArtifactTagType = "image"

	// ArtifactTagChart is a Helm chart. Its name is the chart name and its repo is the repository URL.
	ArtifactTagChart ArtifactTagType = "chart"

	// ArtifactTagFile is a file that a facet downloads. The tag gives its URL and its SHA-256 digest.
	ArtifactTagFile ArtifactTagType = "file"
)

// artifactTagPattern matches an artifact tag comment in YAML (`# artifact: ...`) or HCL (`// artifact: ...`).
var artifactTagPattern = regexp.MustCompile(`(?:#|//)\s*artifact:\s+(\w+=\S.*)$`)

// versionLinePattern splits a `key: value` or `key = value` line into its value.
var versionLinePattern = regexp.MustCompile(`^\s*(?:-\s*)?[\w.-]+\s*[:=]\s*(.+)$`)

// tagKeyValuePattern splits one key=value pair of a tag body. A value can hold colons but no whitespace.
var tagKeyValuePattern = regexp.MustCompile(`(\w+)=(\S+)`)

// referrersPattern matches the referrers attribute of a tag body. It also matches an empty value.
var referrersPattern = regexp.MustCompile(`(?:^|\s)referrers=(\S*)`)

// sha256Pattern matches a SHA-256 digest in lowercase hex.
var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// tagRoots are the directories of a source that the scan reads. The contexts directory holds the
// facets and values files of a project. The _template directory holds them in a bundled source.
var tagRoots = []string{"kustomize", "terraform", "contexts", "_template"}

// =============================================================================
// Types
// =============================================================================

// ArtifactTag is one chart, image or file that an `artifact` tag names. File and Line locate the tagged value.
type ArtifactTag struct {
	Type        ArtifactTagType
	Name        string
	Repo        string
	URL         string
	Version     string
	Digest      string
	NoReferrers bool
	File        string
	Line        int
}

// =============================================================================
// Public Methods
// =============================================================================

// ScanTags returns the artifact tags in the content of one file. A tag on a comment line of its own
// binds to the next line that is not blank and not a comment. Another tag binds to its own line.
// The value is the last scalar on the bound line, and an @sha256 suffix gives the digest. A file tag
// has its own digest. It returns an error for a tag with no value, and for a tag that parseTag rejects.
func ScanTags(filePath string, content []byte) ([]ArtifactTag, error) {
	lines := strings.Split(string(content), "\n")
	var tags []ArtifactTag
	for i, line := range lines {
		loc := artifactTagPattern.FindStringSubmatchIndex(line)
		if loc == nil {
			continue
		}
		tag, err := parseTag(line[loc[2]:loc[3]])
		if err != nil {
			return nil, werror.Errorf("%s:%d: %w", filePath, i+1, err)
		}
		value, valueLine := "", 0
		if code := strings.TrimSpace(line[:loc[0]]); code != "" {
			value, valueLine = scalarOf(code), i+1
		} else {
			value, valueLine = nextValueLine(lines, i+1)
		}
		if value == "" {
			return nil, werror.Errorf("%s:%d: the artifact tag has no value on the line it binds to", filePath, i+1)
		}
		if err := tag.bind(value); err != nil {
			return nil, werror.Errorf("%s:%d: %w", filePath, i+1, err)
		}
		tag.File = filePath
		tag.Line = valueLine
		tags = append(tags, tag)
	}
	return tags, nil
}

// ScanTagsDir returns the artifact tags in the .yaml, .yml, .tf and .tfvars files under the kustomize,
// terraform, contexts and _template directories of root. This covers facets and values files.
// A root with none of these directories gives no tags. File paths are relative to root.
func ScanTagsDir(root string) ([]ArtifactTag, error) {
	fsys := os.DirFS(root)
	var tags []ArtifactTag
	for _, dir := range tagRoots {
		err := fs.WalkDir(fsys, dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				if d.Name() == ".terraform" || d.Name() == ".git" {
					return fs.SkipDir
				}
				return nil
			}
			if !isTagPath(path) {
				return nil
			}
			content, err := fs.ReadFile(fsys, path)
			if err != nil {
				return err
			}
			found, err := ScanTags(path, content)
			if err != nil {
				return err
			}
			tags = append(tags, found...)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.SliceStable(tags, func(i, j int) bool {
		if tags[i].File != tags[j].File {
			return tags[i].File < tags[j].File
		}
		return tags[i].Line < tags[j].Line
	})
	return tags, nil
}

// =============================================================================
// Helpers
// =============================================================================

// isTagPath reports whether the tag scan reads the file at path. It accepts YAML, Terraform and
// tfvars files under the kustomize, terraform, contexts and _template directories.
func isTagPath(path string) bool {
	for _, dir := range tagRoots {
		if strings.HasPrefix(path, dir+"/") {
			return hasTagExtension(path)
		}
	}
	return false
}

// hasTagExtension reports whether the file at path is a YAML, Terraform or tfvars file.
// It does not accept .tfvars.json, because JSON has no comments and cannot hold a tag.
func hasTagExtension(path string) bool {
	return strings.HasSuffix(path, ".yaml") || strings.HasSuffix(path, ".yml") || strings.HasSuffix(path, ".tf") ||
		strings.HasSuffix(path, ".tfvars")
}

// parseTag reads the key=value pairs of a tag body and checks them.
func parseTag(body string) (ArtifactTag, error) {
	var tag ArtifactTag
	for _, kv := range tagKeyValuePattern.FindAllStringSubmatch(body, -1) {
		switch kv[1] {
		case "type":
			tag.Type = ArtifactTagType(kv[2])
		case "name":
			tag.Name = kv[2]
		case "repo":
			tag.Repo = kv[2]
		case "url":
			tag.URL = kv[2]
		case "sha256":
			tag.Digest = "sha256:" + kv[2]
		}
	}
	if err := tag.checkSource(); err != nil {
		return tag, err
	}
	if m := referrersPattern.FindStringSubmatch(body); m != nil {
		if tag.Type != ArtifactTagImage {
			return tag, werror.Errorf(
				"the artifact tag for %s %q has referrers, and only an image tag can have referrers",
				tag.Type, cmp.Or(tag.Name, tag.URL),
			)
		}
		if m[1] != "true" && m[1] != "false" {
			return tag, werror.Errorf("the artifact tag has referrers %q, and the value must be true or false", m[1])
		}
		tag.NoReferrers = m[1] == "false"
	}
	return tag, nil
}

// checkSource returns an error when t does not name a source that its type needs.
// A chart needs a name and a repo. A file needs a url and a sha256 digest.
func (t *ArtifactTag) checkSource() error {
	switch t.Type {
	case ArtifactTagImage:
		return nil
	case ArtifactTagChart:
		if t.Name == "" {
			return werror.Errorf("the artifact tag for a chart has no name")
		}
		if !isHTTPURL(t.Repo) && !strings.HasPrefix(t.Repo, "oci://") {
			return werror.Errorf("the artifact tag for chart %q needs a repo that starts with https:// or oci://", t.Name)
		}
		return nil
	case ArtifactTagFile:
		if !isHTTPURL(t.URL) {
			return werror.Errorf("the artifact tag for a file has url %q, and it must start with https:// or http://", t.URL)
		}
		if !sha256Pattern.MatchString(strings.TrimPrefix(t.Digest, "sha256:")) {
			return werror.Errorf("the artifact tag for file %q needs a sha256 of 64 lowercase hex characters", t.URL)
		}
		return nil
	}
	return werror.Errorf("the artifact tag has type %q, and the type must be image, chart or file", t.Type)
}

// isHTTPURL reports whether value starts with https:// or http://.
func isHTTPURL(value string) bool {
	return strings.HasPrefix(value, "https://") || strings.HasPrefix(value, "http://")
}

// bind sets the version, the digest and, for an image tag with no name, the name from value.
// An image value is a tag or a full reference with a tag. A tag with no name needs a full reference.
// A file tag keeps its own digest, because its value is the download URL or an expression that gives it.
func (t *ArtifactTag) bind(value string) error {
	if t.Type == ArtifactTagFile {
		return nil
	}
	ref, digest := splitTagAndDigest(value)
	t.Digest = digest
	if t.Type == ArtifactTagChart {
		t.Version = ref
		return nil
	}
	idx := strings.LastIndex(ref, ":")
	if idx <= strings.LastIndex(ref, "/") {
		idx = -1
	}
	if idx < 0 && digest != "" && strings.Contains(ref, "/") {
		if t.Name == "" {
			t.Name = ref
		}
		return nil
	}
	if idx < 0 && t.Name == "" && strings.Contains(ref, "/") {
		return werror.Errorf("the artifact tag value %q has no tag", value)
	}
	if idx >= 0 {
		t.Version = ref[idx+1:]
		if t.Name == "" {
			t.Name = ref[:idx]
		}
	} else {
		t.Version = ref
	}
	if t.Name == "" {
		return werror.Errorf("the artifact tag has no name and %q is not a full image reference", value)
	}
	if t.Version == "" {
		return werror.Errorf("the artifact tag value %q has no version", value)
	}
	return nil
}

// nextValueLine returns the last scalar on the first line from start that is not blank or a comment,
// and its 1-based line number.
func nextValueLine(lines []string, start int) (string, int) {
	for j := start; j < len(lines); j++ {
		line := strings.TrimSpace(lines[j])
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		return scalarOf(line), j + 1
	}
	return "", 0
}

// scalarOf returns the last scalar of a line of code: the text after the key, without a trailing
// comment, quotes or comma. A line with no key is a list item or a bare value.
func scalarOf(line string) string {
	value := strings.TrimPrefix(strings.TrimSpace(line), "- ")
	if m := versionLinePattern.FindStringSubmatch(line); m != nil {
		value = m[1]
	}
	if idx := strings.Index(value, " #"); idx >= 0 {
		value = value[:idx]
	}
	value = strings.Trim(strings.TrimSpace(value), `"',`)
	if fields := strings.Fields(value); len(fields) > 1 {
		value = strings.Trim(fields[len(fields)-1], `"',`)
	}
	return value
}

// splitTagAndDigest splits an @sha256: suffix from value. It returns the value without the suffix and
// the digest. The digest is empty when value has no suffix.
func splitTagAndDigest(value string) (string, string) {
	if idx := strings.Index(value, "@sha256:"); idx >= 0 {
		return value[:idx], value[idx+1:]
	}
	return value, ""
}
