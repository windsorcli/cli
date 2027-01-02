// The command execution methods run external commands for DefaultShell in plain, silent, capture,
// and progress forms. The forms differ in what they stream and in what their error carries.

package shell

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Types
// =============================================================================

// interruptGuard relays only the first interrupt to a child and swallows the rest while it watches,
// because a second one can force-kill the child before it exits cleanly. The child needs its own
// process group, or the terminal would still signal it directly.
type interruptGuard struct {
	forward   func() error
	warn      io.Writer
	component string
}

// =============================================================================
// Public Methods
// =============================================================================

// Exec runs command, streams its scrubbed output to the terminal, and returns the scrubbed stdout.
// Stdin is connected only when command is "sudo". The error doesn't carry stderr.
func (s *DefaultShell) Exec(command string, args ...string) (string, error) {
	cmd := s.shims.Command(command, args...)
	var stdoutBuf, stderrBuf bytes.Buffer

	scrubbingStdoutWriter := s.newScrubbingWriter(os.Stdout)
	scrubbingStderrWriter := s.newScrubbingWriter(os.Stderr)
	defer func() { _ = scrubbingStdoutWriter.Flush() }()
	defer func() { _ = scrubbingStderrWriter.Flush() }()

	cmd.Stdout = io.MultiWriter(scrubbingStdoutWriter, &stdoutBuf)
	cmd.Stderr = io.MultiWriter(scrubbingStderrWriter, &stderrBuf)
	if command == "sudo" {
		cmd.Stdin = os.Stdin
	}
	if cmd.Env == nil {
		cmd.Env = s.shims.Environ()
	}
	if err := s.shims.CmdStart(cmd); err != nil {
		return s.scrubString(stdoutBuf.String()), werror.Wrap(err, "command start failed")
	}
	if err := s.shims.CmdWait(cmd); err != nil {
		return s.scrubString(stdoutBuf.String()), werror.Wrap(err, "command execution failed")
	}
	return s.scrubString(stdoutBuf.String()), nil
}

