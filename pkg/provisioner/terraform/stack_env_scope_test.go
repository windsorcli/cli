package terraform

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/pkg/runtime/shell"
)

// =============================================================================
// Test Public Methods
// =============================================================================

// TestTerraformStack_inheritedInputKeys checks which inherited TF_VAR_* keys the stack removes
// from the environment of a module. A key is removed only when WINDSOR_MANAGED_TERRAFORM_ENV
// lists it and it is not an input of the module, a .env key, or a base variable.
func TestTerraformStack_inheritedInputKeys(t *testing.T) {
	setup := func(t *testing.T, managed string) *TerraformStack {
		t.Helper()
		mocks := setupWindsorStackMocks(t)
		mocks.Shims.Getenv = func(key string) string {
			if key == "WINDSOR_MANAGED_TERRAFORM_ENV" {
				return managed
			}
			return ""
		}
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		return stack
	}

	t.Run("CleanShellRemovesNothing", func(t *testing.T) {
		// Given no managed key list in the environment (case 1: project root, clean shell)
		stack := setup(t, "")

		// When the stack computes the inherited input keys of module other
		keys := stack.inheritedInputKeys(map[string]string{"TF_VAR_context": "c"}, nil)

		// Then no key is removed, so other keeps its declared default
		if len(keys) != 0 {
			t.Errorf("Expected no keys, got %v", keys)
		}
	})

	t.Run("RemovesInputOfAnotherModule", func(t *testing.T) {
		// Given the cwd module my-app put TF_VAR_api_token in the process (cases 2 and 3)
		stack := setup(t, "TF_VAR_api_token,TF_VAR_context,TF_VAR_os_type")
		ownVars := map[string]string{"TF_VAR_context": "c", "TF_VAR_os_type": "unix"}

		// When the stack computes the keys for module other, which has no inputs
		keys := stack.inheritedInputKeys(ownVars, nil)

		// Then only the input of my-app is removed, and the base variables stay
		if !slices.Equal(keys, []string{"TF_VAR_api_token"}) {
			t.Errorf("Expected [TF_VAR_api_token], got %v", keys)
		}
	})

	t.Run("KeepsOwnInputAndScopedEnvKeys", func(t *testing.T) {
		// Given the managed list holds an own input, a terraform/.env key, and TF_VAR_operation
		stack := setup(t, "TF_VAR_api_token,TF_VAR_from_dotenv,TF_VAR_operation")
		ownVars := map[string]string{"TF_VAR_api_token": "secret"}

		// When the stack computes the keys for my-app
		keys := stack.inheritedInputKeys(ownVars, []string{"TF_VAR_from_dotenv"})

		// Then nothing is removed
		if len(keys) != 0 {
			t.Errorf("Expected no keys, got %v", keys)
		}
	})

	t.Run("KeepsTFVarFromEnvironmentOrShell", func(t *testing.T) {
		// Given TF_VAR_shared comes from environment: or the shell, so the list omits it
		stack := setup(t, "TF_VAR_api_token")

		// When the stack computes the keys for any module
		keys := stack.inheritedInputKeys(map[string]string{}, nil)

		// Then TF_VAR_shared is not in the result, so it reaches the module
		if slices.Contains(keys, "TF_VAR_shared") {
			t.Errorf("Expected TF_VAR_shared to stay, got %v", keys)
		}
	})
}

// TestTerraformStack_setupTerraformEnvironment_InputScope checks the end-to-end command env of a
// module when the process holds the input of another module.
func TestTerraformStack_setupTerraformEnvironment_InputScope(t *testing.T) {
	t.Run("MarksInheritedInputOfAnotherModuleForRemoval", func(t *testing.T) {
		// Given the process holds the api_token input of my-app
		mocks := setupWindsorStackMocks(t)
		realGetenv := mocks.Shims.Getenv
		mocks.Shims.Getenv = func(key string) string {
			if key == "WINDSOR_MANAGED_TERRAFORM_ENV" {
				return "TF_VAR_api_token,TF_VAR_context"
			}
			return realGetenv(key)
		}
		stack := NewStack(mocks.Runtime).(*TerraformStack)
		stack.shims = mocks.Shims
		component := blueprintv1alpha1.TerraformComponent{
			Path:     "test/path",
			FullPath: filepath.Join(os.Getenv("WINDSOR_PROJECT_ROOT"), "terraform", "test", "path"),
		}

		// When the command env is built for another module
		vars, scopedKeys, _, err := stack.setupTerraformEnvironment(component)
		if err != nil {
			t.Fatalf("Expected no error, got %v", err)
		}
		selected := selectTerraformCommandEnv(vars, true, scopedKeys)

		// Then the command env removes the input and keeps the base variables
		if selected["TF_VAR_api_token"] != shell.UnsetEnvValue {
			t.Errorf("Expected TF_VAR_api_token to be marked for removal, got %q", selected["TF_VAR_api_token"])
		}
		if selected["TF_VAR_context"] == shell.UnsetEnvValue || selected["TF_VAR_context"] == "" {
			t.Errorf("Expected TF_VAR_context to stay, got %q", selected["TF_VAR_context"])
		}
	})
}

// TestSelectTerraformCommandEnv_UnsetMarker checks that a removal marker passes through for
// every command, including those that skip TF_VAR_* inputs.
func TestSelectTerraformCommandEnv_UnsetMarker(t *testing.T) {
	t.Parallel()
	for _, includeTFVars := range []bool{true, false} {
		selected := selectTerraformCommandEnv(map[string]string{
			"TF_VAR_api_token": shell.UnsetEnvValue,
			"TF_VAR_own":       "mine",
		}, includeTFVars, nil)
		if selected["TF_VAR_api_token"] != shell.UnsetEnvValue {
			t.Errorf("includeTFVars=%v: expected removal marker, got %q", includeTFVars, selected["TF_VAR_api_token"])
		}
		if includeTFVars && selected["TF_VAR_own"] != "mine" {
			t.Errorf("Expected the own input to pass through, got %q", selected["TF_VAR_own"])
		}
	}
}
