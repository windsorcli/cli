package cmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	cliCmd "github.com/windsorcli/cli/cmd"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/goccy/go-yaml"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Setup
// =============================================================================

type ShowMocks struct {
	ConfigHandler    config.ConfigHandler
	Shell            *shell.MockShell
	BlueprintHandler *blueprint.MockBlueprintHandler
	Runtime          *runtime.Runtime
	TmpDir           string
}

func setupShowTest(t *testing.T, opts ...*SetupOptions) *ShowMocks {
	t.Helper()

	mockConfigHandler := config.NewMockConfigHandler()
	mockConfigHandler.GetContextFunc = func() string { return "test-context" }
	mockConfigHandler.IsDevModeFunc = func(contextName string) bool { return false }
	mockConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
		if len(defaultValue) > 0 {
			return defaultValue[0]
		}
		return ""
	}
	mockConfigHandler.GetBoolFunc = func(key string, defaultValue ...bool) bool {
		if len(defaultValue) > 0 {
			return defaultValue[0]
		}
		return false
	}
	mockConfigHandler.IsLoadedFunc = func() bool { return true }
	mockConfigHandler.LoadConfigFunc = func() error { return nil }
	mockConfigHandler.SaveConfigFunc = func(hasSetFlags ...bool) error { return nil }
	mockConfigHandler.GenerateContextIDFunc = func() error { return nil }

	testOpts := &SetupOptions{}
	if len(opts) > 0 && opts[0] != nil {
		testOpts = opts[0]
	}
	testOpts.ConfigHandler = mockConfigHandler
	baseMocks := setupMocks(t, testOpts)
	tmpDir := baseMocks.TmpDir
	mockConfigHandler.GetConfigRootFunc = func() (string, error) { return tmpDir + "/contexts/test-context", nil }

	baseMocks.Shell.CheckTrustedDirectoryFunc = func() error { return nil }

	testBlueprint := &blueprintv1alpha1.Blueprint{
		Kind:       "Blueprint",
		ApiVersion: "blueprints.windsorcli.dev/v1alpha1",
		Metadata: blueprintv1alpha1.Metadata{
			Name:        "test-blueprint",
			Description: "Test blueprint for show command",
		},
		TerraformComponents: []blueprintv1alpha1.TerraformComponent{
			{
				Name: "test-component",
				Path: "test/path",
				Inputs: map[string]any{
					"deferred": "${terraform_output(\"cluster\", \"endpoint\")}",
					"literal":  "value",
					"long":     strings.Repeat("line\n", 25),
				},
			},
		},
		Kustomizations: []blueprintv1alpha1.Kustomization{
			{
				Name: "test-kustomization",
				Path: "${terraform_output(\"cluster\", \"path\")}",
				Substitutions: map[string]string{
					"DEFERRED_ENDPOINT": "${terraform_output(\"cluster\", \"endpoint\")}",
					"LITERAL":           "value",
				},
			},
		},
	}

	mockBlueprintHandler := blueprint.NewMockBlueprintHandler()
	mockBlueprintHandler.LoadBlueprintFunc = func(...string) error { return nil }
	mockBlueprintHandler.WriteFunc = func(overwrite ...bool) error { return nil }
	mockBlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint { return testBlueprint }
	mockBlueprintHandler.GetDeferredPathsFunc = func() map[string]bool {
		return map[string]bool{
			"terraform.test-component.inputs.deferred":                     true,
			"kustomize.test-kustomization.substitutions.DEFERRED_ENDPOINT": true,
		}
	}

	rt := runtime.NewRuntime(&runtime.Runtime{
		Shell:         baseMocks.Shell,
		ConfigHandler: baseMocks.ConfigHandler,
		ProjectRoot:   tmpDir,
		ToolsManager:  baseMocks.ToolsManager,
	})
	if rt == nil {
		t.Fatal("Failed to create runtime")
	}

	return &ShowMocks{
		ConfigHandler:    baseMocks.ConfigHandler,
		Shell:            baseMocks.Shell,
		BlueprintHandler: mockBlueprintHandler,
		Runtime:          rt,
		TmpDir:           tmpDir,
	}
}

// =============================================================================
// Test Cases
// =============================================================================

