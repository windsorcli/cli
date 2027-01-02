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

func TestTerraformProvider_GetTerraformOutputs_PendingMove(t *testing.T) {
	const blueprintYAML = `apiVersion: blueprints.windsorcli.dev/v1alpha1
kind: Blueprint
metadata:
  name: test
terraform:
  - path: cluster
    name: cluster`

	// setup returns a provider on s3 that reads files by their path suffix. It records each terraform
	// command, and the last backend override.
	setup := func(t *testing.T, files map[string]string, outputErr error) (*Mocks, *[]string, *string) {
		t.Helper()
		mocks := setupMocks(t, &SetupOptions{BlueprintYAML: blueprintYAML, BackendType: "s3"})
		readBlueprint := mocks.Provider.Shims.ReadFile
		mocks.Provider.Shims.ReadFile = func(path string) ([]byte, error) {
			for suffix, content := range files {
				if strings.HasSuffix(filepath.ToSlash(path), suffix) {
					return []byte(content), nil
				}
			}
			return readBlueprint(path)
		}
		var commands []string
		var override string
		mocks.Provider.Shims.WriteFile = func(path string, data []byte, _ os.FileMode) error {
			if filepath.Base(path) == "backend_override.tf" {
				override = string(data)
			}
			return nil
		}
		mocks.Shell.ExecSilentFunc = func(_ string, args ...string) (string, error) {
			commands = append(commands, strings.Join(args[1:], " "))
			return "", nil
		}
		mocks.Shell.ExecCaptureWithEnvFunc = func(_ string, _ map[string]string, args ...string) (string, error) {
			commands = append(commands, strings.Join(args[1:], " "))
			return `{"id": {"value": "from-backend"}}`, outputErr
		}
		return mocks, &commands, &override
	}
	const pointerPath = ".terraform/cluster/terraform.tfstate"
	const statePath = ".tfstate/cluster/terraform.tfstate"

	t.Run("ReadsTheLocalStateFile", func(t *testing.T) {
		for name, files := range map[string]map[string]string{
			"WithPointer": {pointerPath: `{"backend":{"type":"local"}}`},
			"NoPointer":   {},
		} {
			t.Run(name, func(t *testing.T) {
				// Given local state that has not moved to s3
				files[statePath] = `{"resources":[{}],"outputs":{"id":{"value":"from-file"}}}`
				mocks, commands, _ := setup(t, files, nil)

				// When the outputs are read
				outputs, err := mocks.Provider.GetTerraformOutputs("cluster")

				// Then they come from the file, with no terraform command
				if err != nil || outputs["id"] != "from-file" {
					t.Errorf("Expected the local output, got %v, %v", outputs, err)
				}
				if len(*commands) != 0 {
					t.Errorf("Expected no terraform command, got %v", *commands)
				}
			})
		}
	})

	t.Run("ReadsTheRemoteBackendInThePointer", func(t *testing.T) {
		// Given a pointer that names gcs
		mocks, commands, override := setup(t, map[string]string{pointerPath: `{"backend":{"type":"gcs"}}`}, nil)

		// When the outputs are read
		outputs, err := mocks.Provider.GetTerraformOutputs("cluster")

		// Then terraform reads gcs and runs no init
		if err != nil || outputs["id"] != "from-backend" {
			t.Errorf("Expected the gcs output, got %v, %v", outputs, err)
		}
		if !slices.Equal(*commands, []string{"output -json"}) || !strings.Contains(*override, `backend "gcs"`) {
			t.Errorf("Expected one output command on gcs, got %v with %s", *commands, *override)
		}
	})

	t.Run("RunsNoInitWhenTheReadFails", func(t *testing.T) {
		for name, pointer := range map[string]string{
			"AnotherType":  `{"backend":{"type":"gcs"}}`,
			"AnotherPlace": `{"backend":{"type":"s3","config":{"key":"elsewhere/terraform.tfstate"}}}`,
		} {
			t.Run(name, func(t *testing.T) {
				// Given a pointer to another backend that doesn't answer
				mocks, commands, _ := setup(t, map[string]string{pointerPath: pointer}, errors.New("no connection"))

				// When the outputs are read
				outputs, err := mocks.Provider.GetTerraformOutputs("cluster")

				// Then there are no outputs and no init replaces the pointer
				if err != nil || len(outputs) != 0 {
					t.Errorf("Expected no outputs, got %v, %v", outputs, err)
				}
				if !slices.Equal(*commands, []string{"output -json"}) {
					t.Errorf("Expected no init, got %v", *commands)
				}
			})
		}
	})

	t.Run("ReadsABackendThatIsGoneOnce", func(t *testing.T) {
		// Given a pointer to a backend that doesn't answer
		mocks, commands, _ := setup(t, map[string]string{pointerPath: `{"backend":{"type":"gcs"}}`}, errors.New("no connection"))

		// When two expressions read an output of the component
		for range 2 {
			value, err := mocks.Evaluator.Evaluate(`${terraform_output("cluster", "id") ?? "none"}`, "", nil, true)
			if err != nil || value != "none" {
				t.Fatalf("Expected the fallback, got %v, %v", value, err)
			}
		}

		// Then terraform runs once
		if len(*commands) != 1 {
			t.Errorf("Expected one command, got %v", *commands)
		}
	})

	t.Run("RunsInitForAPointerWithNoState", func(t *testing.T) {
		// Given a local pointer with no local state, which terraform test leaves
		mocks, commands, _ := setup(t, map[string]string{pointerPath: `{"backend":{"type":"local"}}`}, errors.New("init required"))

		// When the outputs are read
		_, err := mocks.Provider.GetTerraformOutputs("cluster")

		// Then init points the component at s3
		if err != nil || len(*commands) < 2 || !strings.HasPrefix((*commands)[1], "init -reconfigure") {
			t.Errorf("Expected an init after the failed read, got %v, %v", *commands, err)
		}
	})

	t.Run("ReturnsAnErrorForABrokenLocalState", func(t *testing.T) {
		// Given a local state file that isn't JSON
		mocks, _, _ := setup(t, map[string]string{statePath: "{"}, nil)

		// When the outputs are read
		// Then the error names the file
		if _, err := mocks.Provider.GetTerraformOutputs("cluster"); err == nil || !strings.Contains(err.Error(), "local state file") {
			t.Errorf("Expected a local state error, got %v", err)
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
