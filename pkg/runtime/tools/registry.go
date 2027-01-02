// Registry of the external CLIs Windsor checks: display name, minimum version and install page, used
// to build the missing and outdated errors.

package tools

import (
	"fmt"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
)

// =============================================================================
// Constants
// =============================================================================

// toolRegistry is keyed by binary name. A key has to match what the check passes to
// missingToolError and outdatedToolError, or the error loses its install hint.
var toolRegistry = map[string]toolInfo{
	"docker": {
		name:       "Docker",
		minVersion: constants.MinimumVersionDocker,
		download:   "https://docs.docker.com/engine/install/",
	},
	"colima": {
		name:       "Colima",
		minVersion: constants.MinimumVersionColima,
		download:   "https://colima.run/docs/installation/",
	},
	"limactl": {
		name:       "Lima",
		minVersion: constants.MinimumVersionLima,
		download:   "https://lima-vm.io/docs/installation/",
	},
	"terraform": {
		name:       "Terraform",
		minVersion: constants.MinimumVersionTerraform,
		download:   "https://developer.hashicorp.com/terraform/install",
	},
	"tofu": {
		name:       "OpenTofu",
		minVersion: constants.MinimumVersionTerraform,
		download:   "https://opentofu.org/docs/intro/install/",
	},
	"op": {
		name:       "1Password CLI",
		minVersion: constants.MinimumVersion1Password,
		download:   "https://developer.1password.com/docs/cli/get-started",
	},
	"sops": {
		name:       "SOPS",
		minVersion: constants.MinimumVersionSOPS,
		download:   "https://github.com/getsops/sops/releases",
	},
	"kubelogin": {
		name:       "kubelogin",
		minVersion: constants.MinimumVersionKubelogin,
		download:   "https://azure.github.io/kubelogin/install.html",
	},
	"aws": {
		name:       "AWS CLI",
		minVersion: constants.MinimumVersionAWS,
		download:   "https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html",
	},
	"az": {
		name:       "Azure CLI",
		minVersion: constants.MinimumVersionAzure,
		download:   "https://learn.microsoft.com/en-us/cli/azure/install-azure-cli",
	},
	"gcloud": {
		name:       "Google Cloud CLI",
		minVersion: constants.MinimumVersionGCP,
		download:   "https://cloud.google.com/sdk/docs/install",
	},
}

// =============================================================================
// Types
// =============================================================================

// toolInfo is what errors say about a tool. download is the vendor's own install page, which covers
// platform differences better than a copy here would.
type toolInfo struct {
	name       string
	minVersion string
	download   string
}

// =============================================================================
// Helpers
// =============================================================================

// missingToolError returns the error for a tool that isn't on PATH, with the install page as the
// hint. An unregistered key gets a plain error with no hint.
func missingToolError(key string) error {
	info, ok := toolRegistry[key]
	if !ok {
		return fmt.Errorf("%s is required but was not found on PATH", key)
	}
	return werror.New(fmt.Sprintf("%s >= %s is required but was not found on PATH.", info.name, info.minVersion),
		fmt.Sprintf("Install %s from %s.", info.name, info.download), nil)
}

// outdatedToolError returns the error for a tool below its registry minimum. An empty found shows as
// "(unknown)", and an unregistered key gets a plain error.
func outdatedToolError(key, found string) error {
	if found == "" {
		found = "(unknown)"
	}
	info, ok := toolRegistry[key]
	if !ok {
		return fmt.Errorf("%s version %s is below the required minimum", key, found)
	}
	return werror.New(fmt.Sprintf("%s %s is below the minimum required version %s.", info.name, found, info.minVersion),
		fmt.Sprintf("Upgrade %s to %s or later. See %s.", info.name, info.minVersion, info.download), nil)
}
