package cmd_test

import (
	"bytes"
	"context"
	stdcontext "context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cliCmd "github.com/windsorcli/cli/cmd"

	"github.com/spf13/cobra"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/composer/terraform"
	"github.com/windsorcli/cli/pkg/constants"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/provisioner/stacklock"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// setupUpgradeTest builds the apply mocks and gives the context a kubeconfig, as a bootstrapped context has.
func setupUpgradeTest(t *testing.T) *ApplyMocks {
	t.Helper()
	mocks := setupApplyTest(t)
	dir := filepath.Join(mocks.TmpDir, "contexts", "test-context", ".kube")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("seed kubeconfig dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte("apiVersion: v1\nkind: Config\n"), 0644); err != nil {
		t.Fatalf("seed kubeconfig: %v", err)
	}
	return mocks
}

func TestUpgradeCmd(t *testing.T) {
	createTestUpgradeCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.UpgradeCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	// These subtests exercise the executing path; upgrade requires --yes to mutate, so confirm it.
	*cliCmd.UpgradeYes = true
	t.Cleanup(func() { *cliCmd.UpgradeYes = false })

	t.Run("PrunesAfterSuccessfulWait", func(t *testing.T) {
		// Given an upgrade with an orphaned kustomization
		mocks := setupUpgradeTest(t)
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
			return []string{"old-thing"}, nil
		}
		pruned := false
		mocks.KubernetesManager.PruneBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			pruned = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When executing the bare upgrade command with --yes
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--yes"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it completes and prunes orphaned kustomizations
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
		if !pruned {
			t.Error("Expected upgrade to prune orphaned kustomizations")
		}
	})

	t.Run("PlacesSecretsAfterInstall", func(t *testing.T) {
		// Given an upgrade whose resolved blueprint declares a secret
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.GenerateResolvedFunc = func() (*blueprintv1alpha1.Blueprint, error) {
			return &blueprintv1alpha1.Blueprint{
				Metadata: blueprintv1alpha1.Metadata{Name: "test"},
				Kustomizations: []blueprintv1alpha1.Kustomization{{
					Name:    "telemetry-install",
					Secrets: map[string]blueprintv1alpha1.SecretEntry{"alertmanager-slack": {Data: map[string]string{"url": "${'placed-value'}"}}},
				}},
			}, nil
		}
		mocks.KubernetesManager.GetKustomizationInventoryFunc = func(name, namespace string) ([]kubernetes.InventoryEntry, error) {
			return []kubernetes.InventoryEntry{{Kind: "Namespace", Name: "system-telemetry"}}, nil
		}
		var placedNs string
		var placedData map[string]string
		mocks.KubernetesManager.ApplySecretFunc = func(name, namespace, secretType string, stringData map[string]string, owner string) error {
			placedNs = namespace
			placedData = stringData
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When executing the upgrade
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--yes"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then upgrade places the resolved secret into the namespace its kustomization created
		if placedNs != "system-telemetry" || placedData["url"] != "placed-value" {
			t.Errorf("Expected secret placed into system-telemetry with the resolved value, got ns=%q data=%v", placedNs, placedData)
		}
	})

	t.Run("WritesInFlightMarkerThenSettledMarker", func(t *testing.T) {
		// Given an upgrade whose every step succeeds
		mocks := setupUpgradeTest(t)
		var phases []string
		mocks.KubernetesManager.ApplyVersionMarkerFunc = func(namespace string, marker kubernetes.VersionMarker) error {
			phases = append(phases, marker.Phase)
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When executing the bare upgrade command
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then it records the in-flight marker first, then settles it to idle on success
		if len(phases) != 2 || phases[0] != kubernetes.VersionMarkerPhaseUpgrading || phases[1] != kubernetes.VersionMarkerPhaseIdle {
			t.Errorf("Expected marker writes [upgrading idle], got %v", phases)
		}
	})

	t.Run("LeavesInFlightMarkerWhenWaitFails", func(t *testing.T) {
		// Given a wait that fails after the transition has been recorded
		mocks := setupUpgradeTest(t)
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx stdcontext.Context, bp *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return fmt.Errorf("wait failed")
		}
		var phases []string
		mocks.KubernetesManager.ApplyVersionMarkerFunc = func(namespace string, marker kubernetes.VersionMarker) error {
			phases = append(phases, marker.Phase)
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When executing the upgrade command
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then the failure surfaces and the marker is left in-flight (never settled) so apply refuses
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if len(phases) != 1 || phases[0] != kubernetes.VersionMarkerPhaseUpgrading {
			t.Errorf("Expected only the in-flight marker write, got %v", phases)
		}
	})

	t.Run("LeavesInFlightMarkerWhenInstallFails", func(t *testing.T) {
		// Given an install that fails after the transition has been recorded
		mocks := setupUpgradeTest(t)
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			return fmt.Errorf("install failed")
		}
		var phases []string
		mocks.KubernetesManager.ApplyVersionMarkerFunc = func(namespace string, marker kubernetes.VersionMarker) error {
			phases = append(phases, marker.Phase)
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When executing the upgrade command
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then the failure surfaces and the marker is never settled
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if len(phases) != 1 || phases[0] != kubernetes.VersionMarkerPhaseUpgrading {
			t.Errorf("Expected only the in-flight marker write, got %v", phases)
		}
	})

	t.Run("LeavesInFlightMarkerWhenPruneFails", func(t *testing.T) {
		// Given an orphan to prune and a prune that fails after install and wait succeed
		mocks := setupUpgradeTest(t)
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
			return []string{"old-thing"}, nil
		}
		mocks.KubernetesManager.PruneBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			return fmt.Errorf("prune failed")
		}
		var phases []string
		mocks.KubernetesManager.ApplyVersionMarkerFunc = func(namespace string, marker kubernetes.VersionMarker) error {
			phases = append(phases, marker.Phase)
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When executing the upgrade command with --yes
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--yes"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then the failure surfaces and the marker is never settled
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if len(phases) != 1 || phases[0] != kubernetes.VersionMarkerPhaseUpgrading {
			t.Errorf("Expected only the in-flight marker write, got %v", phases)
		}
	})

	t.Run("WaitFailureSkipsPrune", func(t *testing.T) {
		// Given a wait that fails before the desired set has reconciled
		mocks := setupUpgradeTest(t)
		mocks.KubernetesManager.WaitForKustomizationsFunc = func(ctx stdcontext.Context, bp *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return fmt.Errorf("wait failed")
		}
		pruned := false
		mocks.KubernetesManager.PruneBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			pruned = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When executing the upgrade command
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then the wait error surfaces and prune never runs — no deletion before adoption
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "kustomizations not ready") {
			t.Errorf("Expected wait error, got: %v", err)
		}
		if pruned {
			t.Error("Expected prune to be skipped when the wait fails")
		}
	})

	t.Run("ErrorPruneFails", func(t *testing.T) {
		// Given an orphan to prune and a prune step that fails after a successful wait
		mocks := setupUpgradeTest(t)
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
			return []string{"old-thing"}, nil
		}
		mocks.KubernetesManager.PruneBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			return fmt.Errorf("delete kustomization failed")
		}
		proj := newApplyAllProject(mocks)

		// When executing the upgrade command with --yes
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--yes"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then the prune error surfaces
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error pruning orphaned kustomizations") {
			t.Errorf("Expected prune error, got: %v", err)
		}
	})

	t.Run("ErrorNilBlueprint", func(t *testing.T) {
		// Given a blueprint handler that returns nil
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return nil }
		proj := newApplyAllProject(mocks)

		// When executing the upgrade command
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it reports the missing blueprint
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "blueprint is not available") {
			t.Errorf("Expected blueprint error, got: %v", err)
		}
	})

	t.Run("ErrorNilResolvedBlueprint", func(t *testing.T) {
		// Given a handler whose resolved blueprint comes back nil after terraform runs
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.GenerateResolvedFunc = func() (*blueprintv1alpha1.Blueprint, error) { return nil, nil }
		proj := newApplyAllProject(mocks)

		// When executing the upgrade command
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it reports the missing resolved blueprint rather than feeding nil downstream
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "resolved blueprint is not available") {
			t.Errorf("Expected resolved-blueprint error, got: %v", err)
		}
	})

	t.Run("ErrorTerraformFails", func(t *testing.T) {
		// Given a terraform stack whose Up fails
		mocks := setupUpgradeTest(t)
		mocks.TerraformStack.UpFunc = func(bp *blueprintv1alpha1.Blueprint, onApply ...func(ctx context.Context, id string) (bool, error)) (bool, error) {
			return false, fmt.Errorf("terraform up failed")
		}
		proj := newApplyAllProject(mocks)

		// When executing the upgrade command
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then the terraform error surfaces before any kustomization work
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "error applying terraform") {
			t.Errorf("Expected terraform error, got: %v", err)
		}
	})

	t.Run("RejectsUnexpectedArgs", func(t *testing.T) {
		// Given a bare upgrade command with a stray positional argument
		mocks := setupUpgradeTest(t)
		proj := newApplyAllProject(mocks)

		// When executing with an unexpected argument
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"bogus"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it is rejected — bare upgrade takes no positional args
		if err == nil {
			t.Error("Expected error for unexpected argument, got nil")
		}
	})
}

