// The ArtifactBuilder is a builder that packages a prepared build directory into a blueprint artifact.
// It provides the bundle step, which collects the files and the artifact manifest, and the tar.gz write.
// It adds a metadata.yaml with the name, version, git provenance, and builder information.
// The registry and cache functions of the ArtifactBuilder are in registry.go and cache.go.

package artifact

import (
	"archive/tar"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Types
// =============================================================================

// BlueprintMetadata represents the complete metadata embedded in artifacts
type BlueprintMetadata struct {
	Name         string        `json:"name"`
	Description  string        `json:"description,omitempty"`
	Version      string        `json:"version,omitempty"`
	Author       string        `json:"author,omitempty"`
	Tags         []string      `json:"tags,omitempty"`
	Homepage     string        `json:"homepage,omitempty"`
	ChangelogUrl string        `json:"changelogUrl,omitempty"`
	License      string        `json:"license,omitempty"`
	CliVersion   string        `json:"cliVersion,omitempty"`
	Upgrade      *UpgradeInfo  `json:"upgrade,omitempty"`
	Timestamp    string        `json:"timestamp"`
	Git          GitProvenance `json:"git"`
	Builder      BuilderInfo   `json:"builder"`
}

// UpgradeInfo tells which earlier versions of a blueprint can upgrade to this one.
type UpgradeInfo struct {
	From string `json:"from,omitempty" yaml:"from,omitempty"`
}

// GitProvenance contains git repository information for traceability
type GitProvenance struct {
	CommitSHA string `json:"commitSHA"`
	Tag       string `json:"tag,omitempty"`
	RemoteURL string `json:"remoteURL"`
}

// BuilderInfo contains information about who/what built the artifact
type BuilderInfo struct {
	User  string `json:"user"`
	Email string `json:"email"`
}

// BlueprintMetadataInput represents the input metadata from contexts/_template/metadata.yaml
type BlueprintMetadataInput struct {
	Name         string   `yaml:"name"`
	Description  string   `yaml:"description,omitempty"`
	Version      string   `yaml:"version,omitempty"`
	Author       string   `yaml:"author,omitempty"`
	Tags         []string `yaml:"tags,omitempty"`
	Homepage     string   `yaml:"homepage,omitempty"`
	ChangelogUrl string   `yaml:"changelogUrl,omitempty"`
	License      string   `yaml:"license,omitempty"`
	CliVersion   string   `yaml:"cliVersion,omitempty"`

	Upgrade *UpgradeInfo `yaml:"upgrade,omitempty"`
}

// FileInfo holds file content and permission information
type FileInfo struct {
	Content []byte
	Mode    os.FileMode
}

// PathProcessor defines a processor for files matching a specific path pattern
type PathProcessor struct {
	Pattern string
	Handler func(relPath string, data []byte, mode os.FileMode) error
}

// ociPull holds the download state of one OCI reference in this run.
type ociPull struct {
	mu         sync.Mutex
	downloaded bool
}

// loadStep is the one presenter step that every Pull in flight shares. The first Pull that downloads
// opens it, and the last Pull to finish closes it.
type loadStep struct {
	mu     sync.Mutex
	active int
	err    error
	end    func(error)
}

// ArtifactBuilder implements the Artifact interface
type ArtifactBuilder struct {
	files       map[string]FileInfo
	shims       *Shims
	client      *RegistryClient
	shell       shell.Shell
	runtime     *runtime.Runtime
	tarballPath string
	metadata    BlueprintMetadataInput
	bomWriter   BOMWriter
	pulls       sync.Map // *ociPull by cache directory
	loadStep    loadStep

	// originalRegistries is true when the builder reads no mirror.
	originalRegistries bool
}

// =============================================================================
// Interfaces
// =============================================================================

// Artifact builds, caches, and looks up blueprint artifacts.
type Artifact interface {
	Builder
	Cache
	Registry
}

// Builder packages the project files and writes or pushes the artifact.
type Builder interface {
	Bundle() error
	Write(outputPath string, tag string) (string, error)
	Push(registryBase string, repoName string, tag string) error
}

// Cache pulls artifacts and finds their files on disk.
type Cache interface {
	Pull(ociRefs []string) (map[string]string, error)
	ExtractModulePath(registry, repository, tag, modulePath string) (string, error)
	GetCacheDir(registry, repository, tag string) (string, error)
}

// Registry parses OCI references and reads tags, digests, and version constraints from a registry.
type Registry interface {
	ParseOCIRef(ociRef string) (registry, repository, tag string, err error)
	ListTags(ociRef string) ([]string, error)
	ResolveDigest(ociRef string) (string, error)
	GetCliVersionConstraint(ociRef string) (string, error)
	VerifyCliVersionCompatibility(ociRef string) error
}

// =============================================================================
// Constructor
// =============================================================================

// NewArtifactBuilder returns an ArtifactBuilder for the project of rt. It panics if rt or its shell is nil.
// The builder uses the shell to read the git provenance and the builder information.
// Its registry client reads from the mirrors of the context and trusts the private CAs of the context.
func NewArtifactBuilder(rt *runtime.Runtime) *ArtifactBuilder {
	if rt == nil {
		panic("runtime is required")
	}
	if rt.Shell == nil {
		panic("shell is required on runtime")
	}

	client := NewRegistryClient(func() (config.RegistrySettings, error) {
		return config.NewRegistrySettings(rt.ConfigHandler)
	})
	builder := &ArtifactBuilder{
		shims:   client.shims,
		client:  client,
		files:   make(map[string]FileInfo),
		shell:   rt.Shell,
		runtime: rt,
	}

	return builder
}

// =============================================================================
// Public Methods
// =============================================================================

// RegistryClient returns the client that the builder uses for each registry request.
func (a *ArtifactBuilder) RegistryClient() *RegistryClient {
	return a.client
}

// UseOriginalRegistries makes the builder read each artifact from its original registry, with trustedCAs.
// The builder then does not use a cached artifact from a mirror.
// Call it before the first request.
func (a *ArtifactBuilder) UseOriginalRegistries(trustedCAs []string) {
	a.client.UseSettings(config.RegistrySettings{TrustedCAs: trustedCAs})
	a.originalRegistries = true
}

// UsesOriginalRegistries reports whether the builder reads only from the original registries.
func (a *ArtifactBuilder) UsesOriginalRegistries() bool {
	return a.originalRegistries
}

// Write bundles the project files and writes them to a tar.gz artifact. It returns the path of the artifact.
// The tag is optional. A "name:version" tag overrides the name and version in metadata.yaml.
// A tag without a colon overrides only the version. If metadata.yaml does not set a name, the tag must set it.
// If outputPath is a directory, Write adds the file name <name>-<version>.tar.gz.
func (a *ArtifactBuilder) Write(outputPath string, tag string) (string, error) {
	if err := a.Bundle(); err != nil {
		return "", werror.Wrap(err, "failed to bundle files")
	}

	finalName, finalVersion, _, metadata, err := a.parseTagAndResolveMetadata("", tag)
	if err != nil {
		return "", err
	}

	a.metadata.Name = finalName
	a.metadata.Version = finalVersion
	if err := a.refreshArtifactManifest(); err != nil {
		return "", err
	}

	finalOutputPath := a.resolveOutputPath(outputPath, finalName, finalVersion)

	err = a.createTarballToDisk(finalOutputPath, metadata)
	if err != nil {
		return "", err
	}

	a.tarballPath = finalOutputPath

	return finalOutputPath, nil
}

// Bundle collects the project files for the artifact and adds the artifact manifest.
// It reads contexts/_template, kustomize, and terraform under the base directory of the project and
// writes them at the archive root as _template, kustomize, and terraform.
// It does not copy the terraform files that shouldSkipTerraformFile excludes.
func (a *ArtifactBuilder) Bundle() error {
	base := a.runtime.Base()
	processors := []PathProcessor{
		{
			Pattern: filepath.Join(base, "contexts", "_template"),
			Handler: func(relPath string, data []byte, mode os.FileMode) error {
				artifactPath := "_template/" + filepath.ToSlash(relPath)
				a.addFile(artifactPath, data, mode)
				return nil
			},
		},
		{
			Pattern: filepath.Join(base, "kustomize"),
			Handler: func(relPath string, data []byte, mode os.FileMode) error {
				artifactPath := "kustomize/" + filepath.ToSlash(relPath)
				a.addFile(artifactPath, data, mode)
				return nil
			},
		},
		{
			Pattern: filepath.Join(base, "terraform"),
			Handler: func(relPath string, data []byte, mode os.FileMode) error {
				if a.shouldSkipTerraformFile(filepath.Base(relPath)) {
					return nil
				}
				artifactPath := "terraform/" + filepath.ToSlash(relPath)
				a.addFile(artifactPath, data, mode)
				return nil
			},
		},
	}

	if err := a.walkAndProcessFiles(processors); err != nil {
		return err
	}

	return a.refreshArtifactManifest()
}

// SetBOMWriter sets the writer of the artifact manifest. With no writer, Bundle checks the artifact
// tags and writes no manifest.
func (a *ArtifactBuilder) SetBOMWriter(writer BOMWriter) {
	a.bomWriter = writer
}

// =============================================================================
// Private Methods
// =============================================================================

// refreshArtifactManifest scans the artifact tags of the bundled files and replaces the artifact
// manifest. It gives the BOM writer the bundled _template/blueprint.yaml, which names the sources.
// Write and Push call it again after they resolve the name and version, because the manifest from
// Bundle has an empty name and version. It returns an error for a malformed tag.
func (a *ArtifactBuilder) refreshArtifactManifest() error {
	var tags []ArtifactTag
	for path, info := range a.files {
		if !isTagPath(path) {
			continue
		}
		found, err := ScanTags(path, info.Content)
		if err != nil {
			return werror.Wrap(err, "failed to generate artifact manifest")
		}
		tags = append(tags, found...)
	}
	if a.bomWriter == nil {
		return nil
	}
	var blueprint []byte
	if info, ok := a.files["_template/blueprint.yaml"]; ok {
		blueprint = info.Content
	}
	bom, err := a.bomWriter(a.metadata.Name, a.metadata.Version, tags, blueprint)
	if err != nil {
		return werror.Wrap(err, "failed to generate artifact manifest")
	}
	a.addFile(BOMFileName, bom, 0644)
	return nil
}

// walkAndProcessFiles walks the top directory of each processor pattern and sends each file to its processor.
// It skips a directory that does not exist, and skips each .terraform directory.
// It sends the path relative to the pattern, the file data, and the file mode to the processor handler.
// It stops at the first error from a file read, a relative path, or a handler.
func (a *ArtifactBuilder) walkAndProcessFiles(processors []PathProcessor) error {
	dirSet := make(map[string]bool)
	for _, processor := range processors {
		dirSet[walkRoot(processor.Pattern)] = true
	}

	for dir := range dirSet {
		if _, err := a.shims.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err := a.shims.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}

			if info.IsDir() {
				if info.Name() == ".terraform" {
					return filepath.SkipDir
				}
				return nil
			}

			processor := a.findMatchingProcessor(path, processors)
			if processor == nil {
				return nil
			}

			data, err := a.shims.ReadFile(path)
			if err != nil {
				return werror.Wrap(err, "failed to read file %s", path)
			}

			relPath, err := a.shims.FilepathRel(processor.Pattern, path)
			if err != nil {
				return werror.Wrap(err, "failed to get relative path")
			}

			return processor.Handler(relPath, data, info.Mode())
		}); err != nil {
			return werror.Wrap(err, "failed to walk directory %s", dir)
		}
	}

	return nil
}

