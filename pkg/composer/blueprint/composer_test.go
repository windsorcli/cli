package blueprint_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
	"github.com/windsorcli/cli/pkg/runtime"
	"github.com/windsorcli/cli/pkg/runtime/config"
	"github.com/windsorcli/cli/pkg/runtime/evaluator"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Setup
// =============================================================================

type ComposerTestMocks struct {
	Shell         *shell.MockShell
	ConfigHandler *config.MockConfigHandler
	Runtime       *runtime.Runtime
}

func setupComposerMocks(t *testing.T) *ComposerTestMocks {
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

	rt := &runtime.Runtime{
		Shims:         runtime.NewShims(),
		ProjectRoot:   tmpDir,
		ConfigRoot:    tmpDir,
		ConfigHandler: mockConfigHandler,
		Shell:         mockShell,
	}

	mocks := &ComposerTestMocks{
		Shell:         mockShell,
		ConfigHandler: mockConfigHandler,
		Runtime:       rt,
	}

	t.Cleanup(func() {
		os.Unsetenv("WINDSOR_PROJECT_ROOT")
	})

	return mocks
}

func createMockBlueprintLoader(sourceName string, blueprint *blueprintv1alpha1.Blueprint) blueprint.BlueprintLoader {
	return &mockBlueprintLoaderForComposer{
		sourceName: sourceName,
		blueprint:  blueprint,
	}
}

type mockBlueprintLoaderForComposer struct {
	sourceName string
	blueprint  *blueprintv1alpha1.Blueprint
}

func (m *mockBlueprintLoaderForComposer) Load(sourceName, sourceURL string) error {
	return nil
}

func (m *mockBlueprintLoaderForComposer) GetBlueprint() *blueprintv1alpha1.Blueprint {
	return m.blueprint
}

func (m *mockBlueprintLoaderForComposer) GetFacets() []blueprintv1alpha1.Facet {
	return nil
}

func (m *mockBlueprintLoaderForComposer) GetTemplateData() map[string][]byte {
	return nil
}

func (m *mockBlueprintLoaderForComposer) GetSourceName() string {
	return m.sourceName
}

// =============================================================================
// Test Constructor
// =============================================================================

func TestNewBlueprintComposer(t *testing.T) {
	t.Run("CreatesComposerWithDefaults", func(t *testing.T) {
		// Given a runtime
		mocks := setupComposerMocks(t)

		// When creating a new composer
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		// Then composer should be created with shims
		if composer == nil {
			t.Fatal("Expected composer to be created")
		}
		if composer.Shims() == nil {
			t.Error("Expected shims to be initialized")
		}
	})
}

// =============================================================================
// Test Public Methods
// =============================================================================

