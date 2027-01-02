// Azure preflight for BaseToolsManager: az CLI version, an ARM credential probe and the login hint.
// In project mode the probe uses the context's .azure/ dir. Ambient SDK credentials change that: az
// isn't required, and if it is installed it runs with the inherited env.

package tools

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
)

// =============================================================================
// Private Methods
// =============================================================================

// azureEnabled reports whether the context uses Azure: platform is "azure" or there's an azure block.
func (t *BaseToolsManager) azureEnabled() bool {
	platform := t.configHandler.GetString("platform")
	if platform == "azure" {
		return true
	}
	cfg := t.configHandler.GetHeader()
	return cfg != nil && cfg.Azure != nil
}

// checkAzureAuth lists tenants with `az rest`, a real ARM call, because a cached token read can pass
// on a revoked refresh token. With ambient credentials and no az it returns nil, leaving auth to
// terraform. Any probe failure becomes the az login hint and the output is dropped.
func (t *BaseToolsManager) checkAzureAuth() error {
	if t.hasAmbientAzureCredentials() {
		if _, err := t.shims.LookPath("az"); err != nil {
			return nil
		}
	}
	if err := t.checkAzureBinary(); err != nil {
		return err
	}
	env, err := t.azureContextEnv()
	if err != nil {
		return werror.Wrap(err, "cannot resolve context-scoped Azure env for credential check")
	}
	cfg := t.configHandler.GetHeader()
	azureEnv := ""
	if cfg != nil && cfg.Azure != nil && cfg.Azure.Environment != nil {
		azureEnv = *cfg.Azure.Environment
	}
	uri := fmt.Sprintf("https://%s/tenants?api-version=2020-01-01", armTenantEndpoint(azureEnv))
	args := []string{"rest", "--method", "get", "--uri", uri, "--output", "none"}
	if _, err := t.shell.ExecSilentWithEnvAndTimeout("az", env, args, 30*time.Second); err != nil {
		return t.azureAuthError()
	}
	return nil
}

// azureContextEnv returns the env that points az at the context's .azure/ dir. Returns nil in global
// mode, and with ambient credentials so the native chain isn't masked.
func (t *BaseToolsManager) azureContextEnv() (map[string]string, error) {
	if t.hasAmbientAzureCredentials() {
		return nil, nil
	}
	if t.shell.IsGlobal() {
		return nil, nil
	}
	configRoot, err := t.configHandler.GetConfigRoot()
	if err != nil {
		return nil, err
	}
	azureConfigDir := filepath.Join(configRoot, ".azure")
	return map[string]string{
		"AZURE_CONFIG_DIR":               filepath.ToSlash(azureConfigDir),
		"AZURE_CORE_LOGIN_EXPERIENCE_V2": "false",
	}, nil
}

// checkAzureBinary checks that the az CLI is on PATH and meets the minimum version.
func (t *BaseToolsManager) checkAzureBinary() error {
	if _, err := t.shims.LookPath("az"); err != nil {
		return missingToolError("az")
	}

	out, err := t.shell.ExecSilentWithTimeout("az", []string{"--version"}, 10*time.Second)
	if err != nil {
		return werror.Wrap(err, "az --version failed")
	}
	version := extractVersion(out)
	if version == "" {
		return fmt.Errorf("failed to extract az CLI version")
	}
	if compareVersion(version, constants.MinimumVersionAzure) < 0 {
		return outdatedToolError("az", version)
	}

	return nil
}

// azureAuthError builds the credential failure error with an az login hint, pinned to azure.tenant_id
// if set. In project mode it adds an AZURE_CONFIG_DIR prefix unless the env already points at the
// context's dir.
func (t *BaseToolsManager) azureAuthError() error {
	tenantID := ""
	cfg := t.configHandler.GetHeader()
	if cfg != nil && cfg.Azure != nil && cfg.Azure.TenantID != nil {
		tenantID = *cfg.Azure.TenantID
	}

	tenantArg := ""
	if tenantID != "" {
		tenantArg = fmt.Sprintf(" --tenant %s", tenantID)
	}

	if t.shell.IsGlobal() {
		return werror.New("The Azure CLI session has likely expired or is not set up.", fmt.Sprintf("Run 'az login%s'.", tenantArg), nil)
	}

	configRoot, err := t.configHandler.GetConfigRoot()
	if err != nil || configRoot == "" {
		return werror.New("The Azure CLI session has likely expired or is not set up.", fmt.Sprintf("Run 'az login%s'.", tenantArg), nil)
	}
	azureConfigDir := filepath.Join(configRoot, ".azure")
	prefix := ""
	if !t.azureEnvPointsAtContext(azureConfigDir) {
		prefix = fmt.Sprintf("AZURE_CONFIG_DIR=%q ", filepath.ToSlash(azureConfigDir))
	}
	return werror.New(fmt.Sprintf("The Azure CLI session for context %q has likely expired or is not set up.", t.configHandler.GetContext()),
		fmt.Sprintf("Run '%saz login%s'.", prefix, tenantArg), nil)
}

// hasAmbientAzureCredentials reports whether the env has a federated token file, client secret or
// client certificate path. Managed identity sets none of these, so it isn't detected.
func (t *BaseToolsManager) hasAmbientAzureCredentials() bool {
	if t.shims.Getenv("AZURE_FEDERATED_TOKEN_FILE") != "" {
		return true
	}
	if t.shims.Getenv("AZURE_CLIENT_SECRET") != "" {
		return true
	}
	if t.shims.Getenv("AZURE_CLIENT_CERTIFICATE_PATH") != "" {
		return true
	}
	return false
}

// azureEnvPointsAtContext reports whether AZURE_CONFIG_DIR is configDir.
func (t *BaseToolsManager) azureEnvPointsAtContext(configDir string) bool {
	cd := t.shims.Getenv("AZURE_CONFIG_DIR")
	if cd == "" {
		return false
	}
	return filepath.ToSlash(cd) == filepath.ToSlash(configDir)
}

// =============================================================================
// Helpers
// =============================================================================

// armTenantEndpoint maps azure.environment to its ARM host, since az doesn't rewrite an explicit
// --uri for sovereign clouds. Unknown or empty values get the public cloud.
func armTenantEndpoint(env string) string {
	switch env {
	case "usgovernment":
		return "management.usgovcloudapi.net"
	case "china":
		return "management.chinacloudapi.cn"
	case "german":
		return "management.microsoftazure.de"
	default:
		return "management.azure.com"
	}
}
