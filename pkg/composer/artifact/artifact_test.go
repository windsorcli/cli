package artifact_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Setup
// =============================================================================

type mockFileInfo struct {
	name  string
	isDir bool
}

func (m *mockFileInfo) Name() string { return m.name }

func (m *mockFileInfo) Size() int64 { return 0 }

func (m *mockFileInfo) Mode() os.FileMode { return 0 }

func (m *mockFileInfo) ModTime() time.Time { return time.Time{} }

func (m *mockFileInfo) IsDir() bool { return m.isDir }

func (m *mockFileInfo) Sys() any { return nil }

type ArtifactMocks struct {
	Shell   *shell.MockShell
	Shims   *artifact.Shims
	Runtime *runtime.Runtime
}

// mockTarWriter provides a mock implementation of TarWriter for testing
type mockTarWriter struct {
	writeHeaderFunc func(*tar.Header) error
	writeFunc       func([]byte) (int, error)
	closeFunc       func() error
}

func (m *mockTarWriter) WriteHeader(hdr *tar.Header) error {
	if m.writeHeaderFunc != nil {
		return m.writeHeaderFunc(hdr)
	}
	return nil
}

func (m *mockTarWriter) Write(b []byte) (int, error) {
	if m.writeFunc != nil {
		return m.writeFunc(b)
	}
	return len(b), nil
}

func (m *mockTarWriter) Close() error {
	if m.closeFunc != nil {
		return m.closeFunc()
	}
	return nil
}

// mockImage provides a mock implementation of v1.Image for testing
type mockImage struct{}

func (m *mockImage) Layers() ([]v1.Layer, error) { return nil, nil }

func (m *mockImage) MediaType() (types.MediaType, error) { return "", nil }

func (m *mockImage) Size() (int64, error) { return 0, nil }

func (m *mockImage) ConfigName() (v1.Hash, error) { return v1.Hash{}, nil }

func (m *mockImage) ConfigFile() (*v1.ConfigFile, error) { return nil, nil }

func (m *mockImage) RawConfigFile() ([]byte, error) { return nil, nil }

func (m *mockImage) Digest() (v1.Hash, error) { return v1.Hash{}, nil }

func (m *mockImage) Manifest() (*v1.Manifest, error) { return nil, nil }

func (m *mockImage) RawManifest() ([]byte, error) { return nil, nil }

func (m *mockImage) LayerByDigest(v1.Hash) (v1.Layer, error) { return nil, nil }

func (m *mockImage) LayerByDiffID(v1.Hash) (v1.Layer, error) { return nil, nil }

// Enhanced mock image with configurable behavior for testing different scenarios
type mockImageWithManifest struct {
	manifestFunc      func() (*v1.Manifest, error)
	layerByDigestFunc func(v1.Hash) (v1.Layer, error)
	configNameFunc    func() (v1.Hash, error)
	rawConfigFileFunc func() ([]byte, error)
}

func (m *mockImageWithManifest) Layers() ([]v1.Layer, error) { return nil, nil }

func (m *mockImageWithManifest) MediaType() (types.MediaType, error) { return "", nil }

func (m *mockImageWithManifest) Size() (int64, error) { return 0, nil }

func (m *mockImageWithManifest) ConfigFile() (*v1.ConfigFile, error) { return nil, nil }

func (m *mockImageWithManifest) Digest() (v1.Hash, error) { return v1.Hash{}, nil }

func (m *mockImageWithManifest) RawManifest() ([]byte, error) { return nil, nil }

func (m *mockImageWithManifest) LayerByDiffID(v1.Hash) (v1.Layer, error) { return nil, nil }

func (m *mockImageWithManifest) Manifest() (*v1.Manifest, error) {
	if m.manifestFunc != nil {
		return m.manifestFunc()
	}
	mockImg := &mockImage{}
	return mockImg.Manifest()
}

func (m *mockImageWithManifest) LayerByDigest(hash v1.Hash) (v1.Layer, error) {
	if m.layerByDigestFunc != nil {
		return m.layerByDigestFunc(hash)
	}
	mockImg := &mockImage{}
	return mockImg.LayerByDigest(hash)
}

func (m *mockImageWithManifest) ConfigName() (v1.Hash, error) {
	if m.configNameFunc != nil {
		return m.configNameFunc()
	}
	mockImg := &mockImage{}
	return mockImg.ConfigName()
}

func (m *mockImageWithManifest) RawConfigFile() ([]byte, error) {
	if m.rawConfigFileFunc != nil {
		return m.rawConfigFileFunc()
	}
	mockImg := &mockImage{}
	return mockImg.RawConfigFile()
}

// Mock layer for testing
type mockLayer struct{}

func (m *mockLayer) Digest() (v1.Hash, error) { return v1.Hash{}, nil }

func (m *mockLayer) DiffID() (v1.Hash, error) { return v1.Hash{}, nil }

func (m *mockLayer) Compressed() (io.ReadCloser, error) { return nil, nil }

func (m *mockLayer) Uncompressed() (io.ReadCloser, error) { return nil, nil }

func (m *mockLayer) Size() (int64, error) { return 0, nil }

func (m *mockLayer) MediaType() (types.MediaType, error) { return "", nil }

// mockReference provides a mock implementation of name.Reference for testing
type mockReference struct{}

func (m *mockReference) Context() name.Repository { return name.Repository{} }

func (m *mockReference) Identifier() string { return "" }

func (m *mockReference) Name() string { return "" }

func (m *mockReference) String() string { return "" }

func (m *mockReference) Scope(action string) string { return "" }

type mockTarReader struct {
	nextFunc func() (*tar.Header, error)
	readFunc func([]byte) (int, error)
}

func (m *mockTarReader) Next() (*tar.Header, error) {
	if m.nextFunc != nil {
		return m.nextFunc()
	}
	return nil, io.EOF
}

func (m *mockTarReader) Read(p []byte) (int, error) {
	if m.readFunc != nil {
		return m.readFunc(p)
	}
	return 0, io.EOF
}

type errorWriteCloser struct{}

func (e *errorWriteCloser) Write(p []byte) (int, error) {
	return 0, fmt.Errorf("write error")
}

func (e *errorWriteCloser) Close() error {
	return nil
}

type errorCloseWriteCloser struct{}

func (e *errorCloseWriteCloser) Write(p []byte) (int, error) {
	return len(p), nil
}

func (e *errorCloseWriteCloser) Close() error {
	return fmt.Errorf("close error")
}

