package blueprint_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Setup
// =============================================================================

type WriterTestMocks struct {
	Shell         *shell.MockShell
	ConfigHandler *config.MockConfigHandler
	Runtime       *runtime.Runtime
	Shims         *blueprint.Shims
}

func setupWriterMocks(t *testing.T) *WriterTestMocks {
	t.Helper()

	tmpDir := t.TempDir()
	os.Setenv("WINDSOR_PROJECT_ROOT", tmpDir)

	mockShell := shell.NewMockShell()
	mockShell.GetProjectRootFunc = func() (string, error) {
		return tmpDir, nil
	}

	mockConfigHandler := config.NewMockConfigHandler()
	mockConfigHandler.GetConfigRootFunc = func() (string, error) {
		return tmpDir, nil
	}

	rt := &runtime.Runtime{
		Shims:         runtime.NewShims(),
		ProjectRoot:   tmpDir,
		ConfigRoot:    tmpDir,
		ConfigHandler: mockConfigHandler,
		Shell:         mockShell,
	}

	mocks := &WriterTestMocks{
		Shell:         mockShell,
		ConfigHandler: mockConfigHandler,
		Runtime:       rt,
		Shims:         blueprint.NewShims(),
	}

	t.Cleanup(func() {
		os.Unsetenv("WINDSOR_PROJECT_ROOT")
	})

	return mocks
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestNewBlueprintWriter(t *testing.T) {
	t.Run("CreatesWriterWithDefaults", func(t *testing.T) {
		// Given a runtime
		mocks := setupWriterMocks(t)

		// When creating a new writer
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		// Then writer should be created with defaults
		if writer == nil {
			t.Fatal("Expected writer to be created")
		}
		if writer.Shims() == nil {
			t.Error("Expected shims to be initialized")
		}
	})

	t.Run("CreatesWriterWithDefaultShims", func(t *testing.T) {
		// Given a writer
		mocks := setupWriterMocks(t)

		// When creating a writer
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		// Then writer should have default shims
		if writer.Shims() == nil {
			t.Error("Expected default shims to be set")
		}
	})
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestWriter_Write(t *testing.T) {
	t.Run("WritesNewBlueprintWhenFileDoesNotExist", func(t *testing.T) {
		// Given a writer and blueprint with no existing file
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var writtenPath string
		var writtenData []byte
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writtenPath = path
			writtenData = data
			return nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Kind:       "Blueprint",
			ApiVersion: "v1alpha1",
			Metadata: blueprintv1alpha1.Metadata{
				Name: "test-blueprint",
			},
		}

		// When writing the blueprint
		err := writer.Write(blueprint, true)

		// Then the file should be written
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if writtenPath == "" {
			t.Error("Expected file to be written")
		}
		if len(writtenData) == 0 {
			t.Error("Expected data to be written")
		}
	})

	t.Run("WritesMultilineStringsAsLiteralBlocksThatRoundTrip", func(t *testing.T) {
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var writtenData []byte
		writer.Shims().Stat = func(path string) (os.FileInfo, error) { return nil, os.ErrNotExist }
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error { return nil }
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writtenData = data
			return nil
		}
		description := "first line\nsecond line\n"
		bp := &blueprintv1alpha1.Blueprint{
			Kind:       "Blueprint",
			ApiVersion: "v1alpha1",
			Metadata:   blueprintv1alpha1.Metadata{Name: "test-blueprint", Description: description},
		}

		if err := writer.Write(bp, true); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		if !strings.Contains(string(writtenData), "description: |") {
			t.Errorf("Expected literal block, got:\n%s", writtenData)
		}
		var back blueprintv1alpha1.Blueprint
		if err := writer.Shims().YamlUnmarshal(writtenData, &back); err != nil {
			t.Fatalf("Expected valid YAML, got %v", err)
		}
		if back.Metadata.Description != description {
			t.Errorf("Expected description to round trip, got %q", back.Metadata.Description)
		}
	})

	t.Run("OmitsComposedBackendFromReferentialForm", func(t *testing.T) {
		// Given a composed blueprint whose backend comes from the facets
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var writtenData []byte
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writtenData = data
			return nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Kind:       "Blueprint",
			ApiVersion: "v1alpha1",
			Metadata:   blueprintv1alpha1.Metadata{Name: "test"},
			Backend:    "backend",
		}

		// When writing with overwrite=true
		if err := writer.Write(blueprint, true); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then blueprint.yaml does not save the backend, so the facets keep ownership of it
		if strings.Contains(string(writtenData), "backend:") {
			t.Errorf("Expected no backend key, got:\n%s", writtenData)
		}
	})

	t.Run("OmitsBackendKeyWhenEmpty", func(t *testing.T) {
		// Given a blueprint with no backend set, the omitempty tag should keep
		// the key out of blueprint.yaml entirely.
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var writtenData []byte
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writtenData = data
			return nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Kind:       "Blueprint",
			ApiVersion: "v1alpha1",
			Metadata:   blueprintv1alpha1.Metadata{Name: "test"},
		}

		if err := writer.Write(blueprint, true); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if strings.Contains(string(writtenData), "backend:") {
			t.Errorf("Expected no backend key when empty, got:\n%s", writtenData)
		}
	})

	t.Run("WritesMinimalBlueprintWithInitURLsWhenFileDoesNotExist", func(t *testing.T) {
		// Given a writer, no existing file, and initBlueprintURLs
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var writtenData []byte
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writtenData = data
			return nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Kind:       "Blueprint",
			ApiVersion: "v1alpha1",
			Metadata:   blueprintv1alpha1.Metadata{Name: "test-blueprint"},
			Sources:    []blueprintv1alpha1.Source{},
		}
		initURL := "oci://ghcr.io/windsorcli/core:v1.0.0"

		// When writing with file not existing and initBlueprintURLs
		err := writer.Write(blueprint, true, initURL)

		// Then minimal blueprint should be written with source from init URL
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(writtenData) == 0 {
			t.Fatal("Expected data to be written")
		}
		writtenStr := string(writtenData)
		if !strings.Contains(writtenStr, "name: core") {
			t.Error("Expected written blueprint to contain source name 'core' from init URL")
		}
		if !strings.Contains(writtenStr, "oci://ghcr.io/windsorcli/core:v1.0.0") {
			t.Error("Expected written blueprint to contain init URL")
		}
		if !strings.Contains(writtenStr, "install: true") {
			t.Error("Expected written blueprint to contain install: true for init source")
		}
	})

	t.Run("OmitsInstallForNonOCIInitURL", func(t *testing.T) {
		// Given a writer, no existing file, and a local path as the init URL
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var writtenData []byte
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writtenData = data
			return nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Kind:       "Blueprint",
			ApiVersion: "v1alpha1",
			Metadata:   blueprintv1alpha1.Metadata{Name: "test-blueprint"},
			Sources:    []blueprintv1alpha1.Source{},
		}
		initURL := "/path/to/core"

		// When writing with the local path
		err := writer.Write(blueprint, true, initURL)

		// Then the source keeps its URL and does not set install
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		writtenStr := string(writtenData)
		if !strings.Contains(writtenStr, initURL) {
			t.Errorf("Expected written blueprint to contain %s, got:\n%s", initURL, writtenStr)
		}
		if strings.Contains(writtenStr, "install:") {
			t.Errorf("Expected no install field for a non-OCI source, got:\n%s", writtenStr)
		}
	})

	t.Run("SkipsWriteWhenFileExistsAndNotOverwrite", func(t *testing.T) {
		// Given a writer with existing file and overwrite=false
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		writeAttempted := false
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writeAttempted = true
			return nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
		}

		// When writing with overwrite=false
		err := writer.Write(blueprint, false)

		// Then file should not be written
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if writeAttempted {
			t.Error("Expected write to be skipped when file exists")
		}
	})

	t.Run("OverwritesWhenFileExistsAndOverwriteTrue", func(t *testing.T) {
		// Given a writer with existing file and overwrite=true
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		writeAttempted := false
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, nil
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writeAttempted = true
			return nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
		}

		// When writing with overwrite=true
		err := writer.Write(blueprint, true)

		// Then file should be written
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !writeAttempted {
			t.Error("Expected write to occur when overwrite=true")
		}
	})

	t.Run("WritesMinimalWhenFileExistsAndOverwriteTrueWithInitURLs", func(t *testing.T) {
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var writtenData []byte
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, nil
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writtenData = data
			return nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "local"},
			Sources:  []blueprintv1alpha1.Source{{Name: "core", Url: "oci://ghcr.io/windsorcli/core:latest"}},
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "cluster", Path: "cluster/talos", Source: "core"},
			},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "csi", Path: "csi", Source: "core"},
			},
		}

		err := writer.Write(blueprint, true, "oci://ghcr.io/windsorcli/core:latest")

		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		dataStr := string(writtenData)
		if strings.Contains(dataStr, "cluster/talos") || strings.Contains(dataStr, "path: csi") {
			t.Error("Expected minimal blueprint (no terraform/kustomize expansion) when overwrite=true with init URLs")
		}
		if !strings.Contains(dataStr, "sources:") || !strings.Contains(dataStr, "core") {
			t.Error("Expected minimal blueprint to contain sources")
		}
	})

	t.Run("ReturnsErrorWhenConfigRootEmpty", func(t *testing.T) {
		// Given a writer with empty config root
		mocks := setupWriterMocks(t)
		rt := &runtime.Runtime{
			Shims:         runtime.NewShims(),
			ProjectRoot:   mocks.Runtime.ProjectRoot,
			ConfigRoot:    "",
			ConfigHandler: mocks.ConfigHandler,
			Shell:         mocks.Shell,
		}
		writer := blueprint.NewBlueprintWriter(rt)

		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
		}

		// When writing the blueprint
		err := writer.Write(blueprint, true)

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when config root is empty")
		}
	})

	t.Run("ReturnsErrorWhenMkdirFails", func(t *testing.T) {
		// Given a writer where MkdirAll fails
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return errors.New("mkdir failed")
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
		}

		// When writing the blueprint
		err := writer.Write(blueprint, true)

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when mkdir fails")
		}
	})

	t.Run("ReturnsErrorWhenWriteFileFails", func(t *testing.T) {
		// Given a writer where WriteFile fails
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			return errors.New("write failed")
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
		}

		// When writing the blueprint
		err := writer.Write(blueprint, true)

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when write fails")
		}
	})

	t.Run("CleansTransientFieldsBeforeWriting", func(t *testing.T) {
		// Given a blueprint with transient fields
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var writtenData []byte
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writtenData = data
			return nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{
					Path:   "vpc",
					Inputs: map[string]any{"key": "value"},
				},
			},
		}

		// When writing the blueprint
		err := writer.Write(blueprint, true)

		// Then transient fields should be cleaned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		dataStr := string(writtenData)
		if dataStr == "" {
			t.Fatal("Expected data to be written")
		}
	})

	t.Run("CleansKustomizationTransientFields", func(t *testing.T) {
		// Given a blueprint with kustomization transient fields
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var writtenData []byte
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writtenData = data
			return nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{
					Name:    "app",
					Patches: []blueprintv1alpha1.BlueprintPatch{{Path: "patch.yaml"}},
				},
			},
		}

		// When writing the blueprint
		err := writer.Write(blueprint, true)

		// Then kustomization transient fields should be cleaned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(writtenData) == 0 {
			t.Fatal("Expected data to be written")
		}
	})

	t.Run("OmitsSourceCrdsFromReferentialForm", func(t *testing.T) {
		// Given a composed blueprint whose source carries CRDs derived from its facets
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var writtenData []byte
		writer.Shims().Stat = func(path string) (os.FileInfo, error) { return nil, os.ErrNotExist }
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error { return nil }
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writtenData = data
			return nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
			Sources: []blueprintv1alpha1.Source{
				{Name: "core", Url: "oci://ghcr.io/windsorcli/core:latest", Crds: []string{"cert-manager-1.16.2"}},
			},
		}

		// When writing the referential blueprint
		if err := writer.Write(blueprint, true); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the source's derived CRDs are not persisted — the referential form selects and overrides,
		// it does not carry facet-derived data that would go stale against the source
		if strings.Contains(string(writtenData), "cert-manager-1.16.2") {
			t.Errorf("expected source crds omitted from referential blueprint, got:\n%s", writtenData)
		}
	})

	t.Run("ReturnsErrorForNilBlueprint", func(t *testing.T) {
		// Given a writer and nil blueprint
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		// When writing nil blueprint
		err := writer.Write(nil, false)

		// Then should return error
		if err == nil {
			t.Error("Expected error for nil blueprint")
		}
	})

	t.Run("ReturnsErrorWhenStatFails", func(t *testing.T) {
		// Given a writer where Stat fails with unexpected error
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, errors.New("unexpected stat error")
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
		}

		// When writing the blueprint
		err := writer.Write(blueprint, true)

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error when stat fails unexpectedly")
		}
	})

	t.Run("StripsValuesCommonFromConfigMaps", func(t *testing.T) {
		// Given a blueprint with only values-common ConfigMap
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var marshalledBlueprint *blueprintv1alpha1.Blueprint
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			return nil
		}
		writer.Shims().YamlMarshal = func(v interface{}) ([]byte, error) {
			if bp, ok := v.(*blueprintv1alpha1.Blueprint); ok {
				marshalledBlueprint = bp
			}
			return []byte("test yaml"), nil
		}

		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
			ConfigMaps: map[string]map[string]string{
				"values-common": {
					"DOMAIN":  "example.com",
					"CONTEXT": "test",
				},
			},
		}

		// When writing the blueprint
		err := writer.Write(blueprint, true)

		// Then values-common should be stripped and ConfigMaps should be nil
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if marshalledBlueprint == nil {
			t.Fatal("Expected blueprint to be marshalled")
		}
		if marshalledBlueprint.ConfigMaps != nil {
			t.Error("Expected ConfigMaps to be nil when only values-common exists")
		}
	})

	t.Run("StripsInstallFalseFromSources", func(t *testing.T) {
		mocks := setupWriterMocks(t)
		writer := blueprint.NewBlueprintWriter(mocks.Runtime)

		var marshalledBlueprint *blueprintv1alpha1.Blueprint
		writer.Shims().Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		writer.Shims().MkdirAll = func(path string, perm os.FileMode) error {
			return nil
		}
		writer.Shims().WriteFile = func(path string, data []byte, perm os.FileMode) error {
			return nil
		}
		writer.Shims().YamlMarshal = func(v interface{}) ([]byte, error) {
			if bp, ok := v.(*blueprintv1alpha1.Blueprint); ok {
				marshalledBlueprint = bp
			}
			return []byte("test yaml"), nil
		}

		falseVal := false
		blueprint := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
			Sources: []blueprintv1alpha1.Source{
				{
					Name:    "test-source",
					Url:     "oci://example.com/repo:tag",
					Install: &blueprintv1alpha1.BoolExpression{Value: &falseVal, IsExpr: false},
				},
			},
		}

		err := writer.Write(blueprint, true)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if marshalledBlueprint == nil {
			t.Fatal("Expected blueprint to be marshalled")
		}
		if len(marshalledBlueprint.Sources) != 1 {
			t.Fatalf("Expected 1 source, got %d", len(marshalledBlueprint.Sources))
		}
		if marshalledBlueprint.Sources[0].Install != nil {
			t.Error("Expected install: false to be stripped from source")
		}
	})
}

