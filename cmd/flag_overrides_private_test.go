package cmd

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windsorcli/cli/internal/logging"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestApplyWorkstationFlagOverrides(t *testing.T) {
	t.Run("NoFlagsYieldNoOverrides", func(t *testing.T) {
		// Given no flags
		overrides := map[string]any{}

		// When the helper is applied
		applyWorkstationFlagOverrides(overrides, "", "")

		// Then no overrides are injected
		if len(overrides) != 0 {
			t.Errorf("Expected empty overrides, got %v", overrides)
		}
	})

	t.Run("VmDriverDockerDesktopInfersDockerPlatform", func(t *testing.T) {
		// Given --vm-driver docker-desktop and no --platform
		overrides := map[string]any{}

		// When the helper is applied
		applyWorkstationFlagOverrides(overrides, "docker-desktop", "")

		// Then workstation.runtime=docker-desktop and platform=docker are set
		if overrides["workstation.runtime"] != "docker-desktop" {
			t.Errorf("Expected workstation.runtime=docker-desktop, got %v", overrides["workstation.runtime"])
		}
		if overrides["platform"] != "docker" {
			t.Errorf("Expected inferred platform=docker, got %v", overrides["platform"])
		}
	})

	t.Run("VmDriverColimaIncusRemapsRuntimeAndPlatform", func(t *testing.T) {
		// Given --vm-driver colima-incus
		overrides := map[string]any{}

		// When the helper is applied
		applyWorkstationFlagOverrides(overrides, "colima-incus", "")

		// Then runtime is remapped to colima and platform is incus
		if overrides["workstation.runtime"] != "colima" {
			t.Errorf("Expected workstation.runtime=colima (remapped), got %v", overrides["workstation.runtime"])
		}
		if overrides["platform"] != "incus" {
			t.Errorf("Expected platform=incus, got %v", overrides["platform"])
		}
	})

	t.Run("ExplicitPlatformOverridesInference", func(t *testing.T) {
		// Given --vm-driver docker-desktop AND --platform aws
		overrides := map[string]any{}

		// When the helper is applied
		applyWorkstationFlagOverrides(overrides, "docker-desktop", "aws")

		// Then platform=aws wins and workstation.runtime=docker-desktop
		if overrides["platform"] != "aws" {
			t.Errorf("Expected explicit platform=aws, got %v", overrides["platform"])
		}
		if overrides["workstation.runtime"] != "docker-desktop" {
			t.Errorf("Expected workstation.runtime=docker-desktop, got %v", overrides["workstation.runtime"])
		}
	})

	t.Run("PlatformAloneIsSetWithoutVmDriver", func(t *testing.T) {
		// Given --platform metal with no --vm-driver
		overrides := map[string]any{}

		// When the helper is applied
		applyWorkstationFlagOverrides(overrides, "", "metal")

		// Then only platform is set, workstation.runtime is untouched
		if overrides["platform"] != "metal" {
			t.Errorf("Expected platform=metal, got %v", overrides["platform"])
		}
		if _, set := overrides["workstation.runtime"]; set {
			t.Errorf("Expected workstation.runtime to remain unset, got %v", overrides["workstation.runtime"])
		}
	})

	t.Run("VmDriverInferenceFlowsThroughToBackendDefault", func(t *testing.T) {
		// Given --vm-driver docker-desktop with no --platform, the helper infers
		// platform=docker, and the backend default must then key off that inferred
		// platform. Guards the order of operations: vmDriver inference must run
		// before the backend-default switch reads overrides["platform"], otherwise
		// a driver-only invocation (no explicit --platform) wouldn't get the
		// kubernetes default it needs.
		overrides := map[string]any{}

		// When the helper is applied with only a vm driver
		applyWorkstationFlagOverrides(overrides, "docker-desktop", "")

		// Then platform=docker is inferred AND backend defaults to kubernetes
		if overrides["platform"] != "docker" {
			t.Errorf("Expected inferred platform=docker, got %v", overrides["platform"])
		}
		if overrides["terraform.backend.type"] != "kubernetes" {
			t.Errorf("Expected backend default to follow inferred platform, got %v", overrides["terraform.backend.type"])
		}
	})

}