func TestShowBlueprintCmd(t *testing.T) {
	createTestCmd := func() *cobra.Command {
		*cliCmd.ShowBlueprintJSON = false
		*cliCmd.ShowBlueprintRaw = false
		*cliCmd.ShowBlueprintFull = false
		cmd := &cobra.Command{
			Use:          "blueprint",
			Short:        "Display the fully rendered blueprint",
			RunE:         cliCmd.ShowBlueprintCmd.RunE,
			SilenceUsage: true,
		}

		cliCmd.ShowBlueprintCmd.Flags().VisitAll(func(flag *pflag.Flag) {
			cmd.Flags().AddFlag(flag)
		})

		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		return cmd
	}

	setupOutput := func(t *testing.T) (*bytes.Buffer, *bytes.Buffer, func()) {
		t.Helper()
		stdout := new(bytes.Buffer)
		stderr := new(bytes.Buffer)

		oldStdout := os.Stdout
		oldStderr := os.Stderr

		rStdout, wStdout, _ := os.Pipe()
		rStderr, wStderr, _ := os.Pipe()

		os.Stdout = wStdout
		os.Stderr = wStderr

		doneStdout := make(chan struct{})
		doneStderr := make(chan struct{})

		go func() {
			io.Copy(stdout, rStdout)
			rStdout.Close()
			close(doneStdout)
		}()
		go func() {
			io.Copy(stderr, rStderr)
			rStderr.Close()
			close(doneStderr)
		}()

		cleanup := func() {
			wStdout.Close()
			wStderr.Close()
			<-doneStdout
			<-doneStderr
			os.Stdout = oldStdout
			os.Stderr = oldStderr
		}
		t.Cleanup(cleanup)

		return stdout, stderr, func() {
			wStdout.Close()
			wStderr.Close()
			<-doneStdout
			<-doneStderr
		}
	}

	t.Run("SuccessWithYAMLOutput", func(t *testing.T) {
		mocks := setupShowTest(t)

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		stdout, stderr, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		_ = cmd.Execute()

		closePipes()

		output := stdout.String()
		if output == "" {
			t.Error("Expected non-empty stdout output")
		}

		var bp blueprintv1alpha1.Blueprint
		if err := yaml.Unmarshal([]byte(output), &bp); err != nil {
			t.Errorf("Expected valid YAML output, got error: %v", err)
		}

		if bp.Metadata.Name != "test-blueprint" {
			t.Errorf("Expected blueprint name 'test-blueprint', got %q", bp.Metadata.Name)
		}
		if got := bp.TerraformComponents[0].Inputs["deferred"]; got != "<deferred>" {
			t.Errorf("Expected deferred input to be <deferred>, got %v", got)
		}
		if got := bp.TerraformComponents[0].Inputs["literal"]; got != "value" {
			t.Errorf("Expected literal input to remain value, got %v", got)
		}

		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SuccessWithJSONOutput", func(t *testing.T) {
		mocks := setupShowTest(t)

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		stdout, stderr, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--json"})
		_ = cmd.Execute()

		closePipes()

		output := stdout.String()
		if output == "" {
			t.Error("Expected non-empty stdout output")
		}

		var bp blueprintv1alpha1.Blueprint
		if err := json.Unmarshal([]byte(output), &bp); err != nil {
			t.Errorf("Expected valid JSON output, got error: %v", err)
		}

		if bp.Metadata.Name != "test-blueprint" {
			t.Errorf("Expected blueprint name 'test-blueprint', got %q", bp.Metadata.Name)
		}
		if got := bp.TerraformComponents[0].Inputs["deferred"]; got != "<deferred>" {
			t.Errorf("Expected deferred input to be <deferred>, got %v", got)
		}
		if got := bp.TerraformComponents[0].Inputs["literal"]; got != "value" {
			t.Errorf("Expected literal input to remain value, got %v", got)
		}

		if !strings.Contains(output, "\"Kind\"") {
			t.Error("Expected JSON output to contain JSON structure")
		}

		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	runShowBlueprint := func(t *testing.T, args ...string) string {
		t.Helper()
		mocks := setupShowTest(t)
		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler
		proj := project.NewProject("", &project.Project{Runtime: mocks.Runtime, Composer: comp})
		stdout, _, closePipes := setupOutput(t)
		cmd := createTestCmd()
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		cmd.SetArgs(args)
		_ = cmd.Execute()
		closePipes()
		return stdout.String()
	}
	const placeholder = "<multi-line string, 25 lines; use --full to expand>"

	t.Run("YAMLCollapsesLongStrings", func(t *testing.T) {
		output := runShowBlueprint(t)
		if !strings.Contains(output, placeholder) {
			t.Errorf("Expected placeholder in output, got:\n%s", output)
		}
	})

	t.Run("FullYAMLPrintsLongStringsAsLiteralBlock", func(t *testing.T) {
		output := runShowBlueprint(t, "--full")
		if strings.Contains(output, placeholder) {
			t.Errorf("Expected no placeholder with --full, got:\n%s", output)
		}
		if !strings.Contains(output, "long: |") {
			t.Errorf("Expected literal block style, got:\n%s", output)
		}
	})

	t.Run("JSONAlwaysPrintsFullValues", func(t *testing.T) {
		output := runShowBlueprint(t, "--json")
		if strings.Contains(output, placeholder) {
			t.Errorf("Expected no placeholder in JSON, got:\n%s", output)
		}
		if !strings.Contains(output, strings.Repeat("line\\n", 25)) {
			t.Errorf("Expected full string in JSON, got:\n%s", output)
		}
	})

	t.Run("FullCombinesWithRaw", func(t *testing.T) {
		output := runShowBlueprint(t, "--full", "--raw")
		if strings.Contains(output, placeholder) || strings.Contains(output, "<deferred>") {
			t.Errorf("Expected full raw output, got:\n%s", output)
		}
		if !strings.Contains(output, "terraform_output") {
			t.Errorf("Expected deferred expression text, got:\n%s", output)
		}
	})

	t.Run("SuccessWithRawYAMLOutput", func(t *testing.T) {
		mocks := setupShowTest(t)

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		stdout, stderr, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--raw"})
		_ = cmd.Execute()

		closePipes()

		output := stdout.String()
		if output == "" {
			t.Error("Expected non-empty stdout output")
		}

		var bp blueprintv1alpha1.Blueprint
		if err := yaml.Unmarshal([]byte(output), &bp); err != nil {
			t.Errorf("Expected valid YAML output, got error: %v", err)
		}
		if got := bp.TerraformComponents[0].Inputs["deferred"]; got != "${terraform_output(\"cluster\", \"endpoint\")}" {
			t.Errorf("Expected deferred input to remain expression in raw mode, got %v", got)
		}
		if strings.Contains(output, "<deferred>") {
			t.Error("Expected raw mode output to not contain <deferred>")
		}
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SuccessStripsMessages", func(t *testing.T) {
		mocks := setupShowTest(t)

		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Kind:       "Blueprint",
				ApiVersion: "blueprints.windsorcli.dev/v1alpha1",
				Metadata:   blueprintv1alpha1.Metadata{Name: "test-blueprint"},
				Messages: []blueprintv1alpha1.Message{
					{When: "dev == true", Text: "Grafana is ready at ${grafana_effective.url}"},
				},
			}
		}

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		stdout, _, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		_ = cmd.Execute()

		closePipes()

		output := stdout.String()
		if strings.Contains(output, "messages:") {
			t.Errorf("Expected output to omit messages, got: %s", output)
		}
		if strings.Contains(output, "Grafana is ready") {
			t.Errorf("Expected output to omit message text, got: %s", output)
		}
	})

	t.Run("CheckTrustedDirectoryError", func(t *testing.T) {
		mocks := setupShowTest(t)

		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not in trusted directory")
		}

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected trusted directory error, got: %v", err)
		}
	})

	t.Run("BlueprintGenerationFailure", func(t *testing.T) {
		mocks := setupShowTest(t)

		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return nil
		}

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "failed to generate blueprint") {
			t.Errorf("Expected blueprint generation error, got: %v", err)
		}
	})

	t.Run("CommandInitialization", func(t *testing.T) {
		cmd := cliCmd.ShowBlueprintCmd

		if cmd.Use != "blueprint" {
			t.Errorf("Expected Use to be 'blueprint', got %q", cmd.Use)
		}
		if cmd.Short == "" {
			t.Error("Expected non-empty Short description")
		}
		if cmd.Long == "" {
			t.Error("Expected non-empty Long description")
		}

		jsonFlag := cmd.Flags().Lookup("json")
		if jsonFlag == nil {
			t.Error("Expected --json flag to be defined")
		}
		if jsonFlag.Usage == "" {
			t.Error("Expected non-empty flag usage")
		}
		rawFlag := cmd.Flags().Lookup("raw")
		if rawFlag == nil {
			t.Error("Expected --raw flag to be defined")
		}
		if rawFlag.Usage == "" {
			t.Error("Expected non-empty raw flag usage")
		}
	})

	t.Run("ShowCommandInitialization", func(t *testing.T) {
		cmd := cliCmd.ShowCmd

		if cmd.Use != "show" {
			t.Errorf("Expected Use to be 'show', got %q", cmd.Use)
		}
		if cmd.Short == "" {
			t.Error("Expected non-empty Short description")
		}
		if cmd.Long == "" {
			t.Error("Expected non-empty Long description")
		}
	})
}

