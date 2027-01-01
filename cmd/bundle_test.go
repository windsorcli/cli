package cmd_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cliCmd "github.com/windsorcli/cli/cmd"

	"github.com/spf13/cobra"
	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Setup
// =============================================================================

type BundleMocks struct {
	ConfigHandler    config.ConfigHandler
	Shell            *shell.MockShell
	BlueprintHandler *blueprint.MockBlueprintHandler
	ArtifactBuilder  *artifact.MockArtifact
	Composer         *composer.Composer
	Runtime          *Mocks
	TmpDir           string
}

func setupBundleTest(t *testing.T, opts ...*SetupOptions) *BundleMocks {
	t.Helper()

	tmpDir := t.TempDir()
	originalDir, _ := os.Getwd()
	os.Chdir(tmpDir)
	t.Cleanup(func() {
		os.Chdir(originalDir)
	})

	contextsDir := filepath.Join(tmpDir, "contexts")
	templateDir := filepath.Join(contextsDir, "_template")
	os.MkdirAll(templateDir, 0755)

	baseMocks := setupMocks(t, opts...)

	mockShell := shell.NewMockShell()
	mockShell.GetProjectRootFunc = func() (string, error) {
		return tmpDir, nil
	}
	mockShell.CheckTrustedDirectoryFunc = func() error {
		return nil
	}

	mockConfigHandler := config.NewMockConfigHandler()
	mockConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
		return map[string]any{}, nil
	}
	mockConfigHandler.GetContextFunc = func() string {
		return "test-context"
	}

	baseMocks.Runtime.Shell = mockShell
	baseMocks.Runtime.ConfigHandler = mockConfigHandler
	baseMocks.Runtime.ProjectRoot = tmpDir

	mockBlueprintHandler := blueprint.NewMockBlueprintHandler()

	comp := composer.NewComposer(baseMocks.Runtime)
	comp.BlueprintHandler = mockBlueprintHandler

	return &BundleMocks{
		ConfigHandler:    mockConfigHandler,
		Shell:            mockShell,
		BlueprintHandler: mockBlueprintHandler,
		ArtifactBuilder:  artifact.NewMockArtifact(),
		Composer:         comp,
		Runtime:          baseMocks,
		TmpDir:           tmpDir,
	}
}

// =============================================================================
// Test Cases
// =============================================================================

func TestBundleCmdWithRuntime(t *testing.T) {
	suppressProcessStdout(t)
	suppressProcessStderr(t)

	t.Run("SuccessWithRuntime", func(t *testing.T) {
		// Given a properly configured bundle command
		mocks := setupBundleTest(t)

		// When executing the bundle command with tag
		cmd := &cobra.Command{
			Use:   "bundle",
			Short: "Bundle blueprints into a .tar.gz archive",
			RunE:  cliCmd.BundleCmd.RunE,
		}
		cmd.Flags().StringP("output", "o", ".", "Output path for bundle archive")
		cmd.Flags().StringP("tag", "t", "", "Tag in 'name:version' format")
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)

		ctx := context.Background()
		ctx = context.WithValue(ctx, cliCmd.RuntimeOverridesKey, mocks.Runtime.Runtime)
		ctx = context.WithValue(ctx, cliCmd.ComposerOverridesKey, mocks.Composer)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--tag", "test:v1.0.0"})
		err := cmd.Execute()

		// Then no error should occur
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("RuntimeSetupError", func(t *testing.T) {
		// Given a bundle command without runtime setup
		tmpDir := t.TempDir()
		originalDir, _ := os.Getwd()
		os.Chdir(tmpDir)
		t.Cleanup(func() {
			os.Chdir(originalDir)
		})

		// When executing the bundle command
		cmd := &cobra.Command{
			Use:   "bundle",
			Short: "Bundle blueprints into a .tar.gz archive",
			RunE:  cliCmd.BundleCmd.RunE,
		}
		cmd.Flags().StringP("output", "o", ".", "Output path for bundle archive")
		cmd.Flags().StringP("tag", "t", "", "Tag in 'name:version' format")
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)

		ctx := context.Background()
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--tag", "test:v1.0.0"})
		err := cmd.Execute()

		// Then no error should occur (runtime is resilient)
		if err != nil {
			t.Errorf("Expected success, got error: %v", err)
		}
	})

	t.Run("RuntimeExecutionError", func(t *testing.T) {
		// Given a bundle command with artifact write failure
		mocks := setupBundleTest(t)
		mockArtifactBuilder := artifact.NewMockArtifact()
		mockArtifactBuilder.WriteFunc = func(outputPath string, tag string) (string, error) {
			return "", fmt.Errorf("failed to write artifact")
		}
		mocks.Composer.ArtifactBuilder = mockArtifactBuilder

		// When executing the bundle command
		cmd := &cobra.Command{
			Use:   "bundle",
			Short: "Bundle blueprints into a .tar.gz archive",
			RunE:  cliCmd.BundleCmd.RunE,
		}
		cmd.Flags().StringP("output", "o", ".", "Output path for bundle archive")
		cmd.Flags().StringP("tag", "t", "", "Tag in 'name:version' format")
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)

		ctx := context.Background()
		ctx = context.WithValue(ctx, cliCmd.RuntimeOverridesKey, mocks.Runtime.Runtime)
		ctx = context.WithValue(ctx, cliCmd.ComposerOverridesKey, mocks.Composer)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--tag", "test:v1.0.0"})
		err := cmd.Execute()

		// Then an error should occur
		if err == nil {
			t.Error("Expected error, got nil")
			return
		}
		// And error should contain bundle failure message
		if !strings.Contains(err.Error(), "failed to bundle artifacts") {
			t.Errorf("Expected error to contain 'failed to bundle artifacts', got %v", err)
		}
	})
}