func TestDefaultTerraformBackendType(t *testing.T) {
	t.Run("AwsPlatformDefaultsBackendToS3", func(t *testing.T) {
		// Given platform=aws and no explicit terraform.backend.type override
		overrides := map[string]any{"platform": "aws"}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then terraform.backend.type defaults to "s3" since AWS contexts overwhelmingly
		// store terraform state in S3; the operator can still override via --set.
		if overrides["terraform.backend.type"] != "s3" {
			t.Errorf("Expected terraform.backend.type=s3, got %v", overrides["terraform.backend.type"])
		}
	})

	t.Run("AzurePlatformDefaultsBackendToAzurerm", func(t *testing.T) {
		// Given platform=azure and no explicit terraform.backend.type override
		overrides := map[string]any{"platform": "azure"}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then terraform.backend.type defaults to "azurerm"
		if overrides["terraform.backend.type"] != "azurerm" {
			t.Errorf("Expected terraform.backend.type=azurerm, got %v", overrides["terraform.backend.type"])
		}
	})

	t.Run("ExplicitBackendTypePreservedOverDefault", func(t *testing.T) {
		// Given platform=aws AND a pre-set terraform.backend.type (as if --set
		// terraform.backend.type=local had already been merged into the map)
		overrides := map[string]any{
			"platform":               "aws",
			"terraform.backend.type": "local",
		}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then the explicit value wins; no platform-default takes effect
		if overrides["terraform.backend.type"] != "local" {
			t.Errorf("Expected explicit terraform.backend.type=local to be preserved, got %v", overrides["terraform.backend.type"])
		}
	})

	t.Run("MetalPlatformDefaultsBackendToKubernetes", func(t *testing.T) {
		// Given platform=metal (bare-metal Talos cluster). For platforms where
		// the cluster is the natural state store (no canonical cloud bucket
		// service), the kubernetes backend is the right default — each component's
		// state lives as a Secret in the cluster it manages.
		overrides := map[string]any{"platform": "metal"}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then terraform.backend.type defaults to "kubernetes"
		if overrides["terraform.backend.type"] != "kubernetes" {
			t.Errorf("Expected terraform.backend.type=kubernetes, got %v", overrides["terraform.backend.type"])
		}
	})

	t.Run("DockerPlatformDefaultsBackendToKubernetes", func(t *testing.T) {
		// Given platform=docker (local cluster on a docker workstation), the
		// in-cluster kubernetes backend mirrors the metal case.
		overrides := map[string]any{"platform": "docker"}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then terraform.backend.type defaults to "kubernetes"
		if overrides["terraform.backend.type"] != "kubernetes" {
			t.Errorf("Expected terraform.backend.type=kubernetes, got %v", overrides["terraform.backend.type"])
		}
	})

	t.Run("IncusPlatformDefaultsBackendToKubernetes", func(t *testing.T) {
		// Given platform=incus (the colima-incus inferred platform), same
		// kubernetes-backend default applies — incus workstations run a cluster.
		overrides := map[string]any{"platform": "incus"}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then terraform.backend.type defaults to "kubernetes"
		if overrides["terraform.backend.type"] != "kubernetes" {
			t.Errorf("Expected terraform.backend.type=kubernetes, got %v", overrides["terraform.backend.type"])
		}
	})

	t.Run("HetznerPlatformDefaultsBackendToKubernetes", func(t *testing.T) {
		// Given platform=hetzner and no explicit terraform.backend.type override.
		// Hetzner joins the in-cluster (kubernetes) backend group rather than s3
		// because its Object Storage keys cannot be provisioned via any API, so the
		// in-cluster backend avoids a mandatory manual key-generation step.
		overrides := map[string]any{"platform": "hetzner"}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then terraform.backend.type defaults to "kubernetes"
		if overrides["terraform.backend.type"] != "kubernetes" {
			t.Errorf("Expected terraform.backend.type=kubernetes, got %v", overrides["terraform.backend.type"])
		}
	})

	t.Run("HypervPlatformDefaultsBackendToKubernetes", func(t *testing.T) {
		// Given platform=hyperv, cluster.driver defaults to talos (resolve.go),
		// making the cluster the natural state store — same kubernetes-backend
		// group as metal/docker/incus/hetzner, so state survives destroy+apply
		// instead of living only on the workstation under the local backend.
		overrides := map[string]any{"platform": "hyperv"}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then terraform.backend.type defaults to "kubernetes"
		if overrides["terraform.backend.type"] != "kubernetes" {
			t.Errorf("Expected terraform.backend.type=kubernetes, got %v", overrides["terraform.backend.type"])
		}
	})

	t.Run("VspherePlatformDefaultsBackendToKubernetes", func(t *testing.T) {
		// Given platform=vsphere, cluster.driver defaults to talos (resolve.go)
		// alongside hyperv — same kubernetes-backend group, same rationale.
		overrides := map[string]any{"platform": "vsphere"}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then terraform.backend.type defaults to "kubernetes"
		if overrides["terraform.backend.type"] != "kubernetes" {
			t.Errorf("Expected terraform.backend.type=kubernetes, got %v", overrides["terraform.backend.type"])
		}
	})

	t.Run("ProxmoxPlatformDefaultsBackendToKubernetes", func(t *testing.T) {
		// Given platform=proxmox, cluster.driver defaults to talos (resolve.go)
		// alongside hyperv and vsphere — same kubernetes-backend group, same rationale.
		overrides := map[string]any{"platform": "proxmox"}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then terraform.backend.type defaults to "kubernetes"
		if overrides["terraform.backend.type"] != "kubernetes" {
			t.Errorf("Expected terraform.backend.type=kubernetes, got %v", overrides["terraform.backend.type"])
		}
	})

	t.Run("NutanixPlatformDefaultsBackendToKubernetes", func(t *testing.T) {
		// Given platform=nutanix, cluster.driver defaults to talos (resolve.go)
		overrides := map[string]any{"platform": "nutanix"}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then terraform.backend.type defaults to "kubernetes"
		if overrides["terraform.backend.type"] != "kubernetes" {
			t.Errorf("Expected terraform.backend.type=kubernetes, got %v", overrides["terraform.backend.type"])
		}
	})

	t.Run("GcpPlatformDefaultsBackendToGcs", func(t *testing.T) {
		// Given platform=gcp and no explicit terraform.backend.type override
		overrides := map[string]any{"platform": "gcp"}

		// When the default is applied
		defaultTerraformBackendType(overrides)

		// Then terraform.backend.type defaults to "gcs" since Cloud Storage is the
		// canonical state store on GCP.
		if overrides["terraform.backend.type"] != "gcs" {
			t.Errorf("Expected terraform.backend.type=gcs, got %v", overrides["terraform.backend.type"])
		}
	})
}

