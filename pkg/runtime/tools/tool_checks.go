// Per-tool checks for BaseToolsManager (docker, colima, 1Password, sops, kubelogin), the x86-64-v2
// CPU check for Talos, and the version helpers. Versions come from scraping each tool's output.

package tools

import (
	"fmt"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
	"golang.org/x/sys/cpu"
)

// =============================================================================
// Constants
// =============================================================================

// checkCPUMicroarchitecture fails if an amd64 host lacks the x86-64-v2 features Talos needs, so it
// shows up at preflight instead of inside docker. A no-op on other architectures. It's a var so tests
// can stub it.
var checkCPUMicroarchitecture = func() error {
	if runtime.GOARCH != "amd64" {
		return nil
	}
	return checkX86V2Baseline(x86V2Features{
		HasCX16:   cpu.X86.HasCX16,
		HasPOPCNT: cpu.X86.HasPOPCNT,
		HasSSE3:   cpu.X86.HasSSE3,
		HasSSSE3:  cpu.X86.HasSSSE3,
		HasSSE41:  cpu.X86.HasSSE41,
		HasSSE42:  cpu.X86.HasSSE42,
	})
}

// =============================================================================
// Types
// =============================================================================

// x86V2Features holds the x86-64-v2 flags we check, as a value so tests don't depend on the host CPU.
type x86V2Features struct {
	HasCX16, HasPOPCNT, HasSSE3, HasSSSE3, HasSSE41, HasSSE42 bool
}

// =============================================================================
// Private Methods
// =============================================================================

// checkDocker checks that docker is on PATH and, outside colima, meets the minimum version. Output
// with no parseable version passes. Docker Compose isn't checked.
func (t *BaseToolsManager) checkDocker() error {
	if _, err := t.shims.LookPath("docker"); err != nil {
		return missingToolError("docker")
	}

	workstationRuntime := t.configHandler.GetString("workstation.runtime")
	isColimaMode := workstationRuntime == "colima"

	if !isColimaMode {
		output, err := t.shell.ExecSilentWithTimeout("docker", []string{"--version"}, 5*time.Second)
		if err != nil {
			return werror.Wrap(err, "docker --version failed")
		}
		dockerVersion := extractVersion(output)
		if dockerVersion != "" && compareVersion(dockerVersion, constants.MinimumVersionDocker) < 0 {
			return outdatedToolError("docker", dockerVersion)
		}
	}

	return nil
}

// checkColima checks that colima and limactl are on PATH and new enough. The incus platform needs a
// newer Lima.
func (t *BaseToolsManager) checkColima() error {
	if _, err := t.shims.LookPath("colima"); err != nil {
		return missingToolError("colima")
	}
	output, err := t.shell.ExecSilentWithTimeout("colima", []string{"version"}, 5*time.Second)
	if err != nil {
		return werror.Wrap(err, "colima version check failed")
	}
	colimaVersion := extractVersion(output)
	if colimaVersion == "" {
		return fmt.Errorf("failed to extract colima version")
	}
	if compareVersion(colimaVersion, constants.MinimumVersionColima) < 0 {
		return outdatedToolError("colima", colimaVersion)
	}

	if _, err := t.shims.LookPath("limactl"); err != nil {
		return missingToolError("limactl")
	}
	output, err = t.shell.ExecSilentWithTimeout("limactl", []string{"--version"}, 5*time.Second)
	if err != nil {
		return werror.Wrap(err, "limactl version check failed")
	}
	limactlVersion := extractVersion(output)
	if limactlVersion == "" {
		return fmt.Errorf("failed to extract limactl version")
	}
	minLima := constants.MinimumVersionLima
	if t.configHandler.GetString("platform") == "incus" {
		minLima = constants.MinimumVersionLimaIncus
	}
	if compareVersion(limactlVersion, minLima) < 0 {
		return outdatedToolError("limactl", limactlVersion)
	}

	return nil
}

// checkOnePassword checks that the 1Password CLI (op) is on PATH and meets the minimum version.
func (t *BaseToolsManager) checkOnePassword() error {
	if _, err := t.shims.LookPath("op"); err != nil {
		return missingToolError("op")
	}

	out, err := t.shell.ExecSilentWithTimeout("op", []string{"--version"}, 5*time.Second)
	if err != nil {
		return werror.Wrap(err, "1Password CLI --version failed")
	}

	version := extractVersion(out)
	if version == "" {
		return fmt.Errorf("failed to extract 1Password CLI version")
	}

	if compareVersion(version, constants.MinimumVersion1Password) < 0 {
		return outdatedToolError("op", version)
	}

	return nil
}

// checkSops checks that sops is on PATH and meets the minimum version.
func (t *BaseToolsManager) checkSops() error {
	if _, err := t.shims.LookPath("sops"); err != nil {
		return missingToolError("sops")
	}

	out, err := t.shell.ExecSilentWithTimeout("sops", []string{"--version"}, 5*time.Second)
	if err != nil {
		return werror.Wrap(err, "sops --version failed")
	}

	version := extractVersion(out)
	if version == "" {
		return fmt.Errorf("failed to extract SOPS CLI version")
	}

	if compareVersion(version, constants.MinimumVersionSOPS) < 0 {
		return outdatedToolError("sops", version)
	}

	return nil
}

