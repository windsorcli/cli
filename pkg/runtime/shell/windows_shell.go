//go:build windows
// +build windows

// The Windows shell methods render env and alias commands for PowerShell and signal process groups.
// Windows has no sudo, so ExecSudo only works from an elevated shell.

package shell

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/windsorcli/cli/internal/werror"
	"golang.org/x/sys/windows"
)

// =============================================================================
// Public Methods
// =============================================================================

// UnsetEnvs prints a Remove-Item per variable. Each ignores an absent one, so the hook prints no
// error on a prompt. Names that isEnvName rejects are skipped.
func (s *DefaultShell) UnsetEnvs(envVars []string) {
	if len(envVars) == 0 {
		return
	}

	for _, env := range envVars {
		if !isEnvName(env) {
			continue
		}
		fmt.Printf("Remove-Item Env:%s -ErrorAction SilentlyContinue\n", env)
	}
}

// UnsetAlias prints a Remove-Item per alias, skipping names that isAliasName rejects.
func (s *DefaultShell) UnsetAlias(aliases []string) {
	if len(aliases) == 0 {
		return
	}

	for _, alias := range aliases {
		if !isAliasName(alias) {
			continue
		}
		fmt.Printf("Remove-Item Alias:%s -ErrorAction SilentlyContinue\n", alias)
	}
}

// RenderAliases returns sorted Set-Alias commands, with Remove-Item for an empty value. Names that
// isAliasName rejects are skipped.
func (s *DefaultShell) RenderAliases(aliases map[string]string) string {
	keys := make([]string, 0, len(aliases))
	for k := range aliases {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var result strings.Builder
	for _, k := range keys {
		if !isAliasName(k) {
			continue
		}
		if aliases[k] == "" {
			result.WriteString(fmt.Sprintf("Remove-Item Alias:%s -ErrorAction SilentlyContinue\n", k))
		} else {
			result.WriteString(fmt.Sprintf("Set-Alias %s %s\n", k, quotePowerShell(aliases[k])))
		}
	}
	return result.String()
}

// ExecSudo errors unless the process is already Administrator, then runs command through Exec. A
// leading "sudo" is dropped, and an empty command or bare "true" only does the check.
func (s *DefaultShell) ExecSudo(message string, command string, args ...string) (string, error) {
	out, err := s.ExecSilent("powershell", "-NoProfile", "-NonInteractive", "-Command",
		"([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)")
	if err != nil {
		return "", werror.Wrap(err, "could not check administrator privileges")
	}
	if !strings.Contains(strings.TrimSpace(strings.ToLower(out)), "true") {
		return "", werror.New("The network configuration needs administrator privileges.",
			"Open a new PowerShell as Administrator, then run the command again.", nil)
	}
	if s.verbose && message != "" {
		fmt.Fprintln(os.Stderr, message)
	}
	if command == "sudo" && len(args) > 0 {
		command, args = args[0], args[1:]
	}
	if command == "" || (command == "true" && len(args) == 0) {
		return "", nil
	}
	return s.Exec(command, args...)
}

// =============================================================================
// Private Methods
// =============================================================================

// renderEnvVarsWithExport returns sorted $env: assignments, with Remove-Item for an empty value.
// Names that isEnvName rejects are skipped.
func (s *DefaultShell) renderEnvVarsWithExport(envVars map[string]string) string {
	keys := make([]string, 0, len(envVars))
	for k := range envVars {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var result strings.Builder
	for _, k := range keys {
		if !isEnvName(k) {
			continue
		}
		if envVars[k] == "" {
			result.WriteString(fmt.Sprintf("Remove-Item Env:%s -ErrorAction SilentlyContinue\n", k))
		} else {
			result.WriteString(fmt.Sprintf("$env:%s=%s\n", k, quotePowerShell(envVars[k])))
		}
	}
	return result.String()
}

// =============================================================================
// Helpers
// =============================================================================

// setProcessGroup starts cmd in its own console process group, so the terminal's Ctrl+C doesn't
// reach it directly. It replaces any SysProcAttr already set.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
}

// interruptProcessGroup sends CTRL_BREAK_EVENT to cmd's process group, since Windows has no SIGINT.
// It's a no-op if cmd hasn't started.
func interruptProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(cmd.Process.Pid)) // #nosec G115 -- process IDs are small, safe to cast to uint32
}

// killProcessGroup force-kills cmd's process tree with `taskkill /T /F`, so children such as
// terraform's provider plugins die too. It's a no-op if cmd hasn't started.
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
}
