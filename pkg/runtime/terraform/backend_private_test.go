package terraform

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Setup
// =============================================================================

// setupRebaseMocks returns mocks for backendType with block as the backend config block.
// The project root is /test/project and the blueprint has a named, a nested, and a local component.
func setupRebaseMocks(t *testing.T, backendType string, block map[string]any) *Mocks {
	t.Helper()
	mocks := setupMocks(t, &SetupOptions{BackendType: backendType})
	mocks.ConfigHandler.GetWindsorScratchPathFunc = func() (string, error) {
		return filepath.Join("/test/project", ".windsor", "contexts", "default"), nil
	}
	mocks.ConfigHandler.GetFunc = func(key string) any {
		if key == "terraform.backend."+backendType && block != nil {
			return block
		}
		return nil
	}
	mocks.Provider.SetTerraformComponents([]blueprintv1alpha1.TerraformComponent{
		{Name: "backend", Path: "backend/kubernetes"},
		{Path: "cluster/talos", Source: "core"},
		{Path: "network"},
	})
	return mocks
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestTerraformProvider_GenerateBackendOverride(t *testing.T) {
	t.Parallel()
	t.Run("CreatesTerraformGitignoreForProjectModule", func(t *testing.T) {
		t.Parallel()
		// Given a local backend and a module directory under the project terraform folder
		mocks := setupMocks(t, &SetupOptions{BackendType: "local"})
		written := map[string]string{}
		mocks.Provider.Shims.ReadFile = func(path string) ([]byte, error) { return nil, os.ErrNotExist }
		mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
			written[path] = string(data)
			return nil
		}

		// When generating the backend override
		err := mocks.Provider.GenerateBackendOverride(filepath.Join("/test/project", "terraform", "demo"))

		// Then terraform/.gitignore ignores backend_override.tf
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		got := written[filepath.Join("/test/project", "terraform", ".gitignore")]
		if got != "backend_override.tf\n" {
			t.Errorf("Expected gitignore entry, got %q", got)
		}
	})

	t.Run("WarnsAndSucceedsWhenGitignoreWriteFails", func(t *testing.T) {
		t.Parallel()
		// Given a gitignore write that fails after the override file is written
		mocks := setupMocks(t, &SetupOptions{BackendType: "local"})
		var stderr bytes.Buffer
		mocks.Provider.warningWriter = &stderr
		mocks.Provider.Shims.ReadFile = func(path string) ([]byte, error) { return nil, os.ErrNotExist }
		mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
			if strings.HasSuffix(path, ".gitignore") {
				return errors.New("read-only file system")
			}
			return nil
		}

		// When generating the backend override
		err := mocks.Provider.GenerateBackendOverride(filepath.Join("/test/project", "terraform", "demo"))

		// Then the call succeeds and the failure is reported as a warning
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !strings.Contains(stderr.String(), "terraform/.gitignore") {
			t.Errorf("Expected gitignore warning, got %q", stderr.String())
		}
	})

	t.Run("AppendsToExistingTerraformGitignore", func(t *testing.T) {
		t.Parallel()
		// Given an existing terraform/.gitignore without a trailing newline
		mocks := setupMocks(t, &SetupOptions{BackendType: "local"})
		written := map[string]string{}
		mocks.Provider.Shims.ReadFile = func(path string) ([]byte, error) { return []byte("*.tfstate"), nil }
		mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
			written[path] = string(data)
			return nil
		}

		// When generating the backend override
		err := mocks.Provider.GenerateBackendOverride(filepath.Join("/test/project", "terraform", "demo"))

		// Then the entry is appended and existing content is kept
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		got := written[filepath.Join("/test/project", "terraform", ".gitignore")]
		if got != "*.tfstate\nbackend_override.tf\n" {
			t.Errorf("Expected appended entry, got %q", got)
		}
	})

	t.Run("LeavesTerraformGitignoreWhenEntryPresent", func(t *testing.T) {
		t.Parallel()
		// Given a terraform/.gitignore that already ignores the file
		mocks := setupMocks(t, &SetupOptions{BackendType: "local"})
		var ignoreWrites int
		mocks.Provider.Shims.ReadFile = func(path string) ([]byte, error) { return []byte("backend_override.tf\n"), nil }
		mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
			if strings.HasSuffix(path, ".gitignore") {
				ignoreWrites++
			}
			return nil
		}

		// When generating the backend override
		err := mocks.Provider.GenerateBackendOverride(filepath.Join("/test/project", "terraform", "demo"))

		// Then the gitignore is not rewritten
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if ignoreWrites != 0 {
			t.Errorf("Expected no gitignore write, got %d", ignoreWrites)
		}
	})

	t.Run("SkipsGitignoreOutsideProjectTerraformFolder", func(t *testing.T) {
		t.Parallel()
		// Given a directory under the Windsor scratch path
		mocks := setupMocks(t, &SetupOptions{BackendType: "local"})
		var ignoreWrites int
		mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
			if strings.HasSuffix(path, ".gitignore") {
				ignoreWrites++
			}
			return nil
		}

		// When generating the backend override
		err := mocks.Provider.GenerateBackendOverride(filepath.Join("/test/project", ".windsor", "contexts", "local", "demo"))

		// Then no gitignore is written
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if ignoreWrites != 0 {
			t.Errorf("Expected no gitignore write, got %d", ignoreWrites)
		}
	})

	t.Run("CreatesLocalBackendOverride", func(t *testing.T) {
		t.Parallel()
		// Given a provider with local backend type
		mocks := setupMocks(t, &SetupOptions{BackendType: "local"})

		var writtenPath string
		var writtenData []byte
		mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
			writtenPath = path
			writtenData = data
			return nil
		}

		// When generating backend override
		err := mocks.Provider.GenerateBackendOverride("/test/dir")

		// Then it should write local backend config
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		expectedPath := filepath.Join("/test/dir", "backend_override.tf")
		if writtenPath != expectedPath {
			t.Errorf("Expected to write to %s, got %s", expectedPath, writtenPath)
		}

		expectedConfig := "terraform {\n  backend \"local\" {}\n}"
		if string(writtenData) != expectedConfig {
			t.Errorf("Expected backend config to be %q, got %q", expectedConfig, string(writtenData))
		}
	})

	t.Run("CreatesS3BackendOverride", func(t *testing.T) {
		t.Parallel()
		// Given a provider with s3 backend type
		mocks := setupMocks(t, &SetupOptions{BackendType: "s3"})

		mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
			return nil
		}

		// When generating backend override
		err := mocks.Provider.GenerateBackendOverride("/test/dir")

		// Then it should succeed
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})

	t.Run("CreatesKubernetesBackendOverride", func(t *testing.T) {
		t.Parallel()
		// Given a provider with kubernetes backend type
		mocks := setupMocks(t, &SetupOptions{BackendType: "kubernetes"})

		mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
			return nil
		}

		// When generating backend override
		err := mocks.Provider.GenerateBackendOverride("/test/dir")

		// Then it should succeed
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})

	t.Run("CreatesAzurermBackendOverride", func(t *testing.T) {
		t.Parallel()
		// Given a provider with azurerm backend type
		mocks := setupMocks(t, &SetupOptions{BackendType: "azurerm"})

		mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
			return nil
		}

		// When generating backend override
		err := mocks.Provider.GenerateBackendOverride("/test/dir")

		// Then it should succeed
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})

	t.Run("CreatesGcsBackendOverride", func(t *testing.T) {
		t.Parallel()
		// Given a provider with gcs backend type
		mocks := setupMocks(t, &SetupOptions{BackendType: "gcs"})

		mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
			return nil
		}

		// When generating backend override
		err := mocks.Provider.GenerateBackendOverride("/test/dir")

		// Then it should succeed
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})

	t.Run("RemovesBackendOverrideForNone", func(t *testing.T) {
		t.Parallel()
		// Given a provider with none backend type
		mocks := setupMocks(t, &SetupOptions{BackendType: "none"})

		var removedPath string
		mocks.Provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, nil
		}
		mocks.Provider.Shims.Remove = func(path string) error {
			removedPath = path
			return nil
		}

		// When generating backend override
		err := mocks.Provider.GenerateBackendOverride("/test/dir")

		// Then backend override file should be removed
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		expectedPath := filepath.Join("/test/dir", "backend_override.tf")
		if removedPath != expectedPath {
			t.Errorf("Expected to remove %s, got %s", expectedPath, removedPath)
		}
	})

	t.Run("HandlesUnsupportedBackend", func(t *testing.T) {
		t.Parallel()
		// Given a provider with unsupported backend type
		mocks := setupMocks(t)

		mocks.ConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "unsupported"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		// When generating backend override
		err := mocks.Provider.GenerateBackendOverride("/test/dir")

		// Then it should return an error
		if err == nil {
			t.Fatal("Expected error for unsupported backend")
		}

		if err.Error() != "unsupported backend: unsupported" {
			t.Errorf("Expected unsupported backend error, got %v", err)
		}
		if we := werror.Find(err); we == nil || we.Remediation != unsupportedBackendRemediation {
			t.Errorf("Expected the valid backend types as the remediation, got: %v", we)
		}
	})

	t.Run("HandlesWriteFileError", func(t *testing.T) {
		t.Parallel()
		// Given a provider with WriteFile that fails
		mocks := setupMocks(t, &SetupOptions{BackendType: "local"})

		mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
			return errors.New("write failed")
		}

		// When generating backend override
		err := mocks.Provider.GenerateBackendOverride("/test/dir")

		// Then it should return an error
		if err == nil {
			t.Fatal("Expected error on write failure")
		}
	})

	t.Run("HandlesRemoveError", func(t *testing.T) {
		t.Parallel()
		// Given a provider with Remove that fails
		mocks := setupMocks(t, &SetupOptions{BackendType: "none"})

		mocks.Provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, nil
		}
		mocks.Provider.Shims.Remove = func(path string) error {
			return errors.New("remove failed")
		}

		// When generating backend override
		err := mocks.Provider.GenerateBackendOverride("/test/dir")

		// Then it should return an error
		if err == nil {
			t.Fatal("Expected error on remove failure")
		}
	})
}

