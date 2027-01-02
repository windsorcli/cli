// Runtime is the state one Windsor command shares: context paths, config handler, shell and evaluator.
// The tools manager, secrets resolver and Terraform provider stay nil until a method needs them.

package runtime

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/env"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
	secretsRuntime "github.com/windsorcli/cli/pkg/runtime/secrets"
	"github.com/windsorcli/cli/pkg/runtime/shell"
	"github.com/windsorcli/cli/pkg/runtime/terraform"
	"github.com/windsorcli/cli/pkg/runtime/tools"
)

// =============================================================================
// Types
// =============================================================================

// Runtime holds the paths, dependencies and collected environment of one command. Build it with
// NewRuntime, which fills in the paths and core dependencies.
type Runtime struct {
	// ContextName is the current context name
	ContextName string

	// ProjectRoot is the project root directory
	ProjectRoot string

	// BasePath holds the terraform, kustomize and contexts directories. Read it through Base().
	BasePath string

	// ConfigRoot is <base>/contexts/<contextName>
	ConfigRoot string

	// TemplateRoot is <base>/contexts/_template
	TemplateRoot string

	// WindsorScratchPath is <projectRoot>/.windsor/contexts/<contextName>
	WindsorScratchPath string

	// Global means no project was found and $HOME/.config/windsor is the project root
	Global bool

	// Core dependencies
	ConfigHandler config.ConfigHandler
	Shell         shell.Shell
	Evaluator     evaluator.ExpressionEvaluator

	// Resolver dispatches secret references to the configured providers
	Resolver *secretsRuntime.Resolver

	// EnvPrinters holds one environment printer per platform or tool
	EnvPrinters struct {
		DotEnvEnv    env.EnvPrinter
		AwsEnv       env.EnvPrinter
		AzureEnv     env.EnvPrinter
		GcpEnv       env.EnvPrinter
		VsphereEnv   env.EnvPrinter
		NutanixEnv   env.EnvPrinter
		DockerEnv    env.EnvPrinter
		KubeEnv      env.EnvPrinter
		TalosEnv     env.EnvPrinter
		TerraformEnv env.EnvPrinter
		WindsorEnv   env.EnvPrinter
	}

	// ToolsManager checks and installs tools
	ToolsManager tools.ToolsManager

	// TerraformProvider provides Terraform operations
	TerraformProvider terraform.TerraformProvider

	// Shims holds the system calls that tests replace
	Shims *Shims

	// envVars holds the collected environment variables
	envVars map[string]string

	// aliases holds the collected shell aliases
	aliases map[string]string

	// secretHelperRegistered keeps secret() from being registered twice
	secretHelperRegistered bool
}

// =============================================================================
// Constructor
// =============================================================================