func TestUpgradeCmd_NoKubeconfig(t *testing.T) {
	createTestUpgradeCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.UpgradeCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("StopsBeforeTerraformWithYes", func(t *testing.T) {
		// Given a context whose kubeconfig does not exist
		mocks := setupApplyTest(t)
		applied := false
		mocks.TerraformStack.UpFunc = func(*blueprintv1alpha1.Blueprint, ...func(context.Context, string) (bool, error)) (bool, error) {
			applied = true
			return true, nil
		}
		proj := newApplyAllProject(mocks)
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--yes"})
		cmd.SetContext(stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj))

		// When upgrading with --yes
		err := cmd.Execute()

		// Then it fails with a clear message and applies nothing
		if err == nil || !strings.Contains(err.Error(), "no kubeconfig") {
			t.Fatalf("Expected a no-kubeconfig error, got %v", err)
		}
		if applied {
			t.Error("Expected no terraform apply")
		}
	})

	t.Run("StopsBeforeThePlanPrompt", func(t *testing.T) {
		// Given a context whose kubeconfig does not exist, in a terminal
		originalIsTerminal := *cliCmd.UpgradeStdinIsTerminal
		*cliCmd.UpgradeStdinIsTerminal = func() bool { return true }
		t.Cleanup(func() { *cliCmd.UpgradeStdinIsTerminal = originalIsTerminal })
		listed := false
		mocks := setupApplyTest(t)
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(*blueprintv1alpha1.Blueprint, string) ([]string, error) {
			listed = true
			return nil, nil
		}
		proj := newApplyAllProject(mocks)
		cmd := createTestUpgradeCmd()
		var stderr bytes.Buffer
		cmd.SetErr(&stderr)
		cmd.SetIn(strings.NewReader("y\n"))
		cmd.SetArgs(nil)
		cmd.SetContext(stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj))

		// When upgrading
		err := cmd.Execute()

		// Then it stops before it lists prunable kustomizations or prints the plan
		if err == nil || !strings.Contains(err.Error(), "no kubeconfig") {
			t.Fatalf("Expected a no-kubeconfig error, got %v", err)
		}
		if listed {
			t.Error("Expected no prune listing")
		}
		if strings.Contains(stderr.String(), "Proceed with the upgrade?") {
			t.Error("Expected no confirmation prompt")
		}
	})
}

func TestUpgradeCmd_Latest(t *testing.T) {
	createTestUpgradeCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.UpgradeCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	*cliCmd.UpgradeYes = true
	t.Cleanup(func() { *cliCmd.UpgradeYes = false })

	t.Run("ResolvesLatestPersistsAndUpgrades", func(t *testing.T) {
		// Given sources with a newer version available (implicit upgrade, no --source)
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.UpgradeSourcesToLatestFunc = func() ([]blueprint.SourceUpgrade, error) {
			return []blueprint.SourceUpgrade{{
				Name: "core",
				From: "oci://ghcr.io/windsorcli/core:v0.5.0",
				To:   "oci://ghcr.io/windsorcli/core:v0.6.0",
			}}, nil
		}
		persisted := false
		mocks.BlueprintHandler.UpdateSourceURLsFunc = func([]blueprint.SourceUpgrade) error {
			persisted = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When running bare upgrade
		var out bytes.Buffer
		cmd := createTestUpgradeCmd()
		cmd.SetOut(&out)
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then it resolves latest, persists the bump, reports it, and proceeds
		if !persisted {
			t.Error("Expected the resolved versions to be persisted to blueprint.yaml")
		}
		if !strings.Contains(out.String(), "Upgraded core") {
			t.Errorf("Expected an upgrade report, got: %q", out.String())
		}
	})

	t.Run("TurnsDigestPinningOn", func(t *testing.T) {
		// Given a handler that records the pin setting
		mocks := setupUpgradeTest(t)
		pinned := false
		mocks.BlueprintHandler.SetPinSourceDigestsFunc = func(pin bool) { pinned = pin }
		proj := newApplyAllProject(mocks)

		// When running bare upgrade
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the handler resolves and pins the digest of each source
		if !pinned {
			t.Error("Expected SetPinSourceDigests(true)")
		}
	})

	t.Run("ReportsWhenAlreadyLatest", func(t *testing.T) {
		// Given nothing newer is available
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.UpgradeSourcesToLatestFunc = func() ([]blueprint.SourceUpgrade, error) {
			return nil, nil
		}
		proj := newApplyAllProject(mocks)

		// When running bare upgrade
		var out bytes.Buffer
		cmd := createTestUpgradeCmd()
		cmd.SetOut(&out)
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then it reports already-latest and still reconciles
		if !strings.Contains(out.String(), "already at their latest") {
			t.Errorf("Expected an already-latest report, got: %q", out.String())
		}
	})

	t.Run("RecomposesAfterUpgradeBeforeGeneratingManifests", func(t *testing.T) {
		// Given a bare upgrade that moves a source to its latest tag
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.UpgradeSourcesToLatestFunc = func() ([]blueprint.SourceUpgrade, error) {
			return []blueprint.SourceUpgrade{{
				Name: "core",
				From: "oci://ghcr.io/windsorcli/core:v0.5.0",
				To:   "oci://ghcr.io/windsorcli/core:v0.6.0",
			}}, nil
		}
		var order []string
		mocks.BlueprintHandler.UpdateSourceURLsFunc = func([]blueprint.SourceUpgrade) error {
			order = append(order, "write")
			return nil
		}
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			order = append(order, "recompose")
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When running bare upgrade
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the blueprint is reloaded and recomposed against the persisted bump, matching the
		// --source retarget path's recompose behavior
		writeIdx, recomposeIdx := -1, -1
		for i, ev := range order {
			if ev == "write" {
				writeIdx = i
			}
			if ev == "recompose" {
				recomposeIdx = i
			}
		}
		if writeIdx == -1 || recomposeIdx == -1 || recomposeIdx < writeIdx {
			t.Errorf("Expected recompose to follow the persisted write, got order: %v", order)
		}
	})

	t.Run("ResolutionErrorAborts", func(t *testing.T) {
		// Given resolving latest fails
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.UpgradeSourcesToLatestFunc = func() ([]blueprint.SourceUpgrade, error) {
			return nil, fmt.Errorf("registry unreachable")
		}
		proj := newApplyAllProject(mocks)

		// When running bare upgrade
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it aborts with the resolution error
		if err == nil {
			t.Fatal("Expected an error when resolving latest fails, got nil")
		}
		if !strings.Contains(err.Error(), "resolving latest source versions") {
			t.Errorf("Expected a resolution error, got: %v", err)
		}
	})

	t.Run("ReportsTheChangelogOfAnUpgradedSource", func(t *testing.T) {
		// Given an upgrade of core whose new version sets a changelog URL after the recompose
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.UpgradeSourcesToLatestFunc = func() ([]blueprint.SourceUpgrade, error) {
			return []blueprint.SourceUpgrade{{Name: "core", From: "oci://ghcr.io/windsorcli/core:v0.5.0", To: "oci://ghcr.io/windsorcli/core:v0.6.0"}}, nil
		}
		var order []string
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			order = append(order, "load")
			return nil
		}
		mocks.BlueprintHandler.AddChangelogUrlsFunc = func(changes []blueprint.SourceUpgrade) []blueprint.SourceUpgrade {
			order = append(order, "changelog")
			changes[0].ChangelogUrl = "https://github.com/windsorcli/core/releases"
			return changes
		}
		proj := newApplyAllProject(mocks)
		rec := &eventRecorder{}

		// When running bare upgrade
		cmd := createTestUpgradeCmd()
		cmd.SetContext(presenter.NewContext(stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj), rec))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the changelog URL is reported once, after the new versions load
		want := "See https://github.com/windsorcli/core/releases for the changes in core."
		if msgs := rec.messages(); len(msgs) != 1 || msgs[0] != want {
			t.Errorf("Expected the message %q, got %v", want, msgs)
		}
		if len(order) < 2 || order[len(order)-1] != "changelog" || order[len(order)-2] != "load" {
			t.Errorf("Expected the changelog lookup right after the recompose, got %v", order)
		}
	})

	t.Run("ReportsNoChangelogWhenTheSourceSetsNone", func(t *testing.T) {
		// Given an upgrade of core whose new version sets no changelog URL
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.UpgradeSourcesToLatestFunc = func() ([]blueprint.SourceUpgrade, error) {
			return []blueprint.SourceUpgrade{{Name: "core", From: "oci://ghcr.io/windsorcli/core:v0.5.0", To: "oci://ghcr.io/windsorcli/core:v0.6.0"}}, nil
		}
		proj := newApplyAllProject(mocks)
		rec := &eventRecorder{}

		// When running bare upgrade
		cmd := createTestUpgradeCmd()
		cmd.SetContext(presenter.NewContext(stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj), rec))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then no changelog message is emitted
		if msgs := rec.messages(); len(msgs) != 0 {
			t.Errorf("Expected no messages, got %v", msgs)
		}
	})
}

