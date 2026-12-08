package cmd_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	cliCmd "github.com/windsorcli/cli/cmd"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/provisioner"
	"github.com/windsorcli/cli/pkg/provisioner/kubernetes"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

func TestInstallCmd(t *testing.T) {
	createTestInstallCmd := func() *cobra.Command {
		cmd := &cobra.Command{
			Use:   "install",
			Short: "Install the blueprint's cluster-level services",
			RunE:  cliCmd.InstallCmd.RunE,
		}

		cliCmd.InstallCmd.Flags().VisitAll(func(flag *pflag.Flag) {
			cmd.Flags().AddFlag(flag)
		})

		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)

		return cmd
	}

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("Success", func(t *testing.T) {
		mocks := setupMocks(t)
		tmpDir := mocks.TmpDir

		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextFunc = func() string { return "test-context" }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.GetConfigRootFunc = func() (string, error) { return tmpDir + "/contexts/test-context", nil }

		mockBlueprintHandler := blueprint.NewMockBlueprintHandler()
		mockBlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{}
		}

		mockKubernetesManager := kubernetes.NewMockKubernetesManager()
		mockKubernetesManager.ApplyBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error { return nil }

		// Override ConfigHandler and ProjectRoot in runtime
		mocks.Runtime.ConfigHandler = mockConfigHandler
		mocks.Runtime.ProjectRoot = tmpDir

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mockBlueprintHandler
		mockProvisioner := provisioner.NewProvisioner(mocks.Runtime, comp.BlueprintHandler, &provisioner.Provisioner{
			KubernetesManager: mockKubernetesManager,
		})

		proj := project.NewProject("", &project.Project{
			Runtime:     mocks.Runtime,
			Composer:    comp,
			Provisioner: mockProvisioner,
		})

		cmd := createTestInstallCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
	})

	t.Run("PlacesSecretsAfterInstall", func(t *testing.T) {
		mocks := setupMocks(t)
		tmpDir := mocks.TmpDir

		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextFunc = func() string { return "test-context" }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.GetConfigRootFunc = func() (string, error) { return tmpDir + "/contexts/test-context", nil }

		mockBlueprintHandler := blueprint.NewMockBlueprintHandler()
		mockBlueprintHandler.GenerateResolvedFunc = func() (*blueprintv1alpha1.Blueprint, error) {
			return &blueprintv1alpha1.Blueprint{
				Kustomizations: []blueprintv1alpha1.Kustomization{{
					Name:    "telemetry-install",
					Secrets: map[string]blueprintv1alpha1.SecretEntry{"alertmanager-slack": {Data: map[string]string{"url": "${'placed-value'}"}}},
				}},
			}, nil
		}

		mockKubernetesManager := kubernetes.NewMockKubernetesManager()
		mockKubernetesManager.ApplyBlueprintFunc = func(bp *blueprintv1alpha1.Blueprint, namespace string) error { return nil }
		mockKubernetesManager.GetKustomizationInventoryFunc = func(name, namespace string) ([]kubernetes.InventoryEntry, error) {
			return []kubernetes.InventoryEntry{{Kind: "Namespace", Name: "system-telemetry"}}, nil
		}
		var placedNs string
		var placedData map[string]string
		mockKubernetesManager.ApplySecretFunc = func(name, namespace, secretType string, stringData map[string]string, owner string) error {
			placedNs = namespace
			placedData = stringData
			return nil
		}

		mocks.Runtime.ConfigHandler = mockConfigHandler
		mocks.Runtime.ProjectRoot = tmpDir

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mockBlueprintHandler
		mockProvisioner := provisioner.NewProvisioner(mocks.Runtime, comp.BlueprintHandler, &provisioner.Provisioner{
			KubernetesManager: mockKubernetesManager,
		})

		proj := project.NewProject("", &project.Project{
			Runtime:     mocks.Runtime,
			Composer:    comp,
			Provisioner: mockProvisioner,
		})

		cmd := createTestInstallCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{})
		cmd.SetContext(ctx)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Expected success, got error: %v", err)
		}

		// The install command must run PlaceResources after Install: the secret resolves and lands in the
		// namespace its owning kustomization created.
		if placedNs != "system-telemetry" || placedData["url"] != "placed-value" {
			t.Errorf("Expected secret placed into system-telemetry with the resolved value, got ns=%q data=%v", placedNs, placedData)
		}
	})

	t.Run("SuccessWithWaitFlag", func(t *testing.T) {
		mocks := setupMocks(t)
		tmpDir := mocks.TmpDir

		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextFunc = func() string { return "test-context" }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mockConfigHandler.LoadConfigFunc = func() error { return nil }
		mockConfigHandler.GetConfigRootFunc = func() (string, error) { return tmpDir + "/contexts/test-context", nil }

		mockBlueprintHandler := blueprint.NewMockBlueprintHandler()
		mockBlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{}
		}

		mockKubernetesManager := kubernetes.NewMockKubernetesManager()
		mockKubernetesManager.ApplyBlueprintFunc = func(blueprint *blueprintv1alpha1.Blueprint, namespace string) error { return nil }
		mockKubernetesManager.WaitForKustomizationsFunc = func(ctx context.Context, blueprint *blueprintv1alpha1.Blueprint, layers kubernetes.KustomizationReporter) error {
			return nil
		}

		// Override ConfigHandler and ProjectRoot in runtime
		mocks.Runtime.ConfigHandler = mockConfigHandler
		mocks.Runtime.ProjectRoot = tmpDir

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mockBlueprintHandler
		mockProvisioner := provisioner.NewProvisioner(mocks.Runtime, comp.BlueprintHandler, &provisioner.Provisioner{
			KubernetesManager: mockKubernetesManager,
		})

		proj := project.NewProject("", &project.Project{
			Runtime:     mocks.Runtime,
			Composer:    comp,
			Provisioner: mockProvisioner,
		})

		cmd := createTestInstallCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetArgs([]string{"--wait"})
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
	})

	t.Run("ErrorCheckingTrustedDirectory", func(t *testing.T) {
		mocks := setupMocks(t)
		tmpDir := mocks.TmpDir
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not in trusted directory")
		}

		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.GetContextFunc = func() string { return "test-context" }
		mockConfigHandler.IsLoadedFunc = func() bool { return true }
		mockConfigHandler.LoadConfigFunc = func() error { return nil }

		// Override ConfigHandler and ProjectRoot in runtime
		mocks.Runtime.ConfigHandler = mockConfigHandler
		mocks.Runtime.ProjectRoot = tmpDir

		comp := composer.NewComposer(mocks.Runtime)
		mockProvisioner := provisioner.NewProvisioner(mocks.Runtime, comp.BlueprintHandler, nil)

		proj := project.NewProject("", &project.Project{
			Runtime:     mocks.Runtime,
			Composer:    comp,
			Provisioner: mockProvisioner,
		})

		cmd := createTestInstallCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected trusted directory error, got: %v", err)
		}
	})

	t.Run("ErrorLoadingConfig", func(t *testing.T) {
		tmpDir := t.TempDir()
		oldDir, _ := os.Getwd()
		os.Chdir(tmpDir)
		t.Cleanup(func() { os.Chdir(oldDir) })

		mockConfigHandler := config.NewMockConfigHandler()
		mockConfigHandler.LoadConfigFunc = func() error {
			return fmt.Errorf("config load failed")
		}
		mockConfigHandler.GetContextFunc = func() string { return "test-context" }
		mockConfigHandler.IsLoadedFunc = func() bool { return false }

		mocks := setupMocks(t, &SetupOptions{
			ConfigHandler: mockConfigHandler,
		})

		// Override ConfigHandler and ProjectRoot in runtime
		mocks.Runtime.ConfigHandler = mockConfigHandler
		mocks.Runtime.ProjectRoot = tmpDir

		comp := composer.NewComposer(mocks.Runtime)
		mockProvisioner := provisioner.NewProvisioner(mocks.Runtime, comp.BlueprintHandler, nil)

		proj := project.NewProject("", &project.Project{
			Runtime:     mocks.Runtime,
			Composer:    comp,
			Provisioner: mockProvisioner,
		})

		cmd := createTestInstallCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "failed to load config") {
			t.Errorf("Expected config load error, got: %v", err)
		}
	})
}
