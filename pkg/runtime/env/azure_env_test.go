package env_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/env"
)

// =============================================================================
// Test Setup
// =============================================================================

// setupAzureEnvMocks is setupEnvMocks plus an azure block for test-context. Passing a ConfigHandler
// in overrides skips the block.
func setupAzureEnvMocks(t *testing.T, overrides ...*EnvTestMocks) *EnvTestMocks {
	t.Helper()
	mocks := setupEnvMocks(t, overrides...)

	// An injected ConfigHandler keeps whatever config the test gave it.
	if len(overrides) == 0 || overrides[0] == nil || overrides[0].ConfigHandler == nil {
		os.Setenv("WINDSOR_CONTEXT", "test-context")

		configStr := `
version: v1alpha1
contexts:
  test-context:
    azure:
      subscription_id: "test-subscription"
      tenant_id: "test-tenant"
      environment: "test-environment"
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		mocks.ConfigHandler.SetContext("test-context")
	}

	configRoot, _ := mocks.ConfigHandler.GetConfigRoot()
	azureConfigDir := filepath.Join(configRoot, ".azure")
	mocks.Shims.Stat = func(name string) (os.FileInfo, error) {
		if name == azureConfigDir {
			return nil, nil
		}
		return nil, os.ErrNotExist
	}

	return mocks
}

// =============================================================================
// Test Public Methods
// =============================================================================

// TestAzureEnv_GetEnvVars covers the Azure env vars in project and global mode.
func TestAzureEnv_GetEnvVars(t *testing.T) {
	setup := func(t *testing.T, overrides ...*EnvTestMocks) (*env.AzureEnvPrinter, *EnvTestMocks) {
		t.Helper()
		mocks := setupAzureEnvMocks(t, overrides...)
		printer := env.NewAzureEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)
		return printer, mocks
	}

	t.Run("Success", func(t *testing.T) {
		// Given a printer with Azure configuration
		printer, mocks := setup(t)
		configRoot, err := mocks.ConfigHandler.GetConfigRoot()
		if err != nil {
			t.Fatalf("Failed to get config root: %v", err)
		}

		// When GetEnvVars is called
		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}

		// Then the environment variables should match expected values
		expectedEnvVars := map[string]string{
			"AZURE_CONFIG_DIR":               filepath.ToSlash(filepath.Join(configRoot, ".azure")),
			"AZURE_CORE_LOGIN_EXPERIENCE_V2": "false",
			"ARM_SUBSCRIPTION_ID":            "test-subscription",
			"ARM_TENANT_ID":                  "test-tenant",
			"ARM_ENVIRONMENT":                "test-environment",
		}
		if envVars["AZURE_CORE_LOGIN_EXPERIENCE_V2"] != expectedEnvVars["AZURE_CORE_LOGIN_EXPERIENCE_V2"] {
			t.Errorf("GetEnvVars returned AZURE_CORE_LOGIN_EXPERIENCE_V2=%v, want %v", envVars["AZURE_CORE_LOGIN_EXPERIENCE_V2"], expectedEnvVars["AZURE_CORE_LOGIN_EXPERIENCE_V2"])
		}
		if envVars["ARM_SUBSCRIPTION_ID"] != expectedEnvVars["ARM_SUBSCRIPTION_ID"] {
			t.Errorf("GetEnvVars returned ARM_SUBSCRIPTION_ID=%v, want %v", envVars["ARM_SUBSCRIPTION_ID"], expectedEnvVars["ARM_SUBSCRIPTION_ID"])
		}
		if envVars["ARM_TENANT_ID"] != expectedEnvVars["ARM_TENANT_ID"] {
			t.Errorf("GetEnvVars returned ARM_TENANT_ID=%v, want %v", envVars["ARM_TENANT_ID"], expectedEnvVars["ARM_TENANT_ID"])
		}
		if envVars["ARM_ENVIRONMENT"] != expectedEnvVars["ARM_ENVIRONMENT"] {
			t.Errorf("GetEnvVars returned ARM_ENVIRONMENT=%v, want %v", envVars["ARM_ENVIRONMENT"], expectedEnvVars["ARM_ENVIRONMENT"])
		}
		if !strings.HasSuffix(envVars["AZURE_CONFIG_DIR"], filepath.ToSlash("/.azure")) {
			t.Errorf("GetEnvVars returned AZURE_CONFIG_DIR=%v, want path ending with /.azure", envVars["AZURE_CONFIG_DIR"])
		}
	})

	t.Run("GetConfigRootError", func(t *testing.T) {
		// Given a printer with a config handler that fails to get config root
		// AND an azure block in context config (so the config-root resolution path
		// is exercised — without azure config, GetEnvVars short-circuits before
		// touching the config root).
		subID := "test-subscription"
		mockConfigHandler := &config.MockConfigHandler{}
		mockConfigHandler.GetConfigRootFunc = func() (string, error) {
			return "", fmt.Errorf("error retrieving configuration root directory")
		}
		mockConfigHandler.GetHeaderFunc = func() *cliconfig.Context {
			return &cliconfig.Context{Azure: &cliconfig.Azure{SubscriptionID: &subID}}
		}
		mocks := setupAzureEnvMocks(t, &EnvTestMocks{
			ConfigHandler: mockConfigHandler,
		})
		printer := env.NewAzureEnvPrinter(mocks.Shell, mocks.ConfigHandler)

		// When GetEnvVars is called
		_, err := printer.GetEnvVars()

		// Then an error should be returned
		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error retrieving configuration root directory") {
			t.Errorf("Expected error containing 'error retrieving configuration root directory', got %v", err)
		}
	})

	t.Run("GlobalModeDefersToAmbientAzureConfig", func(t *testing.T) {
		// Given an Azure-platform context running in global mode
		printer, mocks := setup(t)
		mocks.Shell.IsGlobalFunc = func() bool { return true }

		// When GetEnvVars is called
		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then AZURE_CONFIG_DIR and AZURE_CORE_LOGIN_EXPERIENCE_V2 are NOT emitted —
		// the az CLI defers to the operator's ambient ~/.azure config. ARM_* and
		// TF_VAR_kubelogin_mode still flow through: ARM_* describes which Azure
		// account the context targets, and TF_VAR_kubelogin_mode feeds terraform
		// (which runs from global shells too).
		if _, ok := envVars["AZURE_CONFIG_DIR"]; ok {
			t.Errorf("AZURE_CONFIG_DIR should not be set in global mode, got %q", envVars["AZURE_CONFIG_DIR"])
		}
		if _, ok := envVars["AZURE_CORE_LOGIN_EXPERIENCE_V2"]; ok {
			t.Errorf("AZURE_CORE_LOGIN_EXPERIENCE_V2 should not be set in global mode")
		}
		if got := envVars["ARM_SUBSCRIPTION_ID"]; got != "test-subscription" {
			t.Errorf("ARM_SUBSCRIPTION_ID = %q, want %q", got, "test-subscription")
		}
		if got := envVars["ARM_TENANT_ID"]; got != "test-tenant" {
			t.Errorf("ARM_TENANT_ID = %q, want %q", got, "test-tenant")
		}
		if _, ok := envVars["TF_VAR_kubelogin_mode"]; !ok {
			t.Error("TF_VAR_kubelogin_mode should be set in global mode (terraform runs from global shells)")
		}
	})

	t.Run("MissingAzureConfigBlockStillScopesConfigDirInProjectMode", func(t *testing.T) {
		// Given a project-mode context with platform: azure and no azure: block
		baseMocks := setupEnvMocks(t)
		mocks := setupAzureEnvMocks(t, &EnvTestMocks{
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
		printer := env.NewAzureEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		// When GetEnvVars is called
		envVars, err := printer.GetEnvVars()

		// Then AZURE_CONFIG_DIR is scoped to the context anyway, and no ARM_* vars
		// are emitted since the azure: block isn't there to source them.
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		configRoot, _ := mocks.ConfigHandler.GetConfigRoot()
		want := filepath.ToSlash(filepath.Join(configRoot, ".azure"))
		if got := envVars["AZURE_CONFIG_DIR"]; got != want {
			t.Errorf("AZURE_CONFIG_DIR = %q, want %q (must scope to context even without azure: block)", got, want)
		}
		if got := envVars["AZURE_CORE_LOGIN_EXPERIENCE_V2"]; got != "false" {
			t.Errorf("AZURE_CORE_LOGIN_EXPERIENCE_V2 = %q, want %q", got, "false")
		}
		for _, k := range []string{"ARM_SUBSCRIPTION_ID", "ARM_TENANT_ID", "ARM_ENVIRONMENT"} {
			if _, ok := envVars[k]; ok {
				t.Errorf("%s should not be set when the azure: block is absent, got %q", k, envVars[k])
			}
		}
	})
}

// TestAzureEnv_KubeloginMode pins the auto-detect chain so the same blueprint
// resolves to the right kubelogin mode across laptop, OIDC runner, SPN runner,
// and AKS pod without per-context input.
func TestAzureEnv_KubeloginMode(t *testing.T) {
	clearAmbient := func(t *testing.T) {
		t.Helper()
		t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "")
		t.Setenv("AZURE_CLIENT_SECRET", "")
		t.Setenv("AZURE_CLIENT_CERTIFICATE_PATH", "")
		t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "")
		t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "")
	}

	setupPrinter := func(t *testing.T, configStr string) (*env.AzureEnvPrinter, config.ConfigHandler) {
		t.Helper()
		baseMocks := setupEnvMocks(t)
		mocks := setupAzureEnvMocks(t, &EnvTestMocks{
			ConfigHandler: config.NewConfigHandler(baseMocks.Shell),
		})
		// SetContext before LoadConfigString — the loader slices on the current context name.
		mocks.ConfigHandler.SetContext("test-context")
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewAzureEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		mocks.Shims.Getenv = func(key string) string {
			switch key {
			case "AZURE_FEDERATED_TOKEN_FILE", "AZURE_CLIENT_SECRET", "AZURE_CLIENT_CERTIFICATE_PATH",
				"ACTIONS_ID_TOKEN_REQUEST_TOKEN", "ACTIONS_ID_TOKEN_REQUEST_URL":
				return os.Getenv(key)
			}
			return ""
		}
		printer.SetShims(mocks.Shims)
		return printer, mocks.ConfigHandler
	}

	t.Run("DefaultsToAzureCliWhenNoSignals", func(t *testing.T) {
		// Given an azure context with no SPN/WI/MI env signal — the laptop developer case
		clearAmbient(t)
		printer, _ := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context:
    azure:
      tenant_id: 11111111-2222-3333-4444-555555555555
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		// Then TF_VAR_kubelogin_mode = azurecli (kubelogin reuses the active `az` session)
		if got := envVars["TF_VAR_kubelogin_mode"]; got != "azurecli" {
			t.Errorf("TF_VAR_kubelogin_mode = %q, want %q (default for laptop dev)", got, "azurecli")
		}
	})

	t.Run("DetectsWorkloadIdentityFromFederatedTokenFile", func(t *testing.T) {
		// Given a runner with AKS Workload Identity / OIDC env injected
		t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "/var/run/secrets/azure/tokens/azure-identity-token")
		t.Setenv("AZURE_CLIENT_SECRET", "")
		t.Setenv("AZURE_CLIENT_CERTIFICATE_PATH", "")
		printer, _ := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context:
    azure:
      tenant_id: 11111111-2222-3333-4444-555555555555
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		// Then TF_VAR_kubelogin_mode = workloadidentity (matches azurerm provider's own choice)
		if got := envVars["TF_VAR_kubelogin_mode"]; got != "workloadidentity" {
			t.Errorf("TF_VAR_kubelogin_mode = %q, want %q under AZURE_FEDERATED_TOKEN_FILE", got, "workloadidentity")
		}
	})

	t.Run("DetectsWorkloadIdentityFromGitHubActionsOIDC", func(t *testing.T) {
		// Given a hosted GitHub Actions runner with id-token: write — kubelogin
		// fetches the federated token from the Actions endpoint, so no
		// AZURE_FEDERATED_TOKEN_FILE exists.
		clearAmbient(t)
		t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "actions-oidc-bearer")
		t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "https://pipelines.actions.githubusercontent.com/...")
		printer, _ := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context:
    azure:
      tenant_id: 11111111-2222-3333-4444-555555555555
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		// Then TF_VAR_kubelogin_mode = workloadidentity (kubelogin pulls the token from Actions)
		if got := envVars["TF_VAR_kubelogin_mode"]; got != "workloadidentity" {
			t.Errorf("TF_VAR_kubelogin_mode = %q, want %q under GitHub Actions OIDC", got, "workloadidentity")
		}
	})

	t.Run("IgnoresPartialGitHubActionsOIDC", func(t *testing.T) {
		// Given only one half of the Actions OIDC pair — kubelogin can't fetch a
		// token from the endpoint, so neither direction is a workload-identity
		// runner. Both single-var cases must fall through to azurecli; this also
		// guards the && in resolveKubeloginMode against a regression to ||.
		partial := []struct {
			name  string
			key   string
			value string
		}{
			{"TokenWithoutUrl", "ACTIONS_ID_TOKEN_REQUEST_TOKEN", "actions-oidc-bearer"},
			{"UrlWithoutToken", "ACTIONS_ID_TOKEN_REQUEST_URL", "https://pipelines.actions.githubusercontent.com/..."},
		}
		for _, tc := range partial {
			t.Run(tc.name, func(t *testing.T) {
				clearAmbient(t)
				t.Setenv(tc.key, tc.value)
				printer, _ := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context:
    azure:
      tenant_id: 11111111-2222-3333-4444-555555555555
`)

				envVars, err := printer.GetEnvVars()
				if err != nil {
					t.Fatalf("GetEnvVars: %v", err)
				}

				if got := envVars["TF_VAR_kubelogin_mode"]; got != "azurecli" {
					t.Errorf("TF_VAR_kubelogin_mode = %q, want %q when only %s is set", got, "azurecli", tc.key)
				}
			})
		}
	})

	t.Run("DetectsSpnFromClientSecret", func(t *testing.T) {
		// Given a CI runner with SPN secret env
		clearAmbient(t)
		t.Setenv("AZURE_CLIENT_SECRET", "spn-secret-value")
		printer, _ := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context:
    azure:
      tenant_id: 11111111-2222-3333-4444-555555555555
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		if got := envVars["TF_VAR_kubelogin_mode"]; got != "spn" {
			t.Errorf("TF_VAR_kubelogin_mode = %q, want %q under AZURE_CLIENT_SECRET", got, "spn")
		}
	})

	t.Run("DetectsSpnFromCertificatePath", func(t *testing.T) {
		// Given a runner with SPN cert auth — same kubelogin mode as secret-based SPN
		clearAmbient(t)
		t.Setenv("AZURE_CLIENT_CERTIFICATE_PATH", "/secrets/spn.pem")
		printer, _ := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context:
    azure:
      tenant_id: 11111111-2222-3333-4444-555555555555
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		if got := envVars["TF_VAR_kubelogin_mode"]; got != "spn" {
			t.Errorf("TF_VAR_kubelogin_mode = %q, want %q under AZURE_CLIENT_CERTIFICATE_PATH", got, "spn")
		}
	})

	t.Run("OperatorOverrideWinsOverAutoDetect", func(t *testing.T) {
		// Given azure.kubelogin_mode=msi in values.yaml on a laptop with no env signals
		// — the only path that handles managed-identity, which has no env to detect.
		clearAmbient(t)
		printer, _ := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context:
    azure:
      tenant_id: 11111111-2222-3333-4444-555555555555
      kubelogin_mode: msi
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		// Then the override wins (auto-detect would have returned azurecli)
		if got := envVars["TF_VAR_kubelogin_mode"]; got != "msi" {
			t.Errorf("TF_VAR_kubelogin_mode = %q, want %q (operator override)", got, "msi")
		}
	})

	t.Run("OperatorOverrideWinsEvenWithSpnEnvSet", func(t *testing.T) {
		// Given SPN env set (auto-detect would pick spn) and operator-pinned override
		t.Setenv("AZURE_CLIENT_SECRET", "spn-secret-value")
		printer, _ := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context:
    azure:
      tenant_id: 11111111-2222-3333-4444-555555555555
      kubelogin_mode: workloadidentity
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		if got := envVars["TF_VAR_kubelogin_mode"]; got != "workloadidentity" {
			t.Errorf("TF_VAR_kubelogin_mode = %q, want %q (operator override beats env auto-detect)", got, "workloadidentity")
		}
	})

	t.Run("EmptyOverrideFallsThroughToAutoDetect", func(t *testing.T) {
		// Given azure.kubelogin_mode is set but empty — fall through to auto-detect
		clearAmbient(t)
		printer, _ := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context:
    azure:
      tenant_id: 11111111-2222-3333-4444-555555555555
      kubelogin_mode: ""
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		if got := envVars["TF_VAR_kubelogin_mode"]; got != "azurecli" {
			t.Errorf("TF_VAR_kubelogin_mode = %q, want %q (empty override → auto-detect)", got, "azurecli")
		}
	})

	t.Run("ExportedWhenAzureBlockIsAbsent", func(t *testing.T) {
		// Given platform: azure with no azure: block — TF_VAR_kubelogin_mode must still export
		clearAmbient(t)
		printer, _ := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context: {}
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		if got := envVars["TF_VAR_kubelogin_mode"]; got != "azurecli" {
			t.Errorf("TF_VAR_kubelogin_mode = %q, want %q (must be set even with no azure: block)", got, "azurecli")
		}
	})
}