func TestBundleCmd_AirGap(t *testing.T) {
	// run executes the command with args in a project whose blueprint has sources, and returns both outputs.
	run := func(t *testing.T, sources []blueprintv1alpha1.Source, args ...string) (string, string, error) {
		t.Helper()
		mocks := setupShowTest(t)
		mocks.BlueprintHandler.GenerateFunc = func() *blueprintv1alpha1.Blueprint {
			return &blueprintv1alpha1.Blueprint{
				Metadata: blueprintv1alpha1.Metadata{Name: "test-blueprint"}, Sources: sources,
			}
		}
		comp := composer.NewComposer(mocks.Runtime, &composer.Composer{BlueprintHandler: mocks.BlueprintHandler})
		proj := project.NewProject("", &project.Project{Runtime: mocks.Runtime, Composer: comp})

		cmd := &cobra.Command{Use: "bundle", RunE: cliCmd.BundleCmd.RunE, SilenceUsage: true, SilenceErrors: true}
		cmd.Flags().StringP("output", "o", ".", "")
		cmd.Flags().StringP("tag", "t", "", "")
		cmd.Flags().BoolVar(cliCmd.BundleAirGap, "air-gap", false, "")
		cmd.Flags().StringVar(cliCmd.BundleArch, "arch", "", "")
		t.Cleanup(func() { *cliCmd.BundleAirGap, *cliCmd.BundleArch = false, "" })
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, proj))
		cmd.SetArgs(args)
		readOut, readErr := captureFile(t, &os.Stdout), captureFile(t, &os.Stderr)
		err := cmd.Execute()
		return readOut(), readErr(), err
	}

	t.Run("WritesABundleAndNamesThePartsThatAreMissing", func(t *testing.T) {
		// Given a new directory
		directory := filepath.Join(t.TempDir(), "prod")

		// When the bundle is written for one CPU type
		stdout, stderr, err := run(t, nil, "--air-gap", "--arch", "arm64", "-o", directory)

		// Then the output tells the CPU type, its reason, and the parts that the bundle does not have
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if want := "Building the bundle for arm64, because --arch selects it."; !strings.Contains(stderr, want) {
			t.Errorf("expected %q, got %q", want, stderr)
		}
		for _, want := range []string{"Terraform providers", "No command can install from it yet."} {
			if !strings.Contains(stdout, want) {
				t.Errorf("expected %q, got %q", want, stdout)
			}
		}
		if _, err := os.Stat(filepath.Join(directory, "bundle.cdx.json")); err != nil {
			t.Errorf("expected the contents file, got %v", err)
		}
	})

	t.Run("StopsOnEachNoteOfTheInventory", func(t *testing.T) {
		// Given a blueprint with two sources that the inventory cannot read
		directory := filepath.Join(t.TempDir(), "prod")
		sources := []blueprintv1alpha1.Source{
			{Name: "first", Url: "https://example.com/first.git"}, {Name: "second", Url: "https://example.com/second.git"},
		}

		// When the bundle is written
		_, _, err := run(t, sources, "--air-gap", "-o", directory)

		// Then the error names each source, and the directory is not there
		if err == nil || !strings.Contains(err.Error(), `"first"`) || !strings.Contains(err.Error(), `"second"`) {
			t.Errorf("expected an error that names both sources, got %v", err)
		}
		if _, err := os.Stat(directory); !os.IsNotExist(err) {
			t.Errorf("expected no directory, got %v", err)
		}
	})

	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"NoOutput":             {args: []string{"--air-gap"}, want: "needs a directory"},
		"ATag":                 {args: []string{"--air-gap", "-o", "out", "-t", "app:v1"}, want: "--tag has no effect"},
		"AnUnknownArch":        {args: []string{"--air-gap", "-o", "out", "--arch", "mips"}, want: `"mips" is not supported`},
		"AnArchWithNoAirGap":   {args: []string{"--arch", "amd64"}, want: "--arch has no effect"},
		"ADirectoryWithAFile":  {args: []string{"--air-gap", "-o", "used"}, want: "is not empty"},
		"ADirectoryWithBundle": {args: []string{"--air-gap", "-o", "bundled"}, want: "already holds a bundle"},
	} {
		t.Run("FailsWith"+name, func(t *testing.T) {
			// Given a directory with a file, and a directory with a bundle
			t.Chdir(t.TempDir())
			for _, file := range []string{"used/notes.txt", "bundled/bundle.cdx.json"} {
				if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte("{}"), 0644); err != nil {
					t.Fatal(err)
				}
			}

			// When the command runs
			_, _, err := run(t, nil, tc.args...)

			// Then the error tells the problem
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected an error with %q, got %v", tc.want, err)
			}
		})
	}
}

// captureFile replaces an output file of the process, such as os.Stdout. The function that it returns
// restores the file and returns the text.
func captureFile(t *testing.T, file **os.File) func() string {
	t.Helper()
	old := *file
	path := filepath.Join(t.TempDir(), "output")
	replacement, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	*file = replacement
	return func() string {
		*file = old
		replacement.Close()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
}
