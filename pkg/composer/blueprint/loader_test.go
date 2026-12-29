package blueprint_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/presenter"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/artifact"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Setup
// =============================================================================

type LoaderTestMocks struct {
	Shell           *shell.MockShell
	ConfigHandler   *config.MockConfigHandler
	ArtifactBuilder *artifact.MockArtifact
	Runtime         *runtime.Runtime
	Shims           *blueprint.Shims
	TmpDir          string
}

func setupLoaderMocks(t *testing.T) *LoaderTestMocks {
	t.Helper()

	tmpDir := t.TempDir()
	os.Setenv("WINDSOR_PROJECT_ROOT", tmpDir)

	mockShell := shell.NewMockShell()
	mockShell.GetProjectRootFunc = func() (string, error) {
		return tmpDir, nil
	}

	mockConfigHandler := config.NewMockConfigHandler()
	mockConfigHandler.GetConfigRootFunc = func() (string, error) {
		return tmpDir, nil
	}
	mockConfigHandler.LoadSchemaFromBytesFunc = func(data []byte) error {
		return nil
	}

	mockArtifact := artifact.NewMockArtifact()

	rt := &runtime.Runtime{
		Shims:         runtime.NewShims(),
		ProjectRoot:   tmpDir,
		ConfigRoot:    tmpDir,
		TemplateRoot:  filepath.Join(tmpDir, "_template"),
		ConfigHandler: mockConfigHandler,
		Shell:         mockShell,
	}

	mocks := &LoaderTestMocks{
		Shell:           mockShell,
		ConfigHandler:   mockConfigHandler,
		ArtifactBuilder: mockArtifact,
		Runtime:         rt,
		Shims:           blueprint.NewShims(),
		TmpDir:          tmpDir,
	}

	t.Cleanup(func() {
		os.Unsetenv("WINDSOR_PROJECT_ROOT")
	})

	return mocks
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestNewBlueprintLoader(t *testing.T) {
	t.Run("CreatesLoaderWithDefaults", func(t *testing.T) {
		// Given a runtime and artifact builder
		mocks := setupLoaderMocks(t)

		// When creating a new loader
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// Then loader should be created with defaults
		if loader == nil {
			t.Fatal("Expected loader to be created")
		}
		if loader.Shims() == nil {
			t.Error("Expected shims to be initialized")
		}
		if loader.GetTemplateData() == nil {
			t.Error("Expected templateData map to be initialized")
		}
	})

	t.Run("CreatesLoaderWithArtifactBuilder", func(t *testing.T) {
		// Given a runtime and artifact builder
		mocks := setupLoaderMocks(t)

		// When creating a new loader
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// Then loader should be created
		if loader == nil {
			t.Fatal("Expected loader to be created")
		}
	})

	t.Run("CreatesLoaderWithDefaultShims", func(t *testing.T) {
		// Given a loader
		mocks := setupLoaderMocks(t)

		// When creating a loader
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		_ = loader.Load("test", "")

		// Then loader should have default shims
		if loader.Shims() == nil {
			t.Error("Expected default shims to be set")
		}
	})
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestLoader_GetBlueprint(t *testing.T) {
	t.Run("ReturnsNilWhenNotLoaded", func(t *testing.T) {
		// Given a loader that has not loaded
		mocks := setupLoaderMocks(t)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		_ = loader.Load("test", "")

		// When getting blueprint
		bp := loader.GetBlueprint()

		// Then should return nil
		if bp != nil {
			t.Error("Expected nil blueprint before load")
		}
	})

	t.Run("ReturnsBlueprintAfterSet", func(t *testing.T) {
		// Given a loader with blueprint set
		mocks := setupLoaderMocks(t)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		_ = loader.Load("test", "")
		expected := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "test"},
		}
		loader.SetBlueprint(expected)

		// When getting blueprint
		bp := loader.GetBlueprint()

		// Then should return the blueprint
		if bp != expected {
			t.Error("Expected set blueprint to be returned")
		}
	})
}

func TestLoader_GetBlueprintPath(t *testing.T) {
	t.Run("SkipsUserBlueprintWhenConfigRootIsTemplateRoot", func(t *testing.T) {
		mocks := setupLoaderMocks(t)
		mocks.Runtime.ConfigRoot = mocks.Runtime.TemplateRoot
		if err := os.MkdirAll(mocks.Runtime.TemplateRoot, 0755); err != nil {
			t.Fatalf("Failed to create template root: %v", err)
		}
		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: core
exports:
  - gateway_effective
`
		os.WriteFile(filepath.Join(mocks.Runtime.TemplateRoot, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		if err := loader.Load("user", ""); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if loader.GetBlueprint() != nil {
			t.Error("Expected no user blueprint when the config root is the template root")
		}
	})

	t.Run("ReturnsAbsolutePathForUserBlueprintWhenLoaded", func(t *testing.T) {
		mocks := setupLoaderMocks(t)
		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: user-blueprint
`
		blueprintPath := filepath.Join(mocks.TmpDir, "blueprint.yaml")
		os.WriteFile(blueprintPath, []byte(blueprintYaml), 0644)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		err := loader.Load("user", "")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		path := loader.GetBlueprintPath()
		if path == "" {
			t.Error("Expected non-empty absolute path for user blueprint")
		}
		absExpected, _ := filepath.Abs(blueprintPath)
		if path != absExpected {
			t.Errorf("Expected GetBlueprintPath %q, got %q", absExpected, path)
		}
	})

	t.Run("ReturnsEmptyForTemplateLoader", func(t *testing.T) {
		mocks := setupLoaderMocks(t)
		templateDir := mocks.Runtime.TemplateRoot
		os.MkdirAll(templateDir, 0755)
		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		err := loader.Load("primary", "")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		path := loader.GetBlueprintPath()
		if path != "" {
			t.Errorf("Expected empty path for template loader, got %q", path)
		}
	})
}