// findMatchingProcessor finds the first processor whose pattern matches the given path
func (a *ArtifactBuilder) findMatchingProcessor(path string, processors []PathProcessor) *PathProcessor {
	for _, processor := range processors {
		if strings.HasPrefix(path, processor.Pattern) {
			return &processor
		}
	}
	return nil
}

// walkRoot returns the directory that the walk starts at for a processor pattern. An absolute
// pattern is the directory itself. A relative pattern starts at its first path element.
func walkRoot(pattern string) string {
	if filepath.IsAbs(pattern) {
		return pattern
	}
	return strings.Split(pattern, "/")[0]
}

// shouldSkipTerraformFile determines if a terraform file should be excluded from bundling
func (a *ArtifactBuilder) shouldSkipTerraformFile(filename string) bool {
	if strings.HasSuffix(filename, "_override.tf") ||
		strings.HasSuffix(filename, "_override.tf.json") ||
		filename == "override.tf" ||
		filename == "override.tf.json" {
		return true
	}

	if strings.HasSuffix(filename, ".tfstate") ||
		strings.Contains(filename, ".tfstate.") {
		return true
	}

	if strings.HasSuffix(filename, ".tfvars") ||
		strings.HasSuffix(filename, ".tfvars.json") {
		return true
	}

	if strings.HasSuffix(filename, ".tfplan") {
		return true
	}

	if filename == ".terraformrc" || filename == "terraform.rc" {
		return true
	}

	if filename == "crash.log" || (strings.HasPrefix(filename, "crash.") && strings.HasSuffix(filename, ".log")) {
		return true
	}

	return false
}