// ExecSilent runs command quietly and returns its scrubbed stdout, with stderr added to the error.
// In verbose mode it goes through Exec instead, which streams output and leaves stderr out of the
// error.
func (s *DefaultShell) ExecSilent(command string, args ...string) (string, error) {
	if s.verbose {
		return s.Exec(command, args...)
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd := s.shims.Command(command, args...)
	if cmd == nil {
		return "", fmt.Errorf("failed to create command")
	}

	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	if cmd.Env == nil {
		cmd.Env = s.shims.Environ()
	}

	if err := s.shims.CmdRun(cmd); err != nil {
		return s.scrubString(stdoutBuf.String()), execError(err, s.scrubString(stderrBuf.String()))
	}

	return s.scrubString(stdoutBuf.String()), nil
}

// ExecSilentWithEnv is ExecSilent with env merged over the inherited environment. In verbose mode
// it also streams scrubbed output, and the error still carries stderr.
func (s *DefaultShell) ExecSilentWithEnv(command string, env map[string]string, args ...string) (string, error) {
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd := s.shims.Command(command, args...)
	if cmd == nil {
		return "", fmt.Errorf("failed to create command")
	}
	cmd.Env = mergeEnvVars(s.shims.Environ(), env)
	if s.verbose {
		scrubbingStdoutWriter := s.newScrubbingWriter(os.Stdout)
		scrubbingStderrWriter := s.newScrubbingWriter(os.Stderr)
		defer func() { _ = scrubbingStdoutWriter.Flush() }()
		defer func() { _ = scrubbingStderrWriter.Flush() }()
		cmd.Stdout = io.MultiWriter(scrubbingStdoutWriter, &stdoutBuf)
		cmd.Stderr = io.MultiWriter(scrubbingStderrWriter, &stderrBuf)
	} else {
		cmd.Stdout = &stdoutBuf
		cmd.Stderr = &stderrBuf
	}
	if err := s.shims.CmdRun(cmd); err != nil {
		return s.scrubString(stdoutBuf.String()), execError(err, s.scrubString(stderrBuf.String()))
	}
	return s.scrubString(stdoutBuf.String()), nil
}

// ExecCaptureWithEnv is ExecSilentWithEnv that never streams, even in verbose mode. Use it for
// machine-read output that can hold sensitive material, such as `terraform show -json`.
func (s *DefaultShell) ExecCaptureWithEnv(command string, env map[string]string, args ...string) (string, error) {
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd := s.shims.Command(command, args...)
	if cmd == nil {
		return "", fmt.Errorf("failed to create command")
	}
	cmd.Env = mergeEnvVars(s.shims.Environ(), env)
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	if err := s.shims.CmdRun(cmd); err != nil {
		return s.scrubString(stdoutBuf.String()), execError(err, s.scrubString(stderrBuf.String()))
	}
	return s.scrubString(stdoutBuf.String()), nil
}

// ExecProgress is ExecProgressWithEnv with no env overrides.
func (s *DefaultShell) ExecProgress(message string, command string, args ...string) (string, error) {
	return s.ExecProgressWithEnv(message, command, nil, args...)
}

// ExecProgressWithEnv runs a long command behind a progress step and returns its scrubbed stdout.
// It prints output only on failure, except in verbose mode, which prints message and streams. It
// also relays just the first terminal interrupt to the child, except for sudo.
func (s *DefaultShell) ExecProgressWithEnv(message string, command string, env map[string]string, args ...string) (string, error) {
	if s.verbose {
		return s.execProgressVerbose(message, command, env, args)
	}

	cmd := s.shims.Command(command, args...)
	if cmd == nil {
		return "", fmt.Errorf("failed to create command")
	}
	cmd.Env = mergeEnvVars(s.shims.Environ(), env)
	if command == "sudo" {
		cmd.Stdin = os.Stdin
	}

	stdoutPipe, err := s.shims.StdoutPipe(cmd)
	if err != nil {
		return "", err
	}

	stderrPipe, err := s.shims.StderrPipe(cmd)
	if err != nil {
		return "", err
	}

	defer s.startInterruptGuard(cmd, command, message)()
	if err := s.shims.CmdStart(cmd); err != nil {
		return "", err
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	errChan := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		errChan <- s.scanProgressStream(stdoutPipe, &stdoutBuf, "stdout")
	}()

	go func() {
		defer wg.Done()
		errChan <- s.scanProgressStream(stderrPipe, &stderrBuf, "stderr")
	}()

	wg.Wait()

	var firstErr error
	for range [2]struct{}{} {
		err := <-errChan
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	cmdErr := s.shims.CmdWait(cmd)

	if firstErr != nil || cmdErr != nil {
		fmt.Fprintf(os.Stderr, "\n[ExecProgress ERROR]\nCommand: %s %v\nStdout:\n%s\nStderr:\n%s\n", command, s.scrubString(fmt.Sprintf("%v", args)), s.scrubString(stdoutBuf.String()), s.scrubString(stderrBuf.String()))
		if firstErr != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", firstErr)
		}
		if cmdErr != nil {
			return s.scrubString(stdoutBuf.String()), werror.Wrap(cmdErr, "command execution failed")
		}
		return s.scrubString(stdoutBuf.String()), firstErr
	}

	return s.scrubString(stdoutBuf.String()), nil
}

// =============================================================================
// Private Methods
// =============================================================================

// execProgressVerbose prints message to stderr, then runs the command with its scrubbed output
// streamed to the terminal. It returns the scrubbed stdout.
func (s *DefaultShell) execProgressVerbose(message string, command string, env map[string]string, args []string) (string, error) {
	fmt.Fprintln(os.Stderr, message)
	cmd := s.shims.Command(command, args...)
	if cmd == nil {
		return "", fmt.Errorf("failed to create command")
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	scrubbingStdoutWriter := s.newScrubbingWriter(os.Stdout)
	scrubbingStderrWriter := s.newScrubbingWriter(os.Stderr)
	defer func() { _ = scrubbingStdoutWriter.Flush() }()
	defer func() { _ = scrubbingStderrWriter.Flush() }()
	cmd.Stdout = io.MultiWriter(scrubbingStdoutWriter, &stdoutBuf)
	cmd.Stderr = io.MultiWriter(scrubbingStderrWriter, &stderrBuf)
	cmd.Env = mergeEnvVars(s.shims.Environ(), env)
	if command == "sudo" {
		cmd.Stdin = os.Stdin
	}
	defer s.startInterruptGuard(cmd, command, message)()
	if err := s.shims.CmdStart(cmd); err != nil {
		return s.scrubString(stdoutBuf.String()), werror.Wrap(err, "command start failed")
	}
	if err := s.shims.CmdWait(cmd); err != nil {
		return s.scrubString(stdoutBuf.String()), werror.Wrap(err, "command execution failed")
	}
	return s.scrubString(stdoutBuf.String()), nil
}

// scanProgressStream copies the lines of pipe into buf, and stream names it in errors. It keeps
// empty lines, so multi-line values stay intact. A closed pipe isn't an error. It keeps the
// scanner's default line limit.
func (s *DefaultShell) scanProgressStream(pipe io.Reader, buf *bytes.Buffer, stream string) error {
	scanner := s.shims.NewScanner(pipe)
	if scanner == nil {
		return fmt.Errorf("failed to create %s scanner", stream)
	}
	for s.shims.ScannerScan(scanner) {
		buf.WriteString(s.shims.ScannerText(scanner) + "\n")
	}
	if err := s.shims.ScannerErr(scanner); err != nil && err != io.EOF && !isClosedPipe(err) {
		return werror.Wrap(err, "error reading %s", stream)
	}
	return nil
}

// startInterruptGuard moves cmd into its own process group and starts an interruptGuard for it. Call
// stop once cmd exits. For sudo it does nothing, since Setpgid would strand the password prompt on
// SIGTTIN.
func (s *DefaultShell) startInterruptGuard(cmd *exec.Cmd, command string, message string) (stop func()) {
	if command == "sudo" {
		return func() {}
	}

	setProcessGroup(cmd)

	sigCh := make(chan os.Signal, 4)
	s.shims.SignalNotify(sigCh, os.Interrupt)
	done := make(chan struct{})
	release := presenter.GuardInterrupts()

	guard := &interruptGuard{
		forward:   func() error { return interruptProcessGroup(cmd) },
		warn:      os.Stderr,
		component: message,
	}
	go guard.watch(sigCh, done)

	return func() {
		close(done)
		s.shims.SignalStop(sigCh)
		release()
	}
}

// watch forwards the first signal on sigCh and only warns on later ones, until done closes. It hands
// the terminal off around each warning so the presenter's live region can't draw over it.
func (g *interruptGuard) watch(sigCh <-chan os.Signal, done <-chan struct{}) {
	forwarded := false
	for {
		select {
		case <-done:
			return
		case <-sigCh:
			resume := presenter.HandOff()
			if !forwarded {
				forwarded = true
				fmt.Fprintf(g.warn, "warning: interrupt received during apply of %s. The resource may now be tainted in Terraform state. Windsor waits for terraform to stop gracefully. A further interrupt will not force it. If terraform hangs, stop it from another terminal.\n", g.component)
				_ = g.forward()
			} else {
				fmt.Fprintf(g.warn, "warning: still waiting for terraform to stop gracefully for %s. Forcing now can corrupt state. If it hangs, stop it from another terminal.\n", g.component)
			}
			resume()
		}
	}
}

// =============================================================================
// Helpers
// =============================================================================

// execError wraps a failed command's error, joining stderr to the cause when there is any. It
// doesn't scrub, so pass stderr already scrubbed.
func execError(err error, stderr string) error {
	if stderr == "" {
		return werror.Wrap(err, "command execution failed")
	}
	return werror.Wrap(errors.Join(err, errors.New(stderr)), "command execution failed")
}

// UnsetEnvValue is the override value that removes a key from the merged environment. An empty
// string doesn't, because Terraform treats an empty TF_VAR_ variable as set.
const UnsetEnvValue = "\x00windsor-unset"

// mergeEnvVars returns base with overrides applied, sorted, dropping keys set to UnsetEnvValue. With
// no overrides it returns base itself, unsorted.
func mergeEnvVars(base []string, overrides map[string]string) []string {
	if len(overrides) == 0 {
		return base
	}
	merged := make(map[string]string, len(base)+len(overrides))
	for _, entry := range base {
		parts := strings.SplitN(entry, "=", 2)
		key := parts[0]
		val := ""
		if len(parts) > 1 {
			val = parts[1]
		}
		merged[key] = val
	}
	maps.Copy(merged, overrides)
	for key, value := range merged {
		if value == UnsetEnvValue {
			delete(merged, key)
		}
	}
	result := make([]string, 0, len(merged))
	for key, value := range merged {
		result = append(result, key+"="+value)
	}
	sort.Strings(result)
	return result
}

// isClosedPipe reports whether err is io.ErrClosedPipe or reads like a use of a closed file.
func isClosedPipe(err error) bool {
	return err != nil && (err == io.ErrClosedPipe || strings.Contains(err.Error(), "file already closed") || strings.Contains(err.Error(), "use of closed file"))
}
