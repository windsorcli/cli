package cmd_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cliCmd "github.com/windsorcli/cli/cmd"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/spf13/cobra"
	"github.com/windsorcli/cli/pkg/composer"
	"github.com/windsorcli/cli/pkg/composer/airgap"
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
	suppressProcessStdout(t)
	suppressProcessStderr(t)
	run := func(t *testing.T, args ...string) error {
		t.Helper()
		mocks := setupBundleTest(t)
		cmd := &cobra.Command{Use: "bundle", RunE: cliCmd.BundleCmd.RunE, SilenceUsage: true}
		cmd.Flags().StringP("output", "o", ".", "")
		cmd.Flags().StringP("tag", "t", "", "")
		cmd.Flags().Bool("air-gap", false, "")
		cmd.Flags().Bool("archive", false, "")
		cmd.Flags().String("split", "", "")
		cmd.Flags().String("bin", "", "")
		cmd.Flags().String("arch", "", "")
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		ctx := context.WithValue(context.Background(), cliCmd.RuntimeOverridesKey, mocks.Runtime.Runtime)
		ctx = context.WithValue(ctx, cliCmd.ComposerOverridesKey, mocks.Composer)
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		return cmd.Execute()
	}

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"ArchiveNeedsAirGap", []string{"--archive"}, "--archive needs --air-gap"},
		{"SplitNeedsAirGap", []string{"--split", "1GB"}, "--split needs --air-gap"},
		{"BinNeedsAirGap", []string{"--bin", "bin"}, "--bin needs --air-gap"},
		{"ArchNeedsAirGap", []string{"--arch", "arm64"}, "--arch needs --air-gap"},
		{"ArchNeedsAKnownName", []string{"--air-gap", "--arch", "x86"}, "the architecture x86 is not supported"},
		{"TagDoesNotWork", []string{"--air-gap", "--tag", "app:v1.0.0"}, "--tag does not work with --air-gap"},
		{"SplitNeedsArchive", []string{"--air-gap", "--split", "1GB"}, "--split needs --archive"},
		{"SplitNeedsASize", []string{"--air-gap", "--archive", "--split", "lots"}, "lots"},
		{"DevelopmentBuildNeedsBin", []string{"--air-gap", "-o", "site"}, "development build"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Given a project with a context

			// When the command runs with the flags
			err := run(t, tc.args...)

			// Then the error names the cause
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected an error with %q, got %v", tc.want, err)
			}
		})
	}
}

func TestBundleCopyCmd(t *testing.T) {
	suppressProcessStdout(t)
	suppressProcessStderr(t)
	run := func(t *testing.T, args ...string) error {
		t.Helper()
		mocks := setupBundleTest(t)
		mocks.Shell.CheckTrustedDirectoryFunc = func() error { return errors.New("untrusted directory") }
		cmd := &cobra.Command{Use: "copy", RunE: cliCmd.BundleCopyCmd.RunE, Args: cliCmd.BundleCopyCmd.Args,
			SilenceUsage: true, SilenceErrors: true}
		cmd.Flags().String("to", "", "")
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		project := &project.Project{Runtime: mocks.Runtime.Runtime, Composer: mocks.Composer}
		cmd.SetContext(context.WithValue(context.Background(), cliCmd.ProjectOverridesKey, project))
		cmd.SetArgs(args)
		return cmd.Execute()
	}

	t.Run("CopiesToOneRegistryWithNoProject", func(t *testing.T) {
		// Given a bundle with one image, an empty registry, and a directory that is not trusted
		server := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
		t.Cleanup(server.Close)
		directory, digest := writeImageBundle(t)

		// When the command runs with --to
		err := run(t, directory, "--to", server.URL)

		// Then the registry has the image with its digest
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		ref, err := name.ParseReference(strings.TrimPrefix(server.URL, "http://") + "/library/nginx:1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		got, err := remote.Head(ref)
		if err != nil || got.Digest.String() != digest {
			t.Errorf("expected the digest %s, got %v %v", digest, got, err)
		}
	})

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"RefusesADirectoryThatIsNotABundle", []string{".", "--to", "registry.example.com"}, "bundle.json"},
		{"RefusesAValueThatIsNotARegistry", []string{".", "--to", "harbor"}, "is not a registry"},
		{"NeedsAProjectWithoutTo", []string{"."}, "trusted directory"},
		{"NeedsADirectory", nil, "accepts 1 arg"},
		{"RefusesTwoDirectories", []string{"one", "two"}, "accepts 1 arg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Given a directory with no bundle that is not trusted

			// When the command runs with the arguments
			err := run(t, tc.args...)

			// Then the error names the cause
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected an error with %q, got %v", tc.want, err)
			}
		})
	}
}

// writeImageBundle writes a bundle with one image and returns its directory and the image digest.
func writeImageBundle(t *testing.T) (string, string) {
	t.Helper()
	img, err := random.Image(128, 1)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	blobs := filepath.Join(directory, "oci", "blobs", "sha256")
	if err := os.MkdirAll(blobs, 0755); err != nil {
		t.Fatal(err)
	}
	write := func(data []byte, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(blobs, fmt.Sprintf("%x", sha256.Sum256(data)))
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(img.RawManifest())
	write(img.RawConfigFile())
	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	reader, err := layers[0].Compressed()
	if err != nil {
		t.Fatal(err)
	}
	write(io.ReadAll(reader))
	digest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"version":%q,"artifacts":[{"kind":"image",`+
		`"reference":"docker.io/library/nginx","version":"1.0.0","digest":%q}]}`, airgap.ManifestVersion, digest)
	if err := os.WriteFile(filepath.Join(directory, airgap.ManifestName), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	return directory, digest.String()
}