func TestUpgradeCmd_Source(t *testing.T) {
	createTestUpgradeCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.UpgradeCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	*cliCmd.UpgradeYes = true
	t.Cleanup(func() { *cliCmd.UpgradeYes = false })

	t.Run("ReportsTheChangelogOfARetargetedSource", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeSources = nil })
		// Given a retarget of core to a version that sets a changelog URL
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.RetargetSourceFunc = func(name, url string) (string, error) {
			return "oci://ghcr.io/windsorcli/core:v0.5.0", nil
		}
		var gotTo string
		mocks.BlueprintHandler.AddChangelogUrlsFunc = func(changes []blueprint.SourceUpgrade) []blueprint.SourceUpgrade {
			gotTo = changes[0].To
			changes[0].ChangelogUrl = "https://github.com/windsorcli/core/releases"
			return changes
		}
		proj := newApplyAllProject(mocks)
		rec := &eventRecorder{}

		// When upgrading with --source
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--source", "core=oci://ghcr.io/windsorcli/core:v0.6.0"})
		cmd.SetContext(presenter.NewContext(stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj), rec))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the changelog of the retarget version is reported
		if gotTo != "oci://ghcr.io/windsorcli/core:v0.6.0" {
			t.Errorf("Expected the changelog lookup for the retarget URL, got %q", gotTo)
		}
		want := "See https://github.com/windsorcli/core/releases for the changes in core."
		if msgs := rec.messages(); len(msgs) != 1 || msgs[0] != want {
			t.Errorf("Expected the message %q, got %v", want, msgs)
		}
	})

	t.Run("RetargetsPersistsAndUpgrades", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeSources = nil })
		// Given a declared source being bumped to a new tag
		mocks := setupUpgradeTest(t)
		var gotName, gotURL string
		persisted := false
		mocks.BlueprintHandler.RetargetSourceFunc = func(name, url string) (string, error) {
			gotName, gotURL = name, url
			return "oci://ghcr.io/windsorcli/core:v0.3.0", nil
		}
		mocks.BlueprintHandler.UpdateSourceURLsFunc = func([]blueprint.SourceUpgrade) error {
			persisted = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When upgrading with --source
		var out bytes.Buffer
		cmd := createTestUpgradeCmd()
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"--source", "core=oci://ghcr.io/windsorcli/core:v0.6.0"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the source is retargeted, persisted, reported, and the upgrade proceeds
		if gotName != "core" || gotURL != "oci://ghcr.io/windsorcli/core:v0.6.0" {
			t.Errorf("Expected retarget core to new URL, got %q=%q", gotName, gotURL)
		}
		if !persisted {
			t.Error("Expected the bump to be persisted to blueprint.yaml")
		}
		if !strings.Contains(out.String(), "Retargeted core") {
			t.Errorf("Expected a retarget report, got: %q", out.String())
		}
	})

	t.Run("RecomposesAfterRetargetBeforeGeneratingManifests", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeSources = nil })
		// Given a retarget that persists a new source URL to blueprint.yaml
		mocks := setupUpgradeTest(t)
		var order []string
		mocks.BlueprintHandler.RetargetSourceFunc = func(name, url string) (string, error) {
			order = append(order, "retarget")
			return "oci://ghcr.io/windsorcli/core:v0.3.0", nil
		}
		mocks.BlueprintHandler.UpdateSourceURLsFunc = func([]blueprint.SourceUpgrade) error {
			order = append(order, "write")
			return nil
		}
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			order = append(order, "recompose")
			return nil
		}
		generated := 0
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			generated++
			order = append(order, fmt.Sprintf("generate-%d", generated))
			return &blueprintv1alpha1.Blueprint{Metadata: blueprintv1alpha1.Metadata{Name: "test"}}
		}
		proj := newApplyAllProject(mocks)

		// When upgrading with --source
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--source", "core=oci://ghcr.io/windsorcli/core:v0.6.0"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the blueprint is reloaded and recomposed against the persisted source before the
		// Generate() call whose result Up/Install/Wait actually build manifests from
		recomposeIdx, writeIdx, lastGenerateIdx := -1, -1, -1
		for i, ev := range order {
			switch {
			case ev == "write":
				writeIdx = i
			case ev == "recompose":
				recomposeIdx = i
			case strings.HasPrefix(ev, "generate-"):
				lastGenerateIdx = i
			}
		}
		if writeIdx == -1 || recomposeIdx == -1 || recomposeIdx < writeIdx {
			t.Errorf("Expected recompose to follow the persisted write, got order: %v", order)
		}
		if lastGenerateIdx == -1 || lastGenerateIdx < recomposeIdx {
			t.Errorf("Expected the final Generate() to follow recompose, got order: %v", order)
		}
	})

	t.Run("RegeneratesTerraformModulesAfterRetargetBeforeApplying", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeSources = nil })
		// Given a retarget to a source version whose modules differ from the pinned version
		mocks := setupUpgradeTest(t)
		var order []string
		mocks.BlueprintHandler.RetargetSourceFunc = func(name, url string) (string, error) {
			order = append(order, "retarget")
			return "oci://ghcr.io/windsorcli/core:v0.3.0", nil
		}
		loadCalls := 0
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			loadCalls++
			if loadCalls > 1 {
				order = append(order, "recompose")
			}
			return nil
		}
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			order = append(order, "install")
			return nil
		}
		proj := newApplyAllProject(mocks)
		resolver := terraform.NewMockModuleResolver()
		resolver.ProcessModulesFunc = func() error {
			order = append(order, "process-modules")
			return nil
		}
		resolver.GenerateTfvarsFunc = func(overwrite bool) error {
			order = append(order, "tfvars")
			return nil
		}
		proj.Composer.TerraformResolver = resolver

		// When upgrading with --source
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--source", "core=oci://ghcr.io/windsorcli/core:v0.6.0"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the module shims and tfvars are rewritten after the recompose and before the install
		want := []string{"process-modules", "tfvars", "retarget", "recompose", "process-modules", "tfvars", "install"}
		if strings.Join(order, ",") != strings.Join(want, ",") {
			t.Errorf("Expected order %v, got %v", want, order)
		}
	})

	t.Run("SkipsTerraformRegenerationWhenNoSourceMoves", func(t *testing.T) {
		// Given every source is already at its latest version
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.UpgradeSourcesToLatestFunc = func() ([]blueprint.SourceUpgrade, error) {
			return nil, nil
		}
		proj := newApplyAllProject(mocks)
		processed := 0
		resolver := terraform.NewMockModuleResolver()
		resolver.ProcessModulesFunc = func() error {
			processed++
			return nil
		}
		proj.Composer.TerraformResolver = resolver

		// When upgrading
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then only Initialize processes the modules
		if processed != 1 {
			t.Errorf("Expected modules processed once, got %d", processed)
		}
	})

	t.Run("TerraformRegenerationFailureAbortsBeforeApplying", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeSources = nil })
		// Given a retarget whose module regeneration fails
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.RetargetSourceFunc = func(name, url string) (string, error) {
			return "oci://ghcr.io/windsorcli/core:v0.3.0", nil
		}
		applied := false
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			applied = true
			return nil
		}
		proj := newApplyAllProject(mocks)
		processed := 0
		resolver := terraform.NewMockModuleResolver()
		resolver.ProcessModulesFunc = func() error {
			processed++
			if processed > 1 {
				return fmt.Errorf("module source not found")
			}
			return nil
		}
		proj.Composer.TerraformResolver = resolver

		// When upgrading with --source
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--source", "core=oci://ghcr.io/windsorcli/core:v0.6.0"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it returns the regeneration error and applies nothing
		if err == nil {
			t.Fatal("Expected an error when regeneration fails, got nil")
		}
		if !strings.Contains(err.Error(), "regenerating terraform modules") {
			t.Errorf("Expected a regeneration error, got: %v", err)
		}
		if applied {
			t.Error("Expected no blueprint apply when regeneration fails")
		}
	})

	t.Run("RecomposeFailureAbortsBeforeApplying", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeSources = nil })
		// Given a retarget whose recompose fails to pull the newly targeted source
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.RetargetSourceFunc = func(name, url string) (string, error) {
			return "oci://ghcr.io/windsorcli/core:v0.3.0", nil
		}
		loadCalls := 0
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			loadCalls++
			if loadCalls == 1 {
				return nil // Initialize's own load, before the retarget
			}
			return fmt.Errorf("failed to load source 'core': registry unreachable")
		}
		applied := false
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			applied = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When upgrading with --source
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--source", "core=oci://ghcr.io/windsorcli/core:v0.6.0"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it aborts with the recompose error before applying anything to the cluster
		if err == nil {
			t.Fatal("Expected an error when recompose fails, got nil")
		}
		if !strings.Contains(err.Error(), "recomposing blueprint") {
			t.Errorf("Expected a recompose error, got: %v", err)
		}
		if applied {
			t.Error("Expected no blueprint apply when recompose fails")
		}
	})

	t.Run("UnknownSourceAbortsBeforeWrite", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeSources = nil })
		// Given a source name that is not declared
		mocks := setupUpgradeTest(t)
		persisted := false
		mocks.BlueprintHandler.RetargetSourceFunc = func(name, url string) (string, error) {
			return "", fmt.Errorf("source %q is not declared in the blueprint", name)
		}
		mocks.BlueprintHandler.UpdateSourceURLsFunc = func([]blueprint.SourceUpgrade) error {
			persisted = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When upgrading with an undeclared --source
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--source", "addons=oci://ghcr.io/acme/addons:v0.5.0"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it aborts with the error and never writes blueprint.yaml
		if err == nil {
			t.Fatal("Expected error for an undeclared source, got nil")
		}
		if !strings.Contains(err.Error(), "not declared") {
			t.Errorf("Expected an undeclared-source error, got: %v", err)
		}
		if persisted {
			t.Error("Expected no Write(true) when a retarget fails")
		}
	})

	t.Run("MalformedSourceSpecIsRejected", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeSources = nil })
		// Given a --source value missing the name=url separator
		mocks := setupUpgradeTest(t)
		proj := newApplyAllProject(mocks)

		// When upgrading with the malformed spec
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--source", "coreonly"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it is rejected with a format error
		if err == nil {
			t.Fatal("Expected error for a malformed --source, got nil")
		}
		if !strings.Contains(err.Error(), "invalid --source") {
			t.Errorf("Expected an invalid --source error, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "name=url") {
			t.Errorf("Expected a remediation that names name=url, got: %v", we)
		}
	})

	t.Run("RefusesDowngradeWithoutAllowFlag", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeSources = nil; *cliCmd.UpgradeAllowDowngrade = false })
		// Given a declared source currently pinned newer than the requested target
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.GetDeclaredSourcesFunc = func() ([]blueprintv1alpha1.Source, error) {
			return []blueprintv1alpha1.Source{{Name: "core", Url: "oci://ghcr.io/windsorcli/core:v0.6.0"}}, nil
		}
		retargeted := false
		mocks.BlueprintHandler.RetargetSourceFunc = func(name, url string) (string, error) {
			retargeted = true
			return "oci://ghcr.io/windsorcli/core:v0.6.0", nil
		}
		persisted := false
		mocks.BlueprintHandler.UpdateSourceURLsFunc = func([]blueprint.SourceUpgrade) error {
			persisted = true
			return nil
		}
		applied := false
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			applied = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When retargeting to an older version without --allow-downgrade
		var errOut bytes.Buffer
		cmd := createTestUpgradeCmd()
		cmd.SetErr(&errOut)
		cmd.SetArgs([]string{"--source", "core=oci://ghcr.io/windsorcli/core:v0.3.0"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it refuses before writing or reconciling, and points at --allow-downgrade
		if err == nil {
			t.Fatal("Expected a downgrade refusal, got nil")
		}
		if !strings.Contains(err.Error(), "downgrade") || !strings.Contains(err.Error(), "--allow-downgrade") {
			t.Errorf("Expected a downgrade refusal pointing at --allow-downgrade, got: %v", err)
		}
		if retargeted {
			t.Error("Expected no retarget on a refused downgrade — the gate runs before compose")
		}
		if persisted {
			t.Error("Expected blueprint.yaml not to be written on a refused downgrade")
		}
		if applied {
			t.Error("Expected no reconcile on a refused downgrade")
		}
	})

	t.Run("ProceedsWithAllowDowngrade", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeSources = nil; *cliCmd.UpgradeAllowDowngrade = false })
		// Given the same older target
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.GetDeclaredSourcesFunc = func() ([]blueprintv1alpha1.Source, error) {
			return []blueprintv1alpha1.Source{{Name: "core", Url: "oci://ghcr.io/windsorcli/core:v0.6.0"}}, nil
		}
		mocks.BlueprintHandler.RetargetSourceFunc = func(name, url string) (string, error) {
			return "oci://ghcr.io/windsorcli/core:v0.6.0", nil
		}
		persisted := false
		mocks.BlueprintHandler.UpdateSourceURLsFunc = func([]blueprint.SourceUpgrade) error {
			persisted = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When retargeting to an older version with --allow-downgrade
		var errOut bytes.Buffer
		cmd := createTestUpgradeCmd()
		cmd.SetErr(&errOut)
		cmd.SetArgs([]string{"--source", "core=oci://ghcr.io/windsorcli/core:v0.3.0", "--allow-downgrade"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected --allow-downgrade to proceed, got %v", err)
		}

		// Then it warns about data, persists the bump, and proceeds
		if !strings.Contains(errOut.String(), "does NOT reverse application data") {
			t.Errorf("Expected a data-loss warning, got: %q", errOut.String())
		}
		if !persisted {
			t.Error("Expected the downgrade to be persisted under --allow-downgrade")
		}
	})

	t.Run("RefusesWholeOperationWhenAnySourceDowngrades", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeSources = nil; *cliCmd.UpgradeAllowDowngrade = false })
		// Given two declared sources, one bumped forward and one moved back
		mocks := setupUpgradeTest(t)
		mocks.BlueprintHandler.GetDeclaredSourcesFunc = func() ([]blueprintv1alpha1.Source, error) {
			return []blueprintv1alpha1.Source{
				{Name: "core", Url: "oci://ghcr.io/windsorcli/core:v0.6.0"},
				{Name: "addons", Url: "oci://ghcr.io/windsorcli/addons:v0.2.0"},
			}, nil
		}
		retargeted := false
		mocks.BlueprintHandler.RetargetSourceFunc = func(name, url string) (string, error) {
			retargeted = true
			return "", nil
		}
		persisted := false
		mocks.BlueprintHandler.UpdateSourceURLsFunc = func([]blueprint.SourceUpgrade) error {
			persisted = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When one spec is a forward bump and the other is a downgrade, without --allow-downgrade
		var errOut bytes.Buffer
		cmd := createTestUpgradeCmd()
		cmd.SetErr(&errOut)
		cmd.SetArgs([]string{
			"--source", "addons=oci://ghcr.io/windsorcli/addons:v0.3.0",
			"--source", "core=oci://ghcr.io/windsorcli/core:v0.4.0",
		})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then the whole operation is refused before any source is retargeted or written
		if err == nil {
			t.Fatal("Expected the downgrade in one spec to refuse the whole operation, got nil")
		}
		if !strings.Contains(err.Error(), "--allow-downgrade") {
			t.Errorf("Expected a downgrade refusal pointing at --allow-downgrade, got: %v", err)
		}
		if !strings.Contains(errOut.String(), "Downgrading core") {
			t.Errorf("Expected the refused downgrade to name core, got: %q", errOut.String())
		}
		if retargeted || persisted {
			t.Error("Expected no retarget or write when any spec is a refused downgrade")
		}
	})
}

