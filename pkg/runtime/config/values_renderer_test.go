package config_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/windsorcli/cli/pkg/runtime/config"
)

// TestRenderValuesWithDescriptions covers set, unset and nested keys in the rendered YAML.
func TestRenderValuesWithDescriptions(t *testing.T) {
	t.Run("ScalarWithDescription", func(t *testing.T) {
		values := map[string]any{"provider": "docker"}
		schema := map[string]any{
			"properties": map[string]any{
				"provider": map[string]any{
					"type":        "string",
					"description": "Cloud provider.",
				},
			},
		}
		out := config.RenderValuesWithDescriptions(values, schema)
		if !strings.Contains(out, "# Cloud provider.") {
			t.Errorf("expected description comment, got:\n%s", out)
		}
		if !strings.Contains(out, "provider: docker") {
			t.Errorf("expected value line, got:\n%s", out)
		}
	})

	t.Run("ScalarWithNoSchema", func(t *testing.T) {
		values := map[string]any{"provider": "docker"}
		out := config.RenderValuesWithDescriptions(values, nil)
		if strings.Contains(out, "#") {
			t.Errorf("expected no comments when schema is nil, got:\n%s", out)
		}
		if !strings.Contains(out, "provider: docker") {
			t.Errorf("expected value line, got:\n%s", out)
		}
	})

	t.Run("SchemaOnlyScalarRenderedCommentedOut", func(t *testing.T) {
		values := map[string]any{"enabled": true}
		schema := map[string]any{
			"properties": map[string]any{
				"enabled": map[string]any{"type": "boolean"},
				"driver": map[string]any{
					"type":        "string",
					"description": "Gateway driver.",
				},
			},
		}
		out := config.RenderValuesWithDescriptions(values, schema)
		if !strings.Contains(out, "enabled: true") {
			t.Errorf("expected set value, got:\n%s", out)
		}
		if !strings.Contains(out, "# Gateway driver.") {
			t.Errorf("expected description for unset field, got:\n%s", out)
		}
		if !strings.Contains(out, "# driver:") {
			t.Errorf("expected commented-out unset field, got:\n%s", out)
		}
		if strings.Contains(out, "\ndriver:") {
			t.Errorf("unset scalar should not appear as a live key, got:\n%s", out)
		}
	})

	t.Run("NestedObjectWithMixedSetAndUnset", func(t *testing.T) {
		values := map[string]any{
			"gateway": map[string]any{"enabled": true},
		}
		schema := map[string]any{
			"properties": map[string]any{
				"gateway": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"enabled": map[string]any{"type": "boolean", "description": "Enable gateway."},
						"driver":  map[string]any{"type": "string", "description": "Gateway driver."},
					},
				},
			},
		}
		out := config.RenderValuesWithDescriptions(values, schema)
		if !strings.Contains(out, "gateway:") {
			t.Errorf("expected gateway block, got:\n%s", out)
		}
		if !strings.Contains(out, "enabled: true") {
			t.Errorf("expected enabled value, got:\n%s", out)
		}
		if !strings.Contains(out, "# driver:") {
			t.Errorf("expected commented-out driver, got:\n%s", out)
		}
	})

	t.Run("SchemaOnlyObjectWithSubPropertiesShowsBlock", func(t *testing.T) {
		values := map[string]any{}
		schema := map[string]any{
			"properties": map[string]any{
				"cni": map[string]any{
					"type":        "object",
					"description": "CNI configuration.",
					"properties": map[string]any{
						"driver": map[string]any{"type": "string", "description": "CNI driver."},
					},
				},
			},
		}
		out := config.RenderValuesWithDescriptions(values, schema)
		if !strings.Contains(out, "cni:") {
			t.Errorf("expected cni block to appear, got:\n%s", out)
		}
		if !strings.Contains(out, "# CNI driver.") {
			t.Errorf("expected driver description, got:\n%s", out)
		}
		if !strings.Contains(out, "# driver:") {
			t.Errorf("expected commented-out driver, got:\n%s", out)
		}
	})

	t.Run("SchemaOnlyAdditionalPropertiesObjectRenderedAsCommentedKey", func(t *testing.T) {
		values := map[string]any{}
		schema := map[string]any{
			"properties": map[string]any{
				"registries": map[string]any{
					"type":                 "object",
					"description":          "Registry mirror config.",
					"additionalProperties": map[string]any{"type": "object"},
				},
			},
		}
		out := config.RenderValuesWithDescriptions(values, schema)
		if !strings.Contains(out, "# Registry mirror config.") {
			t.Errorf("expected description comment, got:\n%s", out)
		}
		if !strings.Contains(out, "# registries:") {
			t.Errorf("expected commented-out key, got:\n%s", out)
		}
	})

	t.Run("ArrayValue", func(t *testing.T) {
		values := map[string]any{
			"volumes": []any{"/var/mnt/local"},
		}
		schema := map[string]any{
			"properties": map[string]any{
				"volumes": map[string]any{"type": "array", "description": "Mount paths."},
			},
		}
		out := config.RenderValuesWithDescriptions(values, schema)
		if !strings.Contains(out, "# Mount paths.") {
			t.Errorf("expected array description, got:\n%s", out)
		}
		if !strings.Contains(out, "/var/mnt/local") {
			t.Errorf("expected array item, got:\n%s", out)
		}
	})

	t.Run("BooleanValue", func(t *testing.T) {
		values := map[string]any{"dev": true}
		out := config.RenderValuesWithDescriptions(values, nil)
		if !strings.Contains(out, "dev: true") {
			t.Errorf("expected boolean value, got:\n%s", out)
		}
	})

	t.Run("TopLevelKeysSeparatedByBlankLines", func(t *testing.T) {
		values := map[string]any{"a": "x", "b": "y"}
		out := config.RenderValuesWithDescriptions(values, nil)
		if !strings.Contains(out, "\n\n") {
			t.Errorf("expected blank line between top-level keys, got:\n%s", out)
		}
	})

	t.Run("EmptyValues", func(t *testing.T) {
		out := config.RenderValuesWithDescriptions(map[string]any{}, nil)
		if out != "" {
			t.Errorf("expected empty output for empty values, got:\n%s", out)
		}
	})

	t.Run("NilValues", func(t *testing.T) {
		out := config.RenderValuesWithDescriptions(nil, nil)
		if out != "" {
			t.Errorf("expected empty output for nil values and schema, got:\n%s", out)
		}
	})

	t.Run("MultiLineStringValue", func(t *testing.T) {
		values := map[string]any{"script": "line1\nline2\nline3"}
		out := config.RenderValuesWithDescriptions(values, nil)
		// The output must be valid YAML — a round-trip parse must recover the original value.
		var parsed map[string]any
		if err := yaml.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("multi-line value produced invalid YAML: %v\noutput:\n%s", err, out)
		}
		if parsed["script"] != "line1\nline2\nline3" {
			t.Errorf("expected multi-line string round-trip, got: %v", parsed["script"])
		}
	})
}

