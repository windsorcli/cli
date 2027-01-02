// Runs the workstation VM with Colima, under the profile windsor-<context>. Writes the profile's
// colima.yaml, starts the VM, and deletes it along with its data on the way down. A VM that's already
// running is reused as is, so config changes don't reach it until it's restarted.

package virt

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	colimaConfig "github.com/abiosoft/colima/config"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/runtime"
)

// =============================================================================
// Constants
// =============================================================================

// colimaNoAddressHint is shown when the VM starts but never reports an IP address.
const colimaNoAddressHint = "Run colima list to see the VM state. Then run windsor down --clean and windsor up again."

// colimaMountMismatchHint is shown when a running VM lacks a mount. The placeholder is the profile.
const colimaMountMismatchHint = "Run 'colima stop %s' to stop the VM. Then run 'windsor up' again to start it with the new mount."

// colimaDiskLockHint is shown for a stale Lima disk lock. Placeholders are the Lima home and disk.
const colimaDiskLockHint = "Run 'LIMA_HOME=%s limactl disk unlock %s' to remove the stale lock. Then run 'windsor up' again."

// limaDiskLockPattern pulls the disk name from Lima's attach error, whichever way the log quotes it.
var limaDiskLockPattern = regexp.MustCompile("could not attach disk \\\\?[`\"]([A-Za-z0-9._-]+)\\\\?[`\"]")

// testForceMemoryOverflow lets tests reach the memory overflow branch of getDefaultValues.
var testForceMemoryOverflow = false

// testRetryAttempts is how many times startColima polls for an address. Tests lower it.
var testRetryAttempts = 10

// =============================================================================
// Types
// =============================================================================

// ColimaVirt is a VM managed by the colima CLI.
type ColimaVirt struct {
	*BaseVirt
}

// =============================================================================
// Constructor
// =============================================================================

// NewColimaVirt returns a ColimaVirt for rt. It panics if rt is nil or incomplete.
func NewColimaVirt(rt *runtime.Runtime) *ColimaVirt {
	if rt == nil {
		panic("runtime is required")
	}

	return &ColimaVirt{
		BaseVirt: NewBaseVirt(rt),
	}
}

// =============================================================================
// Public Methods
// =============================================================================

// Up starts the VM and records its address in workstation.address. If the VM already has an address
// it isn't restarted, but Up fails if it doesn't mount the project root.
func (v *ColimaVirt) Up(ctx context.Context) error {
	info, err := v.getVMInfo()
	if err == nil && info.Address != "" {
		if err := v.checkRunningMounts(); err != nil {
			return err
		}
		if err := v.configHandler.Set("workstation.address", info.Address); err != nil {
			return werror.Wrap(err, "failed to set VM address in config handler")
		}
		return nil
	}

	return presenter.Track(ctx, "vm:colima", "Creating Colima VM", func(ctx context.Context) error {
		info, err = v.startColima()
		if err != nil {
			return werror.Wrap(err, "failed to start Colima VM")
		}
		if info.Address != "" {
			if err := v.configHandler.Set("workstation.address", info.Address); err != nil {
				return werror.Wrap(err, "failed to set VM address in config handler")
			}
		}
		return nil
	})
}

// Down stops the VM and force-deletes it, including its data disk. A failed stop is ignored, and
// only the delete can return an error.
func (v *ColimaVirt) Down(ctx context.Context) error {
	return presenter.Track(ctx, "vm:colima", "Deleting Colima VM", func(ctx context.Context) error {
		contextName := v.configHandler.GetContext()
		profileName := fmt.Sprintf("windsor-%s", contextName)
		_, _ = v.shell.ExecSilent("colima", "stop", profileName)
		return v.executeColimaCommand("delete", "--data")
	})
}

