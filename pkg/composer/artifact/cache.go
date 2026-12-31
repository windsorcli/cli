// The cache functions of the ArtifactBuilder keep pulled artifacts in a local disk cache.
// It provides the cache directory of an artifact, the pull, and the module path extraction.
// Pull downloads only the artifacts that do not have a valid cache entry, and one time only in a run.
// The extraction rejects a tar entry with an absolute path or a path traversal.

package artifact

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Constants
// =============================================================================

const artifactTarFilename = "artifact.tar"

// digestFilename is the file in a cache directory that holds the manifest digest of the pulled artifact.
const digestFilename = "digest"

// sourceFilename is the file in a cache directory that holds the location that the pull read.
const sourceFilename = "source"

// =============================================================================
// Public Methods
// =============================================================================

// GetCacheDir returns the directory that OCICacheDir gives for the artifact at registry/repository:tag.
// It uses the mirrors that the builder reads from.
// It returns an error if the project root is empty or the registry settings are not valid.
func (a *ArtifactBuilder) GetCacheDir(registry, repository, tag string) (string, error) {
	if a.runtime == nil || a.runtime.ProjectRoot == "" {
		return "", werror.Errorf("project root is not set")
	}

	settings, err := a.client.settings()
	if err != nil {
		return "", err
	}
	return OCICacheDir(a.runtime.ProjectRoot, FormatOCIRef(registry, repository, tag), settings.Mirrors), nil
}

// OCICacheDir returns the cache directory under projectRoot for ref, an OCI reference without oci://.
// The directory is under .windsor/cache/oci. Its name is the source that a pull with mirrors reads,
// with an underscore for each /, :, and @. Thus an artifact from a mirror has its own directory.
func OCICacheDir(projectRoot, ref string, mirrors config.Mirrors) string {
	name := strings.NewReplacer("/", "_", ":", "_", "@", "_").Replace(cacheSource(ref, mirrors))
	return filepath.Join(projectRoot, ".windsor", "cache", "oci", name)
}

// Pull puts each oci:// reference in the disk cache and returns the cache directories by registry/repository:tag.
// It downloads each reference that has no complete cache entry. Concurrent calls are safe.
// All downloads that run at the same time show one "Loading OCI sources" step.
// If NO_CACHE is "true" or "1", it ignores each entry that this builder did not download.
func (a *ArtifactBuilder) Pull(ociRefs []string) (map[string]string, error) {
	ociArtifacts := make(map[string]string)

	noCacheValue, _ := a.shims.LookupEnv("NO_CACHE")
	noCache := strings.EqualFold(noCacheValue, "true") || noCacheValue == "1"

	uniqueOCIRefs := make(map[string]bool)
	for _, ref := range ociRefs {
		if strings.HasPrefix(ref, "oci://") {
			uniqueOCIRefs[ref] = true
		}
	}

	if len(uniqueOCIRefs) == 0 {
		return ociArtifacts, nil
	}

	holding := false
	acquire := func() {
		if !holding {
			a.loadStep.acquire()
			holding = true
		}
	}

	for _, ref := range slices.Sorted(maps.Keys(uniqueOCIRefs)) {
		registry, repository, tag, err := a.ParseOCIRef(ref)
		if err != nil {
			return nil, werror.Wrap(err, "failed to parse OCI reference %s", ref)
		}

		cacheKey := FormatOCIRef(registry, repository, tag)

		cacheDir, err := a.GetCacheDir(registry, repository, tag)
		if err != nil {
			return nil, werror.Wrap(err, "failed to get cache directory")
		}

		if err := a.pullOne(ref, cacheKey, cacheDir, noCache, acquire); err != nil {
			if holding {
				a.loadStep.release(err)
			}
			return nil, err
		}
		ociArtifacts[cacheKey] = cacheDir
	}

	if holding {
		a.loadStep.release(nil)
	}
	return ociArtifacts, nil
}

