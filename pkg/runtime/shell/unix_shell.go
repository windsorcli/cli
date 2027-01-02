//go:build !windows
// +build !windows

// The Unix shell methods render env and alias commands for bash, zsh, fish, and other Unix shells,
// run sudo through /dev/tty, and signal process groups. windows_shell.go is the PowerShell side.

package shell

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Public Methods
// =============================================================================

// UnsetEnvs prints one unset command for all the names. Names that isEnvName rejects are skipped,
// and nothing prints if none are left.
func (s *DefaultShell) UnsetEnvs(envVars []string) {
	names := make([]string, 0, len(envVars))
	for _, name := range envVars {
		if isEnvName(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return
	}
	fmt.Printf("unset %s\n", strings.Join(names, " "))
}

// UnsetAlias prints an unalias command per name, skipping names that isAliasName rejects.
func (s *DefaultShell) UnsetAlias(aliases []string) {
	if len(aliases) == 0 {
		return
	}
	for _, alias := range aliases {
		if !isAliasName(alias) {
			continue
		}
		fmt.Printf("unalias %s\n", alias)
	}
}

// RenderAliases returns sorted alias commands, with unalias for an empty value. Values are quoted
// with Go's %q. Names that isAliasName rejects are skipped.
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
			result.WriteString(fmt.Sprintf("unalias %s\n", k))
		} else {
			result.WriteString(fmt.Sprintf("alias %s=%q\n", k, aliases[k]))
		}
	}
	return result.String()
}

// ExecSudo runs command under sudo and returns its stdout. It reads the password from /dev/tty and
// pauses the presenter meanwhile. In verbose mode or without a TTY it goes through Exec. message
// prints only in verbose mode.
func (s *DefaultShell) ExecSudo(message string, command string, args ...string) (string, error) {
	if command != "sudo" {
		args = append([]string{command}, args...)
		command = "sudo"
	}

	if s.verbose || !s.shims.IsTerminal(int(os.Stdin.Fd())) { // #nosec G115 -- file descriptors are small, safe to cast to int
		if s.verbose && message != "" {
			fmt.Fprintln(os.Stderr, message)
		}
		return s.Exec(command, args...)
	}

	defer presenter.HandOff()()
	cmd := s.shims.Command(command, args...)
	if cmd == nil {
		return "", fmt.Errorf("failed to create command")
	}

	if cmd.Env == nil {
		cmd.Env = s.shims.Environ()
	}

	tty, err := s.shims.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", werror.Wrap(err, "failed to open /dev/tty")
	}
	defer tty.Close()

	cmd.Stdin = tty
	// The writer holds back the tail of stderr, so recent output can show late.
	scrubbingTTYWriter := s.newScrubbingWriter(tty)
	defer func() { _ = scrubbingTTYWriter.Flush() }()
	cmd.Stderr = scrubbingTTYWriter

	var stdoutBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf

	if err := s.shims.CmdStart(cmd); err != nil {
		return s.scrubString(stdoutBuf.String()), err
	}

	if err := s.shims.CmdWait(cmd); err != nil {
		return s.scrubString(stdoutBuf.String()), werror.Wrap(err, "command execution failed")
	}

	return s.scrubString(stdoutBuf.String()), nil
}

// =============================================================================
// Private Methods
// =============================================================================

// renderEnvVarsWithExport returns sorted export commands, with unset for an empty value. Names that
// isEnvName rejects are skipped.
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
			result.WriteString(fmt.Sprintf("unset %s\n", k))
		} else {
			value := s.quoteValueForShell(envVars[k], true)
			result.WriteString(fmt.Sprintf("export %s=%s\n", k, value))
		}
	}
	return result.String()
}

// =============================================================================
// Helpers
// =============================================================================

// setProcessGroup starts cmd in its own process group, so terminal signals don't reach it directly.
// It replaces any SysProcAttr already set.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// interruptProcessGroup sends SIGINT to cmd's whole process group, as a terminal would. It's a no-op
// if cmd hasn't started.
func interruptProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
}

// killProcessGroup sends SIGKILL to cmd's whole process group, so children such as terraform's
// provider plugins die too. It's a no-op if cmd hasn't started.
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