// WriteConfig generates colima.yaml for the context, replacing any existing file. It does nothing
// unless workstation.runtime is colima. Note that the VM type follows the host arch, even if vm.arch
// asks for a different one.
func (v *ColimaVirt) WriteConfig() error {
	context := v.configHandler.GetContext()

	if v.configHandler.GetString("workstation.runtime") != "colima" {
		return nil
	}

	cpu, disk, memory, hostname, arch := v.getDefaultValues(context)
	vmType := "qemu"
	mountType := "sshfs"
	if v.getArch() == "aarch64" {
		vmType = "vz"
		mountType = "virtiofs"
	}

	cpu = v.configHandler.GetInt("vm.cpu", cpu)
	disk = v.configHandler.GetInt("vm.disk", disk)
	memory = v.configHandler.GetInt("vm.memory", memory)

	archValue := v.configHandler.GetString("vm.arch")
	if archValue != "" {
		arch = archValue
	}

	runtime := "docker"
	nestedVirtualization := false
	if v.configHandler.GetString("platform") == "incus" {
		runtime = "incus"
		nestedVirtualization = true
	}

	colimaConfig := &colimaConfig.Config{
		CPU:      cpu,
		Disk:     disk,
		Memory:   float32(memory),
		Arch:     arch,
		Runtime:  runtime,
		Hostname: hostname,
		Kubernetes: colimaConfig.Kubernetes{
			Enabled: false,
		},
		ActivateRuntime: ptrBool(true),
		Network: func() colimaConfig.Network {
			network := colimaConfig.Network{
				Address:         true,
				DNSResolvers:    []net.IP{},
				DNSHosts:        map[string]string{},
				HostAddresses:   false,
				Mode:            "shared",
				BridgeInterface: "",
				PreferredRoute:  false,
			}
			return network
		}(),
		ForwardAgent:         false,
		VMType:               vmType,
		VZRosetta:            false,
		NestedVirtualization: nestedVirtualization,
		MountType:            mountType,
		MountINotify:         true,
		CPUType:              "",
		Provision:            v.getProvisionScripts(),
		SSHConfig:            true,
		SSHPort:              0,
		Mounts:               colimaMountsForProjectRoot(v.BaseVirt.projectRoot),
		Env:                  map[string]string{},
	}

	homeDir, err := v.BaseVirt.shims.UserHomeDir()
	if err != nil {
		return werror.Wrap(err, "error retrieving user home directory")
	}
	colimaDir := filepath.Join(homeDir, fmt.Sprintf(".colima/windsor-%s", context))
	if err := v.BaseVirt.shims.MkdirAll(colimaDir, 0755); err != nil {
		return werror.Wrap(err, "error creating colima directory")
	}
	tempFilePath := filepath.Join(colimaDir, "colima.yaml.tmp")

	var buf bytes.Buffer
	encoder := v.BaseVirt.shims.NewYAMLEncoder(&buf)
	if err := encoder.Encode(colimaConfig); err != nil {
		return werror.Wrap(err, "error encoding yaml")
	}
	if err := encoder.Close(); err != nil {
		return werror.Wrap(err, "error closing encoder")
	}

	if err := v.BaseVirt.shims.WriteFile(tempFilePath, buf.Bytes(), 0644); err != nil {
		return werror.Wrap(err, "error writing to temporary file")
	}
	defer func() { _ = v.BaseVirt.shims.Remove(tempFilePath) }()

	finalFilePath := filepath.Join(colimaDir, "colima.yaml")
	if err := v.BaseVirt.shims.Rename(tempFilePath, finalFilePath); err != nil {
		return werror.Wrap(err, "error renaming temporary file to colima config file")
	}
	return nil
}

// =============================================================================
// Private Methods
// =============================================================================

// colimaMountsForProjectRoot returns a writable mount of the project root so bind mounts work inside
// the VM. A blank root returns nil, which leaves Colima's default mounts in place.
func colimaMountsForProjectRoot(projectRoot string) []colimaConfig.Mount {
	trimmed := strings.TrimSpace(projectRoot)
	if trimmed == "" {
		return nil
	}
	location := filepath.Clean(trimmed)
	return []colimaConfig.Mount{
		{Location: location, Writable: true},
	}
}

// checkRunningMounts fails if the running VM lacks the project root mount, going by Lima's
// lima.yaml. It's best effort: if that file can't be read or parsed, the check passes.
func (v *ColimaVirt) checkRunningMounts() error {
	wanted := colimaMountsForProjectRoot(v.BaseVirt.projectRoot)
	if len(wanted) == 0 {
		return nil
	}
	homeDir, err := v.BaseVirt.shims.UserHomeDir()
	if err != nil {
		return nil
	}
	profileName := v.getProfileName()
	data, err := v.BaseVirt.shims.ReadFile(filepath.Join(homeDir, ".colima", "_lima", "colima-"+profileName, "lima.yaml"))
	if err != nil {
		return nil
	}
	var limaConfig struct {
		Mounts []struct {
			Location string `yaml:"location"`
		} `yaml:"mounts"`
	}
	if err := v.BaseVirt.shims.YamlUnmarshal(data, &limaConfig); err != nil {
		return nil
	}
	running := make(map[string]bool, len(limaConfig.Mounts))
	for _, mount := range limaConfig.Mounts {
		running[filepath.Clean(mount.Location)] = true
	}
	for _, mount := range wanted {
		if !running[mount.Location] {
			return werror.New(
				fmt.Sprintf("the running Colima VM does not mount %s", mount.Location),
				fmt.Sprintf(colimaMountMismatchHint, profileName),
				nil,
			)
		}
	}
	return nil
}