func TestUpgradeCmd_Confirmation(t *testing.T) {
	createTestUpgradeCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.UpgradeCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("RefusesWithoutYes", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeYes = false })
		originalIsTerminal := *cliCmd.UpgradeStdinIsTerminal
		*cliCmd.UpgradeStdinIsTerminal = func() bool { return false }
		t.Cleanup(func() { *cliCmd.UpgradeStdinIsTerminal = originalIsTerminal })
		// Given an upgrade that would rewrite blueprint.yaml and reconcile
		mocks := setupUpgradeTest(t)
		installed := false
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			installed = true
			return nil
		}
		pruned := false
		mocks.KubernetesManager.PruneBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			pruned = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When upgrading without --yes
		cmd := createTestUpgradeCmd()
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		// Then it refuses up front and reconciles nothing
		if err == nil {
			t.Fatal("Expected refusal without --yes, got nil")
		}
		if !strings.Contains(err.Error(), "--yes") {
			t.Errorf("Expected the message to point at --yes, got: %v", err)
		}
		if installed {
			t.Error("Expected install to be skipped when the guard refuses")
		}
		if pruned {
			t.Error("Expected prune to be skipped when the guard refuses")
		}
	})

	t.Run("ProceedsWithYes", func(t *testing.T) {
		t.Cleanup(func() { *cliCmd.UpgradeYes = false })
		// Given a pending prune
		mocks := setupUpgradeTest(t)
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
			return []string{"old-thing"}, nil
		}
		pruned := false
		mocks.KubernetesManager.PruneBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			pruned = true
			return nil
		}
		proj := newApplyAllProject(mocks)

		// When upgrading with --yes
		cmd := createTestUpgradeCmd()
		cmd.SetArgs([]string{"--yes"})
		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected --yes to proceed, got %v", err)
		}

		// Then the prune runs
		if !pruned {
			t.Error("Expected prune to run under --yes")
		}
	})
}

