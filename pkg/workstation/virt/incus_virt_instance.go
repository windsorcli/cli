// Lifecycle of Incus instances: launch, start, stop, delete, and state queries. Incus rejects changes
// to an instance with an operation in flight, so most of these wait for it to go idle first.

package virt

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Private Methods
// =============================================================================

// instanceExists reports whether Incus has an instance called name.
func (v *IncusVirt) instanceExists(name string) (bool, error) {
	instances, err := v.getInstances()
	if err != nil {
		return false, err
	}
	for _, instance := range instances {
		if instance.Name == name {
			return true, nil
		}
	}
	return false, nil
}

// instanceIsRunning reports whether name is running. A missing instance is false, not an error.
func (v *IncusVirt) instanceIsRunning(name string) (bool, error) {
	instances, err := v.getInstances()
	if err != nil {
		return false, err
	}
	for _, instance := range instances {
		if instance.Name == name {
			return instance.Status == "Running" || instance.StatusCode == 103, nil
		}
	}
	return false, nil
}

// instanceIsBusy reports whether an operation on name is "running" or finished in the last few
// seconds. The recent ones count because Incus can still reject changes right after.
func (v *IncusVirt) instanceIsBusy(name string) (bool, error) {
	operations, err := v.getOperations()
	if err != nil {
		return false, err
	}
	now := time.Now()
	for _, op := range operations {
		if instances, ok := op.Resources["instances"].([]any); ok {
			for _, inst := range instances {
				if instStr, ok := inst.(string); ok {
					if instStr == name || strings.HasSuffix(instStr, "/"+name) {
						if op.Status == "running" {
							return true, nil
						}
						if op.Status == "Success" || op.Status == "Failure" {
							if op.UpdatedAt != "" {
								updatedAt, err := time.Parse(time.RFC3339, op.UpdatedAt)
								if err == nil {
									timeDiff := now.Sub(updatedAt)
									if timeDiff < recentOperationThreshold {
										return true, nil
									}
								}
							}
						}
					}
				}
			}
		}
	}
	return false, nil
}

// isRunning is instanceIsRunning against an already fetched list.
func (v *IncusVirt) isRunning(instances []IncusInstance, name string) bool {
	for _, instance := range instances {
		if instance.Name == name {
			return instance.Status == "Running" || instance.StatusCode == 103
		}
	}
	return false
}

// getInstances lists all instances in the VM.
func (v *IncusVirt) getInstances() ([]IncusInstance, error) {
	output, err := v.execInVMQuiet("incus", []string{"list", "--format", "json"}, sshCommandTimeout)
	if err != nil {
		return nil, err
	}
	var instances []IncusInstance
	if err := json.Unmarshal([]byte(output), &instances); err != nil {
		return nil, werror.Wrap(err, "failed to parse instances JSON")
	}
	return instances, nil
}

// getOperations lists Incus operations, including recently finished ones.
func (v *IncusVirt) getOperations() ([]IncusOperation, error) {
	output, err := v.execInVMQuiet("incus", []string{"operation", "list", "--format", "json"}, sshCommandTimeout)
	if err != nil {
		return nil, err
	}
	var operations []IncusOperation
	if err := json.Unmarshal([]byte(output), &operations); err != nil {
		return nil, werror.Wrap(err, "failed to parse operations JSON")
	}
	return operations, nil
}

// launchInstance launches the instance and waits for it to go idle. If one with that name already
// exists it only waits, without comparing its config.
func (v *IncusVirt) launchInstance(config *IncusInstanceConfig) error {
	exists, err := v.instanceExists(config.Name)
	if err != nil {
		return werror.Wrap(err, "failed to check if instance exists")
	}

	if exists {
		deadline := time.Now().Add(instanceExistsWaitTimeout)
		if err := v.pollUntilNotBusy(config.Name, 0, deadline); err != nil {
			return werror.Wrap(err, "instance exists but is still busy after waiting")
		}
		return nil
	}

	args := v.buildLaunchArgs(config)
	message := fmt.Sprintf("Creating Incus instance %s", config.Name)
	launchArgs := v.addQuietFlag(args)
	_, err = v.execInVMProgress(message, "incus", launchArgs...)
	if err != nil {
		return v.handleInstanceLaunchError(config.Name, message, args, err)
	}

	if err := v.pollUntilNotBusy(config.Name, maxIterationsForLaunch, time.Time{}); err != nil {
		return werror.Wrap(err, "instance is still busy after launch, cannot proceed")
	}

	return nil
}

// buildLaunchArgs returns the "incus launch" args. With a static IPv4 it leaves out --network, since
// eth0 is configured separately. Only Config values with spaces get quoted.
func (v *IncusVirt) buildLaunchArgs(config *IncusInstanceConfig) []string {
	args := []string{"launch", config.Image, config.Name}
	if !v.shell.IsVerbose() {
		args = append(args, "--quiet")
	}

	if config.Type == "vm" {
		args = append(args, "--vm")
	}

	if config.Network != "" && config.IPv4 == "" {
		args = append(args, "--network", config.Network)
	}

	for key, value := range config.Config {
		configValue := fmt.Sprintf("%s=%s", key, value)
		if strings.Contains(value, " ") {
			configValue = fmt.Sprintf("%s=\"%s\"", key, value)
		}
		args = append(args, "--config", configValue)
	}

	if len(config.Resources) > 0 {
		for key, value := range config.Resources {
			args = append(args, "--config", fmt.Sprintf("%s=%s", key, value))
		}
	}

	if len(config.Profiles) > 0 {
		for _, profile := range config.Profiles {
			args = append(args, "--profile", profile)
		}
	}

	return args
}