// parseTagAndResolveMetadata returns the artifact name, version, metadata.yaml input, and metadata.yaml output.
// Write has no repoName, so its tag is "name:version" or a version. The tag of Push is a version.
// A tag value overrides the metadata.yaml value, and repoName is the name if no other name is set.
// It returns an error if cliVersion excludes the running CLI, or upgrade.from is not a version range.
func (a *ArtifactBuilder) parseTagAndResolveMetadata(
	repoName, tag string,
) (string, string, BlueprintMetadataInput, []byte, error) {
	var input BlueprintMetadataInput
	tagName, tagVersion, err := splitTag(repoName, tag)
	if err != nil {
		return "", "", input, nil, err
	}

	if file, ok := a.files["_template/metadata.yaml"]; ok {
		if err := a.shims.YamlUnmarshal(file.Content, &input); err != nil {
			return "", "", input, nil, werror.Wrap(err, "failed to parse metadata.yaml")
		}
		if err := ValidateCliVersion(constants.Version, input.CliVersion); err != nil {
			return "", "", input, nil, err
		}
		if err := validateUpgradeInfo(input.Upgrade); err != nil {
			return "", "", input, nil, err
		}
	}

	finalName := cmp.Or(tagName, input.Name, repoName)
	finalVersion := cmp.Or(tagVersion, input.Version)
	if finalName == "" {
		return "", "", input, nil, werror.New("name is required",
			"Pass a tag in the format name:version, or set name in metadata.yaml.", nil)
	}
	if finalVersion == "" {
		return "", "", input, nil, werror.New("version is required",
			"Pass a tag in the format name:version, or set version in metadata.yaml.", nil)
	}

	metadata, err := a.generateMetadata(input, finalName, finalVersion)
	if err != nil {
		return "", "", input, nil, werror.Wrap(err, "failed to generate metadata")
	}

	return finalName, finalVersion, input, metadata, nil
}