func TestUpgradeCmd_Prompt(t *testing.T) {
	createTestUpgradeCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.UpgradeCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	const originalBlueprint = "sources:\n- name: core\n  url: oci://ghcr.io/windsorcli/core:v0.5.0\n"
	const bumpedBlueprint = "sources:\n- name: core\n  url: oci://ghcr.io/windsorcli/core:v0.6.0\n"

	type promptRun struct {
		err       error
		stderr    string
		blueprint string
		installed bool
		pruned    bool
	}

	run := func(t *testing.T, input string, setup func(*ApplyMocks)) promptRun {
		t.Helper()
		*cliCmd.UpgradeYes = false
		originalIsTerminal := *cliCmd.UpgradeStdinIsTerminal
		*cliCmd.UpgradeStdinIsTerminal = func() bool { return true }
		t.Cleanup(func() {
			*cliCmd.UpgradeYes = false
			*cliCmd.UpgradeStdinIsTerminal = originalIsTerminal
		})

		mocks := setupUpgradeTest(t)
		var blueprintPath string
		mocks.BlueprintHandler.UpgradeSourcesToLatestFunc = func() ([]blueprint.SourceUpgrade, error) {
			return []blueprint.SourceUpgrade{{
				Name: "core",
				From: "oci://ghcr.io/windsorcli/core:v0.5.0",
				To:   "oci://ghcr.io/windsorcli/core:v0.6.0",
			}}, nil
		}
		mocks.BlueprintHandler.UpdateSourceURLsFunc = func([]blueprint.SourceUpgrade) error {
			return os.WriteFile(blueprintPath, []byte(bumpedBlueprint), 0644)
		}
		mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
			return []string{"old-thing"}, nil
		}
		result := promptRun{}
		mocks.KubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			result.installed = true
			return nil
		}
		mocks.KubernetesManager.PruneBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error {
			result.pruned = true
			return nil
		}
		if setup != nil {
			setup(mocks)
		}
		proj := newApplyAllProject(mocks)
		blueprintPath = filepath.Join(proj.Runtime.ConfigRoot, "blueprint.yaml")
		if err := os.MkdirAll(proj.Runtime.ConfigRoot, 0755); err != nil {
			t.Fatalf("create config root: %v", err)
		}
		if err := os.WriteFile(blueprintPath, []byte(originalBlueprint), 0644); err != nil {
			t.Fatalf("seed blueprint.yaml: %v", err)
		}

		var stderr bytes.Buffer
		cmd := createTestUpgradeCmd()
		cmd.SetIn(strings.NewReader(input))
		cmd.SetErr(&stderr)
		cmd.SetContext(stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj))
		result.err = cmd.Execute()
		result.stderr = stderr.String()
		data, err := os.ReadFile(blueprintPath)
		if err != nil {
			t.Fatalf("read blueprint.yaml: %v", err)
		}
		result.blueprint = string(data)
		return result
	}

	t.Run("ConfirmedUpgradeProceedsAndKeepsTheBump", func(t *testing.T) {
		// Given a terminal and a plan that moves a source and prunes a kustomization
		// When the user answers yes
		result := run(t, "y\n", nil)

		// Then the plan was shown, the upgrade ran, and blueprint.yaml keeps the new version
		if result.err != nil {
			t.Fatalf("Expected no error, got %v", result.err)
		}
		for _, want := range []string{"core: oci://ghcr.io/windsorcli/core:v0.5.0 -> oci://ghcr.io/windsorcli/core:v0.6.0", "old-thing", "Proceed with the upgrade?"} {
			if !strings.Contains(result.stderr, want) {
				t.Errorf("Expected the plan to contain %q, got:\n%s", want, result.stderr)
			}
		}
		if !result.installed || !result.pruned {
			t.Errorf("Expected install and prune to run, got installed=%v pruned=%v", result.installed, result.pruned)
		}
		if result.blueprint != bumpedBlueprint {
			t.Errorf("Expected blueprint.yaml to keep the bump, got %q", result.blueprint)
		}
	})

	t.Run("PrunesOnlyWhatTheOperatorConfirmed", func(t *testing.T) {
		// Given a plan that listed old-thing, and a cluster that also holds new-orphan by prune time
		calls := 0
		result := run(t, "y\n", func(mocks *ApplyMocks) {
			mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
				calls++
				if calls == 1 {
					return []string{"old-thing"}, nil
				}
				return []string{"old-thing", "new-orphan"}, nil
			}
		})

		// Then the prune is skipped, the warning names the extra, and the upgrade still completes
		if result.err != nil {
			t.Fatalf("Expected no error, got %v", result.err)
		}
		if result.pruned {
			t.Error("Expected the prune to be skipped when it exceeds the confirmed plan")
		}
		if !strings.Contains(result.stderr, "Skipping the prune") || !strings.Contains(result.stderr, "new-orphan") {
			t.Errorf("Expected a warning naming new-orphan, got:\n%s", result.stderr)
		}
	})

	t.Run("PrunesWhenTheSetShrinksAfterConfirmation", func(t *testing.T) {
		// Given a plan that listed two kustomizations and a cluster that holds only one by prune time
		calls := 0
		result := run(t, "y\n", func(mocks *ApplyMocks) {
			mocks.KubernetesManager.ListPrunableKustomizationsFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) ([]string, error) {
				calls++
				if calls == 1 {
					return []string{"old-thing", "other-thing"}, nil
				}
				return []string{"old-thing"}, nil
			}
		})

		// Then the prune runs
		if result.err != nil {
			t.Fatalf("Expected no error, got %v", result.err)
		}
		if !result.pruned {
			t.Error("Expected the prune to run for a subset of the confirmed plan")
		}
	})

	t.Run("DecliningRestoresBlueprintAndTouchesNothingElse", func(t *testing.T) {
		// Given the same plan
		// When the user answers no
		result := run(t, "n\n", nil)

		// Then the upgrade is cancelled, blueprint.yaml is back to its original bytes, and no cluster step ran
		if result.err == nil || !strings.Contains(result.err.Error(), "upgrade cancelled") {
			t.Fatalf("Expected a cancelled error, got %v", result.err)
		}
		if result.blueprint != originalBlueprint {
			t.Errorf("Expected blueprint.yaml restored, got %q", result.blueprint)
		}
		if result.installed || result.pruned {
			t.Errorf("Expected no install or prune, got installed=%v pruned=%v", result.installed, result.pruned)
		}
	})

	t.Run("ClosedInputDeclines", func(t *testing.T) {
		// Given a terminal whose input closes without an answer
		result := run(t, "", nil)

		// Then it declines and restores blueprint.yaml
		if result.err == nil || !strings.Contains(result.err.Error(), "upgrade cancelled") {
			t.Fatalf("Expected a cancelled error, got %v", result.err)
		}
		if result.blueprint != originalBlueprint {
			t.Errorf("Expected blueprint.yaml restored, got %q", result.blueprint)
		}
	})

	t.Run("FailureBeforeThePromptRestoresBlueprint", func(t *testing.T) {
		// Given a recompose that fails after Initialize and after the bump was written
		result := run(t, "y\n", func(mocks *ApplyMocks) {
			loads := 0
			mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
				loads++
				if loads > 1 {
					return fmt.Errorf("recompose failed")
				}
				return nil
			}
		})

		// Then the error surfaces and blueprint.yaml is restored
		if result.err == nil || !strings.Contains(result.err.Error(), "recompose failed") {
			t.Fatalf("Expected the recompose error, got %v", result.err)
		}
		if result.blueprint != originalBlueprint {
			t.Errorf("Expected blueprint.yaml restored, got %q", result.blueprint)
		}
	})
}

