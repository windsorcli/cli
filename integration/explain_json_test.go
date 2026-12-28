//go:build integration
// +build integration

package integration

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestExplainJSON(t *testing.T) {
	cases := []struct {
		name    string
		fixture string
		path    string
	}{
		{"LiteralInput", "facet-composition", "terraform.networking.inputs.cidr_block"},
		{"NestedReads", "facet-composition", "terraform.networking.inputs.net_config_ref"},
		{"DeferredInput", "facet-composition", "terraform.deferred-cluster.inputs.api_endpoint"},
		{"OverriddenSubstitution", "facet-composition", "kustomize.monitoring.substitutions.log_level"},
		{"ComponentsList", "facet-composition", "kustomize.monitoring.components"},
		{"MissingSubstitution", "facet-composition", "kustomize.monitoring.substitutions.nonexistent"},
		{"RuntimeConfigMap", "facet-composition", "configMaps.values-common.CONTEXT"},
		{"FluxTierSubstitution", "explain-flux", "kustomize.demo-install.substitutions.greeting"},
		{"SensitiveValue", "show-sensitive", "terraform.cluster.inputs.password"},
		{"SensitiveNestedValue", "show-sensitive", "terraform.cluster.inputs.settings"},
		{"SensitiveLongerText", "show-sensitive", "kustomize.app.substitutions.url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Given a project from the fixture
			dir, env := helpers.PrepareFixture(t, tc.fixture)
			env = append(env, "WINDSOR_CONTEXT=default")

			// When explain --json runs two times
			first, stderr, err := helpers.RunCLI(dir, []string{"explain", tc.path, "--json"}, env)
			if err != nil {
				t.Fatalf("explain --json failed: %v\nstderr: %s", err, stderr)
			}
			second, stderr, err := helpers.RunCLI(dir, []string{"explain", tc.path, "--json"}, env)
			if err != nil {
				t.Fatalf("second explain --json failed: %v\nstderr: %s", err, stderr)
			}

			// Then both runs give the bytes of the golden file
			if !bytes.Equal(first, second) {
				t.Errorf("Expected two runs to give the same bytes, got:\n%s\nand:\n%s", first, second)
			}
			assertGolden(t, filepath.Join("integration", "testdata", "explain", tc.name+".json"), first)
		})
	}

	t.Run("FailsForUnknownComponent", func(t *testing.T) {
		t.Parallel()

		// Given a project with no component of the requested name
		dir, env := helpers.PrepareFixture(t, "facet-composition")
		env = append(env, "WINDSOR_CONTEXT=default")

		// When explain --json runs for that component
		stdout, stderr, err := helpers.RunCLI(dir, []string{"explain", "terraform.nonexistent.inputs.foo", "--json"}, env)

		// Then the command fails, names the component on stderr, and writes nothing to stdout
		if err == nil {
			t.Fatal("Expected an error for an unknown component")
		}
		if !strings.Contains(string(stderr), "nonexistent") {
			t.Errorf("Expected stderr to name the component, got: %s", stderr)
		}
		if len(stdout) != 0 {
			t.Errorf("Expected empty stdout, got: %s", stdout)
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

// assertGolden fails the test unless got is valid JSON and equals the golden file at path. It ignores
// carriage returns, which a Windows checkout adds. With UPDATE_GOLDEN set, it writes got to the file.
func assertGolden(t *testing.T, path string, got []byte) {
	t.Helper()
	if !json.Valid(got) {
		t.Fatalf("Expected valid JSON, got:\n%s", got)
	}
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("Failed to create the golden directory: %v", err)
		}
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatalf("Failed to write the golden file: %v", err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Failed to read the golden file: %v", err)
	}
	if want = bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")); !bytes.Equal(got, want) {
		t.Errorf("Expected the output to match %s\nwant:\n%s\ngot:\n%s", path, want, got)
	}
}
