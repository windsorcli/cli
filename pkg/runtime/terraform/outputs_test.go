package terraform_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	blueprintv1alpha1 "github.com/windsorcli/cli/api/v1alpha1"
	"github.com/windsorcli/cli/internal/werror"
	"github.com/windsorcli/cli/pkg/runtime/terraform"
)

// =============================================================================
// Test Public Methods
// =============================================================================

func TestTerraformProvider_GetTerraformOutputs(t *testing.T) {
	t.Run("ReturnsOutputsForComponent", func(t *testing.T) {
		// Given a provider with terraform component
		blueprintYAML := `apiVersion: blueprints.windsorcli.dev/v1alpha1
kind: Blueprint
metadata:
  name: test
terraform:
  - path: cluster
    name: cluster`

		mocks := setupMocks(t, &SetupOptions{BlueprintYAML: blueprintYAML, BackendType: "local"})

		mocks.Shell.ExecSilentFunc = func(command string, args ...string) (string, error) {
			if command == "terraform" && len(args) >= 2 {
				if args[1] == "output" {
					return `{"cluster_name": {"value": "my-cluster"}, "region": {"value": "us-west-2"}}`, nil
				}
			}
			return "", nil
		}

		// When getting terraform outputs
		outputs, err := mocks.Provider.GetTerraformOutputs("cluster")
		// Then it should return outputs
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if outputs["cluster_name"] != "my-cluster" {
			t.Errorf("Expected cluster_name to be my-cluster, got: %v", outputs["cluster_name"])
		}

		if outputs["region"] != "us-west-2" {
			t.Errorf("Expected region to be us-west-2, got: %v", outputs["region"])
		}
	})

	for _, tc := range []struct {
		name        string
		pointer     string
		reconfigure bool
	}{
		{"RetriesWithReconfigureWithoutAPointer", "", true},
		{"RetriesWithReconfigureWhenTheLocationMatches", `{"backend":{"type":"s3","config":{"key":"cluster/terraform.tfstate","profile":"old"}}}`, true},
		{"RetriesWithReconfigureForAnotherBackendType", `{"backend":{"type":"local","config":{"path":"/old"}}}`, true},
		{"RetriesWithAPlainInitWhenTheLocationDiffers", `{"backend":{"type":"s3","config":{"key":"old/terraform.tfstate"}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a component on the s3 backend whose output command fails
			mocks := setupMocks(t, &SetupOptions{BlueprintYAML: `apiVersion: blueprints.windsorcli.dev/v1alpha1
kind: Blueprint
metadata:
  name: test
terraform:
  - path: cluster
    name: cluster`, BackendType: "s3"})
			mocks.ConfigHandler.GetTerraformBackendTypeFunc = func() string { return "s3" }
			readBlueprint := mocks.Provider.Shims.ReadFile
			mocks.Provider.Shims.ReadFile = func(path string) ([]byte, error) {
				if tc.pointer != "" && filepath.Base(path) == "terraform.tfstate" {
					return []byte(tc.pointer), nil
				}
				return readBlueprint(path)
			}
			var inits [][]string
			mocks.Shell.ExecSilentFunc = func(command string, args ...string) (string, error) {
				if len(args) > 1 && args[1] == "init" {
					inits = append(inits, args)
					return "", nil
				}
				return "", errors.New("no output")
			}

			// When the outputs are read
			if _, err := mocks.Provider.GetTerraformOutputs("cluster"); err != nil {
				t.Fatalf("Expected no error, got %v", err)
			}

			// Then the init has -reconfigure only when the state location is the same
			if len(inits) != 1 {
				t.Fatalf("Expected one init, got %v", inits)
			}
			if got := slices.Contains(inits[0], "-reconfigure"); got != tc.reconfigure {
				t.Errorf("Expected -reconfigure %v, got %v", tc.reconfigure, inits[0])
			}
		})
	}

	for _, tc := range []struct {
		name    string
		key     string
		wantErr bool
	}{
		{"ReturnsErrorWhenTheLocationChangedAndInitFails", "old/terraform.tfstate", true},
		{"ReturnsNoOutputsWhenTheLocationMatchesAndInitFails", "cluster/terraform.tfstate", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given an s3 pointer, and output and init commands that fail
			mocks := setupMocks(t, &SetupOptions{BlueprintYAML: `apiVersion: blueprints.windsorcli.dev/v1alpha1
kind: Blueprint
metadata:
  name: test
terraform:
  - path: cluster
    name: cluster`, BackendType: "s3"})
			mocks.ConfigHandler.GetTerraformBackendTypeFunc = func() string { return "s3" }
			readBlueprint := mocks.Provider.Shims.ReadFile
			mocks.Provider.Shims.ReadFile = func(path string) ([]byte, error) {
				if filepath.Base(path) == "terraform.tfstate" {
					return []byte(`{"backend":{"type":"s3","config":{"key":"` + tc.key + `"}}}`), nil
				}
				return readBlueprint(path)
			}
			mocks.Shell.ExecSilentFunc = func(command string, args ...string) (string, error) {
				return "", errors.New("command failed")
			}

			// When the outputs are read
			outputs, err := mocks.Provider.GetTerraformOutputs("cluster")

			// Then only a changed location is an error, and it names the component
			if (err != nil) != tc.wantErr {
				t.Fatalf("Expected error %v, got %v", tc.wantErr, err)
			}
			if tc.wantErr && !strings.Contains(err.Error(), "cluster") {
				t.Errorf("Expected the error to name the component, got %v", err)
			}
			if len(outputs) != 0 {
				t.Errorf("Expected no outputs, got %v", outputs)
			}

			// And the ?? fallback applies only when the location is the same
			value, err := mocks.Evaluator.Evaluate(`${terraform_output("cluster", "vpc_id") ?? "fallback"}`, "", nil, true)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Expected expression error %v, got %v with value %v", tc.wantErr, err, value)
			}
			if !tc.wantErr && value != "fallback" {
				t.Errorf("Expected the fallback, got %v", value)
			}
		})
	}

	t.Run("ReturnsErrorWhenComponentNotFound", func(t *testing.T) {
		// Given a provider with nonexistent component
		mocks := setupMocks(t)

		// When getting terraform outputs for nonexistent component
		outputs, err := mocks.Provider.GetTerraformOutputs("nonexistent")
		// Then it should return an error
		if err == nil {
			t.Fatal("Expected error for nonexistent component")
		}
		if !strings.Contains(err.Error(), "failed to prepare terraform context") {
			t.Errorf("Expected terraform context preparation error, got: %v", err)
		}
		if we := werror.Find(err); we == nil || !strings.Contains(we.Remediation, "terraform component") {
			t.Errorf("Expected a remediation that names the terraform component, got: %v", we)
		}
		if outputs != nil {
			t.Errorf("Expected nil outputs when context preparation fails, got: %v", outputs)
		}
	})

	t.Run("HandlesEmptyOutput", func(t *testing.T) {
		// Given a provider with terraform that returns empty output
		blueprintYAML := `apiVersion: blueprints.windsorcli.dev/v1alpha1
kind: Blueprint
metadata:
  name: test
terraform:
  - path: cluster
    name: cluster`

		mocks := setupMocks(t, &SetupOptions{BlueprintYAML: blueprintYAML, BackendType: "local"})

		mocks.Shell.ExecSilentFunc = func(command string, args ...string) (string, error) {
			if command == "terraform" && len(args) >= 2 {
				if args[1] == "output" {
					return "{}", nil
				}
			}
			return "", nil
		}

		// When getting terraform outputs
		outputs, err := mocks.Provider.GetTerraformOutputs("cluster")
		// Then it should return empty map
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if len(outputs) != 0 {
			t.Errorf("Expected empty map, got: %v", outputs)
		}
	})

	t.Run("InitializesModuleWhenOutputFails", func(t *testing.T) {
		// Given a provider with terraform output that fails initially
		blueprintYAML := `apiVersion: blueprints.windsorcli.dev/v1alpha1
kind: Blueprint
metadata:
  name: test
terraform:
  - path: cluster
    name: cluster`

		mocks := setupMocks(t, &SetupOptions{BlueprintYAML: blueprintYAML, BackendType: "local"})

		callCount := 0
		mocks.Shell.ExecSilentFunc = func(command string, args ...string) (string, error) {
			if command == "terraform" && len(args) >= 2 {
				if args[1] == "output" {
					callCount++
					if callCount == 1 {
						return "", fmt.Errorf("not initialized")
					}
					return `{"cluster_name": {"value": "my-cluster"}}`, nil
				}
				if args[1] == "init" {
					return "", nil
				}
			}
			return "", nil
		}

		// When getting terraform outputs
		outputs, err := mocks.Provider.GetTerraformOutputs("cluster")
		// Then it should initialize and retry
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		if outputs["cluster_name"] != "my-cluster" {
			t.Errorf("Expected cluster_name to be my-cluster, got: %v", outputs["cluster_name"])
		}
	})

	t.Run("CopiesTheModuleLockBeforeTheFallbackInit", func(t *testing.T) {
		// Given a blueprint component whose first terraform output fails
		mocks := setupMocks(t, &SetupOptions{BackendType: "local"})
		mocks.Provider.SetTerraformComponents([]blueprintv1alpha1.TerraformComponent{{Path: "cluster", Source: "core"}})
		moduleDir := filepath.Join(t.TempDir(), "main")
		files := outputsFallbackFiles(moduleDir)
		files[filepath.Join(moduleDir, terraform.LockFileName)] = "module lock"
		written := map[string]string{}
		stubOutputsFallbackFiles(mocks, files, written)
		lockAtInit := ""
		outputCalls := 0
		mocks.Shell.ExecSilentFunc = func(command string, args ...string) (string, error) {
			switch {
			case len(args) >= 2 && args[1] == "output":
				outputCalls++
				if outputCalls == 1 {
					return "", fmt.Errorf("not initialized")
				}
				return `{"cluster_name": {"value": "my-cluster"}}`, nil
			case len(args) >= 2 && args[1] == "init":
				lockAtInit = writtenLock(written)
			}
			return "", nil
		}

		// When getting terraform outputs
		outputs, err := mocks.Provider.GetTerraformOutputs("cluster")

		// Then the module lock is in the wrapper before init, and the retry returns the outputs
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if lockAtInit != "module lock" {
			t.Errorf("Expected the module lock in the wrapper at init, got %q", lockAtInit)
		}
		if outputs["cluster_name"] != "my-cluster" {
			t.Errorf("Expected cluster_name to be my-cluster, got: %v", outputs["cluster_name"])
		}
	})

	t.Run("ReturnsTheMissingLockErrorWhenTheBlueprintModuleHasNoLock", func(t *testing.T) {
		// Given a blueprint component whose module has no lock file and whose terraform output fails
		mocks := setupMocks(t, &SetupOptions{BackendType: "local"})
		mocks.Provider.SetTerraformComponents([]blueprintv1alpha1.TerraformComponent{{Path: "cluster", Source: "core"}})
		stubOutputsFallbackFiles(mocks, outputsFallbackFiles(filepath.Join(t.TempDir(), "main")), map[string]string{})
		initCalled := false
		mocks.Shell.ExecSilentFunc = func(command string, args ...string) (string, error) {
			switch {
			case len(args) >= 2 && args[1] == "output":
				return "", fmt.Errorf("not initialized")
			case len(args) >= 2 && args[1] == "init":
				initCalled = true
			}
			return "", nil
		}

		// When getting terraform outputs
		outputs, err := mocks.Provider.GetTerraformOutputs("cluster")

		// Then no init runs, and the missing lock error comes back with its remediation
		if !errors.Is(err, terraform.ErrMissingBlueprintLock) {
			t.Fatalf("Expected ErrMissingBlueprintLock, got: %v", err)
		}
		if we := werror.Find(err); we == nil || we.Remediation == "" {
			t.Errorf("Expected a remediation, got: %v", err)
		}
		if initCalled {
			t.Error("Expected no terraform init")
		}
		if len(outputs) != 0 {
			t.Errorf("Expected empty outputs, got: %v", outputs)
		}
	})

	t.Run("ReturnsEmptyOutputsWhenTheBlueprintModuleIsNotDownloaded", func(t *testing.T) {
		// Given a blueprint component with no modules.json and whose terraform output fails
		mocks := setupMocks(t, &SetupOptions{BackendType: "local"})
		mocks.Provider.SetTerraformComponents([]blueprintv1alpha1.TerraformComponent{{Path: "cluster", Source: "core"}})
		files := outputsFallbackFiles(filepath.Join(t.TempDir(), "main"))
		delete(files, "modules.json")
		stubOutputsFallbackFiles(mocks, files, map[string]string{})
		mocks.Shell.ExecSilentFunc = func(command string, args ...string) (string, error) {
			if len(args) >= 2 && args[1] == "output" {
				return "", fmt.Errorf("not initialized")
			}
			return "", nil
		}

		// When getting terraform outputs
		outputs, err := mocks.Provider.GetTerraformOutputs("cluster")

		// Then the outputs are empty and no error comes back, so the ?? operator can fall back
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if len(outputs) != 0 {
			t.Errorf("Expected empty outputs, got: %v", outputs)
		}
	})

	t.Run("UsesNonStreamingCaptureForOutputJSON", func(t *testing.T) {
		// Given a provider whose terraform output carries sensitive values
		blueprintYAML := `apiVersion: blueprints.windsorcli.dev/v1alpha1
kind: Blueprint
metadata:
  name: test
terraform:
  - path: cluster
    name: cluster`

		mocks := setupMocks(t, &SetupOptions{BlueprintYAML: blueprintYAML, BackendType: "local"})

		outputViaSilent := false
		outputViaCapture := false
		mocks.Shell.ExecSilentFunc = func(command string, args ...string) (string, error) {
			if command == "terraform" && len(args) >= 2 && args[1] == "output" {
				outputViaSilent = true
				return `{"private_key_pem": {"value": "SENSITIVE", "sensitive": true}}`, nil
			}
			return "", nil
		}
		mocks.Shell.ExecCaptureWithEnvFunc = func(command string, env map[string]string, args ...string) (string, error) {
			if command == "terraform" && len(args) >= 2 && args[1] == "output" {
				outputViaCapture = true
				return `{"private_key_pem": {"value": "SENSITIVE", "sensitive": true}}`, nil
			}
			return "", nil
		}

		// When getting terraform outputs
		outputs, err := mocks.Provider.GetTerraformOutputs("cluster")
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}

		// Then 'output -json' must run via the non-streaming capture path, never the verbose-echoing ExecSilent
		if outputViaSilent {
			t.Error("Expected 'terraform output -json' to run via ExecCaptureWithEnv, but it ran via ExecSilent (streams under --verbose)")
		}
		if !outputViaCapture {
			t.Error("Expected 'terraform output -json' to run via ExecCaptureWithEnv, but it did not")
		}
		if outputs["private_key_pem"] != "SENSITIVE" {
			t.Errorf("Expected private_key_pem to be parsed, got: %v", outputs["private_key_pem"])
		}
	})

}

// =============================================================================
// Test Helpers
// =============================================================================

// outputsFallbackFiles returns a wrapper main.tf and a modules.json that point to moduleDir.
func outputsFallbackFiles(moduleDir string) map[string]string {
	return map[string]string{
		"main.tf":      `module "main" { source = "git::https://example.com/core.git//terraform/cluster?ref=v1" }`,
		"modules.json": `{"Modules":[{"Key":"main","Dir":"` + filepath.ToSlash(moduleDir) + `"}]}`,
	}
}

// stubOutputsFallbackFiles serves files from the provider shims and records writes in written.
// A key that is a base name matches any path with that base name.
func stubOutputsFallbackFiles(mocks *Mocks, files, written map[string]string) {
	mocks.Provider.Shims.ReadFile = func(path string) ([]byte, error) {
		if content, ok := files[path]; ok {
			return []byte(content), nil
		}
		if content, ok := files[filepath.Base(path)]; ok {
			return []byte(content), nil
		}
		return nil, os.ErrNotExist
	}
	mocks.Provider.Shims.WriteFile = func(path string, data []byte, perm os.FileMode) error {
		written[path] = string(data)
		return nil
	}
}

// writtenLock returns the content of a written lock file, or "" when no lock file was written.
func writtenLock(written map[string]string) string {
	for path, content := range written {
		if filepath.Base(path) == terraform.LockFileName {
			return content
		}
	}
	return ""
}