func TestShowValuesCmd(t *testing.T) {
	createTestCmd := func() *cobra.Command {
		*cliCmd.ShowValuesJSON = false
		cmd := &cobra.Command{
			Use:          "values",
			Short:        "Display the effective context values",
			RunE:         cliCmd.ShowValuesCmd.RunE,
			SilenceUsage: true,
		}

		cliCmd.ShowValuesCmd.Flags().VisitAll(func(flag *pflag.Flag) {
			cmd.Flags().AddFlag(flag)
		})

		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		return cmd
	}

	setupOutput := func(t *testing.T) (*bytes.Buffer, func()) {
		t.Helper()
		stdout := new(bytes.Buffer)

		oldStdout := os.Stdout
		rStdout, wStdout, _ := os.Pipe()
		os.Stdout = wStdout

		done := make(chan struct{})
		go func() {
			io.Copy(stdout, rStdout)
			rStdout.Close()
			close(done)
		}()

		t.Cleanup(func() {
			wStdout.Close()
			<-done
			os.Stdout = oldStdout
		})

		return stdout, func() {
			wStdout.Close()
			<-done
		}
	}

	t.Run("SuccessWithYAMLAndDescriptions", func(t *testing.T) {
		mocks := setupShowTest(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"provider": "docker", "dev": true}, nil
		}
		mocks.ConfigHandler.(*config.MockConfigHandler).GetSchemaFunc = func() map[string]any {
			return map[string]any{
				"$schema": "https://json-schema.org/draft/2020-12/schema",
				"type":    "object",
				"properties": map[string]any{
					"provider": map[string]any{
						"type":        "string",
						"description": "Cloud or platform provider.",
					},
				},
			}
		}

		proj := project.NewProject("", &project.Project{
			Runtime: mocks.Runtime,
		})

		stdout, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		_ = cmd.Execute()

		closePipes()

		output := stdout.String()
		if output == "" {
			t.Error("Expected non-empty stdout output")
		}
		if !strings.Contains(output, "# Cloud or platform provider.") {
			t.Errorf("Expected description comment in output, got:\n%s", output)
		}
		if !strings.Contains(output, "provider: docker") {
			t.Errorf("Expected provider value in output, got:\n%s", output)
		}
	})

	t.Run("RedactsSensitiveValues", func(t *testing.T) {
		mocks := setupShowTest(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"cdn": map[string]any{
					"cloudflare_api_key": "SUPERSECRET",
					"zone":               "example.com",
				},
			}, nil
		}
		mocks.ConfigHandler.(*config.MockConfigHandler).GetSensitivePathsFunc = func() []string {
			return []string{"cdn.cloudflare_api_key"}
		}
		mocks.ConfigHandler.(*config.MockConfigHandler).GetSchemaFunc = func() map[string]any {
			return nil
		}

		proj := project.NewProject("", &project.Project{
			Runtime: mocks.Runtime,
		})

		stdout, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		_ = cmd.Execute()

		closePipes()

		output := stdout.String()
		if strings.Contains(output, "SUPERSECRET") {
			t.Errorf("Expected sensitive value to be redacted, but it leaked:\n%s", output)
		}
		if !strings.Contains(output, config.SensitiveRedactionMarker) {
			t.Errorf("Expected redaction marker %q in output, got:\n%s", config.SensitiveRedactionMarker, output)
		}
		if !strings.Contains(output, "example.com") {
			t.Errorf("Expected non-sensitive sibling preserved, got:\n%s", output)
		}
	})

	t.Run("SchemaOnlyFieldsRenderedCommentedOut", func(t *testing.T) {
		mocks := setupShowTest(t)
		// values has gateway.enabled but not gateway.driver (no default in schema)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{
				"gateway": map[string]any{"enabled": true},
			}, nil
		}
		mocks.ConfigHandler.(*config.MockConfigHandler).GetSchemaFunc = func() map[string]any {
			return map[string]any{
				"$schema": "https://json-schema.org/draft/2020-12/schema",
				"type":    "object",
				"properties": map[string]any{
					"gateway": map[string]any{
						"type":        "object",
						"description": "Gateway configuration.",
						"properties": map[string]any{
							"enabled": map[string]any{
								"type":        "boolean",
								"description": "Enable gateway.",
							},
							"driver": map[string]any{
								"type":        "string",
								"description": "Gateway driver.",
							},
						},
					},
				},
			}
		}

		proj := project.NewProject("", &project.Project{
			Runtime: mocks.Runtime,
		})

		stdout, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		_ = cmd.Execute()

		closePipes()

		output := stdout.String()
		if !strings.Contains(output, "enabled: true") {
			t.Errorf("Expected enabled value in output, got:\n%s", output)
		}
		if !strings.Contains(output, "# Gateway driver.") {
			t.Errorf("Expected driver description comment in output, got:\n%s", output)
		}
		if !strings.Contains(output, "# driver:") {
			t.Errorf("Expected commented-out driver field in output, got:\n%s", output)
		}
	})

	t.Run("SuccessWithYAMLNoSchema", func(t *testing.T) {
		mocks := setupShowTest(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"provider": "docker"}, nil
		}

		proj := project.NewProject("", &project.Project{
			Runtime: mocks.Runtime,
		})

		stdout, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		_ = cmd.Execute()

		closePipes()

		output := stdout.String()
		if output == "" {
			t.Error("Expected non-empty stdout output")
		}
		if !strings.Contains(output, "provider: docker") {
			t.Errorf("Expected provider value in output, got:\n%s", output)
		}
		if strings.Contains(output, "#") {
			t.Errorf("Expected no comments when schema is absent, got:\n%s", output)
		}
	})

	t.Run("SuccessWithJSONOutput", func(t *testing.T) {
		mocks := setupShowTest(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"provider": "aws"}, nil
		}

		proj := project.NewProject("", &project.Project{
			Runtime: mocks.Runtime,
		})

		stdout, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--json"})
		_ = cmd.Execute()

		closePipes()

		output := stdout.String()
		if output == "" {
			t.Error("Expected non-empty stdout output")
		}

		var values map[string]any
		if err := json.Unmarshal([]byte(output), &values); err != nil {
			t.Errorf("Expected valid JSON output, got error: %v", err)
		}
		if values["provider"] != "aws" {
			t.Errorf("Expected provider 'aws', got %v", values["provider"])
		}
		if strings.Contains(output, "#") {
			t.Errorf("Expected no comments in JSON output, got:\n%s", output)
		}
	})

	t.Run("CheckTrustedDirectoryError", func(t *testing.T) {
		mocks := setupShowTest(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not in trusted directory")
		}

		proj := project.NewProject("", &project.Project{
			Runtime: mocks.Runtime,
		})

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected trusted directory error, got: %v", err)
		}
	})

	t.Run("GetContextValuesError", func(t *testing.T) {
		mocks := setupShowTest(t)
		mocks.ConfigHandler.(*config.MockConfigHandler).GetContextValuesFunc = func() (map[string]any, error) {
			return nil, fmt.Errorf("schema load failure")
		}

		proj := project.NewProject("", &project.Project{
			Runtime: mocks.Runtime,
		})

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "failed to get context values") {
			t.Errorf("Expected context values error, got: %v", err)
		}
	})

	t.Run("CommandInitialization", func(t *testing.T) {
		cmd := cliCmd.ShowValuesCmd

		if cmd.Use != "values" {
			t.Errorf("Expected Use to be 'values', got %q", cmd.Use)
		}
		if cmd.Short == "" {
			t.Error("Expected non-empty Short description")
		}
		if cmd.Long == "" {
			t.Error("Expected non-empty Long description")
		}

		jsonFlag := cmd.Flags().Lookup("json")
		if jsonFlag == nil {
			t.Error("Expected --json flag to be defined")
		}
		if jsonFlag.Usage == "" {
			t.Error("Expected non-empty flag usage")
		}
	})
}

