package env_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/env"
)

// =============================================================================
// Test Setup
// =============================================================================

// setupGcpEnvMocks is setupEnvMocks plus a gcp block for test-context. Passing a ConfigHandler
// in overrides skips the block.
func setupGcpEnvMocks(t *testing.T, overrides ...*EnvTestMocks) *EnvTestMocks {
	t.Helper()

	mocks := setupEnvMocks(t, overrides...)

	if _, ok := mocks.ConfigHandler.(*config.MockConfigHandler); !ok {
		mocks.ConfigHandler = config.NewMockConfigHandler()
	}

	mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)

	mockConfigHandler.GetConfigRootFunc = func() (string, error) {
		return "/mock/config/root", nil
	}

	loadedConfigs := make(map[string]*cliconfig.Context)
	currentContext := "test-context"

	mockConfigHandler.GetContextFunc = func() string {
		return currentContext
	}

	mockConfigHandler.SetContextFunc = func(context string) error {
		currentContext = context
		return nil
	}

	mockConfigHandler.LoadConfigStringFunc = func(content string) error {
		var cfg struct {
			Contexts map[string]*cliconfig.Context `yaml:"contexts"`
		}
		if err := yaml.Unmarshal([]byte(content), &cfg); err != nil {
			return err
		}
		for name, ctx := range cfg.Contexts {
			if ctx != nil {
				ctxCopy := *ctx
				loadedConfigs[name] = &ctxCopy
			} else {
				loadedConfigs[name] = &cliconfig.Context{}
			}
		}
		return nil
	}

	mockConfigHandler.GetHeaderFunc = func() *cliconfig.Context {
		if ctx, ok := loadedConfigs[currentContext]; ok {
			return ctx
		}
		return &cliconfig.Context{}
	}

	if len(overrides) == 0 || overrides[0] == nil || overrides[0].ConfigHandler == nil {
		defaultConfigStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
      project_id: "test-project"
      quota_project: "billing-project"
`

		if err := mocks.ConfigHandler.LoadConfigString(defaultConfigStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
	}

	if err := mocks.ConfigHandler.SetContext("test-context"); err != nil {
		t.Fatalf("Failed to set context: %v", err)
	}

	mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
		return nil, os.ErrNotExist
	}

	mocks.Shims.MkdirAll = func(path string, perm os.FileMode) error {
		return nil
	}

	return mocks
}

// =============================================================================
// Test Public Methods
// =============================================================================

// TestGcpEnv_GetEnvVars covers the GCP env vars, mostly how GOOGLE_APPLICATION_CREDENTIALS is
// chosen.
func TestGcpEnv_GetEnvVars(t *testing.T) {
	setup := func(t *testing.T, overrides ...*EnvTestMocks) (*env.GcpEnvPrinter, *EnvTestMocks) {
		t.Helper()
		mocks := setupGcpEnvMocks(t, overrides...)
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)
		return printer, mocks
	}

	t.Run("SuccessWithAllConfig", func(t *testing.T) {
		printer, mocks := setup(t)
		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			return "", false
		}
		configRoot, err := mocks.ConfigHandler.GetConfigRoot()
		if err != nil {
			t.Fatalf("Failed to get config root: %v", err)
		}

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		expectedGcloudConfigDir := filepath.ToSlash(filepath.Join(configRoot, ".gcp", "gcloud"))
		if envVars["CLOUDSDK_CONFIG"] != expectedGcloudConfigDir {
			t.Errorf("GetEnvVars returned CLOUDSDK_CONFIG=%v, want %v", envVars["CLOUDSDK_CONFIG"], expectedGcloudConfigDir)
		}

		if envVars["GOOGLE_CLOUD_PROJECT"] != "test-project" {
			t.Errorf("GetEnvVars returned GOOGLE_CLOUD_PROJECT=%v, want test-project", envVars["GOOGLE_CLOUD_PROJECT"])
		}

		if envVars["GCLOUD_PROJECT"] != "test-project" {
			t.Errorf("GetEnvVars returned GCLOUD_PROJECT=%v, want test-project", envVars["GCLOUD_PROJECT"])
		}

		if envVars["GOOGLE_CLOUD_QUOTA_PROJECT"] != "billing-project" {
			t.Errorf("GetEnvVars returned GOOGLE_CLOUD_QUOTA_PROJECT=%v, want billing-project", envVars["GOOGLE_CLOUD_QUOTA_PROJECT"])
		}

		// The default service-account file does not exist, so GOOGLE_APPLICATION_CREDENTIALS
		// is omitted.
		if _, ok := envVars["GOOGLE_APPLICATION_CREDENTIALS"]; ok {
			t.Errorf("Expected no GOOGLE_APPLICATION_CREDENTIALS when the default file doesn't exist, got %v", envVars["GOOGLE_APPLICATION_CREDENTIALS"])
		}
	})

	t.Run("SuccessWithMinimalConfig", func(t *testing.T) {
		mocks := setupGcpEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			return "", false
		}

		configRoot, err := mocks.ConfigHandler.GetConfigRoot()
		if err != nil {
			t.Fatalf("Failed to get config root: %v", err)
		}

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		expectedGcloudConfigDir := filepath.ToSlash(filepath.Join(configRoot, ".gcp", "gcloud"))
		if envVars["CLOUDSDK_CONFIG"] != expectedGcloudConfigDir {
			t.Errorf("GetEnvVars returned CLOUDSDK_CONFIG=%v, want %v", envVars["CLOUDSDK_CONFIG"], expectedGcloudConfigDir)
		}

		// The default service-account file does not exist, so GOOGLE_APPLICATION_CREDENTIALS
		// is omitted.
		if _, ok := envVars["GOOGLE_APPLICATION_CREDENTIALS"]; ok {
			t.Errorf("Expected no GOOGLE_APPLICATION_CREDENTIALS when the default file doesn't exist, got %v", envVars["GOOGLE_APPLICATION_CREDENTIALS"])
		}

		if len(envVars) != 1 {
			t.Errorf("Expected 1 environment variable, got %d: %v", len(envVars), envVars)
		}
	})

	t.Run("CreatesDirectoryAutomatically", func(t *testing.T) {
		printer, mocks := setup(t)

		mkdirAllCalled := false
		mkdirAllPath := ""
		mocks.Shims.MkdirAll = func(path string, perm os.FileMode) error {
			mkdirAllCalled = true
			mkdirAllPath = path
			return nil
		}

		configRoot, err := mocks.ConfigHandler.GetConfigRoot()
		if err != nil {
			t.Fatalf("Failed to get config root: %v", err)
		}

		_, err = printer.GetEnvVars()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		if !mkdirAllCalled {
			t.Error("MkdirAll was not called")
		}

		expectedPath := filepath.Join(configRoot, ".gcp", "gcloud")
		if mkdirAllPath != expectedPath {
			t.Errorf("MkdirAll called with path=%v, want %v", mkdirAllPath, expectedPath)
		}
	})

	t.Run("GetConfigRootError", func(t *testing.T) {
		mocks := setupGcpEnvMocks(t)
		mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetConfigRootFunc = func() (string, error) {
			return "", fmt.Errorf("error retrieving configuration root directory")
		}
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		_, err := printer.GetEnvVars()

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error retrieving configuration root directory") {
			t.Errorf("Expected error containing 'error retrieving configuration root directory', got %v", err)
		}
	})

	t.Run("MkdirAllError", func(t *testing.T) {
		printer, mocks := setup(t)

		mocks.Shims.MkdirAll = func(path string, perm os.FileMode) error {
			return fmt.Errorf("mock mkdirAll error")
		}

		_, err := printer.GetEnvVars()

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error creating GCP config directory") {
			t.Errorf("Expected error containing 'error creating GCP config directory', got %v", err)
		}
	})

	t.Run("GlobalModeDefersToAmbientGcloudConfig", func(t *testing.T) {
		// Given a GCP context running in global mode
		printer, mocks := setup(t)
		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			return "", false
		}
		mocks.Shell.IsGlobalFunc = func() bool { return true }

		mkdirCalled := false
		mocks.Shims.MkdirAll = func(path string, perm os.FileMode) error {
			mkdirCalled = true
			return nil
		}

		// When GetEnvVars is called
		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then CLOUDSDK_CONFIG and GOOGLE_APPLICATION_CREDENTIALS (the defaulted
		// context-scoped service-account path) are NOT emitted, and no context-
		// scoped gcloud directory is created. Project identifiers still flow.
		if mkdirCalled {
			t.Error("MkdirAll should not be called in global mode (no context-scoped dir to create)")
		}
		if _, ok := envVars["CLOUDSDK_CONFIG"]; ok {
			t.Errorf("CLOUDSDK_CONFIG should not be set in global mode, got %q", envVars["CLOUDSDK_CONFIG"])
		}
		if _, ok := envVars["GOOGLE_APPLICATION_CREDENTIALS"]; ok {
			t.Errorf("GOOGLE_APPLICATION_CREDENTIALS should not be set in global mode without explicit credentials_path, got %q", envVars["GOOGLE_APPLICATION_CREDENTIALS"])
		}
		if got := envVars["GOOGLE_CLOUD_PROJECT"]; got != "test-project" {
			t.Errorf("GOOGLE_CLOUD_PROJECT = %q, want %q", got, "test-project")
		}
		if got := envVars["GOOGLE_CLOUD_QUOTA_PROJECT"]; got != "billing-project" {
			t.Errorf("GOOGLE_CLOUD_QUOTA_PROJECT = %q, want %q", got, "billing-project")
		}
	})

	t.Run("GlobalModeHonorsExplicitCredentialsPath", func(t *testing.T) {
		// Given a GCP context with an explicit credentials_path, running in global mode
		mocks := setupGcpEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
      project_id: "test-project"
      credentials_path: "/explicit/sa.json"
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		mocks.Shell.IsGlobalFunc = func() bool { return true }
		mocks.Shims.LookupEnv = func(key string) (string, bool) { return "", false }
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		// When GetEnvVars is called
		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then GOOGLE_APPLICATION_CREDENTIALS reflects the explicit path — the user
		// asked for that file specifically, so global mode honors it.
		if got := envVars["GOOGLE_APPLICATION_CREDENTIALS"]; got != "/explicit/sa.json" {
			t.Errorf("GOOGLE_APPLICATION_CREDENTIALS = %q, want %q", got, "/explicit/sa.json")
		}
		if _, ok := envVars["CLOUDSDK_CONFIG"]; ok {
			t.Error("CLOUDSDK_CONFIG should still be unset in global mode even with explicit credentials_path")
		}
	})

	t.Run("EmitsBaseVarsEvenWithoutGcpBlock", func(t *testing.T) {
		// Given a context with no gcp: block at all
		baseMocks := setupEnvMocks(t)
		mocks := setupGcpEnvMocks(t, &EnvTestMocks{
			ConfigHandler: config.NewConfigHandler(baseMocks.Shell),
		})
		configStr := `
version: v1alpha1
contexts:
  test-context: {}
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		mocks.ConfigHandler.SetContext("test-context")
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)
		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			return "", false
		}

		// When GetEnvVars is called
		envVars, err := printer.GetEnvVars()

		// Then CLOUDSDK_CONFIG is still emitted. GOOGLE_APPLICATION_CREDENTIALS and the
		// project/quota vars are omitted.
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		configRoot, err := mocks.ConfigHandler.GetConfigRoot()
		if err != nil {
			t.Fatalf("Failed to get config root: %v", err)
		}
		expectedGcloudConfigDir := filepath.ToSlash(filepath.Join(configRoot, ".gcp", "gcloud"))
		if envVars["CLOUDSDK_CONFIG"] != expectedGcloudConfigDir {
			t.Errorf("GetEnvVars returned CLOUDSDK_CONFIG=%v, want %v", envVars["CLOUDSDK_CONFIG"], expectedGcloudConfigDir)
		}
		if _, ok := envVars["GOOGLE_APPLICATION_CREDENTIALS"]; ok {
			t.Errorf("Expected no GOOGLE_APPLICATION_CREDENTIALS when the default file doesn't exist, got %v", envVars["GOOGLE_APPLICATION_CREDENTIALS"])
		}
		if _, ok := envVars["GOOGLE_CLOUD_PROJECT"]; ok {
			t.Errorf("Expected no GOOGLE_CLOUD_PROJECT without a gcp: block, got %v", envVars["GOOGLE_CLOUD_PROJECT"])
		}
	})

	t.Run("CredentialsPathSet", func(t *testing.T) {
		mocks := setupGcpEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
      credentials_path: "/path/to/credentials.json"
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			return "", false
		}

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		if envVars["GOOGLE_APPLICATION_CREDENTIALS"] != "/path/to/credentials.json" {
			t.Errorf("GetEnvVars returned GOOGLE_APPLICATION_CREDENTIALS=%v, want /path/to/credentials.json", envVars["GOOGLE_APPLICATION_CREDENTIALS"])
		}
	})

	t.Run("ServiceAccountFileExists", func(t *testing.T) {
		mocks := setupGcpEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		configRoot, err := mocks.ConfigHandler.GetConfigRoot()
		if err != nil {
			t.Fatalf("Failed to get config root: %v", err)
		}

		serviceAccountPath := filepath.Join(configRoot, ".gcp", "service-accounts", "default.json")
		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			return "", false
		}
		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			if name == serviceAccountPath {
				return nil, nil
			}
			return nil, os.ErrNotExist
		}

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		// GOOGLE_APPLICATION_CREDENTIALS is set because the default service-account file
		// actually exists at that path.
		expectedPath := filepath.ToSlash(serviceAccountPath)
		if envVars["GOOGLE_APPLICATION_CREDENTIALS"] != expectedPath {
			t.Errorf("GetEnvVars returned GOOGLE_APPLICATION_CREDENTIALS=%v, want %v", envVars["GOOGLE_APPLICATION_CREDENTIALS"], expectedPath)
		}
	})

	t.Run("UsesApplicationDefaultCredentialsFileWhenItExists", func(t *testing.T) {
		// Given ADC login with no credentials_path and no service-account file
		mocks := setupGcpEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
      project_id: "my-project"
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		configRoot, err := mocks.ConfigHandler.GetConfigRoot()
		if err != nil {
			t.Fatalf("Failed to get config root: %v", err)
		}
		adcPath := filepath.Join(configRoot, ".gcp", "gcloud", "application_default_credentials.json")
		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			return "", false
		}
		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			if name == adcPath {
				return nil, nil
			}
			return nil, os.ErrNotExist
		}

		// When GetEnvVars is called
		envVars, err := printer.GetEnvVars()

		// Then GOOGLE_APPLICATION_CREDENTIALS points at the context-scoped ADC file.
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		expectedPath := filepath.ToSlash(adcPath)
		if envVars["GOOGLE_APPLICATION_CREDENTIALS"] != expectedPath {
			t.Errorf("GetEnvVars returned GOOGLE_APPLICATION_CREDENTIALS=%v, want %v", envVars["GOOGLE_APPLICATION_CREDENTIALS"], expectedPath)
		}
	})

	t.Run("OmitsCredentialsWhenNoCredentialsFileExistsAnywhere", func(t *testing.T) {
		// Given no credentials_path, no service-account file, and no ADC login
		mocks := setupGcpEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
      project_id: "my-project"
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)
		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			return "", false
		}

		// When GetEnvVars is called
		envVars, err := printer.GetEnvVars()

		// Then GOOGLE_APPLICATION_CREDENTIALS is omitted, so it doesn't point at a missing file.
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if _, ok := envVars["GOOGLE_APPLICATION_CREDENTIALS"]; ok {
			t.Errorf("Expected no GOOGLE_APPLICATION_CREDENTIALS with no credentials file anywhere, got %v", envVars["GOOGLE_APPLICATION_CREDENTIALS"])
		}
		if _, ok := envVars["CLOUDSDK_CONFIG"]; !ok {
			t.Error("Expected CLOUDSDK_CONFIG to still be set")
		}
	})

	t.Run("GOOGLE_APPLICATION_CREDENTIALSAlreadySet", func(t *testing.T) {
		mocks := setupGcpEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
      credentials_path: "/path/to/credentials.json"
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			if key == "GOOGLE_APPLICATION_CREDENTIALS" {
				return "/existing/credentials.json", true
			}
			return "", false
		}

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		if _, exists := envVars["GOOGLE_APPLICATION_CREDENTIALS"]; exists {
			t.Error("GOOGLE_APPLICATION_CREDENTIALS should not be set when already in environment")
		}
	})

	t.Run("RecomputesWhenWindsorManagedValueIsStale", func(t *testing.T) {
		// Given a shell where Windsor previously set GOOGLE_APPLICATION_CREDENTIALS
		// (tracked in WINDSOR_MANAGED_ENV) to a service-account file that was since removed,
		// and the operator has since logged in with ADC instead
		mocks := setupGcpEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		configRoot, err := mocks.ConfigHandler.GetConfigRoot()
		if err != nil {
			t.Fatalf("Failed to get config root: %v", err)
		}
		adcPath := filepath.Join(configRoot, ".gcp", "gcloud", "application_default_credentials.json")

		mocks.Shims.Getenv = func(key string) string {
			if key == "WINDSOR_MANAGED_ENV" {
				return "GOOGLE_APPLICATION_CREDENTIALS,CLOUDSDK_CONFIG"
			}
			return ""
		}
		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			if key == "GOOGLE_APPLICATION_CREDENTIALS" {
				return "/removed/service-account.json", true
			}
			return "", false
		}
		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			if name == adcPath {
				return nil, nil
			}
			return nil, os.ErrNotExist
		}

		// When GetEnvVars runs
		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		// Then it recomputes to the ADC file rather than keeping the stale path
		expectedPath := filepath.ToSlash(adcPath)
		if got := envVars["GOOGLE_APPLICATION_CREDENTIALS"]; got != expectedPath {
			t.Errorf("GetEnvVars returned GOOGLE_APPLICATION_CREDENTIALS=%v, want %v", got, expectedPath)
		}
	})

	t.Run("OmitsCredentialsWhenWindsorManagedFileIsGone", func(t *testing.T) {
		// Given a shell where Windsor previously set GOOGLE_APPLICATION_CREDENTIALS
		// and neither the service-account file nor an ADC file exists any more
		mocks := setupGcpEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		mocks.Shims.Getenv = func(key string) string {
			if key == "WINDSOR_MANAGED_ENV" {
				return "GOOGLE_APPLICATION_CREDENTIALS"
			}
			return ""
		}
		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			if key == "GOOGLE_APPLICATION_CREDENTIALS" {
				return "/removed/service-account.json", true
			}
			return "", false
		}
		mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}

		// When GetEnvVars runs
		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		// Then it omits the key rather than reporting the now-missing stale path, so the
		// caller (WindsorEnvPrinter) unsets it in the shell.
		if _, exists := envVars["GOOGLE_APPLICATION_CREDENTIALS"]; exists {
			t.Errorf("Expected no GOOGLE_APPLICATION_CREDENTIALS when the managed file no longer exists, got %v", envVars["GOOGLE_APPLICATION_CREDENTIALS"])
		}
	})

	t.Run("SetsManagedEnvWhenCredentialsAreComputed", func(t *testing.T) {
		// Given a fresh shell with no prior GOOGLE_APPLICATION_CREDENTIALS
		mocks := setupGcpEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
      credentials_path: "/path/to/credentials.json"
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			return "", false
		}

		// When GetEnvVars runs
		if _, err := printer.GetEnvVars(); err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		// Then GOOGLE_APPLICATION_CREDENTIALS is tracked as managed, so a later run can
		// tell Windsor's own value apart from an operator-supplied one.
		managed := printer.GetManagedEnv()
		found := false
		for _, k := range managed {
			if k == "GOOGLE_APPLICATION_CREDENTIALS" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Expected GOOGLE_APPLICATION_CREDENTIALS to be tracked in managed env, got %v", managed)
		}
	})

	t.Run("OnlyProjectIDSet", func(t *testing.T) {
		mocks := setupGcpEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    gcp:
      enabled: true
      project_id: "my-project"
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewGcpEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		mocks.Shims.LookupEnv = func(key string) (string, bool) {
			return "", false
		}

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		if envVars["GOOGLE_CLOUD_PROJECT"] != "my-project" {
			t.Errorf("GetEnvVars returned GOOGLE_CLOUD_PROJECT=%v, want my-project", envVars["GOOGLE_CLOUD_PROJECT"])
		}

		if envVars["GCLOUD_PROJECT"] != "my-project" {
			t.Errorf("GetEnvVars returned GCLOUD_PROJECT=%v, want my-project", envVars["GCLOUD_PROJECT"])
		}

		if _, ok := envVars["GOOGLE_APPLICATION_CREDENTIALS"]; ok {
			t.Errorf("Expected no GOOGLE_APPLICATION_CREDENTIALS when the default file doesn't exist, got %v", envVars["GOOGLE_APPLICATION_CREDENTIALS"])
		}
	})
}