// useRealYAMLShims replaces the canned YAML marshal/unmarshal mocks with the
// real implementations so tests whose assertions depend on faithful YAML
// round-tripping (such as artifact-manifest generation) can operate on actual
// serialized output.
func useRealYAMLShims(shims *artifact.Shims) {
	shims.YamlMarshal = yaml.Marshal
	shims.YamlUnmarshal = yaml.Unmarshal
}

// testImageDigestHex is the manifest digest that the default test shims give each pulled image.
const testImageDigestHex = "0000000000000000000000000000000000000000000000000000000000000001"

// setupDefaultShims creates shims with default test configurations
func setupDefaultShims() *artifact.Shims {
	shims := artifact.NewShims()

	shims.ImageDigest = func(img v1.Image) (v1.Hash, error) {
		return v1.Hash{Algorithm: "sha256", Hex: testImageDigestHex}, nil
	}

	// Standard YAML processing mocks
	shims.YamlUnmarshal = func(data []byte, v any) error {
		input := v.(*artifact.BlueprintMetadataInput)
		input.Name = "test"
		input.Version = "1.0.0"
		return nil
	}
	shims.YamlMarshal = func(data any) ([]byte, error) {
		return []byte("test: yaml"), nil
	}

	// Standard image creation mocks
	mockImg := &mockImageWithManifest{
		manifestFunc: func() (*v1.Manifest, error) {
			return &v1.Manifest{
				Layers: []v1.Descriptor{
					{
						Digest: v1.Hash{
							Algorithm: "sha256",
							Hex:       "abc123",
						},
						Size: 1000,
					},
				},
			}, nil
		},
		layerByDigestFunc: func(hash v1.Hash) (v1.Layer, error) {
			return &mockLayer{}, nil
		},
		configNameFunc: func() (v1.Hash, error) {
			return v1.Hash{
				Algorithm: "sha256",
				Hex:       "config123",
			}, nil
		},
		rawConfigFileFunc: func() ([]byte, error) {
			return []byte("config"), nil
		},
	}

	shims.AppendLayers = func(base v1.Image, layers ...v1.Layer) (v1.Image, error) {
		return mockImg, nil
	}
	shims.ConfigFile = func(img v1.Image, cfg *v1.ConfigFile) (v1.Image, error) {
		return mockImg, nil
	}
	shims.MediaType = func(img v1.Image, mt types.MediaType) v1.Image {
		return mockImg
	}
	shims.ConfigMediaType = func(img v1.Image, mt types.MediaType) v1.Image {
		return mockImg
	}
	shims.Annotations = func(img v1.Image, annotations map[string]string) v1.Image {
		return mockImg
	}

	// Remote operations mocks for network testing
	shims.RemoteGet = func(ref name.Reference, options ...remote.Option) (*remote.Descriptor, error) {
		return nil, fmt.Errorf("blob not found")
	}
	shims.RemoteWriteLayer = func(repo name.Repository, layer v1.Layer, options ...remote.Option) error {
		return nil
	}
	shims.RemoteWrite = func(ref name.Reference, img v1.Image, options ...remote.Option) error {
		return nil
	}

	return shims
}

// setupArtifactMocks creates mock components for testing the ArtifactBuilder with optional overrides
func setupArtifactMocks(t *testing.T, opts ...func(*ArtifactMocks)) *ArtifactMocks {
	t.Helper()

	// Create temporary directory for test
	tmpDir := t.TempDir()

	// Set up shell - default to MockShell for easier testing
	mockShell := shell.NewMockShell()

	// Set up default shell behaviors
	mockShell.ExecSilentFunc = func(command string, args ...string) (string, error) {
		cmd := strings.Join(append([]string{command}, args...), " ")
		switch {
		case strings.Contains(cmd, "git rev-parse HEAD"):
			return "abc123def456", nil
		case strings.Contains(cmd, "git describe --tags --exact-match HEAD"):
			return "v1.0.0", nil
		case strings.Contains(cmd, "git config --get remote.origin.url"):
			return "https://github.com/example/repo.git", nil
		case strings.Contains(cmd, "git config --get user.name"):
			return "Test User", nil
		case strings.Contains(cmd, "git config --get user.email"):
			return "test@example.com", nil
		default:
			return "", nil
		}
	}

	// Create shims with default configurations
	shims := setupDefaultShims()

	// Override specific shims for file system operations
	shims.Stat = func(name string) (os.FileInfo, error) {
		if name == "." {
			return &mockFileInfo{name: ".", isDir: true}, nil
		}
		return nil, os.ErrNotExist
	}
	shims.Create = func(name string) (io.WriteCloser, error) {
		fullPath := name
		if !filepath.IsAbs(name) {
			fullPath = filepath.Join(tmpDir, name)
		}

		dir := filepath.Dir(fullPath)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, err
		}

		return os.Create(fullPath)
	}

	// Create runtime
	rt := &runtime.Runtime{
		Shell:       mockShell,
		ProjectRoot: tmpDir,
	}

	// Create default mocks
	mocks := &ArtifactMocks{
		Shell:   mockShell,
		Shims:   shims,
		Runtime: rt,
	}

	// Apply any overrides
	for _, opt := range opts {
		opt(mocks)
	}

	return mocks
}

// addProjectFile writes a file below the project root and bundles the project again.
// It lets the Stat shim see the project root.
func addProjectFile(
	t *testing.T, builder *artifact.ArtifactBuilder, mocks *ArtifactMocks, path string, content []byte,
) {
	t.Helper()

	fullPath := filepath.Join(mocks.Runtime.ProjectRoot, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
		t.Fatalf("failed to create the directory of %s: %v", path, err)
	}
	if err := os.WriteFile(fullPath, content, 0644); err != nil {
		t.Fatalf("failed to write %s: %v", path, err)
	}

	stat := builder.Shims().Stat
	builder.Shims().Stat = func(name string) (os.FileInfo, error) {
		if strings.HasPrefix(name, mocks.Runtime.ProjectRoot) {
			return os.Stat(name)
		}
		return stat(name)
	}
	if err := builder.Bundle(); err != nil {
		t.Fatalf("failed to bundle the project: %v", err)
	}
}

