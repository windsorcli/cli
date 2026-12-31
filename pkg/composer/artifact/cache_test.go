package artifact_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestArtifactBuilder_GetCacheDir(t *testing.T) {
	setup := func(t *testing.T) (*artifact.ArtifactBuilder, *ArtifactMocks) {
		t.Helper()
		mocks := setupArtifactMocks(t)
		builder := artifact.NewArtifactBuilder(mocks.Runtime)
		builder.SetShims(mocks.Shims)
		return builder, mocks
	}

	t.Run("ReturnsOCICacheDir", func(t *testing.T) {
		// Given a builder with project root
		builder, mocks := setup(t)

		// When getting cache dir for OCI artifact
		cacheDir, err := builder.GetCacheDir("ghcr.io", "example/repo", "v1.0.0")

		// Then should return correct path
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		expectedPath := filepath.Join(mocks.Runtime.ProjectRoot, ".windsor", "cache", "oci", "ghcr.io_example_repo_v1.0.0")
		if cacheDir != expectedPath {
			t.Errorf("Expected cache dir %s, got %s", expectedPath, cacheDir)
		}
	})

	t.Run("ReturnsAnotherDirectoryForAMirror", func(t *testing.T) {
		// Given a context with a mirror of ghcr.io
		builder, mocks := setup(t)
		setMirror(mocks, "ghcr.io", "http://mirror.test:5000/ghcr")

		// When getting cache dir for OCI artifact
		cacheDir, err := builder.GetCacheDir("ghcr.io", "example/repo", "v1.0.0")

		// Then the name of the directory is the location on the mirror
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := filepath.Base(cacheDir); got != "http___mirror.test_5000_ghcr_example_repo_v1.0.0" {
			t.Errorf("Expected the location on the mirror, got %s", got)
		}
	})

	t.Run("IgnoresTheMirrorForTheOriginalRegistries", func(t *testing.T) {
		// Given a context with a mirror and a builder that reads from the original registries
		builder, mocks := setup(t)
		setMirror(mocks, "ghcr.io", "http://mirror.test:5000/ghcr")
		builder.UseOriginalRegistries(nil)

		// When getting cache dir for OCI artifact
		cacheDir, err := builder.GetCacheDir("ghcr.io", "example/repo", "v1.0.0")

		// Then the name of the directory is the original location
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := filepath.Base(cacheDir); got != "ghcr.io_example_repo_v1.0.0" {
			t.Errorf("Expected the original location, got %s", got)
		}
	})

	t.Run("ErrorWhenTheRegistrySettingsAreNotValid", func(t *testing.T) {
		// Given a context with two mirrors for ghcr.io
		builder, mocks := setup(t)
		setTwoMirrors(mocks)

		// When getting cache dir for OCI artifact
		_, err := builder.GetCacheDir("ghcr.io", "example/repo", "v1.0.0")

		// Then it fails
		if err == nil || !strings.Contains(err.Error(), "two mirrors") {
			t.Errorf("Expected an error about two mirrors, got %v", err)
		}
	})

	t.Run("HandlesComplexRegistryPaths", func(t *testing.T) {
		// Given a builder with project root
		builder, mocks := setup(t)

		// When getting cache dir with complex registry path
		cacheDir, err := builder.GetCacheDir("registry.example.com", "namespace/subnamespace/repo", "latest")

		// Then should return correct path with sanitized extraction key
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		expectedPath := filepath.Join(
			mocks.Runtime.ProjectRoot,
			".windsor",
			"cache",
			"oci",
			"registry.example.com_namespace_subnamespace_repo_latest",
		)
		if cacheDir != expectedPath {
			t.Errorf("Expected cache dir %s, got %s", expectedPath, cacheDir)
		}
	})

	t.Run("ErrorWhenProjectRootNotSet", func(t *testing.T) {
		// Given a builder without project root
		builder, mocks := setup(t)
		mocks.Runtime.ProjectRoot = ""

		// When getting cache dir
		_, err := builder.GetCacheDir("ghcr.io", "example/repo", "v1.0.0")

		// Then should return error
		if err == nil {
			t.Fatal("Expected error when project root is not set")
		}
		if !strings.Contains(err.Error(), "project root is not set") {
			t.Errorf("Expected error about project root, got %v", err)
		}
	})
}