func TestComposer_Compose(t *testing.T) {
	t.Run("ReturnsEmptyBlueprintWhenNoBlueprintLoaders", func(t *testing.T) {
		// Given a composer with no loaders
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		// When composing
		result, err := composer.Compose(nil, nil, "", nil)

		// Then should return empty blueprint
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if result == nil {
			t.Fatal("Expected non-nil blueprint")
		}
	})

	t.Run("EvaluatesEnabledAndDestroyExpressionsOutsideFacets", func(t *testing.T) {
		// Given a source and a context blueprint that set expressions on their entries
		mocks := setupComposerMocks(t)
		mocks.Runtime.Evaluator = evaluator.NewExpressionEvaluator(mocks.ConfigHandler, mocks.Runtime.ProjectRoot, mocks.Runtime.ProjectRoot)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		off := func() *blueprintv1alpha1.BoolExpression {
			return &blueprintv1alpha1.BoolExpression{Expr: "${wanted}", IsExpr: true}
		}
		trueVal := true
		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc", Enabled: off()},
				{Path: "cluster"},
			},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "app", Destroy: off()}},
			FluxSystems: []blueprintv1alpha1.FluxSystem{{
				Name:      "dns",
				Enabled:   off(),
				Destroy:   off(),
				Install:   &blueprintv1alpha1.Kustomization{Enabled: off(), Destroy: off()},
				Resources: []blueprintv1alpha1.FluxVariant{{Kustomization: blueprintv1alpha1.Kustomization{Enabled: off(), Destroy: off()}}},
			}},
		}
		userBp := &blueprintv1alpha1.Blueprint{
			Sources: []blueprintv1alpha1.Source{
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal}},
			},
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{{Path: "cluster", Destroy: off()}},
			Kustomizations:      []blueprintv1alpha1.Kustomization{{Name: "app", Enabled: off()}},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", map[string]any{"wanted": false})

		// Then every expression is a literal false
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		got := map[string]*blueprintv1alpha1.BoolExpression{}
		for _, c := range result.TerraformComponents {
			got[c.Path+" enabled"] = c.Enabled
			got[c.Path+" destroy"] = c.Destroy
		}
		got["app enabled"] = result.Kustomizations[0].Enabled
		got["app destroy"] = result.Kustomizations[0].Destroy
		sys := result.FluxSystems[0]
		got["dns enabled"], got["dns destroy"] = sys.Enabled, sys.Destroy
		got["install enabled"], got["install destroy"] = sys.Install.Enabled, sys.Install.Destroy
		got["resources enabled"], got["resources destroy"] = sys.Resources[0].Enabled, sys.Resources[0].Destroy
		for _, key := range []string{
			"vpc enabled", "cluster destroy", "app enabled", "app destroy", "dns enabled", "dns destroy",
			"install enabled", "install destroy", "resources enabled", "resources destroy",
		} {
			if value := got[key].ToBool(); value == nil || *value {
				t.Errorf("Expected %s to be false, got %v", key, got[key])
			}
		}
	})

	t.Run("ReturnsErrorWhenContextBlueprintEnabledIsNotBoolean", func(t *testing.T) {
		// Given a context blueprint with an enabled expression that resolves to a number
		mocks := setupComposerMocks(t)
		mocks.Runtime.Evaluator = evaluator.NewExpressionEvaluator(mocks.ConfigHandler, mocks.Runtime.ProjectRoot, mocks.Runtime.ProjectRoot)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		userBp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "app", Enabled: &blueprintv1alpha1.BoolExpression{Expr: "${1 + 1}", IsExpr: true}},
			},
		}

		// When composing
		_, err := composer.Compose([]blueprint.BlueprintLoader{createMockBlueprintLoader("user", userBp)}, nil, "", nil)

		// Then the error names the field
		if err == nil || !strings.Contains(err.Error(), "error evaluating enabled for kustomization 'app'") {
			t.Errorf("Expected enabled evaluation error, got %v", err)
		}
	})

	t.Run("MergesTemplateSourceWhenUserBlueprintReferencesIt", func(t *testing.T) {
		// Given template and user loaders, with user referencing template
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		templateBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "primary"},
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc"},
			},
		}
		trueVal := true
		userBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "user"},
			Sources: []blueprintv1alpha1.Source{
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then should merge template
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) != 1 {
			t.Errorf("Expected 1 terraform component, got %d", len(result.TerraformComponents))
		}
	})

	t.Run("KeepsDeclaredComponentOrderWhenContextOverridesKustomization", func(t *testing.T) {
		// Given a facet-composed kustomization and a context override of it
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		trueVal := true
		templateBp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "jellyfin-install", Components: []string{"jellyfin", "gpu/intel"}},
			},
		}
		userBp := &blueprintv1alpha1.Blueprint{
			Sources: []blueprintv1alpha1.Source{
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "jellyfin-install", Components: []string{"gpu/intel", "extra", ""}},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then the declared order stays and the new component comes last
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.Kustomizations) != 1 {
			t.Fatalf("Expected 1 kustomization, got %d", len(result.Kustomizations))
		}
		want := []string{"jellyfin", "gpu/intel", "extra"}
		if !slices.Equal(result.Kustomizations[0].Components, want) {
			t.Errorf("Expected components %v, got %v", want, result.Kustomizations[0].Components)
		}
	})

	t.Run("KeepsDeclaredComponentOrderWhenContextOverridesFluxTiers", func(t *testing.T) {
		// Given a flux system with an install tier and a resources variant, and a context override of both
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		templateBp := &blueprintv1alpha1.Blueprint{
			FluxSystems: []blueprintv1alpha1.FluxSystem{{
				Name:    "jellyfin",
				Install: &blueprintv1alpha1.Kustomization{Components: []string{"jellyfin", "gpu/intel"}},
				Resources: []blueprintv1alpha1.FluxVariant{
					{Kustomization: blueprintv1alpha1.Kustomization{Name: "routes", Components: []string{"gateway", "auth"}}},
				},
			}},
		}
		userBp := &blueprintv1alpha1.Blueprint{
			FluxSystems: []blueprintv1alpha1.FluxSystem{{
				Name:    "jellyfin",
				Install: &blueprintv1alpha1.Kustomization{Components: []string{"gpu/intel", "extra", ""}},
				Resources: []blueprintv1alpha1.FluxVariant{
					{Kustomization: blueprintv1alpha1.Kustomization{Name: "routes", Components: []string{"auth"}}},
				},
			}},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then each tier keeps the composed order, and the new component comes last
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.FluxSystems) != 1 || result.FluxSystems[0].Install == nil || len(result.FluxSystems[0].Resources) != 1 {
			t.Fatalf("Expected 1 flux system with both tiers, got %+v", result.FluxSystems)
		}
		wantInstall := []string{"jellyfin", "gpu/intel", "extra"}
		if !slices.Equal(result.FluxSystems[0].Install.Components, wantInstall) {
			t.Errorf("Expected install components %v, got %v", wantInstall, result.FluxSystems[0].Install.Components)
		}
		wantRoutes := []string{"gateway", "auth"}
		if !slices.Equal(result.FluxSystems[0].Resources[0].Components, wantRoutes) {
			t.Errorf("Expected resources components %v, got %v", wantRoutes, result.FluxSystems[0].Resources[0].Components)
		}
	})

	t.Run("KeepsDeclaredComponentOrderWhenSourcesMergeOneKustomization", func(t *testing.T) {
		// Given two sources that build one kustomization, whose component names sort in reverse
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		baseBp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "csi", Components: []string{"zfs", "shared"}}},
		}
		patchBp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "csi", Components: []string{"shared", "aio"}}},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("first", baseBp),
			createMockBlueprintLoader("second", patchBp),
		}

		// When composing with no context override
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then the merge keeps the source order, and a duplicate keeps its first position
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		want := []string{"zfs", "shared", "aio"}
		if len(result.Kustomizations) != 1 || !slices.Equal(result.Kustomizations[0].Components, want) {
			t.Errorf("Expected components %v, got %+v", want, result.Kustomizations)
		}
	})

	t.Run("MergesSourcesInOrderFromUserBlueprint", func(t *testing.T) {
		// Given multiple sources and user blueprint specifying order
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		trueVal := true
		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc", Source: "external"},
			},
		}
		externalBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc", Inputs: map[string]any{"region": "us-east-1"}},
				{Path: "rds"},
			},
		}
		userBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "user"},
			Sources: []blueprintv1alpha1.Source{
				{Name: "external", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("external", externalBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then source components should be merged
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) < 1 {
			t.Fatal("Expected at least 1 terraform component")
		}
	})

	t.Run("MergesSourcesWithInstallTrue", func(t *testing.T) {
		// Given a user blueprint with sources that have install:true
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		trueVal := true
		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc"},
			},
		}
		coreSourceBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "cluster/eks"},
				{Path: "database/rds"},
			},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "observability"},
			},
		}
		userBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "user"},
			Sources: []blueprintv1alpha1.Source{
				{
					Name:    "core",
					Url:     "oci://example.com/core:latest",
					Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false},
				},
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("core", coreSourceBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then core source components should be merged into result
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) != 3 {
			t.Errorf("Expected 3 terraform components (vpc + eks + rds), got %d", len(result.TerraformComponents))
		}
		if len(result.Kustomizations) != 1 {
			t.Errorf("Expected 1 kustomization, got %d", len(result.Kustomizations))
		}
		componentPaths := make(map[string]bool)
		for _, comp := range result.TerraformComponents {
			componentPaths[comp.Path] = true
		}
		if !componentPaths["vpc"] {
			t.Error("Expected 'vpc' component from template")
		}
		if !componentPaths["cluster/eks"] {
			t.Error("Expected 'cluster/eks' component from source")
		}
		if !componentPaths["database/rds"] {
			t.Error("Expected 'database/rds' component from source")
		}
	})

	t.Run("ReferencingBlueprintComponentsComposeAfterSourceComponents", func(t *testing.T) {
		// Given a core source contributing two addon kustomizations and a referencing (user)
		// blueprint contributing its own addon, with components stamped by source as the real
		// composition flow stamps them (named source -> its name; primary/user -> "").
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		trueVal := true

		coreBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "core"},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "addon-object-store", Path: "addons/object-store", Source: "core"},
				{Name: "addon-private-ca", Path: "addons/private-ca", Source: "core"},
			},
		}
		userBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "user"},
			Sources: []blueprintv1alpha1.Source{
				{Name: "core", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "addon-omni", Path: "addons/omni"},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("core", coreBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the referencing blueprint's addon-omni composes after both of core's addons,
		// rather than sorting alphabetically into the middle of them.
		order := make([]string, 0, len(result.Kustomizations))
		for _, k := range result.Kustomizations {
			order = append(order, k.Name)
		}
		idx := func(name string) int {
			for i, n := range order {
				if n == name {
					return i
				}
			}
			return -1
		}
		if idx("addon-omni") < idx("addon-object-store") || idx("addon-omni") < idx("addon-private-ca") {
			t.Errorf("expected addon-omni (referencing blueprint) after core's addons, got order %v", order)
		}
	})

	t.Run("SourceDepthReorderPreservesCrossSourceDependency", func(t *testing.T) {
		// Given a referencing blueprint whose kustomization depends on a source kustomization, the
		// depth reorder must keep the dependency (source, shallower) ahead of its dependent.
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		trueVal := true

		coreBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "core"},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "addon-base", Path: "addons/base", Source: "core"},
			},
		}
		userBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "user"},
			Sources: []blueprintv1alpha1.Source{
				{Name: "core", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "addon-extension", Path: "addons/extension", DependsOn: []string{"addon-base"}},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("core", coreBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}

		// Then the dependency (addon-base) still precedes its dependent (addon-extension)
		order := make([]string, 0, len(result.Kustomizations))
		for _, k := range result.Kustomizations {
			order = append(order, k.Name)
		}
		baseIdx, extIdx := -1, -1
		for i, n := range order {
			if n == "addon-base" {
				baseIdx = i
			}
			if n == "addon-extension" {
				extIdx = i
			}
		}
		if baseIdx < 0 || extIdx < 0 || baseIdx > extIdx {
			t.Errorf("expected addon-base before addon-extension, got order %v", order)
		}
	})

	t.Run("SourceDepthReorderIsDeterministicWithCyclicSources", func(t *testing.T) {
		// Given two sources that reference each other, depth resolution must terminate and settle on
		// the same answer regardless of which node the walk reaches first. Cycles are rejected upstream
		// by loader ordering; this guards the depth walk itself against an order-dependent result.
		mocks := setupComposerMocks(t)
		trueVal := true
		install := func(name string) blueprintv1alpha1.Source {
			return blueprintv1alpha1.Source{Name: name, Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}}
		}

		compose := func() []string {
			composer := blueprint.NewBlueprintComposer(mocks.Runtime)
			aBp := &blueprintv1alpha1.Blueprint{
				Metadata:       blueprintv1alpha1.Metadata{Name: "a"},
				Sources:        []blueprintv1alpha1.Source{install("b")},
				Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "addon-a", Path: "addons/a", Source: "a"}},
			}
			bBp := &blueprintv1alpha1.Blueprint{
				Metadata:       blueprintv1alpha1.Metadata{Name: "b"},
				Sources:        []blueprintv1alpha1.Source{install("a")},
				Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "addon-b", Path: "addons/b", Source: "b"}},
			}
			userBp := &blueprintv1alpha1.Blueprint{
				Metadata:       blueprintv1alpha1.Metadata{Name: "user"},
				Sources:        []blueprintv1alpha1.Source{install("a"), install("b")},
				Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "addon-user", Path: "addons/user"}},
			}
			loaders := []blueprint.BlueprintLoader{
				createMockBlueprintLoader("a", aBp),
				createMockBlueprintLoader("b", bBp),
				createMockBlueprintLoader("user", userBp),
			}
			result, err := composer.Compose(loaders, nil, "", nil)
			if err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}
			names := make([]string, 0, len(result.Kustomizations))
			for _, k := range result.Kustomizations {
				names = append(names, k.Name)
			}
			return names
		}

		// When composing the same cyclic graph twice
		first, second := compose(), compose()

		// Then the ordering settles identically, and the referencing blueprint still composes last
		if !slices.Equal(first, second) {
			t.Errorf("expected deterministic order across runs, got %v then %v", first, second)
		}
		if len(first) == 0 || first[len(first)-1] != "addon-user" {
			t.Errorf("expected addon-user (referencing blueprint) last, got %v", first)
		}
	})

	t.Run("DoesNotMergeSourcesWithInstallFalse", func(t *testing.T) {
		// Given a user blueprint with a source that has install:false
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		falseVal := false
		trueVal := true
		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc"},
			},
		}
		referenceSourceBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "cluster/eks"},
			},
		}
		userBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "user"},
			Sources: []blueprintv1alpha1.Source{
				{
					Name:    "reference",
					Url:     "oci://example.com/reference:latest",
					Install: &blueprintv1alpha1.BoolExpression{Value: &falseVal, IsExpr: false},
				},
				{
					Name:    "template",
					Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false},
				},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("reference", referenceSourceBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then reference source components should NOT be merged
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) != 1 {
			t.Errorf("Expected 1 terraform component (only vpc), got %d", len(result.TerraformComponents))
		}
		if len(result.TerraformComponents) > 0 && result.TerraformComponents[0].Path != "vpc" {
			t.Errorf("Expected 'vpc' component, got '%s'", result.TerraformComponents[0].Path)
		}
	})

	t.Run("ComponentsCanReferenceSourcesWithInstallFalse", func(t *testing.T) {
		// Given a template with a component referencing a source that has install:false
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		falseVal := false
		trueVal := true
		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc", Source: "reference"},
			},
		}
		referenceSourceBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "cluster/eks"},
			},
		}
		userBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "user"},
			Sources: []blueprintv1alpha1.Source{
				{
					Name:    "reference",
					Url:     "oci://example.com/reference:latest",
					Install: &blueprintv1alpha1.BoolExpression{Value: &falseVal, IsExpr: false},
				},
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("reference", referenceSourceBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then component should be able to reference the source
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		// Component from template should exist (reference source is not merged due to install:false)
		if len(result.TerraformComponents) != 1 {
			t.Errorf("Expected 1 terraform component, got %d", len(result.TerraformComponents))
		}
		if result.TerraformComponents[0].Source != "reference" {
			t.Errorf("Expected component to reference 'reference' source, got '%s'", result.TerraformComponents[0].Source)
		}
		if result.Sources[0].Name != "reference" {
			t.Errorf("Expected source 'reference' in Sources array, got '%s'", result.Sources[0].Name)
		}
		// Reference source's components should NOT be unfurled
		componentPaths := make(map[string]bool)
		for _, comp := range result.TerraformComponents {
			componentPaths[comp.Path] = true
		}
		if componentPaths["cluster/eks"] {
			t.Error("Expected 'cluster/eks' component from reference source to NOT be unfurled")
		}
	})

	t.Run("MergesOCISourcesWhenInstallOmittedForBackwardCompat", func(t *testing.T) {
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc"},
			},
		}
		coreSourceBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "cluster/eks"},
			},
		}
		trueVal := true
		userBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "user"},
			Sources: []blueprintv1alpha1.Source{
				{
					Name: "core",
					Url:  "oci://example.com/core:latest",
				},
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("core", coreSourceBp),
			createMockBlueprintLoader("user", userBp),
		}

		result, err := composer.Compose(loaders, nil, "", nil)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) != 2 {
			t.Errorf("Expected 2 terraform components (vpc + cluster/eks), got %d", len(result.TerraformComponents))
		}
		componentPaths := make(map[string]bool)
		for _, comp := range result.TerraformComponents {
			componentPaths[comp.Path] = true
		}
		if !componentPaths["vpc"] {
			t.Error("Expected 'vpc' component from template")
		}
		if !componentPaths["cluster/eks"] {
			t.Error("Expected 'cluster/eks' from OCI source when install omitted (backward compat)")
		}
	})

	t.Run("DoesNotMergeOCISourceWhenInstallFalse", func(t *testing.T) {
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc"},
			},
		}
		coreSourceBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "cluster/eks"},
			},
		}
		trueVal := true
		falseVal := false
		userBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "user"},
			Sources: []blueprintv1alpha1.Source{
				{
					Name:    "core",
					Url:     "oci://example.com/core:latest",
					Install: &blueprintv1alpha1.BoolExpression{Value: &falseVal, IsExpr: false},
				},
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("core", coreSourceBp),
			createMockBlueprintLoader("user", userBp),
		}

		result, err := composer.Compose(loaders, nil, "", nil)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) != 1 {
			t.Errorf("Expected 1 terraform component (only vpc), got %d", len(result.TerraformComponents))
		}
		componentPaths := make(map[string]bool)
		for _, comp := range result.TerraformComponents {
			componentPaths[comp.Path] = true
		}
		if !componentPaths["vpc"] {
			t.Error("Expected 'vpc' component from template")
		}
		if componentPaths["cluster/eks"] {
			t.Error("Expected 'cluster/eks' to NOT be merged when install: false")
		}
	})

	t.Run("MergesMultipleSources", func(t *testing.T) {
		// Given multiple sources in user blueprint
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		trueVal := true
		coreBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "cluster/eks"},
			},
		}
		extrasBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "database/rds"},
			},
		}
		userBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "user"},
			Sources: []blueprintv1alpha1.Source{
				{
					Name:    "core",
					Url:     "oci://example.com/core:latest",
					Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false},
				},
				{
					Name:    "extras",
					Url:     "oci://example.com/extras:latest",
					Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false},
				},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("core", coreBp),
			createMockBlueprintLoader("extras", extrasBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then both sources should be merged
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) != 2 {
			t.Errorf("Expected 2 terraform components, got %d", len(result.TerraformComponents))
		}
		componentPaths := make(map[string]bool)
		for _, comp := range result.TerraformComponents {
			componentPaths[comp.Path] = true
		}
		if !componentPaths["cluster/eks"] {
			t.Error("Expected 'cluster/eks' component from core source")
		}
		if !componentPaths["database/rds"] {
			t.Error("Expected 'database/rds' component from extras source")
		}
	})

	t.Run("UserOverridesSources", func(t *testing.T) {
		// Given template and user loaders with user overriding template values
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc", Inputs: map[string]any{"region": "us-east-1"}},
			},
		}
		trueVal := true
		userBp := &blueprintv1alpha1.Blueprint{
			Sources: []blueprintv1alpha1.Source{
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc", Inputs: map[string]any{"region": "us-west-2"}},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then user values should override
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) != 1 {
			t.Fatalf("Expected 1 terraform component, got %d", len(result.TerraformComponents))
		}
		if result.TerraformComponents[0].Inputs["region"] != "us-west-2" {
			t.Errorf("Expected region='us-west-2', got '%v'", result.TerraformComponents[0].Inputs["region"])
		}
	})

	t.Run("ComponentIdentifiedByNameOverPath", func(t *testing.T) {
		// Given components with names
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "main-vpc", Path: "network/vpc", Inputs: map[string]any{"cidr": "10.0.0.0/16"}},
			},
		}
		userBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Name: "main-vpc", Inputs: map[string]any{"cidr": "10.1.0.0/16"}},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then should match by name and merge
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) != 1 {
			t.Fatalf("Expected 1 terraform component, got %d", len(result.TerraformComponents))
		}
		if result.TerraformComponents[0].Inputs["cidr"] != "10.1.0.0/16" {
			t.Errorf("Expected cidr='10.1.0.0/16', got '%v'", result.TerraformComponents[0].Inputs["cidr"])
		}
	})

	t.Run("AddsTemplateSourceWhenTemplateRootExists", func(t *testing.T) {
		// Given a template loader and a template root that the shims report as present
		mocks := setupComposerMocks(t)
		mocks.Runtime.TemplateRoot = filepath.Join(mocks.Runtime.ProjectRoot, "missing-template")
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		composer.Shims().Stat = func(name string) (os.FileInfo, error) {
			if name == mocks.Runtime.TemplateRoot {
				return nil, nil
			}
			return os.Stat(name)
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", &blueprintv1alpha1.Blueprint{}),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then the template source should be in the composed blueprint
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.Sources) != 1 || result.Sources[0].Name != "template" {
			t.Errorf("Expected the template source, got %+v", result.Sources)
		}
	})

	t.Run("SkipsTemplateSourceWhenTemplateRootIsMissing", func(t *testing.T) {
		// Given a template loader and a template root that the shims report as missing
		mocks := setupComposerMocks(t)
		mocks.Runtime.TemplateRoot = mocks.Runtime.ProjectRoot
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		composer.Shims().Stat = func(name string) (os.FileInfo, error) {
			return nil, os.ErrNotExist
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", &blueprintv1alpha1.Blueprint{}),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then the template source should not be in the composed blueprint
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.Sources) != 0 {
			t.Errorf("Expected no sources, got %+v", result.Sources)
		}
	})

	t.Run("SkipsBlueprintLoadersWithNilBlueprint", func(t *testing.T) {
		// Given loaders where one has nil blueprint
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc"},
			},
		}
		trueVal := true
		userBp := &blueprintv1alpha1.Blueprint{
			Sources: []blueprintv1alpha1.Source{
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
				{Name: "empty-source"},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("empty-source", nil),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then should still compose successfully with template merged
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) != 1 {
			t.Errorf("Expected 1 component from template, got %d", len(result.TerraformComponents))
		}
	})

	t.Run("CreatesValuesCommonWithLegacyVariables", func(t *testing.T) {
		// Given a composer with legacy config values
		mocks := setupComposerMocks(t)
		mocks.ConfigHandler.GetStringFunc = func(key string, defaultValue ...string) string {
			switch key {
			case "dns.domain":
				return "example.com"
			case "id":
				return "test-id"
			case "network.loadbalancer_ips.start":
				return "10.0.0.1"
			case "network.loadbalancer_ips.end":
				return "10.0.0.10"
			case "docker.registry_url":
				return "registry.example.com"
			default:
				return ""
			}
		}
		mocks.ConfigHandler.GetContextFunc = func() string {
			return "test-context"
		}
		mocks.ConfigHandler.GetStringSliceFunc = func(key string, defaultValue ...[]string) []string {
			if key == "cluster.workers.volumes" {
				return []string{"/host:/container"}
			}
			return []string{}
		}
		mocks.ConfigHandler.GetContextValuesFunc = func() (map[string]any, error) {
			return map[string]any{}, nil
		}
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		templateBp := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "primary"},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then values-common ConfigMap should be created with legacy variables
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if result.ConfigMaps == nil {
			t.Fatal("Expected ConfigMaps to be initialized")
		}
		common, exists := result.ConfigMaps["values-common"]
		if !exists {
			t.Fatal("Expected 'values-common' ConfigMap to exist")
		}
		if common["DOMAIN"] != "example.com" {
			t.Errorf("Expected DOMAIN='example.com', got '%s'", common["DOMAIN"])
		}
		if common["CONTEXT"] != "test-context" {
			t.Errorf("Expected CONTEXT='test-context', got '%s'", common["CONTEXT"])
		}
		if common["CONTEXT_ID"] != "test-id" {
			t.Errorf("Expected CONTEXT_ID='test-id', got '%s'", common["CONTEXT_ID"])
		}
		if common["LOADBALANCER_IP_RANGE"] != "10.0.0.1-10.0.0.10" {
			t.Errorf("Expected LOADBALANCER_IP_RANGE='10.0.0.1-10.0.0.10', got '%s'", common["LOADBALANCER_IP_RANGE"])
		}
		if common["REGISTRY_URL"] != "registry.example.com" {
			t.Errorf("Expected REGISTRY_URL='registry.example.com', got '%s'", common["REGISTRY_URL"])
		}
		if common["LOCAL_VOLUME_PATH"] != "/container" {
			t.Errorf("Expected LOCAL_VOLUME_PATH='/container', got '%s'", common["LOCAL_VOLUME_PATH"])
		}
		// BUILD_ID may be empty if no build-id file exists, which is fine
	})

	t.Run("NamesTheBlueprintAfterTheContext", func(t *testing.T) {
		// Given a composer for the production context
		mocks := setupComposerMocks(t)
		mocks.Runtime.ContextName = "production"
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		loaders := []blueprint.BlueprintLoader{createMockBlueprintLoader("user", &blueprintv1alpha1.Blueprint{Metadata: blueprintv1alpha1.Metadata{Name: "original"}})}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then the metadata names the context
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if result.Metadata.Name != "production" || result.Metadata.Description != "Blueprint for the production context" {
			t.Errorf("Expected context metadata, got %+v", result.Metadata)
		}
	})

	t.Run("KeepsTheBlueprintNameWithoutAContext", func(t *testing.T) {
		// Given a composer with no context name
		mocks := setupComposerMocks(t)
		mocks.Runtime.ContextName = ""
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		loaders := []blueprint.BlueprintLoader{createMockBlueprintLoader("user", &blueprintv1alpha1.Blueprint{Metadata: blueprintv1alpha1.Metadata{Name: "original"}})}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then the user blueprint name stays
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if result.Metadata.Name != "original" {
			t.Errorf("Expected name 'original', got %q", result.Metadata.Name)
		}
	})

	t.Run("AcceptsAnInstalledOCISource", func(t *testing.T) {
		// Given a user blueprint that installs an OCI source and declares a git source it does not install
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		installed := blueprintv1alpha1.BoolExpression{Value: ptr(true)}
		userBp := &blueprintv1alpha1.Blueprint{Sources: []blueprintv1alpha1.Source{
			{Name: "core", Url: "oci://ghcr.io/acme/core:v1.0.0", Install: &installed},
			{Name: "modules", Url: "https://github.com/acme/modules"},
		}}

		// When composing
		_, err := composer.Compose([]blueprint.BlueprintLoader{createMockBlueprintLoader("user", userBp)}, nil, "", nil)

		// Then no error is returned
		if err != nil {
			t.Errorf("Expected no error, got %v", err)
		}
	})

	t.Run("RejectsAnInstalledSourceThatIsNotOCI", func(t *testing.T) {
		// Given a user blueprint that installs a git source
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		installed := blueprintv1alpha1.BoolExpression{Value: ptr(true)}
		userBp := &blueprintv1alpha1.Blueprint{Sources: []blueprintv1alpha1.Source{
			{Name: "modules", Url: "https://github.com/acme/modules", Install: &installed},
		}}

		// When composing
		_, err := composer.Compose([]blueprint.BlueprintLoader{createMockBlueprintLoader("user", userBp)}, nil, "", nil)

		// Then the error names the source and the hint asks for an OCI URL
		if err == nil || !strings.Contains(err.Error(), `source "modules" has install: true`) {
			t.Fatalf("Expected a non-OCI install error, got %v", err)
		}
		var werr *werror.WindsorError
		if !errors.As(err, &werr) || !strings.Contains(werr.Remediation, "oci:// URL") {
			t.Errorf("Expected remediation containing %q, got %v", "oci:// URL", werr)
		}
	})

	t.Run("RejectsAKustomizationThatUsesACrdLayerName", func(t *testing.T) {
		// Given a user blueprint with kustomizations named after CRD layers
		for _, name := range []string{"crds", "crds-core"} {
			mocks := setupComposerMocks(t)
			composer := blueprint.NewBlueprintComposer(mocks.Runtime)
			userBp := &blueprintv1alpha1.Blueprint{Kustomizations: []blueprintv1alpha1.Kustomization{{Name: name, Path: "x"}}}

			// When composing
			_, err := composer.Compose([]blueprint.BlueprintLoader{createMockBlueprintLoader("user", userBp)}, nil, "", nil)

			// Then the name is rejected as reserved and the hint points to the crds: section
			if err == nil || !strings.Contains(err.Error(), "reserved for the CRD layer") {
				t.Errorf("Expected a reserved-name error for %q, got %v", name, err)
			}
			var werr *werror.WindsorError
			if !errors.As(err, &werr) || !strings.Contains(werr.Remediation, "crds: section") {
				t.Errorf("Expected remediation containing %q, got %v", "crds: section", werr)
			}
		}
	})

	t.Run("AllowsTheCrdsSection", func(t *testing.T) {
		// Given CRDs declared in the crds: section next to an ordinary kustomization
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		userBp := &blueprintv1alpha1.Blueprint{
			Crds:           []string{"cert-manager-1.16.2"},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "cert-manager", Path: "pki/cert-manager"}},
		}

		// When composing
		_, err := composer.Compose([]blueprint.BlueprintLoader{createMockBlueprintLoader("user", userBp)}, nil, "", nil)

		// Then no reserved-name error is returned
		if err != nil && strings.Contains(err.Error(), "reserved") {
			t.Errorf("Expected no reserved-name error, got %v", err)
		}
	})
}