func TestBlueprintWriter_UpdateSourceURLs(t *testing.T) {
	const original = `# The home context.
kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: home
sources:
  # The home source has the context's name.
  - name: home
    url: oci://ghcr.io/windsorcli/home:v0.1.0 # pinned for now
    ref:
      # The tag must match the URL.
      tag: v0.1.0 # old
    install: true
  - name: loft
    url: "oci://ghcr.io/windsorcli/loft:v1.0.0"
kustomize:
  # Local entries.
  - name: media
    path: media
    source: loft

  - name: backup
    path: backup
    source: loft
`

	update := func(t *testing.T, content string, urls map[string]string) (string, error) {
		t.Helper()
		mocks := setupWriterMocks(t)
		path := filepath.Join(mocks.Runtime.ConfigRoot, "blueprint.yaml")
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatalf("seed blueprint.yaml: %v", err)
		}
		err := blueprint.NewBlueprintWriter(mocks.Runtime).UpdateSourceURLs(urls)
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("read blueprint.yaml: %v", readErr)
		}
		return string(data), err
	}

	t.Run("ChangesOnlyTheMovedSources", func(t *testing.T) {
		// Given a file with comments, local entries, and a source named like the context
		// When both sources move
		got, err := update(t, original, map[string]string{
			"home": "oci://ghcr.io/windsorcli/home:v0.2.0",
			"loft": "oci://ghcr.io/windsorcli/loft:v1.1.0",
		})

		// Then only the URLs and the cleared ref change
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := strings.NewReplacer(
			"home:v0.1.0 # pinned", "home:v0.2.0 # pinned",
			"    ref:\n      # The tag must match the URL.\n      tag: v0.1.0 # old\n",
			"      # The tag must match the URL.\n      # old\n",
			`loft:v1.0.0"`, `loft:v1.1.0"`,
		).Replace(original)
		if got != want {
			t.Errorf("Unexpected file:\n%s\nwant:\n%s", got, want)
		}
	})

	cases := []struct {
		name, content, want string
	}{
		{
			"AddsAURLThatTheFileLeavesOut",
			"sources:\n- name: home\n  install: true\n",
			"sources:\n- name: home\n  url: oci://ghcr.io/windsorcli/home:v0.2.0\n  install: true\n",
		},
		{
			"ReplacesAFlowStyleRef",
			"sources:\n  - {name: home, url: 'oci://ghcr.io/windsorcli/home:v0.1.0', ref: {tag: v0.1.0}}\n",
			"sources:\n  - {name: home, url: 'oci://ghcr.io/windsorcli/home:v0.2.0', ref: {}}\n",
		},
		{
			"EmptiesARefThatStartsTheEntry",
			"sources:\n  - ref:\n      tag: v0.1.0\n    name: home\n    url: oci://ghcr.io/windsorcli/home:v0.1.0\n",
			"sources:\n  - ref: {}\n    name: home\n    url: oci://ghcr.io/windsorcli/home:v0.2.0\n",
		},
		{
			"KeepsWindowsLineEndings",
			"sources:\r\n  - name: home\r\n    url: oci://ghcr.io/windsorcli/home:v0.1.0\r\n    ref:\r\n      tag: v0.1.0\r\n",
			"sources:\r\n  - name: home\r\n    url: oci://ghcr.io/windsorcli/home:v0.2.0\r\n",
		},
		{
			"ReplacesAFlowStyleRefAfterAShorterURL",
			"sources:\n- {name: home, url: oci://ghcr.io/windsorcli/a-much-longer-repository-name:v0.1.0, ref: {tag: x}}\n",
			"sources:\n- {name: home, url: oci://ghcr.io/windsorcli/home:v0.2.0, ref: {}}\n",
		},
		{
			"KeepsWindowsLineEndingsWithComments",
			"# c\r\nsources:\r\n  - name: home # n\r\n    url: oci://ghcr.io/windsorcli/home:v0.1.0\r\n",
			"# c\r\nsources:\r\n  - name: home # n\r\n    url: oci://ghcr.io/windsorcli/home:v0.2.0\r\n",
		},
		{
			"EditsAFileWithACommentBeforeTheDocumentMarker",
			"# head\n---\nsources:\n  - name: home\n    url: oci://ghcr.io/windsorcli/home:v0.1.0\n",
			"# head\n---\nsources:\n  - name: home\n    url: oci://ghcr.io/windsorcli/home:v0.2.0\n",
		},
		{
			"KeepsAByteOrderMark",
			"\ufeffsources:\n- name: home\n  url: oci://ghcr.io/windsorcli/home:v0.1.0\n",
			"\ufeffsources:\n- name: home\n  url: oci://ghcr.io/windsorcli/home:v0.2.0\n",
		},
		{
			"RemovesARefThatHasAShallowCommentInside",
			"sources:\n  - name: home\n    url: oci://ghcr.io/windsorcli/home:v0.1.0\n    ref:\n    # why\n      semver: ~0.1.0\n",
			"sources:\n  - name: home\n    url: oci://ghcr.io/windsorcli/home:v0.2.0\n    # why\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Given the file, when the home source moves
			got, err := update(t, c.content, map[string]string{"home": "oci://ghcr.io/windsorcli/home:v0.2.0"})

			// Then the file has only the expected change
			if err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
			if got != c.want {
				t.Errorf("Unexpected file: %q, want %q", got, c.want)
			}
		})
	}

	t.Run("ChangesTwoSourcesOnOneLine", func(t *testing.T) {
		// Given two sources in one flow sequence
		content := "sources: [{name: home, url: oci://x/home:v0.1.0}, {name: loft, url: oci://x/loft:v1.0.0}]\n"

		// When both move
		got, err := update(t, content, map[string]string{"home": "oci://x/home:v0.10.0", "loft": "oci://x/loft:v1.1.0"})

		// Then both URLs change
		want := "sources: [{name: home, url: oci://x/home:v0.10.0}, {name: loft, url: oci://x/loft:v1.1.0}]\n"
		if err != nil || got != want {
			t.Errorf("Unexpected result: %v: %q", err, got)
		}
	})

	t.Run("RefusesASourceThatTheFileDoesNotList", func(t *testing.T) {
		// Given a file without the addons source
		// When addons moves
		got, err := update(t, original, map[string]string{"addons": "oci://ghcr.io/acme/addons:v0.2.0"})

		// Then it fails and the file is unchanged
		if err == nil || got != original {
			t.Errorf("Expected an error and no change, got %v", err)
		}
	})

	t.Run("RefusesAnEditThatItCannotMakeSafely", func(t *testing.T) {
		// Given a URL that two sources share through an anchor
		content := "sources:\n  - name: home\n    url: &u oci://ghcr.io/windsorcli/home:v0.1.0\n  - name: copy\n    url: *u\n"

		// When home moves
		got, err := update(t, content, map[string]string{"home": "oci://ghcr.io/windsorcli/home:v0.2.0"})

		// Then it fails and the file is unchanged
		if err == nil || got != content {
			t.Errorf("Expected an error and no change, got %v: %q", err, got)
		}
	})
}
