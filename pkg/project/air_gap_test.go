package project_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/composer/inventory"
	"github.com/windsorcli/cli/pkg/project"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// =============================================================================
// Test Setup
// =============================================================================

// lineRecorder is a presenter that keeps each message with its level.
type lineRecorder struct {
	lines []string
}

// Emit keeps event when it is a message.
func (r *lineRecorder) Emit(_ context.Context, event presenter.Event) {
	if event.Kind != presenter.KindMessage {
		return
	}
	level := "info: "
	if event.Level >= slog.LevelWarn {
		level = "warn: "
	}
	r.lines = append(r.lines, level+event.Message)
}

// setupAirGapProject returns a project, its mocks, and a context with a recorder of the messages.
func setupAirGapProject(t *testing.T) (*project.Project, *ProjectTestMocks, *lineRecorder, context.Context) {
	t.Helper()
	mocks := setupProjectMocks(t)
	proj := project.NewProject("test-context", &project.Project{Runtime: mocks.Runtime, Composer: mocks.Composer})
	recorder := &lineRecorder{}
	return proj, mocks, recorder, presenter.NewContext(context.Background(), recorder)
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestProject_PrepareAirGapBundle(t *testing.T) {
	t.Run("SelectsTheRegistriesAndTheCPUTypeBeforeItComposes", func(t *testing.T) {
		// Given a composition that records the state at its start
		proj, mocks, recorder, ctx := setupAirGapProject(t)
		original, lines := false, 0
		mocks.Composer.BlueprintHandler.(*blueprint.MockBlueprintHandler).LoadBlueprintFunc = func(...string) error {
			original = mocks.Composer.ArtifactBuilder.(*artifact.ArtifactBuilder).UsesOriginalRegistries()
			lines = len(recorder.lines)
			return nil
		}

		// When a bundle is prepared and saved
		directory := filepath.Join(t.TempDir(), "prod")
		build, err := proj.PrepareAirGapBundle(ctx, directory, "arm64")
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		_, err = build.Save(ctx)

		// Then composition used the original registries, and the CPU type was reported before it
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
		if !original {
			t.Error("expected the original registries before composition")
		}
		want := "info: Building the bundle for arm64, because --arch selects it."
		if lines != 1 || recorder.lines[0] != want {
			t.Errorf("expected %q before composition, got %d of %q", want, lines, recorder.lines)
		}
		if _, err := os.Stat(filepath.Join(directory, "bundle.cdx.json")); err != nil {
			t.Errorf("expected the contents file, got %v", err)
		}
	})

	for name, tc := range map[string]struct {
		architecture string
		file         string
		want         string
	}{
		"AnUnknownCPUType":   {architecture: "mips", want: `"mips" is not supported`},
		"ADirectoryWithFile": {file: "notes.txt", want: "is not empty"},
	} {
		t.Run("DoesNotComposeWith"+name, func(t *testing.T) {
			// Given a composition that must not run
			proj, mocks, _, ctx := setupAirGapProject(t)
			mocks.Composer.BlueprintHandler.(*blueprint.MockBlueprintHandler).LoadBlueprintFunc = func(...string) error {
				t.Error("expected no composition")
				return nil
			}
			directory := t.TempDir()
			if tc.file != "" {
				if err := os.WriteFile(filepath.Join(directory, tc.file), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			// When a bundle is prepared
			_, err := proj.PrepareAirGapBundle(ctx, directory, tc.architecture)

			// Then the error tells the problem
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestAirGapBuild_Save(t *testing.T) {
	t.Run("StopsWhenAnArtifactCanBeMissing", func(t *testing.T) {
		// Given a blueprint with a source that the inventory cannot read
		proj, mocks, _, ctx := setupAirGapProject(t)
		mocks.Composer.BlueprintHandler.(*blueprint.MockBlueprintHandler).GenerateFunc = func() *v1alpha1.Blueprint {
			return &v1alpha1.Blueprint{Sources: []v1alpha1.Source{{Name: "first", Url: "https://example.com/first.git"}}}
		}
		directory := filepath.Join(t.TempDir(), "prod")
		build, err := proj.PrepareAirGapBundle(ctx, directory, "")
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}

		// When the bundle is saved
		_, err = build.Save(ctx)

		// Then the error names the source, and there is no directory
		if err == nil || !strings.Contains(err.Error(), `"first"`) {
			t.Errorf("expected an error that names the source, got %v", err)
		}
		if _, err := os.Stat(directory); !os.IsNotExist(err) {
			t.Errorf("expected no directory, got %v", err)
		}
	})
}

func TestProject_ListArtifacts(t *testing.T) {
	t.Run("HidesSensitiveValuesInACompositionError", func(t *testing.T) {
		// Given a sensitive value, and a composition error that holds it
		proj, mocks, _, _ := setupAirGapProject(t)
		handler := proj.Runtime.ConfigHandler.(*config.MockConfigHandler)
		handler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{"registry": map[string]any{"password": "SUPERSECRET"}}, nil
		}
		handler.GetSensitivePathsFunc = func() []string { return []string{"registry.password"} }
		mocks.Composer.BlueprintHandler.(*blueprint.MockBlueprintHandler).LoadBlueprintFunc = func(...string) error {
			return errors.New("cannot parse SUPERSECRET")
		}

		// When the artifacts are listed
		_, err := proj.ListArtifacts(inventory.Options{})

		// Then the error has no secret
		if err == nil || !strings.Contains(err.Error(), "cannot parse") || strings.Contains(err.Error(), "SUPERSECRET") {
			t.Errorf("expected an error with no secret, got %v", err)
		}
	})

	t.Run("FailsWithNoBlueprint", func(t *testing.T) {
		// Given a composition that gives no blueprint
		proj, mocks, _, _ := setupAirGapProject(t)
		mocks.Composer.BlueprintHandler.(*blueprint.MockBlueprintHandler).GenerateFunc = func() *v1alpha1.Blueprint { return nil }

		// When the artifacts are listed, Then the call fails
		if _, err := proj.ListArtifacts(inventory.Options{}); err == nil {
			t.Error("expected an error")
		}
	})
}
