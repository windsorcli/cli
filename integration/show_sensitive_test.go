//go:build integration
// +build integration

package integration

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/windsorcli/cli/integration/helpers"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestSensitiveValues_HiddenInOutput(t *testing.T) {
	t.Parallel()
	dir, env := helpers.PrepareFixture(t, "show-sensitive")
	env = append(env, "WINDSOR_CONTEXT=default")

	tests := []struct {
		name string
		args []string
		want string
	}{
		{"ShowBlueprint", []string{"show", "blueprint"}, "url: https://invented-user:<sensitive>@registry.test"},
		{"ShowBlueprintRaw", []string{"show", "blueprint", "--raw"}, "public: visible-value"},
		{"ShowBlueprintJSON", []string{"show", "blueprint", "--json"}, `"public": "visible-value"`},
		{"ShowKustomization", []string{"show", "kustomization", "app"}, "kind: Kustomization"},
		{"ExplainWholeValue", []string{"explain", "terraform.cluster.inputs.password"}, "terraform.cluster.inputs.password = <sensitive>"},
		{"ExplainInteger", []string{"explain", "terraform.cluster.inputs.pin"}, "terraform.cluster.inputs.pin = <sensitive>"},
		{"ExplainLongerText", []string{"explain", "kustomize.app.substitutions.url"}, "= https://invented-user:<sensitive>@registry.test"},
		{"ExplainBase64", []string{"explain", "kustomize.app.substitutions.basic_auth"}, "kustomize.app.substitutions.basic_auth = <sensitive>"},
		{"ExplainNestedValue", []string{"explain", "terraform.cluster.inputs.settings"}, `{"nested":["<sensitive>"]}`},
		{"ExplainPublicValue", []string{"explain", "terraform.cluster.inputs.public"}, "terraform.cluster.inputs.public = visible-value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, err := helpers.RunCLI(dir, tt.args, env)
			if err != nil {
				t.Fatalf("windsor %s: %v\nstderr: %s", strings.Join(tt.args, " "), err, stderr)
			}
			if !strings.Contains(string(stdout), tt.want) {
				t.Errorf("expected stdout to contain %q, got:\n%s", tt.want, stdout)
			}
			assertNoSensitiveValue(t, dir, string(stdout)+string(stderr))
		})
	}
}

func TestSensitiveValues_HiddenAfterEvaluation(t *testing.T) {
	t.Parallel()
	commands := [][]string{
		{"show", "blueprint"},
		{"show", "blueprint", "--json"},
		{"explain", "terraform.cluster.inputs.password"},
		{"explain", "terraform.cluster.inputs.url"},
		{"explain", "kustomize.app.substitutions.basic_auth"},
	}
	setup := func(t *testing.T, values string) (string, []string) {
		t.Helper()
		dir, env := helpers.PrepareFixture(t, "show-sensitive")
		appendToFile(t, filepath.Join(dir, "contexts", "default", "values.yaml"), values)
		return dir, append(env, "WINDSOR_CONTEXT=default", "INVENTED_PASSWORD=invented-env-password")
	}

	t.Run("Expression", func(t *testing.T) {
		t.Parallel()
		dir, env := setup(t, "registry:\n  password: ${env(\"INVENTED_PASSWORD\")}\n")
		for _, args := range commands {
			assertHidden(t, dir, args, env, "invented-env-password",
				base64.StdEncoding.EncodeToString([]byte("invented-user:invented-env-password")))
		}
	})

	t.Run("ValueWithLines", func(t *testing.T) {
		t.Parallel()
		dir, env := setup(t, "registry:\n  password: |\n    invented-first-line\n    invented-second-line\n")
		for _, args := range commands {
			assertHidden(t, dir, args, env, "invented-first-line", "invented-second-line")
		}
	})

	t.Run("ExpressionInAnError", func(t *testing.T) {
		t.Parallel()
		dir, env := setup(t, "registry:\n  password: ${env(\"INVENTED_PASSWORD\")}\n")
		replaceInFile(t, filepath.Join(dir, "contexts", "_template", "facets", "app.yaml"), "${registry.pin}", "${int(registry_auth.password)}")
		_, stderr, _ := helpers.RunCLI(dir, []string{"show", "blueprint"}, env)
		if !strings.Contains(string(stderr), "<sensitive>") || strings.Contains(string(stderr), "invented-env-password") {
			t.Errorf("expected a redacted error, got:\n%s", stderr)
		}
	})
}