// ExtractModulePath returns the path of modulePath in the cache directory of a pulled OCI artifact.
// If the path does not exist, it extracts the cached artifact.tar again.
// It returns an error if the artifact does not contain modulePath.
func (a *ArtifactBuilder) ExtractModulePath(registry, repository, tag, modulePath string) (string, error) {
	cacheDir, err := a.GetCacheDir(registry, repository, tag)
	if err != nil {
		return "", werror.Wrap(err, "failed to get cache directory")
	}

	fullModulePath := filepath.Join(cacheDir, modulePath)
	if _, err := a.shims.Stat(fullModulePath); err == nil {
		return fullModulePath, nil
	}

	artifactTarPath := filepath.Join(cacheDir, artifactTarFilename)
	artifactData, err := a.shims.ReadFile(artifactTarPath)
	if err != nil {
		return "", werror.Wrap(err, "failed to read cached artifact.tar")
	}

	reader := a.shims.NewBytesReader(artifactData)
	tarReader := a.shims.NewTarReader(reader)

	if err := a.extractTarEntries(tarReader, cacheDir); err != nil {
		return "", werror.Wrap(err, "failed to extract module path from artifact")
	}

	if _, err := a.shims.Stat(fullModulePath); err != nil {
		return "", werror.Errorf("module path %s does not exist in artifact", modulePath)
	}

	return fullModulePath, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// pullOne downloads and extracts ref to cacheDir if cacheDir does not have a usable entry.
// A lock for each cache directory makes concurrent callers of one artifact wait for one download.
// It calls acquire before the first download, so the caller can open the shared presenter step.
func (a *ArtifactBuilder) pullOne(ref, cacheKey, cacheDir string, noCache bool, acquire func()) error {
	entry, _ := a.pulls.LoadOrStore(cacheDir, &ociPull{})
	pull := entry.(*ociPull)
	pull.mu.Lock()
	defer pull.mu.Unlock()

	settings, err := a.client.settings()
	if err != nil {
		return err
	}
	source := cacheSource(cacheKey, settings.Mirrors)
	if !noCache || pull.downloaded {
		validateErr := a.validateOCIDiskCache(cacheDir, source)
		if validateErr == nil {
			return nil
		}
		if !errors.Is(validateErr, os.ErrNotExist) {
			if removeErr := a.shims.RemoveAll(cacheDir); removeErr != nil {
				return werror.Wrap(removeErr, "failed to remove corrupted OCI cache directory %s", cacheDir)
			}
		}
	}

	registry, repository, tag, err := a.ParseOCIRef(ref)
	if err != nil {
		return werror.Wrap(err, "failed to parse OCI reference %s", ref)
	}

	acquire()
	artifactData, digest, err := a.downloadOCIArtifact(registry, repository, tag)
	if err != nil {
		return werror.Wrap(err, "failed to download OCI artifact %s", ref)
	}
	if err := a.extractArtifactToCache(artifactData, source, digest, cacheDir); err != nil {
		return werror.Wrap(err, "failed to extract artifact")
	}

	pull.downloaded = true
	return nil
}

// acquire counts one Pull as active and opens the shared step when no other Pull holds it.
func (s *loadStep) acquire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == 0 {
		_, s.end = presenter.Begin(presenter.Background(), "oci:load", "Loading OCI sources")
	}
	s.active++
}

// release counts one Pull as finished. It keeps the first error, and closes the shared step when
// no other Pull holds it.
func (s *loadStep) release(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = err
	}
	s.active--
	if s.active == 0 {
		s.end(s.err)
		s.end, s.err = nil, nil
	}
}

// validateOCIDiskCache returns an error if cacheDir does not exist or its artifact.tar is missing or empty.
// It also returns an error if cacheDir records another source. An entry of an older CLI records no source and
// can be from a mirror, so it is valid only when the builder can read from mirrors.
func (a *ArtifactBuilder) validateOCIDiskCache(cacheDir, source string) error {
	if _, err := a.shims.Stat(cacheDir); err != nil {
		return err
	}

	artifactTarPath := filepath.Join(cacheDir, artifactTarFilename)
	info, err := a.shims.Stat(artifactTarPath)
	if err != nil {
		return err
	}

	if info.Size() == 0 {
		return werror.Errorf("artifact.tar is empty")
	}

	recorded, err := a.shims.ReadFile(filepath.Join(cacheDir, sourceFilename))
	if errors.Is(err, os.ErrNotExist) && !a.originalRegistries {
		return nil
	}
	if err != nil {
		return err
	}
	if string(recorded) != source {
		return werror.Errorf("the artifact is from %s", recorded)
	}
	return nil
}