// handleInstanceLaunchError recovers from a failed launch. It returns nil if the instance turns out to
// exist and is idle, and retries once if it was only busy.
func (v *IncusVirt) handleInstanceLaunchError(instanceName, message string, args []string, launchErr error) error {
	exists, checkErr := v.instanceExists(instanceName)
	if checkErr == nil && exists {
		return v.ensureInstanceNotBusy(instanceName, "instance exists but is busy")
	}

	busy, checkErr := v.instanceIsBusy(instanceName)
	if checkErr == nil && busy {
		if err := v.waitForInstanceReady(instanceName, 0); err != nil {
			return werror.Wrap(err, "instance is busy")
		}
		updateArgs := v.addQuietFlag(args)
		_, err := v.execInVMProgress(message, "incus", updateArgs...)
		if err != nil {
			exists, checkErr := v.instanceExists(instanceName)
			if checkErr == nil && exists {
				return v.ensureInstanceNotBusy(instanceName, "instance exists but is busy")
			}
			return werror.Wrap(err, "failed to launch Incus instance after wait")
		}
		return nil
	}

	return werror.Wrap(launchErr, "failed to launch Incus instance")
}

// ensureInstanceNotBusy waits for the default timeout, wrapping any failure with errorPrefix.
func (v *IncusVirt) ensureInstanceNotBusy(instanceName, errorPrefix string) error {
	maxWait := v.getMaxWaitTimeout(0)
	deadline := time.Now().Add(maxWait)
	if err := v.pollUntilNotBusy(instanceName, 0, deadline); err != nil {
		return werror.Wrap(err, "%s", errorPrefix)
	}
	return nil
}

// stopInstanceIfRunning stops a running instance and verifies it stopped. The bool reports whether it
// was running, so the caller knows to start it again.
func (v *IncusVirt) stopInstanceIfRunning(instanceName, errorPrefix string) (bool, error) {
	instances, err := v.getInstances()
	if err != nil {
		return false, werror.Wrap(err, "failed to check if instance is running")
	}

	running := v.isRunning(instances, instanceName)
	if !running {
		return false, nil
	}

	_, err = v.execInVM("incus", v.addQuietFlag([]string{"stop", instanceName})...)
	if err != nil {
		instances, checkErr := v.getInstances()
		if checkErr != nil {
			return false, werror.Wrap(checkErr, "failed to verify instance state after stop attempt")
		}
		if v.isRunning(instances, instanceName) {
			return false, werror.Wrap(err, "%s", errorPrefix)
		}
	}

	if err := v.pollUntilNotBusy(instanceName, maxIterationsForStop, time.Time{}); err != nil {
		return false, werror.Wrap(err, "instance is still busy after stop")
	}

	instances, err = v.getInstances()
	if err != nil {
		return false, werror.Wrap(err, "failed to verify instance stopped")
	}
	if v.isRunning(instances, instanceName) {
		return false, fmt.Errorf("instance is still running after stop")
	}

	return true, nil
}

// startInstance runs "incus start", wrapping any failure with errorPrefix. It doesn't wait or verify.
func (v *IncusVirt) startInstance(instanceName, errorPrefix string) error {
	_, err := v.execInVM("incus", v.addQuietFlag([]string{"start", instanceName})...)
	if err != nil {
		return werror.Wrap(err, "%s", errorPrefix)
	}
	return nil
}

// ensureInstanceRunning starts the instance if it isn't running. A failed start is fine if it's
// running anyway, but a successful one isn't verified.
func (v *IncusVirt) ensureInstanceRunning(instanceName string) error {
	instances, err := v.getInstances()
	if err != nil {
		return werror.Wrap(err, "failed to check if instance is running")
	}
	if !v.isRunning(instances, instanceName) {
		_, err := v.execInVM("incus", v.addQuietFlag([]string{"start", instanceName})...)
		if err != nil {
			instances, checkErr := v.getInstances()
			if checkErr == nil && v.isRunning(instances, instanceName) {
				return nil
			}
			return werror.Wrap(err, "failed to start instance")
		}
	}
	return nil
}

// deleteInstance force-deletes an instance, treating a missing one as done. An unreachable VM also
// returns nil, so teardown can proceed, though the busy wait can still fail.
func (v *IncusVirt) deleteInstance(name string) error {
	exists, err := v.instanceExists(name)
	if err != nil {
		if isSSHError(err) {
			return nil
		}
		return werror.Wrap(err, "failed to check if instance exists")
	}
	if !exists {
		return nil
	}

	deadline := time.Now().Add(deleteInstanceWaitTimeout)
	if err := v.pollUntilNotBusy(name, 0, deadline); err != nil {
		return werror.Wrap(err, "failed to wait for instance to be ready")
	}

	args := []string{"delete", name, "--force"}
	args = v.addQuietFlag(args)
	message := fmt.Sprintf("Deleting Incus instance %s", name)
	_, err = v.execInVMProgress(message, "incus", args...)
	if err != nil {
		if isSSHError(err) {
			return nil
		}
		exists, checkErr := v.instanceExists(name)
		if checkErr == nil && !exists {
			return nil
		}
		return werror.Wrap(err, "failed to delete Incus instance")
	}

	return nil
}