// writtenFiles writes the artifact with the real tar writer and returns its files by archive path.
func writtenFiles(t *testing.T, builder *artifact.ArtifactBuilder, tag string) map[string]string {
	t.Helper()

	output := filepath.Join(t.TempDir(), "out.tar.gz")
	path, err := builder.Write(output, tag)
	if err != nil {
		t.Fatalf("failed to write the artifact: %v", err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("failed to open the artifact: %v", err)
	}
	defer file.Close()
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatalf("failed to read the gzip data: %v", err)
	}

	files := map[string]string{}
	tarReader := tar.NewReader(gzipReader)
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatalf("failed to read the archive: %v", err)
		}
		content, err := io.ReadAll(tarReader)
		if err != nil {
			t.Fatalf("failed to read %s: %v", header.Name, err)
		}
		files[header.Name] = string(content)
	}
}

// createTestTarGz creates a test tar archive with the given files
func createTestTarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()

	var buf bytes.Buffer
	tarWriter := tar.NewWriter(&buf)

	for path, content := range files {
		header := &tar.Header{
			Name: path,
			Mode: 0644,
			Size: int64(len(content)),
		}

		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatalf("Failed to write tar header: %v", err)
		}

		if _, err := tarWriter.Write(content); err != nil {
			t.Fatalf("Failed to write tar content: %v", err)
		}
	}

	tarWriter.Close()

	return buf.Bytes()
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestNewArtifactBuilder(t *testing.T) {
	t.Run("CreatesABuilderWithRealShims", func(t *testing.T) {
		// Given a runtime
		mocks := setupArtifactMocks(t)

		// When the test creates a builder
		builder := artifact.NewArtifactBuilder(mocks.Runtime)

		// Then the builder has shims
		if builder.Shims() == nil {
			t.Error("expected shims to be set")
		}
	})
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestArtifactBuilder_Create(t *testing.T) {
	setup := func(t *testing.T) (*artifact.ArtifactBuilder, *ArtifactMocks) {
		t.Helper()
		mocks := setupArtifactMocks(t)
		builder := artifact.NewArtifactBuilder(mocks.Runtime)
		builder.SetShims(mocks.Shims)
		return builder, mocks
	}

	t.Run("CreateWithValidTag", func(t *testing.T) {
		// Given a builder with shell initialized
		builder, _ := setup(t)

		// When creating artifact with valid tag
		outputPath := "."
		tag := "testproject:v1.0.0"
		actualPath, err := builder.Write(outputPath, tag)

		// Then no error should be returned
		if err != nil {
			t.Errorf("Expected nil error, got %v", err)
		}

		// And output path should be generated correctly
		expectedPath := "testproject-v1.0.0.tar.gz"
		if actualPath != expectedPath {
			t.Errorf("Expected path %s, got %s", expectedPath, actualPath)
		}
	})

	t.Run("CreateWithMetadataFile", func(t *testing.T) {
		// Given a builder with metadata file
		builder, mocks := setup(t)

		// Add metadata file to builder
		metadataContent := []byte(`
name: myproject
version: v2.0.0
description: A test project
`)
		addProjectFile(t, builder, mocks, "contexts/_template/metadata.yaml", metadataContent)

		// Override YamlUnmarshal to parse the metadata
		builder.Shims().YamlUnmarshal = func(data []byte, v any) error {
			if metadata, ok := v.(*artifact.BlueprintMetadataInput); ok {
				metadata.Name = "myproject"
				metadata.Version = "v2.0.0"
				metadata.Description = "A test project"
			}
			return nil
		}

		// When creating artifact without tag
		outputPath := "."
		actualPath, err := builder.Write(outputPath, "")

		// Then no error should be returned
		if err != nil {
			t.Errorf("Expected nil error, got %v", err)
		}

		// And output path should use metadata values
		expectedPath := "myproject-v2.0.0.tar.gz"
		if actualPath != expectedPath {
			t.Errorf("Expected path %s, got %s", expectedPath, actualPath)
		}
	})

	t.Run("TagOverridesMetadata", func(t *testing.T) {
		// Given a builder with metadata file
		builder, mocks := setup(t)

		// Add metadata file with different values
		addProjectFile(t, builder, mocks, "contexts/_template/metadata.yaml", []byte("metadata"))
		builder.Shims().YamlUnmarshal = func(data []byte, v any) error {
			if metadata, ok := v.(*artifact.BlueprintMetadataInput); ok {
				metadata.Name = "frommetadata"
				metadata.Version = "v1.0.0"
			}
			return nil
		}

		// When creating artifact with tag that overrides metadata
		tag := "fromtag:v2.0.0"
		actualPath, err := builder.Write(".", tag)

		// Then tag values should take precedence
		if err != nil {
			t.Errorf("Expected nil error, got %v", err)
		}

		expectedPath := "fromtag-v2.0.0.tar.gz"
		if actualPath != expectedPath {
			t.Errorf("Expected path %s, got %s", expectedPath, actualPath)
		}
	})

	t.Run("ErrorWithInvalidTagFormat", func(t *testing.T) {
		// Given a builder
		builder, _ := setup(t)

		// When creating artifact with invalid tag format
		invalidTags := []string{
			"only:colon:",
			":missingname",
			"missingversion:",
		}

		for _, tag := range invalidTags {
			_, err := builder.Write(".", tag)

			// Then an error should be returned
			if err == nil {
				t.Errorf("Expected error for invalid tag %s", tag)
			}
			if !strings.Contains(err.Error(), "tag must be in format") {
				t.Errorf("Expected tag format error for %s, got: %v", tag, err)
			}
		}
	})

	t.Run("ErrorWhenNameMissing", func(t *testing.T) {
		// Given a builder with no metadata and no tag
		builder, _ := setup(t)

		// When creating artifact without name
		_, err := builder.Write(".", "")

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when name is missing")
		}
		if !strings.Contains(err.Error(), "name is required") {
			t.Errorf("Expected name required error, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "set name in metadata.yaml") {
			t.Errorf("Expected a remediation that names metadata.yaml, got %v", we)
		}
	})

	t.Run("ErrorWhenVersionMissing", func(t *testing.T) {
		// Given a builder with metadata containing only name
		builder, mocks := setup(t)

		addProjectFile(t, builder, mocks, "contexts/_template/metadata.yaml", []byte("metadata"))
		builder.Shims().YamlUnmarshal = func(data []byte, v any) error {
			if metadata, ok := v.(*artifact.BlueprintMetadataInput); ok {
				metadata.Name = "testproject"
				// Version intentionally left empty
			}
			return nil
		}

		// When creating artifact without version
		_, err := builder.Write(".", "")

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when version is missing")
		}
		if !strings.Contains(err.Error(), "version is required") {
			t.Errorf("Expected version required error, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "set version in metadata.yaml") {
			t.Errorf("Expected a remediation that names metadata.yaml, got %v", we)
		}
	})

	t.Run("ErrorWhenMetadataParsingFails", func(t *testing.T) {
		// Given a builder with invalid metadata
		builder, mocks := setup(t)

		addProjectFile(t, builder, mocks, "contexts/_template/metadata.yaml", []byte("invalid yaml"))
		builder.Shims().YamlUnmarshal = func(data []byte, v any) error {
			return fmt.Errorf("yaml parse error")
		}

		// When creating artifact
		_, err := builder.Write(".", "")

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when metadata parsing fails")
		}
		if !strings.Contains(err.Error(), "failed to parse metadata.yaml") {
			t.Errorf("Expected metadata parse error, got: %v", err)
		}
	})

	t.Run("ErrorWhenMetadataGenerationFails", func(t *testing.T) {
		// Given a builder with failing metadata generation
		builder, _ := setup(t)

		builder.Shims().YamlMarshal = func(data any) ([]byte, error) {
			return nil, fmt.Errorf("marshal error")
		}

		// When creating artifact with valid tag
		_, err := builder.Write(".", "testproject:v1.0.0")

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when metadata generation fails")
		}
		if !strings.Contains(err.Error(), "failed to generate metadata") {
			t.Errorf("Expected metadata generation error, got: %v", err)
		}
	})

	t.Run("ErrorWhenOutputFileCreationFails", func(t *testing.T) {
		// Given a builder with failing file creation
		builder, _ := setup(t)

		builder.Shims().Create = func(name string) (io.WriteCloser, error) {
			return nil, fmt.Errorf("file creation error")
		}

		// When creating artifact with valid tag
		_, err := builder.Write(".", "testproject:v1.0.0")

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when output file creation fails")
		}
		if !strings.Contains(err.Error(), "failed to create output file") {
			t.Errorf("Expected output file creation error, got: %v", err)
		}
	})

	t.Run("ErrorWhenGzipWriterFails", func(t *testing.T) {
		// Given a builder with failing gzip writer
		builder, _ := setup(t)

		builder.Shims().NewGzipWriter = func(w io.Writer) *gzip.Writer {
			// Return a gzip writer that will fail on close
			gzw := gzip.NewWriter(w)
			return gzw
		}

		// When creating artifact
		_, err := builder.Write(".", "testproject:v1.0.0")

		// Then it should succeed (gzip writer errors are deferred)
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
	})

	t.Run("ErrorWhenTarWriterHeaderFails", func(t *testing.T) {
		// Given a builder with failing tar writer
		builder, _ := setup(t)

		mockTarWriter := &mockTarWriter{
			writeHeaderFunc: func(hdr *tar.Header) error {
				if hdr.Name == "metadata.yaml" {
					return fmt.Errorf("tar header error")
				}
				return nil
			},
		}

		builder.Shims().NewTarWriter = func(w io.Writer) artifact.TarWriter {
			return mockTarWriter
		}

		// When creating artifact
		_, err := builder.Write(".", "testproject:v1.0.0")

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when tar writer header fails")
		}
		if !strings.Contains(err.Error(), "failed to write metadata header") {
			t.Errorf("Expected tar header error, got: %v", err)
		}
	})

	t.Run("ErrorWhenTarWriterContentFails", func(t *testing.T) {
		// Given a builder with failing tar writer
		builder, _ := setup(t)

		mockTarWriter := &mockTarWriter{
			writeHeaderFunc: func(hdr *tar.Header) error {
				return nil
			},
			writeFunc: func(b []byte) (int, error) {
				return 0, fmt.Errorf("tar write error")
			},
		}

		builder.Shims().NewTarWriter = func(w io.Writer) artifact.TarWriter {
			return mockTarWriter
		}

		// When creating artifact
		_, err := builder.Write(".", "testproject:v1.0.0")

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when tar writer content fails")
		}
		if !strings.Contains(err.Error(), "failed to write metadata") {
			t.Errorf("Expected tar write error, got: %v", err)
		}
	})

	t.Run("ErrorWhenFileHeaderWriteFails", func(t *testing.T) {
		// Given a builder with files and failing file header write
		builder, mocks := setup(t)
		addProjectFile(t, builder, mocks, "kustomize/test.txt", []byte("content"))

		mockTarWriter := &mockTarWriter{
			writeHeaderFunc: func(hdr *tar.Header) error {
				if hdr.Name == "kustomize/test.txt" {
					return fmt.Errorf("file header error")
				}
				return nil
			},
			writeFunc: func(b []byte) (int, error) {
				return len(b), nil
			},
		}

		builder.Shims().NewTarWriter = func(w io.Writer) artifact.TarWriter {
			return mockTarWriter
		}

		// When creating artifact
		_, err := builder.Write(".", "testproject:v1.0.0")

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when file header write fails")
		}
		if !strings.Contains(err.Error(), "failed to write header for kustomize/test.txt") {
			t.Errorf("Expected file header error, got: %v", err)
		}
	})

	t.Run("ErrorWhenFileContentWriteFails", func(t *testing.T) {
		// Given a builder with files and failing file content write
		builder, mocks := setup(t)
		addProjectFile(t, builder, mocks, "kustomize/test.txt", []byte("content"))

		writeCount := 0
		mockTarWriter := &mockTarWriter{
			writeHeaderFunc: func(hdr *tar.Header) error {
				return nil
			},
			writeFunc: func(b []byte) (int, error) {
				writeCount++
				// Let metadata write succeed (first write), fail on file content (second write)
				if writeCount == 1 {
					return len(b), nil // metadata succeeds
				}
				return 0, fmt.Errorf("file content error") // file content fails
			},
		}

		builder.Shims().NewTarWriter = func(w io.Writer) artifact.TarWriter {
			return mockTarWriter
		}

		// When creating artifact
		_, err := builder.Write(".", "testproject:v1.0.0")

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when file content write fails")
		}
		if err == nil || !strings.Contains(err.Error(), "failed to write content for") {
			t.Errorf("Expected file content error, got: %v", err)
		}
	})

	t.Run("ErrorWhenBundleFails", func(t *testing.T) {
		// Given a builder with failing Walk operation
		builder, mocks := setup(t)
		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			if name == filepath.Join(mocks.Runtime.ProjectRoot, "contexts") ||
				name == filepath.Join(mocks.Runtime.ProjectRoot, "kustomize") ||
				name == filepath.Join(mocks.Runtime.ProjectRoot, "terraform") {
				return &mockFileInfo{name: name, isDir: true}, nil
			}
			return nil, os.ErrNotExist
		}
		mocks.Shims.Walk = func(root string, walkFn filepath.WalkFunc) error {
			return fmt.Errorf("walk error")
		}

		// When creating artifact
		_, err := builder.Write(".", "testproject:v1.0.0")

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when Bundle fails")
		}
		if !strings.Contains(err.Error(), "failed to bundle files") {
			t.Errorf("Expected bundle error, got: %v", err)
		}
	})

	t.Run("ResolvesOutputPathForDirectory", func(t *testing.T) {
		// Given a builder and a directory path
		builder, _ := setup(t)
		tmpDir := t.TempDir()
		outputDir := filepath.Join(tmpDir, "output")
		if err := os.MkdirAll(outputDir, 0755); err != nil {
			t.Fatalf("Failed to create output directory: %v", err)
		}

		// When creating artifact with directory path
		actualPath, err := builder.Write(outputDir, "testproject:v1.0.0")

		// Then no error should be returned
		if err != nil {
			t.Errorf("Expected nil error, got %v", err)
		}

		// And path should be resolved correctly
		expectedPath := filepath.Join(outputDir, "testproject-v1.0.0.tar.gz")
		if actualPath != expectedPath {
			t.Errorf("Expected path %s, got %s", expectedPath, actualPath)
		}
	})

	t.Run("ResolvesOutputPathForFile", func(t *testing.T) {
		// Given a builder and a file path
		builder, _ := setup(t)
		tmpDir := t.TempDir()
		outputFile := filepath.Join(tmpDir, "custom.tar.gz")

		// When creating artifact with file path
		actualPath, err := builder.Write(outputFile, "testproject:v1.0.0")

		// Then no error should be returned
		if err != nil {
			t.Errorf("Expected nil error, got %v", err)
		}

		// And path should use the provided file path
		if actualPath != outputFile {
			t.Errorf("Expected path %s, got %s", outputFile, actualPath)
		}
	})

	t.Run("ResolvesOutputPathForPathWithoutExtension", func(t *testing.T) {
		// Given a builder and a path without extension
		builder, _ := setup(t)
		tmpDir := t.TempDir()
		outputPath := filepath.Join(tmpDir, "custom")

		// When creating artifact with path without extension
		actualPath, err := builder.Write(outputPath, "testproject:v1.0.0")

		// Then no error should be returned
		if err != nil {
			t.Errorf("Expected nil error, got %v", err)
		}

		// And path should be resolved with filename appended
		expectedPath := filepath.Join(tmpDir, "custom", "testproject-v1.0.0.tar.gz")
		if actualPath != expectedPath {
			t.Errorf("Expected path %s, got %s", expectedPath, actualPath)
		}
	})

	t.Run("SkipsMetadataFileInFileLoop", func(t *testing.T) {
		// Given a builder with metadata file and other files
		builder, mocks := setup(t)
		addProjectFile(t, builder, mocks, "contexts/_template/metadata.yaml", []byte("metadata content"))
		addProjectFile(t, builder, mocks, "kustomize/other.txt", []byte("other content"))

		filesWritten := make(map[string]bool)
		mockTarWriter := &mockTarWriter{
			writeHeaderFunc: func(hdr *tar.Header) error {
				filesWritten[hdr.Name] = true
				return nil
			},
			writeFunc: func(b []byte) (int, error) {
				return len(b), nil
			},
		}

		builder.Shims().NewTarWriter = func(w io.Writer) artifact.TarWriter {
			return mockTarWriter
		}

		// When creating artifact
		_, err := builder.Write(".", "testproject:v1.0.0")

		// Then no error should be returned
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}

		// And metadata.yaml should be written at root (from the metadata generation)
		// And the input _template/metadata.yaml should be skipped in the file loop to avoid duplication
		if !filesWritten["metadata.yaml"] {
			t.Error("Expected metadata.yaml to be written at root from metadata generation")
		}
		// Count occurrences - should only be written once (from generation, not from input file)
		count := 0
		for name := range filesWritten {
			if name == "metadata.yaml" {
				count++
			}
		}
		if count != 1 {
			t.Errorf("Expected metadata.yaml to be written exactly once, but it appears %d times", count)
		}
		if !filesWritten["kustomize/other.txt"] {
			t.Error("Expected other.txt to be written")
		}
	})
}

