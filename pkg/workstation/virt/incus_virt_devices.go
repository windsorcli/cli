// Device management for Incus instances. The eth0 methods stop a running instance, make the change, and
// start it again, so an error in between can leave it stopped. addDevice changes the instance as it is.

package virt

import (
	"fmt"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/werror"
)

// =============================================================================
// Private Methods
// =============================================================================

// deviceExists reports whether the instance has the device, including ones inherited from profiles.
// A missing instance is false, not an error.
func (v *IncusVirt) deviceExists(instanceName, deviceName string) (bool, error) {
	instances, err := v.getInstances()
	if err != nil {
		return false, err
	}
	for _, instance := range instances {
		if instance.Name == instanceName {
			if instance.ExpandedDevices != nil {
				_, exists := instance.ExpandedDevices[deviceName]
				return exists, nil
			}
			return false, nil
		}
	}
	return false, nil
}

// configureNetworkDevice adds eth0 with the configured static IP, or updates it if it's there.
func (v *IncusVirt) configureNetworkDevice(config *IncusInstanceConfig) error {
	exists, err := v.deviceExists(config.Name, "eth0")
	if err != nil {
		return werror.Wrap(err, "failed to check if network device exists")
	}

	if !exists {
		return v.addNetworkDevice(config)
	}

	return v.updateNetworkDevice(config)
}

// addNetworkDevice adds eth0 on config.Network with a static IP, restarting a running instance.
// An add that errors still counts as success if the device shows up.
func (v *IncusVirt) addNetworkDevice(config *IncusInstanceConfig) error {
	if err := v.pollUntilNotBusy(config.Name, maxIterationsForDevice, time.Time{}); err != nil {
		return werror.Wrap(err, "instance is busy, cannot add network device")
	}

	wasRunning, err := v.stopInstanceIfRunning(config.Name, "failed to stop instance to add network device")
	if err != nil {
		return err
	}

	deviceArgs := []string{"config", "device", "add", config.Name, "eth0", "nic", fmt.Sprintf("network=%s", config.Network), fmt.Sprintf("ipv4.address=%s", config.IPv4)}
	deviceArgs = v.addQuietFlag(deviceArgs)
	_, err = v.execInVM("incus", deviceArgs...)
	if err != nil {
		originalErr := err

		if isBusyError(err) {
			if err := v.pollUntilNotBusy(config.Name, maxIterationsForLaunch, time.Time{}); err != nil {
				return werror.Wrap(originalErr, "instance is still busy after waiting, cannot add device")
			}

			_, retryErr := v.execInVM("incus", v.addQuietFlag(deviceArgs)...)
			if retryErr != nil {
				exists, checkErr := v.deviceExists(config.Name, "eth0")
				if checkErr != nil {
					return werror.Wrap(checkErr, "failed to check if device exists after retry")
				}
				if !exists {
					return werror.Wrap(retryErr, "failed to add network device after retry")
				}
			}
		} else {
			exists, checkErr := v.deviceExists(config.Name, "eth0")
			if checkErr != nil {
				return werror.Wrap(checkErr, "failed to check if device exists")
			}
			if !exists {
				return werror.Wrap(originalErr, "failed to add network device")
			}
		}
	}

	if wasRunning {
		return v.startInstance(config.Name, "failed to start instance after adding network device")
	}

	return nil
}