func TestLoader_GetFacets(t *testing.T) {
	t.Run("ReturnsEmptyWhenNotLoaded", func(t *testing.T) {
		// Given a loader that has not loaded
		mocks := setupLoaderMocks(t)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		_ = loader.Load("test", "")

		// When getting facets
		facets := loader.GetFacets()

		// Then should return nil
		if facets != nil {
			t.Error("Expected nil facets before load")
		}
	})

	t.Run("ReturnsFacetsAfterSet", func(t *testing.T) {
		// Given a loader with facets set
		mocks := setupLoaderMocks(t)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		_ = loader.Load("test", "")
		expected := []blueprintv1alpha1.Facet{
			{Metadata: blueprintv1alpha1.Metadata{Name: "facet1"}},
		}
		loader.SetFacets(expected)

		// When getting facets
		facets := loader.GetFacets()

		// Then should return the facets
		if len(facets) != 1 {
			t.Errorf("Expected 1 facet, got %d", len(facets))
		}
	})
}

func TestLoader_GetTemplateData(t *testing.T) {
	t.Run("ReturnsEmptyMapByDefault", func(t *testing.T) {
		// Given a new loader
		mocks := setupLoaderMocks(t)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		_ = loader.Load("test", "")

		// When getting template data
		data := loader.GetTemplateData()

		// Then should return empty map
		if data == nil {
			t.Error("Expected non-nil template data map")
		}
		if len(data) != 0 {
			t.Errorf("Expected empty map, got %d entries", len(data))
		}
	})

	t.Run("ReturnsTemplateDataAfterSet", func(t *testing.T) {
		// Given a loader with template data set
		mocks := setupLoaderMocks(t)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		_ = loader.Load("test", "")
		loader.GetTemplateData()["test.yaml"] = []byte("content")

		// When getting template data
		data := loader.GetTemplateData()

		// Then should return the data
		if len(data) != 1 {
			t.Errorf("Expected 1 entry, got %d", len(data))
		}
	})
}

func TestLoader_GetSourceName(t *testing.T) {
	t.Run("ReturnsSourceName", func(t *testing.T) {
		// Given a loader with source name
		mocks := setupLoaderMocks(t)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		_ = loader.Load("my-source", "")

		// When getting source name
		name := loader.GetSourceName()

		// Then should return the name
		if name != "my-source" {
			t.Errorf("Expected 'my-source', got '%s'", name)
		}
	})
}