func TestShowKustomizationCmd(t *testing.T) {
	createTestCmd := func() *cobra.Command {
		*cliCmd.ShowKustomizationJSON = false
		cmd := &cobra.Command{
			Use:          "kustomization",
			Short:        "Display the Flux Kustomization resource for a component",
			RunE:         cliCmd.ShowKustomizationCmd.RunE,
			SilenceUsage: true,
		}

		cliCmd.ShowKustomizationCmd.Flags().VisitAll(func(flag *pflag.Flag) {
			cmd.Flags().AddFlag(flag)
		})

		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		return cmd
	}

	setupOutput := func(t *testing.T) (*bytes.Buffer, *bytes.Buffer, func()) {
		t.Helper()
		stdout := new(bytes.Buffer)
		stderr := new(bytes.Buffer)

		oldStdout := os.Stdout
		oldStderr := os.Stderr

		rStdout, wStdout, _ := os.Pipe()
		rStderr, wStderr, _ := os.Pipe()

		os.Stdout = wStdout
		os.Stderr = wStderr

		doneStdout := make(chan struct{})
		doneStderr := make(chan struct{})

		go func() {
			io.Copy(stdout, rStdout)
			rStdout.Close()
			close(doneStdout)
		}()
		go func() {
			io.Copy(stderr, rStderr)
			rStderr.Close()
			close(doneStderr)
		}()

		cleanup := func() {
			wStdout.Close()
			wStderr.Close()
			<-doneStdout
			<-doneStderr
			os.Stdout = oldStdout
			os.Stderr = oldStderr
		}
		t.Cleanup(cleanup)

		return stdout, stderr, func() {
			wStdout.Close()
			wStderr.Close()
			<-doneStdout
			<-doneStderr
		}
	}

	t.Run("SuccessWithYAMLOutput", func(t *testing.T) {
		mocks := setupShowTest(t)

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		stdout, stderr, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"test-kustomization"})
		_ = cmd.Execute()

		closePipes()

		output := stdout.String()
		if output == "" {
			t.Error("Expected non-empty stdout output")
		}

		var kustomization kustomizev1.Kustomization
		if err := yaml.Unmarshal([]byte(output), &kustomization); err != nil {
			t.Errorf("Expected valid YAML output, got error: %v", err)
		}

		if kustomization.Name != "test-kustomization" {
			t.Errorf("Expected kustomization name 'test-kustomization', got %q", kustomization.Name)
		}

		if kustomization.Kind != "Kustomization" {
			t.Errorf("Expected Kind 'Kustomization', got %q", kustomization.Kind)
		}

		if kustomization.APIVersion != "kustomize.toolkit.fluxcd.io/v1" {
			t.Errorf("Expected APIVersion 'kustomize.toolkit.fluxcd.io/v1', got %q", kustomization.APIVersion)
		}
		if got := kustomization.Spec.Path; got != "kustomize/${terraform_output(\"cluster\", \"path\")}" {
			t.Errorf("Expected kustomization path unredacted (a Kustomization's Path is never deferred in practice), got %q", got)
		}

		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SuccessWithJSONOutput", func(t *testing.T) {
		mocks := setupShowTest(t)

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		stdout, stderr, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"test-kustomization", "--json"})
		_ = cmd.Execute()

		closePipes()

		output := stdout.String()
		if output == "" {
			t.Error("Expected non-empty stdout output")
		}

		var kustomization kustomizev1.Kustomization
		if err := json.Unmarshal([]byte(output), &kustomization); err != nil {
			t.Errorf("Expected valid JSON output, got error: %v", err)
		}

		if kustomization.Name != "test-kustomization" {
			t.Errorf("Expected kustomization name 'test-kustomization', got %q", kustomization.Name)
		}

		if !strings.Contains(output, "\"kind\"") {
			t.Error("Expected JSON output to contain JSON structure")
		}
		if got := kustomization.Spec.Path; got != "kustomize/${terraform_output(\"cluster\", \"path\")}" {
			t.Errorf("Expected kustomization path unredacted (a Kustomization's Path is never deferred in practice), got %q", got)
		}

		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SuccessWithNoArgsListsNames", func(t *testing.T) {
		mocks := setupShowTest(t)

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		stdout, stderr, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		_ = cmd.Execute()

		closePipes()

		if got := strings.TrimSpace(stdout.String()); got != "test-kustomization" {
			t.Errorf("Expected listing to contain 'test-kustomization', got %q", got)
		}
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SuccessWithNoArgsListsFluxSystemTiers", func(t *testing.T) {
		mocks := setupShowTest(t)

		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Kustomizations: []blueprintv1alpha1.Kustomization{
					{Name: "test-kustomization", Path: "test/path"},
				},
				FluxSystems: []blueprintv1alpha1.FluxSystem{
					{
						Name: "cert-manager",
						Path: "pki/cert-manager",
						Install: &blueprintv1alpha1.Kustomization{
							Components: []string{"helm-release"},
						},
						Resources: []blueprintv1alpha1.FluxVariant{
							{Kustomization: blueprintv1alpha1.Kustomization{Components: []string{"private-issuer/ca"}}},
						},
					},
				},
			}
		}
		mocks.BlueprintHandler.GetDeferredPathsFunc = func() map[string]bool { return nil }

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		stdout, stderr, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--json"})
		_ = cmd.Execute()

		closePipes()

		var names []string
		if err := json.Unmarshal(stdout.Bytes(), &names); err != nil {
			t.Fatalf("Expected valid JSON array output, got error: %v\noutput: %s", err, stdout.String())
		}
		expected := []string{"test-kustomization", "cert-manager-install", "cert-manager-resources"}
		if !slices.Equal(names, expected) {
			t.Errorf("Expected names %v, got %v", expected, names)
		}
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("SuccessWithFluxSystemTierLookup", func(t *testing.T) {
		mocks := setupShowTest(t)

		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				FluxSystems: []blueprintv1alpha1.FluxSystem{
					{
						Name: "cert-manager",
						Path: "pki/cert-manager",
						Install: &blueprintv1alpha1.Kustomization{
							Components: []string{"helm-release"},
						},
					},
				},
			}
		}
		mocks.BlueprintHandler.GetDeferredPathsFunc = func() map[string]bool { return nil }

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		stdout, stderr, closePipes := setupOutput(t)

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"cert-manager-install"})
		_ = cmd.Execute()

		closePipes()

		var kustomization kustomizev1.Kustomization
		if err := yaml.Unmarshal(stdout.Bytes(), &kustomization); err != nil {
			t.Fatalf("Expected valid YAML output, got error: %v\noutput: %s", err, stdout.String())
		}
		if kustomization.Name != "cert-manager-install" {
			t.Errorf("Expected kustomization name 'cert-manager-install', got %q", kustomization.Name)
		}
		if kustomization.Spec.Path != "kustomize/pki/cert-manager/install" {
			t.Errorf("Expected path 'kustomize/pki/cert-manager/install', got %q", kustomization.Spec.Path)
		}
		if stderr.String() != "" {
			t.Error("Expected empty stderr")
		}
	})

	t.Run("FluxSystemNameReturnsTierList", func(t *testing.T) {
		mocks := setupShowTest(t)

		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				FluxSystems: []blueprintv1alpha1.FluxSystem{
					{
						Name: "cert-manager",
						Path: "pki/cert-manager",
						Install: &blueprintv1alpha1.Kustomization{
							Components: []string{"helm-release"},
						},
						Resources: []blueprintv1alpha1.FluxVariant{
							{Kustomization: blueprintv1alpha1.Kustomization{Components: []string{"private-issuer/ca"}}},
						},
					},
				},
			}
		}
		mocks.BlueprintHandler.GetDeferredPathsFunc = func() map[string]bool { return nil }

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"cert-manager"})
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		werr := werror.Find(err)
		if werr == nil || !strings.Contains(werr.Remediation, "cert-manager-install") || !strings.Contains(werr.Remediation, "cert-manager-resources") {
			t.Errorf("Expected the hint to list tier names, got %+v", werr)
		}
	})

	t.Run("FluxSystemWithNoTiersReturnsClearError", func(t *testing.T) {
		mocks := setupShowTest(t)

		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				FluxSystems: []blueprintv1alpha1.FluxSystem{
					{Name: "empty-sys"},
				},
			}
		}
		mocks.BlueprintHandler.GetDeferredPathsFunc = func() map[string]bool { return nil }

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"empty-sys"})
		err := cmd.Execute()

		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if !strings.Contains(err.Error(), "no compiled install or resources tiers") {
			t.Errorf("Expected error to explain the system has no tiers, got: %v", err)
		}
		if strings.HasSuffix(err.Error(), ": ") {
			t.Errorf("Expected error to not end with a dangling colon, got: %v", err)
		}
	})

	t.Run("KustomizationNotFound", func(t *testing.T) {
		mocks := setupShowTest(t)

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"nonexistent-kustomization"})
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "kustomization \"nonexistent-kustomization\" not found") {
			t.Errorf("Expected kustomization not found error, got: %v", err)
		}
	})

	t.Run("CheckTrustedDirectoryError", func(t *testing.T) {
		mocks := setupShowTest(t)

		mocks.Shell.CheckTrustedDirectoryFunc = func() error {
			return fmt.Errorf("not in trusted directory")
		}

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"test-kustomization"})
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "not in a trusted directory") {
			t.Errorf("Expected trusted directory error, got: %v", err)
		}
	})

	t.Run("BlueprintGenerationFailure", func(t *testing.T) {
		mocks := setupShowTest(t)

		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return nil
		}

		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler

		proj := project.NewProject("", &project.Project{
			Runtime:  mocks.Runtime,
			Composer: comp,
		})

		cmd := createTestCmd()
		ctx := context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"test-kustomization"})
		err := cmd.Execute()

		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		if !strings.Contains(err.Error(), "failed to generate blueprint") {
			t.Errorf("Expected blueprint generation error, got: %v", err)
		}
	})

	t.Run("CommandInitialization", func(t *testing.T) {
		cmd := cliCmd.ShowKustomizationCmd

		if cmd.Use != "kustomization [component-name]" {
			t.Errorf("Expected Use to be 'kustomization [component-name]', got %q", cmd.Use)
		}
		if len(cmd.Aliases) != 1 || cmd.Aliases[0] != "kustomizations" {
			t.Errorf("Expected Aliases to be ['kustomizations'], got %v", cmd.Aliases)
		}
		if cmd.Short == "" {
			t.Error("Expected non-empty Short description")
		}
		if cmd.Long == "" {
			t.Error("Expected non-empty Long description")
		}

		jsonFlag := cmd.Flags().Lookup("json")
		if jsonFlag == nil {
			t.Error("Expected --json flag to be defined")
		}
		if jsonFlag.Usage == "" {
			t.Error("Expected non-empty flag usage")
		}
		if cmd.Flags().Lookup("raw") != nil {
			t.Error("Expected no --raw flag: a Kustomization's Path can never be deferred")
		}
	})
}