// generateMetadata returns the metadata.yaml content for the artifact. It keeps the input values and
// adds the name, version, build time, git provenance, and builder information.
// The git provenance is empty if git cannot supply it.
func (a *ArtifactBuilder) generateMetadata(input BlueprintMetadataInput, name, version string) ([]byte, error) {
	gitProvenance, err := a.getGitProvenance()
	if err != nil {
		gitProvenance = GitProvenance{}
	}

	metadata := BlueprintMetadata{
		Name:         name,
		Description:  input.Description,
		Version:      version,
		Author:       input.Author,
		Tags:         input.Tags,
		Homepage:     input.Homepage,
		ChangelogUrl: input.ChangelogUrl,
		License:      input.License,
		Timestamp:    time.Now().UTC().Format(time.RFC3339),
		Git:          gitProvenance,
		Builder:      a.getBuilderInfo(),
		CliVersion:   input.CliVersion,
		Upgrade:      input.Upgrade,
	}

	return a.shims.YamlMarshal(metadata)
}

// createTarball writes the bundled files to w as a gzip-compressed tar archive.
// It writes the generated metadata.yaml at the archive root first, and does not write _template/metadata.yaml.
// Each file keeps the mode that the bundle stored. It closes the tar and gzip writers before it returns.
func (a *ArtifactBuilder) createTarball(w io.Writer, metadata []byte) error {
	gzipWriter := a.shims.NewGzipWriter(w)
	defer gzipWriter.Close()

	tarWriter := a.shims.NewTarWriter(gzipWriter)
	defer tarWriter.Close()

	now := time.Now().UTC()

	metadataHeader := &tar.Header{
		Name:    "metadata.yaml",
		Mode:    0644,
		Size:    int64(len(metadata)),
		ModTime: now,
	}

	if err := tarWriter.WriteHeader(metadataHeader); err != nil {
		return werror.Wrap(err, "failed to write metadata header")
	}

	if _, err := tarWriter.Write(metadata); err != nil {
		return werror.Wrap(err, "failed to write metadata")
	}

	for path, fileInfo := range a.files {
		if path == "_template/metadata.yaml" {
			continue
		}

		header := &tar.Header{
			Name:    path,
			Mode:    int64(fileInfo.Mode),
			Size:    int64(len(fileInfo.Content)),
			ModTime: now,
		}

		if err := tarWriter.WriteHeader(header); err != nil {
			return werror.Wrap(err, "failed to write header for %s", path)
		}

		if _, err := tarWriter.Write(fileInfo.Content); err != nil {
			return werror.Wrap(err, "failed to write content for %s", path)
		}
	}

	if err := tarWriter.Close(); err != nil {
		return werror.Wrap(err, "failed to close tar writer")
	}
	if err := gzipWriter.Close(); err != nil {
		return werror.Wrap(err, "failed to close gzip writer")
	}

	return nil
}

