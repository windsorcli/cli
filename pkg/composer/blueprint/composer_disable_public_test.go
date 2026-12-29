package blueprint_test

import (
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/composer/blueprint"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestComposer_Compose_DisablesSourceEntries(t *testing.T) {
	enabled := func(v bool) *blueprintv1alpha1.BoolExpression {
		return &blueprintv1alpha1.BoolExpression{Value: &v}
	}
	core := func() *blueprintv1alpha1.Blueprint {
		return &blueprintv1alpha1.Blueprint{
			Metadata:            blueprintv1alpha1.Metadata{Name: "core"},
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{{Path: "vpc"}},
			Kustomizations:      []blueprintv1alpha1.Kustomization{{Name: "ingress"}},
			FluxSystems: []blueprintv1alpha1.FluxSystem{{
				Name:      "telemetry",
				Install:   &blueprintv1alpha1.Kustomization{},
				Resources: []blueprintv1alpha1.FluxVariant{{Kustomization: blueprintv1alpha1.Kustomization{Name: "extra"}}},
			}},
		}
	}
	disabled := func(name string) *blueprintv1alpha1.Blueprint {
		return &blueprintv1alpha1.Blueprint{
			Metadata:            blueprintv1alpha1.Metadata{Name: name},
			TerraformComponents: []blueprintv1alpha1.TerraformComponent{{Path: "vpc", Enabled: enabled(false)}},
			Kustomizations:      []blueprintv1alpha1.Kustomization{{Name: "ingress", Enabled: enabled(false)}},
			FluxSystems:         []blueprintv1alpha1.FluxSystem{{Name: "telemetry", Enabled: enabled(false)}},
		}
	}
	sources := func(names ...string) []blueprintv1alpha1.Source {
		var out []blueprintv1alpha1.Source
		for _, name := range names {
			out = append(out, blueprintv1alpha1.Source{Name: name, Install: enabled(true)})
		}
		return out
	}
	assertAllOff := func(t *testing.T, result *blueprintv1alpha1.Blueprint) {
		t.Helper()
		if len(result.TerraformComponents) != 1 || result.TerraformComponents[0].Enabled.IsEnabled() {
			t.Errorf("expected vpc to be off, got %+v", result.TerraformComponents)
		}
		layers := result.AllKustomizations()
		if len(layers) != 3 {
			t.Fatalf("expected ingress and two telemetry layers, got %+v", layers)
		}
		for _, k := range layers {
			if k.Enabled.IsEnabled() {
				t.Errorf("expected %s to be off", k.Name)
			}
		}
	}

	t.Run("FromAContext", func(t *testing.T) {
		// Given a context blueprint that turns off entries from core
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		user := disabled("user")
		user.Sources = sources("core")
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("core", core()),
			createMockBlueprintLoader("user", user),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then every entry is off
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		assertAllOff(t, result)
	})

	t.Run("FromABlueprintThatExtendsTheSource", func(t *testing.T) {
		// Given a template that turns off entries from core
		mocks := setupComposerMocks(t)
		composer := blueprint.NewBlueprintComposer(mocks.Runtime)
		user := &blueprintv1alpha1.Blueprint{
			Metadata: blueprintv1alpha1.Metadata{Name: "user"},
			Sources:  sources("core", "template"),
		}
		loaders := []blueprint.BlueprintLoader{
			createMockBlueprintLoader("core", core()),
			createMockBlueprintLoader("template", disabled("template")),
			createMockBlueprintLoader("user", user),
		}

		// When composing
		result, err := composer.Compose(loaders, nil, "", nil)

		// Then every entry is off
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		assertAllOff(t, result)
	})
}