// getVMInfo returns what "colima ls" reports for the context's profile, with sizes converted to GB.
// It gives up after 5 seconds in case colima hangs.
func (v *ColimaVirt) getVMInfo() (VMInfo, error) {
	contextName := v.configHandler.GetContext()

	command := "colima"
	args := []string{"ls", "--profile", fmt.Sprintf("windsor-%s", contextName), "--json"}
	out, err := v.shell.ExecSilentWithTimeout(command, args, 5*time.Second)
	if err != nil {
		return VMInfo{}, err
	}

	var colimaData struct {
		Address string `json:"address"`
		Arch    string `json:"arch"`
		CPUs    int    `json:"cpus"`
		Disk    int    `json:"disk"`
		Memory  int    `json:"memory"`
		Name    string `json:"name"`
		Runtime string `json:"runtime"`
		Status  string `json:"status"`
	}
	if err := v.BaseVirt.shims.JsonUnmarshal([]byte(out), &colimaData); err != nil {
		return VMInfo{}, err
	}

	memoryGB := colimaData.Memory / (1024 * 1024 * 1024)
	diskGB := colimaData.Disk / (1024 * 1024 * 1024)

	vmInfo := VMInfo{
		Address: colimaData.Address,
		Arch:    colimaData.Arch,
		CPUs:    colimaData.CPUs,
		Disk:    diskGB,
		Memory:  memoryGB,
		Name:    colimaData.Name,
	}

	return vmInfo, nil
}

// getArch returns the host arch in Colima's naming (x86_64, aarch64). Others pass through unchanged.
func (v *ColimaVirt) getArch() string {
	switch arch := v.shims.GOARCH(); arch {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	default:
		return arch
	}
}

// getDefaultValues returns cpu, disk GB, memory GB, hostname, and arch. With a cluster driver set,
// cpu and memory are sized from the node topology, otherwise they're half the host's.
func (v *ColimaVirt) getDefaultValues(context string) (int, int, int, string, string) {
	disk := 100
	hostname := fmt.Sprintf("windsor-%s", context)
	arch := v.getArch()

	clusterEnabled := v.configHandler.GetString("cluster.driver", "") != ""
	if values, err := v.configHandler.GetContextValues(); err == nil && values != nil {
		if clusterMap, ok := values["cluster"].(map[string]any); ok {
			if driver, ok := clusterMap["driver"].(string); ok {
				clusterEnabled = driver != ""
			}
		}
	}

	if clusterEnabled {
		cpu, memory := v.calculateVMResources()
		return cpu, disk, memory, hostname, arch
	}

	cpu := v.BaseVirt.shims.NumCPU() / 2
	vmStat, err := v.BaseVirt.shims.VirtualMemory()
	var memory int
	if err != nil {
		memory = 2
	} else {
		totalMemoryGB := vmStat.Total / (1024 * 1024 * 1024)
		halfMemoryGB := totalMemoryGB / 2

		if testForceMemoryOverflow || halfMemoryGB > uint64(math.MaxInt) {
			memory = math.MaxInt
		} else {
			memory = int(halfMemoryGB)
		}
	}

	return cpu, disk, memory, hostname, arch
}