func TestDefaultResolvedTerraformBackendType(t *testing.T) {
	setup := func(values map[string]string) *config.MockConfigHandler {
		h := config.NewMockConfigHandler()
		h.GetStringFunc = func(key string, _ ...string) string { return values[key] }
		h.SetFunc = func(key string, value any) error {
			values[key] = value.(string)
			return nil
		}
		return h
	}

	t.Run("WritesKubernetesForDevModeDockerPlatform", func(t *testing.T) {
		values := map[string]string{"platform": "docker"}
		if err := defaultResolvedTerraformBackendType(setup(values)); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := values["terraform.backend.type"]; got != "kubernetes" {
			t.Errorf("Expected kubernetes, got %q", got)
		}
	})

	t.Run("KeepsKubernetesWrittenByVmDriverOverride", func(t *testing.T) {
		values := map[string]string{"platform": "docker", "terraform.backend.type": "kubernetes"}
		if err := defaultResolvedTerraformBackendType(setup(values)); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := values["terraform.backend.type"]; got != "kubernetes" {
			t.Errorf("Expected kubernetes, got %q", got)
		}
	})

	t.Run("KeepsExistingBackend", func(t *testing.T) {
		values := map[string]string{"platform": "docker", "terraform.backend.type": "local"}
		if err := defaultResolvedTerraformBackendType(setup(values)); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got := values["terraform.backend.type"]; got != "local" {
			t.Errorf("Expected local to stay, got %q", got)
		}
	})

	t.Run("LeavesBackendUnsetWithoutPlatformDefault", func(t *testing.T) {
		values := map[string]string{}
		if err := defaultResolvedTerraformBackendType(setup(values)); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if got, ok := values["terraform.backend.type"]; ok {
			t.Errorf("Expected no backend, got %q", got)
		}
	})

	t.Run("ReturnsSetError", func(t *testing.T) {
		h := config.NewMockConfigHandler()
		h.GetStringFunc = func(key string, _ ...string) string {
			if key == "platform" {
				return "docker"
			}
			return ""
		}
		h.SetFunc = func(string, any) error { return fmt.Errorf("boom") }
		if err := defaultResolvedTerraformBackendType(h); err == nil {
			t.Error("Expected an error")
		}
	})
}

