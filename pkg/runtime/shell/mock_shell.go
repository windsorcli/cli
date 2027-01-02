// The MockShell is the Shell test double, with a Func field per interface method. Check a
// method's fallback before relying on it. Methods MockShell doesn't define run the real DefaultShell.

package shell

import (
	"fmt"
	"time"
)

// =============================================================================
// Types
// =============================================================================

// MockShell is a Shell whose methods call the matching Func field.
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
}

// =============================================================================
// Constructor
// =============================================================================

// NewMockShell returns a MockShell with a real DefaultShell embedded and no Funcs set.
func NewMockShell() *MockShell {
	mockShell := &MockShell{
		DefaultShell: *NewDefaultShell(),
	}

	return mockShell
}

// RenderEnvVars calls RenderEnvVarsFunc, or returns "".
func (s *MockShell) RenderEnvVars(envVars map[string]string, export bool) string {
	if s.RenderEnvVarsFunc != nil {
		return s.RenderEnvVarsFunc(envVars, export)
	}
	return ""
}

// RenderAliases calls RenderAliasesFunc, or returns "".
func (s *MockShell) RenderAliases(aliases map[string]string) string {
	if s.RenderAliasesFunc != nil {
		return s.RenderAliasesFunc(aliases)
	}
	return ""
}

// GetProjectRoot calls GetProjectRootFunc, or returns "" and no error.
func (s *MockShell) GetProjectRoot() (string, error) {
	if s.GetProjectRootFunc != nil {
		return s.GetProjectRootFunc()
	}
	return "", nil
}

// Exec calls ExecFunc, or returns "" and no error.
func (s *MockShell) Exec(command string, args ...string) (string, error) {
	if s.ExecFunc != nil {
		return s.ExecFunc(command, args...)
	}
	return "", nil
}

// ExecSilent calls ExecSilentFunc, or returns "" and no error.
func (s *MockShell) ExecSilent(command string, args ...string) (string, error) {
	if s.ExecSilentFunc != nil {
		return s.ExecSilentFunc(command, args...)
	}
	return "", nil
}

// ExecSilentWithEnv calls ExecSilentWithEnvFunc, or ExecSilent, which drops env.
func (s *MockShell) ExecSilentWithEnv(command string, env map[string]string, args ...string) (string, error) {
	if s.ExecSilentWithEnvFunc != nil {
		return s.ExecSilentWithEnvFunc(command, env, args...)
	}
	return s.ExecSilent(command, args...)
}

// ExecCaptureWithEnv calls ExecCaptureWithEnvFunc, or ExecSilentWithEnv.
func (s *MockShell) ExecCaptureWithEnv(command string, env map[string]string, args ...string) (string, error) {
	if s.ExecCaptureWithEnvFunc != nil {
		return s.ExecCaptureWithEnvFunc(command, env, args...)
	}
	return s.ExecSilentWithEnv(command, env, args...)
}

// ExecSilentWithTimeout calls ExecSilentWithTimeoutFunc, or ExecSilent, which drops timeout.
func (s *MockShell) ExecSilentWithTimeout(command string, args []string, timeout time.Duration) (string, error) {
	if s.ExecSilentWithTimeoutFunc != nil {
		return s.ExecSilentWithTimeoutFunc(command, args, timeout)
	}
	return s.ExecSilent(command, args...)
}

// ExecSilentWithEnvAndTimeout calls its Func, else ExecSilentWithEnvFunc, else
// ExecSilentWithTimeoutFunc, else ExecSilent, so stubbing a simpler variant is enough.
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

// ExecSilentWithEnvAndIdleTimeout calls its Func, or ExecSilentWithEnvAndTimeout with idleTimeout
// as the flat timeout. That fallback drops absoluteTimeout and gracePeriod.
func (s *MockShell) ExecSilentWithEnvAndIdleTimeout(command string, env map[string]string, args []string, idleTimeout, absoluteTimeout, gracePeriod time.Duration) (string, error) {
	if s.ExecSilentWithEnvAndIdleTimeoutFunc != nil {
		return s.ExecSilentWithEnvAndIdleTimeoutFunc(command, env, args, idleTimeout, absoluteTimeout, gracePeriod)
	}
	return s.ExecSilentWithEnvAndTimeout(command, env, args, idleTimeout)
}

// ExecProgress calls ExecProgressFunc, or returns "" and no error.
func (s *MockShell) ExecProgress(message string, command string, args ...string) (string, error) {
	if s.ExecProgressFunc != nil {
		return s.ExecProgressFunc(message, command, args...)
	}
	return "", nil
}