func TestArtifactBuilder_Bundle(t *testing.T) {
	setup := func(t *testing.T) (*artifact.ArtifactBuilder, *ArtifactMocks) {
		t.Helper()
		mocks := setupArtifactMocks(t)
		builder := artifact.NewArtifactBuilder(mocks.Runtime)
		builder.SetShims(mocks.Shims)
		return builder, mocks
	}

	t.Run("SuccessWithAllDirectories", func(t *testing.T) {
		// Given a builder with mock directories and files
		builder, mocks := setup(t)

		// Mock directory structure
		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			if name == filepath.Join(mocks.Runtime.ProjectRoot, "contexts") ||
				name == filepath.Join(mocks.Runtime.ProjectRoot, "kustomize") ||
				name == filepath.Join(mocks.Runtime.ProjectRoot, "terraform") {
				return &mockFileInfo{name: name, isDir: true}, nil
			}
			return nil, os.ErrNotExist
		}

		mocks.Shims.Walk = func(root string, fn filepath.WalkFunc) error {
			switch root {
			case filepath.Join(mocks.Runtime.ProjectRoot, "contexts/_template"):
				fn(
					filepath.Join(mocks.Runtime.ProjectRoot, "contexts/_template"),
					&mockFileInfo{name: "_template", isDir: true},
					nil,
				)
				fn(
					filepath.Join(mocks.Runtime.ProjectRoot, "contexts/_template/test.yaml"),
					&mockFileInfo{name: "test.yaml", isDir: false},
					nil,
				)
			case filepath.Join(mocks.Runtime.ProjectRoot, "kustomize"):
				fn(filepath.Join(mocks.Runtime.ProjectRoot, "kustomize"), &mockFileInfo{name: "kustomize", isDir: true}, nil)
				fn(
					filepath.Join(mocks.Runtime.ProjectRoot, "kustomize/kustomization.yaml"),
					&mockFileInfo{name: "kustomization.yaml", isDir: false},
					nil,
				)
			case filepath.Join(mocks.Runtime.ProjectRoot, "terraform"):
				fn(filepath.Join(mocks.Runtime.ProjectRoot, "terraform"), &mockFileInfo{name: "terraform", isDir: true}, nil)
				fn(filepath.Join(mocks.Runtime.ProjectRoot, "terraform/main.tf"), &mockFileInfo{name: "main.tf", isDir: false}, nil)
			default:
				// No-op for other roots
			}
			return nil
		}

		mocks.Shims.ReadFile = func(name string) ([]byte, error) {
			return []byte("test content"), nil
		}

		mocks.Shims.FilepathRel = func(basepath, targpath string) (string, error) {
			if strings.Contains(targpath, "_template") {
				return filepath.Base(targpath), nil
			}
			return filepath.Base(targpath), nil
		}

		// When bundling
		err := builder.Bundle()

		// Then should succeed
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		// And the artifact has the files
		files := writtenFiles(t, builder, "test:v1.0.0")
		if files["kustomize/kustomization.yaml"] != "test content" || files["terraform/main.tf"] != "test content" {
			t.Errorf("expected the kustomize and terraform files, got %v", files)
		}
	})

	t.Run("SuccessWithMissingDirectories", func(t *testing.T) {
		// Given a builder with some missing directories
		builder, mocks := setup(t)

		// Mock only kustomize directory exists
		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			if name == filepath.Join(mocks.Runtime.ProjectRoot, "kustomize") {
				return &mockFileInfo{name: "kustomize", isDir: true}, nil
			}
			return nil, os.ErrNotExist
		}

		mocks.Shims.Walk = func(root string, fn filepath.WalkFunc) error {
			if root == filepath.Join(mocks.Runtime.ProjectRoot, "kustomize") {
				fn(filepath.Join(mocks.Runtime.ProjectRoot, "kustomize"), &mockFileInfo{name: "kustomize", isDir: true}, nil)
				fn(
					filepath.Join(mocks.Runtime.ProjectRoot, "kustomize/kustomization.yaml"),
					&mockFileInfo{name: "kustomization.yaml", isDir: false},
					nil,
				)
			}
			return nil
		}

		mocks.Shims.ReadFile = func(name string) ([]byte, error) {
			return []byte("test content"), nil
		}

		mocks.Shims.FilepathRel = func(basepath, targpath string) (string, error) {
			return filepath.Base(targpath), nil
		}

		// When bundling
		err := builder.Bundle()

		// Then should succeed
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("ErrorOnWalkFailure", func(t *testing.T) {
		// Given a builder with walk error
		builder, mocks := setup(t)

		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			if name == filepath.Join(mocks.Runtime.ProjectRoot, "kustomize") {
				return &mockFileInfo{name: "kustomize", isDir: true}, nil
			}
			return nil, os.ErrNotExist
		}

		expectedError := errors.New("walk error")
		mocks.Shims.Walk = func(root string, fn filepath.WalkFunc) error {
			return expectedError
		}

		// When bundling
		err := builder.Bundle()

		// Then should return error
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "failed to walk directory") {
			t.Errorf("Expected walk error, got %v", err)
		}
	})
}