func TestShowArtifactsCmd(t *testing.T) {
	createTestCmd := func() *cobra.Command {
		*cliCmd.ShowArtifactsOutput = "yaml"
		*cliCmd.ShowArtifactsChartsTo = ""
		cmd := &cobra.Command{
			Use:          "artifacts",
			RunE:         cliCmd.ShowArtifactsCmd.RunE,
			SilenceUsage: true,
		}
		cliCmd.ShowArtifactsCmd.Flags().VisitAll(func(flag *pflag.Flag) {
			cmd.Flags().AddFlag(flag)
		})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		return cmd
	}

	captureStdout := func(t *testing.T) func() string {
		t.Helper()
		old := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w
		buf := new(bytes.Buffer)
		done := make(chan struct{})
		go func() {
			io.Copy(buf, r)
			close(done)
		}()
		t.Cleanup(func() { os.Stdout = old })
		return func() string {
			w.Close()
			<-done
			os.Stdout = old
			return buf.String()
		}
	}

	setupProject := func(t *testing.T) *project.Project {
		t.Helper()
		mocks := setupShowTest(t)
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Metadata: blueprintv1alpha1.Metadata{Name: "test-blueprint"},
				Sources:  []blueprintv1alpha1.Source{{Name: "core", Url: "oci://ghcr.io/windsorcli/core:v0.9.0"}},
			}
		}
		comp := composer.NewComposer(mocks.Runtime)
		comp.BlueprintHandler = mocks.BlueprintHandler
		return project.NewProject("", &project.Project{Runtime: mocks.Runtime, Composer: comp})
	}

	t.Run("SuccessWithYAMLOutput", func(t *testing.T) {
		// Given a blueprint with an oci:// source and no Kustomizations
		proj := setupProject(t)
		cmd := createTestCmd()
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		cmd.SetArgs([]string{})
		readStdout := captureStdout(t)

		// When the command runs
		err := cmd.Execute()
		output := readStdout()

		// Then the inventory lists the blueprint artifact
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if !strings.Contains(output, "kind: blueprint") || !strings.Contains(output, "reference: ghcr.io/windsorcli/core") {
			t.Errorf("expected the blueprint entry, got:\n%s", output)
		}
	})

	t.Run("SuccessWithListOutput", func(t *testing.T) {
		// Given a blueprint with an oci:// source
		proj := setupProject(t)
		cmd := createTestCmd()
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		cmd.SetArgs([]string{"-o", "list"})
		readStdout := captureStdout(t)

		// When the command runs with -o list
		err := cmd.Execute()
		output := readStdout()

		// Then each line holds an empty destination and the upstream
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if output != "\tghcr.io/windsorcli/core:v0.9.0\n" {
			t.Errorf("unexpected output %q", output)
		}
	})

	t.Run("SuccessWithFluxMirrorOutput", func(t *testing.T) {
		// Given a blueprint with no charts
		proj := setupProject(t)
		cmd := createTestCmd()
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		cmd.SetArgs([]string{"-o", "flux-mirror"})
		readStdout := captureStdout(t)

		// When the command runs with -o flux-mirror
		err := cmd.Execute()
		output := readStdout()

		// Then a Flux Mirror config is printed
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if !strings.Contains(output, "apiVersion: mirror.plugin.fluxcd.io/v1beta2") || !strings.Contains(output, "kind: Config") {
			t.Errorf("expected a Flux Mirror config, got:\n%s", output)
		}
	})

	t.Run("RejectsAnUnknownOutputFormat", func(t *testing.T) {
		// Given an unknown output format
		cmd := createTestCmd()
		cmd.SetContext(context.Background())
		cmd.SetArgs([]string{"-o", "json"})

		// When the command runs
		err := cmd.Execute()

		// Then an error names the format
		if err == nil || !strings.Contains(err.Error(), `invalid output format "json"`) {
			t.Fatalf("expected an output format error, got %v", err)
		}
	})
}