// =============================================================================
// Test Private Methods
// =============================================================================

func TestTerraformProvider_generateBackendConfigArgs(t *testing.T) {
	t.Parallel()
	t.Run("GeneratesLocalBackendArgs", func(t *testing.T) {
		t.Parallel()
		// Given a provider with local backend configuration
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		windsorScratchPath := "/test/scratch"
		mockConfig.GetWindsorScratchPathFunc = func() (string, error) {
			return windsorScratchPath, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "local"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		// When generating backend config args
		args, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should generate local backend args with correct path
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		expectedPath := filepath.ToSlash(filepath.Join(windsorScratchPath, ".tfstate", "test/path", "terraform.tfstate"))
		foundPath := false
		for _, arg := range args {
			if strings.Contains(arg, expectedPath) {
				foundPath = true
				break
			}
		}
		if !foundPath {
			t.Errorf("Expected args to contain path %s, got %v", expectedPath, args)
		}
	})

	t.Run("GeneratesLocalBackendArgsWithPrefix", func(t *testing.T) {
		t.Parallel()
		// Given a provider with local backend and prefix configuration
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		windsorScratchPath := "/test/scratch"
		mockConfig.GetWindsorScratchPathFunc = func() (string, error) {
			return windsorScratchPath, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "local"
			}
			if key == "terraform.backend.prefix" {
				return "my-prefix"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		// When generating backend config args
		args, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should include prefix in path
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		expectedPath := filepath.ToSlash(filepath.Join(windsorScratchPath, ".tfstate", "my-prefix", "test/path", "terraform.tfstate"))
		foundPath := false
		for _, arg := range args {
			if strings.Contains(arg, expectedPath) {
				foundPath = true
				break
			}
		}
		if !foundPath {
			t.Errorf("Expected args to contain path %s, got %v", expectedPath, args)
		}
	})

	t.Run("IncludesBackendTfvars", func(t *testing.T) {
		t.Parallel()
		// Given a provider with backend.tfvars file
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		windsorScratchPath := "/test/scratch"
		mockConfig.GetWindsorScratchPathFunc = func() (string, error) {
			return windsorScratchPath, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "s3"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		mockConfig.GetFunc = func(key string) any {
			if key == "terraform.backend.s3" {
				return map[string]any{}
			}
			return nil
		}

		provider.Shims.YamlMarshal = func(v any) ([]byte, error) { return []byte("{}"), nil }
		provider.Shims.YamlUnmarshal = func(data []byte, v any) error {
			m := v.(*map[string]any)
			*m = map[string]any{}
			return nil
		}

		backendTfvarsPath := filepath.Join(configRoot, "backend.tfvars")
		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			if filepath.ToSlash(path) == filepath.ToSlash(backendTfvarsPath) {
				return nil, nil
			}
			return nil, os.ErrNotExist
		}

		// Mock filepath.Abs by using a custom Stat that returns a file for the backend.tfvars path
		originalStat := provider.Shims.Stat
		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			if filepath.ToSlash(path) == filepath.ToSlash(backendTfvarsPath) {
				return nil, nil
			}
			return originalStat(path)
		}

		// When generating backend config args
		args, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should include backend.tfvars
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		foundTfvars := false
		for _, arg := range args {
			if strings.Contains(arg, "backend.tfvars") {
				foundTfvars = true
				break
			}
		}
		if !foundTfvars {
			t.Errorf("Expected args to contain backend.tfvars, got %v", args)
		}
	})

	t.Run("PrefersNewBackendTfvarsLocation", func(t *testing.T) {
		t.Parallel()
		// Given a provider with both new and old backend.tfvars locations
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		windsorScratchPath := "/test/scratch"
		mockConfig.GetWindsorScratchPathFunc = func() (string, error) {
			return windsorScratchPath, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "s3"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		mockConfig.GetFunc = func(key string) any {
			if key == "terraform.backend.s3" {
				return map[string]any{}
			}
			return nil
		}
		provider.Shims.YamlMarshal = func(v any) ([]byte, error) { return []byte("{}"), nil }
		provider.Shims.YamlUnmarshal = func(data []byte, v any) error {
			m := v.(*map[string]any)
			*m = map[string]any{}
			return nil
		}

		newLocation := filepath.Join(configRoot, "backend.tfvars")
		oldLocation := filepath.Join(configRoot, "terraform", "backend.tfvars")

		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			slashPath := filepath.ToSlash(path)
			if slashPath == filepath.ToSlash(newLocation) || slashPath == filepath.ToSlash(oldLocation) {
				return nil, nil
			}
			return nil, os.ErrNotExist
		}

		// When generating backend config args
		args, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should prefer new location
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		foundNewLocation := false
		foundOldLocation := false
		newLocationSlash := filepath.ToSlash(newLocation)
		oldLocationSlash := filepath.ToSlash(oldLocation)
		for _, arg := range args {
			if strings.Contains(arg, newLocationSlash) {
				foundNewLocation = true
			}
			if strings.Contains(arg, oldLocationSlash) {
				foundOldLocation = true
			}
		}
		if !foundNewLocation {
			t.Errorf("Expected args to prefer new location %s, got %v", newLocationSlash, args)
		}
		if foundOldLocation {
			t.Errorf("Expected args to not include old location %s when new location exists, got %v", oldLocationSlash, args)
		}
	})

	t.Run("FallsBackToOldBackendTfvarsLocation", func(t *testing.T) {
		t.Parallel()
		// Given a provider with only old backend.tfvars location
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		windsorScratchPath := "/test/scratch"
		mockConfig.GetWindsorScratchPathFunc = func() (string, error) {
			return windsorScratchPath, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "s3"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		mockConfig.GetFunc = func(key string) any {
			if key == "terraform.backend.s3" {
				return map[string]any{}
			}
			return nil
		}
		provider.Shims.YamlMarshal = func(v any) ([]byte, error) { return []byte("{}"), nil }
		provider.Shims.YamlUnmarshal = func(data []byte, v any) error {
			m := v.(*map[string]any)
			*m = map[string]any{}
			return nil
		}

		newLocation := filepath.Join(configRoot, "backend.tfvars")
		oldLocation := filepath.Join(configRoot, "terraform", "backend.tfvars")

		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			slashPath := filepath.ToSlash(path)
			if slashPath == filepath.ToSlash(oldLocation) {
				return nil, nil
			}
			if slashPath == filepath.ToSlash(newLocation) {
				return nil, os.ErrNotExist
			}
			return nil, os.ErrNotExist
		}

		// When generating backend config args
		args, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should fall back to old location
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		foundOldLocation := false
		oldLocationSlash := filepath.ToSlash(oldLocation)
		for _, arg := range args {
			if strings.Contains(arg, oldLocationSlash) {
				foundOldLocation = true
				break
			}
		}
		if !foundOldLocation {
			t.Errorf("Expected args to fall back to old location %s, got %v", oldLocationSlash, args)
		}
	})

	t.Run("SkipsBackendTfvarsForLocalBackend", func(t *testing.T) {
		t.Parallel()
		// Given a provider with a local backend and a backend.tfvars file on disk (e.g. left
		// over from a prior s3 setup, or mid-bootstrap while the backend type is temporarily
		// pinned to local)
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}
		windsorScratchPath := "/test/scratch"
		mockConfig.GetWindsorScratchPathFunc = func() (string, error) {
			return windsorScratchPath, nil
		}
		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "local"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}
		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		backendTfvarsPath := filepath.Join(configRoot, "backend.tfvars")
		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			if filepath.ToSlash(path) == filepath.ToSlash(backendTfvarsPath) {
				return nil, nil
			}
			return nil, os.ErrNotExist
		}

		// When generating backend config args for the local backend
		args, err := provider.generateBackendConfigArgs("test/path", configRoot)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then backend.tfvars must not be referenced — otherwise terraform would try to
		// apply s3/azurerm-shaped keys to the local backend and reject them.
		for _, arg := range args {
			if strings.Contains(arg, "backend.tfvars") {
				t.Errorf("Expected args to not reference backend.tfvars for local backend, got %v", args)
				break
			}
		}
	})

	t.Run("GeneratesS3BackendArgs", func(t *testing.T) {
		t.Parallel()
		// Given a provider with S3 backend configuration
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "s3"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		mockConfig.GetFunc = func(key string) any {
			if key == "terraform.backend.s3" {
				return map[string]any{"bucket": "my-bucket", "region": "us-east-1"}
			}
			return nil
		}

		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		provider.Shims.YamlMarshal = func(v any) ([]byte, error) {
			return []byte("bucket: my-bucket\nregion: us-east-1"), nil
		}

		provider.Shims.YamlUnmarshal = func(data []byte, v any) error {
			m := v.(*map[string]any)
			*m = map[string]any{
				"bucket": "my-bucket",
				"region": "us-east-1",
			}
			return nil
		}

		// When generating backend config args
		args, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should generate S3 backend args
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		foundKey := false
		for _, arg := range args {
			if strings.Contains(arg, "key=") && strings.Contains(arg, "test/path") {
				foundKey = true
				break
			}
		}
		if !foundKey {
			t.Errorf("Expected args to contain key for test/path, got %v", args)
		}
	})

	t.Run("GeneratesKubernetesBackendArgs", func(t *testing.T) {
		t.Parallel()
		// Given a provider with kubernetes backend configuration
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "kubernetes"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		mockConfig.GetFunc = func(key string) any {
			if key == "terraform.backend.kubernetes" {
				return map[string]any{"secret_suffix": "terraform-state"}
			}
			return nil
		}

		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		provider.Shims.YamlMarshal = func(v any) ([]byte, error) {
			return []byte("secret_suffix: terraform-state"), nil
		}

		provider.Shims.YamlUnmarshal = func(data []byte, v any) error {
			m := v.(*map[string]any)
			*m = map[string]any{
				"secret_suffix": "terraform-state",
			}
			return nil
		}

		// When generating backend config args
		args, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should generate kubernetes backend args
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		foundSecretSuffix := false
		for _, arg := range args {
			if strings.Contains(arg, "secret_suffix=") {
				foundSecretSuffix = true
				break
			}
		}
		if !foundSecretSuffix {
			t.Errorf("Expected args to contain secret_suffix, got %v", args)
		}
	})

	t.Run("GeneratesKubernetesBackendArgsWithPrefix", func(t *testing.T) {
		t.Parallel()
		// Given a provider with kubernetes backend and prefix
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "kubernetes"
			}
			if key == "terraform.backend.prefix" {
				return "my/prefix"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		mockConfig.GetFunc = func(key string) any {
			if key == "terraform.backend.kubernetes" {
				return map[string]any{}
			}
			return nil
		}

		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		// When generating backend config args
		args, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should include prefix in secret_suffix
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		foundSecretSuffix := false
		for _, arg := range args {
			if strings.Contains(arg, "secret_suffix=") && strings.Contains(arg, "my-prefix") {
				foundSecretSuffix = true
				break
			}
		}
		if !foundSecretSuffix {
			t.Errorf("Expected args to contain secret_suffix with prefix, got %v", args)
		}
	})

	t.Run("GeneratesAzurermBackendArgs", func(t *testing.T) {
		t.Parallel()
		// Given a provider with azurerm backend configuration
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "azurerm"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		mockConfig.GetFunc = func(key string) any {
			if key == "terraform.backend.azurerm" {
				return map[string]any{"resource_group_name": "rg", "storage_account_name": "sa", "container_name": "container"}
			}
			return nil
		}

		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		provider.Shims.YamlMarshal = func(v any) ([]byte, error) {
			return []byte("resource_group_name: rg\nstorage_account_name: sa\ncontainer_name: container"), nil
		}

		provider.Shims.YamlUnmarshal = func(data []byte, v any) error {
			m := v.(*map[string]any)
			*m = map[string]any{
				"resource_group_name":  "rg",
				"storage_account_name": "sa",
				"container_name":       "container",
			}
			return nil
		}

		// When generating backend config args
		args, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should generate azurerm backend args
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		foundKey := false
		for _, arg := range args {
			if strings.Contains(arg, "key=") && strings.Contains(arg, "test/path") {
				foundKey = true
				break
			}
		}
		if !foundKey {
			t.Errorf("Expected args to contain key for test/path, got %v", args)
		}
	})

	t.Run("GeneratesGcsBackendArgs", func(t *testing.T) {
		t.Parallel()
		// Given a provider with gcs backend configuration
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "gcs"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		mockConfig.GetFunc = func(key string) any {
			if key == "terraform.backend.gcs" {
				return map[string]any{"bucket": "bucket"}
			}
			return nil
		}

		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		provider.Shims.YamlMarshal = func(v any) ([]byte, error) {
			return []byte("bucket: bucket"), nil
		}

		provider.Shims.YamlUnmarshal = func(data []byte, v any) error {
			m := v.(*map[string]any)
			*m = map[string]any{
				"bucket": "bucket",
			}
			return nil
		}

		// When generating backend config args
		args, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should generate gcs backend args, keyed by "prefix" (a folder in the
		// bucket) rather than "key" (a single object path) since that's the argument
		// terraform's gcs backend accepts.
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		foundPrefix := false
		for _, arg := range args {
			if strings.Contains(arg, "prefix=") && strings.Contains(arg, "test/path") {
				foundPrefix = true
				break
			}
		}
		if !foundPrefix {
			t.Errorf("Expected args to contain prefix for test/path, got %v", args)
		}
	})

	t.Run("ReturnsErrorForUnsupportedBackend", func(t *testing.T) {
		t.Parallel()
		// Given a provider with unsupported backend type
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "unsupported"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		// When generating backend config args
		_, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should return an error
		if err == nil {
			t.Error("Expected error for unsupported backend")
		}
		if !strings.Contains(err.Error(), "unsupported backend") {
			t.Errorf("Expected error about unsupported backend, got: %v", err)
		}
	})

	t.Run("ReturnsErrorWhenWindsorScratchPathFails", func(t *testing.T) {
		t.Parallel()
		// Given a provider with GetWindsorScratchPath that fails
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		mockConfig.GetWindsorScratchPathFunc = func() (string, error) {
			return "", fmt.Errorf("scratch path error")
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "local"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		// When generating backend config args
		_, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should return an error
		if err == nil {
			t.Error("Expected error when GetWindsorScratchPath fails")
		}
		if !strings.Contains(err.Error(), "scratch path error") {
			t.Errorf("Expected error about scratch path, got: %v", err)
		}
	})

	t.Run("HandlesProcessBackendConfigError", func(t *testing.T) {
		t.Parallel()
		// Given a provider with YamlMarshal that fails
		mocks := setupMocks(t)
		provider := mocks.Provider
		mockConfig := provider.configHandler.(*config.MockConfigHandler)

		configRoot := "/test/config"
		mockConfig.GetConfigRootFunc = func() (string, error) {
			return configRoot, nil
		}

		mockConfig.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "terraform.backend.type" {
				return "s3"
			}
			if len(defaultValue) > 0 {
				return defaultValue[0]
			}
			return ""
		}

		mockConfig.GetContextFunc = func() string {
			return "default"
		}

		mockConfig.GetFunc = func(key string) any {
			if key == "terraform.backend.s3" {
				return map[string]any{}
			}
			return nil
		}

		provider.Shims.Stat = func(path string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		provider.Shims.YamlMarshal = func(v any) ([]byte, error) {
			return nil, fmt.Errorf("marshal error")
		}

		// When generating backend config args
		_, err := provider.generateBackendConfigArgs("test/path", configRoot)

		// Then it should return an error
		if err == nil {
			t.Error("Expected error when processBackendConfig fails")
		}
		if !strings.Contains(err.Error(), "S3 backend config") {
			t.Errorf("Expected error about S3 backend config, got: %v", err)
		}
	})

	t.Run("RebasesRelativeKubernetesConfigPaths", func(t *testing.T) {
		t.Parallel()
		// Given a kubernetes backend with relative, absolute, and ~ config paths
		mocks := setupRebaseMocks(t, "kubernetes", map[string]any{
			"config_path":  "contexts/home/.kube/config",
			"config_paths": []any{"contexts/manager/.kube/config", "/etc/kube/config", "~/.kube/config"},
			"namespace":    "contexts/not-a-path",
		})

		// When generating backend config args for a named component
		args, err := mocks.Provider.generateBackendConfigArgs("backend", "/test/project/contexts/default")

		// Then each relative path resolves from the component directory
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := []string{
			"-backend-config=config_path=../../../../../contexts/home/.kube/config",
			"-backend-config=config_paths=../../../../../contexts/manager/.kube/config",
			"-backend-config=config_paths=/etc/kube/config",
			"-backend-config=config_paths=~/.kube/config",
			"-backend-config=namespace=contexts/not-a-path",
		}
		for _, w := range want {
			if !slices.Contains(args, w) {
				t.Errorf("Expected args to contain %q, got %v", w, args)
			}
		}
	})

	t.Run("RebasesRelativeS3SharedFiles", func(t *testing.T) {
		t.Parallel()
		// Given an s3 backend with a relative shared config file
		mocks := setupRebaseMocks(t, "s3", map[string]any{
			"bucket":              "state",
			"shared_config_files": []any{"contexts/default/.aws/config"},
		})

		// When generating backend config args for a named component
		args, err := mocks.Provider.generateBackendConfigArgs("backend", "/test/project/contexts/default")

		// Then the shared config file resolves from the component directory
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := "-backend-config=shared_config_files=../../../../../contexts/default/.aws/config"
		if !slices.Contains(args, want) {
			t.Errorf("Expected args to contain %q, got %v", want, args)
		}
	})

	t.Run("KeepsGcsCredentialsUnchanged", func(t *testing.T) {
		t.Parallel()
		// Given a gcs backend with a relative credentials value
		mocks := setupRebaseMocks(t, "gcs", map[string]any{
			"bucket":      "state",
			"credentials": "contexts/default/.gcp/key.json",
		})

		// When generating backend config args
		args, err := mocks.Provider.generateBackendConfigArgs("backend", "/test/project/contexts/default")

		// Then the credentials value passes through unchanged
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := "-backend-config=credentials=contexts/default/.gcp/key.json"
		if !slices.Contains(args, want) {
			t.Errorf("Expected args to contain %q, got %v", want, args)
		}
	})

	t.Run("ReturnsErrorWhenPathRebaseFails", func(t *testing.T) {
		t.Parallel()
		// Given a kubernetes backend with a relative config path and no project root
		mocks := setupRebaseMocks(t, "kubernetes", map[string]any{"config_path": "contexts/home/.kube/config"})
		mocks.Shell.GetProjectRootFunc = func() (string, error) {
			return "", errors.New("no project root")
		}

		// When generating backend config args
		_, err := mocks.Provider.generateBackendConfigArgs("backend", "/test/project/contexts/default")

		// Then it returns the path error
		if err == nil || !strings.Contains(err.Error(), "error resolving backend config path") {
			t.Errorf("Expected backend config path error, got %v", err)
		}
	})

}

func TestTerraformProvider_rebaseBackendPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		componentID string
		value       string
		want        string
	}{
		{"RebasesForNamedComponent", "backend", "contexts/home/.kube/config", "../../../../../contexts/home/.kube/config"},
		{"RebasesForNestedComponentPath", "cluster/talos", "contexts/home/.kube/config", "../../../../../../contexts/home/.kube/config"},
		{"RebasesForLocalComponent", "network", "contexts/home/.kube/config", "../../contexts/home/.kube/config"},
		{"RebasesForUnknownComponent", "other/module", "contexts/home/.kube/config", "../../../contexts/home/.kube/config"},
		{"CleansDotSegments", "backend", "./contexts/../contexts/home/.kube/config", "../../../../../contexts/home/.kube/config"},
		{"KeepsAbsolutePath", "backend", "/etc/kube/config", "/etc/kube/config"},
		{"KeepsHomePath", "backend", "~/.kube/config", "~/.kube/config"},
		{"KeepsEmptyValue", "backend", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Given components with a name, a nested path and a source, and a local path
			mocks := setupRebaseMocks(t, "kubernetes", nil)

			// When rebasing the value for the component
			got, err := mocks.Provider.rebaseBackendPath(tt.componentID, tt.value)

			// Then it returns the path from the component directory
			if err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
			if got != tt.want {
				t.Errorf("Expected %q, got %q", tt.want, got)
			}
		})
	}

	t.Run("ReturnsErrorWhenProjectRootFails", func(t *testing.T) {
		t.Parallel()
		// Given a shell that cannot find the project root
		mocks := setupRebaseMocks(t, "kubernetes", nil)
		mocks.Shell.GetProjectRootFunc = func() (string, error) {
			return "", errors.New("no project root")
		}

		// When rebasing a relative value
		_, err := mocks.Provider.rebaseBackendPath("backend", "contexts/home/.kube/config")

		// Then it returns an error
		if err == nil {
			t.Error("Expected an error")
		}
	})

	t.Run("ReturnsErrorWhenScratchPathFails", func(t *testing.T) {
		t.Parallel()
		// Given a config handler that cannot find the scratch path
		mocks := setupRebaseMocks(t, "kubernetes", nil)
		mocks.ConfigHandler.GetWindsorScratchPathFunc = func() (string, error) {
			return "", errors.New("no scratch path")
		}

		// When rebasing a relative value for a named component
		_, err := mocks.Provider.rebaseBackendPath("backend", "contexts/home/.kube/config")

		// Then it returns an error
		if err == nil {
			t.Error("Expected an error")
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

func Test_processMap(t *testing.T) {
	t.Parallel()
	t.Run("ProcessesStringValues", func(t *testing.T) {
		t.Parallel()
		// Given a config map with string values
		args := []string{}
		addArg := func(key, value string) {
			args = append(args, fmt.Sprintf("%s=%s", key, value))
		}

		configMap := map[string]any{
			"bucket": "my-bucket",
			"region": "us-east-1",
		}

		// When processing the map
		processMap("", configMap, addArg)

		// Then string values should be processed
		if len(args) != 2 {
			t.Errorf("Expected 2 args, got %d", len(args))
		}
		foundBucket := false
		foundRegion := false
		for _, arg := range args {
			if strings.Contains(arg, "bucket=my-bucket") {
				foundBucket = true
			}
			if strings.Contains(arg, "region=us-east-1") {
				foundRegion = true
			}
		}
		if !foundBucket || !foundRegion {
			t.Errorf("Expected bucket and region args, got %v", args)
		}
	})

	t.Run("ProcessesBoolValues", func(t *testing.T) {
		t.Parallel()
		// Given a config map with bool values
		args := []string{}
		addArg := func(key, value string) {
			args = append(args, fmt.Sprintf("%s=%s", key, value))
		}

		configMap := map[string]any{
			"insecure": true,
			"secure":   false,
		}

		// When processing the map
		processMap("", configMap, addArg)

		// Then bool values should be processed
		foundTrue := false
		foundFalse := false
		for _, arg := range args {
			if strings.Contains(arg, "insecure=true") {
				foundTrue = true
			}
			if strings.Contains(arg, "secure=false") {
				foundFalse = true
			}
		}
		if !foundTrue || !foundFalse {
			t.Errorf("Expected bool args, got %v", args)
		}
	})

	t.Run("ProcessesIntValues", func(t *testing.T) {
		t.Parallel()
		// Given a config map with int values
		args := []string{}
		addArg := func(key, value string) {
			args = append(args, fmt.Sprintf("%s=%s", key, value))
		}

		configMap := map[string]any{
			"port":    8080,
			"timeout": uint64(30),
		}

		// When processing the map
		processMap("", configMap, addArg)

		// Then int values should be processed
		foundPort := false
		foundTimeout := false
		for _, arg := range args {
			if strings.Contains(arg, "port=8080") {
				foundPort = true
			}
			if strings.Contains(arg, "timeout=30") {
				foundTimeout = true
			}
		}
		if !foundPort || !foundTimeout {
			t.Errorf("Expected int args, got %v", args)
		}
	})

	t.Run("ProcessesStringArrayValues", func(t *testing.T) {
		t.Parallel()
		// Given a config map with string array values
		args := []string{}
		addArg := func(key, value string) {
			args = append(args, fmt.Sprintf("%s=%s", key, value))
		}

		configMap := map[string]any{
			"allowed_account_ids": []any{"123", "456"},
		}

		// When processing the map
		processMap("", configMap, addArg)

		// Then string array values should be processed
		found123 := false
		found456 := false
		for _, arg := range args {
			if strings.Contains(arg, "allowed_account_ids=123") {
				found123 = true
			}
			if strings.Contains(arg, "allowed_account_ids=456") {
				found456 = true
			}
		}
		if !found123 || !found456 {
			t.Errorf("Expected array args, got %v", args)
		}
	})

	t.Run("ProcessesNestedMaps", func(t *testing.T) {
		t.Parallel()
		// Given a config map with nested maps
		args := []string{}
		addArg := func(key, value string) {
			args = append(args, fmt.Sprintf("%s=%s", key, value))
		}

		configMap := map[string]any{
			"nested": map[string]any{
				"key": "value",
			},
		}

		// When processing the map
		processMap("", configMap, addArg)

		// Then nested maps should be processed with dot notation
		foundNested := false
		for _, arg := range args {
			if strings.Contains(arg, "nested.key=value") {
				foundNested = true
				break
			}
		}
		if !foundNested {
			t.Errorf("Expected nested key, got %v", args)
		}
	})

	t.Run("ProcessesWithPrefix", func(t *testing.T) {
		t.Parallel()
		// Given a config map and a prefix
		args := []string{}
		addArg := func(key, value string) {
			args = append(args, fmt.Sprintf("%s=%s", key, value))
		}

		configMap := map[string]any{
			"key": "value",
		}

		// When processing the map with prefix
		processMap("prefix", configMap, addArg)

		// Then keys should be prefixed
		foundPrefixed := false
		for _, arg := range args {
			if strings.Contains(arg, "prefix.key=value") {
				foundPrefixed = true
				break
			}
		}
		if !foundPrefixed {
			t.Errorf("Expected prefixed key, got %v", args)
		}
	})

	t.Run("IgnoresNonStringArrayItems", func(t *testing.T) {
		t.Parallel()
		// Given a config map with mixed array types
		args := []string{}
		addArg := func(key, value string) {
			args = append(args, fmt.Sprintf("%s=%s", key, value))
		}

		configMap := map[string]any{
			"mixed_array": []any{"string", 123, true},
		}

		// When processing the map
		processMap("", configMap, addArg)

		// Then only string array items should be processed
		foundString := false
		foundNonString := false
		for _, arg := range args {
			if strings.Contains(arg, "mixed_array=string") {
				foundString = true
			}
			if strings.Contains(arg, "mixed_array=123") || strings.Contains(arg, "mixed_array=true") {
				foundNonString = true
			}
		}
		if !foundString {
			t.Errorf("Expected string array item, got %v", args)
		}
		if foundNonString {
			t.Errorf("Expected non-string items to be ignored, got %v", args)
		}
	})
}