// TestRedactSensitiveValues covers in-place redaction by path.
func TestRedactSensitiveValues(t *testing.T) {
	t.Run("RedactsExactPathPreservesSibling", func(t *testing.T) {
		// Given values with a sensitive leaf and a sibling
		values := map[string]any{
			"cdn": map[string]any{
				"cloudflare_api_key": "SUPERSECRET",
				"zone":               "example.com",
			},
		}

		// When redacting the sensitive path
		config.RedactSensitiveValues(values, []string{"cdn.cloudflare_api_key"})

		// Then the value is replaced with the marker and the sibling is untouched
		cdn := values["cdn"].(map[string]any)
		if cdn["cloudflare_api_key"] != config.SensitiveRedactionMarker {
			t.Errorf("Expected redaction marker, got %v", cdn["cloudflare_api_key"])
		}
		if cdn["zone"] != "example.com" {
			t.Errorf("Expected sibling preserved, got %v", cdn["zone"])
		}
	})

	t.Run("RedactsWildcardLeavesAcrossKeys", func(t *testing.T) {
		// Given a dynamic-key map with a sensitive leaf under each entry
		values := map[string]any{
			"stores": map[string]any{
				"a": map[string]any{"token": "atok", "url": "https://a"},
				"b": map[string]any{"token": "btok"},
			},
		}

		// When redacting the wildcard path
		config.RedactSensitiveValues(values, []string{"stores.*.token"})

		// Then every store's token is redacted and non-sensitive siblings remain
		stores := values["stores"].(map[string]any)
		if stores["a"].(map[string]any)["token"] != config.SensitiveRedactionMarker {
			t.Error("Expected stores.a.token redacted")
		}
		if stores["b"].(map[string]any)["token"] != config.SensitiveRedactionMarker {
			t.Error("Expected stores.b.token redacted")
		}
		if stores["a"].(map[string]any)["url"] != "https://a" {
			t.Error("Expected stores.a.url preserved")
		}
	})

	t.Run("RedactsListItems", func(t *testing.T) {
		tests := []struct {
			name  string
			path  string
			value any
			want  any
		}{
			{
				"FieldOfEachItem", "root.*.password",
				[]any{map[string]any{"name": "a", "password": "p1"}, map[string]any{"name": "b"}, map[string]any{"password": "p2"}},
				[]any{map[string]any{"name": "a", "password": config.SensitiveRedactionMarker}, map[string]any{"name": "b"}, map[string]any{"password": config.SensitiveRedactionMarker}},
			},
			{
				"FieldInAListInsideAnItem", "root.*.keys.*.secret",
				[]any{map[string]any{"keys": []any{map[string]any{"id": "a", "secret": "s1"}}}},
				[]any{map[string]any{"keys": []any{map[string]any{"id": "a", "secret": config.SensitiveRedactionMarker}}}},
			},
			{
				"FieldInAListOfLists", "root.*.*.secret",
				[]any{[]any{map[string]any{"secret": "s1"}}, []any{map[string]any{"secret": "s2"}}},
				[]any{[]any{map[string]any{"secret": config.SensitiveRedactionMarker}}, []any{map[string]any{"secret": config.SensitiveRedactionMarker}}},
			},
			{
				"WholeItem", "root.*",
				[]any{"c1", map[string]any{"code": "c2"}},
				[]any{config.SensitiveRedactionMarker, config.SensitiveRedactionMarker},
			},
			{
				"NamedSegmentMatchesNoItem", "root.password",
				[]any{map[string]any{"password": "p1"}},
				[]any{map[string]any{"password": "p1"}},
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				// Given values with a list
				values := map[string]any{"root": tt.value}

				// When redacting the path
				config.RedactSensitiveValues(values, []string{tt.path})

				// Then only the matching values are redacted
				if !reflect.DeepEqual(values["root"], tt.want) {
					t.Errorf("Expected %v, got %v", tt.want, values["root"])
				}
			})
		}
	})

	t.Run("AbsentPathIsNotFabricated", func(t *testing.T) {
		// Given values lacking the sensitive path
		values := map[string]any{"cdn": map[string]any{"zone": "example.com"}}

		// When redacting a path that is not present
		config.RedactSensitiveValues(values, []string{"cdn.cloudflare_api_key"})

		// Then no key is created
		if _, exists := values["cdn"].(map[string]any)["cloudflare_api_key"]; exists {
			t.Error("Expected absent sensitive key to not be fabricated")
		}
	})
}

