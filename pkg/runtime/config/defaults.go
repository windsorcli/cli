// Default configurations. Only put a value here if neither schema.yaml defaults nor a facet config
// block already provides it.

package config

import (
	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
)

// DefaultConfig is the base configuration for non-dev contexts (platform "none").
var DefaultConfig = cliconfig.Context{
	Platform: "none",
}

// DefaultConfig_Dev is the base configuration for dev contexts. It's currently empty.
var DefaultConfig_Dev = cliconfig.Context{}

// DefaultTerraformBackendTypeForPlatform returns a platform's default terraform backend, or "" if
// it has none. Keep it in sync with the platform description in configuration.yaml.
func DefaultTerraformBackendTypeForPlatform(platform string) string {
	switch platform {
	case "aws":
		return "s3"
	case "azure":
		return "azurerm"
	case "gcp":
		return "gcs"
	case "metal", "docker", "incus", "hetzner", "hyperv", "vsphere", "proxmox", "nutanix":
		return "kubernetes"
	default:
		return ""
	}
}