// validateAndSanitizePath returns the clean form of a tar entry path, with forward slashes.
// It rejects an absolute path and a path with a traversal sequence.
// A tar path has Unix separators on every host, so it checks for "/" and a drive letter itself.
func (a *ArtifactBuilder) validateAndSanitizePath(path string) (string, error) {
	if strings.HasPrefix(path, "/") {
		return "", werror.Errorf("absolute paths are not allowed: %s", path)
	}
	if len(path) >= 2 && path[1] == ':' && ((path[0] >= 'A' && path[0] <= 'Z') || (path[0] >= 'a' && path[0] <= 'z')) {
		return "", werror.Errorf("absolute paths are not allowed: %s", path)
	}
	cleanPath := filepath.Clean(path)
	if strings.Contains(cleanPath, "..") {
		return "", werror.Errorf("path contains directory traversal sequence: %s", path)
	}
	return filepath.ToSlash(cleanPath), nil
}

// extractTarEntries extracts the tar entries into destDir. destDir must exist.
// It extracts only metadata.yaml and the entries under _template/, kustomize/, and terraform/.
// It rejects an absolute path or a path outside destDir.
func (a *ArtifactBuilder) extractTarEntries(tarReader TarReader, destDir string) error {
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return werror.Wrap(err, "failed to read tar header")
		}

		path, err := a.validateAndSanitizePath(header.Name)
		if err != nil {
			return werror.Wrap(err, "invalid path in tar archive")
		}

		if !isArtifactPath(path) {
			if header.Typeflag != tar.TypeDir {
				if _, err := io.Copy(io.Discard, tarReader); err != nil {
					return werror.Wrap(err, "failed to skip entry %s", header.Name)
				}
			}
			continue
		}

		if err := a.extractTarEntry(tarReader, header, destDir, path); err != nil {
			return err
		}
	}
}

// extractTarEntry writes one tar entry to path under destDir. A file gets the mode from header.
func (a *ArtifactBuilder) extractTarEntry(tarReader TarReader, header *tar.Header, destDir, path string) error {
	destPath := filepath.Join(destDir, path)
	relPath, err := filepath.Rel(destDir, destPath)
	if err != nil || strings.HasPrefix(relPath, "..") {
		return werror.Errorf("path traversal attempt detected: %s", header.Name)
	}

	if header.Typeflag == tar.TypeDir {
		if err := a.shims.MkdirAll(destPath, 0755); err != nil {
			return werror.Wrap(err, "failed to create directory %s", destPath)
		}
		return nil
	}

	if err := a.shims.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
		return werror.Wrap(err, "failed to create parent directory for %s", destPath)
	}
	fileWriter, err := a.shims.Create(destPath)
	if err != nil {
		return werror.Wrap(err, "failed to create file %s", destPath)
	}

	_, err = a.shims.Copy(fileWriter, tarReader)
	closeErr := fileWriter.Close()
	if err != nil {
		return werror.Wrap(err, "failed to write file %s", destPath)
	}
	if closeErr != nil {
		return werror.Wrap(closeErr, "failed to close file %s", destPath)
	}

	if err := a.shims.Chmod(destPath, header.FileInfo().Mode().Perm()); err != nil {
		return werror.Wrap(err, "failed to set file permissions for %s", destPath)
	}
	return nil
}

