// The timeout execution methods run a command under a flat deadline or an idle deadline. A deadline
// that fires returns ErrCommandTimedOut. Not every path has one: see ExecSilentWithTimeout.

package shell

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Constants
// =============================================================================

// ErrCommandTimedOut marks a command stopped by a timeout.
var ErrCommandTimedOut = errors.New("command timed out")

// =============================================================================
// Public Methods
// =============================================================================

// ExecSilentWithTimeout runs command quietly and kills it after timeout. In verbose mode it goes
// through Exec instead, and the timeout is ignored.
func (s *DefaultShell) ExecSilentWithTimeout(command string, args []string, timeout time.Duration) (string, error) {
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

	return s.runWithTimeout(cmd, &stdoutBuf, &stderrBuf, timeout)
}

// ExecSilentWithEnvAndTimeout is ExecSilentWithTimeout with env merged over the inherited
// environment. It never streams, so the timeout applies in verbose mode too.
func (s *DefaultShell) ExecSilentWithEnvAndTimeout(command string, env map[string]string, args []string, timeout time.Duration) (string, error) {
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd := s.shims.Command(command, args...)
	if cmd == nil {
		return "", fmt.Errorf("failed to create command")
	}

	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	cmd.Env = mergeEnvVars(s.shims.Environ(), env)

	return s.runWithTimeout(cmd, &stdoutBuf, &stderrBuf, timeout)
}

// ExecSilentWithEnvAndIdleTimeout is for long commands a hard kill can damage, like terraform
// destroy. Each output line resets idleTimeout, and absoluteTimeout caps the run. Either one
// interrupts the process group and kills it after gracePeriod. It never streams, even in verbose.
func (s *DefaultShell) ExecSilentWithEnvAndIdleTimeout(command string, env map[string]string, args []string, idleTimeout, absoluteTimeout, gracePeriod time.Duration) (string, error) {
	cmd := s.shims.Command(command, args...)
	if cmd == nil {
		return "", fmt.Errorf("failed to create command")
	}
	cmd.Env = mergeEnvVars(s.shims.Environ(), env)
	setProcessGroup(cmd)

	stdoutPipe, err := s.shims.StdoutPipe(cmd)
	if err != nil {
		return "", err
	}
	stderrPipe, err := s.shims.StderrPipe(cmd)
	if err != nil {
		return "", err
	}

	if err := s.shims.CmdStart(cmd); err != nil {
		return "", werror.Wrap(err, "command start failed")
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	var bufMu sync.Mutex
	activity := make(chan struct{}, 1)
	notifyActivity := func() {
		select {
		case activity <- struct{}{}:
		default:
		}
	}

	scanErrs := make(chan error, 2)
	scan := func(pipe io.Reader, buf *bytes.Buffer) {
		scanner := s.shims.NewScanner(pipe)
		if scanner == nil {
			scanErrs <- fmt.Errorf("failed to create scanner")
			return
		}
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for s.shims.ScannerScan(scanner) {
			line := s.shims.ScannerText(scanner)
			bufMu.Lock()
			buf.WriteString(line + "\n")
			bufMu.Unlock()
			notifyActivity()
		}
		if err := s.shims.ScannerErr(scanner); err != nil && err != io.EOF && !isClosedPipe(err) {
			scanErrs <- werror.Wrap(err, "error reading output")
			return
		}
		scanErrs <- nil
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); scan(stdoutPipe, &stdoutBuf) }()
	go func() { defer wg.Done(); scan(stderrPipe, &stderrBuf) }()

	waitDone := make(chan error, 1)
	go func() {
		wg.Wait()
		var scanErr error
		for range [2]struct{}{} {
			if e := <-scanErrs; e != nil && scanErr == nil {
				scanErr = e
			}
		}
		cmdErr := s.shims.CmdWait(cmd)
		if scanErr != nil {
			if cmdErr != nil {
				waitDone <- errors.Join(scanErr, werror.Wrap(cmdErr, "command execution failed"))
				return
			}
			waitDone <- scanErr
			return
		}
		waitDone <- cmdErr
	}()

	output := func() string {
		bufMu.Lock()
		defer bufMu.Unlock()
		return s.scrubString(stdoutBuf.String())
	}

	interrupt := func() {
		_ = s.shims.InterruptProcessGroup(cmd)
		select {
		case <-waitDone:
			return
		case <-time.After(gracePeriod):
		}
		_ = s.shims.KillProcessGroup(cmd)
		<-waitDone
	}

	idleTimer := time.NewTimer(idleTimeout)
	defer idleTimer.Stop()
	absoluteTimer := time.NewTimer(absoluteTimeout)
	defer absoluteTimer.Stop()

	for {
		select {
		case waitErr := <-waitDone:
			if waitErr != nil {
				bufMu.Lock()
				errOut := s.scrubString(stderrBuf.String())
				bufMu.Unlock()
				return output(), execError(waitErr, errOut)
			}
			return output(), nil
		case <-idleTimer.C:
			interrupt()
			return output(), werror.Wrap(ErrCommandTimedOut, "the command printed no output for %v", idleTimeout)
		case <-absoluteTimer.C:
			interrupt()
			return output(), werror.Wrap(ErrCommandTimedOut, "the command ran for longer than %v", absoluteTimeout)
		case <-activity:
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(idleTimeout)
		}
	}
}

// =============================================================================
// Private Methods
// =============================================================================

// runWithTimeout starts cmd and returns its scrubbed stdout, or empty output on timeout. Only the
// direct child is killed, so a grandchild holding its output pipes open can delay the return.
func (s *DefaultShell) runWithTimeout(cmd *exec.Cmd, stdoutBuf, stderrBuf *bytes.Buffer, timeout time.Duration) (string, error) {
	if err := s.shims.CmdStart(cmd); err != nil {
		return "", werror.Wrap(err, "command start failed")
	}

	var waitOnce sync.Once
	execFn := func() (string, error) {
		var waitErr error
		waitOnce.Do(func() {
			waitErr = s.shims.CmdWait(cmd)
		})
		if waitErr != nil {
			return s.scrubString(stdoutBuf.String()), execError(waitErr, s.scrubString(stderrBuf.String()))
		}
		return s.scrubString(stdoutBuf.String()), nil
	}

	cleanupFn := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			waitOnce.Do(func() {
				_ = s.shims.CmdWait(cmd)
			})
		}
	}

	return executeWithTimeout(execFn, cleanupFn, timeout)
}

// =============================================================================
// Helpers
// =============================================================================

// executeWithTimeout runs execFn and gives up after timeout with ErrCommandTimedOut. cleanupFn runs
// exactly once, after a normal finish as well as on timeout.
func executeWithTimeout(execFn func() (string, error), cleanupFn func(), timeout time.Duration) (string, error) {
	type result struct {
		out string
		err error
	}
	resultChan := make(chan result, 1)
	var cleanupOnce sync.Once
	go func() {
		defer cleanupOnce.Do(cleanupFn)
		out, err := execFn()
		resultChan <- result{out: out, err: err}
	}()

	select {
	case res := <-resultChan:
		return res.out, res.err
	case <-time.After(timeout):
		cleanupOnce.Do(cleanupFn)
		return "", werror.Wrap(ErrCommandTimedOut, "the command ran for longer than %v", timeout)
	}
}