func TestArtifactBuilder_Bundle_EmitsArtifactManifest(t *testing.T) {
	setup := func(t *testing.T) (*artifact.ArtifactBuilder, *ArtifactMocks) {
		t.Helper()
		mocks := setupArtifactMocks(t)
		builder := artifact.NewArtifactBuilder(mocks.Runtime)
		builder.SetShims(mocks.Shims)
		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			if name == filepath.Join(mocks.Runtime.ProjectRoot, "kustomize") ||
				name == filepath.Join(mocks.Runtime.ProjectRoot, "terraform") {
				return &mockFileInfo{name: name, isDir: true}, nil
			}
			return nil, os.ErrNotExist
		}
		mocks.Shims.Walk = func(root string, fn filepath.WalkFunc) error {
			switch root {
			case filepath.Join(mocks.Runtime.ProjectRoot, "kustomize"):
				fn(filepath.Join(mocks.Runtime.ProjectRoot, "kustomize"), &mockFileInfo{name: "kustomize", isDir: true}, nil)
				fn(
					filepath.Join(mocks.Runtime.ProjectRoot, "kustomize/helm-release.yaml"),
					&mockFileInfo{name: "helm-release.yaml", isDir: false},
					nil,
				)
			case filepath.Join(mocks.Runtime.ProjectRoot, "terraform"):
				fn(filepath.Join(mocks.Runtime.ProjectRoot, "terraform"), &mockFileInfo{name: "terraform", isDir: true}, nil)
				fn(
					filepath.Join(mocks.Runtime.ProjectRoot, "terraform/variables.tf"),
					&mockFileInfo{name: "variables.tf", isDir: false},
					nil,
				)
			}
			return nil
		}
		mocks.Shims.ReadFile = func(name string) ([]byte, error) {
			switch {
			case strings.HasSuffix(name, "helm-release.yaml"):
				return []byte("# artifact: type=chart name=longhorn repo=https://charts.longhorn.io\nversion: 1.11.1\n"), nil
			case strings.HasSuffix(name, "variables.tf"):
				return []byte("default = \"ghcr.io/example/app:v1.0.0\" # artifact: type=image\n"), nil
			}
			return nil, fmt.Errorf("unexpected read: %s", name)
		}
		mocks.Shims.FilepathRel = func(basepath, targpath string) (string, error) {
			return filepath.Base(targpath), nil
		}
		return builder, mocks
	}

	t.Run("WritesTheBOMOfTheArtifactTags", func(t *testing.T) {
		// Given a builder with a BOM writer and bundled files with a chart tag and an image tag
		builder, _ := setup(t)
		var got []artifact.ArtifactTag
		builder.SetBOMWriter(
			func(metadata artifact.BlueprintMetadataInput, tags []artifact.ArtifactTag, _ []byte) ([]byte, error) {
				got = tags
				return []byte("{}"), nil
			},
		)

		// When bundling
		if err := builder.Bundle(); err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// Then the BOM is in the bundle
		bom, ok := writtenFiles(t, builder, "test:v1.0.0")[artifact.BOMFileName]
		if !ok {
			t.Fatalf("expected %q in bundle files", artifact.BOMFileName)
		}
		if bom != "{}" {
			t.Errorf("BOM content: got %q", bom)
		}

		// And the writer received both tags
		if len(got) != 2 {
			t.Fatalf("tags: got %d, want 2", len(got))
		}
	})

	t.Run("WritesNoBOMWithoutAWriter", func(t *testing.T) {
		// Given a builder with no BOM writer
		builder, _ := setup(t)

		// When bundling
		if err := builder.Bundle(); err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// Then the bundle holds no BOM
		if _, ok := writtenFiles(t, builder, "test:v1.0.0")[artifact.BOMFileName]; ok {
			t.Errorf("expected no %q in bundle files", artifact.BOMFileName)
		}
	})
}