func TestSensitiveValues_HiddenInErrors(t *testing.T) {
	t.Parallel()

	t.Run("RejectedValue", func(t *testing.T) {
		t.Parallel()
		dir, env := helpers.PrepareFixture(t, "show-sensitive")
		env = append(env, "WINDSOR_CONTEXT=default")
		replaceInFile(t, filepath.Join(dir, "contexts", "_template", "schema.yaml"), "        type: integer\n", "        type: integer\n        maximum: 100\n")
		appendToFile(t, filepath.Join(dir, "contexts", "default", "values.yaml"), "registry:\n  pin: 7391\n")
		for _, args := range [][]string{{"show", "blueprint"}, {"explain", "terraform.cluster.inputs.pin"}} {
			stdout, stderr, err := helpers.RunCLI(dir, args, env)
			if err != nil {
				t.Fatalf("windsor %s: %v\nstderr: %s", strings.Join(args, " "), err, stderr)
			}
			if !strings.Contains(string(stderr), "<sensitive> should be at most 100") {
				t.Errorf("expected a redacted validation warning, got:\n%s", stderr)
			}
			assertNoSensitiveValue(t, dir, string(stdout)+string(stderr))
		}
	})

	t.Run("FailedExpression", func(t *testing.T) {
		t.Parallel()
		dir, env := helpers.PrepareFixture(t, "show-sensitive")
		env = append(env, "WINDSOR_CONTEXT=default")
		replaceInFile(t, filepath.Join(dir, "contexts", "_template", "facets", "app.yaml"), "${registry.pin}", "${int(registry.password)}")
		for _, args := range [][]string{{"show", "blueprint"}, {"show", "kustomization", "app"}, {"explain", "terraform.cluster.inputs.pin"}} {
			stdout, stderr, _ := helpers.RunCLI(dir, args, env)
			if !strings.Contains(string(stderr), "<sensitive>") {
				t.Errorf("windsor %s: expected a redacted error, got:\n%s", strings.Join(args, " "), stderr)
			}
			assertNoSensitiveValue(t, dir, string(stdout)+string(stderr))
		}
	})
}

// =============================================================================
// Test Helpers
// =============================================================================

// assertHidden runs a command that succeeds, and fails the test when its output has no marker or contains a secret.
func assertHidden(t *testing.T, dir string, args, env []string, secrets ...string) {
	t.Helper()
	stdout, stderr, err := helpers.RunCLI(dir, args, env)
	if err != nil {
		t.Fatalf("windsor %s: %v\nstderr: %s", strings.Join(args, " "), err, stderr)
	}
	if !strings.Contains(string(stdout), "sensitive") {
		t.Errorf("windsor %s: expected the marker, got:\n%s", strings.Join(args, " "), stdout)
	}
	for _, secret := range secrets {
		if strings.Contains(string(stdout)+string(stderr), secret) {
			t.Errorf("windsor %s: %q leaked:\n%s%s", strings.Join(args, " "), secret, stdout, stderr)
		}
	}
}

// assertNoSensitiveValue fails the test when output contains a secret of the show-sensitive fixture, also in base64.
// It ignores the temp path of dir, because the random digits in that path can contain the numeric secret.
// It also ignores the random directory name alone, for output that resolves or escapes the path.
func assertNoSensitiveValue(t *testing.T, dir, output string) {
	t.Helper()
	tempRoot := filepath.Dir(dir)
	checked := strings.NewReplacer(tempRoot, "<temp>", filepath.Base(tempRoot), "<temp>").Replace(output)
	for _, secret := range []string{
		"invented-registry-password",
		"invented-build-token",
		"7391",
		base64.StdEncoding.EncodeToString([]byte("invented-user:invented-registry-password")),
	} {
		if strings.Contains(checked, secret) {
			t.Errorf("sensitive value %q leaked:\n%s", secret, output)
		}
	}
}

// replaceInFile replaces the only occurrence of old in the file at path.
func replaceInFile(t *testing.T, path, old, replacement string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if count := strings.Count(string(content), old); count != 1 {
		t.Fatalf("expected %q once in %s, got %d", old, path, count)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(content), old, replacement, 1)), 0600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// appendToFile adds text to the end of the file at path.
func appendToFile(t *testing.T, path, text string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := os.WriteFile(path, append(content, text...), 0600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
