// The Incus runtime, which lives inside a Colima VM and is driven by running incus over "colima ssh".
// IncusVirt gets the VM lifecycle from ColimaVirt and adds the OCI remotes. Terraform creates the
// instances, and nothing outside tests calls the launch, delete, or device methods.

package virt

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime"
)

// =============================================================================
// Constants
// =============================================================================

// Wait and retry limits for incus operations, plus the name of the default bridge network.
const (
	defaultPollInterval       = 200 * time.Millisecond
	defaultMaxWaitTimeout     = 5 * time.Second
	maxIterationsForLaunch    = 75
	maxIterationsForDevice    = 50
	maxIterationsForStop      = 75
	instanceExistsWaitTimeout = 15 * time.Second
	deleteInstanceWaitTimeout = 10 * time.Second
	sshCommandTimeout         = 3 * time.Second
	recentOperationThreshold  = 3 * time.Second
	IncusNetworkName          = "incusbr0"
)

// instanceBusyHint is shown when an instance is still busy after waiting.
const instanceBusyHint = "Run incus operation list in the VM to see the busy operation. Wait for it to finish, then try again."

// =============================================================================
// Types
// =============================================================================

// IncusVirt is the ContainerRuntime for platform incus, built on the Colima VM.
type IncusVirt struct {
	*ColimaVirt
	pollInterval   time.Duration
	maxWaitTimeout time.Duration
}

// IncusInstanceConfig describes an instance to launch and the devices to attach to it.
type IncusInstanceConfig struct {
	Name      string
	Type      string
	Image     string
	Config    map[string]string
	Devices   map[string]map[string]string
	Profiles  []string
	IPv4      string
	Network   string
	Resources map[string]string
}

// IncusInstance is an entry from "incus list --format json".
type IncusInstance struct {
	Name            string                 `json:"name"`
	Status          string                 `json:"status"`
	StatusCode      int                    `json:"status_code"`
	Type            string                 `json:"type"`
	ExpandedDevices map[string]interface{} `json:"expanded_devices"`
}

// IncusOperation is an entry from "incus operation list --format json".
type IncusOperation struct {
	ID         string         `json:"id"`
	Class      string         `json:"class"`
	CreatedAt  string         `json:"created_at"`
	UpdatedAt  string         `json:"updated_at"`
	Status     string         `json:"status"`
	StatusCode int            `json:"status_code"`
	Resources  map[string]any `json:"resources"`
	Metadata   map[string]any `json:"metadata"`
	MayCancel  bool           `json:"may_cancel"`
	Err        string         `json:"err"`
}

// IncusRemote is a configured remote from "incus remote list".
type IncusRemote struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Protocol string `json:"protocol"`
	Public   bool   `json:"public"`
}

// =============================================================================
// Constructor
// =============================================================================

