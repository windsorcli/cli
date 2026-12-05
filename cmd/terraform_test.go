package cmd_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	cliCmd "github.com/windsorcli/cli/cmd"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestTerraformImportCmd(t *testing.T) {
	createCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.TerraformImportCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("ImportsThenPlansTheComponent", func(t *testing.T) {
		// Given a terraform stack that records the import and the plan
		mocks := setupApplyTest(t)
		var calls []string
		mocks.TerraformStack.ImportFunc = func(_ *blueprintv1alpha1.Blueprint, componentID, address, id string) error {
			calls = append(calls, fmt.Sprintf("import %s %s %s", componentID, address, id))
			return nil
		}
		mocks.TerraformStack.PlanFunc = func(_ *blueprintv1alpha1.Blueprint, componentID string) error {
			calls = append(calls, "plan "+componentID)
			return nil
		}
		proj := newApplyProject(mocks)

		// When executing the import command
		cmd := createCmd()
		cmd.SetArgs([]string{"cluster", "module.main.x.y", "id-1"})
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		err := cmd.Execute()

		// Then the resource is imported and the component is planned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if want := []string{"import cluster module.main.x.y id-1", "plan cluster"}; !slices.Equal(calls, want) {
			t.Errorf("Expected %v, got %v", want, calls)
		}
	})

	t.Run("ErrorWrongArgumentCount", func(t *testing.T) {
		// Given an import command with only two arguments
		mocks := setupApplyTest(t)
		proj := newApplyProject(mocks)

		// When executing the import command
		cmd := createCmd()
		cmd.SetArgs([]string{"cluster", "module.main.x.y"})
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		err := cmd.Execute()

		// Then an argument error is returned
		if err == nil {
			t.Error("Expected error for missing argument, got nil")
		}
	})

	t.Run("ErrorImportFailsSkipsPlan", func(t *testing.T) {
		// Given a terraform stack whose import fails
		mocks := setupApplyTest(t)
		mocks.TerraformStack.ImportFunc = func(*blueprintv1alpha1.Blueprint, string, string, string) error {
			return fmt.Errorf("resource does not exist")
		}
		planned := false
		mocks.TerraformStack.PlanFunc = func(*blueprintv1alpha1.Blueprint, string) error {
			planned = true
			return nil
		}
		proj := newApplyProject(mocks)

		// When executing the import command
		cmd := createCmd()
		cmd.SetArgs([]string{"cluster", "module.main.x.y", "id-1"})
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		err := cmd.Execute()

		// Then the import error is returned and no plan runs
		if err == nil || !strings.Contains(err.Error(), "error importing module.main.x.y into cluster") {
			t.Errorf("Expected import error, got %v", err)
		}
		if planned {
			t.Error("Expected no plan after a failed import")
		}
	})

	t.Run("ErrorCheckingTrustedDirectory", func(t *testing.T) {
		// Given an untrusted directory
		mocks := setupApplyTest(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not in trusted directory")
		}
		proj := newApplyProject(mocks)

		// When executing the import command
		cmd := createCmd()
		cmd.SetArgs([]string{"cluster", "module.main.x.y", "id-1"})
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		err := cmd.Execute()

		// Then a trusted directory error is returned
		if err == nil || !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected trusted directory error, got %v", err)
		}
	})

	t.Run("CheckAuthFailureBlocksImport", func(t *testing.T) {
		// Given credentials that do not resolve
		mocks := setupApplyTest(t)
		mocks.ToolsManager.CheckAuthFunc = func() error { return fmt.Errorf("aws credentials did not resolve") }
		imported := false
		mocks.TerraformStack.ImportFunc = func(*blueprintv1alpha1.Blueprint, string, string, string) error {
			imported = true
			return nil
		}
		proj := newApplyProject(mocks)

		// When executing the import command
		cmd := createCmd()
		cmd.SetArgs([]string{"cluster", "module.main.x.y", "id-1"})
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		err := cmd.Execute()

		// Then the credential error is returned and no import runs
		if err == nil || !strings.Contains(err.Error(), "aws credentials did not resolve") {
			t.Errorf("Expected credential error, got %v", err)
		}
		if imported {
			t.Error("Expected no import when the credential check fails")
		}
	})
}

func TestTerraformUntaintCmd(t *testing.T) {
	createCmd := func() *cobra.Command { return makeApplyTestCmd(cliCmd.TerraformUntaintCmd) }

	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("UntaintsThenPlansTheComponent", func(t *testing.T) {
		// Given a terraform stack that records the untaint and the plan
		mocks := setupApplyTest(t)
		var calls []string
		mocks.TerraformStack.UntaintFunc = func(_ *blueprintv1alpha1.Blueprint, componentID, address string) error {
			calls = append(calls, fmt.Sprintf("untaint %s %s", componentID, address))
			return nil
		}
		mocks.TerraformStack.PlanFunc = func(_ *blueprintv1alpha1.Blueprint, componentID string) error {
			calls = append(calls, "plan "+componentID)
			return nil
		}
		proj := newApplyProject(mocks)

		// When executing the untaint command
		cmd := createCmd()
		cmd.SetArgs([]string{"cluster", "module.main.x.y"})
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		err := cmd.Execute()

		// Then the resource is untainted and the component is planned
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if want := []string{"untaint cluster module.main.x.y", "plan cluster"}; !slices.Equal(calls, want) {
			t.Errorf("Expected %v, got %v", want, calls)
		}
	})

	t.Run("ErrorWrongArgumentCount", func(t *testing.T) {
		// Given an untaint command with only one argument
		mocks := setupApplyTest(t)
		proj := newApplyProject(mocks)

		// When executing the untaint command
		cmd := createCmd()
		cmd.SetArgs([]string{"cluster"})
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		err := cmd.Execute()

		// Then an argument error is returned
		if err == nil {
			t.Error("Expected error for missing argument, got nil")
		}
	})

	t.Run("ErrorUntaintFails", func(t *testing.T) {
		// Given a terraform stack whose untaint fails
		mocks := setupApplyTest(t)
		mocks.TerraformStack.UntaintFunc = func(*blueprintv1alpha1.Blueprint, string, string) error {
			return fmt.Errorf("no such resource instance")
		}
		proj := newApplyProject(mocks)

		// When executing the untaint command
		cmd := createCmd()
		cmd.SetArgs([]string{"cluster", "module.main.x.y"})
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		err := cmd.Execute()

		// Then the untaint error is returned
		if err == nil || !strings.Contains(err.Error(), "error untainting module.main.x.y in cluster") {
			t.Errorf("Expected untaint error, got %v", err)
		}
	})
}