func TestArtifactBuilder_Pull(t *testing.T) {
	setup := func(t *testing.T) (*artifact.ArtifactBuilder, *ArtifactMocks) {
		mocks := setupArtifactMocks(t)
		builder := artifact.NewArtifactBuilder(mocks.Runtime)
		builder.SetShims(mocks.Shims)

		// Set up OCI mocks
		mocks.Shims.ParseReference = func(ref string, opts ...name.Option) (name.Reference, error) {
			return nil, nil
		}

		mocks.Shims.RemoteImage = func(ref name.Reference, options ...remote.Option) (v1.Image, error) {
			return nil, nil
		}

		mocks.Shims.ImageLayers = func(img v1.Image) ([]v1.Layer, error) {
			return []v1.Layer{&mockLayer{}}, nil
		}

		testTarData := createTestTarGz(t, map[string][]byte{
			"metadata.yaml":       []byte("name: test\nversion: v1.0.0\n"),
			"_template/test.yaml": []byte("test content"),
		})

		mocks.Shims.LayerUncompressed = func(layer v1.Layer) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(testTarData)), nil
		}

		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		mocks.Shims.Create = func(name string) (io.WriteCloser, error) {
			dir := filepath.Dir(name)
			if err := os.MkdirAll(dir, 0755); err != nil {
				return nil, err
			}
			return os.Create(name)
		}

		return builder, mocks
	}

	t.Run("EmptyList", func(t *testing.T) {
		// Given an ArtifactBuilder with mocks
		builder, _ := setup(t)

		// When Pull is called with empty list
		artifacts, err := builder.Pull([]string{})

		// Then no error should occur
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}

		// And an empty map should be returned
		if len(artifacts) != 0 {
			t.Errorf("expected empty artifacts map, got %d items", len(artifacts))
		}
	})

	t.Run("NonOCIReferences", func(t *testing.T) {
		// Given an ArtifactBuilder with mocks
		builder, _ := setup(t)

		// When Pull is called with non-OCI references
		artifacts, err := builder.Pull([]string{
			"https://github.com/example/repo.git",
			"file:///local/path",
		})

		// Then no error should occur
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}

		// And an empty map should be returned
		if len(artifacts) != 0 {
			t.Errorf("expected empty artifacts map, got %d items", len(artifacts))
		}
	})

	t.Run("SingleOCIReferenceSuccess", func(t *testing.T) {
		// Given an ArtifactBuilder with mocks
		builder, _ := setup(t)

		// When Pull is called with one OCI reference
		artifacts, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})

		// Then no error should occur
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}

		// And the artifacts map should contain the cached data
		expectedKey := "registry.example.com/my-repo:v1.0.0"
		if len(artifacts) != 1 {
			t.Errorf("expected 1 artifact, got %d", len(artifacts))
		}
		if artifacts[expectedKey] == "" {
			t.Errorf("expected artifact cache path to be present")
		}
	})

	t.Run("WritesTheManifestDigestOfThePulledArtifact", func(t *testing.T) {
		// Given an ArtifactBuilder with mocks
		builder, _ := setup(t)

		// When Pull is called with one OCI reference
		artifacts, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// Then the cache holds the digest of the pulled image
		digest, err := artifact.ReadCachedDigest(artifacts["registry.example.com/my-repo:v1.0.0"])
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if digest != "sha256:"+testImageDigestHex {
			t.Errorf("expected the image digest, got %q", digest)
		}
	})

	t.Run("ReturnsErrorAndLeavesNoCacheWhenTheDigestWriteFails", func(t *testing.T) {
		// Given a cache whose digest file cannot be created
		builder, mocks := setup(t)
		create := mocks.Shims.Create
		mocks.Shims.Create = func(path string) (io.WriteCloser, error) {
			if filepath.Base(path) == "digest" {
				return nil, fmt.Errorf("disk full")
			}
			return create(path)
		}

		// When Pull is called
		_, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})

		// Then it fails and leaves no cache directory
		if err == nil || !strings.Contains(err.Error(), "failed to write the digest file") {
			t.Fatalf("expected a digest write error, got %v", err)
		}
		cacheDir, _ := builder.GetCacheDir("registry.example.com", "my-repo", "v1.0.0")
		if _, err := os.Stat(cacheDir); !os.IsNotExist(err) {
			t.Errorf("expected no cache directory after the failed write, got %v", err)
		}
	})

	t.Run("ReturnsErrorWhenTheImageDigestFails", func(t *testing.T) {
		// Given an image whose digest cannot be computed
		builder, mocks := setup(t)
		mocks.Shims.ImageDigest = func(img v1.Image) (v1.Hash, error) {
			return v1.Hash{}, fmt.Errorf("bad manifest")
		}

		// When Pull is called
		_, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})

		// Then it fails
		if err == nil || !strings.Contains(err.Error(), "failed to get image digest") {
			t.Errorf("expected a digest error, got %v", err)
		}
	})

	t.Run("PullsFromTheMirrorIntoTheDirectoryOfTheMirror", func(t *testing.T) {
		// Given a mirror for registry.example.com
		builder, mocks := setup(t)
		setMirror(mocks, "registry.example.com", "mirror.test:5000")
		var parsed []string
		mocks.Shims.ParseReference = func(ref string, opts ...name.Option) (name.Reference, error) {
			parsed = append(parsed, ref)
			return nil, nil
		}

		// When Pull is called with an upstream reference
		artifacts, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})

		// Then the download reads the mirror
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if len(parsed) != 1 || parsed[0] != "mirror.test:5000/my-repo:v1.0.0" {
			t.Errorf("expected the mirror reference, got %v", parsed)
		}

		// And the result keeps the upstream reference as the key of the mirror directory
		cacheDir := artifacts["registry.example.com/my-repo:v1.0.0"]
		if filepath.Base(cacheDir) != "mirror.test_5000_my-repo_v1.0.0" {
			t.Errorf("expected the directory of the mirror, got %v", artifacts)
		}
		source, err := os.ReadFile(filepath.Join(cacheDir, "source"))
		if err != nil || string(source) != "mirror.test:5000/my-repo:v1.0.0" {
			t.Errorf("expected the location on the mirror in the source file, got %q, %v", source, err)
		}
	})

	t.Run("MultipleOCIReferencesDifferentArtifacts", func(t *testing.T) {
		// Given an ArtifactBuilder with mocks
		builder, mocks := setup(t)

		// And mocks that return different data based on calls
		downloadCallCount := 0
		mocks.Shims.LayerUncompressed = func(layer v1.Layer) (io.ReadCloser, error) {
			downloadCallCount++
			testTarData := createTestTarGz(t, map[string][]byte{
				"metadata.yaml":       []byte(fmt.Sprintf("name: test%d\nversion: v1.0.0\n", downloadCallCount)),
				"_template/test.yaml": []byte(fmt.Sprintf("test content %d", downloadCallCount)),
			})
			return io.NopCloser(bytes.NewReader(testTarData)), nil
		}

		mocks.Shims.ReadAll = func(r io.Reader) ([]byte, error) {
			return io.ReadAll(r)
		}

		// When Pull is called with multiple different OCI references
		artifacts, err := builder.Pull([]string{
			"oci://registry.example.com/repo1:v1.0.0",
			"oci://registry.example.com/repo2:v2.0.0",
		})

		// Then no error should occur
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}

		// And the artifacts map should contain both entries
		if len(artifacts) != 2 {
			t.Errorf("expected 2 artifacts, got %d", len(artifacts))
		}

		// And both downloads should have happened
		if downloadCallCount != 2 {
			t.Errorf("expected 2 download calls, got %d", downloadCallCount)
		}

		// And both artifacts should be present
		key1 := "registry.example.com/repo1:v1.0.0"
		key2 := "registry.example.com/repo2:v2.0.0"
		if _, exists := artifacts[key1]; !exists {
			t.Errorf("expected artifact %s to exist", key1)
		}
		if _, exists := artifacts[key2]; !exists {
			t.Errorf("expected artifact %s to exist", key2)
		}
	})

	t.Run("MultipleOCIReferencesSameArtifact", func(t *testing.T) {
		// Given an ArtifactBuilder with mocks
		builder, mocks := setup(t)

		// And mocks that track download calls
		testTarData := createTestTarGz(t, map[string][]byte{
			"metadata.yaml":       []byte("name: test\nversion: v1.0.0\n"),
			"_template/test.yaml": []byte("test content"),
		})
		downloadCallCount := 0
		mocks.Shims.LayerUncompressed = func(layer v1.Layer) (io.ReadCloser, error) {
			downloadCallCount++
			return io.NopCloser(bytes.NewReader(testTarData)), nil
		}

		mocks.Shims.ReadAll = func(r io.Reader) ([]byte, error) {
			return io.ReadAll(r)
		}

		// When Pull is called with duplicate OCI references
		artifacts, err := builder.Pull([]string{
			"oci://registry.example.com/my-repo:v1.0.0",
			"oci://registry.example.com/my-repo:v1.0.0",
		})

		// Then no error should occur
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}

		// And the artifacts map should contain only one entry (deduplicated)
		if len(artifacts) != 1 {
			t.Errorf("expected 1 artifact, got %d", len(artifacts))
		}

		// And the download should only happen once (caching works)
		if downloadCallCount != 1 {
			t.Errorf("expected 1 download call, got %d", downloadCallCount)
		}

		expectedKey := "registry.example.com/my-repo:v1.0.0"
		if artifacts[expectedKey] == "" {
			t.Errorf("expected artifact cache path to be present")
		}
	})

	t.Run("ErrorParsingOCIReference", func(t *testing.T) {
		// Given an ArtifactBuilder with mocks
		builder, _ := setup(t)

		// When Pull is called with invalid OCI reference (missing repository part)
		_, err := builder.Pull([]string{"oci://registry.example.com:v1.0.0"})

		// Then an error should be returned
		if err == nil {
			t.Fatalf("expected an error, got nil")
		}

		// And the error should mention parsing
		if !strings.Contains(err.Error(), "failed to parse OCI reference") {
			t.Errorf("expected parse error, got %v", err)
		}
	})

	t.Run("ErrorDownloadingArtifact", func(t *testing.T) {
		// Given an ArtifactBuilder with mocks that fail at download
		builder, mocks := setup(t)

		mocks.Shims.ParseReference = func(ref string, opts ...name.Option) (name.Reference, error) {
			return nil, fmt.Errorf("download error")
		}

		// When Pull is called with valid OCI reference but download fails
		_, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})

		// Then an error should be returned
		if err == nil {
			t.Fatalf("expected an error, got nil")
		}

		// And the error should mention download failure
		if !strings.Contains(err.Error(), "failed to download OCI artifact") {
			t.Errorf("expected download error, got %v", err)
		}
	})

	t.Run("CachingPreventsRedundantDownloads", func(t *testing.T) {
		// Given an ArtifactBuilder with mocked dependencies
		mocks := setupArtifactMocks(t)
		builder := artifact.NewArtifactBuilder(mocks.Runtime)
		builder.SetShims(mocks.Shims)
		_ = shell.NewMockShell()

		testTarData := createTestTarGz(t, map[string][]byte{
			"metadata.yaml":       []byte("name: test\nversion: v1.0.0\n"),
			"_template/test.yaml": []byte("test content"),
		})

		// And download counter to track calls
		downloadCount := 0
		builder.Shims().ParseReference = func(ref string, opts ...name.Option) (name.Reference, error) {
			return &mockReference{}, nil
		}
		builder.Shims().RemoteImage = func(ref name.Reference, options ...remote.Option) (v1.Image, error) {
			return &mockImage{}, nil
		}
		builder.Shims().ImageLayers = func(img v1.Image) ([]v1.Layer, error) {
			return []v1.Layer{&mockLayer{}}, nil
		}
		builder.Shims().LayerUncompressed = func(layer v1.Layer) (io.ReadCloser, error) {
			downloadCount++
			return io.NopCloser(bytes.NewReader(testTarData)), nil
		}
		builder.Shims().Stat = os.Stat
		builder.Shims().Create = func(name string) (io.WriteCloser, error) {
			dir := filepath.Dir(name)
			if err := os.MkdirAll(dir, 0755); err != nil {
				return nil, err
			}
			return os.Create(name)
		}
		builder.Shims().RemoveAll = os.RemoveAll
		builder.Shims().Rename = os.Rename
		builder.Shims().MkdirAll = os.MkdirAll

		ociRefs := []string{
			"oci://registry.example.com/my-repo:v1.0.0",
			"oci://registry.example.com/my-repo:v1.0.0", // Same artifact - should be cached
		}

		// When Pull is called the first time
		artifacts1, err := builder.Pull(ociRefs)

		// Then no error should occur
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}

		// And one artifact should be returned
		if len(artifacts1) != 1 {
			t.Errorf("expected 1 artifact, got %d", len(artifacts1))
		}

		// And download should have happened once
		if downloadCount != 1 {
			t.Errorf("expected 1 download call, got %d", downloadCount)
		}

		// When Pull is called again with the same artifacts
		artifacts2, err := builder.Pull(ociRefs)

		// Then no error should occur
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}

		// And one artifact should be returned
		if len(artifacts2) != 1 {
			t.Errorf("expected 1 artifact, got %d", len(artifacts2))
		}

		// And download should NOT have happened again (still 1)
		if downloadCount != 1 {
			t.Errorf("expected 1 download call total (cached), got %d", downloadCount)
		}

		// And the artifact data should be identical
		expectedKey := "registry.example.com/my-repo:v1.0.0"
		if artifacts1[expectedKey] != artifacts2[expectedKey] {
			t.Errorf("cached artifact data should be identical")
		}
	})

	t.Run("RespectsNO_CACHEEnvironmentVariable", func(t *testing.T) {
		builder, mocks := setup(t)

		testTarData := createTestTarGz(t, map[string][]byte{
			"metadata.yaml":       []byte("name: test\nversion: v1.0.0\n"),
			"_template/test.yaml": []byte("test content"),
		})

		downloadCount := 0
		mocks.Shims.LayerUncompressed = func(layer v1.Layer) (io.ReadCloser, error) {
			downloadCount++
			return io.NopCloser(bytes.NewReader(testTarData)), nil
		}

		cacheDir, err := builder.GetCacheDir("registry.example.com", "my-repo", "v1.0.0")
		if err != nil {
			t.Fatalf("Failed to get cache dir: %v", err)
		}
		if err := os.MkdirAll(cacheDir, 0755); err != nil {
			t.Fatalf("Failed to create cache dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cacheDir, "artifact.tar"), testTarData, 0644); err != nil {
			t.Fatalf("Failed to write artifact.tar: %v", err)
		}
		mocks.Shims.Stat = os.Stat

		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			if key == "NO_CACHE" {
				return "true", true
			}
			return "", false
		}

		artifacts, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if len(artifacts) != 1 {
			t.Errorf("Expected 1 artifact, got %d", len(artifacts))
		}
		if downloadCount != 1 {
			t.Errorf("Expected 1 download (NO_CACHE bypasses cache), got %d", downloadCount)
		}
		expectedKey := "registry.example.com/my-repo:v1.0.0"
		cacheDir, exists := artifacts[expectedKey]
		if !exists {
			t.Errorf("Expected artifact cache directory, got none")
		}
		normalizedPath := filepath.ToSlash(cacheDir)
		if !strings.Contains(normalizedPath, ".windsor/cache") {
			t.Errorf("Expected cache directory path, got %s", cacheDir)
		}
	})

	t.Run("DownloadsEachReferenceOneTimeWithNO_CACHE", func(t *testing.T) {
		// Given NO_CACHE is set and a recorder owns the terminal
		builder, mocks := setup(t)
		downloadCount := countDownloads(t, mocks)
		setNoCache(mocks)
		mocks.Shims.Stat = os.Stat
		steps := recordSteps(t)

		// When Pull is called two times with the same reference
		ref := "oci://registry.example.com/my-repo:v1.0.0"
		first, err := builder.Pull([]string{ref})
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		second, err := builder.Pull([]string{ref})
		if err != nil {
			t.Fatalf("Expected no error on second call, got %v", err)
		}

		// Then it downloads the artifact one time and shows one step
		if *downloadCount != 1 {
			t.Errorf("Expected 1 download, got %d", *downloadCount)
		}
		expected := []string{"Loading OCI sources"}
		if !slices.Equal(*steps, expected) {
			t.Errorf("Expected steps %v, got %v", expected, *steps)
		}
		key := "registry.example.com/my-repo:v1.0.0"
		if second[key] == "" || second[key] != first[key] {
			t.Errorf("Expected cache directory %q, got %q", first[key], second[key])
		}
	})

	t.Run("DownloadsEachReferenceOneTimeForConcurrentCalls", func(t *testing.T) {
		// Given NO_CACHE is set, a recorder owns the terminal, and each download waits for the other
		builder, mocks := setup(t)
		setNoCache(mocks)
		mocks.Shims.Stat = os.Stat
		steps := recordSteps(t)
		data := createTestTarGz(t, map[string][]byte{"metadata.yaml": []byte("name: test\nversion: v1.0.0\n")})
		var mu sync.Mutex
		downloads := 0
		bothStarted := make(chan struct{})
		mocks.Shims.LayerUncompressed = func(layer v1.Layer) (io.ReadCloser, error) {
			mu.Lock()
			downloads++
			if downloads == 2 {
				close(bothStarted)
			}
			mu.Unlock()
			select {
			case <-bothStarted:
			case <-time.After(5 * time.Second):
				return nil, errors.New("the other download did not start")
			}
			return io.NopCloser(bytes.NewReader(data)), nil
		}

		// When goroutines call Pull at the same time with two references
		refs := []string{
			"oci://registry.example.com/repo-a:v1.0.0",
			"oci://registry.example.com/repo-b:v1.0.0",
		}
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = builder.Pull([]string{refs[i%len(refs)]})
			}()
		}
		wg.Wait()

		// Then it downloads each reference one time and shows one step
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if downloads != 2 {
			t.Errorf("Expected 2 downloads, got %d", downloads)
		}
		expected := []string{"Loading OCI sources"}
		if !slices.Equal(*steps, expected) {
			t.Errorf("Expected steps %v, got %v", expected, *steps)
		}
	})

	t.Run("ShowsOneStepForManyReferences", func(t *testing.T) {
		// Given a recorder owns the terminal
		builder, _ := setup(t)
		steps := recordSteps(t)

		// When Pull is called with two references
		_, err := builder.Pull([]string{
			"oci://registry.example.com/repo-b:v1.0.0",
			"oci://registry.example.com/repo-a:v1.0.0",
		})
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then it shows one step
		expected := []string{"Loading OCI sources"}
		if !slices.Equal(*steps, expected) {
			t.Errorf("Expected steps %v, got %v", expected, *steps)
		}
	})

	t.Run("DownloadsAgainWhenNO_CACHEFollowsADiskCacheHit", func(t *testing.T) {
		// Given a reference that the builder read from the disk cache
		builder, mocks := setup(t)
		downloadCount := countDownloads(t, mocks)
		cacheDir, err := builder.GetCacheDir("registry.example.com", "my-repo", "v1.0.0")
		if err != nil {
			t.Fatalf("Failed to get cache dir: %v", err)
		}
		if err := os.MkdirAll(cacheDir, 0755); err != nil {
			t.Fatalf("Failed to create cache dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(cacheDir, "artifact.tar"), []byte("old"), 0644); err != nil {
			t.Fatalf("Failed to write artifact.tar: %v", err)
		}
		mocks.Shims.Stat = os.Stat
		ref := "oci://registry.example.com/my-repo:v1.0.0"
		if _, err := builder.Pull([]string{ref}); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// When NO_CACHE is set and Pull is called again
		setNoCache(mocks)
		if _, err := builder.Pull([]string{ref}); err != nil {
			t.Fatalf("Expected no error on second call, got %v", err)
		}

		// Then it downloads the artifact, because the disk copy can be old
		if *downloadCount != 1 {
			t.Errorf("Expected 1 download, got %d", *downloadCount)
		}
	})

	t.Run("UsesDiskCacheWhenAvailable", func(t *testing.T) {
		builder, mocks := setup(t)

		cacheDir, err := builder.GetCacheDir("registry.example.com", "my-repo", "v1.0.0")
		if err != nil {
			t.Fatalf("Failed to get cache dir: %v", err)
		}

		if err := os.MkdirAll(cacheDir, 0755); err != nil {
			t.Fatalf("Failed to create cache dir: %v", err)
		}

		testTarData := createTestTarGz(t, map[string][]byte{
			"metadata.yaml":       []byte("name: test\nversion: v1.0.0\n"),
			"_template/test.yaml": []byte("test content"),
		})

		artifactTarPath := filepath.Join(cacheDir, "artifact.tar")
		if err := os.WriteFile(artifactTarPath, testTarData, 0644); err != nil {
			t.Fatalf("Failed to write artifact.tar: %v", err)
		}

		writeTestFile(t, filepath.Join(cacheDir, "source"), "registry.example.com/my-repo:v1.0.0")
		mocks.Shims.ReadFile = os.ReadFile
		count := countDownloads(t, mocks)

		mocks.Shims.Stat = os.Stat

		artifacts, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if len(artifacts) != 1 {
			t.Errorf("Expected 1 artifact, got %d", len(artifacts))
		}
		if artifacts["registry.example.com/my-repo:v1.0.0"] == "" {
			t.Error("Expected cache directory path, got empty string")
		}
		if *count != 0 {
			t.Errorf("Expected no download, got %d", *count)
		}
	})

	t.Run("PopulatesInMemoryCacheWhenReadingFromDisk", func(t *testing.T) {
		builder, mocks := setup(t)

		cacheDir, err := builder.GetCacheDir("registry.example.com", "my-repo", "v1.0.0")
		if err != nil {
			t.Fatalf("Failed to get cache dir: %v", err)
		}

		if err := os.MkdirAll(cacheDir, 0755); err != nil {
			t.Fatalf("Failed to create cache dir: %v", err)
		}

		testTarData := createTestTarGz(t, map[string][]byte{
			"metadata.yaml":       []byte("name: test\nversion: v1.0.0\n"),
			"_template/test.yaml": []byte("test content"),
		})

		artifactTarPath := filepath.Join(cacheDir, "artifact.tar")
		if err := os.WriteFile(artifactTarPath, testTarData, 0644); err != nil {
			t.Fatalf("Failed to write artifact.tar: %v", err)
		}

		writeTestFile(t, filepath.Join(cacheDir, "source"), "registry.example.com/my-repo:v1.0.0")
		mocks.Shims.ReadFile = os.ReadFile
		count := countDownloads(t, mocks)

		mocks.Shims.Stat = os.Stat

		cacheKey := "registry.example.com/my-repo:v1.0.0"

		// When Pull is called the first time (should read from disk)
		artifacts1, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		// And one artifact should be returned
		if len(artifacts1) != 1 {
			t.Errorf("Expected 1 artifact, got %d", len(artifacts1))
		}

		// And artifact data should match
		if artifacts1[cacheKey] == "" {
			t.Error("Expected cache directory path to be returned")
		}

		// Cache directory should exist
		if artifacts1[cacheKey] == "" {
			t.Error("Expected cache directory path to be returned")
		}

		// When Pull is called again with the same reference
		artifacts2, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected no error on second call, got %v", err)
		}

		// And one artifact should be returned
		if len(artifacts2) != 1 {
			t.Errorf("Expected 1 artifact on second call, got %d", len(artifacts2))
		}

		// And artifact data should match
		if artifacts2[cacheKey] == "" {
			t.Error("Expected artifact data to match on second call")
		}
		if *count != 0 {
			t.Errorf("Expected no download, got %d", *count)
		}
	})

	t.Run("RemovesCorruptedCacheAndFallsBackToDownloadWhenReadFileFails", func(t *testing.T) {
		builder, mocks := setup(t)

		cacheDir, err := builder.GetCacheDir("registry.example.com", "my-repo", "v1.0.0")
		if err != nil {
			t.Fatalf("Failed to get cache dir: %v", err)
		}

		if err := os.MkdirAll(cacheDir, 0755); err != nil {
			t.Fatalf("Failed to create cache dir: %v", err)
		}

		artifactTarPath := filepath.Join(cacheDir, "artifact.tar")

		testTarData := createTestTarGz(t, map[string][]byte{
			"metadata.yaml":       []byte("name: test\nversion: v1.0.0\n"),
			"_template/test.yaml": []byte("test content"),
		})

		downloadCount := 0
		mocks.Shims.LayerUncompressed = func(layer v1.Layer) (io.ReadCloser, error) {
			downloadCount++
			return io.NopCloser(bytes.NewReader(testTarData)), nil
		}

		cacheRemoved := false
		originalRemoveAll := mocks.Shims.RemoveAll
		mocks.Shims.RemoveAll = func(path string) error {
			if path == cacheDir && !cacheRemoved {
				cacheRemoved = true
			}
			return originalRemoveAll(path)
		}

		cacheDirExists := true
		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			if name == cacheDir {
				if !cacheDirExists {
					return nil, os.ErrNotExist
				}
				return &mockFileInfo{name: filepath.Base(name), isDir: true}, nil
			}
			if name == artifactTarPath {
				if !cacheDirExists {
					return nil, os.ErrNotExist
				}
				return &mockFileInfo{name: filepath.Base(name), isDir: false}, nil
			}
			return os.Stat(name)
		}

		readFileCallCount := 0
		mocks.Shims.ReadFile = func(name string) ([]byte, error) {
			if name == artifactTarPath {
				readFileCallCount++
				if readFileCallCount == 1 {
					cacheDirExists = false
					return nil, fmt.Errorf("read error")
				}
			}
			return os.ReadFile(name)
		}
		mocks.Shims.RemoveAll = func(path string) error {
			if path == cacheDir {
				cacheDirExists = false
				cacheRemoved = true
			}
			return os.RemoveAll(path)
		}
		mocks.Shims.ParseReference = func(ref string, opts ...name.Option) (name.Reference, error) {
			return &mockReference{}, nil
		}
		mocks.Shims.RemoteImage = func(ref name.Reference, options ...remote.Option) (v1.Image, error) {
			return &mockImage{}, nil
		}
		mocks.Shims.ImageLayers = func(img v1.Image) ([]v1.Layer, error) {
			return []v1.Layer{&mockLayer{}}, nil
		}
		mocks.Shims.Create = func(name string) (io.WriteCloser, error) {
			dir := filepath.Dir(name)
			if err := os.MkdirAll(dir, 0755); err != nil {
				return nil, err
			}
			return os.Create(name)
		}
		mocks.Shims.Rename = os.Rename
		mocks.Shims.MkdirAll = os.MkdirAll

		artifacts, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})

		if err != nil {
			t.Errorf("Expected no error (graceful fallback), got %v", err)
		}
		if len(artifacts) != 1 {
			t.Errorf("Expected 1 artifact, got %d", len(artifacts))
		}
		if !cacheRemoved {
			t.Error("Expected corrupted cache to be removed, but it was not")
		}
		if downloadCount != 1 {
			t.Errorf("Expected 1 download (fallback after cache corruption), got %d", downloadCount)
		}
	})

	t.Run("RemovesCorruptedCacheDirectory", func(t *testing.T) {
		builder, mocks := setup(t)

		cacheDir, err := builder.GetCacheDir("registry.example.com", "my-repo", "v1.0.0")
		if err != nil {
			t.Fatalf("Failed to get cache dir: %v", err)
		}

		if err := os.MkdirAll(cacheDir, 0755); err != nil {
			t.Fatalf("Failed to create cache dir: %v", err)
		}

		cacheRemoved := false
		originalRemoveAll := mocks.Shims.RemoveAll
		mocks.Shims.RemoveAll = func(path string) error {
			if path == cacheDir {
				cacheRemoved = true
			}
			return originalRemoveAll(path)
		}

		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			if name == cacheDir {
				return &mockFileInfo{name: filepath.Base(name), isDir: true}, nil
			}
			return nil, fmt.Errorf("stat error")
		}

		testTarData := createTestTarGz(t, map[string][]byte{
			"metadata.yaml":       []byte("name: test\nversion: v1.0.0\n"),
			"_template/test.yaml": []byte("test content"),
		})

		mocks.Shims.LayerUncompressed = func(layer v1.Layer) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(testTarData)), nil
		}

		artifacts, err := builder.Pull([]string{"oci://registry.example.com/my-repo:v1.0.0"})

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if len(artifacts) != 1 {
			t.Errorf("Expected 1 artifact, got %d", len(artifacts))
		}
		if !cacheRemoved {
			t.Error("Expected corrupted cache directory to be removed, but it was not")
		}
	})

	t.Run("CachingWorksWithMixedNewAndCachedArtifacts", func(t *testing.T) {
		// Given an ArtifactBuilder with mocked dependencies
		mocks := setupArtifactMocks(t)
		builder := artifact.NewArtifactBuilder(mocks.Runtime)
		builder.SetShims(mocks.Shims)
		_ = shell.NewMockShell()

		testTarData := createTestTarGz(t, map[string][]byte{
			"metadata.yaml":       []byte("name: test\nversion: v1.0.0\n"),
			"_template/test.yaml": []byte("test content"),
		})

		// And download counter to track calls
		downloadCount := 0
		builder.Shims().ParseReference = func(ref string, opts ...name.Option) (name.Reference, error) {
			return &mockReference{}, nil
		}
		builder.Shims().RemoteImage = func(ref name.Reference, options ...remote.Option) (v1.Image, error) {
			return &mockImage{}, nil
		}
		builder.Shims().ImageLayers = func(img v1.Image) ([]v1.Layer, error) {
			return []v1.Layer{&mockLayer{}}, nil
		}
		builder.Shims().LayerUncompressed = func(layer v1.Layer) (io.ReadCloser, error) {
			downloadCount++
			return io.NopCloser(bytes.NewReader(testTarData)), nil
		}
		builder.Shims().ReadAll = func(r io.Reader) ([]byte, error) {
			return io.ReadAll(r)
		}
		builder.Shims().Stat = os.Stat
		builder.Shims().MkdirAll = os.MkdirAll
		builder.Shims().Create = func(name string) (io.WriteCloser, error) {
			dir := filepath.Dir(name)
			if err := os.MkdirAll(dir, 0755); err != nil {
				return nil, err
			}
			return os.Create(name)
		}
		builder.Shims().RemoveAll = os.RemoveAll
		builder.Shims().Rename = os.Rename

		// When Pull is called with one artifact
		artifacts1, err := builder.Pull([]string{"oci://registry.example.com/repo1:v1.0.0"})
		if err != nil {
			t.Fatalf("failed to pull first artifact: %v", err)
		}

		// Then one download should have occurred
		if downloadCount != 1 {
			t.Errorf("expected 1 download call, got %d", downloadCount)
		}

		// When Pull is called with the cached artifact plus a new one
		artifacts2, err := builder.Pull([]string{
			"oci://registry.example.com/repo1:v1.0.0", // Cached
			"oci://registry.example.com/repo2:v2.0.0", // New
		})

		// Then no error should occur
		if err != nil {
			t.Errorf("expected no error, got %v", err)
		}

		// And two artifacts should be returned
		if len(artifacts2) != 2 {
			t.Errorf("expected 2 artifacts, got %d", len(artifacts2))
		}

		// And only one additional download should have occurred (total 2)
		if downloadCount != 2 {
			t.Errorf("expected 2 download calls total, got %d", downloadCount)
		}

		// And both cached and new artifacts should be present
		key1 := "registry.example.com/repo1:v1.0.0"
		key2 := "registry.example.com/repo2:v2.0.0"
		if _, exists := artifacts2[key1]; !exists {
			t.Errorf("expected cached artifact %s to exist", key1)
		}
		if _, exists := artifacts2[key2]; !exists {
			t.Errorf("expected new artifact %s to exist", key2)
		}

		// And the cached artifact should be identical to the first call
		if artifacts1[key1] != artifacts2[key1] {
			t.Errorf("cached artifact data should be identical")
		}
	})
}

