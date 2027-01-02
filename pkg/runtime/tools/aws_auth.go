// AWS preflight for BaseToolsManager: aws CLI version, an STS credential probe and the login hint.
// In project mode the probe is pinned to the context's .aws/ files. With ambient SDK credentials and
// no aws CLI installed, the check passes without probing anything.

package tools

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/runtime/internal/awsprofile"
)

// =============================================================================
// Constants
// =============================================================================

// awsProfile* are the kinds of profile found in an AWS config file. awsProfileNone also covers an
// unreadable file, a missing profile and a profile with no SSO or access key settings in that file.
const (
	awsProfileNone awsProfileState = iota
	awsProfileSSO
	awsProfileKeys
)

// =============================================================================
// Types
// =============================================================================

// awsProfileState classifies a profile so awsAuthError can pick its hint.
type awsProfileState int

// =============================================================================
// Private Methods
// =============================================================================

// awsEnabled reports whether the context uses AWS: platform is "aws" or there's an aws config block.
func (t *BaseToolsManager) awsEnabled() bool {
	platform := t.configHandler.GetString("platform")
	if platform == "aws" {
		return true
	}
	cfg := t.configHandler.GetHeader()
	return cfg != nil && cfg.AWS != nil
}

// checkAWSAuth checks the aws CLI version and runs sts get-caller-identity. With ambient credentials
// and no CLI it returns nil. Any STS failure, a network error or IAM denial included, is replaced by
// the login hint from awsAuthError and the CLI output is dropped.
func (t *BaseToolsManager) checkAWSAuth() error {
	if t.hasAmbientAWSCredentials() {
		if _, err := t.shims.LookPath("aws"); err != nil {
			return nil
		}
	}
	if err := t.checkAWSBinary(); err != nil {
		return err
	}
	env, err := t.awsContextEnv()
	if err != nil {
		return werror.Wrap(err, "cannot resolve context-scoped AWS env for credential check")
	}
	if _, err := t.shell.ExecSilentWithEnvAndTimeout("aws", env, []string{"sts", "get-caller-identity"}, 10*time.Second); err != nil {
		return t.awsAuthError()
	}
	return nil
}

// awsContextEnv returns the env for the aws CLI: the context's .aws/ file paths in project mode, and
// AWS_PROFILE (aws.profile, else the context name) only if that profile exists, so a missing one
// doesn't break the SDK credential chain. Returns a nil map when there's nothing to set.
func (t *BaseToolsManager) awsContextEnv() (map[string]string, error) {
	env := map[string]string{}
	global := t.shell.IsGlobal()
	var configRoot string
	if !global {
		root, err := t.configHandler.GetConfigRoot()
		if err != nil {
			return nil, err
		}
		configRoot = root
		awsConfigDir := filepath.Join(configRoot, ".aws")
		env["AWS_CONFIG_FILE"] = filepath.ToSlash(filepath.Join(awsConfigDir, "config"))
		env["AWS_SHARED_CREDENTIALS_FILE"] = filepath.ToSlash(filepath.Join(awsConfigDir, "credentials"))
	}

	cfg := t.configHandler.GetHeader()
	profileName := ""
	if cfg != nil && cfg.AWS != nil && cfg.AWS.Profile != nil {
		profileName = *cfg.AWS.Profile
	}
	if profileName == "" {
		profileName = t.configHandler.GetContext()
	}
	if profileName != "" {
		resolver := awsprofile.ForContext(configRoot)
		if global {
			resolver = awsprofile.Ambient()
		}
		if resolver.HasProfile(profileName) {
			env["AWS_PROFILE"] = profileName
		}
	}

	if len(env) == 0 {
		return nil, nil
	}
	return env, nil
}

// checkAWSBinary checks that the aws CLI is on PATH and meets the minimum version.
func (t *BaseToolsManager) checkAWSBinary() error {
	if _, err := t.shims.LookPath("aws"); err != nil {
		return missingToolError("aws")
	}

	out, err := t.shell.ExecSilentWithTimeout("aws", []string{"--version"}, 10*time.Second)
	if err != nil {
		return werror.Wrap(err, "aws --version failed")
	}
	version := extractVersion(out)
	if version == "" {
		return fmt.Errorf("failed to extract aws CLI version")
	}
	if compareVersion(version, constants.MinimumVersionAWS) < 0 {
		return outdatedToolError("aws", version)
	}

	return nil
}

// awsAuthError builds the credential failure error, hinting by what the AWS config file says about
// the profile: SSO, access keys or neither. It doesn't read the credentials file. In project mode the
// command gets an env prefix for the context's .aws/ unless the env already points there.
func (t *BaseToolsManager) awsAuthError() error {
	ctx := t.configHandler.GetContext()
	profile := ctx
	cfg := t.configHandler.GetHeader()
	if cfg != nil && cfg.AWS != nil && cfg.AWS.Profile != nil && *cfg.AWS.Profile != "" {
		profile = *cfg.AWS.Profile
	}
	if t.shell.IsGlobal() {
		state := t.detectAWSProfileState(t.ambientAWSConfigPath(), profile)
		switch state {
		case awsProfileSSO:
			return awsSSOExpiredError(profile, "")
		case awsProfileKeys:
			return awsKeysRejectedError(profile, "")
		default:
			return awsNoCredentialsError(fmt.Sprintf("profile %q", profile), profile, "")
		}
	}
	configRoot, err := t.configHandler.GetConfigRoot()
	if err != nil || configRoot == "" {
		return awsNoCredentialsError(fmt.Sprintf("context %q", ctx), profile, "")
	}
	awsConfigPath := filepath.Join(configRoot, ".aws", "config")
	awsCredentialsPath := filepath.Join(configRoot, ".aws", "credentials")
	prefix := ""
	if !t.awsEnvPointsAtContext(awsConfigPath, awsCredentialsPath) {
		prefix = awsEnvPrefix(configRoot)
	}
	state := t.detectAWSProfileState(awsConfigPath, profile)
	switch state {
	case awsProfileSSO:
		return awsSSOExpiredError(profile, prefix)
	case awsProfileKeys:
		return awsKeysRejectedError(profile, prefix)
	default:
		return awsNoCredentialsError(fmt.Sprintf("context %q", ctx), profile, prefix)
	}
}

