// The MockShell is the test double of the Shell interface.
// It provides one function field for each Shell method, which a test sets to control the result.
// A method with no function field set returns zero values, or calls a related mock method.
// Tests use it to simulate command output without running system commands.

package shell

import (
	"fmt"
	"time"
)

// =============================================================================
// Types
// =============================================================================

type MockShell struct {
	DefaultShell
	RenderEnvVarsFunc                   func(envVars map[string]string, export bool) string
	RenderAliasesFunc                   func(aliases map[string]string) string
	GetProjectRootFunc                  func() (string, error)
	ExecFunc                            func(command string, args ...string) (string, error)
	ExecSilentFunc                      func(command string, args ...string) (string, error)
	ExecSilentWithEnvFunc               func(command string, env map[string]string, args ...string) (string, error)
	ExecCaptureWithEnvFunc              func(command string, env map[string]string, args ...string) (string, error)
	ExecSilentWithTimeoutFunc           func(command string, args []string, timeout time.Duration) (string, error)
	ExecSilentWithEnvAndTimeoutFunc     func(command string, env map[string]string, args []string, timeout time.Duration) (string, error)
	ExecSilentWithEnvAndIdleTimeoutFunc func(command string, env map[string]string, args []string, idleTimeout, absoluteTimeout, gracePeriod time.Duration) (string, error)
	ExecProgressFunc                    func(message string, command string, args ...string) (string, error)
	ExecProgressWithEnvFunc             func(message string, command string, env map[string]string, args ...string) (string, error)
	ExecSudoFunc                        func(message string, command string, args ...string) (string, error)
	InstallHookFunc                     func(shellName string) error
	SetVerbosityFunc                    func(verbose bool)
	IsVerboseFunc                       func() bool
	IsGlobalFunc                        func() bool
	AddCurrentDirToTrustedFileFunc      func() error
	CheckTrustedDirectoryFunc           func() error
	UnsetEnvsFunc                       func(envVars []string)
	UnsetAliasFunc                      func(aliases []string)
	WriteResetTokenFunc                 func() (string, error)
	GetSessionTokenFunc                 func() (string, error)
	CheckResetFlagsFunc                 func() (bool, error)
	ResetFunc                           func(...bool)
	RegisterSecretFunc                  func(value string)
	RegisterResolvedSecretFunc          func(value string)
	ScrubSecretsFunc                    func(value string) string
	RegisterSensitiveValueFunc          func(value string)
	HoldsSecretFunc                     func(text string) bool
	ExecCaptureUnscrubbedWithEnvFunc    func(command string, env map[string]string, args ...string) (string, error)
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockShell creates a new instance of MockShell
func NewMockShell() *MockShell {
	mockShell := &MockShell{
		DefaultShell: *NewDefaultShell(),
	}

	return mockShell
}

// RenderEnvVars calls the custom RenderEnvVarsFunc if provided.
func (s *MockShell) RenderEnvVars(envVars map[string]string, export bool) string {
	if s.RenderEnvVarsFunc != nil {
		return s.RenderEnvVarsFunc(envVars, export)
	}
	return ""
}

// RenderAliases calls the custom RenderAliasesFunc if provided.
func (s *MockShell) RenderAliases(aliases map[string]string) string {
	if s.RenderAliasesFunc != nil {
		return s.RenderAliasesFunc(aliases)
	}
	return ""
}

// GetProjectRoot calls the custom GetProjectRootFunc if provided.
func (s *MockShell) GetProjectRoot() (string, error) {
	if s.GetProjectRootFunc != nil {
		return s.GetProjectRootFunc()
	}
	return "", nil
}

// Exec calls the custom ExecFunc if provided.
func (s *MockShell) Exec(command string, args ...string) (string, error) {
	if s.ExecFunc != nil {
		return s.ExecFunc(command, args...)
	}
	return "", nil
}

// ExecSilent calls the custom ExecSilentFunc if provided.
func (s *MockShell) ExecSilent(command string, args ...string) (string, error) {
	if s.ExecSilentFunc != nil {
		return s.ExecSilentFunc(command, args...)
	}
	return "", nil
}

// ExecSilentWithEnv calls the custom ExecSilentWithEnvFunc if provided, otherwise delegates to ExecSilent.
func (s *MockShell) ExecSilentWithEnv(command string, env map[string]string, args ...string) (string, error) {
	if s.ExecSilentWithEnvFunc != nil {
		return s.ExecSilentWithEnvFunc(command, env, args...)
	}
	return s.ExecSilent(command, args...)
}

// ExecCaptureWithEnv calls the custom ExecCaptureWithEnvFunc if provided, otherwise delegates to
// ExecSilentWithEnv.
func (s *MockShell) ExecCaptureWithEnv(command string, env map[string]string, args ...string) (string, error) {
	if s.ExecCaptureWithEnvFunc != nil {
		return s.ExecCaptureWithEnvFunc(command, env, args...)
	}
	return s.ExecSilentWithEnv(command, env, args...)
}

// ExecSilentWithTimeout calls the custom ExecSilentWithTimeoutFunc if provided, otherwise delegates to ExecSilent.
func (s *MockShell) ExecSilentWithTimeout(command string, args []string, timeout time.Duration) (string, error) {
	if s.ExecSilentWithTimeoutFunc != nil {
		return s.ExecSilentWithTimeoutFunc(command, args, timeout)
	}
	return s.ExecSilent(command, args...)
}

// ExecSilentWithEnvAndTimeout calls the custom ExecSilentWithEnvAndTimeoutFunc if provided.
// Falls back to ExecSilentWithEnvFunc (then ExecSilentWithTimeoutFunc, then ExecSilent) so
// existing tests that only stub one of the simpler variants keep working.
func (s *MockShell) ExecSilentWithEnvAndTimeout(command string, env map[string]string, args []string, timeout time.Duration) (string, error) {
	if s.ExecSilentWithEnvAndTimeoutFunc != nil {
		return s.ExecSilentWithEnvAndTimeoutFunc(command, env, args, timeout)
	}
	if s.ExecSilentWithEnvFunc != nil {
		return s.ExecSilentWithEnvFunc(command, env, args...)
	}
	if s.ExecSilentWithTimeoutFunc != nil {
		return s.ExecSilentWithTimeoutFunc(command, args, timeout)
	}
	return s.ExecSilent(command, args...)
}

// ExecSilentWithEnvAndIdleTimeout calls the custom ExecSilentWithEnvAndIdleTimeoutFunc if
// provided. Falls back to ExecSilentWithEnvAndTimeout, reusing idleTimeout as its flat timeout
// and ignoring absoluteTimeout and gracePeriod, so existing tests that stub a simpler variant
// keep working.
func (s *MockShell) ExecSilentWithEnvAndIdleTimeout(command string, env map[string]string, args []string, idleTimeout, absoluteTimeout, gracePeriod time.Duration) (string, error) {
	if s.ExecSilentWithEnvAndIdleTimeoutFunc != nil {
		return s.ExecSilentWithEnvAndIdleTimeoutFunc(command, env, args, idleTimeout, absoluteTimeout, gracePeriod)
	}
	return s.ExecSilentWithEnvAndTimeout(command, env, args, idleTimeout)
}

// ExecProgress calls the custom ExecProgressFunc if provided.
func (s *MockShell) ExecProgress(message string, command string, args ...string) (string, error) {
	if s.ExecProgressFunc != nil {
		return s.ExecProgressFunc(message, command, args...)
	}
	return "", nil
}

// ExecProgressWithEnv calls the custom ExecProgressWithEnvFunc if provided,
// otherwise falls back to ExecProgressFunc to preserve existing tests.
func (s *MockShell) ExecProgressWithEnv(message string, command string, env map[string]string, args ...string) (string, error) {
	if s.ExecProgressWithEnvFunc != nil {
		return s.ExecProgressWithEnvFunc(message, command, env, args...)
	}
	if s.ExecProgressFunc != nil {
		return s.ExecProgressFunc(message, command, args...)
	}
	return "", nil
}

// ExecSudo calls the custom ExecSudoFunc if provided.
func (s *MockShell) ExecSudo(message string, command string, args ...string) (string, error) {
	if s.ExecSudoFunc != nil {
		return s.ExecSudoFunc(message, command, args...)
	}
	return "", nil
}

// InstallHook calls the custom InstallHook if provided.
func (s *MockShell) InstallHook(shellName string) error {
	if s.InstallHookFunc != nil {
		return s.InstallHookFunc(shellName)
	}
	return nil
}

// SetVerbosity calls the custom SetVerbosityFunc if provided.
func (s *MockShell) SetVerbosity(verbose bool) {
	if s.SetVerbosityFunc != nil {
		s.SetVerbosityFunc(verbose)
	}
}

// IsVerbose calls the custom IsVerboseFunc if provided.
func (s *MockShell) IsVerbose() bool {
	if s.IsVerboseFunc != nil {
		return s.IsVerboseFunc()
	}
	return false
}

// IsGlobal calls the custom IsGlobalFunc if provided.
func (s *MockShell) IsGlobal() bool {
	if s.IsGlobalFunc != nil {
		return s.IsGlobalFunc()
	}
	return false
}

// AddCurrentDirToTrustedFile calls the custom AddCurrentDirToTrustedFileFunc if provided.
func (s *MockShell) AddCurrentDirToTrustedFile() error {
	if s.AddCurrentDirToTrustedFileFunc != nil {
		return s.AddCurrentDirToTrustedFileFunc()
	}
	return nil
}

// CheckTrustedDirectory calls the custom CheckTrustedDirectoryFunc if provided.
func (s *MockShell) CheckTrustedDirectory() error {
	if s.CheckTrustedDirectoryFunc != nil {
		return s.CheckTrustedDirectoryFunc()
	}
	return nil
}

// UnsetEnvs calls the custom UnsetEnvsFunc if provided.
func (s *MockShell) UnsetEnvs(envVars []string) {
	if s.UnsetEnvsFunc != nil {
		s.UnsetEnvsFunc(envVars)
	}
}

// UnsetAlias calls the custom UnsetAliasFunc if provided.
func (s *MockShell) UnsetAlias(aliases []string) {
	if s.UnsetAliasFunc != nil {
		s.UnsetAliasFunc(aliases)
	}
}

// WriteResetToken writes a reset token file
func (s *MockShell) WriteResetToken() (string, error) {
	if s.WriteResetTokenFunc != nil {
		return s.WriteResetTokenFunc()
	}
	return "", fmt.Errorf("WriteResetToken not implemented")
}

// GetSessionToken retrieves or generates a session token
func (s *MockShell) GetSessionToken() (string, error) {
	if s.GetSessionTokenFunc != nil {
		return s.GetSessionTokenFunc()
	}
	return "", fmt.Errorf("GetSessionToken not implemented")
}

// CheckResetFlags checks if a reset signal file exists for the current session
func (s *MockShell) CheckResetFlags() (bool, error) {
	if s.CheckResetFlagsFunc != nil {
		return s.CheckResetFlagsFunc()
	}
	return false, nil
}

// Reset calls the custom ResetFunc if provided.
func (s *MockShell) Reset(quiet ...bool) {
	if s.ResetFunc != nil {
		s.ResetFunc(quiet...)
	}
}

// RegisterSecret calls the custom RegisterSecretFunc if provided.
func (s *MockShell) RegisterSecret(value string) {
	if s.RegisterSecretFunc != nil {
		s.RegisterSecretFunc(value)
	}
}

// RegisterResolvedSecret calls the custom RegisterResolvedSecretFunc if provided.
func (s *MockShell) RegisterResolvedSecret(value string) {
	if s.RegisterResolvedSecretFunc != nil {
		s.RegisterResolvedSecretFunc(value)
	}
}

// ScrubSecrets calls the custom ScrubSecretsFunc if provided. Otherwise it returns value unchanged.
func (s *MockShell) ScrubSecrets(value string) string {
	if s.ScrubSecretsFunc != nil {
		return s.ScrubSecretsFunc(value)
	}
	return value
}

// RegisterSensitiveValue calls the custom RegisterSensitiveValueFunc if provided.
func (s *MockShell) RegisterSensitiveValue(value string) {
	if s.RegisterSensitiveValueFunc != nil {
		s.RegisterSensitiveValueFunc(value)
	}
}

// HoldsSecret calls the custom HoldsSecretFunc if provided. Otherwise it reports whether ScrubSecrets changes the text.
func (s *MockShell) HoldsSecret(text string) bool {
	if s.HoldsSecretFunc != nil {
		return s.HoldsSecretFunc(text)
	}
	return s.ScrubSecrets(text) != text
}

// ExecCaptureUnscrubbedWithEnv calls the custom ExecCaptureUnscrubbedWithEnvFunc if provided.
// Otherwise it calls ExecCaptureWithEnv, so one function can answer both.
func (s *MockShell) ExecCaptureUnscrubbedWithEnv(command string, env map[string]string, args ...string) (string, error) {
	if s.ExecCaptureUnscrubbedWithEnvFunc != nil {
		return s.ExecCaptureUnscrubbedWithEnvFunc(command, env, args...)
	}
	return s.ExecCaptureWithEnv(command, env, args...)
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Ensure MockShell implements the Shell interface
var _ Shell = (*MockShell)(nil)
