// GCP preflight for BaseToolsManager: gcloud version, an application-default credential probe and the
// login hint. In project mode the probe uses the context's .gcp/gcloud dir, unless
// GOOGLE_APPLICATION_CREDENTIALS is set, when it inherits the env. gcloud is required either way.

package tools

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
)

// =============================================================================
// Private Methods
// =============================================================================

// gcpEnabled reports whether the context uses GCP: platform is "gcp" or there's a gcp config block.
func (t *BaseToolsManager) gcpEnabled() bool {
	platform := t.configHandler.GetString("platform")
	if platform == "gcp" {
		return true
	}
	cfg := t.configHandler.GetHeader()
	return cfg != nil && cfg.GCP != nil
}

// checkGCPAuth mints an application-default token, so revoked credentials fail here and not at apply.
// gcloud is required even with ambient credentials, as GKE auth and terraform teardown shell out to
// it. Any probe failure becomes the login hint and the output is dropped.
func (t *BaseToolsManager) checkGCPAuth() error {
	if err := t.checkGCPBinary(); err != nil {
		return err
	}
	env, err := t.gcpContextEnv()
	if err != nil {
		return werror.Wrap(err, "cannot resolve context-scoped GCP env for credential check")
	}
	if _, err := t.shell.ExecSilentWithEnvAndTimeout("gcloud", env, []string{"auth", "application-default", "print-access-token"}, 10*time.Second); err != nil {
		return t.gcpAuthError()
	}
	return nil
}

// gcpContextEnv returns CLOUDSDK_CONFIG pointing at the context's .gcp/gcloud dir. Returns nil in
// global mode, and with ambient credentials so the native chain isn't masked.
func (t *BaseToolsManager) gcpContextEnv() (map[string]string, error) {
	if t.hasAmbientGCPCredentials() {
		return nil, nil
	}
	if t.shell.IsGlobal() {
		return nil, nil
	}
	configRoot, err := t.configHandler.GetConfigRoot()
	if err != nil {
		return nil, err
	}
	gcloudConfigDir := filepath.Join(configRoot, ".gcp", "gcloud")
	return map[string]string{
		"CLOUDSDK_CONFIG": filepath.ToSlash(gcloudConfigDir),
	}, nil
}

// checkGCPBinary checks that gcloud is on PATH and meets the minimum version.
func (t *BaseToolsManager) checkGCPBinary() error {
	if _, err := t.shims.LookPath("gcloud"); err != nil {
		return missingToolError("gcloud")
	}

	out, err := t.shell.ExecSilentWithTimeout("gcloud", []string{"--version"}, 10*time.Second)
	if err != nil {
		return werror.Wrap(err, "gcloud --version failed")
	}
	version := extractVersion(out)
	if version == "" {
		return fmt.Errorf("failed to extract gcloud CLI version")
	}
	if compareVersion(version, constants.MinimumVersionGCP) < 0 {
		return outdatedToolError("gcloud", version)
	}

	return nil
}

// gcpAuthError builds the credential failure error with the application-default login hint. In project
// mode it adds a CLOUDSDK_CONFIG prefix unless the env already points at the context's dir.
func (t *BaseToolsManager) gcpAuthError() error {
	if t.shell.IsGlobal() {
		return werror.New("The GCP application-default credentials have likely expired or are not set up.", "Run 'gcloud auth application-default login'.", nil)
	}
	configRoot, err := t.configHandler.GetConfigRoot()
	if err != nil || configRoot == "" {
		return werror.New("The GCP application-default credentials have likely expired or are not set up.", "Run 'gcloud auth application-default login'.", nil)
	}
	gcloudConfigDir := filepath.Join(configRoot, ".gcp", "gcloud")
	prefix := ""
	if !t.gcpEnvPointsAtContext(gcloudConfigDir) {
		prefix = fmt.Sprintf("CLOUDSDK_CONFIG=%q ", filepath.ToSlash(gcloudConfigDir))
	}
	return werror.New(fmt.Sprintf("The GCP application-default credentials for context %q have likely expired or are not set up.", t.configHandler.GetContext()),
		fmt.Sprintf("Run '%sgcloud auth application-default login'.", prefix), nil)
}

// hasAmbientGCPCredentials reports whether GOOGLE_APPLICATION_CREDENTIALS is set. Metadata server
// identity has no env signal, so it isn't detected.
func (t *BaseToolsManager) hasAmbientGCPCredentials() bool {
	return t.shims.Getenv("GOOGLE_APPLICATION_CREDENTIALS") != ""
}

// gcpEnvPointsAtContext reports whether CLOUDSDK_CONFIG is configDir.
func (t *BaseToolsManager) gcpEnvPointsAtContext(configDir string) bool {
	cd := t.shims.Getenv("CLOUDSDK_CONFIG")
	if cd == "" {
		return false
	}
	return filepath.ToSlash(cd) == filepath.ToSlash(configDir)
}