// NewRuntime builds a Runtime, taking the set fields of opts[0] as overrides and defaulting the rest.
// TerraformProvider isn't copied, and Global is only read from the shell when ProjectRoot is empty.
// A base path lookup error is ignored. It panics if the project root can't be found.
func NewRuntime(opts ...*Runtime) *Runtime {
	rt := &Runtime{}

	if len(opts) > 0 && opts[0] != nil {
		overrides := opts[0]
		if overrides.Shell != nil {
			rt.Shell = overrides.Shell
		}
		if overrides.ConfigHandler != nil {
			rt.ConfigHandler = overrides.ConfigHandler
		}
		if overrides.Evaluator != nil {
			rt.Evaluator = overrides.Evaluator
		}
		if overrides.ContextName != "" {
			rt.ContextName = overrides.ContextName
		}
		if overrides.BasePath != "" {
			rt.BasePath = overrides.BasePath
		}
		if overrides.ProjectRoot != "" {
			rt.ProjectRoot = overrides.ProjectRoot
		}
		if overrides.ConfigRoot != "" {
			rt.ConfigRoot = overrides.ConfigRoot
		}
		if overrides.TemplateRoot != "" {
			rt.TemplateRoot = overrides.TemplateRoot
		}
		if overrides.WindsorScratchPath != "" {
			rt.WindsorScratchPath = overrides.WindsorScratchPath
		}
		if overrides.Global {
			rt.Global = true
		}
		if overrides.ToolsManager != nil {
			rt.ToolsManager = overrides.ToolsManager
		}
		if overrides.Resolver != nil {
			rt.Resolver = overrides.Resolver
		}
		if overrides.Shims != nil {
			rt.Shims = overrides.Shims
		}
		if overrides.EnvPrinters.DotEnvEnv != nil {
			rt.EnvPrinters.DotEnvEnv = overrides.EnvPrinters.DotEnvEnv
		}
		if overrides.EnvPrinters.AwsEnv != nil {
			rt.EnvPrinters.AwsEnv = overrides.EnvPrinters.AwsEnv
		}
		if overrides.EnvPrinters.AzureEnv != nil {
			rt.EnvPrinters.AzureEnv = overrides.EnvPrinters.AzureEnv
		}
		if overrides.EnvPrinters.GcpEnv != nil {
			rt.EnvPrinters.GcpEnv = overrides.EnvPrinters.GcpEnv
		}
		if overrides.EnvPrinters.VsphereEnv != nil {
			rt.EnvPrinters.VsphereEnv = overrides.EnvPrinters.VsphereEnv
		}
		if overrides.EnvPrinters.NutanixEnv != nil {
			rt.EnvPrinters.NutanixEnv = overrides.EnvPrinters.NutanixEnv
		}
		if overrides.EnvPrinters.DockerEnv != nil {
			rt.EnvPrinters.DockerEnv = overrides.EnvPrinters.DockerEnv
		}
		if overrides.EnvPrinters.KubeEnv != nil {
			rt.EnvPrinters.KubeEnv = overrides.EnvPrinters.KubeEnv
		}
		if overrides.EnvPrinters.TalosEnv != nil {
			rt.EnvPrinters.TalosEnv = overrides.EnvPrinters.TalosEnv
		}
		if overrides.EnvPrinters.TerraformEnv != nil {
			rt.EnvPrinters.TerraformEnv = overrides.EnvPrinters.TerraformEnv
		}
		if overrides.EnvPrinters.WindsorEnv != nil {
			rt.EnvPrinters.WindsorEnv = overrides.EnvPrinters.WindsorEnv
		}
	}

	if rt.Shims == nil {
		rt.Shims = NewShims()
	}

	if rt.Shell == nil {
		rt.Shell = shell.NewDefaultShell()
	}

	if rt.ProjectRoot == "" {
		projectRoot, err := rt.Shell.GetProjectRoot()
		if err != nil {
			panic(fmt.Sprintf("failed to get project root: %v", err))
		}
		rt.ProjectRoot = projectRoot
		if !rt.Global {
			rt.Global = rt.Shell.IsGlobal()
		}
	}

	if rt.ConfigHandler == nil {
		rt.ConfigHandler = config.NewConfigHandler(rt.Shell)
	}

	if rt.Shell == nil {
		panic("shell is required")
	}
	if rt.ConfigHandler == nil {
		panic("config handler is required")
	}

	if rt.envVars == nil {
		rt.envVars = make(map[string]string)
	}
	if rt.aliases == nil {
		rt.aliases = make(map[string]string)
	}

	if rt.BasePath == "" {
		if basePath, err := rt.ConfigHandler.GetBasePath(); err == nil {
			rt.BasePath = basePath
		}
	}

	contextName := rt.ConfigHandler.GetContext()
	if rt.ContextName == "" {
		rt.ContextName = contextName
	}
	if rt.ContextName == "" {
		rt.ContextName = "local"
	}

	if rt.ConfigRoot == "" {
		rt.ConfigRoot = filepath.Join(rt.Base(), "contexts", rt.ContextName)
	}
	if rt.TemplateRoot == "" {
		rt.TemplateRoot = filepath.Join(rt.Base(), "contexts", "_template")
	}

	if rt.Evaluator == nil {
		rt.Evaluator = evaluator.NewExpressionEvaluator(rt.ConfigHandler, rt.ProjectRoot, rt.TemplateRoot)
	}
	if rt.WindsorScratchPath == "" {
		rt.WindsorScratchPath = filepath.Join(rt.ProjectRoot, ".windsor", "contexts", rt.ContextName)
	}

	return rt
}

// =============================================================================
// Public Methods
// =============================================================================

// Base returns BasePath, falling back to ProjectRoot when BasePath is empty or lies outside
// ProjectRoot.
func (rt *Runtime) Base() string {
	if rel, err := filepath.Rel(rt.ProjectRoot, rt.BasePath); rt.BasePath == "" || err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rt.ProjectRoot
	}
	return rt.BasePath
}

// BaseRel returns Base relative to ProjectRoot with forward slashes. It's empty when the two are the
// same directory.
func (rt *Runtime) BaseRel() string {
	rel, err := filepath.Rel(rt.ProjectRoot, rt.Base())
	if err != nil || rel == "." {
		return ""
	}
	return filepath.ToSlash(rel)
}

// InitializeComponents sets up the secrets resolver and, unless terraform.enabled is false, the
// Terraform provider. Existing ones are kept. It currently always returns nil.
func (rt *Runtime) InitializeComponents() error {
	rt.initializeSecretsProviders()

	if rt.ConfigHandler != nil && rt.ConfigHandler.GetBool("terraform.enabled", true) {
		if rt.TerraformProvider == nil {
			rt.initializeToolsManager()
			rt.TerraformProvider = terraform.NewTerraformProvider(rt.ConfigHandler, rt.Shell, rt.ToolsManager, rt.Evaluator)
		}
	}
	return nil
}