func TestResolveBlueprintURL(t *testing.T) {
	t.Run("ExplicitBlueprintWins", func(t *testing.T) {
		// Given an explicit --blueprint value
		urls, err := resolveBlueprintURL(context.Background(), "oci://custom/blueprint:v1", "docker", "local", "/does/not/matter", true, nil)

		// Then the explicit URL is returned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(urls) != 1 || urls[0] != "oci://custom/blueprint:v1" {
			t.Errorf("Expected [oci://custom/blueprint:v1], got %v", urls)
		}
	})

	t.Run("PlatformFallsBackToDefaultURL", func(t *testing.T) {
		// Given --platform but no --blueprint
		urls, err := resolveBlueprintURL(context.Background(), "", "docker", "aws", "/does/not/matter", true, nil)

		// Then the default blueprint URL is returned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(urls) != 1 || urls[0] == "" {
			t.Errorf("Expected a non-empty default blueprint URL, got %v", urls)
		}
	})

	t.Run("PlatformWithExistingTemplateReturnsNilWhenBootstrapAllowed", func(t *testing.T) {
		// Given --platform and a contexts/_template directory that exists on disk, init
		// flow (allowLocalBootstrap=true). The local template is authoritative and the
		// OCI fallback must NOT be layered on top — otherwise repos like windsorcli/core,
		// where the template and the default OCI source are effectively the same
		// blueprint, end up with duplicate template/core entries that Initialize
		// rejects as ambiguous.
		tmpDir := t.TempDir()
		templateDir := filepath.Join(tmpDir, "contexts", "_template")
		if err := os.MkdirAll(templateDir, 0755); err != nil {
			t.Fatalf("Failed to create template dir: %v", err)
		}

		urls, err := resolveBlueprintURL(context.Background(), "", "aws", "aws", templateDir, true, nil)

		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if urls != nil {
			t.Errorf("Expected nil URLs when --platform is set and local template exists, got %v", urls)
		}
	})

	t.Run("PlatformFallsBackToDefaultURLWhenBootstrapDisallowed", func(t *testing.T) {
		// Given --platform, a template dir that exists on disk, but allowLocalBootstrap=false
		// (the `up` flow). The existing-template guard intentionally does NOT kick in here;
		// `up` preserves the prior unconditional-URL behavior on --platform so its
		// semantics don't shift based on disk contents.
		tmpDir := t.TempDir()
		templateDir := filepath.Join(tmpDir, "contexts", "_template")
		if err := os.MkdirAll(templateDir, 0755); err != nil {
			t.Fatalf("Failed to create template dir: %v", err)
		}

		urls, err := resolveBlueprintURL(context.Background(), "", "aws", "aws", templateDir, false, nil)

		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(urls) != 1 || urls[0] == "" {
			t.Errorf("Expected default URL for --platform on up flow even when template exists, got %v", urls)
		}
	})

	t.Run("LocalContextWithoutTemplateUsesDefaultWhenBootstrapAllowed", func(t *testing.T) {
		// Given context=local, a missing template dir, and bootstrap allowed (init flow)
		tmpDir := t.TempDir()
		missingTemplate := filepath.Join(tmpDir, "contexts", "_template")

		urls, err := resolveBlueprintURL(context.Background(), "", "", "local", missingTemplate, true, nil)

		// Then the default blueprint URL is returned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(urls) != 1 || urls[0] == "" {
			t.Errorf("Expected a non-empty default blueprint URL, got %v", urls)
		}
	})

	t.Run("LocalContextWithoutTemplateReturnsNilWhenBootstrapDisallowed", func(t *testing.T) {
		// Given context=local, a missing template dir, and bootstrap disallowed (up flow)
		tmpDir := t.TempDir()
		missingTemplate := filepath.Join(tmpDir, "contexts", "_template")

		urls, err := resolveBlueprintURL(context.Background(), "", "", "local", missingTemplate, false, nil)

		// Then no URL is returned — up must not silently pull from OCI
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if urls != nil {
			t.Errorf("Expected nil URLs when bootstrap disallowed, got %v", urls)
		}
	})

	t.Run("LocalContextWithExistingTemplateReturnsNil", func(t *testing.T) {
		// Given context=local and a template dir that DOES exist
		tmpDir := t.TempDir()
		templateDir := filepath.Join(tmpDir, "contexts", "_template")
		if err := os.MkdirAll(templateDir, 0755); err != nil {
			t.Fatalf("Failed to create template dir: %v", err)
		}

		urls, err := resolveBlueprintURL(context.Background(), "", "", "local", templateDir, true, nil)

		// Then no URL is returned (use existing blueprint state on disk)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if urls != nil {
			t.Errorf("Expected nil URLs when template exists, got %v", urls)
		}
	})

	t.Run("NonLocalContextWithoutFlagsReturnsNil", func(t *testing.T) {
		// Given context != local and no flags
		urls, err := resolveBlueprintURL(context.Background(), "", "", "aws", "/does/not/matter", true, nil)

		// Then no URL is returned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if urls != nil {
			t.Errorf("Expected nil URLs for non-local context, got %v", urls)
		}
	})

	t.Run("BootstrapDisallowedSkipsStat", func(t *testing.T) {
		// Given an invalid template path that would fail os.Stat
		badPath := "\x00invalid"

		// When bootstrap is disallowed, the stat is never reached
		urls, err := resolveBlueprintURL(context.Background(), "", "", "local", badPath, false, nil)

		// Then no error and no URL — stat short-circuited by the gate
		if err != nil {
			t.Fatalf("Expected no error when bootstrap is disallowed, got %v", err)
		}
		if urls != nil {
			t.Errorf("Expected nil URLs, got %v", urls)
		}
	})

	t.Run("PermissionErrorOnStatIsWrapped", func(t *testing.T) {
		// Given a template path whose parent is not traversable. We simulate this
		// with a path containing an embedded NUL which os.Stat treats as invalid.
		badPath := "\x00invalid"

		_, err := resolveBlueprintURL(context.Background(), "", "", "local", badPath, true, nil)

		// Then a wrapped error is returned (not os.IsNotExist)
		if err == nil {
			t.Fatal("Expected an error from os.Stat on an invalid path, got nil")
		}
		if !strings.Contains(err.Error(), "error checking template root") {
			t.Errorf("Expected wrapped 'error checking template root' error, got: %v", err)
		}
	})
}

