package tools

import (
	"strings"
	"testing"

	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/constants"
)

// =============================================================================
// Test Helpers
// =============================================================================

// TestMissingToolError checks that a registered key's error has the name, minimum and install page,
// and that an unknown key still gives a readable error.
func TestMissingToolError(t *testing.T) {
	t.Run("RegisteredKeyIncludesVendorInstallHint", func(t *testing.T) {
		// Given a key that is in the registry
		err := missingToolError("terraform")

		// Then the error includes the display name, minimum version, and vendor download URL
		// — the exact pieces operators need to resolve the failure via the vendor's own
		// install instructions (which encode platform-specific nuance we don't replicate).
		msg := errorText(err)
		expected := []string{"Terraform", constants.MinimumVersionTerraform, "https://developer.hashicorp.com/terraform/install", "not found on PATH"}
		for _, want := range expected {
			if !strings.Contains(msg, want) {
				t.Errorf("expected error to contain %q, got: %s", want, msg)
			}
		}
		if we := werror.Find(err); we == nil || we.Remediation != "Install Terraform from https://developer.hashicorp.com/terraform/install." {
			t.Errorf("expected the install page as the remediation, got: %v", we)
		}
	})

	t.Run("RegisteredKeyOmitsThirdPartyPackageManagers", func(t *testing.T) {
		// Given a key that is in the registry
		err := missingToolError("terraform")

		// Then the error must NOT mention third-party package managers (aqua, brew, etc.).
		// Operators get the vendor's authoritative install page only — pointing at a
		// distribution wrapper would put us on the hook for that wrapper's signing,
		// version-staleness, and platform-coverage gaps.
		msg := err.Error()
		for _, banned := range []string{"aqua g -i", "brew install", "Or via aqua"} {
			if strings.Contains(msg, banned) {
				t.Errorf("expected error to OMIT %q, got: %s", banned, msg)
			}
		}
	})

	t.Run("UnregisteredKeyFallsBackToBareMessage", func(t *testing.T) {
		// Given a key that is NOT in the registry (simulating a programmer typo in a
		// future check* function)
		err := missingToolError("nonexistent-tool")

		// Then the error still names the key and indicates it is required — no panic,
		// no install-hint scaffolding pretending to exist for a tool we know nothing about.
		msg := err.Error()
		if !strings.Contains(msg, "nonexistent-tool") {
			t.Errorf("expected fallback to mention the key name, got: %s", msg)
		}
		if strings.Contains(msg, "Install:") {
			t.Errorf("expected fallback to OMIT install hints, got: %s", msg)
		}
	})
}

// TestOutdatedToolError checks the below-minimum error, including an empty found version and an
// unknown key.
func TestOutdatedToolError(t *testing.T) {
	t.Run("RegisteredKeyShowsFoundAndMinimumVersions", func(t *testing.T) {
		// Given a registered key and a found version below minimum
		err := outdatedToolError("docker", "20.10.0")

		// Then both the found version and the minimum show up alongside the vendor install URL
		msg := errorText(err)
		expected := []string{"Docker", "20.10.0", "23.0.0", "below the minimum required version", "https://docs.docker.com/engine/install/"}
		for _, want := range expected {
			if !strings.Contains(msg, want) {
				t.Errorf("expected error to contain %q, got: %s", want, msg)
			}
		}
		if we := werror.Find(err); we == nil || !strings.HasPrefix(we.Remediation, "Upgrade Docker to 23.0.0 or later.") {
			t.Errorf("expected an upgrade remediation, got: %v", we)
		}
		for _, banned := range []string{"aqua g -i", "Or via aqua"} {
			if strings.Contains(msg, banned) {
				t.Errorf("expected error to OMIT %q, got: %s", banned, msg)
			}
		}
	})

	t.Run("EmptyFoundVersionRendersAsUnknown", func(t *testing.T) {
		// Given a registered key but extractVersion returned ""
		err := outdatedToolError("sops", "")

		// Then the message stays readable instead of producing "SOPS  is below..."
		msg := err.Error()
		if !strings.Contains(msg, "(unknown)") {
			t.Errorf("expected empty version to render as (unknown), got: %s", msg)
		}
	})

	t.Run("UnregisteredKeyFallsBackToBareMessage", func(t *testing.T) {
		// Given a key that is NOT in the registry
		err := outdatedToolError("ghost-tool", "0.0.1")

		// Then the bare fallback names the key and the found version, no install hints
		msg := err.Error()
		if !strings.Contains(msg, "ghost-tool") || !strings.Contains(msg, "0.0.1") {
			t.Errorf("expected fallback to mention key + version, got: %s", msg)
		}
		if strings.Contains(msg, "Install:") {
			t.Errorf("expected fallback to OMIT install hints, got: %s", msg)
		}
	})
}

// TestToolRegistry_KeysMatchCheckFunctions checks that a hand-kept list of binaries is registered. A
// new check has to be added to the list here, or this test won't notice a missing entry.
func TestToolRegistry_KeysMatchCheckFunctions(t *testing.T) {
	// tofu is listed because GetTerraformCommand can return it instead of terraform.
	expectedKeys := []string{"docker", "colima", "limactl", "terraform", "tofu", "op", "sops", "kubelogin", "aws", "az"}
	for _, key := range expectedKeys {
		if _, ok := toolRegistry[key]; !ok {
			t.Errorf("toolRegistry is missing %q — a check* function looks up this binary, so a missing entry would degrade its error to the bare fallback (no Download / aqua hints)", key)
		}
	}
}