func TestComposer_Compose_PinnedSources(t *testing.T) {
	const homeURL = "oci://ghcr.io/windsorcli/home:latest"
	const pinURL = "oci://ghcr.io/windsorcli/core@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	const userPinURL = "oci://ghcr.io/windsorcli/core@sha256:2222222222222222222222222222222222222222222222222222222222222222"

	newHome := func() *blueprintv1alpha1.Blueprint {
		return &blueprintv1alpha1.Blueprint{
			Sources:        []blueprintv1alpha1.Source{{Name: "core", Url: pinURL}},
			Kustomizations: []blueprintv1alpha1.Kustomization{{Name: "home-app", Path: "apps/home", Source: "home"}},
		}
	}
	newCore := func() *blueprintv1alpha1.Blueprint {
		return &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{{Path: "cluster/talos", Source: "core"}},
			Kustomizations:      []blueprintv1alpha1.Kustomization{{Name: "flux-base", Path: "flux/base", Source: "core"}},
		}
	}
	sourceByName := func(bp *blueprintv1alpha1.Blueprint, name string) *blueprintv1alpha1.Source {
		for i := range bp.Sources {
			if bp.Sources[i].Name == name {
				return &bp.Sources[i]
			}
		}
		return nil
	}
	hasKustomization := func(bp *blueprintv1alpha1.Blueprint, name string) bool {
		for _, k := range bp.AllKustomizations() {
			if k.Name == name {
				return true
			}
		}
		return false
	}
	kustomizationIndex := func(bp *blueprintv1alpha1.Blueprint, name string) int {
		for i, k := range bp.AllKustomizations() {
			if k.Name == name {
				return i
			}
		}
		return -1
	}

	t.Run("ResolvesCoreFromTheHomePinWhenTheContextOmitsIt", func(t *testing.T) {
		// Given a context that lists only home, and a home blueprint that pins core by digest
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		userBp := &blueprintv1alpha1.Blueprint{Sources: []blueprintv1alpha1.Source{{Name: "home", Url: homeURL}}}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("home", newHome()),
			createMockBlueprintLoader("core", newCore()),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then core resolves from the pin, with its terraform components and kustomizations
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		core := sourceByName(result, "core")
		if core == nil || core.Url != pinURL {
			t.Fatalf("Expected core source at the home pin %q, got %+v", pinURL, core)
		}
		if !hasKustomization(result, "flux-base") {
			t.Error("Expected the core kustomization flux-base in the composed blueprint")
		}
		if len(result.TerraformComponents) != 1 || result.TerraformComponents[0].Path != "cluster/talos" {
			t.Errorf("Expected the core terraform component cluster/talos, got %+v", result.TerraformComponents)
		}
		if !hasKustomization(result, "home-app") {
			t.Error("Expected the home kustomization home-app in the composed blueprint")
		}
	})

	t.Run("MergesCoreBeforeHomeSoHomeOverridesIt", func(t *testing.T) {
		// Given home and core that both define the kustomization "shared"
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		home := newHome()
		home.Kustomizations = append(home.Kustomizations, blueprintv1alpha1.Kustomization{Name: "shared", Path: "home/shared", Source: "home"})
		core := newCore()
		core.Kustomizations = append(core.Kustomizations, blueprintv1alpha1.Kustomization{Name: "shared", Path: "core/shared", Source: "core"})
		userBp := &blueprintv1alpha1.Blueprint{Sources: []blueprintv1alpha1.Source{{Name: "home", Url: homeURL}}}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("home", home),
			createMockBlueprintLoader("core", core),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then the home definition wins
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if i := kustomizationIndex(result, "shared"); i < 0 || result.AllKustomizations()[i].Path != "home/shared" {
			t.Errorf("Expected the home definition of shared to win, got index %d in %+v", i, result.AllKustomizations())
		}
	})

	t.Run("KeepsTheUserEntryForCoreWhenTheContextListsIt", func(t *testing.T) {
		// Given a context that lists home and core, with its own core digest
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		userBp := &blueprintv1alpha1.Blueprint{Sources: []blueprintv1alpha1.Source{
			{Name: "core", Url: userPinURL},
			{Name: "home", Url: homeURL},
		}}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("home", newHome()),
			createMockBlueprintLoader("core", newCore()),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then the user digest wins over the home pin, and core still merges
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		core := sourceByName(result, "core")
		if core == nil || core.Url != userPinURL {
			t.Fatalf("Expected core source at the user pin %q, got %+v", userPinURL, core)
		}
		if !hasKustomization(result, "flux-base") || !hasKustomization(result, "home-app") {
			t.Error("Expected the core and home kustomizations in the composed blueprint")
		}
	})

	t.Run("DoesNotMergeCoreWhenTheUserListsItWithInstallFalse", func(t *testing.T) {
		// Given a context that lists core with install: false
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		falseVal := false
		userBp := &blueprintv1alpha1.Blueprint{Sources: []blueprintv1alpha1.Source{
			{Name: "core", Url: userPinURL, Install: &blueprintv1alpha1.BoolExpression{Value: &falseVal}},
			{Name: "home", Url: homeURL},
		}}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("home", newHome()),
			createMockBlueprintLoader("core", newCore()),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then the home pin does not bring core back
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if hasKustomization(result, "flux-base") {
			t.Error("Expected no core kustomization when the user sets install: false")
		}
		if !hasKustomization(result, "home-app") {
			t.Error("Expected the home kustomization home-app in the composed blueprint")
		}
	})

	t.Run("DoesNotMergeAPinnedSourceThatSetsInstallFalse", func(t *testing.T) {
		// Given a home pin of core with install: false
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		falseVal := false
		home := newHome()
		home.Sources[0].Install = &blueprintv1alpha1.BoolExpression{Value: &falseVal}
		userBp := &blueprintv1alpha1.Blueprint{Sources: []blueprintv1alpha1.Source{{Name: "home", Url: homeURL}}}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("home", home),
			createMockBlueprintLoader("core", newCore()),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then core does not merge
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if hasKustomization(result, "flux-base") {
			t.Error("Expected no core kustomization when the pin sets install: false")
		}
	})
}