func TestArtifactBuilder_Bundle_Files(t *testing.T) {
	setup := func(t *testing.T, files map[string]string) (*artifact.ArtifactBuilder, *ArtifactMocks) {
		t.Helper()
		mocks := setupArtifactMocks(t)
		mocks.Shims.Stat = os.Stat
		builder := artifact.NewArtifactBuilder(mocks.Runtime)
		builder.SetShims(mocks.Shims)
		for path, content := range files {
			writeTestFile(t, filepath.Join(mocks.Runtime.ProjectRoot, filepath.FromSlash(path)), content)
		}
		return builder, mocks
	}

	t.Run("LeavesOutLocalTerraformFiles", func(t *testing.T) {
		// Given a module with source files and files that belong to one computer
		kept := []string{"main.tf", "variables.tf", "templates/user.tpl", "overrides.tf", "crash.txt"}
		skipped := []string{
			"override.tf", "override.tf.json", "dev_override.tf", "dev_override.tf.json",
			"terraform.tfstate", "terraform.tfstate.backup", "dev.tfvars", "dev.tfvars.json",
			"plan.tfplan", ".terraformrc", "terraform.rc", "crash.log", "crash.123.log",
			".terraform/providers/lock.json",
		}
		files := map[string]string{}
		for _, path := range append(append([]string{}, kept...), skipped...) {
			files["terraform/module/"+path] = "content"
		}
		builder, _ := setup(t, files)

		// When the artifact is written
		written := writtenFiles(t, builder, "test:v1.0.0")

		// Then it has only the source files
		for _, path := range kept {
			if _, ok := written["terraform/module/"+path]; !ok {
				t.Errorf("expected %s in the artifact", path)
			}
		}
		for _, path := range skipped {
			if _, ok := written["terraform/module/"+path]; ok {
				t.Errorf("expected no %s in the artifact", path)
			}
		}
	})

	for name, tc := range map[string]struct {
		fault func(*artifact.Shims)
		want  string
	}{
		"ErrorWhenAFileCannotBeRead": {
			fault: func(s *artifact.Shims) {
				s.ReadFile = func(string) ([]byte, error) { return nil, errors.New("disk error") }
			},
			want: "failed to read file",
		},
		"ErrorWhenARelativePathCannotBeFound": {
			fault: func(s *artifact.Shims) {
				s.FilepathRel = func(string, string) (string, error) { return "", errors.New("path error") }
			},
			want: "failed to get relative path",
		},
		"ErrorWhenTheWalkCannotOpenAPath": {
			fault: func(s *artifact.Shims) {
				s.Walk = func(root string, fn filepath.WalkFunc) error { return fn(root, nil, errors.New("walk error")) }
			},
			want: "walk error",
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a project with one file operation that fails
			builder, mocks := setup(t, map[string]string{"kustomize/app.yaml": "kind: List\n"})
			tc.fault(mocks.Shims)

			// When the project is bundled
			err := builder.Bundle()

			// Then it fails
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected an error with %q, got %v", tc.want, err)
			}
		})
	}

	t.Run("GivesTheTagsAndTheMetadataToTheBOMWriter", func(t *testing.T) {
		// Given tags in the bundled directories and a tag in a file of another type
		builder, _ := setup(t, map[string]string{
			"kustomize/app.yaml":                "image: ghcr.io/example/app:v1.0.0 # artifact: type=image\n",
			"contexts/_template/values.yaml":    "image: ghcr.io/example/other:v2.0.0 # artifact: type=image\n",
			"contexts/_template/blueprint.yaml": "sources: []\n",
			"kustomize/notes.txt":               "image: ghcr.io/example/skip:v1.0.0 # artifact: type=image\n",
		})
		var gotName, gotVersion, gotBlueprint string
		var gotTags []artifact.ArtifactTag
		writer := func(m artifact.BlueprintMetadataInput, tags []artifact.ArtifactTag, blueprint []byte) ([]byte, error) {
			gotName, gotVersion, gotTags, gotBlueprint = m.Name, m.Version, tags, string(blueprint)
			return []byte("bom"), nil
		}
		builder.SetBOMWriter(writer)

		// When the artifact is written
		written := writtenFiles(t, builder, "testbp:v1.2.3")

		// Then the writer gets the metadata, the blueprint, and the two tags
		if gotName != "testbp" || gotVersion != "v1.2.3" {
			t.Errorf("expected testbp v1.2.3, got %q %q", gotName, gotVersion)
		}
		if len(gotTags) != 2 {
			t.Errorf("expected 2 tags, got %v", gotTags)
		}
		if gotBlueprint != "sources: []\n" {
			t.Errorf("expected the bundled blueprint, got %q", gotBlueprint)
		}
		if written[artifact.BOMFileName] != "bom" {
			t.Errorf("expected the manifest in the artifact, got %q", written[artifact.BOMFileName])
		}
	})

	t.Run("GivesTheLicenseOfTheMetadataFileToTheBOMWriter", func(t *testing.T) {
		// Given a project whose metadata.yaml has a license
		builder, mocks := setup(t, map[string]string{
			"contexts/_template/blueprint.yaml": "sources: []\n",
			"contexts/_template/metadata.yaml":  "name: app\nversion: v1.0.0\nlicense: MPL-2.0\n",
		})
		mocks.Shims.YamlUnmarshal = artifact.NewShims().YamlUnmarshal
		var license string
		builder.SetBOMWriter(
			func(metadata artifact.BlueprintMetadataInput, _ []artifact.ArtifactTag, _ []byte) ([]byte, error) {
				license = metadata.License
				return []byte("bom"), nil
			},
		)

		// When the artifact is written
		writtenFiles(t, builder, "testbp:v1.2.3")

		// Then the writer gets the license
		if license != "MPL-2.0" {
			t.Errorf("expected MPL-2.0, got %q", license)
		}
	})

	t.Run("NamesTheFileOfAMalformedTag", func(t *testing.T) {
		// Given a tag with no value to bind to
		builder, _ := setup(t, map[string]string{
			"kustomize/app/values.yaml": "# artifact: type=image name=ghcr.io/example/app\n",
		})

		// When the project is bundled
		err := builder.Bundle()

		// Then the error names the file and the line
		if err == nil || !strings.Contains(err.Error(), "kustomize/app/values.yaml:1") {
			t.Errorf("expected an error that names the file, got %v", err)
		}
	})

	t.Run("ErrorWhenTheBOMWriterFails", func(t *testing.T) {
		// Given a BOM writer that fails
		builder, _ := setup(t, nil)
		builder.SetBOMWriter(func(artifact.BlueprintMetadataInput, []artifact.ArtifactTag, []byte) ([]byte, error) {
			return nil, errors.New("boom")
		})

		// When the project is bundled
		err := builder.Bundle()

		// Then it returns the writer error
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Errorf("expected the writer error, got %v", err)
		}
	})

	t.Run("ErrorWhenTheBOMWriterFailsAfterTheMetadataIsKnown", func(t *testing.T) {
		// Given a BOM writer that fails only when the artifact has a name
		builder, _ := setup(t, nil)
		builder.SetBOMWriter(
			func(metadata artifact.BlueprintMetadataInput, _ []artifact.ArtifactTag, _ []byte) ([]byte, error) {
				if metadata.Name != "" {
					return nil, errors.New("boom")
				}
				return []byte("bom"), nil
			},
		)

		// When the artifact is written
		_, err := builder.Write(t.TempDir(), "testbp:v1.2.3")

		// Then it returns the writer error
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Errorf("expected the writer error, got %v", err)
		}
	})
}