// extractArtifactToCache extracts the artifact into extractionDir and keeps the archive as artifact.tar.
// It writes source to the source file, and digest, when it is not empty, to the digest file.
// It extracts into extractionDir.tmp and then renames that directory, so an entry is always complete.
func (a *ArtifactBuilder) extractArtifactToCache(artifactData []byte, source, digest, extractionDir string) error {
	tmpDir := extractionDir + ".tmp"
	if err := a.removeIfExists(tmpDir); err != nil {
		return werror.Wrap(err, "failed to clean up existing temporary extraction directory")
	}

	err := a.fillCacheDir(artifactData, source, digest, tmpDir)
	if err == nil {
		err = a.replaceCacheDir(tmpDir, extractionDir)
	}
	if err != nil {
		if removeErr := a.removeIfExists(tmpDir); removeErr != nil {
			presenter.Warn(presenter.Background(), fmt.Sprintf(
				"Windsor cannot remove the temporary directory %s: %v", tmpDir, removeErr))
		}
	}
	return err
}

// fillCacheDir creates dir and writes the artifact files, artifact.tar, the source file, and the digest file to it.
func (a *ArtifactBuilder) fillCacheDir(artifactData []byte, source, digest, dir string) error {
	if err := a.shims.MkdirAll(dir, 0755); err != nil {
		return werror.Wrap(err, "failed to create temporary extraction directory")
	}

	tarReader := a.shims.NewTarReader(a.shims.NewBytesReader(artifactData))
	if err := a.extractTarEntries(tarReader, dir); err != nil {
		return err
	}
	if err := a.writeCacheFile(filepath.Join(dir, artifactTarFilename), artifactData); err != nil {
		return err
	}
	if err := a.writeCacheFile(filepath.Join(dir, sourceFilename), []byte(source)); err != nil {
		return err
	}
	if digest == "" {
		return nil
	}
	if err := a.writeCacheFile(filepath.Join(dir, digestFilename), []byte(digest)); err != nil {
		return werror.Wrap(err, "failed to write the digest file")
	}
	return nil
}

// writeCacheFile writes data to a new file at path.
func (a *ArtifactBuilder) writeCacheFile(path string, data []byte) error {
	file, err := a.shims.Create(path)
	if err != nil {
		return werror.Wrap(err, "failed to create %s file", filepath.Base(path))
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return werror.Wrap(err, "failed to write %s file", filepath.Base(path))
	}
	if err := file.Close(); err != nil {
		return werror.Wrap(err, "failed to close %s file", filepath.Base(path))
	}
	return nil
}

// replaceCacheDir removes extractionDir, if it exists, and renames tmpDir to it.
func (a *ArtifactBuilder) replaceCacheDir(tmpDir, extractionDir string) error {
	if err := a.shims.MkdirAll(filepath.Dir(extractionDir), 0755); err != nil {
		return werror.Wrap(err, "failed to create parent directory")
	}
	if err := a.removeIfExists(extractionDir); err != nil {
		return werror.Wrap(err, "failed to remove existing extraction directory before rename")
	}
	if err := a.shims.Rename(tmpDir, extractionDir); err != nil {
		return werror.Wrap(err, "failed to rename temporary extraction directory to final location")
	}
	return nil
}

// removeIfExists removes dir and its contents when dir exists.
func (a *ArtifactBuilder) removeIfExists(dir string) error {
	if _, err := a.shims.Stat(dir); err != nil {
		return nil //nolint:nilerr // A directory that Stat cannot read has nothing to remove.
	}
	return a.shims.RemoveAll(dir)
}

// =============================================================================
// Helpers
// =============================================================================

// cacheSource returns the location that a pull of ref with mirrors reads. An http mirror adds http://, because
// a read of the same location with TLS must not use its artifact.
func cacheSource(ref string, mirrors config.Mirrors) string {
	location, insecure := readLocation(ref, mirrors)
	if insecure {
		return "http://" + location
	}
	return location
}

// isArtifactPath reports whether the CLI uses the tar entry at path. It ignores the other entries.
func isArtifactPath(path string) bool {
	return path == "metadata.yaml" ||
		strings.HasPrefix(path, "_template/") ||
		strings.HasPrefix(path, "kustomize/") ||
		strings.HasPrefix(path, "terraform/")
}