func TestArtifactBuilder_Pull_Extraction(t *testing.T) {
	const ref = "oci://registry.example.com/my-repo:v1.0.0"

	setup := func(t *testing.T, entries []tarEntry) (*artifact.ArtifactBuilder, *ArtifactMocks, string) {
		t.Helper()
		mocks := setupArtifactMocks(t)
		useDiskShims(mocks.Shims)
		serveArchive(t, mocks, entries)
		builder := artifact.NewArtifactBuilder(mocks.Runtime)
		builder.SetShims(mocks.Shims)
		cacheDir, err := builder.GetCacheDir("registry.example.com", "my-repo", "v1.0.0")
		if err != nil {
			t.Fatalf("failed to get the cache directory: %v", err)
		}
		return builder, mocks, cacheDir
	}

	blueprint := []tarEntry{
		{name: "metadata.yaml", content: "name: test\n", mode: 0644},
		{name: "_template/schemas/", mode: 0755, dir: true},
		{name: "_template/blueprint.yaml", content: "kind: Blueprint\n", mode: 0644},
		{name: "kustomize/app/kustomization.yaml", content: "resources: []\n", mode: 0644},
		{name: "terraform/module/run.sh", content: "#!/bin/sh\n", mode: 0755},
		{name: "docs/", mode: 0755, dir: true},
		{name: "docs/index.md", content: "# Docs\n", mode: 0644},
	}

	t.Run("ExtractsOnlyTheBlueprintFilesWithTheirModes", func(t *testing.T) {
		// Given an archive with blueprint files and one other file
		builder, _, cacheDir := setup(t, blueprint)

		// When Pull is called
		if _, err := builder.Pull([]string{ref}); err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// Then the cache has the blueprint files, the archive, and the digest
		for path, want := range map[string]os.FileMode{
			"metadata.yaml":                    0644,
			"_template/blueprint.yaml":         0644,
			"kustomize/app/kustomization.yaml": 0644,
			"terraform/module/run.sh":          0755,
			"artifact.tar":                     0,
			"digest":                           0,
		} {
			info, err := os.Stat(filepath.Join(cacheDir, path))
			if err != nil {
				t.Errorf("expected %s in the cache, got %v", path, err)
				continue
			}
			if want != 0 && goruntime.GOOS != "windows" && info.Mode().Perm() != want {
				t.Errorf("expected mode %v for %s, got %v", want, path, info.Mode().Perm())
			}
		}
		if _, err := os.Stat(filepath.Join(cacheDir, "docs")); !os.IsNotExist(err) {
			t.Errorf("expected no docs directory in the cache, got %v", err)
		}
	})

	for name, path := range map[string]string{
		"RejectsAParentDirectory":       "../evil.yaml",
		"RejectsAParentBelowATemplate":  "_template/../../evil.yaml",
		"RejectsAUnixAbsolutePath":      "/etc/evil.yaml",
		"RejectsAWindowsAbsolutePath":   "C:/evil.yaml",
		"RejectsALowerCaseWindowsDrive": "c:/evil.yaml",
	} {
		t.Run(name, func(t *testing.T) {
			// Given an archive with an unsafe path
			builder, mocks, cacheDir := setup(t, []tarEntry{{name: path, content: "evil", mode: 0644}})

			// When Pull is called
			_, err := builder.Pull([]string{ref})

			// Then it fails and writes no file
			if err == nil || !strings.Contains(err.Error(), "invalid path in tar archive") {
				t.Fatalf("expected an invalid path error, got %v", err)
			}
			assertNoCacheEntry(t, cacheDir)
			if found := findFiles(t, mocks.Runtime.ProjectRoot, "evil.yaml"); len(found) != 0 {
				t.Errorf("expected no file from the unsafe path, got %v", found)
			}
		})
	}

	failOn := func(suffix string) func(string) error {
		return func(path string) error {
			if strings.HasSuffix(filepath.ToSlash(path), suffix) {
				return fmt.Errorf("disk error")
			}
			return nil
		}
	}

	for name, tc := range map[string]struct {
		fault func(*artifact.Shims)
		want  string
	}{
		"ErrorWhenTheArchiveCannotBeRead": {
			fault: func(s *artifact.Shims) {
				s.NewTarReader = func(io.Reader) artifact.TarReader {
					return &mockTarReader{nextFunc: func() (*tar.Header, error) { return nil, fmt.Errorf("bad header") }}
				}
			},
			want: "failed to read tar header",
		},
		"ErrorWhenTheTemporaryDirectoryCannotBeCreated": {
			fault: func(s *artifact.Shims) { failMkdir(s, failOn(".tmp")) },
			want:  "failed to create temporary extraction directory",
		},
		"ErrorWhenADirectoryCannotBeCreated": {
			fault: func(s *artifact.Shims) { failMkdir(s, failOn("/_template/schemas")) },
			want:  "failed to create directory",
		},
		"ErrorWhenAParentDirectoryCannotBeCreated": {
			fault: func(s *artifact.Shims) { failMkdir(s, failOn("/kustomize/app")) },
			want:  "failed to create parent directory for",
		},
		"ErrorWhenAFileCannotBeCreated": {
			fault: func(s *artifact.Shims) { failCreate(s, failOn("/blueprint.yaml")) },
			want:  "failed to create file",
		},
		"ErrorWhenAFileCannotBeWritten": {
			fault: func(s *artifact.Shims) {
				s.Copy = func(io.Writer, io.Reader) (int64, error) { return 0, fmt.Errorf("disk error") }
			},
			want: "failed to write file",
		},
		"ReportsTheWriteErrorBeforeTheCloseError": {
			fault: func(s *artifact.Shims) {
				replaceFile(s, "/metadata.yaml", &errorCloseWriteCloser{})
				s.Copy = func(io.Writer, io.Reader) (int64, error) { return 0, fmt.Errorf("disk error") }
			},
			want: "failed to write file",
		},
		"ErrorWhenAFileCannotBeClosed": {
			fault: func(s *artifact.Shims) { replaceFile(s, "/metadata.yaml", &errorCloseWriteCloser{}) },
			want:  "failed to close file",
		},
		"ErrorWhenTheFileModeCannotBeSet": {
			fault: func(s *artifact.Shims) {
				s.Chmod = func(string, os.FileMode) error { return fmt.Errorf("disk error") }
			},
			want: "failed to set file permissions for",
		},
		"ErrorWhenTheArchiveCopyCannotBeCreated": {
			fault: func(s *artifact.Shims) { failCreate(s, failOn("/artifact.tar")) },
			want:  "failed to create artifact.tar file",
		},
		"ErrorWhenTheArchiveCopyCannotBeWritten": {
			fault: func(s *artifact.Shims) { replaceFile(s, "/artifact.tar", &errorWriteCloser{}) },
			want:  "failed to write artifact.tar file",
		},
		"ErrorWhenTheArchiveCopyCannotBeClosed": {
			fault: func(s *artifact.Shims) { replaceFile(s, "/artifact.tar", &errorCloseWriteCloser{}) },
			want:  "failed to close artifact.tar file",
		},
		"ErrorWhenTheSourceCannotBeWritten": {
			fault: func(s *artifact.Shims) { replaceFile(s, "/source", &errorWriteCloser{}) },
			want:  "failed to write source file",
		},
		"ErrorWhenTheDigestCannotBeWritten": {
			fault: func(s *artifact.Shims) { replaceFile(s, "/digest", &errorWriteCloser{}) },
			want:  "failed to write the digest file",
		},
		"ErrorWhenTheParentOfTheCacheEntryCannotBeCreated": {
			fault: func(s *artifact.Shims) { failMkdir(s, failOn("/oci")) },
			want:  "failed to create parent directory",
		},
		"ErrorWhenTheTemporaryDirectoryCannotBeRenamed": {
			fault: func(s *artifact.Shims) {
				s.Rename = func(string, string) error { return fmt.Errorf("disk error") }
			},
			want: "failed to rename temporary extraction directory",
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a cache with one file operation that fails
			builder, mocks, cacheDir := setup(t, blueprint)
			tc.fault(mocks.Shims)

			// When Pull is called
			_, err := builder.Pull([]string{ref})

			// Then it fails and leaves no cache entry
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected an error with %q, got %v", tc.want, err)
			}
			assertNoCacheEntry(t, cacheDir)
		})
	}

	t.Run("KeepsTheFirstErrorWhenTheCleanupFails", func(t *testing.T) {
		// Given a cache where the rename and the cleanup fail
		builder, mocks, _ := setup(t, blueprint)
		mocks.Shims.Rename = func(string, string) error { return fmt.Errorf("rename error") }
		mocks.Shims.RemoveAll = func(string) error { return fmt.Errorf("cleanup error") }

		// When Pull is called
		_, err := builder.Pull([]string{ref})

		// Then it returns the rename error
		if err == nil || !strings.Contains(err.Error(), "rename error") {
			t.Errorf("expected the rename error, got %v", err)
		}
	})

	t.Run("RemovesATemporaryDirectoryThatAnEarlierPullLeft", func(t *testing.T) {
		// Given a temporary directory with an old file
		builder, _, cacheDir := setup(t, blueprint)
		writeTestFile(t, filepath.Join(cacheDir+".tmp", "_template", "old.yaml"), "old")

		// When Pull is called
		if _, err := builder.Pull([]string{ref}); err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// Then the cache entry does not have the old file
		if _, err := os.Stat(filepath.Join(cacheDir, "_template", "old.yaml")); !os.IsNotExist(err) {
			t.Errorf("expected no old file in the cache entry, got %v", err)
		}
	})

	t.Run("ErrorWhenAnOldTemporaryDirectoryCannotBeRemoved", func(t *testing.T) {
		// Given an old temporary directory that cannot be removed
		builder, mocks, cacheDir := setup(t, blueprint)
		writeTestFile(t, filepath.Join(cacheDir+".tmp", "metadata.yaml"), "old")
		mocks.Shims.RemoveAll = func(string) error { return fmt.Errorf("disk error") }

		// When Pull is called
		_, err := builder.Pull([]string{ref})

		// Then it fails
		if err == nil || !strings.Contains(err.Error(), "failed to clean up existing temporary") {
			t.Errorf("expected a cleanup error, got %v", err)
		}
	})

	t.Run("DownloadsAgainWhenTheCachedArchiveIsEmpty", func(t *testing.T) {
		// Given a cache entry with an empty archive
		builder, mocks, cacheDir := setup(t, blueprint)
		writeTestFile(t, filepath.Join(cacheDir, "artifact.tar"), "")
		count := countDownloads(t, mocks)

		// When Pull is called
		_, err := builder.Pull([]string{ref})

		// Then it downloads the artifact
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if *count != 1 {
			t.Errorf("expected 1 download, got %d", *count)
		}
	})

	t.Run("UsesACacheEntryWithTheSameSource", func(t *testing.T) {
		// Given a cache entry that records the location of the reference
		builder, mocks, cacheDir := setup(t, blueprint)
		writeTestFile(t, filepath.Join(cacheDir, "artifact.tar"), "old")
		writeTestFile(t, filepath.Join(cacheDir, "source"), "registry.example.com/my-repo:v1.0.0")
		count := countDownloads(t, mocks)

		// When Pull is called
		_, err := builder.Pull([]string{ref})

		// Then it does not download the artifact
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if *count != 0 {
			t.Errorf("expected no download, got %d", *count)
		}
	})

	t.Run("UsesACacheEntryWithNoSource", func(t *testing.T) {
		// Given a cache entry of an older CLI, which has no source
		builder, mocks, cacheDir := setup(t, blueprint)
		writeTestFile(t, filepath.Join(cacheDir, "artifact.tar"), "old")
		count := countDownloads(t, mocks)

		// When Pull is called
		_, err := builder.Pull([]string{ref})

		// Then it does not download the artifact
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if *count != 0 {
			t.Errorf("expected no download, got %d", *count)
		}
	})

	for name, source := range map[string]string{
		"DownloadsAgainFromTheOriginalRegistryWhenTheCacheEntryHasNoSource": "",
		"DownloadsAgainWhenTheCacheEntryHasAnotherSource":                   "mirror.test/my-repo:v1.0.0",
	} {
		t.Run(name, func(t *testing.T) {
			// Given a cache entry that does not record the location of the reference
			builder, mocks, cacheDir := setup(t, blueprint)
			if source == "" {
				builder.UseOriginalRegistries(nil)
			}
			writeTestFile(t, filepath.Join(cacheDir, "artifact.tar"), "old")
			if source != "" {
				writeTestFile(t, filepath.Join(cacheDir, "source"), source)
			}
			count := countDownloads(t, mocks)

			// When Pull is called
			_, err := builder.Pull([]string{ref})

			// Then it downloads the artifact and records the location
			if err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
			if *count != 1 {
				t.Errorf("expected 1 download, got %d", *count)
			}
			got, err := os.ReadFile(filepath.Join(cacheDir, "source"))
			if err != nil || string(got) != "registry.example.com/my-repo:v1.0.0" {
				t.Errorf("expected the location of the reference, got %q, %v", got, err)
			}
		})
	}

	t.Run("DownloadsOneTimeForTwoReferencesWithOneLocation", func(t *testing.T) {
		// Given NO_CACHE, a mirror, and one reference to the registry and one to its mirror
		builder, mocks, _ := setup(t, blueprint)
		setNoCache(mocks)
		setMirror(mocks, "registry.example.com", "mirror.test")
		count := countDownloads(t, mocks)

		// When concurrent calls pull the two references
		var group sync.WaitGroup
		errs := make([]error, 2)
		for i, ref := range []string{ref, "oci://mirror.test/my-repo:v1.0.0"} {
			group.Go(func() { _, errs[i] = builder.Pull([]string{ref}) })
		}
		group.Wait()

		// Then the artifact is downloaded one time
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if *count != 1 {
			t.Errorf("expected 1 download, got %d", *count)
		}
	})

	t.Run("KeepsACacheEntryWithNoSourceWhenTheDownloadFails", func(t *testing.T) {
		// Given a cache entry with no source and an original registry that does not answer
		builder, mocks, cacheDir := setup(t, blueprint)
		builder.UseOriginalRegistries(nil)
		writeTestFile(t, filepath.Join(cacheDir, "artifact.tar"), "old")
		mocks.Shims.RemoteImage = func(name.Reference, ...remote.Option) (v1.Image, error) {
			return nil, fmt.Errorf("network error")
		}

		// When Pull is called
		_, err := builder.Pull([]string{ref})

		// Then it fails and keeps the cache entry
		if err == nil || !strings.Contains(err.Error(), "network error") {
			t.Fatalf("expected a network error, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(cacheDir, "artifact.tar")); statErr != nil {
			t.Errorf("expected the cache entry, got %v", statErr)
		}
	})

	t.Run("ErrorWhenACorruptedCacheEntryCannotBeRemoved", func(t *testing.T) {
		// Given a cache entry with an empty archive that cannot be removed
		builder, mocks, cacheDir := setup(t, blueprint)
		writeTestFile(t, filepath.Join(cacheDir, "artifact.tar"), "")
		mocks.Shims.RemoveAll = func(string) error { return fmt.Errorf("disk error") }

		// When Pull is called
		_, err := builder.Pull([]string{ref})

		// Then it fails
		if err == nil || !strings.Contains(err.Error(), "failed to remove corrupted OCI cache directory") {
			t.Errorf("expected a remove error, got %v", err)
		}
	})

	t.Run("ErrorWhenTheOldCacheEntryCannotBeReplaced", func(t *testing.T) {
		// Given NO_CACHE and a cache entry that cannot be removed
		builder, mocks, cacheDir := setup(t, blueprint)
		setNoCache(mocks)
		writeTestFile(t, filepath.Join(cacheDir, "artifact.tar"), "old")
		mocks.Shims.RemoveAll = func(path string) error {
			if path == cacheDir {
				return fmt.Errorf("disk error")
			}
			return os.RemoveAll(path)
		}

		// When Pull is called
		_, err := builder.Pull([]string{ref})

		// Then it fails and keeps the old cache entry
		if err == nil || !strings.Contains(err.Error(), "failed to remove existing extraction directory") {
			t.Fatalf("expected a remove error, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(cacheDir, "artifact.tar")); statErr != nil {
			t.Errorf("expected the old cache entry, got %v", statErr)
		}
	})
}

func TestArtifactBuilder_ExtractModulePath(t *testing.T) {
	setup := func(t *testing.T) (*artifact.ArtifactBuilder, *ArtifactMocks) {
		t.Helper()
		mocks := setupArtifactMocks(t)
		builder := artifact.NewArtifactBuilder(mocks.Runtime)
		builder.SetShims(mocks.Shims)
		return builder, mocks
	}

	t.Run("SuccessWhenModuleAlreadyExtracted", func(t *testing.T) {
		builder, mocks := setup(t)
		tmpDir := t.TempDir()
		mocks.Runtime.ProjectRoot = tmpDir

		cacheDir, err := builder.GetCacheDir("registry", "repo", "tag")
		if err != nil {
			t.Fatalf("Failed to get cache dir: %v", err)
		}

		modulePath := "terraform/test-module"
		fullModulePath := filepath.Join(cacheDir, modulePath)
		if err := os.MkdirAll(fullModulePath, 0755); err != nil {
			t.Fatalf("Failed to create module directory: %v", err)
		}

		mocks.Shims.Stat = os.Stat

		result, err := builder.ExtractModulePath("registry", "repo", "tag", modulePath)

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if result != fullModulePath {
			t.Errorf("Expected path %s, got %s", fullModulePath, result)
		}
	})

	t.Run("SuccessWhenExtractingModule", func(t *testing.T) {
		builder, mocks := setup(t)
		tmpDir := t.TempDir()
		mocks.Runtime.ProjectRoot = tmpDir

		cacheDir, err := builder.GetCacheDir("registry", "repo", "tag")
		if err != nil {
			t.Fatalf("Failed to get cache dir: %v", err)
		}

		modulePath := "terraform/test-module"
		testTarData := createTestTarGz(t, map[string][]byte{
			"terraform/test-module/main.tf":      []byte("resource \"test\" {}"),
			"terraform/test-module/variables.tf": []byte("variable \"test\" {}"),
		})

		artifactTarPath := filepath.Join(cacheDir, "artifact.tar")
		if err := os.MkdirAll(cacheDir, 0755); err != nil {
			t.Fatalf("Failed to create cache dir: %v", err)
		}
		if err := os.WriteFile(artifactTarPath, testTarData, 0644); err != nil {
			t.Fatalf("Failed to write artifact.tar: %v", err)
		}

		mocks.Shims.Stat = os.Stat
		mocks.Shims.ReadFile = os.ReadFile
		mocks.Shims.NewBytesReader = bytes.NewReader
		mocks.Shims.NewTarReader = func(r io.Reader) artifact.TarReader {
			return tar.NewReader(r)
		}
		mocks.Shims.MkdirAll = os.MkdirAll
		mocks.Shims.Create = func(name string) (io.WriteCloser, error) {
			return os.Create(name)
		}
		mocks.Shims.Copy = io.Copy
		mocks.Shims.Chmod = os.Chmod

		result, err := builder.ExtractModulePath("registry", "repo", "tag", modulePath)

		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		expectedPath := filepath.Join(cacheDir, modulePath)
		if result != expectedPath {
			t.Errorf("Expected path %s, got %s", expectedPath, result)
		}

		mainTfPath := filepath.Join(result, "main.tf")
		if _, err := os.Stat(mainTfPath); err != nil {
			t.Errorf("Expected main.tf to exist, got error: %v", err)
		}
	})

	t.Run("ErrorWhenGetCacheDirFails", func(t *testing.T) {
		builder, mocks := setup(t)
		mocks.Runtime.ProjectRoot = ""

		_, err := builder.ExtractModulePath("registry", "repo", "tag", "terraform/module")

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "failed to get cache directory") {
			t.Errorf("Expected cache directory error, got %v", err)
		}
	})

	t.Run("ErrorWhenReadFileFails", func(t *testing.T) {
		builder, mocks := setup(t)
		tmpDir := t.TempDir()
		mocks.Runtime.ProjectRoot = tmpDir

		cacheDir, err := builder.GetCacheDir("registry", "repo", "tag")
		if err != nil {
			t.Fatalf("Failed to get cache dir: %v", err)
		}

		if err := os.MkdirAll(cacheDir, 0755); err != nil {
			t.Fatalf("Failed to create cache dir: %v", err)
		}

		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		mocks.Shims.ReadFile = func(name string) ([]byte, error) {
			return nil, os.ErrNotExist
		}

		_, err = builder.ExtractModulePath("registry", "repo", "tag", "terraform/module")

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "failed to read cached artifact.tar") {
			t.Errorf("Expected read file error, got %v", err)
		}
	})

	t.Run("ErrorWhenExtractTarEntriesFails", func(t *testing.T) {
		builder, mocks := setup(t)
		tmpDir := t.TempDir()
		mocks.Runtime.ProjectRoot = tmpDir

		cacheDir, err := builder.GetCacheDir("registry", "repo", "tag")
		if err != nil {
			t.Fatalf("Failed to get cache dir: %v", err)
		}

		testTarData := createTestTarGz(t, map[string][]byte{
			"terraform/test-module/main.tf": []byte("resource \"test\" {}"),
		})

		artifactTarPath := filepath.Join(cacheDir, "artifact.tar")
		if err := os.MkdirAll(cacheDir, 0755); err != nil {
			t.Fatalf("Failed to create cache dir: %v", err)
		}
		if err := os.WriteFile(artifactTarPath, testTarData, 0644); err != nil {
			t.Fatalf("Failed to write artifact.tar: %v", err)
		}

		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		mocks.Shims.ReadFile = os.ReadFile
		mocks.Shims.NewBytesReader = bytes.NewReader
		mocks.Shims.NewTarReader = func(r io.Reader) artifact.TarReader {
			return &mockTarReader{
				nextFunc: func() (*tar.Header, error) {
					return nil, fmt.Errorf("tar read error")
				},
			}
		}

		_, err = builder.ExtractModulePath("registry", "repo", "tag", "terraform/test-module")

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "failed to extract module path from artifact") {
			t.Errorf("Expected extract error, got %v", err)
		}
	})

	t.Run("ErrorWhenModulePathDoesNotExistInArtifact", func(t *testing.T) {
		builder, mocks := setup(t)
		tmpDir := t.TempDir()
		mocks.Runtime.ProjectRoot = tmpDir

		cacheDir, err := builder.GetCacheDir("registry", "repo", "tag")
		if err != nil {
			t.Fatalf("Failed to get cache dir: %v", err)
		}

		testTarData := createTestTarGz(t, map[string][]byte{
			"terraform/other-module/main.tf": []byte("resource \"test\" {}"),
			"_template/some-file.yaml":       []byte("content"),
		})

		artifactTarPath := filepath.Join(cacheDir, "artifact.tar")
		if err := os.MkdirAll(cacheDir, 0755); err != nil {
			t.Fatalf("Failed to create cache dir: %v", err)
		}
		if err := os.WriteFile(artifactTarPath, testTarData, 0644); err != nil {
			t.Fatalf("Failed to write artifact.tar: %v", err)
		}

		mocks.Shims.Stat = os.Stat
		mocks.Shims.ReadFile = os.ReadFile
		mocks.Shims.NewBytesReader = bytes.NewReader
		mocks.Shims.NewTarReader = func(r io.Reader) artifact.TarReader {
			return tar.NewReader(r)
		}
		mocks.Shims.MkdirAll = os.MkdirAll
		mocks.Shims.Create = func(name string) (io.WriteCloser, error) {
			return os.Create(name)
		}
		mocks.Shims.Copy = io.Copy
		mocks.Shims.Chmod = os.Chmod

		requestedModulePath := "terraform/nonexistent-module"
		_, err = builder.ExtractModulePath("registry", "repo", "tag", requestedModulePath)

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "does not exist in artifact") {
			t.Errorf("Expected module path not found error, got %v", err)
		}
		if !strings.Contains(err.Error(), requestedModulePath) {
			t.Errorf("Expected error to mention module path %s, got %v", requestedModulePath, err)
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

// stepRecorder is a presenter that keeps the message of each operation that starts.
type stepRecorder struct {
	mu       sync.Mutex
	messages []string
}

// Emit keeps the message of a KindApplying event.
func (r *stepRecorder) Emit(_ context.Context, event presenter.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if event.Kind == presenter.KindApplying {
		r.messages = append(r.messages, event.Message)
	}
}

// recordSteps makes a stepRecorder the default presenter and returns its messages.
func recordSteps(t *testing.T) *[]string {
	t.Helper()
	recorder := &stepRecorder{}
	presenter.SetDefault(recorder)
	t.Cleanup(func() { presenter.SetDefault(nil) })
	return &recorder.messages
}

// countDownloads serves a test artifact from the OCI mocks and counts the layer downloads.
func countDownloads(t *testing.T, mocks *ArtifactMocks) *int {
	t.Helper()
	data := createTestTarGz(t, map[string][]byte{"metadata.yaml": []byte("name: test\nversion: v1.0.0\n")})
	count := 0
	var mu sync.Mutex
	mocks.Shims.LayerUncompressed = func(layer v1.Layer) (io.ReadCloser, error) {
		mu.Lock()
		defer mu.Unlock()
		count++
		return io.NopCloser(bytes.NewReader(data)), nil
	}
	return &count
}

// setNoCache sets NO_CACHE in the environment mock.
func setNoCache(mocks *ArtifactMocks) {
	mocks.Shims.LookupEnv = func(key string) (string, bool) {
		if key == "NO_CACHE" {
			return "true", true
		}
		return "", false
	}
}

// tarEntry is one entry of a test archive.
type tarEntry struct {
	name    string
	content string
	mode    int64
	dir     bool
}

// useDiskShims makes the file shims use the disk, and hides the environment of the test process.
func useDiskShims(shims *artifact.Shims) {
	shims.Stat = os.Stat
	shims.Create = func(path string) (io.WriteCloser, error) { return os.Create(path) }
	shims.LookupEnv = func(string) (string, bool) { return "", false }
}

// serveArchive makes each pull return an image whose first layer is a tar archive of the entries.
func serveArchive(t *testing.T, mocks *ArtifactMocks, entries []tarEntry) {
	t.Helper()
	var buf bytes.Buffer
	writer := tar.NewWriter(&buf)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Mode: entry.mode, Size: int64(len(entry.content))}
		if entry.dir {
			header.Typeflag = tar.TypeDir
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatalf("failed to write the header of %s: %v", entry.name, err)
		}
		if _, err := writer.Write([]byte(entry.content)); err != nil {
			t.Fatalf("failed to write %s: %v", entry.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("failed to close the archive: %v", err)
	}
	mocks.Shims.RemoteImage = func(name.Reference, ...remote.Option) (v1.Image, error) { return &mockImage{}, nil }
	mocks.Shims.ImageLayers = func(v1.Image) ([]v1.Layer, error) { return []v1.Layer{&mockLayer{}}, nil }
	mocks.Shims.LayerUncompressed = func(v1.Layer) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
	}
}

// failMkdir makes MkdirAll return the error that fault gives for a path.
func failMkdir(shims *artifact.Shims, fault func(string) error) {
	shims.MkdirAll = func(path string, mode os.FileMode) error {
		if err := fault(path); err != nil {
			return err
		}
		return os.MkdirAll(path, mode)
	}
}

// failCreate makes Create return the error that fault gives for a path.
func failCreate(shims *artifact.Shims, fault func(string) error) {
	shims.Create = func(path string) (io.WriteCloser, error) {
		if err := fault(path); err != nil {
			return nil, err
		}
		return os.Create(path)
	}
}

// replaceFile makes Create return file for each path that ends with suffix.
func replaceFile(shims *artifact.Shims, suffix string, file io.WriteCloser) {
	shims.Create = func(path string) (io.WriteCloser, error) {
		if strings.HasSuffix(filepath.ToSlash(path), suffix) {
			return file, nil
		}
		return os.Create(path)
	}
}

// writeTestFile writes content to path and creates its parent directories.
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatalf("failed to create the directory of %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write %s: %v", path, err)
	}
}

// findFiles returns each path below root whose base name is base.
func findFiles(t *testing.T, root, base string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, _ os.DirEntry, err error) error {
		if err == nil && filepath.Base(path) == base {
			found = append(found, path)
		}
		return err
	})
	if err != nil {
		t.Fatalf("failed to walk %s: %v", root, err)
	}
	return found
}

// assertNoCacheEntry fails the test if cacheDir or its temporary directory exists.
func assertNoCacheEntry(t *testing.T, cacheDir string) {
	t.Helper()
	for _, path := range []string{cacheDir, cacheDir + ".tmp"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("expected no directory %s, got %v", path, err)
		}
	}
}
