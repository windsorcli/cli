// AWS environment for the context. In project mode the AWS CLI and SDKs are pointed at config files
// under the context's .aws directory, not ~/.aws.

package env

import (
	"io"
	"os"
	"path/filepath"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/internal/awsprofile"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Types
// =============================================================================

// AwsEnvPrinter prints the AWS environment variables of the context.
type AwsEnvPrinter struct {
	BaseEnvPrinter
	warningWriter io.Writer
}

// =============================================================================
// Constructor
// =============================================================================

// NewAwsEnvPrinter returns an AwsEnvPrinter. It panics if shell or configHandler is nil.
// Warnings go to stderr.
func NewAwsEnvPrinter(shell shell.Shell, configHandler config.ConfigHandler) *AwsEnvPrinter {
	if shell == nil {
		panic("shell is required")
	}
	if configHandler == nil {
		panic("config handler is required")
	}

	return &AwsEnvPrinter{
		BaseEnvPrinter: *NewBaseEnvPrinter(shell, configHandler),
		warningWriter:  os.Stderr,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// GetEnvVars returns the AWS env vars and marks them managed. The config file paths are project mode
// only. AWS_PROFILE (aws.profile, else the context name) is only set if that profile exists, so the
// SDK credential chain still works. Project mode warns if only other profiles exist.
func (e *AwsEnvPrinter) GetEnvVars() (map[string]string, error) {
	envVars := make(map[string]string)
	global := e.shell.IsGlobal()

	var configRoot string
	if !global {
		root, err := e.configHandler.GetConfigRoot()
		if err != nil {
			return nil, werror.Wrap(err, "error retrieving configuration root directory")
		}
		configRoot = root
		awsConfigDir := filepath.Join(configRoot, ".aws")
		envVars["AWS_CONFIG_FILE"] = filepath.ToSlash(filepath.Join(awsConfigDir, "config"))
		envVars["AWS_SHARED_CREDENTIALS_FILE"] = filepath.ToSlash(filepath.Join(awsConfigDir, "credentials"))
	}

	contextConfigData := e.configHandler.GetHeader()
	awsProfileOverride := ""
	if contextConfigData != nil && contextConfigData.AWS != nil {
		if contextConfigData.AWS.Profile != nil {
			awsProfileOverride = *contextConfigData.AWS.Profile
		}
		if contextConfigData.AWS.Region != nil {
			envVars["AWS_REGION"] = *contextConfigData.AWS.Region
		}
		if contextConfigData.AWS.EndpointURL != nil {
			envVars["AWS_ENDPOINT_URL"] = *contextConfigData.AWS.EndpointURL
		}
		if contextConfigData.AWS.S3Hostname != nil {
			envVars["S3_HOSTNAME"] = *contextConfigData.AWS.S3Hostname
		}
		if contextConfigData.AWS.MWAAEndpoint != nil {
			envVars["MWAA_ENDPOINT"] = *contextConfigData.AWS.MWAAEndpoint
		}
	}

	profileName := awsProfileOverride
	if profileName == "" {
		profileName = e.configHandler.GetContext()
	}
	if profileName != "" {
		resolver := awsprofile.ForContext(configRoot)
		if global {
			resolver = awsprofile.Ambient()
		}
		if resolver.HasProfile(profileName) {
			envVars["AWS_PROFILE"] = profileName
		} else if !global {
			awsprofile.WarnOnProfileMismatch(e.warningWriter, resolver, profileName)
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

var _ EnvPrinter = (*AwsEnvPrinter)(nil)