func TestUpgradeCmd_BlueprintFile(t *testing.T) {
	suppressProcessStdout(t)
	suppressProcessStderr(t)

	const original = "sources:\n- name: core\n  url: oci://ghcr.io/windsorcli/core:v0.5.0\n"
	const bumped = "sources:\n- name: core\n  url: oci://ghcr.io/windsorcli/core:v0.6.0\n"

	run := func(t *testing.T, setup func(*ApplyMocks)) (string, error) {
		t.Helper()
		*cliCmd.UpgradeYes = false
		t.Cleanup(func() { *cliCmd.UpgradeYes = false })
		mocks := setupUpgradeTest(t)
		var path string
		mocks.BlueprintHandler.UpgradeSourcesToLatestFunc = func() ([]blueprint.SourceUpgrade, error) {
			return []blueprint.SourceUpgrade{{Name: "core", From: "v0.5.0", To: "v0.6.0"}}, nil
		}
		mocks.BlueprintHandler.UpdateSourceURLsFunc = func([]blueprint.SourceUpgrade) error {
			return os.WriteFile(path, []byte(bumped), 0644)
		}
		setup(mocks)
		proj := newApplyAllProject(mocks)
		path = filepath.Join(proj.Runtime.ConfigRoot, "blueprint.yaml")
		if err := os.MkdirAll(proj.Runtime.ConfigRoot, 0755); err != nil {
			t.Fatalf("create config root: %v", err)
		}
		if err := os.WriteFile(path, []byte(original), 0644); err != nil {
			t.Fatalf("seed blueprint.yaml: %v", err)
		}
		cmd := makeApplyTestCmd(cliCmd.UpgradeCmd)
		cmd.SetArgs([]string{"--yes"})
		cmd.SetContext(stdcontext.WithValue(stdcontext.Background(), cliCmd.ProjectOverridesKey, proj))
		err := cmd.Execute()
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("read blueprint.yaml: %v", readErr)
		}
		return string(data), err
	}

	t.Run("StopsOnTwoSourcesWithOneNameBeforeAnyChange", func(t *testing.T) {
		// Given a blueprint.yaml that declares core twice
		applied := false
		got, err := run(t, func(mocks *ApplyMocks) {
			mocks.BlueprintHandler.CheckSourceNamesFunc = func() error {
				return fmt.Errorf("blueprint.yaml declares two sources with the name %q", "core")
			}
			mocks.TerraformStack.UpFunc = func(*blueprintv1alpha1.Blueprint, ...func(stdcontext.Context, string) (bool, error)) (bool, error) {
				applied = true
				return false, nil
			}
		})

		// Then it fails before it writes the file or applies Terraform
		if err == nil || !strings.Contains(err.Error(), "two sources") {
			t.Fatalf("Expected a duplicate source error, got %v", err)
		}
		if got != original || applied {
			t.Errorf("Expected no write and no apply, got applied=%v file=%q", applied, got)
		}
	})

	t.Run("RestoresTheFileWhenRecomposeFails", func(t *testing.T) {
		// Given a failure after the write and before any apply, with --yes
		got, err := run(t, func(mocks *ApplyMocks) {
			written := false
			write := mocks.BlueprintHandler.UpdateSourceURLsFunc
			mocks.BlueprintHandler.UpdateSourceURLsFunc = func(changes []blueprint.SourceUpgrade) error {
				written = true
				return write(changes)
			}
			mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
				if written {
					return fmt.Errorf("recompose failed")
				}
				return nil
			}
		})

		// Then the file has its original content
		if err == nil || got != original {
			t.Errorf("Expected an error and the original file, got %v: %q", err, got)
		}
	})

	t.Run("RestoresTheFileWhenTerraformFailsBeforeItAppliesAnything", func(t *testing.T) {
		// Given a terraform init failure
		got, err := run(t, func(mocks *ApplyMocks) {
			mocks.TerraformStack.UpFunc = func(*blueprintv1alpha1.Blueprint, ...func(stdcontext.Context, string) (bool, error)) (bool, error) {
				return false, fmt.Errorf("terraform init failed")
			}
		})

		// Then the file has its original content
		if err == nil || got != original {
			t.Errorf("Expected an error and the original file, got %v: %q", err, got)
		}
	})

	t.Run("KeepsAFileThatAnotherRunChangedAfterTheWrite", func(t *testing.T) {
		// Given a second run that writes the file before this run fails
		const other = "sources: []\n"
		got, err := run(t, func(mocks *ApplyMocks) {
			mocks.TerraformStack.UpFunc = func(*blueprintv1alpha1.Blueprint, ...func(stdcontext.Context, string) (bool, error)) (bool, error) {
				path := filepath.Join(mocks.Runtime.ConfigRoot, "blueprint.yaml")
				if writeErr := os.WriteFile(path, []byte(other), 0644); writeErr != nil {
					return false, writeErr
				}
				return false, fmt.Errorf("lock lost")
			}
		})

		// Then the content of the second run stays
		if err == nil || got != other {
			t.Errorf("Expected a failure and the other content, got %v and %q", err, got)
		}
	})

	t.Run("KeepsTheFileWhenAnotherRunHoldsTheStackLock", func(t *testing.T) {
		// Given a second run that takes the stack lock after this run writes the file
		got, err := run(t, func(mocks *ApplyMocks) {
			write := mocks.BlueprintHandler.UpdateSourceURLsFunc
			mocks.BlueprintHandler.UpdateSourceURLsFunc = func(changes []blueprint.SourceUpgrade) error {
				lock, lockErr := stacklock.ForRuntime(mocks.Runtime)
				if lockErr != nil {
					return lockErr
				}
				release, lockErr := lock.Acquire(stdcontext.Background(), stacklock.NewInfo(mocks.Runtime, "apply"), 0)
				if lockErr != nil {
					return lockErr
				}
				t.Cleanup(func() { release() })
				return write(changes)
			}
		})

		// Then the new versions stay, and the error says why
		if err == nil || got != bumped || !strings.Contains(err.Error(), "keeps the new versions") {
			t.Errorf("Expected a lock error and the new content, got %v and %q", err, got)
		}
	})

	t.Run("KeepsTheFileWhenATerraformApplyFails", func(t *testing.T) {
		// Given a failure after a terraform apply started
		got, err := run(t, func(mocks *ApplyMocks) {
			mocks.TerraformStack.UpFunc = func(*blueprintv1alpha1.Blueprint, ...func(stdcontext.Context, string) (bool, error)) (bool, error) {
				return false, fmt.Errorf("terraform apply failed")
			}
			mocks.TerraformStack.ApplyStartedFunc = func() bool { return true }
		})

		// Then the file keeps the new versions
		if err == nil || got != bumped {
			t.Errorf("Expected an error and the new file, got %v: %q", err, got)
		}
	})

	t.Run("KeepsTheFileWhenInstallFails", func(t *testing.T) {
		// Given a failure while the cluster takes the new blueprint
		got, err := run(t, func(mocks *ApplyMocks) {
			mocks.KubernetesManager.ApplyBlueprintFunc = func(*blueprintv1alpha1.Blueprint, string) error {
				return fmt.Errorf("install failed")
			}
		})

		// Then the file keeps the new versions
		if err == nil || got != bumped {
			t.Errorf("Expected an error and the new file, got %v: %q", err, got)
		}
	})
}