// CheckTools runs CheckToolsFor on every tool family, as 'windsor check' does. Commands that need
// only some tools should call CheckToolsFor.
func (rt *Runtime) CheckTools() error {
	return rt.CheckToolsFor(tools.AllRequirements())
}

// CheckToolsFor checks the tool families in reqs. A family the config doesn't use is skipped, e.g.
// Docker in a context without docker.
func (rt *Runtime) CheckToolsFor(reqs tools.Requirements) error {
	if rt.ToolsManager == nil {
		rt.initializeToolsManager()
		if rt.ToolsManager == nil {
			return fmt.Errorf("tools manager not available")
		}
	}

	if err := rt.ToolsManager.CheckRequirements(reqs); err != nil {
		return werror.Wrap(err, "error checking tools")
	}

	return nil
}

// PrepareTools runs PrepareToolsFor on every tool family. Commands that need only some tools should
// call PrepareToolsFor.
func (rt *Runtime) PrepareTools() error {
	return rt.PrepareToolsFor(tools.AllRequirements())
}

// PrepareToolsFor checks the tool families in reqs, then calls Install on the tools manager. Note that
// Install does nothing in BaseToolsManager, so a missing tool fails the check and isn't installed.
func (rt *Runtime) PrepareToolsFor(reqs tools.Requirements) error {
	if rt.ToolsManager == nil {
		rt.initializeToolsManager()
		if rt.ToolsManager == nil {
			return fmt.Errorf("tools manager not available")
		}
	}

	if err := rt.ToolsManager.CheckRequirements(reqs); err != nil {
		return werror.Wrap(err, "error checking tools")
	}
	if err := rt.ToolsManager.Install(); err != nil {
		return werror.Wrap(err, "error installing tools")
	}

	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// initializeToolsManager creates the tools manager if there isn't one. It's a silent no-op without a
// config handler and shell.
func (rt *Runtime) initializeToolsManager() {
	if rt.ToolsManager == nil {
		if rt.ConfigHandler != nil && rt.Shell != nil {
			rt.ToolsManager = tools.NewToolsManager(rt.ConfigHandler, rt.Shell)
		}
	}
}

// initializeSecretsProviders builds the Resolver from the SOPS and 1Password config and registers
// secret(). An existing Resolver is kept as is. 1Password goes through the SDK when
// OP_SERVICE_ACCOUNT_TOKEN is set, and through the op CLI otherwise.
func (rt *Runtime) initializeSecretsProviders() {
	if rt.Resolver != nil {
		rt.registerSecretHelper()
		return
	}

	var providers []secretsRuntime.Provider

	if rt.ConfigHandler.GetBool("secrets.sops.enabled", false) {
		providers = append(providers, secretsRuntime.NewSopsProvider(rt.ConfigRoot))
	}

	vaultsValue := rt.ConfigHandler.Get("secrets.onepassword.vaults")
	if vaultsValue != nil {
		if vaultsMap, ok := vaultsValue.(map[string]any); ok {
			for vaultID, vaultData := range vaultsMap {
				if vaultMap, ok := vaultData.(map[string]any); ok {
					vault := secretsRuntime.OnePasswordVault{
						ID: vaultID,
					}
					if url, ok := vaultMap["url"].(string); ok {
						vault.URL = url
					}
					if name, ok := vaultMap["name"].(string); ok {
						vault.Name = name
					}
					if id, ok := vaultMap["id"].(string); ok && id != "" {
						vault.ID = id
					}

					var provider secretsRuntime.Provider
					if rt.Shims.Getenv("OP_SERVICE_ACCOUNT_TOKEN") != "" {
						provider = secretsRuntime.NewOnePasswordSDKProvider(vault)
					} else {
						provider = secretsRuntime.NewOnePasswordCLIProvider(vault)
					}
					providers = append(providers, provider)
				}
			}
		}
	}

	rt.Resolver = secretsRuntime.NewResolver(providers, rt.Shell)
	rt.registerSecretHelper()
}

// registerSecretHelper registers secret() on the evaluator, once. Two signatures are declared because
// the field argument is optional.
func (rt *Runtime) registerSecretHelper() {
	if rt.secretHelperRegistered || rt.Evaluator == nil || rt.Resolver == nil {
		return
	}

	rt.Evaluator.Register("secret", rt.Resolver.EvaluateHelper,
		new(func(string, string) any),
		new(func(string, string, string) any))
	rt.secretHelperRegistered = true
}

// loadSecrets loads every provider of the Resolver and stops at the first error. It's a no-op without
// a Resolver.
func (rt *Runtime) loadSecrets() error {
	if rt.Resolver == nil {
		return nil
	}
	return rt.Resolver.LoadAll()
}