// ExecProgressWithEnv calls ExecProgressWithEnvFunc, else ExecProgressFunc, which drops env, else
// returns "".
func (s *MockShell) ExecProgressWithEnv(message string, command string, env map[string]string, args ...string) (string, error) {
	if s.ExecProgressWithEnvFunc != nil {
		return s.ExecProgressWithEnvFunc(message, command, env, args...)
	}
	if s.ExecProgressFunc != nil {
		return s.ExecProgressFunc(message, command, args...)
	}
	return "", nil
}

// ExecSudo calls ExecSudoFunc, or returns "" and no error.
func (s *MockShell) ExecSudo(message string, command string, args ...string) (string, error) {
	if s.ExecSudoFunc != nil {
		return s.ExecSudoFunc(message, command, args...)
	}
	return "", nil
}

// InstallHook calls InstallHookFunc, or returns nil.
func (s *MockShell) InstallHook(shellName string) error {
	if s.InstallHookFunc != nil {
		return s.InstallHookFunc(shellName)
	}
	return nil
}

// SetVerbosity calls SetVerbosityFunc, or does nothing.
func (s *MockShell) SetVerbosity(verbose bool) {
	if s.SetVerbosityFunc != nil {
		s.SetVerbosityFunc(verbose)
	}
}

// IsVerbose calls IsVerboseFunc, or returns false.
func (s *MockShell) IsVerbose() bool {
	if s.IsVerboseFunc != nil {
		return s.IsVerboseFunc()
	}
	return false
}

// IsGlobal calls IsGlobalFunc, or returns false.
func (s *MockShell) IsGlobal() bool {
	if s.IsGlobalFunc != nil {
		return s.IsGlobalFunc()
	}
	return false
}

// AddCurrentDirToTrustedFile calls AddCurrentDirToTrustedFileFunc, or returns nil.
func (s *MockShell) AddCurrentDirToTrustedFile() error {
	if s.AddCurrentDirToTrustedFileFunc != nil {
		return s.AddCurrentDirToTrustedFileFunc()
	}
	return nil
}

// CheckTrustedDirectory calls CheckTrustedDirectoryFunc, or returns nil.
func (s *MockShell) CheckTrustedDirectory() error {
	if s.CheckTrustedDirectoryFunc != nil {
		return s.CheckTrustedDirectoryFunc()
	}
	return nil
}

// UnsetEnvs calls UnsetEnvsFunc, or does nothing.
func (s *MockShell) UnsetEnvs(envVars []string) {
	if s.UnsetEnvsFunc != nil {
		s.UnsetEnvsFunc(envVars)
	}
}

// UnsetAlias calls UnsetAliasFunc, or does nothing.
func (s *MockShell) UnsetAlias(aliases []string) {
	if s.UnsetAliasFunc != nil {
		s.UnsetAliasFunc(aliases)
	}
}

// WriteResetToken calls WriteResetTokenFunc, or returns a "not implemented" error.
func (s *MockShell) WriteResetToken() (string, error) {
	if s.WriteResetTokenFunc != nil {
		return s.WriteResetTokenFunc()
	}
	return "", fmt.Errorf("WriteResetToken not implemented")
}

// GetSessionToken calls GetSessionTokenFunc, or returns a "not implemented" error.
func (s *MockShell) GetSessionToken() (string, error) {
	if s.GetSessionTokenFunc != nil {
		return s.GetSessionTokenFunc()
	}
	return "", fmt.Errorf("GetSessionToken not implemented")
}

// CheckResetFlags calls CheckResetFlagsFunc, or returns false and no error.
func (s *MockShell) CheckResetFlags() (bool, error) {
	if s.CheckResetFlagsFunc != nil {
		return s.CheckResetFlagsFunc()
	}
	return false, nil
}

// Reset calls ResetFunc, or does nothing.
func (s *MockShell) Reset(quiet ...bool) {
	if s.ResetFunc != nil {
		s.ResetFunc(quiet...)
	}
}

// RegisterSecret calls RegisterSecretFunc, or does nothing.
func (s *MockShell) RegisterSecret(value string) {
	if s.RegisterSecretFunc != nil {
		s.RegisterSecretFunc(value)
	}
}

// RegisterResolvedSecret calls RegisterResolvedSecretFunc, or does nothing.
func (s *MockShell) RegisterResolvedSecret(value string) {
	if s.RegisterResolvedSecretFunc != nil {
		s.RegisterResolvedSecretFunc(value)
	}
}

// ScrubSecrets calls ScrubSecretsFunc, or returns value unchanged.
func (s *MockShell) ScrubSecrets(value string) string {
	if s.ScrubSecretsFunc != nil {
		return s.ScrubSecretsFunc(value)
	}
	return value
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Ensure MockShell implements the Shell interface
var _ Shell = (*MockShell)(nil)
