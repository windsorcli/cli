// The Shell is the Windsor CLI's interface to command execution, project root lookup, trust checks,
// session tokens, and env rendering. Platform files supply the Unix and PowerShell syntax.

package shell

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// =============================================================================
// Constants
// =============================================================================

// MaxFolderSearchDepth is how many parents GetProjectRoot, EnsureGitRepository, and
// EnsureProjectAnchor walk up.
const MaxFolderSearchDepth = 10

// envNamePattern matches the env var names that every supported shell can assign.
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// aliasNamePattern matches the alias names that the alias commands can write without quotes.
var aliasNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// =============================================================================
// Types
// =============================================================================

// DefaultShell is the default Shell.
type DefaultShell struct {
	Shell
	projectRoot  string
	global       bool
	verbose      bool
	sessionToken string
	shims        *Shims
	secrets      []string
	secretsMu    sync.Mutex
}

// =============================================================================
// Interfaces
// =============================================================================

// Shell defines the shell operations.
type Shell interface {
	SetVerbosity(verbose bool)
	IsVerbose() bool
	IsGlobal() bool
	RenderEnvVars(envVars map[string]string, export bool) string
	RenderAliases(aliases map[string]string) string
	GetProjectRoot() (string, error)
	Exec(command string, args ...string) (string, error)
	ExecSilent(command string, args ...string) (string, error)
	ExecSilentWithEnv(command string, env map[string]string, args ...string) (string, error)
	ExecCaptureWithEnv(command string, env map[string]string, args ...string) (string, error)
	ExecSilentWithTimeout(command string, args []string, timeout time.Duration) (string, error)
	ExecSilentWithEnvAndTimeout(command string, env map[string]string, args []string, timeout time.Duration) (string, error)
	ExecSilentWithEnvAndIdleTimeout(command string, env map[string]string, args []string, idleTimeout, absoluteTimeout, gracePeriod time.Duration) (string, error)
	ExecSudo(message string, command string, args ...string) (string, error)
	ExecProgress(message string, command string, args ...string) (string, error)
	ExecProgressWithEnv(message string, command string, env map[string]string, args ...string) (string, error)
	InstallHook(shellName string) error
	AddCurrentDirToTrustedFile() error
	CheckTrustedDirectory() error
	UnsetEnvs(envVars []string)
	UnsetAlias(aliases []string)
	WriteResetToken() (string, error)
	GetSessionToken() (string, error)
	CheckResetFlags() (bool, error)
	Reset(quiet ...bool)
	RegisterSecret(value string)
	RegisterResolvedSecret(value string)
	ScrubSecrets(value string) string
}

// =============================================================================
// Constructor
// =============================================================================