func TestResolveEffectiveBlueprintURL(t *testing.T) {
	t.Run("ReturnsPinWhenArtifactBuilderIsNil", func(t *testing.T) {
		// Given no artifact builder (e.g. a caller that hasn't constructed one)
		url := resolveEffectiveBlueprintURL(context.Background(), nil)

		// Then it falls back to the build-time pin without attempting resolution
		if url != constants.GetEffectiveBlueprintURL() {
			t.Errorf("Expected the build-time pin, got %q", url)
		}
	})

	t.Run("ReturnsPinWhenParseOCIRefFails", func(t *testing.T) {
		mock := artifact.NewMockArtifact()
		mock.ParseOCIRefFunc = func(ociRef string) (string, string, string, error) {
			return "", "", "", fmt.Errorf("malformed ref")
		}

		url := resolveEffectiveBlueprintURL(context.Background(), mock)

		if url != constants.GetEffectiveBlueprintURL() {
			t.Errorf("Expected the build-time pin, got %q", url)
		}
	})

	t.Run("SkipsWalkWhenPinIsMutableTag", func(t *testing.T) {
		// Given a build-time pin whose own tag isn't a concrete semver (a dev build's mutable
		// :latest) — there's nothing to walk "newer than," so the walk must not run at all, even
		// though ListTags/GetCliVersionConstraint are mocked to resolve to something else. This is
		// the actual bug: substituting the highest tagged release for an unreleased :latest can
		// resolve to older or inconsistent content.
		mock := artifact.NewMockArtifact()
		mock.ParseOCIRefFunc = func(ociRef string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "latest", nil
		}
		listTagsCalled := false
		mock.ListTagsFunc = func(ociRef string) ([]string, error) {
			listTagsCalled = true
			return []string{"v0.5.0", "v0.6.0"}, nil
		}

		url := resolveEffectiveBlueprintURL(context.Background(), mock)

		if url != constants.GetEffectiveBlueprintURL() {
			t.Errorf("Expected the build-time pin unchanged, got %q", url)
		}
		if listTagsCalled {
			t.Error("Expected the walk not to run at all when the pin isn't a concrete version")
		}
	})

	t.Run("ReturnsPinWhenListTagsFails", func(t *testing.T) {
		// Given a registry that cannot be reached — bootstrap must never block on this
		mock := artifact.NewMockArtifact()
		mock.ParseOCIRefFunc = func(ociRef string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.5.0", nil
		}
		mock.ListTagsFunc = func(ociRef string) ([]string, error) {
			return nil, fmt.Errorf("registry unreachable")
		}

		url := resolveEffectiveBlueprintURL(context.Background(), mock)

		if url != constants.GetEffectiveBlueprintURL() {
			t.Errorf("Expected the build-time pin on registry failure, got %q", url)
		}
	})

	t.Run("LogsAtDebugWhenTheLookupFailsAndKeepsThePin", func(t *testing.T) {
		// Given a lookup that fails and a context with a debug logger
		mock := artifact.NewMockArtifact()
		mock.ParseOCIRefFunc = func(ociRef string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.5.0", nil
		}
		mock.ListTagsFunc = func(ociRef string) ([]string, error) {
			return nil, fmt.Errorf("no route to host")
		}
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		ctx := logging.NewContext(context.Background(), logger)

		url := resolveEffectiveBlueprintURL(ctx, mock)

		// Then the pin is used, and one debug line names the URL, the pinned tag and the error
		if url != constants.GetEffectiveBlueprintURL() {
			t.Errorf("Expected the build-time pin, got %q", url)
		}
		out := buf.String()
		for _, want := range []string{"level=DEBUG", "Using the pinned version", "oci://ghcr.io/windsorcli/core", "no route to host"} {
			if !strings.Contains(out, want) {
				t.Errorf("Expected log to contain %q, got %q", want, out)
			}
		}
	})

	t.Run("LogsAtDebugWhenNoCompatibleTagExists", func(t *testing.T) {
		mock := artifact.NewMockArtifact()
		mock.ParseOCIRefFunc = func(ociRef string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.5.0", nil
		}
		mock.ListTagsFunc = func(ociRef string) ([]string, error) { return nil, nil }
		var buf bytes.Buffer
		ctx := logging.NewContext(context.Background(), slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

		resolveEffectiveBlueprintURL(ctx, mock)

		if !strings.Contains(buf.String(), "No compatible blueprint tag found") {
			t.Errorf("Expected a no-compatible-tag log line, got %q", buf.String())
		}
	})

	t.Run("ReturnsPinWhenNoCompatibleTagExists", func(t *testing.T) {
		// ValidateCliVersion skips validation entirely for "dev"/"main"/"latest"/empty CLI
		// versions (the default in a test binary), so this case needs a real semver override to
		// actually exercise an incompatible constraint.
		originalVersion := constants.Version
		constants.Version = "0.1.0"
		t.Cleanup(func() { constants.Version = originalVersion })

		mock := artifact.NewMockArtifact()
		mock.ParseOCIRefFunc = func(ociRef string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.5.0", nil
		}
		mock.ListTagsFunc = func(ociRef string) ([]string, error) {
			return []string{"v0.5.0"}, nil
		}
		mock.GetCliVersionConstraintFunc = func(ociRef string) (string, error) {
			return ">=99.0.0", nil
		}

		url := resolveEffectiveBlueprintURL(context.Background(), mock)

		if url != constants.GetEffectiveBlueprintURL() {
			t.Errorf("Expected the build-time pin when no tag is compatible, got %q", url)
		}
	})

	t.Run("ReturnsPinWhenCompatibilityCheckErrors", func(t *testing.T) {
		// Given a candidate tag whose compatibility cannot be checked (e.g. a registry hiccup
		// mid-walk) — this is also swallowed, not surfaced as a bootstrap-blocking error
		mock := artifact.NewMockArtifact()
		mock.ParseOCIRefFunc = func(ociRef string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.5.0", nil
		}
		mock.ListTagsFunc = func(ociRef string) ([]string, error) {
			return []string{"v0.5.0"}, nil
		}
		mock.GetCliVersionConstraintFunc = func(ociRef string) (string, error) {
			return "", fmt.Errorf("registry hiccup")
		}

		url := resolveEffectiveBlueprintURL(context.Background(), mock)

		if url != constants.GetEffectiveBlueprintURL() {
			t.Errorf("Expected the build-time pin when compatibility cannot be checked, got %q", url)
		}
	})

	t.Run("ReturnsHighestCompatibleTag", func(t *testing.T) {
		// Given a reachable registry with a newer, compatible tag published since the CLI's
		// build-time pin
		mock := artifact.NewMockArtifact()
		mock.ParseOCIRefFunc = func(ociRef string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.5.0", nil
		}
		mock.ListTagsFunc = func(ociRef string) ([]string, error) {
			return []string{"v0.5.0", "v0.6.0"}, nil
		}
		mock.GetCliVersionConstraintFunc = func(ociRef string) (string, error) {
			return "", nil
		}

		url := resolveEffectiveBlueprintURL(context.Background(), mock)

		if url != "oci://ghcr.io/windsorcli/core:v0.6.0" {
			t.Errorf("Expected the highest compatible tag, got %q", url)
		}
	})

	t.Run("FallsBackToVerifyAndSkipsNewestWhenAnnotationAbsentAndIncompatible", func(t *testing.T) {
		// Given the newest tag carries no cliVersion manifest annotation (an artifact published
		// before that annotation existed) and its in-tarball metadata.yaml, checked via the
		// fallback, turns out incompatible — the walk must not blindly trust the missing
		// annotation as "compatible" and must fall through to the next candidate
		mock := artifact.NewMockArtifact()
		mock.ParseOCIRefFunc = func(ociRef string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.5.0", nil
		}
		mock.ListTagsFunc = func(ociRef string) ([]string, error) {
			return []string{"v0.5.0", "v0.6.0"}, nil
		}
		mock.VerifyCliVersionCompatibilityFunc = func(ociRef string) error {
			if ociRef == "oci://ghcr.io/windsorcli/core:v0.6.0" {
				return fmt.Errorf("CLI version does not satisfy required constraint")
			}
			return nil
		}

		url := resolveEffectiveBlueprintURL(context.Background(), mock)

		if url != "oci://ghcr.io/windsorcli/core:v0.5.0" {
			t.Errorf("Expected v0.5.0 (newest rejected by the verify fallback), got %q", url)
		}
	})
}
