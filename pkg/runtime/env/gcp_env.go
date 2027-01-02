// GCP environment for the context. In project mode gcloud keeps its state under the context's .gcp
// directory. Client libraries find credentials through GOOGLE_APPLICATION_CREDENTIALS.

package env

import (
	"path/filepath"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Types
// =============================================================================

// GcpEnvPrinter prints the GCP environment variables of the context.
type GcpEnvPrinter struct {
	BaseEnvPrinter
}

// =============================================================================
// Constructor
// =============================================================================

// NewGcpEnvPrinter returns a GcpEnvPrinter. It panics if shell or configHandler is nil.
func NewGcpEnvPrinter(shell shell.Shell, configHandler config.ConfigHandler) *GcpEnvPrinter {
	if shell == nil {
		panic("shell is required")
	}
	if configHandler == nil {
		panic("config handler is required")
	}

	return &GcpEnvPrinter{
		BaseEnvPrinter: *NewBaseEnvPrinter(shell, configHandler),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// GetEnvVars returns the GCP env vars and marks them managed. Project mode creates .gcp/gcloud, and
// takes credentials from gcp.credentials_path, else the service account file, else the ADC file,
// if it exists. Global mode only uses the setting. An operator's own credentials var is kept.
func (e *GcpEnvPrinter) GetEnvVars() (map[string]string, error) {
	envVars := make(map[string]string)
	global := e.shell.IsGlobal()

	config := e.configHandler.GetHeader()
	var credentialsPath *string
	if config != nil && config.GCP != nil {
		credentialsPath = config.GCP.CredentialsPath
	}

	shouldSetCredentials := e.ShouldSetManagedValue("GOOGLE_APPLICATION_CREDENTIALS")

	if !global {
		configRoot, err := e.configHandler.GetConfigRoot()
		if err != nil {
			return nil, werror.Wrap(err, "error retrieving configuration root directory")
		}
		gcpConfigDir := filepath.Join(configRoot, ".gcp")
		gcloudConfigDir := filepath.Join(gcpConfigDir, "gcloud")
		if err := e.shims.MkdirAll(gcloudConfigDir, 0755); err != nil {
			return nil, werror.Wrap(err, "error creating GCP config directory")
		}
		envVars["CLOUDSDK_CONFIG"] = filepath.ToSlash(gcloudConfigDir)

		if shouldSetCredentials {
			if credentialsPath != nil {
				envVars["GOOGLE_APPLICATION_CREDENTIALS"] = *credentialsPath
			} else {
				serviceAccountPath := filepath.Join(gcpConfigDir, "service-accounts", "default.json")
				adcPath := filepath.Join(gcloudConfigDir, "application_default_credentials.json")
				if _, statErr := e.shims.Stat(serviceAccountPath); statErr == nil {
					envVars["GOOGLE_APPLICATION_CREDENTIALS"] = filepath.ToSlash(serviceAccountPath)
				} else if _, statErr := e.shims.Stat(adcPath); statErr == nil {
					envVars["GOOGLE_APPLICATION_CREDENTIALS"] = filepath.ToSlash(adcPath)
				}
			}
		}
	} else if credentialsPath != nil && shouldSetCredentials {
		envVars["GOOGLE_APPLICATION_CREDENTIALS"] = *credentialsPath
	}

	if config != nil && config.GCP != nil {
		if config.GCP.ProjectID != nil {
			envVars["GOOGLE_CLOUD_PROJECT"] = *config.GCP.ProjectID
			envVars["GCLOUD_PROJECT"] = *config.GCP.ProjectID
		}

		if config.GCP.QuotaProject != nil {
			envVars["GOOGLE_CLOUD_QUOTA_PROJECT"] = *config.GCP.QuotaProject
		}
	}

	for key := range envVars {
		e.SetManagedEnv(key)
	}

	return envVars, nil
}

// =============================================================================
// Interface Compliance
// =============================================================================

var _ EnvPrinter = (*GcpEnvPrinter)(nil)
