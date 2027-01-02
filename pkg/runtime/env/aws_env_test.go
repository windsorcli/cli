package env_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	cliconfig "github.com/windsorcli/cli/api/config/v1alpha2"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/env"
)

// =============================================================================
// Test Setup
// =============================================================================

// setupAwsEnvMocks is setupEnvMocks plus an aws block for test-context. Passing a ConfigHandler
// in overrides skips the block.
func setupAwsEnvMocks(t *testing.T, overrides ...*EnvTestMocks) *EnvTestMocks {
	t.Helper()

	mocks := setupEnvMocks(t, overrides...)

	if _, ok := mocks.ConfigHandler.(*config.MockConfigHandler); !ok {
		mocks.ConfigHandler = config.NewMockConfigHandler()
	}

	mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)

	mockConfigHandler.GetConfigRootFunc = func() (string, error) {
		return "/mock/config/root", nil
	}

	loadedConfigs := make(map[string]*cliconfig.Context)
	currentContext := "test-context"

	mockConfigHandler.GetContextFunc = func() string {
		return currentContext
	}

	mockConfigHandler.SetContextFunc = func(context string) error {
		currentContext = context
		return nil
	}

	mockConfigHandler.LoadConfigStringFunc = func(content string) error {
		var cfg struct {
			Contexts map[string]*cliconfig.Context `yaml:"contexts"`
		}
		if err := yaml.Unmarshal([]byte(content), &cfg); err != nil {
			return err
		}
		for name, ctx := range cfg.Contexts {
			if ctx != nil {
				ctxCopy := *ctx
				loadedConfigs[name] = &ctxCopy
			} else {
				loadedConfigs[name] = &cliconfig.Context{}
			}
		}
		return nil
	}

	mockConfigHandler.GetHeaderFunc = func() *cliconfig.Context {
		if ctx, ok := loadedConfigs[currentContext]; ok {
			return ctx
		}
		return &cliconfig.Context{}
	}

	// An injected ConfigHandler keeps whatever config the test gave it.
	if len(overrides) == 0 || overrides[0] == nil || overrides[0].ConfigHandler == nil {
		defaultConfigStr := `
version: v1alpha1
contexts:
  test-context:
    aws:
      profile: default
      region: us-west-2
      endpoint_url: https://aws.endpoint
      s3_hostname: s3.amazonaws.com
      mwaa_endpoint: https://mwaa.endpoint
`

		if err := mocks.ConfigHandler.LoadConfigString(defaultConfigStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
	}

	if err := mocks.ConfigHandler.SetContext("test-context"); err != nil {
		t.Fatalf("Failed to set context: %v", err)
	}

	return mocks
}

// =============================================================================
// Test Public Methods
// =============================================================================