func TestUpgradeNodeCmd(t *testing.T) {
	t.Cleanup(func() {
		cliCmd.RootCmd().SetContext(stdcontext.Background())
		*cliCmd.UpgradeNodeAddr = ""
		*cliCmd.UpgradeNodeImage = ""
		*cliCmd.UpgradeNodeTimeout = 0
		*cliCmd.UpgradeNodeOfflineTimeout = 0
		*cliCmd.UpgradeNodeRebootMode = ""
	})

	setup := func(t *testing.T) (*bytes.Buffer, *bytes.Buffer) {
		t.Helper()
		*cliCmd.UpgradeNodeAddr = ""
		*cliCmd.UpgradeNodeImage = ""
		*cliCmd.UpgradeNodeTimeout = 0
		*cliCmd.UpgradeNodeOfflineTimeout = 0
		*cliCmd.UpgradeNodeRebootMode = ""

		stdout, stderr := captureOutput(t)
		cliCmd.RootCmd().SetOut(stdout)
		cliCmd.RootCmd().SetErr(stderr)
		return stdout, stderr
	}

	t.Run("MissingNodeFlag", func(t *testing.T) {
		setup(t)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--image", "img"})

		err := cliCmd.Execute()

		if err == nil {
			t.Error("Expected error for missing --node flag, got nil")
		}
	})

	t.Run("MissingImageFlag", func(t *testing.T) {
		setup(t)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1"})

		err := cliCmd.Execute()

		if err == nil {
			t.Error("Expected error for missing --image flag, got nil")
		}
	})

	t.Run("CheckTrustedDirectoryError", func(t *testing.T) {
		setup(t)
		mocks := setupMocks(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return stdcontext.DeadlineExceeded
		}

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img"})

		err := cliCmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected trusted directory error, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "windsor init") {
			t.Errorf("Expected a remediation that names windsor init, got: %v", we)
		}
	})

	t.Run("ConfigNotLoaded", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.IsLoadedFunc = func() bool { return false }
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img"})

		err := cliCmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "nothing to upgrade") {
			t.Errorf("Expected not-loaded error, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "windsor init") {
			t.Errorf("Expected a remediation that names windsor init, got: %v", we)
		}
	})

	t.Run("UpgradeNodeError", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mockConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "cluster.driver" {
				return "talos"
			}
			return ""
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img"})

		err := cliCmd.Execute()

		// TALOSCONFIG not set — confirms upgrade node code path was reached
		if err == nil {
			t.Error("Expected error (no TALOSCONFIG), got nil")
		}
		if !strings.Contains(err.Error(), "node upgrade failed") {
			t.Errorf("Expected node upgrade error, got: %v", err)
		}
	})

	t.Run("DefaultsOfflineTimeoutWhenFlagNotSet", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img"})

		_ = cliCmd.Execute()

		if *cliCmd.UpgradeNodeOfflineTimeout != constants.DefaultNodeOfflineTimeout {
			t.Errorf("Expected default offline timeout %v, got %v", constants.DefaultNodeOfflineTimeout, *cliCmd.UpgradeNodeOfflineTimeout)
		}
	})

	t.Run("OfflineTimeoutFollowsExplicitOverallTimeout", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img", "--timeout", "15m"})

		_ = cliCmd.Execute()

		if *cliCmd.UpgradeNodeOfflineTimeout != 15*time.Minute {
			t.Errorf("Expected offline timeout 15m, got %v", *cliCmd.UpgradeNodeOfflineTimeout)
		}
	})

	t.Run("UsesProvidedOfflineTimeout", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img", "--offline-timeout", "8m"})

		_ = cliCmd.Execute()

		if *cliCmd.UpgradeNodeOfflineTimeout != 8*time.Minute {
			t.Errorf("Expected offline timeout 8m, got %v", *cliCmd.UpgradeNodeOfflineTimeout)
		}
	})

	t.Run("RejectsOfflineTimeoutExceedingOverallTimeout", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		loadConfigCalled := false
		mockConfigHandler.LoadConfigFunc = func() error {
			loadConfigCalled = true
			return nil
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img", "--timeout", "10m", "--offline-timeout", "15m"})

		err := cliCmd.Execute()

		if err == nil {
			t.Fatal("Expected error for offline-timeout exceeding overall timeout, got nil")
		}
		if !strings.Contains(err.Error(), "--offline-timeout") || !strings.Contains(err.Error(), "cannot exceed") {
			t.Errorf("Expected guard error naming both flags, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "--offline-timeout") {
			t.Errorf("Expected a remediation that names --offline-timeout, got: %v", we)
		}
		if loadConfigCalled {
			t.Error("Expected guard to fail before LoadConfig is reachable")
		}
	})

	t.Run("AllowsOfflineTimeoutEqualToOverallTimeout", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img", "--timeout", "10m", "--offline-timeout", "10m"})

		err := cliCmd.Execute()

		// Guard should not fire; the command proceeds to the next failure (no TALOSCONFIG).
		if err == nil || strings.Contains(err.Error(), "cannot exceed") {
			t.Errorf("Expected guard to allow equal timeouts, got: %v", err)
		}
	})

	t.Run("AllowsOfflineTimeoutExceedingUnboundedOverallTimeout", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img", "--timeout", "0", "--offline-timeout", "15m"})

		err := cliCmd.Execute()

		// An explicit --timeout=0 means unbounded; the guard must not fire against it.
		if err == nil || strings.Contains(err.Error(), "cannot exceed") {
			t.Errorf("Expected guard to allow unbounded overall timeout, got: %v", err)
		}
	})

	t.Run("DefaultsToKexecRebootMode", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img"})

		err := cliCmd.Execute()

		// No TALOSCONFIG set — confirms the reboot-mode guard passed and the code reached UpgradeNode.
		if err == nil || !strings.Contains(err.Error(), "node upgrade failed") {
			t.Errorf("Expected node upgrade error (guard passed), got: %v", err)
		}
	})

	t.Run("AcceptsPowercycleRebootMode", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img", "--reboot-mode", "powercycle"})

		err := cliCmd.Execute()

		if err == nil || !strings.Contains(err.Error(), "node upgrade failed") {
			t.Errorf("Expected node upgrade error (guard passed), got: %v", err)
		}
	})

	t.Run("RejectsInvalidRebootMode", func(t *testing.T) {
		setup(t)
		mockConfigHandler := config.NewMockConfigHandler()
		loadConfigCalled := false
		mockConfigHandler.LoadConfigFunc = func() error {
			loadConfigCalled = true
			return nil
		}
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

		ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs([]string{"upgrade", "node", "--node", "10.0.0.1", "--image", "img", "--reboot-mode", "reboot-now-please"})

		err := cliCmd.Execute()

		if err == nil {
			t.Fatal("Expected error for invalid --reboot-mode, got nil")
		}
		if !strings.Contains(err.Error(), "invalid --reboot-mode") {
			t.Errorf("Expected invalid reboot-mode error, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "powercycle") {
			t.Errorf("Expected a remediation that names powercycle, got: %v", we)
		}
		if loadConfigCalled {
			t.Error("Expected guard to fail before LoadConfig is reachable")
		}
	})

}

