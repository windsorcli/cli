// ToolsManager is the preflight for the external tools and cloud credentials that Windsor commands
// need. CheckRequirements skips tools the config doesn't use, and CheckAuth skips unused clouds.
// CheckTerraform is the exception: it always checks.

package tools

import (
	"fmt"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Types
// =============================================================================

// Requirements lists the tool families a command will run. A true field still goes through the config
// gate (Docker only checks when the context uses docker), so asking for too much is harmless. Asking
// for too little lets a missing or outdated tool through to the run.
type Requirements struct {
	Docker    bool
	Colima    bool
	Terraform bool
	Secrets   bool
	Kubelogin bool
}

// BaseToolsManager is the ToolsManager implementation.
type BaseToolsManager struct {
	configHandler config.ConfigHandler
	shell         shell.Shell
	shims         *Shims
}

// =============================================================================
// Interfaces
// =============================================================================

// ToolsManager checks that the tools and cloud credentials a command needs are ready.
type ToolsManager interface {
	Install() error
	Check() error
	CheckRequirements(reqs Requirements) error
	CheckAuth() error
	CheckTerraform() error
	GetTerraformCommand() string
}

// =============================================================================
// Constructor
// =============================================================================

// NewToolsManager returns a BaseToolsManager. It panics if either argument is nil.
func NewToolsManager(configHandler config.ConfigHandler, shell shell.Shell) *BaseToolsManager {
	if configHandler == nil {
		panic("config handler is required")
	}
	if shell == nil {
		panic("shell is required")
	}
	return &BaseToolsManager{
		configHandler: configHandler,
		shell:         shell,
		shims:         NewShims(),
	}
}

// AllRequirements returns Requirements with every field set, for `windsor check` and commands whose
// codepath depends on the blueprint.
func AllRequirements() Requirements {
	return Requirements{
		Docker:    true,
		Colima:    true,
		Terraform: true,
		Secrets:   true,
		Kubelogin: true,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// Install does nothing and returns nil.
func (t *BaseToolsManager) Install() error {
	return nil
}

// Check is CheckRequirements(AllRequirements()). Cloud CLIs and credentials aren't included, see
// CheckAuth.
func (t *BaseToolsManager) Check() error {
	return t.CheckRequirements(AllRequirements())
}

// CheckRequirements runs the requested checks that the config also enables, and stops at the first
// failure. It leaves cloud CLIs and credentials to CheckAuth, so init and env work without them.
func (t *BaseToolsManager) CheckRequirements(reqs Requirements) error {
	rt := t.configHandler.GetString("workstation.runtime")
	dockerEnabled := t.configHandler.GetBool("docker.enabled", false)
	needsDocker := dockerEnabled || rt == "colima" || rt == "docker-desktop" || rt == "docker"
	if reqs.Docker && needsDocker {
		if err := t.checkDocker(); err != nil {
			return err
		}
		if t.clusterDriver() == "talos" {
			if err := checkCPUMicroarchitecture(); err != nil {
				return err
			}
		}
	}

	if reqs.Terraform && t.configHandler.GetBool("terraform.enabled") {
		if err := t.CheckTerraform(); err != nil {
			return err
		}
	}

	if reqs.Colima && rt == "colima" {
		if err := t.checkColima(); err != nil {
			return err
		}
	}

	if reqs.Secrets {
		if vaults := t.configHandler.Get("secrets.onepassword.vaults"); vaults != nil {
			if err := t.checkOnePassword(); err != nil {
				return err
			}
		}
		if t.configHandler.GetBool("secrets.sops.enabled", false) {
			if err := t.checkSops(); err != nil {
				return err
			}
		}
	}

	if reqs.Kubelogin && t.azureEnabled() {
		if err := t.checkKubelogin(); err != nil {
			return err
		}
	}
	return nil
}

// CheckAuth checks the CLI and credentials of each cloud the context uses (AWS, Azure, GCP), stopping
// at the first failure. Terraform commands and `windsor check` call it; init and env don't.
func (t *BaseToolsManager) CheckAuth() error {
	if t.awsEnabled() {
		if err := t.checkAWSAuth(); err != nil {
			return err
		}
	}
	if t.azureEnabled() {
		if err := t.checkAzureAuth(); err != nil {
			return err
		}
	}
	if t.gcpEnabled() {
		if err := t.checkGCPAuth(); err != nil {
			return err
		}
	}
	return nil
}

// CheckTerraform checks that terraform or tofu is on PATH and new enough. It ignores
// terraform.enabled, which the composer's module resolver relies on to run terraform anyway.
func (t *BaseToolsManager) CheckTerraform() error {
	command := t.GetTerraformCommand()
	if _, err := t.shims.LookPath(command); err != nil {
		return missingToolError(command)
	}
	output, err := t.shell.ExecSilentWithTimeout(command, []string{"version"}, 5*time.Second)
	if err != nil {
		return werror.Wrap(err, "%s version check failed", command)
	}
	terraformVersion := extractVersion(output)
	if terraformVersion == "" {
		return fmt.Errorf("failed to extract %s version", command)
	}
	if compareVersion(terraformVersion, constants.MinimumVersionTerraform) < 0 {
		return outdatedToolError(command, terraformVersion)
	}

	return nil
}

// GetTerraformCommand returns "tofu" for an opentofu or tofu driver, in any case, and "terraform" for
// anything else. With no terraform.driver set, the driver is detected from PATH.
func (t *BaseToolsManager) GetTerraformCommand() string {
	if t.configHandler == nil {
		return "terraform"
	}
	driver := t.getTerraformDriver()
	driverLower := strings.ToLower(driver)
	if driverLower == "opentofu" || driverLower == "tofu" {
		return "tofu"
	}
	return "terraform"
}

// =============================================================================
// Private Methods
// =============================================================================

// clusterDriver returns cluster.driver from the effective context values, which include platform
// defaults. Falls back to the stored value, ignoring any error from resolving them.
func (t *BaseToolsManager) clusterDriver() string {
	if values, err := t.configHandler.GetContextValues(); err == nil {
		if cluster, ok := values["cluster"].(map[string]any); ok {
			if driver, ok := cluster["driver"].(string); ok {
				return driver
			}
		}
	}
	return t.configHandler.GetString("cluster.driver", "")
}

// getTerraformDriver returns terraform.driver, or detects one from PATH when it's unset.
func (t *BaseToolsManager) getTerraformDriver() string {
	if driver := t.configHandler.GetString("terraform.driver"); driver != "" {
		return driver
	}
	return t.detectTerraformDriver()
}

// detectTerraformDriver returns "terraform" if it's on PATH, else "opentofu" if tofu is. Returns
// "terraform" when neither is found.
func (t *BaseToolsManager) detectTerraformDriver() string {
	if _, err := t.shims.LookPath("terraform"); err == nil {
		return "terraform"
	}
	if _, err := t.shims.LookPath("tofu"); err == nil {
		return "opentofu"
	}
	return "terraform"
}
