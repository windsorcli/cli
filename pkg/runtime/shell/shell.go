// The Shell is the interface for command execution and shell output in the Windsor CLI.
// It provides command execution, project root lookup, trust checks, session tokens, and env rendering.
// It removes registered secrets from all command output before it shows or returns the output.
// Platform files supply the shell syntax for Unix shells and for PowerShell.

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

// MaxFolderSearchDepth is the maximum depth to search for the project root,
// shared by GetProjectRoot and the EnsureGitRepository / EnsureProjectAnchor
// helpers so all walk-up traversals stop at the same boundary.
const MaxFolderSearchDepth = 10

// envNamePattern matches the env var names that every supported shell can assign.
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// aliasNamePattern matches the alias names that the alias commands can write without quotes.
var aliasNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// =============================================================================
// Types
// =============================================================================

// DefaultShell is the default implementation of the Shell interface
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

// Shell is the interface that defines shell operations.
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

// NewDefaultShell creates a new instance of DefaultShell
func NewDefaultShell() *DefaultShell {
	return &DefaultShell{
		shims:   NewShims(),
		verbose: false,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// SetVerbosity sets the verbosity flag
func (s *DefaultShell) SetVerbosity(verbose bool) {
	s.verbose = verbose
}

// IsVerbose returns the current verbosity flag value.
func (s *DefaultShell) IsVerbose() bool {
	return s.verbose
}

// IsGlobal reports whether the shell is operating in global mode. Global mode is set
// when GetProjectRoot could not locate a windsor.yaml/windsor.yml in the current
// directory or any of its parents, and the shell has fallen back to the user's
// $HOME/.config/windsor directory as the effective project root.
func (s *DefaultShell) IsGlobal() bool {
	return s.global
}

// GetProjectRoot finds the project root. It checks for a cached root first.
// If not found, it looks for "windsor.yaml" or "windsor.yml" in the current directory
// and its parents up to a maximum depth, returning the first match. When no project
// file is found, it falls back to $HOME/.config/windsor, creating that directory if
// needed, and marks the shell as operating in global mode.
func (s *DefaultShell) GetProjectRoot() (string, error) {
	if s.projectRoot != "" {
		return s.projectRoot, nil
	}
	originalDir, err := s.shims.Getwd()
	if err != nil {
		return "", err
	}
	if found := s.findProject(originalDir); found != "" {
		s.projectRoot = found
		return s.projectRoot, nil
	}
	return s.fallbackToGlobal(originalDir)
}

// HasProjectRoot reports whether GetProjectRoot finds a directory that exists, a project or the global root.
// It creates nothing, so a command that must not write can call it first.
func (s *DefaultShell) HasProjectRoot() bool {
	if s.projectRoot != "" {
		return true
	}
	if dir, err := s.shims.Getwd(); err == nil && s.findProject(dir) != "" {
		return true
	}
	homeDir, err := s.shims.UserHomeDir()
	if err != nil {
		return false
	}
	_, err = s.shims.Stat(filepath.Join(homeDir, ".config", "windsor"))
	return err == nil
}

// LeaveProject replaces the project root with the next project above it, or with the global root when there is
// none. It returns false, and changes nothing, when there is no other root. Like HasProjectRoot, it creates nothing.
func (s *DefaultShell) LeaveProject() bool {
	root, err := s.GetProjectRoot()
	if err != nil || s.global {
		return false
	}
	if parent := filepath.Dir(root); parent != root {
		if found := s.findProject(parent); found != "" {
			s.projectRoot = found
			return true
		}
	}
	homeDir, err := s.shims.UserHomeDir()
	if err != nil {
		return false
	}
	globalRoot := filepath.Join(homeDir, ".config", "windsor")
	if _, err := s.shims.Stat(globalRoot); err != nil {
		return false
	}
	s.projectRoot, s.global = globalRoot, true
	return true
}

// RenderEnvVars returns the rendered environment variables as a string instead of printing them
// The export parameter controls whether to use OS-specific export commands or plain KEY=value format
func (s *DefaultShell) RenderEnvVars(envVars map[string]string, export bool) string {
	if export {
		return s.renderEnvVarsWithExport(envVars)
	} else {
		return s.renderEnvVarsPlain(envVars)
	}
}

// SkippedEnvNames returns the sorted names in envVars that the env var commands of each shell skip.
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

// PrintEnvVars is a platform-specific method that will be implemented by Unix/Windows-specific files
// The export parameter controls whether to use OS-specific export commands or plain KEY=value format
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

// findProject returns the first directory with a windsor.yaml or windsor.yml file, from dir up through
// MaxFolderSearchDepth parents. It returns an empty string when there is none.
func (s *DefaultShell) findProject(dir string) string {
	for range MaxFolderSearchDepth + 1 {
		for _, name := range []string{"windsor.yaml", "windsor.yml"} {
			if _, err := s.shims.Stat(filepath.Join(dir, name)); err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

// fallbackToGlobal returns the global project root at $HOME/.config/windsor and sets global mode.
// It creates the directory when it does not exist.
// When it cannot find the home directory or create the directory, it returns originalDir.
// It then caches originalDir as the project root and does not set global mode.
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

// renderEnvVarsPlain returns environment variables in plain KEY=value format as a string, sorted by key.
// If a value is empty, it returns KEY= with no value. Used for non-export output scenarios.
// Values containing special characters are wrapped in single quotes. Backslashes stay as written,
// because consumers of this format, such as the Windsor GitHub action, strip the outer quotes and do not run a shell.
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

// quoteValuePlain quotes a value for the plain KEY=value format.
// A value with special characters is wrapped in single quotes, and each single quote inside it is written as '"'"'.
// Backslashes are not changed, so a Windows path such as D:\a\b stays intact after a consumer strips the outer quotes.
func (s *DefaultShell) quoteValuePlain(value string) string {
	if !strings.ContainsAny(value, "[]{}()\"'$`\\ \t\n&|;<>*?~#") {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

// quoteValueForShell quotes a value appropriately for shell evaluation.
// For Unix shells, uses single quotes with proper escaping. For Windows PowerShell, uses single quotes with PowerShell-style escaping.
// If useDoubleQuotes is true and the value doesn't need quoting, uses double quotes; otherwise uses single quotes when needed.
// Each backslash is written outside the single quotes as \\, which bash, zsh, and fish all read as one backslash.
// Inside single quotes, fish reads \\ as one backslash, so a backslash left inside would lose a character.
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

// isEnvName reports whether each supported shell can assign an env var with this name.
// The env var commands write the name without quotes. zsh stops at the first name that it cannot assign.
func isEnvName(name string) bool {
	return envNamePattern.MatchString(name)
}

// isAliasName reports whether name has only ASCII letters, digits, underscores, dots, and hyphens.
// The alias commands write the name without quotes. The name cannot start with a dot or a hyphen.
func isAliasName(name string) bool {
	return aliasNamePattern.MatchString(name)
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Ensure DefaultShell implements the Shell interface
var _ Shell = (*DefaultShell)(nil)