// updateNetworkDevice changes eth0's static IP, doing nothing if it already matches. If "device set"
// fails, as it does for a profile-inherited device, it falls back to "device override".
func (v *IncusVirt) updateNetworkDevice(config *IncusInstanceConfig) error {
	getArgs := []string{"config", "device", "get", config.Name, "eth0", "ipv4.address"}
	getArgs = v.addQuietFlag(getArgs)
	currentIP, err := v.execInVMQuiet("incus", getArgs, sshCommandTimeout)
	if err == nil && strings.TrimSpace(currentIP) == config.IPv4 {
		return nil
	}

	if err := v.pollUntilNotBusy(config.Name, maxIterationsForDevice, time.Time{}); err != nil {
		return werror.Wrap(err, "instance is busy, cannot update network device")
	}

	wasRunning, err := v.stopInstanceIfRunning(config.Name, "failed to stop instance to configure network")
	if err != nil {
		return err
	}

	setArgs := []string{"config", "device", "set", config.Name, "eth0", fmt.Sprintf("ipv4.address=%s", config.IPv4)}
	setArgs = v.addQuietFlag(setArgs)
	_, err = v.execInVM("incus", setArgs...)
	if err != nil {
		originalErr := err

		if isBusyError(err) {
			if err := v.pollUntilNotBusy(config.Name, maxIterationsForLaunch, time.Time{}); err != nil {
				return werror.Wrap(originalErr, "instance is still busy after waiting, cannot set network device")
			}

			_, retryErr := v.execInVM("incus", v.addQuietFlag(setArgs)...)
			if retryErr != nil {
				err = retryErr
			} else {
				err = nil
			}
		}

		if err != nil {
			if err := v.pollUntilNotBusy(config.Name, maxIterationsForLaunch, time.Time{}); err != nil {
				return werror.Wrap(err, "instance is still busy, cannot override network device")
			}
			overrideArgs := []string{"config", "device", "override", config.Name, "eth0", fmt.Sprintf("ipv4.address=%s", config.IPv4)}
			overrideArgs = v.addQuietFlag(overrideArgs)
			_, err = v.execInVM("incus", overrideArgs...)
			if err != nil {
				if err := v.pollUntilNotBusy(config.Name, maxIterationsForLaunch, time.Time{}); err != nil {
					return werror.Wrap(err, "instance is still busy, cannot retry override")
				}
				_, retryErr := v.execInVM("incus", v.addQuietFlag(overrideArgs)...)
				if retryErr != nil {
					return werror.Wrap(retryErr, "failed to override network device with static IP")
				}
			}
		}
	}

	if wasRunning {
		return v.startInstance(config.Name, "failed to start instance after configuring network")
	}

	return nil
}

// addNonNetworkDevices adds every configured device except eth0, in random order. Devices without a
// type are skipped.
func (v *IncusVirt) addNonNetworkDevices(config *IncusInstanceConfig) error {
	for deviceName, deviceConfig := range config.Devices {
		if deviceName == "eth0" {
			continue
		}
		deviceType := deviceConfig["type"]
		if deviceType == "" {
			continue
		}
		if err := v.addDevice(config.Name, deviceName, deviceConfig); err != nil {
			return err
		}
	}
	return nil
}

// addDevice attaches a device unless one with that name exists, without comparing its settings. For
// disks, a missing source path is created in the VM first.
func (v *IncusVirt) addDevice(instanceName, deviceName string, deviceConfig map[string]string) error {
	exists, err := v.deviceExists(instanceName, deviceName)
	if err != nil {
		return werror.Wrap(err, "failed to check if device %s exists", deviceName)
	}
	if exists {
		return nil
	}

	deviceType := deviceConfig["type"]
	if deviceType == "disk" {
		if source, ok := deviceConfig["source"]; ok {
			if err := v.ensureFileExists(source); err != nil {
				return werror.Wrap(err, "failed to ensure source file exists for device %s", deviceName)
			}
		}
	}

	deviceArgs := []string{"config", "device", "add", instanceName, deviceName, deviceType}
	for k, v := range deviceConfig {
		if k != "type" {
			deviceArgs = append(deviceArgs, fmt.Sprintf("%s=%s", k, v))
		}
	}
	deviceArgs = v.addQuietFlag(deviceArgs)
	_, err = v.execInVM("incus", deviceArgs...)
	if err != nil {
		exists, checkErr := v.deviceExists(instanceName, deviceName)
		if checkErr != nil || !exists {
			return werror.Wrap(err, "failed to add device %s", deviceName)
		}
	}
	return nil
}