// NewDefaultShell returns a DefaultShell with real shims, not verbose.
func NewDefaultShell() *DefaultShell {
	return &DefaultShell{
		shims:   NewShims(),
		verbose: false,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// SetVerbosity sets verbose mode, which makes several Exec methods stream their output.
func (s *DefaultShell) SetVerbosity(verbose bool) {
	s.verbose = verbose
}

// IsVerbose reports whether verbose mode is on.
func (s *DefaultShell) IsVerbose() bool {
	return s.verbose
}

// IsGlobal reports whether the project root fell back to $HOME/.config/windsor. It's only meaningful
// after GetProjectRoot has run.
func (s *DefaultShell) IsGlobal() bool {
	return s.global
}

// GetProjectRoot returns the nearest directory with a windsor.yaml or windsor.yml, up to
// MaxFolderSearchDepth parents, and caches it. With none, it falls back to $HOME/.config/windsor,
// creating it, and switches to global mode.
func (s *DefaultShell) GetProjectRoot() (string, error) {
	if s.projectRoot != "" {
		return s.projectRoot, nil
	}
	originalDir, err := s.shims.Getwd()
	if err != nil {
		return "", err
	}
	currentDir := originalDir
	depth := 0
	for {
		if depth > MaxFolderSearchDepth {
			return s.fallbackToGlobal(originalDir)
		}
		windsorYaml := filepath.Join(currentDir, "windsor.yaml")
		windsorYml := filepath.Join(currentDir, "windsor.yml")
		if _, err := s.shims.Stat(windsorYaml); err == nil {
			s.projectRoot = currentDir
			return s.projectRoot, nil
		}
		if _, err := s.shims.Stat(windsorYml); err == nil {
			s.projectRoot = currentDir
			return s.projectRoot, nil
		}
		parentDir := filepath.Dir(currentDir)
		if parentDir == currentDir {
			return s.fallbackToGlobal(originalDir)
		}
		currentDir = parentDir
		depth++
	}
}

// RenderEnvVars returns envVars as this platform's shell commands, or as KEY=value lines when export
// is false. Only the command form skips names that isEnvName rejects.
func (s *DefaultShell) RenderEnvVars(envVars map[string]string, export bool) string {
	if export {
		return s.renderEnvVarsWithExport(envVars)
	} else {
		return s.renderEnvVarsPlain(envVars)
	}
}

// SkippedEnvNames returns, sorted, the names in envVars that the env var commands skip.
func SkippedEnvNames(envVars map[string]string) []string {
	var names []string
	for name := range envVars {
		if !isEnvName(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// PrintEnvVars prints what RenderEnvVars returns.
func (s *DefaultShell) PrintEnvVars(envVars map[string]string, export bool) {
	if export {
		fmt.Print(s.renderEnvVarsWithExport(envVars))
	} else {
		fmt.Print(s.renderEnvVarsPlain(envVars))
	}
}

// =============================================================================
// Private Methods
// =============================================================================

// fallbackToGlobal makes $HOME/.config/windsor the project root, creating it, and sets global mode.
// If the home lookup or mkdir fails, it silently caches originalDir instead, not in global mode.
func (s *DefaultShell) fallbackToGlobal(originalDir string) (string, error) {
	homeDir, err := s.shims.UserHomeDir()
	if err != nil {
		s.projectRoot = originalDir
		return originalDir, nil
	}
	globalRoot := filepath.Join(homeDir, ".config", "windsor")
	if err := s.shims.MkdirAll(globalRoot, 0750); err != nil {
		s.projectRoot = originalDir
		return originalDir, nil
	}
	s.projectRoot = globalRoot
	s.global = true
	return s.projectRoot, nil
}

// renderEnvVarsPlain returns sorted KEY=value lines, quoted by quoteValuePlain. An empty value gives
// "KEY=". Names aren't validated.
func (s *DefaultShell) renderEnvVarsPlain(envVars map[string]string) string {
	keys := make([]string, 0, len(envVars))
	for k := range envVars {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var result strings.Builder
	for _, k := range keys {
		if envVars[k] == "" {
			result.WriteString(fmt.Sprintf("%s=\n", k))
		} else {
			value := s.quoteValuePlain(envVars[k])
			result.WriteString(fmt.Sprintf("%s=%s\n", k, value))
		}
	}
	return result.String()
}

// quoteValuePlain single-quotes a value that has special characters, writing each quote as '"'"'.
// Backslashes stay as written: consumers such as the Windsor GitHub action strip the outer quotes
// without running a shell, so a path like D:\a\b must survive that.
func (s *DefaultShell) quoteValuePlain(value string) string {
	if !strings.ContainsAny(value, "[]{}()\"'$`\\ \t\n&|;<>*?~#") {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

// quoteValueForShell quotes value for bash, zsh, and fish. Special characters force single quotes,
// with each backslash moved outside them since fish reads \\ inside as one. Otherwise the value is
// double-quoted if useDoubleQuotes is set, or left bare.
func (s *DefaultShell) quoteValueForShell(value string, useDoubleQuotes bool) string {
	if !strings.ContainsAny(value, "[]{}()\"'$`\\ \t\n&|;<>*?~#") {
		if useDoubleQuotes {
			return "\"" + value + "\""
		}
		return value
	}
	quoted := strings.ReplaceAll(value, "'", "'\"'\"'")
	quoted = strings.ReplaceAll(quoted, `\`, `'\\'`)
	return "'" + quoted + "'"
}

// =============================================================================
// Helpers
// =============================================================================

// isEnvName reports whether every supported shell can assign name. The commands write it unquoted,
// and zsh stops at the first name it can't assign.
func isEnvName(name string) bool {
	return envNamePattern.MatchString(name)
}

// isAliasName reports whether name is safe to write unquoted in an alias command: ASCII letters,
// digits, "_", ".", and "-", not starting with "." or "-".
func isAliasName(name string) bool {
	return aliasNamePattern.MatchString(name)
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Ensure DefaultShell implements the Shell interface
var _ Shell = (*DefaultShell)(nil)