func TestComposer_FilterToUserSelection(t *testing.T) {
	t.Run("UserBlueprintDoesNotFilterKustomizations", func(t *testing.T) {
		// Given template with multiple kustomizations and user overriding one
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		templateBp := &blueprintv1alpha1.Blueprint{
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "flux-system", Path: "kustomize/flux-system"},
				{Name: "cert-manager", Path: "kustomize/cert-manager"},
				{Name: "ingress-nginx", Path: "kustomize/ingress-nginx"},
			},
		}
		trueVal := true
		userBp := &blueprintv1alpha1.Blueprint{
			Sources: []blueprintv1alpha1.Source{
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "flux-system", Path: "kustomize/flux-system-custom"},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then all kustomizations should remain (no filtering), with user override applied
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.Kustomizations) != 3 {
			t.Fatalf("Expected 3 kustomizations (no filtering), got %d", len(result.Kustomizations))
		}
		kustMap := make(map[string]blueprintv1alpha1.Kustomization)
		for _, k := range result.Kustomizations {
			kustMap[k.Name] = k
		}
		if flux, exists := kustMap["flux-system"]; !exists {
			t.Error("Expected 'flux-system' kustomization to exist")
		} else if flux.Path != "kustomize/flux-system-custom" {
			t.Errorf("Expected flux-system path to be overridden, got '%s'", flux.Path)
		}
		if _, exists := kustMap["cert-manager"]; !exists {
			t.Error("Expected 'cert-manager' kustomization to remain")
		}
		if _, exists := kustMap["ingress-nginx"]; !exists {
			t.Error("Expected 'ingress-nginx' kustomization to remain")
		}
	})

	t.Run("DoesNotFilterWhenUserHasNoComponents", func(t *testing.T) {
		// Given template with components and user with only sources
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc"},
				{Path: "rds"},
			},
		}
		trueVal := true
		userBp := &blueprintv1alpha1.Blueprint{
			Sources: []blueprintv1alpha1.Source{
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then all components should remain (no filtering)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) != 2 {
			t.Fatalf("Expected 2 terraform components (unfiltered), got %d", len(result.TerraformComponents))
		}
	})

	t.Run("UserBlueprintOverridesBothTerraformAndKustomizations", func(t *testing.T) {
		// Given template with both terraform and kustomizations
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)

		templateBp := &blueprintv1alpha1.Blueprint{
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc", Inputs: map[string]any{"region": "us-east-1"}},
				{Path: "rds", Inputs: map[string]any{"instance": "db.t3.medium"}},
			},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "flux-system", Path: "kustomize/flux-system"},
				{Name: "cert-manager", Path: "kustomize/cert-manager"},
			},
		}
		trueVal := true
		userBp := &blueprintv1alpha1.Blueprint{
			Sources: []blueprintv1alpha1.Source{
				{Name: "template", Install: &blueprintv1alpha1.BoolExpression{Value: &trueVal, IsExpr: false}},
			},
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{
				{Path: "vpc", Inputs: map[string]any{"region": "us-west-2"}},
			},
			Kustomizations: []blueprintv1alpha1.Kustomization{
				{Name: "flux-system", Path: "kustomize/flux-system-custom"},
			},
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("template", templateBp),
			createMockBlueprintLoader("user", userBp),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then all components should remain (no filtering), with user overrides applied
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		if len(result.TerraformComponents) != 2 {
			t.Fatalf("Expected 2 terraform components (no filtering), got %d", len(result.TerraformComponents))
		}
		if len(result.Kustomizations) != 2 {
			t.Fatalf("Expected 2 kustomizations (no filtering), got %d", len(result.Kustomizations))
		}
		componentMap := make(map[string]blueprintv1alpha1.TerraformComponent)
		for _, comp := range result.TerraformComponents {
			componentMap[comp.Path] = comp
		}
		if vpc, exists := componentMap["vpc"]; !exists {
			t.Error("Expected 'vpc' component to exist")
		} else if vpc.Inputs["region"] != "us-west-2" {
			t.Errorf("Expected vpc region to be overridden, got %v", vpc.Inputs["region"])
		}
		if _, exists := componentMap["rds"]; !exists {
			t.Error("Expected 'rds' component to remain")
		}
		kustMap := make(map[string]blueprintv1alpha1.Kustomization)
		for _, k := range result.Kustomizations {
			kustMap[k.Name] = k
		}
		if flux, exists := kustMap["flux-system"]; !exists {
			t.Error("Expected 'flux-system' kustomization to exist")
		} else if flux.Path != "kustomize/flux-system-custom" {
			t.Errorf("Expected flux-system path to be overridden, got '%s'", flux.Path)
		}
		if _, exists := kustMap["cert-manager"]; !exists {
			t.Error("Expected 'cert-manager' kustomization to remain")
		}
	})
}

