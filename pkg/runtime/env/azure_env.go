// Azure environment for the context. In project mode the az CLI keeps its state under the context's
// .azure directory, so logins don't leak between contexts.

package env

import (
	"path/filepath"

	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/debug"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Types
// =============================================================================

// AzureEnvPrinter prints the Azure environment variables of the context.
type AzureEnvPrinter struct {
	BaseEnvPrinter
}

// =============================================================================
// Constructor
// =============================================================================

// NewAzureEnvPrinter returns an AzureEnvPrinter. It panics if shell or configHandler is nil.
func NewAzureEnvPrinter(shell shell.Shell, configHandler config.ConfigHandler) *AzureEnvPrinter {
	if shell == nil {
		panic("shell is required")
	}
	if configHandler == nil {
		panic("config handler is required")
	}

	return &AzureEnvPrinter{
		BaseEnvPrinter: *NewBaseEnvPrinter(shell, configHandler),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// GetEnvVars returns the Azure env vars and marks them managed. AZURE_CONFIG_DIR is project mode
// only. The ARM_* vars and TF_VAR_region are set only when the azure block has them, but
// TF_VAR_kubelogin_mode is always set.
func (e *AzureEnvPrinter) GetEnvVars() (map[string]string, error) {
	envVars := make(map[string]string)
	global := e.shell.IsGlobal()

	if !global {
		configRoot, err := e.configHandler.GetConfigRoot()
		if err != nil {
			return nil, werror.Wrap(err, "error retrieving configuration root directory")
		}
		azureConfigDir := filepath.Join(configRoot, ".azure")
		envVars["AZURE_CONFIG_DIR"] = filepath.ToSlash(azureConfigDir)
		envVars["AZURE_CORE_LOGIN_EXPERIENCE_V2"] = "false"
	}

	config := e.configHandler.GetHeader()
	if config != nil && config.Azure != nil {
		if config.Azure.SubscriptionID != nil {
			envVars["ARM_SUBSCRIPTION_ID"] = *config.Azure.SubscriptionID
		}
		if config.Azure.TenantID != nil {
			envVars["ARM_TENANT_ID"] = *config.Azure.TenantID
		}
		if config.Azure.Environment != nil {
			envVars["ARM_ENVIRONMENT"] = *config.Azure.Environment
		}
		if config.Azure.Region != nil {
			envVars["TF_VAR_region"] = *config.Azure.Region
		}
	}

	envVars["TF_VAR_kubelogin_mode"] = e.resolveKubeloginMode(config)
	debug.Log("azure env: resolved TF_VAR_kubelogin_mode=%q", envVars["TF_VAR_kubelogin_mode"])

	for key := range envVars {
		e.SetManagedEnv(key)
	}

	return envVars, nil
}

// resolveKubeloginMode returns azure.kubelogin_mode if set, else workloadidentity for a federated
// token file or GitHub OIDC, spn for a client secret or certificate, and azurecli otherwise.
// Managed identity can't be detected from the env, so it needs the setting.
func (e *AzureEnvPrinter) resolveKubeloginMode(config *cliconfig.Context) string {
	if config != nil && config.Azure != nil && config.Azure.KubeloginMode != nil {
		if v := *config.Azure.KubeloginMode; v != "" {
			return v
		}
	}
	if e.shims.Getenv("AZURE_FEDERATED_TOKEN_FILE") != "" {
		return "workloadidentity"
	}
	if e.shims.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN") != "" &&
		e.shims.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL") != "" {
		return "workloadidentity"
	}
	if e.shims.Getenv("AZURE_CLIENT_SECRET") != "" || e.shims.Getenv("AZURE_CLIENT_CERTIFICATE_PATH") != "" {
		return "spn"
	}
	return "azurecli"
}