// NewIncusVirt returns an IncusVirt with default poll settings. It panics if rt is nil.
func NewIncusVirt(rt *runtime.Runtime) *IncusVirt {
	return &IncusVirt{
		ColimaVirt:     NewColimaVirt(rt),
		pollInterval:   defaultPollInterval,
		maxWaitTimeout: defaultMaxWaitTimeout,
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// Up adds the OCI remotes if the VM is already running. Otherwise it only starts the VM, and the
// remotes wait for a later call.
func (v *IncusVirt) Up(ctx context.Context) error {
	info, err := v.getVMInfo()
	vmAlreadyRunning := err == nil && info.Address != ""

	if !vmAlreadyRunning {
		return v.ColimaVirt.Up(ctx)
	}

	return v.startIncusContainers()
}

// Down stops the Colima daemon and deletes the VM, trying to kill stuck processes if the delete
// fails. On platforms other than incus it's just ColimaVirt.Down.
func (v *IncusVirt) Down(ctx context.Context) error {
	if v.configHandler.GetString("platform") != "incus" {
		return v.ColimaVirt.Down(ctx)
	}
	return presenter.Track(ctx, "vm:incus", "Deleting Incus VM", func(ctx context.Context) error {
		contextName := v.configHandler.GetContext()
		profileName := fmt.Sprintf("windsor-%s", contextName)
		_, _ = v.shell.ExecSilent("colima", "daemon", "stop", profileName)
		if err := v.ColimaVirt.Down(ctx); err != nil {
			_ = v.cleanupVMForIncus()
			return err
		}
		return nil
	})
}

// =============================================================================
// Private Methods
// =============================================================================

// startIncusContainers adds the docker and ghcr OCI remotes. Despite the name it starts no
// containers, that's Terraform's job.
func (v *IncusVirt) startIncusContainers() error {
	info, err := v.getVMInfo()
	if err == nil {
		var validateErr error
		info, validateErr = v.validateVMForIncus(info)
		if validateErr != nil {
			return validateErr
		}
	}

	remotes := []struct {
		name string
		url  string
	}{
		{"docker", "https://docker.io"},
		{"ghcr", "https://ghcr.io"},
	}

	for _, remote := range remotes {
		if err := v.ensureRemote(remote.name, remote.url); err != nil {
			return werror.Wrap(err, "failed to ensure %s remote", remote.name)
		}
	}

	return nil
}

// validateVMForIncus fails if an incus VM has no IP address, and passes info through otherwise.
func (v *IncusVirt) validateVMForIncus(info VMInfo) (VMInfo, error) {
	if v.configHandler.GetString("platform") != "incus" {
		return info, nil
	}
	if info.Address == "" {
		contextName := v.configHandler.GetContext()
		profileName := fmt.Sprintf("windsor-%s", contextName)
		return VMInfo{}, werror.New(
			"VM is running but has no IP address, possibly because of a stale process or a network problem",
			fmt.Sprintf("Run windsor down --clean. If the problem continues, run colima daemon stop %s.", profileName),
			nil)
	}
	return info, nil
}

// cleanupVMForIncus kills leftover processes for a colima incus VM. It always returns nil.
func (v *IncusVirt) cleanupVMForIncus() error {
	if v.configHandler.GetString("workstation.runtime") != "colima" || v.configHandler.GetString("platform") != "incus" {
		return nil
	}
	contextName := v.configHandler.GetContext()
	profileName := fmt.Sprintf("windsor-%s", contextName)
	limaInstanceName := fmt.Sprintf("colima-%s", profileName)
	v.killStuckProcessesForIncus(profileName, limaInstanceName)
	return nil
}

// killStuckProcessesForIncus stops the daemon if daemon.pid exists, and force-stops the Lima instance
// if vmnet.sock exists, removing each file. It doesn't check that anything is actually stuck, and
// errors are ignored.
func (v *IncusVirt) killStuckProcessesForIncus(profileName, limaInstanceName string) {
	homeDir, err := v.shims.UserHomeDir()
	if err != nil {
		return
	}
	daemonPidPath := filepath.Join(homeDir, ".colima", profileName, "daemon", "daemon.pid")
	_, err = v.shims.Stat(daemonPidPath)
	if !os.IsNotExist(err) {
		_, _ = v.shell.ExecSilentWithTimeout("colima", []string{"daemon", "stop", profileName}, 5*time.Second)
		_ = v.shims.Remove(daemonPidPath)
	}
	vmnetSocketPath := filepath.Join(homeDir, ".colima", profileName, "daemon", "vmnet.sock")
	_, err = v.shims.Stat(vmnetSocketPath)
	if !os.IsNotExist(err) {
		_, _ = v.shell.ExecSilentWithTimeout("limactl", []string{"stop", "--force", limaInstanceName}, 2*time.Second)
		_ = v.shims.Remove(vmnetSocketPath)
	}
}

// pollUntilNotBusy waits for an instance's operations to settle, bounded by maxIterations and/or
// deadline. Note that with 0 and a zero deadline it can wait forever.
func (v *IncusVirt) pollUntilNotBusy(instanceName string, maxIterations int, deadline time.Time) error {
	pollInterval := v.pollInterval
	if pollInterval == 0 {
		pollInterval = defaultPollInterval
	}

	useDeadline := !deadline.IsZero()
	useIterations := maxIterations > 0
	originalMaxIterations := maxIterations

	for {
		busy, err := v.instanceIsBusy(instanceName)
		if err != nil {
			return werror.Wrap(err, "failed to check if instance is busy")
		}
		if !busy {
			return nil
		}

		if useDeadline && time.Now().After(deadline) {
			return werror.New(fmt.Sprintf("instance %s is still busy after deadline", instanceName), instanceBusyHint, nil)
		}

		if useIterations {
			maxIterations--
			if maxIterations <= 0 {
				return werror.New(fmt.Sprintf("instance %s is still busy after %d iterations", instanceName, originalMaxIterations), instanceBusyHint, nil)
			}
		}

		time.Sleep(pollInterval)
	}
}

// ensureRemote adds a public OCI remote unless one with that name exists. An existing remote's URL
// isn't checked.
func (v *IncusVirt) ensureRemote(name, url string) error {
	exists, err := v.remoteExists(name)
	if err != nil {
		return werror.Wrap(err, "failed to check %s remote", name)
	}
	if exists {
		return nil
	}

	message := fmt.Sprintf("Configuring %s remote", name)
	remoteArgs := []string{"remote", "add", name, url, "--protocol", "oci", "--public"}
	remoteArgs = v.addQuietFlag(remoteArgs)
	_, err = v.execInVMProgress(message, "incus", remoteArgs...)
	if err != nil {
		exists, checkErr := v.remoteExists(name)
		if checkErr == nil && exists {
			return nil
		}
		return werror.Wrap(err, "failed to add %s remote", name)
	}

	return nil
}

// remoteExists reports whether Incus has a remote called remoteName.
func (v *IncusVirt) remoteExists(remoteName string) (bool, error) {
	remotes, err := v.getRemotes()
	if err != nil {
		return false, err
	}
	for _, remote := range remotes {
		if remote.Name == remoteName {
			return true, nil
		}
	}
	return false, nil
}

// getRemotes lists the configured remotes. Incus returns a map keyed by name, so the order is random.
func (v *IncusVirt) getRemotes() ([]IncusRemote, error) {
	output, err := v.execInVMQuiet("incus", []string{"remote", "list", "--format", "json"}, sshCommandTimeout)
	if err != nil {
		return nil, err
	}
	var remotes map[string]IncusRemote
	if err := json.Unmarshal([]byte(output), &remotes); err != nil {
		return nil, werror.Wrap(err, "failed to parse remotes JSON")
	}
	result := make([]IncusRemote, 0, len(remotes))
	for name, remote := range remotes {
		remote.Name = name
		result = append(result, remote)
	}
	return result, nil
}

// ensureFileExists makes sure filePath exists in the VM. Note that a missing path is always created
// as a directory, even if a file was expected.
func (v *IncusVirt) ensureFileExists(filePath string) error {
	_, err := v.execInVM("test", "-e", filePath)
	if err == nil {
		return nil
	}
	parentDir := filepath.Dir(filePath)
	_, err = v.execInVM("mkdir", "-p", parentDir)
	if err != nil {
		return fmt.Errorf("failed to create parent directory in VM: %s", parentDir)
	}
	_, err = v.execInVM("mkdir", "-p", filePath)
	if err == nil {
		return nil
	}
	_, err = v.execInVM("test", "-e", filePath)
	if err != nil {
		return fmt.Errorf("file or directory does not exist or is not accessible in VM: %s", filePath)
	}
	return nil
}

// waitForInstanceReady waits until name has no busy operations. A zero maxWait uses the default.
func (v *IncusVirt) waitForInstanceReady(name string, maxWait time.Duration) error {
	maxWaitTimeout := v.getMaxWaitTimeout(maxWait)
	deadline := time.Now().Add(maxWaitTimeout)
	if err := v.pollUntilNotBusy(name, 0, deadline); err != nil {
		return werror.Wrap(err, "timeout waiting for instance %s to be ready", name)
	}
	return nil
}

// getMaxWaitTimeout returns maxWait, falling back to v.maxWaitTimeout and then the package default.
func (v *IncusVirt) getMaxWaitTimeout(maxWait time.Duration) time.Duration {
	if maxWait != 0 {
		return maxWait
	}
	if v.maxWaitTimeout != 0 {
		return v.maxWaitTimeout
	}
	return defaultMaxWaitTimeout
}

// addQuietFlag appends --quiet unless the shell is verbose.
func (v *IncusVirt) addQuietFlag(args []string) []string {
	if !v.shell.IsVerbose() {
		return append(args, "--quiet")
	}
	return args
}

// =============================================================================
// Helpers
// =============================================================================

// isBusyError guesses from the message whether Incus refused because the instance is busy.
func isBusyError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	return strings.Contains(errStr, "busy") || strings.Contains(errStr, "stop operation")
}

// isSSHError guesses from the message whether the VM is unreachable, which teardown can ignore. The
// match is broad: any "timeout" counts.
func isSSHError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	return strings.Contains(errStr, "failed to connect to SSH") ||
		strings.Contains(errStr, "connection reset") ||
		strings.Contains(errStr, "handshake failed") ||
		strings.Contains(errStr, "timed out") ||
		strings.Contains(errStr, "timeout") ||
		strings.Contains(errStr, "session creation timeout") ||
		strings.Contains(errStr, "client configuration is not set")
}

// sanitizeInstanceName replaces everything but ASCII letters, digits, and hyphens with hyphens. It
// doesn't enforce Incus's rules on length or the first and last character.
func sanitizeInstanceName(name string) string {
	result := strings.Builder{}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
			result.WriteRune(r)
		} else {
			result.WriteRune('-')
		}
	}
	return result.String()
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Compile-time interface check.
var _ ContainerRuntime = (*IncusVirt)(nil)