func TestSensitiveValuesInShowOutput(t *testing.T) {
	const secret = "SUPERSECRET"

	setup := func(t *testing.T) *ShowMocks {
		t.Helper()
		mocks := setupShowTest(t)
		handler := mocks.ConfigHandler.(*config.MockConfigHandler)
		handler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"registry": map[string]any{"password": secret}}, nil
		}
		handler.GetSensitivePathsFunc = func() []string { return []string{"registry.password"} }
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Kind:     "Blueprint",
				Metadata: blueprintv1alpha1.Metadata{Name: "test"},
				Kustomizations: []blueprintv1alpha1.Kustomization{{
					Name:    "app",
					Path:    "app",
					Patches: []blueprintv1alpha1.BlueprintPatch{{Patch: "url: https://user:" + secret + "@registry.test"}},
				}},
			}
		}
		mocks.BlueprintHandler.LoadBlueprintFunc = func(...string) error {
			return werror.Wrap(errors.New("cannot parse "+secret), "composing blueprint")
		}
		return mocks
	}

	for name, args := range map[string][]string{
		"HidesValuesInBlueprint":     {"show", "blueprint", "--json"},
		"HidesValuesInKustomization": {"show", "kustomization", "app"},
	} {
		t.Run(name, func(t *testing.T) {
			// Given a patch and a composition error that contain a sensitive value
			mocks := setup(t)
			comp := composer.NewComposer(mocks.Runtime)
			comp.BlueprintHandler = mocks.BlueprintHandler
			proj := project.NewProject("", &project.Project{Runtime: mocks.Runtime, Composer: comp})

			// When the command runs
			stdout, stderr, err := runWithStreams(t, proj, args)

			// Then both streams show the marker in place of the value
			if err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
			if strings.Contains(stdout+stderr, secret) {
				t.Errorf("sensitive value leaked:\n%s\n%s", stdout, stderr)
			}
			if !strings.Contains(stdout, "https://user:") || !strings.Contains(stderr, "cannot parse "+config.SensitiveRedactionMarker) {
				t.Errorf("expected the rest of the text to stay, got:\n%s\n%s", stdout, stderr)
			}
		})
	}
}

// =============================================================================
// Test Helpers
// =============================================================================

// runWithStreams runs the root command against proj and returns the process stdout, the process stderr, and the error.
func runWithStreams(t *testing.T, proj *project.Project, args []string) (string, string, error) {
	t.Helper()
	dir := t.TempDir()
	stdout, err := os.Create(filepath.Join(dir, "stdout"))
	if err != nil {
		t.Fatalf("Failed to create the stdout file: %v", err)
	}
	stderr, err := os.Create(filepath.Join(dir, "stderr"))
	if err != nil {
		t.Fatalf("Failed to create the stderr file: %v", err)
	}
	origStdout, origStderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = stdout, stderr

	root := cliCmd.RootCmd()
	root.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
	root.SetArgs(args)
	t.Cleanup(func() {
		root.SetContext(context.Background())
		root.SetArgs([]string{})
		*cliCmd.ShowBlueprintJSON = false
	})
	execErr := cliCmd.Execute()

	os.Stdout, os.Stderr = origStdout, origStderr
	stdout.Close()
	stderr.Close()
	outText, _ := os.ReadFile(stdout.Name())
	errText, _ := os.ReadFile(stderr.Name())
	return string(outText), string(errText), execErr
}
