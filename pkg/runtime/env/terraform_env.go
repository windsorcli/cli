// Terraform environment for the component in the current directory. The values come from the
// terraform provider. This printer also remembers what it exported, so it can unset exactly that
// after you leave the directory.

package env

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
	"github.com/windsorcli/cli/pkg/runtime/terraform"
	"github.com/windsorcli/cli/pkg/runtime/tools"
)

// =============================================================================
// Types
// =============================================================================

// TerraformArgs is an alias for terraform.TerraformArgs.
type TerraformArgs = terraform.TerraformArgs

// TerraformEnvPrinter prints the Terraform environment variables.
type TerraformEnvPrinter struct {
	BaseEnvPrinter
	toolsManager      tools.ToolsManager
	terraformProvider terraform.TerraformProvider
}

// =============================================================================
// Constructor
// =============================================================================

// NewTerraformEnvPrinter returns a TerraformEnvPrinter. It panics if any argument is nil.
func NewTerraformEnvPrinter(shell shell.Shell, configHandler config.ConfigHandler, toolsManager tools.ToolsManager, terraformProvider terraform.TerraformProvider) *TerraformEnvPrinter {
	if shell == nil {
		panic("shell is required")
	}
	if configHandler == nil {
		panic("config handler is required")
	}
	if toolsManager == nil {
		panic("tools manager is required")
	}
	if terraformProvider == nil {
		panic("terraform provider is required")
	}

	return &TerraformEnvPrinter{
		BaseEnvPrinter:    *NewBaseEnvPrinter(shell, configHandler),
		toolsManager:      toolsManager,
		terraformProvider: terraformProvider,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// terraformScopedEnvKeysVar lists the keys GetEnvVars last exported, so getEmptyEnvVars can unset
// them even if the component, its inputs or the terraform .env file have changed since.
const terraformScopedEnvKeysVar = "WINDSOR_MANAGED_TERRAFORM_ENV"

// TerraformScopedEnvKeysVar lets the terraform stack find TF_VAR_* inputs of other components that
// are left in the process environment.
const TerraformScopedEnvKeysVar = terraformScopedEnvKeysVar

// GetEnvVars returns the env vars for the component in the current directory, and records their
// names in WINDSOR_MANAGED_TERRAFORM_ENV. Outside a terraform dir it returns empty values to unset
// them. If the provider errors, the map is still returned alongside the error.
func (e *TerraformEnvPrinter) GetEnvVars() (map[string]string, error) {
	projectPath, err := e.terraformProvider.FindRelativeProjectPath()
	if err != nil {
		return nil, werror.Wrap(err, "error finding project path")
	}

	if projectPath == "" {
		return e.getEmptyEnvVars(), nil
	}

	terraformVars, _, _, err := e.terraformProvider.GetEnvVars(projectPath, true)
	if terraformVars == nil {
		terraformVars = make(map[string]string)
	}

	emittedKeys := make([]string, 0, len(terraformVars))
	for key := range terraformVars {
		emittedKeys = append(emittedKeys, key)
		e.SetManagedEnv(key)
	}
	sort.Strings(emittedKeys)

	terraformVars[terraformScopedEnvKeysVar] = strings.Join(emittedKeys, ",")
	e.SetManagedEnv(terraformScopedEnvKeysVar)

	return terraformVars, err
}

// PostEnvHook generates backend_override.tf in directory, or the working directory, but only if the
// blueprint has a component at that path. Module directories are shared between contexts, so having
// .tf files isn't enough.
func (e *TerraformEnvPrinter) PostEnvHook(directory ...string) error {
	var currentPath string
	if len(directory) > 0 {
		currentPath = filepath.Clean(directory[0])
	} else {
		var err error
		currentPath, err = e.shims.Getwd()
		if err != nil {
			return werror.Wrap(err, "error getting current directory")
		}
	}
	projectPath, err := e.terraformProvider.FindRelativeProjectPath(directory...)
	if err != nil {
		return werror.Wrap(err, "error finding project path")
	}
	if projectPath == "" {
		return nil
	}
	if e.terraformProvider.GetTerraformComponentForPath(currentPath) == nil {
		return nil
	}
	return e.terraformProvider.GenerateBackendOverride(currentPath)
}

// =============================================================================
// Private Methods
// =============================================================================

// restoreEnvVar sets key back to originalValue in the process environment. An empty originalValue
// unsets it, and errors are ignored.
func (e *TerraformEnvPrinter) restoreEnvVar(key, originalValue string) {
	if originalValue != "" {
		_ = os.Setenv(key, originalValue)
	} else {
		_ = os.Unsetenv(key)
	}
}

// getEmptyEnvVars returns empty values for the base TF vars and recorded keys that are currently set.
// It leaves other printers' TF_VAR_* alone: cleaning those up on a context switch is
// WindsorEnvPrinter's job.
func (e *TerraformEnvPrinter) getEmptyEnvVars() map[string]string {
	envVars := make(map[string]string)
	managedVars := []string{
		"TF_DATA_DIR",
		"TF_CLI_ARGS_init",
		"TF_CLI_ARGS_plan",
		"TF_CLI_ARGS_apply",
		"TF_CLI_ARGS_import",
		"TF_CLI_ARGS_destroy",
		"TF_VAR_context",
		"TF_VAR_project_root",
		"TF_VAR_context_path",
		"TF_VAR_context_id",
		"TF_VAR_os_type",
		"TF_VAR_operation",
		terraformScopedEnvKeysVar,
	}
	if scoped := e.shims.Getenv(terraformScopedEnvKeysVar); scoped != "" {
		for _, key := range strings.Split(scoped, ",") {
			if key = strings.TrimSpace(key); key != "" {
				managedVars = append(managedVars, key)
			}
		}
	}

	for _, varName := range managedVars {
		if _, exists := e.shims.LookupEnv(varName); exists {
			envVars[varName] = ""
		}
	}

	return envVars
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ EnvPrinter = (*TerraformEnvPrinter)(nil)