// calculateVMResources returns the vCPUs and memory GB needed for the cluster nodes plus overhead.
// Default node sizes mirror the ones core applies, so keep the constants package in step with core.
// It warns if the host is too small, even when vm.cpu or vm.memory later override the result.
func (v *ColimaVirt) calculateVMResources() (int, int) {
	const (
		vmAndServiceCPUOverhead    = 1
		vmAndServiceMemoryOverhead = 3
		minCPU                     = 2
		minMemory                  = 4
		hostMemoryReserveGB        = 4
	)

	controlPlaneCount := v.configHandler.GetInt("cluster.controlplanes.count", 1)
	controlPlaneCPU := v.configHandler.GetInt("cluster.controlplanes.cpu", 0)
	controlPlaneMemory := v.configHandler.GetInt("cluster.controlplanes.memory", 0)

	workerCount := v.configHandler.GetInt("cluster.workers.count", 0)
	workerCPU := v.configHandler.GetInt("cluster.workers.cpu", 0)
	workerMemory := v.configHandler.GetInt("cluster.workers.memory", 0)

	if controlPlaneCPU == 0 {
		if workerCount > 0 {
			controlPlaneCPU = constants.DefaultControlPlaneCPUDedicated
		} else {
			controlPlaneCPU = constants.DefaultControlPlaneCPUSchedulable
		}
	}
	if controlPlaneMemory == 0 {
		if workerCount > 0 {
			controlPlaneMemory = constants.DefaultControlPlaneMemoryDedicated
		} else {
			controlPlaneMemory = constants.DefaultControlPlaneMemorySchedulable
		}
	}
	if workerCount > 0 {
		if workerCPU == 0 {
			workerCPU = constants.DefaultWorkerCPU
		}
		if workerMemory == 0 {
			workerMemory = constants.DefaultWorkerMemory
		}
	}

	totalNodeCPU := (controlPlaneCount * controlPlaneCPU) + (workerCount * workerCPU)
	totalNodeMemory := (controlPlaneCount * controlPlaneMemory) + (workerCount * workerMemory)

	cpu := totalNodeCPU + vmAndServiceCPUOverhead
	memory := totalNodeMemory + vmAndServiceMemoryOverhead

	if cpu < minCPU {
		cpu = minCPU
	}
	if memory < minMemory {
		memory = minMemory
	}

	v.validateVMResources(cpu, memory, hostMemoryReserveGB)

	return cpu, memory
}

// validateVMResources warns if the VM wants more CPUs than the host has, or more memory than is left
// after the OS reserve. It never fails.
func (v *ColimaVirt) validateVMResources(cpu, memory, hostMemoryReserveGB int) {
	hostCPU := v.BaseVirt.shims.NumCPU()
	if cpu > hostCPU {
		presenter.Warn(presenter.Background(), fmt.Sprintf(
			"Cluster configuration requires %d vCPUs, but host only has %d cores.\nReduce cluster.controlplanes.cpu or cluster.workers.cpu, or reduce the node count.",
			cpu, hostCPU))
	}

	vmStat, err := v.BaseVirt.shims.VirtualMemory()
	if err != nil {
		return
	}
	hostMemoryGBUint64 := vmStat.Total / (1024 * 1024 * 1024)
	var hostMemoryGB int
	if hostMemoryGBUint64 > uint64(math.MaxInt) {
		hostMemoryGB = math.MaxInt
	} else {
		hostMemoryGB = int(hostMemoryGBUint64)
	}
	availableMemoryGB := int(math.Max(float64(hostMemoryGB-hostMemoryReserveGB), 0))

	if memory > availableMemoryGB {
		presenter.Warn(presenter.Background(), fmt.Sprintf(
			"Cluster configuration requires %dGB memory, but only %dGB available (host has %dGB, reserving %dGB for OS).\nReduce cluster.controlplanes.memory or cluster.workers.memory, or reduce the node count.",
			memory, availableMemoryGB, hostMemoryGB, hostMemoryReserveGB))
	}
}

// executeColimaCommand runs "colima <action> windsor-<context>" with progress output. Note that
// delete gets --force, so colima won't ask for confirmation.
func (v *ColimaVirt) executeColimaCommand(action string, additionalArgs ...string) error {
	contextName := v.configHandler.GetContext()
	command := "colima"
	args := []string{action, fmt.Sprintf("windsor-%s", contextName)}
	args = append(args, additionalArgs...)
	if action == "delete" {
		args = append(args, "--force")
		output, err := v.shell.ExecProgress("Deleting Colima VM", command, args...)
		if err != nil {
			return werror.Wrap(err, "failed to run %s %v, output: %s", command, args, output)
		}
		return nil
	}
	output, err := v.shell.ExecProgress(fmt.Sprintf("Running %s", command), command, args...)
	if err != nil {
		return werror.Wrap(err, "failed to run %s %v, output: %s", command, args, output)
	}
	return nil
}