func TestCrdLayers(t *testing.T) {
	t.Run("ListsTheProjectLayerThenInstalledSourcesByName", func(t *testing.T) {
		// Given project CRDs and three sources, one of which does not install
		installed := blueprintv1alpha1.BoolExpression{Value: ptr(true)}
		notInstalled := blueprintv1alpha1.BoolExpression{Value: ptr(false)}
		bp := &blueprintv1alpha1.Blueprint{
			Crds: []string{"project/a"},
			Sources: []blueprintv1alpha1.Source{
				{Name: "zeta", Install: &installed, Crds: []string{"zeta/a"}},
				{Name: "alpha", Install: &installed, Crds: []string{"alpha/a"}},
				{Name: "off", Install: &notInstalled, Crds: []string{"off/a"}},
				{Name: "none", Install: &installed},
			},
		}

		// When the CRD layers are derived
		got := blueprint.CrdLayers(bp)

		// Then the project layer comes first, then installed sources with CRDs in name order
		want := []blueprint.CrdInstallLayer{
			{Source: "", Refs: []string{"project/a"}},
			{Source: "alpha", Refs: []string{"alpha/a"}},
			{Source: "zeta", Refs: []string{"zeta/a"}},
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("expected %+v, got %+v", want, got)
		}
	})
}