func TestLoader_Load(t *testing.T) {
	t.Run("LoadsFromLocalTemplateDirectory", func(t *testing.T) {
		// Given a loader for primary with local template
		mocks := setupLoaderMocks(t)

		templateDir := mocks.Runtime.TemplateRoot
		os.MkdirAll(templateDir, 0755)
		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test-blueprint
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then blueprint should be loaded
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if loader.GetBlueprint() == nil {
			t.Fatal("Expected blueprint to be loaded")
		}
		if loader.GetBlueprint().Metadata.Name != "test-blueprint" {
			t.Errorf("Expected name='test-blueprint', got '%s'", loader.GetBlueprint().Metadata.Name)
		}
	})

	t.Run("LoadsFacetsFromLocalTemplate", func(t *testing.T) {
		// Given a loader with facets directory
		mocks := setupLoaderMocks(t)

		templateDir := mocks.Runtime.TemplateRoot
		facetsDir := filepath.Join(templateDir, "facets")
		os.MkdirAll(facetsDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		facetYaml := `kind: Facet
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: vpc-facet
terraform:
  - path: vpc
`
		os.WriteFile(filepath.Join(facetsDir, "vpc.yaml"), []byte(facetYaml), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then facets should be loaded
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(loader.GetFacets()) != 1 {
			t.Fatalf("Expected 1 facet, got %d", len(loader.GetFacets()))
		}
		if loader.GetFacets()[0].Metadata.Name != "vpc-facet" {
			t.Errorf("Expected facet name='vpc-facet', got '%s'", loader.GetFacets()[0].Metadata.Name)
		}
	})

	t.Run("IgnoresTheSignerListOfTheTemplate", func(t *testing.T) {
		// Given a template with a signer list, and a source artifact with the same content
		mocks := setupLoaderMocks(t)
		cacheDir := t.TempDir()
		mocks.ArtifactBuilder.PullFunc = func([]string) (map[string]string, error) {
			return map[string]string{"ghcr.io/test/repo:v1.0.0": cacheDir}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(string) (string, string, string, error) {
			return "ghcr.io", "test/repo", "v1.0.0", nil
		}
		for _, dir := range []string{mocks.Runtime.TemplateRoot, filepath.Join(cacheDir, "_template")} {
			for name, content := range map[string]string{
				"blueprint.yaml": "kind: Blueprint\napiVersion: blueprints.windsorcli.dev/v1alpha1\nmetadata:\n  name: test\n",
				"signers.yaml":   "signers:\n  - prefix: ghcr.io/example/\n    signed: false\n",
			} {
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
		}

		for name, url := range map[string]string{"primary": "", "core": "oci://ghcr.io/test/repo:v1.0.0"} {
			// When loading each
			loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
			err := loader.Load(name, url)

			// Then the blueprint has only the content of blueprint.yaml
			if err != nil {
				t.Fatalf("Expected no error for %s, got %v", name, err)
			}
			if got := loader.GetBlueprint(); got == nil || got.Metadata.Name != "test" {
				t.Errorf("Expected the blueprint of %s, got %+v", name, got)
			}
			if got := loader.GetFacets(); len(got) != 0 {
				t.Errorf("Expected no facets for %s, got %d", name, len(got))
			}
		}
	})

	t.Run("SetsOrdinalFromFacetPathWhenNotInYAML", func(t *testing.T) {
		mocks := setupLoaderMocks(t)
		templateDir := mocks.Runtime.TemplateRoot
		facetsDir := filepath.Join(templateDir, "facets")
		os.MkdirAll(facetsDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		facetYaml := `kind: Facet
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: config-facet
terraform: []
`
		os.WriteFile(filepath.Join(facetsDir, "config-cluster.yaml"), []byte(facetYaml), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		err := loader.Load("primary", "")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(loader.GetFacets()) != 1 {
			t.Fatalf("Expected 1 facet, got %d", len(loader.GetFacets()))
		}
		if loader.GetFacets()[0].Ordinal == nil {
			t.Fatal("Expected Ordinal to be set from path")
		}
		if *loader.GetFacets()[0].Ordinal != 100 {
			t.Errorf("Expected ordinal 100 for config-* file, got %d", *loader.GetFacets()[0].Ordinal)
		}
	})

	t.Run("SetsRootToTemplateRoot", func(t *testing.T) {
		// Given a facet file in the facets folder of the template root
		mocks := setupLoaderMocks(t)
		templateDir := mocks.Runtime.TemplateRoot
		facetsDir := filepath.Join(templateDir, "facets")
		os.MkdirAll(facetsDir, 0755)
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte("kind: Blueprint\napiVersion: blueprints.windsorcli.dev/v1alpha1\nmetadata:\n  name: test\n"), 0644)
		os.WriteFile(filepath.Join(facetsDir, "app.yaml"), []byte("kind: Facet\napiVersion: blueprints.windsorcli.dev/v1alpha1\nmetadata:\n  name: app\n"), 0644)

		// When the loader loads the template
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		if err := loader.Load("primary", ""); err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the facet Root is the template root
		if len(loader.GetFacets()) != 1 {
			t.Fatalf("Expected 1 facet, got %d", len(loader.GetFacets()))
		}
		if got := loader.GetFacets()[0].Root; got != templateDir {
			t.Errorf("Expected Root %q, got %q", templateDir, got)
		}
	})

	t.Run("LeavesOrdinalUnchangedWhenSetInYAML", func(t *testing.T) {
		mocks := setupLoaderMocks(t)
		templateDir := mocks.Runtime.TemplateRoot
		facetsDir := filepath.Join(templateDir, "facets")
		os.MkdirAll(facetsDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		facetYaml := `kind: Facet
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: custom-facet
ordinal: 99
terraform: []
`
		os.WriteFile(filepath.Join(facetsDir, "addons-foo.yaml"), []byte(facetYaml), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		err := loader.Load("primary", "")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(loader.GetFacets()) != 1 {
			t.Fatalf("Expected 1 facet, got %d", len(loader.GetFacets()))
		}
		if loader.GetFacets()[0].Ordinal == nil {
			t.Fatal("Expected Ordinal to be set")
		}
		if *loader.GetFacets()[0].Ordinal != 99 {
			t.Errorf("Expected ordinal 99 from YAML, got %d", *loader.GetFacets()[0].Ordinal)
		}
	})

	t.Run("LoadsFeaturesFromLocalTemplateForBackwardsCompatibility", func(t *testing.T) {
		// Given a loader with features directory (backwards compatibility)
		mocks := setupLoaderMocks(t)

		templateDir := mocks.Runtime.TemplateRoot
		featuresDir := filepath.Join(templateDir, "features")
		os.MkdirAll(featuresDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		featureYaml := `kind: Feature
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: aws-feature
terraform:
  - path: vpc
`
		os.WriteFile(filepath.Join(featuresDir, "aws.yaml"), []byte(featureYaml), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then features should be loaded and converted to facets
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(loader.GetFacets()) != 1 {
			t.Fatalf("Expected 1 facet, got %d", len(loader.GetFacets()))
		}
		if loader.GetFacets()[0].Metadata.Name != "aws-feature" {
			t.Errorf("Expected facet name='aws-feature', got '%s'", loader.GetFacets()[0].Metadata.Name)
		}
		if loader.GetFacets()[0].Kind != "Facet" {
			t.Errorf("Expected kind to be normalized to 'Facet', got '%s'", loader.GetFacets()[0].Kind)
		}
	})

	t.Run("LoadsBothFacetsAndFeatures", func(t *testing.T) {
		// Given a loader with both facets and features directories
		mocks := setupLoaderMocks(t)

		templateDir := mocks.Runtime.TemplateRoot
		facetsDir := filepath.Join(templateDir, "facets")
		featuresDir := filepath.Join(templateDir, "features")
		os.MkdirAll(facetsDir, 0755)
		os.MkdirAll(featuresDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		facetYaml := `kind: Facet
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: new-facet
terraform:
  - path: network
`
		os.WriteFile(filepath.Join(facetsDir, "network.yaml"), []byte(facetYaml), 0644)

		featureYaml := `kind: Feature
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: legacy-feature
terraform:
  - path: legacy
`
		os.WriteFile(filepath.Join(featuresDir, "legacy.yaml"), []byte(featureYaml), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then both should be loaded
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(loader.GetFacets()) != 2 {
			t.Fatalf("Expected 2 facets, got %d", len(loader.GetFacets()))
		}

		facetNames := make(map[string]bool)
		for _, facet := range loader.GetFacets() {
			facetNames[facet.Metadata.Name] = true
			if facet.Kind != "Facet" {
				t.Errorf("Expected all kinds to be 'Facet', got '%s' for %s", facet.Kind, facet.Metadata.Name)
			}
		}

		if !facetNames["new-facet"] {
			t.Error("Expected 'new-facet' to be loaded")
		}
		if !facetNames["legacy-feature"] {
			t.Error("Expected 'legacy-feature' to be loaded")
		}
	})

	t.Run("LoadsUserBlueprintFromConfigRoot", func(t *testing.T) {
		// Given a user loader with blueprint in config root
		mocks := setupLoaderMocks(t)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: user-blueprint
terraform:
  - path: vpc
`
		os.WriteFile(filepath.Join(mocks.TmpDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("user", "")

		// Then user blueprint should be loaded
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if loader.GetBlueprint() == nil {
			t.Fatal("Expected blueprint to be loaded")
		}
		if loader.GetBlueprint().Metadata.Name != "user-blueprint" {
			t.Errorf("Expected name='user-blueprint', got '%s'", loader.GetBlueprint().Metadata.Name)
		}
	})

	t.Run("WarnsForFlatTopLevelConfigMaps", func(t *testing.T) {
		// Given a user blueprint with one flat entry and one data entry
		mocks := setupLoaderMocks(t)
		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: user-blueprint
configMaps:
  legacy:
    DOMAIN: example.com
  current:
    data:
      DOMAIN: example.com
`
		os.WriteFile(filepath.Join(mocks.TmpDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		var buf bytes.Buffer
		previous := presenter.Default()
		presenter.SetDefault(presenter.NewJSON(&buf))
		t.Cleanup(func() { presenter.SetDefault(previous) })
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("user", "")

		// Then both entries load, and the warning names only the flat entry
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		cms := loader.GetBlueprint().ConfigMaps
		if cms["legacy"]["DOMAIN"] != "example.com" || cms["current"]["DOMAIN"] != "example.com" {
			t.Errorf("Expected both entries to load, got %v", cms)
		}
		out := buf.String()
		if !strings.Contains(out, "deprecated") || !strings.Contains(out, "legacy") {
			t.Errorf("Expected a deprecation warning naming legacy, got %q", out)
		}
		if strings.Contains(out, "current") {
			t.Errorf("Expected no warning for the data entry, got %q", out)
		}
	})

	t.Run("RefusesFileSourcesOnBlueprintFluxSystem", func(t *testing.T) {
		cases := map[string]string{
			"Files": "        files:\n          - automations/*.py\n",
			"Input": "        input: ${values}\n",
		}
		for name, field := range cases {
			t.Run(name, func(t *testing.T) {
				// Given a user blueprint whose flux system ConfigMap sets a file source field
				mocks := setupLoaderMocks(t)
				blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: user-blueprint
flux:
  - name: automations
    configMaps:
      plain:
        data:
          MODE: "on"
      scripts:
` + field
				os.WriteFile(filepath.Join(mocks.TmpDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
				loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

				// When loading
				err := loader.Load("user", "")

				// Then the error names the ConfigMap and the flux system
				if err == nil || !strings.Contains(err.Error(), `configMap "scripts" in flux system "automations"`) {
					t.Errorf("Expected a file source error, got %v", err)
				}
			})
		}
	})

	t.Run("LoadsDataOnlyConfigMapsOnBlueprintFluxSystem", func(t *testing.T) {
		// Given a user blueprint whose flux system ConfigMap has only data keys
		mocks := setupLoaderMocks(t)
		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: user-blueprint
flux:
  - name: automations
    configMaps:
      plain:
        data:
          MODE: "on"
`
		os.WriteFile(filepath.Join(mocks.TmpDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("user", "")

		// Then the blueprint loads
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})

	t.Run("NoWarningForDataFormConfigMaps", func(t *testing.T) {
		// Given a user blueprint whose entries all use data
		mocks := setupLoaderMocks(t)
		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: user-blueprint
configMaps:
  current:
    data:
      DOMAIN: example.com
`
		os.WriteFile(filepath.Join(mocks.TmpDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		var buf bytes.Buffer
		previous := presenter.Default()
		presenter.SetDefault(presenter.NewJSON(&buf))
		t.Cleanup(func() { presenter.SetDefault(previous) })
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("user", "")

		// Then no warning is shown
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if strings.Contains(buf.String(), "deprecated") {
			t.Errorf("Expected no deprecation warning, got %q", buf.String())
		}
	})

	t.Run("RejectsFilesInTopLevelConfigMap", func(t *testing.T) {
		// Given a user blueprint whose top-level entry sets files
		mocks := setupLoaderMocks(t)
		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: user-blueprint
configMaps:
  scripts:
    files: [automations/*.py]
`
		os.WriteFile(filepath.Join(mocks.TmpDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("user", "")

		// Then the error names the refused key
		if err == nil || !strings.Contains(err.Error(), "cannot have files") {
			t.Errorf("Expected a 'cannot have files' error, got %v", err)
		}
	})

	t.Run("ReturnsNilForUserWhenNoBlueprintExists", func(t *testing.T) {
		// Given a user loader with no blueprint file
		mocks := setupLoaderMocks(t)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("user", "")

		// Then should succeed with nil blueprint
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if loader.GetBlueprint() != nil {
			t.Error("Expected nil blueprint when file doesn't exist")
		}
	})

	t.Run("PreservesRefWhenOCIURLHasPortInAuthority", func(t *testing.T) {
		mocks := setupLoaderMocks(t)
		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
sources:
  - name: registry
    url: oci://localhost:5000/repo
    ref:
      tag: v1.0.0
`
		os.WriteFile(filepath.Join(mocks.TmpDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		err := loader.Load("user", "")
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		bp := loader.GetBlueprint()
		if bp == nil || len(bp.Sources) != 1 {
			t.Fatalf("Expected one source, got blueprint=%v", bp)
		}
		if bp.Sources[0].Ref.Tag != "v1.0.0" {
			t.Errorf("Expected Ref.Tag preserved (port in URL is not a tag), got %q", bp.Sources[0].Ref.Tag)
		}
	})

	t.Run("CollectsTemplateData", func(t *testing.T) {
		// Given a loader with template files
		mocks := setupLoaderMocks(t)

		templateDir := mocks.Runtime.TemplateRoot
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		os.WriteFile(filepath.Join(templateDir, "schema.yaml"), []byte("type: object"), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then template data should be collected
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(loader.GetTemplateData()) < 1 {
			t.Errorf("Expected template data to be collected, got %d entries", len(loader.GetTemplateData()))
		}
	})

	t.Run("ReturnsErrorForInvalidBlueprintYaml", func(t *testing.T) {
		// Given a loader with invalid blueprint yaml
		mocks := setupLoaderMocks(t)

		templateDir := mocks.Runtime.TemplateRoot
		os.MkdirAll(templateDir, 0755)
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte("invalid: [yaml"), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then should return error
		if err == nil {
			t.Error("Expected error for invalid YAML")
		}
	})

	t.Run("ReturnsErrorForInvalidFacetYaml", func(t *testing.T) {
		// Given a loader with invalid feature yaml
		mocks := setupLoaderMocks(t)

		templateDir := mocks.Runtime.TemplateRoot
		facetsDir := filepath.Join(templateDir, "facets")
		os.MkdirAll(facetsDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		os.WriteFile(filepath.Join(facetsDir, "bad.yaml"), []byte("invalid: [yaml"), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then should return error
		if err == nil {
			t.Error("Expected error for invalid feature YAML")
		}
	})

	t.Run("LoadsFromOCIArtifact", func(t *testing.T) {
		// Given a loader with OCI source URL
		mocks := setupLoaderMocks(t)

		cacheDir := filepath.Join(mocks.TmpDir, "cache")
		templateDir := filepath.Join(cacheDir, "_template")
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: oci-blueprint
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return map[string]string{
				"example.com/blueprint:v1.0.0": cacheDir,
			}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "example.com", "blueprint", "v1.0.0", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("external", "oci://example.com/blueprint:v1.0.0")

		// Then OCI blueprint should be loaded
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if loader.GetBlueprint() == nil {
			t.Fatal("Expected blueprint to be loaded from OCI")
		}
		if loader.GetBlueprint().Metadata.Name != "oci-blueprint" {
			t.Errorf("Expected name='oci-blueprint', got '%s'", loader.GetBlueprint().Metadata.Name)
		}
	})

	t.Run("RefusesIncompatibleCliVersionFromOCIArtifact", func(t *testing.T) {
		// Given an OCI artifact whose root metadata.yaml declares a cliVersion
		// constraint the running CLI does not satisfy
		mocks := setupLoaderMocks(t)

		setTestCliVersion(t, "0.8.1")

		cacheDir := filepath.Join(mocks.TmpDir, "cache")
		templateDir := filepath.Join(cacheDir, "_template")
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: oci-blueprint
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		os.WriteFile(filepath.Join(cacheDir, "metadata.yaml"), []byte("name: windsorcli/core\ncliVersion: \">=0.9.0\"\n"), 0644)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return map[string]string{
				"ghcr.io/windsorcli/core:v0.9.2": cacheDir,
			}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.9.2", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("core", "oci://ghcr.io/windsorcli/core:v0.9.2")

		// Then it fails with a named, actionable error before any other loading work
		var we *werror.WindsorError
		if !errors.As(err, &we) || !strings.Contains(we.Remediation, "Upgrade windsor") {
			t.Fatalf("Expected a WindsorError with an upgrade hint for an incompatible cliVersion constraint, got: %v", err)
		}
		if !strings.Contains(err.Error(), "core:v0.9.2") {
			t.Errorf("Expected error to name the source and tag, got: %v", err)
		}
		if !strings.Contains(err.Error(), "0.8.1") || !strings.Contains(err.Error(), ">=0.9.0") {
			t.Errorf("Expected error to name the running CLI version and the declared constraint, got: %v", err)
		}
	})

	t.Run("KeepsSecretNameOfOwnSourceFromOCIArtifact", func(t *testing.T) {
		// Given an OCI blueprint that names a pull secret on its own source
		mocks := setupLoaderMocks(t)

		cacheDir := filepath.Join(mocks.TmpDir, "cache")
		templateDir := filepath.Join(cacheDir, "_template")
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: copia
sources:
  - name: copia
    secretName: mirror-login-secret
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return map[string]string{
				"pkg.example.com/copia/blueprint:v1.0.0": cacheDir,
			}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "pkg.example.com", "copia/blueprint", "v1.0.0", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading it under the name of its own source
		if err := loader.Load("copia", "oci://pkg.example.com/copia/blueprint:v1.0.0"); err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then the injected source has the artifact URL and keeps the pull secret
		bp := loader.GetBlueprint()
		if bp == nil || len(bp.Sources) != 1 {
			t.Fatalf("Expected one source, got: %+v", bp)
		}
		if bp.Sources[0].SecretName != "mirror-login-secret" {
			t.Errorf("Expected secretName mirror-login-secret, got %q", bp.Sources[0].SecretName)
		}
		if bp.Sources[0].Url == "" {
			t.Errorf("Expected the injected source to have the artifact URL")
		}
	})

	t.Run("AllowsCompatibleCliVersionFromOCIArtifact", func(t *testing.T) {
		// Given an OCI artifact whose declared cliVersion the running CLI satisfies
		mocks := setupLoaderMocks(t)

		setTestCliVersion(t, "0.9.2")

		cacheDir := filepath.Join(mocks.TmpDir, "cache")
		templateDir := filepath.Join(cacheDir, "_template")
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: oci-blueprint
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		os.WriteFile(filepath.Join(cacheDir, "metadata.yaml"), []byte("name: windsorcli/core\ncliVersion: \">=0.9.0\"\n"), 0644)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return map[string]string{
				"ghcr.io/windsorcli/core:v0.9.2": cacheDir,
			}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.9.2", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("core", "oci://ghcr.io/windsorcli/core:v0.9.2")

		// Then it succeeds
		if err != nil {
			t.Fatalf("Expected no error for a satisfied cliVersion constraint, got %v", err)
		}
	})

	t.Run("AllowsMissingCliVersionFieldFromOCIArtifact", func(t *testing.T) {
		// Given an OCI artifact whose metadata.yaml declares no cliVersion at all
		mocks := setupLoaderMocks(t)

		cacheDir := filepath.Join(mocks.TmpDir, "cache")
		templateDir := filepath.Join(cacheDir, "_template")
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: oci-blueprint
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		os.WriteFile(filepath.Join(cacheDir, "metadata.yaml"), []byte("name: windsorcli/core\n"), 0644)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return map[string]string{
				"ghcr.io/windsorcli/core:v0.9.2": cacheDir,
			}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.9.2", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading — undeclared means unconstrained, not a failure
		err := loader.Load("core", "oci://ghcr.io/windsorcli/core:v0.9.2")

		// Then it succeeds
		if err != nil {
			t.Fatalf("Expected no error when cliVersion is undeclared, got %v", err)
		}
	})

	t.Run("ReturnsErrorWhenMetadataUnreadable", func(t *testing.T) {
		// Given a metadata.yaml path that exists but cannot be read as a file — a directory in its
		// place is a portable stand-in for a permissions/I-O failure across platforms
		mocks := setupLoaderMocks(t)

		cacheDir := filepath.Join(mocks.TmpDir, "cache")
		templateDir := filepath.Join(cacheDir, "_template")
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: oci-blueprint
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		os.MkdirAll(filepath.Join(cacheDir, "metadata.yaml"), 0755)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return map[string]string{
				"ghcr.io/windsorcli/core:v0.9.2": cacheDir,
			}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.9.2", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("core", "oci://ghcr.io/windsorcli/core:v0.9.2")

		// Then the read failure propagates instead of silently skipping the compatibility gate
		if err == nil {
			t.Fatal("Expected an error when metadata.yaml cannot be read")
		}
		if !strings.Contains(err.Error(), "failed to read") {
			t.Errorf("Expected a read-failure error, got: %v", err)
		}
	})

	t.Run("ReturnsErrorWhenMetadataUnparsable", func(t *testing.T) {
		// Given metadata.yaml exists and is readable but is not valid YAML
		mocks := setupLoaderMocks(t)

		cacheDir := filepath.Join(mocks.TmpDir, "cache")
		templateDir := filepath.Join(cacheDir, "_template")
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: oci-blueprint
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		os.WriteFile(filepath.Join(cacheDir, "metadata.yaml"), []byte("not: [valid: yaml"), 0644)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return map[string]string{
				"ghcr.io/windsorcli/core:v0.9.2": cacheDir,
			}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "ghcr.io", "windsorcli/core", "v0.9.2", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("core", "oci://ghcr.io/windsorcli/core:v0.9.2")

		// Then the parse failure propagates instead of silently skipping the compatibility gate
		if err == nil {
			t.Fatal("Expected an error when metadata.yaml is not valid YAML")
		}
		if !strings.Contains(err.Error(), "failed to parse") {
			t.Errorf("Expected a parse-failure error, got: %v", err)
		}
	})

	t.Run("ReturnsErrorWhenOCIPullFails", func(t *testing.T) {
		// Given a loader where OCI pull fails
		mocks := setupLoaderMocks(t)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return nil, os.ErrNotExist
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("external", "oci://example.com/blueprint:v1.0.0")

		// Then should return error
		if err == nil {
			t.Error("Expected error when OCI pull fails")
		}
	})

	t.Run("LoadsSchemaIntoConfigHandler", func(t *testing.T) {
		// Given a loader with schema.yaml
		mocks := setupLoaderMocks(t)

		templateDir := mocks.Runtime.TemplateRoot
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		schemaYaml := `$schema: https://json-schema.org/draft/2020-12/schema
type: object
properties:
  cluster:
    type: object
`
		os.WriteFile(filepath.Join(templateDir, "schema.yaml"), []byte(schemaYaml), 0644)

		schemaLoaded := false
		mocks.ConfigHandler.LoadSchemaFromBytesFunc = func(data []byte) error {
			schemaLoaded = true
			return nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then schema should be loaded into ConfigHandler
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if !schemaLoaded {
			t.Error("Expected schema to be loaded into ConfigHandler")
		}
	})

	t.Run("SkipsSchemaLoadingWhenNoSchemaFile", func(t *testing.T) {
		// Given a loader without schema.yaml
		mocks := setupLoaderMocks(t)

		templateDir := mocks.Runtime.TemplateRoot
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		schemaLoaded := false
		mocks.ConfigHandler.LoadSchemaFromBytesFunc = func(data []byte) error {
			schemaLoaded = true
			return nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then schema should NOT be loaded
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if schemaLoaded {
			t.Error("Expected schema NOT to be loaded when no schema.yaml exists")
		}
	})

	t.Run("ReturnsErrorWhenSchemaLoadFails", func(t *testing.T) {
		// Given a loader where schema loading fails
		mocks := setupLoaderMocks(t)

		templateDir := mocks.Runtime.TemplateRoot
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		os.WriteFile(filepath.Join(templateDir, "schema.yaml"), []byte("schema: test"), 0644)

		mocks.ConfigHandler.LoadSchemaFromBytesFunc = func(data []byte) error {
			return errors.New("schema load failed")
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then should return error
		if err == nil {
			t.Error("Expected error when schema load fails")
		}
	})

	t.Run("ReturnsErrorWhenUserBlueprintReadFails", func(t *testing.T) {
		// Given a loader where blueprint file exists but can't be read
		mocks := setupLoaderMocks(t)
		configRoot := mocks.Runtime.ConfigRoot

		os.MkdirAll(configRoot, 0755)
		blueprintPath := filepath.Join(configRoot, "blueprint.yaml")
		os.WriteFile(blueprintPath, []byte("invalid yaml: ["), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("user", "")

		// Then should return error
		if err == nil {
			t.Error("Expected error when blueprint YAML is invalid")
		}
	})

	t.Run("SkipsSchemaLoadingWhenConfigHandlerNil", func(t *testing.T) {
		// Given a loader with nil ConfigHandler
		mocks := setupLoaderMocks(t)
		mocks.Runtime.ConfigHandler = nil

		templateDir := mocks.Runtime.TemplateRoot
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: test
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		os.WriteFile(filepath.Join(templateDir, "schema.yaml"), []byte("schema: test"), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then should not error (schema loading is skipped when ConfigHandler is nil)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
	})

	t.Run("LoadsOCIWithTemplateDirectory", func(t *testing.T) {
		// Given an OCI artifact with _template directory
		mocks := setupLoaderMocks(t)

		cacheDir := t.TempDir()
		templateDir := filepath.Join(cacheDir, "_template")
		os.MkdirAll(templateDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: oci-blueprint
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return map[string]string{"ghcr.io/test/blueprint:v1.0.0": cacheDir}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "ghcr.io", "test/blueprint", "v1.0.0", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("source", "oci://ghcr.io/test/blueprint:v1.0.0")

		// Then should load successfully
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if loader.GetBlueprint() == nil {
			t.Error("Expected blueprint to be loaded")
		}
		if loader.GetBlueprint().Metadata.Name != "oci-blueprint" {
			t.Errorf("Expected name='oci-blueprint', got '%s'", loader.GetBlueprint().Metadata.Name)
		}
	})

	t.Run("LoadsOCIWithoutTemplateDirectory", func(t *testing.T) {
		// Given an OCI artifact without _template directory (flat structure)
		mocks := setupLoaderMocks(t)

		cacheDir := t.TempDir()
		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: flat-oci
`
		os.WriteFile(filepath.Join(cacheDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return map[string]string{"ghcr.io/test/flat:v1.0.0": cacheDir}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "ghcr.io", "test/flat", "v1.0.0", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("source", "oci://ghcr.io/test/flat:v1.0.0")

		// Then should load from flat structure
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if loader.GetBlueprint() == nil {
			t.Error("Expected blueprint to be loaded")
		}
	})

	t.Run("ReturnsErrorWhenOCIParseFails", func(t *testing.T) {
		// Given an invalid OCI URL
		mocks := setupLoaderMocks(t)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("source", "invalid-url")

		// Then should return error
		if err == nil {
			t.Error("Expected error for invalid OCI URL")
		}
	})

	t.Run("LoadsOCIWithSchemaAndFacets", func(t *testing.T) {
		// Given an OCI artifact with schema and facets
		mocks := setupLoaderMocks(t)

		cacheDir := t.TempDir()
		templateDir := filepath.Join(cacheDir, "_template")
		facetsDir := filepath.Join(templateDir, "facets")
		os.MkdirAll(facetsDir, 0755)

		blueprintYaml := `kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: oci-with-features
`
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(blueprintYaml), 0644)
		os.WriteFile(filepath.Join(templateDir, "schema.yaml"), []byte("$schema: test"), 0644)

		facetYaml := `kind: Facet
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  name: base
`
		os.WriteFile(filepath.Join(facetsDir, "base.yaml"), []byte(facetYaml), 0644)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return map[string]string{"ghcr.io/test/full:v1.0.0": cacheDir}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "ghcr.io", "test/full", "v1.0.0", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("source", "oci://ghcr.io/test/full:v1.0.0")

		// Then should load schema and facets
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(loader.GetFacets()) != 1 {
			t.Errorf("Expected 1 facet, got %d", len(loader.GetFacets()))
		}
	})

	t.Run("ReturnsErrorWhenOCIPullFails", func(t *testing.T) {
		// Given an OCI URL with failing pull
		mocks := setupLoaderMocks(t)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return nil, errors.New("network error")
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "ghcr.io", "test/repo", "v1.0.0", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("source", "oci://ghcr.io/test/repo:v1.0.0")

		// Then should return error
		if err == nil {
			t.Error("Expected error for failed OCI pull")
		}
	})

	t.Run("ReturnsErrorWhenCacheKeyMissing", func(t *testing.T) {
		// Given an OCI artifact where cache key doesn't match
		mocks := setupLoaderMocks(t)

		mocks.ArtifactBuilder.PullFunc = func(refs []string) (map[string]string, error) {
			return map[string]string{"wrong/key:v1.0.0": "/tmp/cache"}, nil
		}
		mocks.ArtifactBuilder.ParseOCIRefFunc = func(ref string) (string, string, string, error) {
			return "ghcr.io", "test/repo", "v1.0.0", nil
		}

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("source", "oci://ghcr.io/test/repo:v1.0.0")

		// Then should return error
		if err == nil {
			t.Error("Expected error for missing cache key")
		}
	})

	t.Run("ReturnsErrorWhenLoadingOCISourceWithoutArtifactBuilder", func(t *testing.T) {
		// Given a loader without artifact builder
		mocks := setupLoaderMocks(t)
		loader := blueprint.NewBlueprintLoader(mocks.Runtime, nil)

		// When loading an OCI source
		err := loader.Load("source", "oci://ghcr.io/test/repo:v1.0.0")

		// Then should return error
		if err == nil {
			t.Error("Expected error when loading OCI source without artifact builder")
		}
		if !strings.Contains(err.Error(), "artifact builder is required") {
			t.Errorf("Expected error about artifact builder, got: %v", err)
		}
	})

	t.Run("ReturnsErrorWhenBlueprintReadFails", func(t *testing.T) {
		// Given a local template with unreadable blueprint.yaml
		mocks := setupLoaderMocks(t)
		mocks.Runtime.TemplateRoot = filepath.Join(mocks.TmpDir, "_template")
		templateDir := mocks.Runtime.TemplateRoot
		os.MkdirAll(templateDir, 0755)
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(`kind: Blueprint`), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		_ = loader.Load("primary", "")
		loader.Shims().ReadFile = func(path string) ([]byte, error) {
			return nil, errors.New("permission denied")
		}

		// When loading
		err := loader.Load("primary", "")

		// Then should return error
		if err == nil {
			t.Error("Expected error when blueprint read fails")
		}
	})

	t.Run("ReturnsErrorWhenBlueprintParseFails", func(t *testing.T) {
		// Given a local template with malformed blueprint.yaml
		mocks := setupLoaderMocks(t)
		mocks.Runtime.TemplateRoot = filepath.Join(mocks.TmpDir, "_template")
		templateDir := mocks.Runtime.TemplateRoot
		os.MkdirAll(templateDir, 0755)
		os.WriteFile(filepath.Join(templateDir, "blueprint.yaml"), []byte(`{{{invalid yaml`), 0644)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)

		// When loading
		err := loader.Load("primary", "")

		// Then should return error
		if err == nil {
			t.Error("Expected error when blueprint parse fails")
		}
	})

	t.Run("ReturnsErrorWhenTemplateDataCollectionFails", func(t *testing.T) {
		// Given a template directory with read permission issues
		mocks := setupLoaderMocks(t)
		mocks.Runtime.TemplateRoot = filepath.Join(mocks.TmpDir, "_template")
		templateDir := mocks.Runtime.TemplateRoot
		os.MkdirAll(templateDir, 0755)

		loader := blueprint.NewBlueprintLoader(mocks.Runtime, mocks.ArtifactBuilder)
		_ = loader.Load("primary", "")
		loader.Shims().Walk = func(root string, fn filepath.WalkFunc) error {
			return errors.New("walk failed")
		}

		// When loading
		err := loader.Load("primary", "")

		// Then should return error
		if err == nil {
			t.Error("Expected error when template data collection fails")
		}
	})
}