func TestUpgradeClusterCmd_RejectsInvalidRebootModeBeforeConfig(t *testing.T) {
	t.Cleanup(func() {
		cliCmd.RootCmd().SetContext(stdcontext.Background())
		*cliCmd.UpgradeNodes = []string{}
		*cliCmd.UpgradeImage = ""
		*cliCmd.UpgradeRebootMode = ""
	})

	mockConfigHandler := config.NewMockConfigHandler()
	loadConfigCalled := false
	mockConfigHandler.LoadConfigFunc = func() error {
		loadConfigCalled = true
		return nil
	}
	mocks := setupMocks(t, &SetupOptions{ConfigHandler: mockConfigHandler})

	ctx := stdcontext.WithValue(stdcontext.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime)
	cliCmd.RootCmd().SetContext(ctx)
	cliCmd.RootCmd().SetArgs([]string{"upgrade", "cluster", "--nodes", "10.0.0.1", "--image", "img", "--reboot-mode", "reboot-now-please"})

	err := cliCmd.Execute()

	if err == nil {
		t.Fatal("Expected error for invalid --reboot-mode, got nil")
	}
	if !strings.Contains(err.Error(), "invalid --reboot-mode") {
		t.Errorf("Expected invalid reboot-mode error, got: %v", err)
	}
	if loadConfigCalled {
		t.Error("Expected guard to fail before LoadConfig is reachable, matching upgrade node's ordering")
	}
}

func TestUpgradeBootstrapManifestsCmd(t *testing.T) {
	t.Cleanup(func() { cliCmd.RootCmd().SetContext(stdcontext.Background()) })

	execute := func(t *testing.T, mocks *Mocks, args ...string) error {
		t.Helper()
		stdout, stderr := captureOutput(t)
		cliCmd.RootCmd().SetOut(stdout)
		cliCmd.RootCmd().SetErr(stderr)
		ctx := stdcontext.Background()
		if mocks != nil {
			ctx = stdcontext.WithValue(ctx, cliCmd.RuntimeOverridesKey, mocks.Runtime)
		}
		cliCmd.RootCmd().SetContext(ctx)
		cliCmd.RootCmd().SetArgs(append([]string{"upgrade", "bootstrap-manifests"}, args...))
		return cliCmd.Execute()
	}

	loadedConfig := func(loaded bool) *config.MockConfigHandler {
		handler := config.NewMockConfigHandler()
		handler.LoadConfigFunc = func() error { return nil }
		handler.IsLoadedFunc = func() bool { return loaded }
		handler.GetStringFunc = func(key string, defaultValue ...string) string {
			if key == "cluster.driver" {
				return "talos"
			}
			return ""
		}
		return handler
	}

	t.Run("RequiresTheNodeFlag", func(t *testing.T) {
		// Given no --node flag
		// When the command runs
		err := execute(t, nil)

		// Then it fails
		if err == nil {
			t.Error("Expected an error for the missing --node flag")
		}
	})

	t.Run("RejectsAnUntrustedDirectory", func(t *testing.T) {
		// Given a directory that is not trusted
		mocks := setupMocks(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error { return stdcontext.DeadlineExceeded }

		// When the command runs
		err := execute(t, mocks, "--node", "10.0.0.1")

		// Then the error names the fix
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "windsor init") {
			t.Errorf("Expected a remediation that names windsor init, got %v", err)
		}
	})

	t.Run("RejectsAContextThatIsNotLoaded", func(t *testing.T) {
		// Given no loaded configuration
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: loadedConfig(false)})

		// When the command runs
		err := execute(t, mocks, "--node", "10.0.0.1")

		// Then the error names the fix
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "windsor init") {
			t.Errorf("Expected a remediation that names windsor init, got %v", err)
		}
	})

	t.Run("ReportsASyncFailure", func(t *testing.T) {
		// Given a Talos context without a talosconfig
		t.Setenv("TALOSCONFIG", "")
		mocks := setupMocks(t, &SetupOptions{ConfigHandler: loadedConfig(true)})

		// When the command runs
		err := execute(t, mocks, "--node", "10.0.0.1")

		// Then the sync failure is returned
		if err == nil || !strings.Contains(err.Error(), "bootstrap manifest sync failed") {
			t.Errorf("Expected a sync failure, got %v", err)
		}
	})
}