// startColima runs "colima start" and polls with linear backoff until the VM has an address. A stale
// Lima disk lock is reported with the command that clears it. An earlier poll error wins over the
// timeout error.
func (v *ColimaVirt) startColima() (VMInfo, error) {
	contextName := v.configHandler.GetContext()

	command := "colima"
	args := []string{"start", fmt.Sprintf("windsor-%s", contextName)}

	output, err := v.shell.ExecProgress(fmt.Sprintf("Running %s", command), command, args...)
	if err != nil {
		if disk, locked := lockedLimaDisk(output); locked {
			if disk == "" {
				disk = "colima-" + v.getProfileName()
			}
			limaHome := filepath.Join("~", ".colima", "_lima")
			if homeDir, homeErr := v.BaseVirt.shims.UserHomeDir(); homeErr == nil {
				limaHome = filepath.Join(homeDir, ".colima", "_lima")
			}
			return VMInfo{}, werror.New(
				fmt.Sprintf("Lima has a stale lock on the disk %s", disk),
				fmt.Sprintf(colimaDiskLockHint, limaHome, disk),
				werror.Wrap(err, "failed to run %s %v, output: %s", command, args, output),
			)
		}
		return VMInfo{}, werror.Wrap(err, "failed to run %s %v, output: %s", command, args, output)
	}

	var info VMInfo
	var lastErr error
	for i := range make([]int, testRetryAttempts) {
		info, err = v.getVMInfo()
		if err != nil {
			lastErr = werror.Wrap(err, "failed to retrieve Colima info")
			time.Sleep(time.Duration(RETRY_WAIT*(i+1)) * time.Second)
			continue
		}
		if info.Address != "" {
			return info, nil
		}
		time.Sleep(time.Duration(RETRY_WAIT*(i+1)) * time.Second)
	}

	if lastErr != nil {
		return VMInfo{}, lastErr
	}

	return VMInfo{}, werror.New("timed out waiting for Colima VM to get an IP address", colimaNoAddressHint, nil)
}

// getProvisionScripts loads br_netfilter in the VM so bridged traffic passes through iptables.
func (v *ColimaVirt) getProvisionScripts() []colimaConfig.Provision {
	return []colimaConfig.Provision{
		{
			Mode:   "system",
			Script: "modprobe br_netfilter",
		},
	}
}

// getProfileName returns the Colima profile name, windsor-<context>.
func (v *ColimaVirt) getProfileName() string {
	contextName := v.configHandler.GetContext()
	return fmt.Sprintf("windsor-%s", contextName)
}

// execInVM runs a command in the VM over "colima ssh" and returns stdout. Args are joined unquoted
// into "sh -c", so the VM's shell splits and expands them.
func (v *ColimaVirt) execInVM(command string, args ...string) (string, error) {
	profileName := v.getProfileName()
	fullCommand := command
	if len(args) > 0 {
		fullCommand += " " + strings.Join(args, " ")
	}
	return v.shell.ExecSilent("colima", "ssh", "--profile", profileName, "--", "sh", "-c", fullCommand+" 2>/dev/null </dev/null")
}

// execInVMQuiet is execInVM with a timeout, for calls that could hang on a broken SSH connection.
func (v *ColimaVirt) execInVMQuiet(command string, args []string, timeout time.Duration) (string, error) {
	profileName := v.getProfileName()
	fullCommand := command
	if len(args) > 0 {
		fullCommand += " " + strings.Join(args, " ")
	}
	output, err := v.shell.ExecSilentWithTimeout("colima", []string{"ssh", "--profile", profileName, "--", "sh", "-c", fullCommand + " 2>/dev/null </dev/null"}, timeout)
	return output, err
}

// execInVMProgress is execInVM with a progress message. Unlike execInVM it doesn't redirect stderr
// or stdin.
func (v *ColimaVirt) execInVMProgress(message string, command string, args ...string) (string, error) {
	profileName := v.getProfileName()
	fullCommand := command
	if len(args) > 0 {
		fullCommand += " " + strings.Join(args, " ")
	}
	return v.shell.ExecProgress(message, "colima", "ssh", "--profile", profileName, "--", "sh", "-c", fullCommand)
}

// =============================================================================
// Helpers
// =============================================================================

// lockedLimaDisk reports whether output shows a disk locked by a Lima instance. The disk name may be
// empty even when locked is true.
func lockedLimaDisk(output string) (string, bool) {
	if !strings.Contains(output, "in use by instance") {
		return "", false
	}
	match := limaDiskLockPattern.FindStringSubmatch(output)
	if match == nil {
		return "", true
	}
	return match[1], true
}

// ptrBool returns a pointer to b.
func ptrBool(b bool) *bool {
	return &b
}

// =============================================================================
// Interface Compliance
// =============================================================================

// Compile-time interface checks.
var _ Virt = (*ColimaVirt)(nil)
var _ VirtualMachine = (*ColimaVirt)(nil)