// TestSensitiveValues covers collecting the values at sensitive paths.
func TestSensitiveValues(t *testing.T) {
	t.Run("ReturnsValueAtExactPathOnly", func(t *testing.T) {
		// Given values with a sensitive leaf and a sibling
		values := map[string]any{
			"cdn": map[string]any{"key": "SUPERSECRET", "zone": "example.com"},
		}

		// When collecting the values at the sensitive path
		got := config.SensitiveValues(values, []string{"cdn.key"})

		// Then only the sensitive value is returned
		if !slices.Equal(got, []string{"SUPERSECRET"}) {
			t.Errorf("Expected [SUPERSECRET], got %v", got)
		}
	})

	t.Run("ReturnsValuesAcrossWildcardKeys", func(t *testing.T) {
		// Given a dynamic-key map with a sensitive leaf under each entry
		values := map[string]any{
			"stores": map[string]any{
				"a": map[string]any{"token": "atok", "url": "https://a"},
				"b": map[string]any{"token": "btok"},
			},
		}

		// When collecting the values at the wildcard path
		got := config.SensitiveValues(values, []string{"stores.*.token"})

		// Then each store's token is returned
		slices.Sort(got)
		if !slices.Equal(got, []string{"atok", "btok"}) {
			t.Errorf("Expected [atok btok], got %v", got)
		}
	})

	t.Run("ReturnsValuesInListItems", func(t *testing.T) {
		// Given sensitive values in list items, in a nested list, and in an object
		values := map[string]any{
			"users": []any{
				map[string]any{"name": "a", "password": "p1"},
				map[string]any{"name": "b", "keys": []any{map[string]any{"id": "k", "secret": "s1"}}},
			},
			"codes": []any{"c1", "c2"},
			"cdn":   map[string]any{"key": "k1"},
		}

		// When collecting the values at the sensitive paths
		got := config.SensitiveValues(values, []string{"users.*.password", "users.*.keys.*.secret", "codes.*", "cdn.key", "users.name"})

		// Then only the sensitive values are returned
		slices.Sort(got)
		if want := []string{"c1", "c2", "k1", "p1", "s1"}; !slices.Equal(got, want) {
			t.Errorf("Expected %v, got %v", want, got)
		}
	})

	t.Run("ReturnsEveryScalarUnderAStructuredValue", func(t *testing.T) {
		// Given a sensitive path that holds a map with a list and a number
		values := map[string]any{
			"creds": map[string]any{"keys": []any{"k1", "k2"}, "port": 8443},
		}

		// When collecting the values at the sensitive path
		got := config.SensitiveValues(values, []string{"creds"})

		// Then every scalar inside it is returned as a string
		slices.Sort(got)
		if !slices.Equal(got, []string{"8443", "k1", "k2"}) {
			t.Errorf("Expected [8443 k1 k2], got %v", got)
		}
	})

	t.Run("IgnoresAbsentAndNilValues", func(t *testing.T) {
		// Given values without the sensitive key and with a nil sensitive value
		values := map[string]any{"cdn": map[string]any{"zone": "example.com", "token": nil}}

		// When collecting the values at the sensitive paths
		got := config.SensitiveValues(values, []string{"cdn.key", "cdn.token", "missing.path"})

		// Then nothing is returned
		if len(got) != 0 {
			t.Errorf("Expected no values, got %v", got)
		}
	})
}