// TestAwsEnv_GetEnvVars covers the env vars in project and global mode, including when AWS_PROFILE
// is held back.
func TestAwsEnv_GetEnvVars(t *testing.T) {
	// withProfile points the config root at a temp dir with the given files in .aws/, so that
	// awsprofile.ForContext can find a real profile.
	withProfile := func(t *testing.T, mocks *EnvTestMocks, configBody, credentialsBody string) string {
		t.Helper()
		root := t.TempDir()
		awsDir := filepath.Join(root, ".aws")
		if err := os.MkdirAll(awsDir, 0755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if configBody != "" {
			if err := os.WriteFile(filepath.Join(awsDir, "config"), []byte(configBody), 0644); err != nil {
				t.Fatalf("write config: %v", err)
			}
		}
		if credentialsBody != "" {
			if err := os.WriteFile(filepath.Join(awsDir, "credentials"), []byte(credentialsBody), 0644); err != nil {
				t.Fatalf("write credentials: %v", err)
			}
		}
		mocks.ConfigHandler.(*config.MockConfigHandler).GetConfigRootFunc = func() (string, error) {
			return root, nil
		}
		return root
	}

	t.Run("EmitsAWSProfileWhenContextHasMatchingProfile", func(t *testing.T) {
		// Given the context's .aws/config contains the [default] profile section
		// that aws.profile resolves to
		mocks := setupAwsEnvMocks(t)
		root := withProfile(t, mocks, "[default]\nregion = us-west-2\n", "")
		subject := env.NewAwsEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		subject.SetShims(mocks.Shims)

		// When GetEnvVars is called
		envVars, err := subject.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then AWS_PROFILE flows alongside the file paths and destination vars
		expected := map[string]string{
			"AWS_PROFILE":                 "default",
			"AWS_REGION":                  "us-west-2",
			"AWS_ENDPOINT_URL":            "https://aws.endpoint",
			"S3_HOSTNAME":                 "s3.amazonaws.com",
			"MWAA_ENDPOINT":               "https://mwaa.endpoint",
			"AWS_CONFIG_FILE":             filepath.ToSlash(filepath.Join(root, ".aws", "config")),
			"AWS_SHARED_CREDENTIALS_FILE": filepath.ToSlash(filepath.Join(root, ".aws", "credentials")),
		}
		if !reflect.DeepEqual(envVars, expected) {
			t.Errorf("GetEnvVars returned %v, want %v", envVars, expected)
		}
	})

	t.Run("OmitsAWSProfileWhenContextHasNoProfile", func(t *testing.T) {
		// Given a project-mode context whose .aws/ is empty (operator has not
		// run `aws configure` yet, or is relying on env-key / IMDS / IRSA creds)
		mocks := setupAwsEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context: {}
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		subject := env.NewAwsEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		subject.SetShims(mocks.Shims)

		// When GetEnvVars is called
		envVars, err := subject.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then file paths still flow (so a future `aws configure` writes into the
		// context), but AWS_PROFILE is suppressed so the AWS SDK's credential
		// chain runs naturally instead of erroring on a missing profile section
		expected := map[string]string{
			"AWS_CONFIG_FILE":             "/mock/config/root/.aws/config",
			"AWS_SHARED_CREDENTIALS_FILE": "/mock/config/root/.aws/credentials",
		}
		if !reflect.DeepEqual(envVars, expected) {
			t.Errorf("GetEnvVars returned %v, want %v", envVars, expected)
		}
	})

	t.Run("ExplicitAWSProfileOverridesContextDefault", func(t *testing.T) {
		// Given an AWS block that pins a specific profile name, and a context
		// .aws/config that defines that profile
		mocks := setupAwsEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    aws:
      profile: shared-ops
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		withProfile(t, mocks, "[profile shared-ops]\nregion = us-east-1\n", "")
		subject := env.NewAwsEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		subject.SetShims(mocks.Shims)

		// When GetEnvVars is called
		envVars, err := subject.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then AWS_PROFILE reflects the override, not the context name
		if got := envVars["AWS_PROFILE"]; got != "shared-ops" {
			t.Errorf("AWS_PROFILE = %q, want %q", got, "shared-ops")
		}
	})

	// withAmbientProfile points AWS_CONFIG_FILE and an empty AWS_SHARED_CREDENTIALS_FILE at temp
	// files, so global-mode tests never see the developer's ~/.aws. An empty configBody means no profile.
	withAmbientProfile := func(t *testing.T, configBody string) {
		t.Helper()
		dir := t.TempDir()
		configPath := filepath.Join(dir, "config")
		credentialsPath := filepath.Join(dir, "credentials")
		if err := os.WriteFile(configPath, []byte(configBody), 0644); err != nil {
			t.Fatalf("write ambient config: %v", err)
		}
		if err := os.WriteFile(credentialsPath, nil, 0644); err != nil {
			t.Fatalf("write ambient credentials: %v", err)
		}
		t.Setenv("AWS_CONFIG_FILE", configPath)
		t.Setenv("AWS_SHARED_CREDENTIALS_FILE", credentialsPath)
	}

	t.Run("GlobalModeDefersToAmbientAWSConfig", func(t *testing.T) {
		// Given an AWS-platform context running in global mode whose named
		// profile is present in the operator's ambient ~/.aws/config (the
		// classic case: operator already ran `aws sso login --profile default`)
		mocks := setupAwsEnvMocks(t)
		mocks.Shell.IsGlobalFunc = func() bool { return true }
		withAmbientProfile(t, "[default]\nregion = us-west-2\n")
		subject := env.NewAwsEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		subject.SetShims(mocks.Shims)

		// When GetEnvVars is called
		envVars, err := subject.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then AWS_CONFIG_FILE / AWS_SHARED_CREDENTIALS_FILE are NOT emitted
		// (the SDK falls through to the operator's ambient ~/.aws/), AWS_PROFILE
		// flows because the ambient config has the section, and the destination
		// vars continue through unchanged
		if _, ok := envVars["AWS_CONFIG_FILE"]; ok {
			t.Errorf("AWS_CONFIG_FILE should not be set in global mode, got %q", envVars["AWS_CONFIG_FILE"])
		}
		if _, ok := envVars["AWS_SHARED_CREDENTIALS_FILE"]; ok {
			t.Errorf("AWS_SHARED_CREDENTIALS_FILE should not be set in global mode, got %q", envVars["AWS_SHARED_CREDENTIALS_FILE"])
		}
		if got := envVars["AWS_PROFILE"]; got != "default" {
			t.Errorf("AWS_PROFILE = %q, want %q (explicit aws.profile override)", got, "default")
		}
		if got := envVars["AWS_REGION"]; got != "us-west-2" {
			t.Errorf("AWS_REGION = %q, want %q", got, "us-west-2")
		}
	})

	t.Run("GlobalModeFallsBackToContextNameForAWSProfile", func(t *testing.T) {
		// Given a context with no aws.profile override, running in global mode,
		// and the operator's ambient config defines [profile test-context]
		mocks := setupAwsEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context: {}
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		mocks.Shell.IsGlobalFunc = func() bool { return true }
		withAmbientProfile(t, "[profile test-context]\nregion = us-east-1\n")
		subject := env.NewAwsEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		subject.SetShims(mocks.Shims)

		// When GetEnvVars is called
		envVars, err := subject.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then AWS_PROFILE flows from the context name so the SDK pins to the
		// matching ambient profile instead of falling through to [default]
		if got := envVars["AWS_PROFILE"]; got != "test-context" {
			t.Errorf("AWS_PROFILE = %q, want %q", got, "test-context")
		}
		if _, ok := envVars["AWS_CONFIG_FILE"]; ok {
			t.Errorf("AWS_CONFIG_FILE should not be set in global mode, got %q", envVars["AWS_CONFIG_FILE"])
		}
		if _, ok := envVars["AWS_SHARED_CREDENTIALS_FILE"]; ok {
			t.Errorf("AWS_SHARED_CREDENTIALS_FILE should not be set in global mode, got %q", envVars["AWS_SHARED_CREDENTIALS_FILE"])
		}
	})

	t.Run("GlobalModeOmitsAWSProfileWhenAmbientLacksProfile", func(t *testing.T) {
		// Given a CI runner in global mode with OIDC-issued env-var credentials
		// and no ~/.aws/config at all. Emitting AWS_PROFILE=<context> in this
		// state pins the AWS CLI at a profile that does not exist, fails with
		// "config profile (X) could not be found", and masks the working
		// ambient credentials behind a misleading auth error.
		mocks := setupAwsEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  aws: {}
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		if err := mocks.ConfigHandler.SetContext("aws"); err != nil {
			t.Fatalf("SetContext: %v", err)
		}
		mocks.Shell.IsGlobalFunc = func() bool { return true }
		// Empty ambient config — the runner has no profile defined anywhere
		withAmbientProfile(t, "")
		subject := env.NewAwsEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		subject.SetShims(mocks.Shims)

		// When GetEnvVars is called
		envVars, err := subject.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then AWS_PROFILE is absent — the SDK falls through to env-var
		// credentials, IMDS, or whatever else the credential chain finds
		if _, ok := envVars["AWS_PROFILE"]; ok {
			t.Errorf("AWS_PROFILE should be absent when ambient config lacks the profile, got %q", envVars["AWS_PROFILE"])
		}
	})

	t.Run("GlobalModeNeverWarnsOnMismatch", func(t *testing.T) {
		// Given global mode with an ambient ~/.aws/config that has unrelated
		// profiles for other projects, but none matching this context — normal
		// in global mode, not evidence of misconfiguration, since the ambient
		// file is shared across every project the operator touches
		mocks := setupAwsEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context: {}
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		mocks.Shell.IsGlobalFunc = func() bool { return true }
		withAmbientProfile(t, "[profile some-other-project]\nregion = us-east-1\n")
		subject := env.NewAwsEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		subject.SetShims(mocks.Shims)
		var stderr bytes.Buffer
		subject.SetWarningWriter(&stderr)

		// When GetEnvVars is called
		envVars, err := subject.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then AWS_PROFILE is absent (unchanged) and no warning is written
		if _, ok := envVars["AWS_PROFILE"]; ok {
			t.Errorf("AWS_PROFILE should be absent, got %q", envVars["AWS_PROFILE"])
		}
		if stderr.Len() != 0 {
			t.Errorf("expected no warning in global mode against the shared ambient config, got %q", stderr.String())
		}
	})

	t.Run("WarnsWhenExpectedProfileMissingButOtherProfileExists", func(t *testing.T) {
		// A bare `aws configure sso` names the profile after the SSO role, so the context's .aws/config
		// has a profile, just not the expected one.
		mocks := setupAwsEnvMocks(t)
		withProfile(t, mocks, "[profile AdministratorAccess-105746947080]\nregion = us-west-2\n", "")
		subject := env.NewAwsEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		subject.SetShims(mocks.Shims)
		var stderr bytes.Buffer
		subject.SetWarningWriter(&stderr)

		// When GetEnvVars is called
		envVars, err := subject.GetEnvVars()
		if err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then AWS_PROFILE is still omitted (unchanged safety behavior) but a
		// warning names both the expected and the actual profile
		if _, ok := envVars["AWS_PROFILE"]; ok {
			t.Errorf("AWS_PROFILE should still be absent, got %q", envVars["AWS_PROFILE"])
		}
		msg := stderr.String()
		if !strings.Contains(msg, `"default"`) {
			t.Errorf("expected warning to name the expected profile, got %q", msg)
		}
		if !strings.Contains(msg, "AdministratorAccess-105746947080") {
			t.Errorf("expected warning to name the actual profile found, got %q", msg)
		}
	})

	t.Run("NoWarningWhenAWSDirEntirelyUnconfigured", func(t *testing.T) {
		// Given a project-mode context whose .aws/ has no profile at all — not a
		// mismatch, just not configured yet, so no warning should fire
		mocks := setupAwsEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context: {}
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		subject := env.NewAwsEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		subject.SetShims(mocks.Shims)
		var stderr bytes.Buffer
		subject.SetWarningWriter(&stderr)

		// When GetEnvVars is called
		if _, err := subject.GetEnvVars(); err != nil {
			t.Fatalf("GetEnvVars returned an error: %v", err)
		}

		// Then no warning is written
		if stderr.Len() != 0 {
			t.Errorf("expected no warning for an unconfigured AWS setup, got %q", stderr.String())
		}
	})

	t.Run("GetConfigRootError", func(t *testing.T) {
		// Given a printer with a config handler that fails to get config root
		mocks := setupAwsEnvMocks(t)
		configStr := `
version: v1alpha1
contexts:
  test-context:
    aws:
      profile: default
`
		if err := mocks.ConfigHandler.LoadConfigString(configStr); err != nil {
			t.Fatalf("Failed to load config: %v", err)
		}
		if err := mocks.ConfigHandler.SetContext("test-context"); err != nil {
			t.Fatalf("Failed to set context: %v", err)
		}

		subject := env.NewAwsEnvPrinter(mocks.Shell, mocks.ConfigHandler)
		subject.SetShims(mocks.Shims)

		mockConfigHandler := mocks.ConfigHandler.(*config.MockConfigHandler)
		mockConfigHandler.GetConfigRootFunc = func() (string, error) {
			return "", fmt.Errorf("error retrieving configuration root directory")
		}

		// When GetEnvVars is called
		_, err := subject.GetEnvVars()

		// Then an error should be returned
		if err == nil {
			t.Error("GetEnvVars did not return an error")
		}
		if !strings.Contains(err.Error(), "error retrieving configuration root directory") {
			t.Errorf("GetEnvVars returned error %v, want error containing 'error retrieving configuration root directory'", err)
		}
	})
}