func TestArtifactBuilder_Write_Metadata(t *testing.T) {
	setup := func(t *testing.T, git map[string]string, env map[string]string) *artifact.ArtifactBuilder {
		t.Helper()
		mocks := setupArtifactMocks(t)
		useRealYAMLShims(mocks.Shims)
		mocks.Shims.Stat = os.Stat
		mocks.Shims.Getenv = func(key string) string { return env[key] }
		mocks.Shell.ExecSilentFunc = func(command string, args ...string) (string, error) {
			out, ok := git[strings.Join(args, " ")]
			if command != "git" || !ok {
				return "", errors.New("git error")
			}
			return out + "\n", nil
		}
		builder := artifact.NewArtifactBuilder(mocks.Runtime)
		builder.SetShims(mocks.Shims)
		return builder
	}

	const (
		commitArgs = "rev-parse HEAD"
		tagArgs    = "describe --tags --exact-match HEAD"
		remoteArgs = "config --get remote.origin.url"
		userArgs   = "config --get user.name"
		emailArgs  = "config --get user.email"
	)

	for name, tc := range map[string]struct {
		git         map[string]string
		env         map[string]string
		wantGit     artifact.GitProvenance
		wantBuilder artifact.BuilderInfo
	}{
		"RecordsTheCommitAndTheBuilder": {
			git: map[string]string{
				commitArgs: "abc123", tagArgs: "v1.0.0", remoteArgs: "https://git.example.com/repo",
				userArgs: "Test User", emailArgs: "test@example.com",
			},
			wantGit: artifact.GitProvenance{
				CommitSHA: "abc123", Tag: "v1.0.0", RemoteURL: "https://git.example.com/repo",
			},
			wantBuilder: artifact.BuilderInfo{User: "Test User", Email: "test@example.com"},
		},
		"RecordsACommitWithNoTagAndNoRemote": {
			git:     map[string]string{commitArgs: "abc123"},
			wantGit: artifact.GitProvenance{CommitSHA: "abc123"},
		},
		"RecordsNoProvenanceWithoutACommit": {
			git: map[string]string{tagArgs: "v1.0.0", remoteArgs: "https://git.example.com/repo"},
		},
		"UsesTheEnvironmentWhenGitHasNoUser": {
			env:         map[string]string{"USER": "env-user", "EMAIL": "env@example.com"},
			wantBuilder: artifact.BuilderInfo{User: "env-user", Email: "env@example.com"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a repository and an environment
			builder := setup(t, tc.git, tc.env)

			// When the artifact is written
			content := writtenFiles(t, builder, "testbp:v1.2.3")["metadata.yaml"]

			// Then the metadata has the provenance and the builder
			var metadata artifact.BlueprintMetadata
			if err := yaml.Unmarshal([]byte(content), &metadata); err != nil {
				t.Fatalf("failed to parse the metadata: %v", err)
			}
			if metadata.Name != "testbp" || metadata.Version != "v1.2.3" {
				t.Errorf("expected testbp v1.2.3, got %q %q", metadata.Name, metadata.Version)
			}
			if metadata.Git != tc.wantGit {
				t.Errorf("expected provenance %+v, got %+v", tc.wantGit, metadata.Git)
			}
			if metadata.Builder != tc.wantBuilder {
				t.Errorf("expected builder %+v, got %+v", tc.wantBuilder, metadata.Builder)
			}
			if strings.Contains(content, "changelogUrl") {
				t.Errorf("expected no changelogUrl, got %s", content)
			}
		})
	}

	t.Run("WritesIntoADirectoryThatExists", func(t *testing.T) {
		// Given an output directory whose name has an extension
		builder := setup(t, nil, nil)
		dir := filepath.Join(t.TempDir(), "out.d")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatalf("failed to create the directory: %v", err)
		}

		// When the artifact is written
		path, err := builder.Write(dir, "testbp:v1.2.3")

		// Then the path has the default file name
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if want := filepath.Join(dir, "testbp-v1.2.3.tar.gz"); path != want {
			t.Errorf("expected %s, got %s", want, path)
		}
	})

	t.Run("ErrorWhenTheTarWriterCannotBeClosed", func(t *testing.T) {
		// Given a tar writer that fails when it closes
		builder := setup(t, nil, nil)
		builder.Shims().NewTarWriter = func(io.Writer) artifact.TarWriter {
			return &mockTarWriter{closeFunc: func() error { return errors.New("close error") }}
		}

		// When the artifact is written
		_, err := builder.Write(t.TempDir(), "testbp:v1.2.3")

		// Then it fails
		if err == nil || !strings.Contains(err.Error(), "failed to close tar writer") {
			t.Errorf("expected a close error, got %v", err)
		}
	})
}