// TestAzureEnv_Region pins how azure.region flows into TF_VAR_region, the
// variable consumed by core's azure-aks / azure-vnet terraform modules.
// Mirrors the aws.region → AWS_REGION surface so config keys stay symmetric.
func TestAzureEnv_Region(t *testing.T) {
	setupPrinter := func(t *testing.T, configStr string) *env.AzureEnvPrinter {
		t.Helper()
		baseMocks := setupEnvMocks(t)
		mocks := setupAzureEnvMocks(t, &EnvTestMocks{
			ConfigHandler: config.NewConfigHandler(baseMocks.Shell),
		})
		mocks.ConfigHandler.SetContext("test-context")
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		printer := env.NewAzureEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)
		return printer
	}

	t.Run("EmittedWhenAzureRegionSet", func(t *testing.T) {
		// Given azure.region=eastus2 in values.yaml
		printer := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context:
    azure:
      region: eastus2
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		// Then TF_VAR_region carries the value verbatim
		if got := envVars["TF_VAR_region"]; got != "eastus2" {
			t.Errorf("TF_VAR_region = %q, want %q", got, "eastus2")
		}
	})

	t.Run("OmittedWhenAzureRegionUnset", func(t *testing.T) {
		// Given an azure block with no region key
		printer := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context:
    azure:
      tenant_id: 11111111-2222-3333-4444-555555555555
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		// Then TF_VAR_region is not emitted at all — consuming modules fall back to
		// their own var defaults rather than receiving an empty string
		if got, ok := envVars["TF_VAR_region"]; ok {
			t.Errorf("TF_VAR_region should be absent when azure.region unset, got %q", got)
		}
	})

	t.Run("OmittedWhenAzureBlockAbsent", func(t *testing.T) {
		// Given a context with no azure block at all
		printer := setupPrinter(t, `
version: v1alpha1
contexts:
  test-context: {}
`)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		if got, ok := envVars["TF_VAR_region"]; ok {
			t.Errorf("TF_VAR_region should be absent when azure: block missing, got %q", got)
		}
	})

	t.Run("EmittedInGlobalMode", func(t *testing.T) {
		// Given azure.region=westeurope and global mode — TF_VAR_region must still
		// flow through because terraform runs from global shells too
		baseMocks := setupEnvMocks(t)
		mocks := setupAzureEnvMocks(t, &EnvTestMocks{
			ConfigHandler: config.NewConfigHandler(baseMocks.Shell),
		})
		mocks.ConfigHandler.SetContext("test-context")
		if err := mocks.ConfigHandler.LoadConfigString(`
version: v1alpha1
contexts:
  test-context:
    azure:
      region: westeurope
`); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		mocks.Shell.IsGlobalFunc = func() bool { return true }
		printer := env.NewAzureEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		printer.SetShims(mocks.Shims)

		envVars, err := printer.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars: %v", err)
		}

		if got := envVars["TF_VAR_region"]; got != "westeurope" {
			t.Errorf("TF_VAR_region = %q, want %q (global mode must still emit)", got, "westeurope")
		}
	})
}