// detectAWSProfileState classifies the profile in the AWS config file at path. The first SSO or
// access key setting in its section decides. An unreadable file or no match is awsProfileNone.
func (t *BaseToolsManager) detectAWSProfileState(path, profileName string) awsProfileState {
	data, err := t.shims.ReadFile(path)
	if err != nil {
		return awsProfileNone
	}
	var wantedHeader string
	if profileName == "default" {
		wantedHeader = "[default]"
	} else {
		wantedHeader = "[profile " + profileName + "]"
	}
	inSection := false
	for rawLine := range strings.SplitSeq(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inSection = line == wantedHeader
			continue
		}
		if !inSection {
			continue
		}
		key := strings.TrimSpace(strings.SplitN(line, "=", 2)[0])
		switch key {
		case "sso_session", "sso_start_url", "sso_account_id":
			return awsProfileSSO
		case "aws_access_key_id":
			return awsProfileKeys
		}
	}
	return awsProfileNone
}

// hasAmbientAWSCredentials reports whether the env has IRSA (token file and role ARN, both needed),
// container credentials or a static key pair. Profiles and instance metadata aren't detected.
func (t *BaseToolsManager) hasAmbientAWSCredentials() bool {
	if t.shims.Getenv("AWS_WEB_IDENTITY_TOKEN_FILE") != "" && t.shims.Getenv("AWS_ROLE_ARN") != "" {
		return true
	}
	if t.shims.Getenv("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI") != "" {
		return true
	}
	if t.shims.Getenv("AWS_CONTAINER_CREDENTIALS_FULL_URI") != "" {
		return true
	}
	if t.shims.Getenv("AWS_ACCESS_KEY_ID") != "" && t.shims.Getenv("AWS_SECRET_ACCESS_KEY") != "" {
		return true
	}
	return false
}

// ambientAWSConfigPath returns AWS_CONFIG_FILE, else ~/.aws/config. Returns "" if the home directory
// can't be resolved, which the hint then treats as no profile.
func (t *BaseToolsManager) ambientAWSConfigPath() string {
	if cf := t.shims.Getenv("AWS_CONFIG_FILE"); cf != "" {
		return cf
	}
	home, err := t.shims.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".aws", "config")
}

// awsEnvPointsAtContext reports whether both AWS file variables point at the context's files. A
// partial match is false, so a suggested aws command can't write credentials somewhere else.
func (t *BaseToolsManager) awsEnvPointsAtContext(configPath, credentialsPath string) bool {
	cf := t.shims.Getenv("AWS_CONFIG_FILE")
	sf := t.shims.Getenv("AWS_SHARED_CREDENTIALS_FILE")
	if cf == "" || sf == "" {
		return false
	}
	return filepath.ToSlash(cf) == filepath.ToSlash(configPath) &&
		filepath.ToSlash(sf) == filepath.ToSlash(credentialsPath)
}

// =============================================================================
// Helpers
// =============================================================================

// awsSSOExpiredError suggests aws sso login for an SSO profile whose session has probably expired.
// prefix is the env assignment for the context's files, or empty.
func awsSSOExpiredError(profile, prefix string) error {
	return werror.New(fmt.Sprintf("The AWS SSO session for profile %q has likely expired.", profile),
		fmt.Sprintf("Run '%saws sso login --profile %s'.", prefix, profile), nil)
}

// awsKeysRejectedError suggests rotating the access keys of a profile that failed the STS probe.
// prefix is the env assignment for the context's files, or empty.
func awsKeysRejectedError(profile, prefix string) error {
	return werror.New(fmt.Sprintf("STS rejected the AWS access keys for profile %q.", profile),
		fmt.Sprintf("Verify or rotate the keys with '%saws configure --profile %s'.", prefix, profile), nil)
}

// awsNoCredentialsError offers both SSO and access key setup, since we can't tell which the user
// wants. subject names the profile or context in the message.
func awsNoCredentialsError(subject, profile, prefix string) error {
	return werror.New(fmt.Sprintf("No AWS credentials are configured for %s.", subject),
		fmt.Sprintf("Run '%saws configure sso --profile %s' for SSO, or '%saws configure --profile %s' for access keys.", prefix, profile, prefix, profile), nil)
}

// awsEnvPrefix returns the POSIX shell assignments, with a trailing space, that point an aws command
// at the context's .aws/ directory. Paths are quoted to survive spaces.
func awsEnvPrefix(configRoot string) string {
	awsConfigDir := filepath.Join(configRoot, ".aws")
	return fmt.Sprintf("AWS_CONFIG_FILE=%q AWS_SHARED_CREDENTIALS_FILE=%q ",
		filepath.ToSlash(filepath.Join(awsConfigDir, "config")),
		filepath.ToSlash(filepath.Join(awsConfigDir, "credentials")),
	)
}