// createTarballInMemory returns the tar.gz archive that createTarball writes.
func (a *ArtifactBuilder) createTarballInMemory(metadata []byte) ([]byte, error) {
	var buf bytes.Buffer

	if err := a.createTarball(&buf, metadata); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// createTarballToDisk creates the file at outputPath and writes the tar.gz archive to it with createTarball.
func (a *ArtifactBuilder) createTarballToDisk(outputPath string, metadata []byte) error {
	outputFile, err := a.shims.Create(outputPath)
	if err != nil {
		return werror.Wrap(err, "failed to create output file")
	}
	defer outputFile.Close()

	return a.createTarball(outputFile, metadata)
}

// resolveOutputPath returns the path of the archive file. If outputPath is a directory, ends with a
// slash, or has no file extension, it adds the file name <name>-<version>.tar.gz.
func (a *ArtifactBuilder) resolveOutputPath(outputPath, name, version string) string {
	stat, err := a.shims.Stat(outputPath)
	isDir := err == nil && stat.IsDir()
	if isDir || strings.HasSuffix(outputPath, "/") || filepath.Ext(outputPath) == "" {
		return filepath.Join(outputPath, fmt.Sprintf("%s-%s.tar.gz", name, version))
	}
	return outputPath
}

// getGitProvenance returns the commit SHA, the tag, and the origin URL of the git repository.
// It returns an error only if git cannot get the commit SHA.
// The tag is empty if HEAD has no exact tag. The origin URL is empty if git cannot read it.
func (a *ArtifactBuilder) getGitProvenance() (GitProvenance, error) {
	commitSHA, err := a.shell.ExecSilent("git", "rev-parse", "HEAD")
	if err != nil {
		return GitProvenance{}, werror.Wrap(err, "failed to get commit SHA")
	}

	tag, _ := a.shell.ExecSilent("git", "describe", "--tags", "--exact-match", "HEAD")

	remoteURL, _ := a.shell.ExecSilent("git", "config", "--get", "remote.origin.url")

	return GitProvenance{
		CommitSHA: strings.TrimSpace(commitSHA),
		Tag:       strings.TrimSpace(tag),
		RemoteURL: strings.TrimSpace(remoteURL),
	}, nil
}

// getBuilderInfo returns the name and email of the person or CI job that builds the artifact.
// It reads user.name and user.email from the git config, then the usual environment variables.
// A value that neither source has is empty.
func (a *ArtifactBuilder) getBuilderInfo() BuilderInfo {
	return BuilderInfo{
		User:  a.gitConfigOrEnv("user.name", "USER", "USERNAME", "GIT_AUTHOR_NAME"),
		Email: a.gitConfigOrEnv("user.email", "EMAIL", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"),
	}
}

// gitConfigOrEnv returns the git config value of key, or the first environment variable that is set.
func (a *ArtifactBuilder) gitConfigOrEnv(key string, envVars ...string) string {
	if value, err := a.shell.ExecSilent("git", "config", "--get", key); err == nil {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	for _, envVar := range envVars {
		if value := a.shims.Getenv(envVar); value != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// addFile stores a file for the archive at path. It replaces a file with the same path.
func (a *ArtifactBuilder) addFile(path string, content []byte, mode os.FileMode) {
	a.files[path] = FileInfo{Content: content, Mode: mode}
}

// =============================================================================
// Helpers
// =============================================================================

// splitTag returns the name and version in tag. The tag of a push to repoName is only a version.
func splitTag(repoName, tag string) (string, string, error) {
	if repoName != "" || !strings.Contains(tag, ":") {
		return "", tag, nil
	}
	name, version, _ := strings.Cut(tag, ":")
	if name == "" || version == "" || strings.Contains(version, ":") {
		return "", "", werror.New(fmt.Sprintf("tag must be in format 'name:version', got: %s", tag),
			"Pass the tag in the format name:version, for example core:v1.0.0.", nil)
	}
	return name, version, nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Ensure ArtifactBuilder implements Artifact interface
var _ Artifact = (*ArtifactBuilder)(nil)
