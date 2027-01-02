// Container runtime environment: Docker host and config, the registry URL, and the Incus socket.
// Windsor keeps its own Docker config directory, and leaves DOCKER_HOST and DOCKER_CONFIG alone when
// the operator set them.
package env

import (
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Types
// =============================================================================

// VirtEnvPrinter prints the container runtime environment variables.
type VirtEnvPrinter struct {
	BaseEnvPrinter
}

// =============================================================================
// Constructor
// =============================================================================

// NewVirtEnvPrinter returns a VirtEnvPrinter. It panics if shell or configHandler is nil.
func NewVirtEnvPrinter(shell shell.Shell, configHandler config.ConfigHandler) *VirtEnvPrinter {
	if shell == nil {
		panic("shell is required")
	}
	if configHandler == nil {
		panic("config handler is required")
	}

	return &VirtEnvPrinter{
		BaseEnvPrinter: *NewBaseEnvPrinter(shell, configHandler),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// GetEnvVars returns the Docker, registry and Incus env vars. With a workstation.runtime on a
// non-incus platform it also updates Windsor's Docker config.json. It sets currentContext and keeps other
// keys, such as docker login entries. An unparseable config.json is left as it is. An operator's
// DOCKER_HOST or DOCKER_CONFIG is left alone.
func (e *VirtEnvPrinter) GetEnvVars() (map[string]string, error) {
	envVars := make(map[string]string)

	workstationRuntime := e.configHandler.GetString("workstation.runtime")
	platform := e.configHandler.GetString("platform")

	shouldSetDockerHost := e.ShouldSetManagedValue("DOCKER_HOST")
	shouldSetDockerConfig := e.ShouldSetManagedValue("DOCKER_CONFIG")

	if platform != "incus" && workstationRuntime != "" {
		homeDir, err := e.shims.UserHomeDir()
		if err != nil {
			return nil, werror.Wrap(err, "error retrieving user home directory")
		}

		windsorConfigDir := e.shims.Getenv("WINDSORCONFIG")
		if windsorConfigDir == "" {
			windsorConfigDir = filepath.Join(homeDir, ".config", "windsor")
		}
		dockerConfigDir := filepath.Join(windsorConfigDir, "docker")
		dockerConfigPath := filepath.Join(dockerConfigDir, "config.json")

		configContext := e.configHandler.GetContext()

		var contextName string
		if e.shims.Goos() == "windows" {
			contextName = "desktop-linux"
		} else {
			switch workstationRuntime {
			case "colima":
				contextName = fmt.Sprintf("colima-windsor-%s", configContext)
			case "docker-desktop":
				contextName = "desktop-linux"
			default:
				contextName = "default"
			}
		}

		if shouldSetDockerHost {
			if e.shims.Goos() == "windows" {
				envVars["DOCKER_HOST"] = "npipe:////./pipe/docker_engine"
				e.SetManagedEnv("DOCKER_HOST")
			} else {
				switch workstationRuntime {
				case "colima":
					envVars["DOCKER_HOST"] = fmt.Sprintf("unix://%s/.colima/windsor-%s/docker.sock", homeDir, configContext)
					e.SetManagedEnv("DOCKER_HOST")
				case "docker-desktop":
					envVars["DOCKER_HOST"] = fmt.Sprintf("unix://%s/.docker/run/docker.sock", homeDir)
					e.SetManagedEnv("DOCKER_HOST")
				case "docker":
					envVars["DOCKER_HOST"] = "unix:///var/run/docker.sock"
					e.SetManagedEnv("DOCKER_HOST")
				}
			}
		}

		if shouldSetDockerConfig {
			if err := e.shims.MkdirAll(dockerConfigDir, 0755); err != nil {
				return nil, werror.Wrap(err, "error creating docker config directory")
			}

			dockerConfig := map[string]any{}
			existingContent, readErr := e.shims.ReadFile(dockerConfigPath)
			writeDockerConfig := true
			if readErr == nil && len(existingContent) > 0 {
				var parsed map[string]any
				if err := json.Unmarshal(existingContent, &parsed); err != nil {
					// The file may hold docker login entries that cannot be read, so it is not written.
					writeDockerConfig = false
				} else if parsed != nil {
					dockerConfig = parsed
				}
			}

			if writeDockerConfig {
				dockerConfig["currentContext"] = contextName
				for _, key := range []string{"auths", "plugins", "features"} {
					if _, ok := dockerConfig[key]; !ok {
						dockerConfig[key] = map[string]any{}
					}
				}

				dockerConfigContent, err := json.MarshalIndent(dockerConfig, "", "  ")
				if err != nil {
					return nil, werror.Wrap(err, "error encoding docker config file")
				}
				if string(existingContent) != string(dockerConfigContent) {
					if err := e.shims.WriteFile(dockerConfigPath, dockerConfigContent, 0644); err != nil {
						return nil, werror.Wrap(err, "error writing docker config file")
					}
				}
			}
			envVars["DOCKER_CONFIG"] = filepath.ToSlash(dockerConfigDir)
			e.SetManagedEnv("DOCKER_CONFIG")
		}
	}

	registryURL, _ := e.getRegistryURL()
	if registryURL != "" {
		envVars["REGISTRY_URL"] = registryURL
		e.SetManagedEnv("REGISTRY_URL")
	}

	if workstationRuntime == "colima" && platform == "incus" {
		homeDir, err := e.shims.UserHomeDir()
		if err != nil {
			return nil, werror.Wrap(err, "error retrieving user home directory")
		}
		configContext := e.configHandler.GetContext()
		incusSocketPath := filepath.Join(homeDir, ".colima", fmt.Sprintf("windsor-%s", configContext), "incus.sock")
		envVars["INCUS_SOCKET"] = filepath.ToSlash(incusSocketPath)
		e.SetManagedEnv("INCUS_SOCKET")
	}
	return envVars, nil
}

// GetAlias aliases docker-compose to docker-cli-plugin-docker-compose when that binary is on PATH.
func (e *VirtEnvPrinter) GetAlias() (map[string]string, error) {
	aliasMap := make(map[string]string)
	if _, err := e.shims.LookPath("docker-cli-plugin-docker-compose"); err == nil {
		aliasMap["docker-compose"] = "docker-cli-plugin-docker-compose"
	}
	return aliasMap, nil
}

// =============================================================================
// Private Methods
// =============================================================================

// getRegistryURL returns docker.registry_url, adding the registry's hostport if it has no port. Else
// it picks a local registry (no remote or endpoint, not "*"), port 5000 by default. With several,
// map order decides. Returns "" if none, and the error is always nil.
func (e *VirtEnvPrinter) getRegistryURL() (string, error) {
	registryURL := e.configHandler.GetString("docker.registry_url")
	if registryURL != "" {
		if _, _, err := net.SplitHostPort(registryURL); err == nil {
			return registryURL, nil
		}
		if registryConfig, exists := e.configHandler.GetHeader().Registries[registryURL]; exists {
			if registryConfig.HostPort != nil && *registryConfig.HostPort != 0 {
				return fmt.Sprintf("%s:%d", registryURL, *registryConfig.HostPort), nil
			}
		}
		return registryURL, nil
	}

	for url, registryConfig := range e.configHandler.GetHeader().Registries {
		if url == config.AllRegistriesKey || (registryConfig.Endpoint != nil && *registryConfig.Endpoint != "") {
			continue
		}
		if registryConfig.Remote == nil || *registryConfig.Remote == "" {
			if registryConfig.HostPort != nil && *registryConfig.HostPort != 0 {
				return fmt.Sprintf("%s:%d", url, *registryConfig.HostPort), nil
			}
			return fmt.Sprintf("%s:5000", url), nil
		}
	}

	return "", nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ EnvPrinter = (*VirtEnvPrinter)(nil)