// checkKubelogin checks kubelogin's presence and version. If a federated token file or client secret
// is in the env, it also requires AZURE_CLIENT_ID and AZURE_TENANT_ID.
func (t *BaseToolsManager) checkKubelogin() error {
	if _, err := t.shims.LookPath("kubelogin"); err != nil {
		return missingToolError("kubelogin")
	}

	out, err := t.shell.ExecSilentWithTimeout("kubelogin", []string{"--version"}, 5*time.Second)
	if err != nil {
		return werror.Wrap(err, "kubelogin --version failed")
	}

	version := extractVersion(out)
	if version == "" {
		return fmt.Errorf("failed to extract kubelogin version")
	}

	if compareVersion(version, constants.MinimumVersionKubelogin) < 0 {
		return outdatedToolError("kubelogin", version)
	}

	validationRules := []struct {
		triggerVar string
		authMethod string
	}{
		{"AZURE_FEDERATED_TOKEN_FILE", "Workload Identity"},
		{"AZURE_CLIENT_SECRET", "SPN"},
	}

	for _, rule := range validationRules {
		if t.shims.Getenv(rule.triggerVar) != "" {
			azureClientID := t.shims.Getenv("AZURE_CLIENT_ID")
			azureTenantID := t.shims.Getenv("AZURE_TENANT_ID")

			if azureClientID == "" {
				return werror.New(fmt.Sprintf("%s is set but AZURE_CLIENT_ID is missing. %s authentication needs both.", rule.triggerVar, rule.authMethod),
					fmt.Sprintf("Set AZURE_CLIENT_ID to the client ID of the Azure identity, or unset %s.", rule.triggerVar), nil)
			}
			if azureTenantID == "" {
				return werror.New(fmt.Sprintf("%s is set but AZURE_TENANT_ID is missing. %s authentication needs both.", rule.triggerVar, rule.authMethod),
					fmt.Sprintf("Set AZURE_TENANT_ID to the tenant ID of the Azure identity, or unset %s.", rule.triggerVar), nil)
			}
		}
	}

	return nil
}

// =============================================================================
// Helpers
// =============================================================================

// checkX86V2Baseline returns an error naming every x86-64-v2 feature missing from f.
func checkX86V2Baseline(f x86V2Features) error {
	var missing []string
	if !f.HasCX16 {
		missing = append(missing, "CMPXCHG16B")
	}
	if !f.HasPOPCNT {
		missing = append(missing, "POPCNT")
	}
	if !f.HasSSE3 {
		missing = append(missing, "SSE3")
	}
	if !f.HasSSSE3 {
		missing = append(missing, "SSSE3")
	}
	if !f.HasSSE41 {
		missing = append(missing, "SSE4.1")
	}
	if !f.HasSSE42 {
		missing = append(missing, "SSE4.2")
	}
	if len(missing) > 0 {
		return werror.New(fmt.Sprintf("The CPU lacks x86-64-v2 microarchitecture support (missing: %s). Talos in Docker needs a v2-capable host CPU.", strings.Join(missing, ", ")),
			"Run the Talos cluster in Docker on a host with an x86-64-v2 CPU.", nil)
	}
	return nil
}

// compareVersion returns -1, 0 or 1. Non-numeric parts count as 0, and 1.0 sorts below 1.0.0. A
// pre-release sorts below its release, and two pre-releases compare as strings.
func compareVersion(version1, version2 string) int {
	splitVersion := func(version string) (main, preRelease string) {
		parts := strings.SplitN(version, "-", 2)
		main = parts[0]
		if len(parts) > 1 {
			preRelease = parts[1]
		}
		return
	}

	main1, pre1 := splitVersion(version1)
	main2, pre2 := splitVersion(version2)

	v1 := strings.Split(main1, ".")
	v2 := strings.Split(main2, ".")
	length := len(v1)
	length = max(length, len(v2))

	for i := range make([]int, length) {
		var comp1, comp2 int

		if i < len(v1) {
			comp1, _ = strconv.Atoi(v1[i])
		}
		if i < len(v2) {
			comp2, _ = strconv.Atoi(v2[i])
		}

		if comp1 < comp2 {
			return -1
		}
		if comp1 > comp2 {
			return 1
		}
	}

	if len(v1) < len(v2) {
		return -1
	}
	if len(v1) > len(v2) {
		return 1
	}

	if pre1 == "" && pre2 == "" {
		return 0
	}
	if pre1 == "" {
		return 1
	}
	if pre2 == "" {
		return -1
	}
	return strings.Compare(pre1, pre2)
}

// extractVersion returns the first X.Y.Z in output, or "". Any pre-release suffix is dropped.
func extractVersion(output string) string {
	re := regexp.MustCompile(`\d+\.\d+\.\d+`)
	match := re.FindString(output)
	return match
}
