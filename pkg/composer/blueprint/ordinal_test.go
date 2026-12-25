package blueprint_test

import (
	"path/filepath"
	"testing"

	"github.com/windsorcli/cli/pkg/composer/blueprint"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestOrdinalFromBasename(t *testing.T) {
	t.Parallel()

	t.Run("Returns100ForConfigPrefix", func(t *testing.T) {
		t.Parallel()

		if got := blueprint.OrdinalFromBasename("config-cluster.yaml"); got != 100 {
			t.Errorf("OrdinalFromBasename(config-cluster.yaml) = %d, want 100", got)
		}
		if got := blueprint.OrdinalFromBasename("config-.yaml"); got != 100 {
			t.Errorf("OrdinalFromBasename(config-.yaml) = %d, want 100", got)
		}
	})
	t.Run("Returns199ForProviderBase", func(t *testing.T) {
		t.Parallel()

		if got := blueprint.OrdinalFromBasename("provider-base.yaml"); got != 199 {
			t.Errorf("OrdinalFromBasename(provider-base.yaml) = %d, want 199", got)
		}
		if got := blueprint.OrdinalFromBasename("platform-base.yaml"); got != 199 {
			t.Errorf("OrdinalFromBasename(platform-base.yaml) = %d, want 199", got)
		}
	})
	t.Run("Returns200ForProviderOrPlatformWithoutBase", func(t *testing.T) {
		t.Parallel()

		if got := blueprint.OrdinalFromBasename("provider-aws.yaml"); got != 200 {
			t.Errorf("OrdinalFromBasename(provider-aws.yaml) = %d, want 200", got)
		}
		if got := blueprint.OrdinalFromBasename("platform-docker.yaml"); got != 200 {
			t.Errorf("OrdinalFromBasename(platform-docker.yaml) = %d, want 200", got)
		}
	})
	t.Run("Returns300ForOptionsPrefix", func(t *testing.T) {
		t.Parallel()

		if got := blueprint.OrdinalFromBasename("options-net.yaml"); got != 300 {
			t.Errorf("OrdinalFromBasename(options-net.yaml) = %d, want 300", got)
		}
	})
	t.Run("Returns400ForAddonsPrefix", func(t *testing.T) {
		t.Parallel()

		if got := blueprint.OrdinalFromBasename("addons-observability.yaml"); got != 400 {
			t.Errorf("OrdinalFromBasename(addons-observability.yaml) = %d, want 400", got)
		}
	})
	t.Run("Returns400ForAddonPrefix", func(t *testing.T) {
		t.Parallel()

		if got := blueprint.OrdinalFromBasename("addon-observability.yaml"); got != 400 {
			t.Errorf("OrdinalFromBasename(addon-observability.yaml) = %d, want 400", got)
		}
		if got := blueprint.OrdinalFromBasename("addon-private-ca.yaml"); got != 400 {
			t.Errorf("OrdinalFromBasename(addon-private-ca.yaml) = %d, want 400", got)
		}
	})
	t.Run("Returns400ForAppPrefixes", func(t *testing.T) {
		t.Parallel()

		for _, name := range []string{"app-x.yaml", "apps-x.yaml", "app-jellyfin.yaml"} {
			if got := blueprint.OrdinalFromBasename(name); got != 400 {
				t.Errorf("OrdinalFromBasename(%s) = %d, want 400", name, got)
			}
		}
	})
	t.Run("Returns0ForAppWithoutHyphen", func(t *testing.T) {
		t.Parallel()

		for _, name := range []string{"application.yaml", "apps.yaml", "approval.yaml"} {
			if got := blueprint.OrdinalFromBasename(name); got != 0 {
				t.Errorf("OrdinalFromBasename(%s) = %d, want 0", name, got)
			}
		}
	})
	t.Run("Returns0ForNoMatch", func(t *testing.T) {
		t.Parallel()

		if got := blueprint.OrdinalFromBasename("custom.yaml"); got != 0 {
			t.Errorf("OrdinalFromBasename(custom.yaml) = %d, want 0", got)
		}
		if got := blueprint.OrdinalFromBasename("feature.yaml"); got != 0 {
			t.Errorf("OrdinalFromBasename(feature.yaml) = %d, want 0", got)
		}
	})
	t.Run("Returns0ForEmptyBasename", func(t *testing.T) {
		t.Parallel()

		if got := blueprint.OrdinalFromBasename(""); got != 0 {
			t.Errorf("OrdinalFromBasename(\"\") = %d, want 0", got)
		}
	})
}

func TestOrdinalFromFacetPath(t *testing.T) {
	t.Parallel()

	t.Run("UsesBasenameForOrdinal", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join("_template", "facets", "config-cluster.yaml")
		if got := blueprint.OrdinalFromFacetPath(path); got != 100 {
			t.Errorf("OrdinalFromFacetPath(%s) = %d, want 100", path, got)
		}
	})
	t.Run("ProviderBaseInPathReturns199", func(t *testing.T) {
		t.Parallel()

		path := filepath.Join("facets", "provider-base.yaml")
		if got := blueprint.OrdinalFromFacetPath(path); got != 199 {
			t.Errorf("OrdinalFromFacetPath(%s) = %d, want 199", path, got)
		}
	})
}
